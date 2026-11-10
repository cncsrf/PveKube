// 系统配置：站点信息、修改密码、面板数据备份/恢复、运行环境。
// 轻量实现：站点信息存 dataDir/ui.json，密码写回 config.json（保留 .bak）。
package api

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"pvekube/internal/store"
)

// uiSettings 面板外观/文案，独立于 config.json（避免每次改个名字都动带密码的配置文件）。
type uiSettings struct {
	SiteName string `json:"siteName"`
	Footer   string `json:"footer"`
}

const (
	defaultSiteName = "维立方 PVE 管理面板"
	defaultFooter   = "维立方 PVE 管理面板 · PveKube"
	maxSettingLen   = 60
	maxRestoreBytes = 32 << 20 // 32MB
)

func (s *Server) uiPath() string { return filepath.Join(s.cfg.DataDir, "ui.json") }

// loadUI 启动时读取 dataDir/ui.json；缺失或损坏都退回默认文案。
func (s *Server) loadUI() {
	u := uiSettings{SiteName: defaultSiteName, Footer: defaultFooter}
	if b, err := os.ReadFile(s.uiPath()); err == nil {
		var raw uiSettings
		if json.Unmarshal(b, &raw) == nil {
			if strings.TrimSpace(raw.SiteName) != "" {
				u.SiteName = raw.SiteName
			}
			if strings.TrimSpace(raw.Footer) != "" {
				u.Footer = raw.Footer
			}
		}
	}
	s.uiMu.Lock()
	s.ui = u
	s.uiMu.Unlock()
}

func (s *Server) saveUI() error {
	b, err := json.MarshalIndent(s.uiSnapshot(), "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.cfg.DataDir, 0755); err != nil {
		return err
	}
	tmp := s.uiPath() + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0644); err != nil {
		return err
	}
	return os.Rename(tmp, s.uiPath())
}

// GET /api/settings
func (s *Server) handleSettingsGet(w http.ResponseWriter, r *http.Request) {
	files := []map[string]any{}
	for _, n := range []string{"config.json", "ui.json", "audit.jsonl", "sessions.json"} {
		p := filepath.Join(s.cfg.DataDir, n)
		if n == "config.json" {
			p = s.cfgPath
		}
		var size int64
		if st, err := os.Stat(p); err == nil {
			size = st.Size()
		}
		files = append(files, map[string]any{"name": n, "size": size})
	}
	ui := s.uiSnapshot()
	writeOK(w, map[string]any{
		"siteName":  ui.SiteName,
		"footer":    ui.Footer,
		"username":  s.adminAccount().Username,
		"pveName":   s.cfg.PVE.Name,
		"pveUrl":    s.cfg.PVE.URL,
		"pveUser":   s.cfg.PVE.User,
		"dataDir":   s.cfg.DataDir,
		"files":     files,
		"sessionHr": 24,
	})
}

// PUT /api/settings/site —— 站点名称 / 页脚版权
func (s *Server) handleSettingsSite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SiteName string `json:"siteName"`
		Footer   string `json:"footer"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	req.SiteName = strings.TrimSpace(req.SiteName)
	req.Footer = strings.TrimSpace(req.Footer)
	if req.SiteName == "" || req.Footer == "" {
		writeErr(w, 400, "站点名称与页脚文字都不能为空")
		return
	}
	if len([]rune(req.SiteName)) > maxSettingLen || len([]rune(req.Footer)) > maxSettingLen*2 {
		writeErr(w, 400, "站点名称请控制在 60 字以内，页脚控制在 120 字以内")
		return
	}
	s.uiMu.Lock()
	s.ui.SiteName, s.ui.Footer = req.SiteName, req.Footer
	s.uiMu.Unlock()
	if err := s.saveUI(); err != nil {
		s.fail(w, r, "保存站点信息", req.SiteName, err)
		return
	}
	s.audit.Add(store.AuditEntry{
		User: s.userOf(r), Action: "修改站点信息", Target: req.SiteName,
		Result: "成功", Detail: "页脚：" + req.Footer, IP: r.RemoteAddr,
	})
	writeOK(w, map[string]any{"siteName": req.SiteName, "footer": req.Footer})
}

// POST /api/settings/password —— 修改面板密码（写回 config.json，其它会话立即失效）
func (s *Server) handlePasswordChange(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Old     string `json:"oldPassword"`
		New     string `json:"newPassword"`
		Confirm string `json:"confirmPassword"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	admin := s.adminAccount()
	if hash(admin.Salt, req.Old) != admin.PasswordHash {
		s.audit.Add(store.AuditEntry{User: s.userOf(r), Action: "修改面板密码", Result: "失败", Detail: "原密码不正确", IP: r.RemoteAddr})
		writeErr(w, 400, "原密码不正确")
		return
	}
	if len(req.New) < 6 {
		writeErr(w, 400, "新密码至少 6 位")
		return
	}
	if req.New != req.Confirm {
		writeErr(w, 400, "两次输入的新密码不一致")
		return
	}
	if req.New == req.Old {
		writeErr(w, 400, "新密码不能与原密码相同")
		return
	}

	salt := randHex(8)
	admin.Salt = salt
	admin.PasswordHash = hash(salt, req.New)
	s.setAdminAccount(admin)
	if err := s.saveConfigFile(); err != nil {
		s.fail(w, r, "修改面板密码", "写入配置失败", err)
		return
	}

	// 其它浏览器/设备的会话全部失效，只留当前这一个
	keep := ""
	if ck, err := r.Cookie("panel_session"); err == nil {
		keep = ck.Value
	}
	s.mu.Lock()
	for tok := range s.sessions {
		if tok != keep {
			delete(s.sessions, tok)
		}
	}
	s.mu.Unlock()
	s.saveSessions()

	s.audit.Add(store.AuditEntry{User: s.userOf(r), Action: "修改面板密码", Result: "成功", Detail: "其它会话已失效", IP: r.RemoteAddr})
	writeOK(w, "密码已修改，其它设备上的登录已失效")
}

