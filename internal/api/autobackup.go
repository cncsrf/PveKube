package api

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"pvekube/internal/store"
)

// AutoBackupConfig 自动备份计划（保存在 dataDir/backup.json，不含任何凭据）。
type AutoBackupConfig struct {
	Enabled   bool   `json:"enabled"`
	Freq      string `json:"freq"`    // daily | weekly
	DOW       int    `json:"dow"`     // 1..7（weekly 时生效，1=周一）
	Hour      int    `json:"hour"`    // 0..23
	Minute    int    `json:"minute"`  // 0..59
	Retention int    `json:"retention"` // 保留份数
}

func (s *Server) autoCfgPath() string { return filepath.Join(s.cfg.DataDir, "backup.json") }

// loadAutoBackup 启动时读取自动备份配置并计算下次执行时间。
func (s *Server) loadAutoBackup() {
	s.autoCfg = AutoBackupConfig{Enabled: false, Freq: "daily", DOW: 1, Hour: 3, Minute: 0, Retention: 7}
	b, err := os.ReadFile(s.autoCfgPath())
	if err != nil {
		return
	}
	var c AutoBackupConfig
	if json.Unmarshal(b, &c) == nil {
		if c.Freq != "weekly" {
			c.Freq = "daily"
		}
		if c.DOW < 1 || c.DOW > 7 {
			c.DOW = 1
		}
		if c.Hour < 0 || c.Hour > 23 {
			c.Hour = 3
		}
		if c.Minute < 0 || c.Minute > 59 {
			c.Minute = 0
		}
		if c.Retention < 1 {
			c.Retention = 7
		}
		s.autoCfg = c
	}
	s.autoNextRun = s.computeNextRun(time.Now())
}

func (s *Server) saveAutoBackupConfig() error {
	b, err := json.MarshalIndent(s.autoCfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.cfg.DataDir, 0755); err != nil {
		return err
	}
	tmp := s.autoCfgPath() + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0644); err != nil {
		return err
	}
	return os.Rename(tmp, s.autoCfgPath())
}

// computeNextRun 根据计划算出 from 之后最近一次应执行的时间。
func (s *Server) computeNextRun(from time.Time) time.Time {
	c := s.autoCfg
	loc := from.Location()
	target := time.Date(from.Year(), from.Month(), from.Day(), c.Hour, c.Minute, 0, 0, loc)
	if c.Freq == "weekly" {
		want := time.Weekday(c.DOW % 7) // 1=周一..7=周日 → Go Weekday
		for (target.Weekday() != want) || !target.After(from) {
			target = target.Add(24 * time.Hour)
			if target.Sub(from) > 7*24*time.Hour {
				break
			}
		}
		return target
	}
	if !target.After(from) {
		target = target.Add(24 * time.Hour)
	}
	return target
}

// writeBackupZip 打包面板本地数据（config.json + ui.json + 审计日志）到 buf。
func (s *Server) writeBackupZip(buf *bytes.Buffer) error {
	zw := zip.NewWriter(buf)
	items := []struct{ name, path string }{
		{"config.json", s.cfgPath},
		{"ui.json", s.uiPath()},
		{"audit.jsonl", filepath.Join(s.cfg.DataDir, "audit.jsonl")},
	}
	for _, it := range items {
		b, err := os.ReadFile(it.path)
		if err != nil {
			continue // 缺文件跳过（如从未登录过就没有 sessions）
		}
		f, err := zw.Create(it.name)
		if err != nil {
			return err
		}
		if _, err := f.Write(b); err != nil {
			return err
		}
	}
	return zw.Close()
}

// runAutoBackupNow 立即生成一份自动备份并清理超额，返回文件名。
func (s *Server) runAutoBackupNow(actor string) (string, error) {
	dir := filepath.Join(s.cfg.DataDir, "auto-backups")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := s.writeBackupZip(&buf); err != nil {
		return "", err
	}
	name := "backup-" + time.Now().Format("20060102-150405") + ".zip"
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, buf.Bytes(), 0600); err != nil {
		return "", err
	}
	s.pruneAutoBackups()
	s.autoMu.Lock()
	s.autoLastRun = time.Now()
	s.autoNextRun = s.computeNextRun(s.autoLastRun)
	s.autoMu.Unlock()
	s.audit.Add(store.AuditEntry{User: actor, Action: "自动备份", Target: name, Result: "成功", IP: "-"})
	return name, nil
}

func (s *Server) pruneAutoBackups() {
	dir := filepath.Join(s.cfg.DataDir, "auto-backups")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".zip") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files) // 文件名含时间戳，升序=由旧到新
	if len(files) > s.autoCfg.Retention {
		for _, f := range files[:len(files)-s.autoCfg.Retention] {
			_ = os.Remove(filepath.Join(dir, f))
		}
	}
}

