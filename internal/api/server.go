// Package api HTTP 路由与会话管理。
package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"pvekube/internal/config"
	"pvekube/internal/pve"
	"pvekube/internal/store"
)

type Server struct {
	cfg    *config.Config
	pve    *pve.Client
	audit  *store.AuditStore
	mux    *http.ServeMux
	mu     sync.Mutex
	authMu sync.RWMutex         // 保护 cfg.Admin（改密码与登录并发）
	uiMu   sync.RWMutex         // 保护 ui（站点名称/页脚）
	ui     uiSettings           // 站点名称 / 页脚文案（dataDir/ui.json）
	sessions map[string]time.Time // token -> 过期时间
	sessPath string               // 会话落盘文件（dataDir/sessions.json），服务重启不掉线
	cfgPath  string               // config.json 路径（改密码/备份恢复要回写它）

	// 自动备份（dataDir/backup.json）
	autoMu     sync.Mutex
	autoCfg    AutoBackupConfig
	autoNextRun time.Time
	autoLastRun time.Time
}

func New(cfg *config.Config, client *pve.Client, audit *store.AuditStore, cfgPath string) *Server {
	s := &Server{cfg: cfg, pve: client, audit: audit, sessions: map[string]time.Time{},
		sessPath: filepath.Join(cfg.DataDir, "sessions.json"), cfgPath: cfgPath}
	// 节点级接口一律直连目标节点：入口节点代理跨版本节点会返回 "PVE API 596"，
	// 表现为 ISO/存储/磁盘列表空、快照与任务查询失败、环境页大面积为 —。
	client.SetNodeBaseResolver(func(node string) string { return s.apiBase(node) })
	s.loadSessions()
	s.loadUI()
	s.loadAutoBackup()
	s.routes()
	// 后台任务：温度/资源采样（健康监测趋势）+ 自动备份计划
	s.StartMonitorSampler()
	s.StartAutoBackupScheduler()
	return s
}

// loadSessions 启动时把未过期的会话读回内存（服务重启后已登录的浏览器继续可用）。
func (s *Server) loadSessions() {
	b, err := os.ReadFile(s.sessPath)
	if err != nil {
		return
	}
	var m map[string]time.Time
	if json.Unmarshal(b, &m) != nil {
		return
	}
	now := time.Now()
	for k, exp := range m {
		if now.Before(exp) {
			s.sessions[k] = exp
		}
	}
	log.Printf("已恢复 %d 个未过期会话（%s）", len(s.sessions), s.sessPath)
}

// saveSessions 原子写入会话表（同时清掉过期项），失败只记日志不影响登录。
func (s *Server) saveSessions() {
	s.mu.Lock()
	m := make(map[string]time.Time, len(s.sessions))
	now := time.Now()
	for k, exp := range s.sessions {
		if now.Before(exp) {
			m[k] = exp
		}
	}
	s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(s.sessPath), 0755); err != nil {
		log.Printf("[warn] 创建会话目录失败: %v", err)
		return
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return
	}
	tmp := s.sessPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		log.Printf("[warn] 写入会话文件失败: %v", err)
		return
	}
	if err := os.Rename(tmp, s.sessPath); err != nil {
		log.Printf("[warn] 会话文件落盘失败: %v", err)
	}
}

func (s *Server) Router() http.Handler {
	return logMiddleware(s.mux)
}

// logMiddleware 记录每个请求的来源与路径，便于排查接入问题。
func logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("req %s %s from %s ua=%q", r.Method, r.URL.RequestURI(), r.RemoteAddr, r.Header.Get("User-Agent"))
		next.ServeHTTP(w, r)
	})
}