// saveConfigFile 把内存里的配置写回 config.json：先留 .bak，再临时文件 + rename 原子替换。
func (s *Server) saveConfigFile() error {
	// 复制一份再序列化：改密码与登录可能并发，直接读 s.cfg.Admin 会踩数据竞争
	s.authMu.RLock()
	cfg := *s.cfg
	s.authMu.RUnlock()
	b, err := json.MarshalIndent(&cfg, "", "  ")
	if err != nil {
		return err
	}
	if old, err := os.ReadFile(s.cfgPath); err == nil {
		_ = os.WriteFile(s.cfgPath+".bak", old, 0600)
	}
	tmp := s.cfgPath + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(tmp, s.cfgPath)
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// GET /api/settings/backup —— 打包 config.json + ui.json + audit.jsonl 下载
func (s *Server) handleBackupDownload(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	type item struct{ name, path string }
	for _, it := range []item{
		{"config.json", s.cfgPath},
		{"ui.json", s.uiPath()},
		{"audit.jsonl", filepath.Join(s.cfg.DataDir, "audit.jsonl")},
	} {
		b, err := os.ReadFile(it.path)
		if err != nil {
			continue // 缺文件就跳过（比如从没登录过就没有 sessions，audit 可能为空）
		}
		f, err := zw.Create(it.name)
		if err != nil {
			continue
		}
		_, _ = f.Write(b)
	}
	if err := zw.Close(); err != nil {
		s.fail(w, r, "下载备份", "打包失败", err)
		return
	}
	name := "pve-panel-backup-" + time.Now().Format("20060102-150405") + ".zip"
	// 不发 Content-Disposition：前端用 fetch 取 blob 再触发下载，附件语义反而会被浏览器/调试工具截成 204
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("X-Backup-Filename", name)
	w.Header().Set("Content-Length", fmt.Sprint(buf.Len()))
	w.Write(buf.Bytes())
	s.audit.Add(store.AuditEntry{User: s.userOf(r), Action: "下载面板备份", Target: name, Result: "成功", IP: r.RemoteAddr})
}

// POST /api/settings/restore —— 上传备份 zip 覆盖本地数据（写前把现有文件留到 restore-bak-<时间>/）
func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRestoreBytes)
	if err := r.ParseMultipartForm(maxRestoreBytes); err != nil {
		writeErr(w, 400, "上传失败或文件过大（上限 32MB）")
		return
	}
	fh, _, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, "请选择备份文件（zip）")
		return
	}
	defer fh.Close()
	data, err := io.ReadAll(fh)
	if err != nil {
		writeErr(w, 400, "读取文件失败")
		return
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		writeErr(w, 400, "不是有效的 zip 备份文件")
		return
	}

	// 只认这三个文件名，且必须落在数据目录内（不信任 zip 里的任何路径）
	allowed := map[string]string{
		"config.json": s.cfgPath,
		"ui.json":     s.uiPath(),
		"audit.jsonl": filepath.Join(s.cfg.DataDir, "audit.jsonl"),
	}
	bakDir := filepath.Join(s.cfg.DataDir, "restore-bak-"+time.Now().Format("20060102-150405"))
	restored := []string{}
	for _, f := range zr.File {
		name := filepath.Base(f.Name)
		dst, ok := allowed[name]
		if !ok {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		content, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			continue
		}
		if name == "config.json" && !json.Valid(content) {
			writeErr(w, 400, "备份里的 config.json 不是有效 JSON，已中止恢复")
			return
		}
		// 留旧文件，方便后悔
		if old, err := os.ReadFile(dst); err == nil {
			_ = os.MkdirAll(bakDir, 0755)
			_ = os.WriteFile(filepath.Join(bakDir, name), old, 0600)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			s.fail(w, r, "恢复备份", name, err)
			return
		}
		tmp := dst + ".restore"
		if err := os.WriteFile(tmp, content, 0600); err != nil {
			s.fail(w, r, "恢复备份", name, err)
			return
		}
		if err := os.Rename(tmp, dst); err != nil {
			s.fail(w, r, "恢复备份", name, err)
			return
		}
		restored = append(restored, name)
	}
	if len(restored) == 0 {
		writeErr(w, 400, "备份里没有可恢复的文件（应含 config.json / ui.json / audit.jsonl）")
		return
	}
	// 站点文案是内存里用的，恢复后立刻重新加载；密码/PVE 连接需重启服务才生效
	s.loadUI()
	// audit.jsonl 被 rename 换成了新 inode，必须重开句柄，否则后续审计会写进已删除的旧文件
	if err := s.audit.Reopen(); err != nil {
		log.Printf("[warn] 恢复后重开审计日志失败: %v", err)
	}

	s.audit.Add(store.AuditEntry{
		User: s.userOf(r), Action: "恢复面板备份", Target: strings.Join(restored, "、"),
		Result: "成功", Detail: "原文件已备份到 " + bakDir, IP: r.RemoteAddr,
	})
	writeOK(w, map[string]any{"restored": restored, "bakDir": bakDir})
}

// POST /api/audit/clear —— 清空审计日志（个人使用，防止 jsonl 无限长）
func (s *Server) handleAuditClear(w http.ResponseWriter, r *http.Request) {
	if err := s.audit.Truncate(); err != nil {
		s.fail(w, r, "清空审计日志", "", err)
		return
	}
	s.audit.Add(store.AuditEntry{User: s.userOf(r), Action: "清空审计日志", Result: "成功", IP: r.RemoteAddr})
	writeOK(w, "审计日志已清空")
}