func (s *Server) autoBackupFiles() []map[string]any {
	dir := filepath.Join(s.cfg.DataDir, "auto-backups")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []map[string]any{}
	}
	var out []map[string]any
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".zip") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, map[string]any{
			"name": e.Name(),
			"size": info.Size(),
			"time": info.ModTime().Unix(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["name"].(string) > out[j]["name"].(string) })
	return out
}

// GET /api/autobackup
func (s *Server) handleAutoBackupGet(w http.ResponseWriter, r *http.Request) {
	s.autoMu.Lock()
	cfg := s.autoCfg
	next := s.autoNextRun
	s.autoMu.Unlock()
	writeOK(w, map[string]any{
		"enabled":   cfg.Enabled,
		"freq":      cfg.Freq,
		"dow":       cfg.DOW,
		"hour":      cfg.Hour,
		"minute":    cfg.Minute,
		"retention": cfg.Retention,
		"nextRun":   next.Unix(),
		"files":     s.autoBackupFiles(),
	})
}

// PUT /api/autobackup
func (s *Server) handleAutoBackupPut(w http.ResponseWriter, r *http.Request) {
	var req AutoBackupConfig
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.Freq != "weekly" {
		req.Freq = "daily"
	}
	if req.DOW < 1 || req.DOW > 7 {
		req.DOW = 1
	}
	if req.Hour < 0 || req.Hour > 23 {
		req.Hour = 0
	}
	if req.Minute < 0 || req.Minute > 59 {
		req.Minute = 0
	}
	if req.Retention < 1 || req.Retention > 60 {
		req.Retention = 7
	}
	s.autoMu.Lock()
	s.autoCfg = req
	s.autoNextRun = s.computeNextRun(time.Now())
	s.autoMu.Unlock()
	if err := s.saveAutoBackupConfig(); err != nil {
		s.fail(w, r, "保存自动备份配置", "", err)
		return
	}
	s.audit.Add(store.AuditEntry{User: s.userOf(r), Action: "设置自动备份", Target: req.Freq, Result: "成功", Detail: "保留 " + strconv.Itoa(req.Retention) + " 份", IP: r.RemoteAddr})
	writeOK(w, "已保存")
}

// POST /api/autobackup/run
func (s *Server) handleAutoBackupRun(w http.ResponseWriter, r *http.Request) {
	name, err := s.runAutoBackupNow(s.userOf(r))
	if err != nil {
		s.fail(w, r, "执行自动备份", "", err)
		return
	}
	writeOK(w, map[string]any{"name": name})
}

// GET /api/autobackup/file?name=
func (s *Server) handleAutoBackupFile(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if !isValidBackupName(name) {
		writeErr(w, 400, "非法的文件名")
		return
	}
	p := filepath.Join(s.cfg.DataDir, "auto-backups", name)
	b, err := os.ReadFile(p)
	if err != nil {
		writeErr(w, 404, "文件不存在")
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("X-Backup-Filename", name)
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Write(b)
}

// DELETE /api/autobackup/file?name=
func (s *Server) handleAutoBackupFileDelete(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if !isValidBackupName(name) {
		writeErr(w, 400, "非法的文件名")
		return
	}
	p := filepath.Join(s.cfg.DataDir, "auto-backups", name)
	if err := os.Remove(p); err != nil {
		writeErr(w, 404, "文件不存在")
		return
	}
	s.audit.Add(store.AuditEntry{User: s.userOf(r), Action: "删除自动备份", Target: name, Result: "成功", IP: r.RemoteAddr})
	writeOK(w, "已删除")
}

func isValidBackupName(name string) bool {
	if name == "" {
		return false
	}
	if !strings.HasPrefix(name, "backup-") || !strings.HasSuffix(name, ".zip") {
		return false
	}
	// 仅拒绝可能造成路径穿越的字符，其余（字母、数字、横杠、点）均允许
	if strings.ContainsRune(name, '/') || strings.ContainsRune(name, '\\') || strings.Contains(name, "..") {
		return false
	}
	return true
}

// StartAutoBackupScheduler 后台每分钟检查一次是否到计划时间，到期自动备份。
func (s *Server) StartAutoBackupScheduler() {
	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			s.autoMu.Lock()
			due := s.autoCfg.Enabled && time.Now().After(s.autoNextRun)
			s.autoMu.Unlock()
			if due {
				if _, err := s.runAutoBackupNow("系统(自动)"); err != nil {
					log.Printf("[autobackup] 计划执行失败: %v", err)
				} else {
					log.Printf("[autobackup] 已按计划生成备份")
				}
			}
		}
	}()
}