func (s *Server) routes() {
	m := http.NewServeMux()

	// 面板自身登录
	m.HandleFunc("POST /api/login", s.handleLogin)
	m.HandleFunc("POST /api/logout", s.auth(s.handleLogout))
	m.HandleFunc("GET /api/me", s.auth(s.handleMe))
	m.HandleFunc("GET /api/siteinfo", s.handleSiteInfo) // 登录页也要用，公开且不含凭据

	// 数据接口
	m.HandleFunc("GET /api/overview", s.auth(s.handleOverview))
	m.HandleFunc("GET /api/nodes", s.auth(s.handleNodes))
	m.HandleFunc("POST /api/node", s.auth(s.handleSetNode)) // 切换当前节点（写 Cookie）
	m.HandleFunc("GET /api/nodes/{node}/rrddata", s.auth(s.handleNodeRRD))
	m.HandleFunc("GET /api/nodes/{node}/version", s.auth(s.handleNodeVersion))
	m.HandleFunc("GET /api/nodes/{node}/status", s.auth(s.handleNodeStatus))
	m.HandleFunc("GET /api/nodes/{node}/storage", s.auth(s.handleNodeStorage))
	m.HandleFunc("GET /api/vms", s.auth(s.handleVMs))
	m.HandleFunc("GET /api/vms/extras", s.auth(s.handleVMExtras))
	m.HandleFunc("POST /api/vms", s.auth(s.handleVMCreate))
	m.HandleFunc("POST /api/batch", s.auth(s.handleBatch))
	m.HandleFunc("GET /api/vms/{vmid}", s.auth(s.handleVMDetail))
	m.HandleFunc("POST /api/vms/{vmid}/{action}", s.auth(s.handleVMAction))
	m.HandleFunc("DELETE /api/vms/{vmid}", s.auth(s.handleVMDelete))
	m.HandleFunc("PUT /api/vms/{vmid}/config", s.auth(s.handleVMConfigUpdate))
	m.HandleFunc("POST /api/vms/{vmid}/snapshots", s.auth(s.handleSnapshotCreate))
	m.HandleFunc("DELETE /api/vms/{vmid}/snapshots/{snap}", s.auth(s.handleSnapshotDelete))
	m.HandleFunc("POST /api/vms/{vmid}/snapshots/{snap}/rollback", s.auth(s.handleSnapshotRollback))
	m.HandleFunc("GET /api/vms/{vmid}/rrddata", s.auth(s.handleVMRRD))
	m.HandleFunc("GET /api/vms/{vmid}/snapshots", s.auth(s.handleVMSnapshots))
	m.HandleFunc("GET /api/vms/{vmid}/migrate-check", s.auth(s.handleMigrateCheck))
	m.HandleFunc("POST /api/vms/{vmid}/migrate", s.auth(s.handleMigrate))
	m.HandleFunc("POST /api/vms/{vmid}/backup", s.auth(s.handleVMBackup))
	m.HandleFunc("GET /api/tasks/{b64}/status", s.auth(s.handleTaskStatus))
	m.HandleFunc("GET /api/tasks/{b64}/log", s.auth(s.handleTaskLog))
	m.HandleFunc("POST /api/vms/{vmid}/vncproxy", s.auth(s.handleVNCProxy))
	m.HandleFunc("GET /api/vms/{vmid}/vnc-ws", s.handleVNCWS) // WebSocket：Cookie 会话鉴权在处理器内完成
	m.HandleFunc("GET /api/iso", s.auth(s.handleISO))
	m.HandleFunc("POST /api/iso/upload", s.auth(s.handleISOUpload))
	m.HandleFunc("DELETE /api/iso", s.auth(s.handleISODelete))
	m.HandleFunc("GET /api/backups", s.auth(s.handleBackups))
	m.HandleFunc("GET /api/nodes/{node}/disks", s.auth(s.handleNodeDisks))
	m.HandleFunc("GET /api/audit", s.auth(s.handleAudit))
	// 系统配置：站点信息 / 改密码 / 备份恢复 / 清空审计
	m.HandleFunc("GET /api/settings", s.auth(s.handleSettingsGet))
	m.HandleFunc("GET /api/env", s.auth(s.handleEnv))
	m.HandleFunc("PUT /api/settings/site", s.auth(s.handleSettingsSite))
	m.HandleFunc("POST /api/settings/password", s.auth(s.handlePasswordChange))
	m.HandleFunc("GET /api/settings/backup", s.auth(s.handleBackupDownload))
	m.HandleFunc("POST /api/settings/restore", s.auth(s.handleRestore))
	m.HandleFunc("POST /api/audit/clear", s.auth(s.handleAuditClear))
	m.HandleFunc("GET /api/health", s.handleHealth)

	// 健康监测（PVE 原生数据，无需 Prometheus）
	m.HandleFunc("GET /api/monitor", s.auth(s.handleMonitor))
	m.HandleFunc("GET /api/monitor/history", s.auth(s.handleMonitorHistory))

	// 自动备份（计划 + 产物）
	m.HandleFunc("GET /api/autobackup", s.auth(s.handleAutoBackupGet))
	m.HandleFunc("PUT /api/autobackup", s.auth(s.handleAutoBackupPut))
	m.HandleFunc("POST /api/autobackup/run", s.auth(s.handleAutoBackupRun))
	m.HandleFunc("GET /api/autobackup/file", s.auth(s.handleAutoBackupFile))
	m.HandleFunc("DELETE /api/autobackup/file", s.auth(s.handleAutoBackupFileDelete))

	// 静态页面（web/static 目录，产物目录约定）
	if st := http.Dir(filepath.Join("web", "static")); dirExists(string(st)) {
		m.Handle("GET /", http.FileServer(st))
	}
	s.mux = m
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// ---- 会话 ----

func (s *Server) newSession() string {
	b := make([]byte, 24)
	rand.Read(b)
	tok := hex.EncodeToString(b)
	s.mu.Lock()
	s.sessions[tok] = time.Now().Add(24 * time.Hour)
	s.mu.Unlock()
	s.saveSessions()
	return tok
}

func (s *Server) validSession(r *http.Request) bool {
	ck, err := r.Cookie("panel_session")
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.sessions[ck.Value]
	return ok && time.Now().Before(exp)
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.validSession(r) {
			writeErr(w, 401, "未登录或会话已过期")
			return
		}
		next(w, r)
	}
}

// ---- 通用响应 ----

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeOK(w http.ResponseWriter, data any)  { writeJSON(w, 200, map[string]any{"code": 0, "data": data}) }
func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"code": code, "msg": msg})
}

// fail 把 PVE/内部错误转成 HTTP 响应并记录日志。
func (s *Server) fail(w http.ResponseWriter, r *http.Request, action, target string, err error) {
	log.Printf("[err] %s %s: %v", action, target, err)
	s.audit.Add(store.AuditEntry{
		User: s.userOf(r), Action: action, Target: target, Result: "失败", Detail: err.Error(), IP: r.RemoteAddr,
	})
	msg := err.Error()
	if strings.Contains(msg, "connection refused") || strings.Contains(msg, "no such host") {
		msg = "无法连接 PVE 主机"
	}
	writeErr(w, 502, msg)
}

// userOf 审计里的操作人：面板只有一个管理员账号，直接取配置里的用户名。
// 不用 panel_user Cookie——那是客户端可改的，会让审计记录被伪造。
func (s *Server) userOf(r *http.Request) string {
	return s.adminAccount().Username
}
