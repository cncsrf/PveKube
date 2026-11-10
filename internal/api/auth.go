// 面板登录：账号校验 + 会话颁发 + 登录审计。
package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"pvekube/internal/config"
	"pvekube/internal/store"
)

type loginReq struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func hash(salt, password string) string {
	h := sha256.Sum256([]byte(salt + ":" + password))
	return hex.EncodeToString(h[:])
}

// adminAccount 以读锁取一份管理员账号快照（改密码会写它，登录要读它）。
func (s *Server) adminAccount() config.AdminAccount {
	s.authMu.RLock()
	defer s.authMu.RUnlock()
	return s.cfg.Admin
}

// setAdminAccount 改密码后写回管理员账号（调用方负责落盘 config.json）。
func (s *Server) setAdminAccount(a config.AdminAccount) {
	s.authMu.Lock()
	s.cfg.Admin = a
	s.authMu.Unlock()
}

// setSessionCookie 统一会话 Cookie 的写法：HttpOnly + SameSite=Lax（挡掉跨站 POST 的 CSRF），
// 走 HTTPS 时再加 Secure。
func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, tok string) {
	http.SetCookie(w, &http.Cookie{Name: "panel_session", Value: tok, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil})
}

// ---- 登录失败限流（防暴力破解）----
// 面板是单管理员 + 公网可达的常见部署，不加限流等于把密码交给字典跑。
// 同一来源 5 分钟内失败 10 次即锁定 5 分钟，第 11 次起直接拒绝（不查密码，也不记审计噪音）。
const (
	loginMaxFails = 10
	loginWindow   = 5 * time.Minute
	loginLockTime = 5 * time.Minute
)

type loginFailState struct {
	count int
	first time.Time
	until time.Time
}

var (
	loginMu    sync.Mutex
	loginFails = map[string]*loginFailState{}
)

// clientIP 取来源 IP。不信任 X-Forwarded-For：面板默认直接对客户端监听，
// 该头可被伪造，用它做限流 key 等于给攻击者换 IP 的能力。
func clientIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// loginLocked 判断来源是否处于锁定期。
func loginLocked(ip string) (bool, time.Duration) {
	loginMu.Lock()
	defer loginMu.Unlock()
	e := loginFails[ip]
	if e == nil || e.until.IsZero() {
		return false, 0
	}
	if time.Now().Before(e.until) {
		return true, time.Until(e.until)
	}
	delete(loginFails, ip)
	return false, 0
}

// loginFailed 记录一次失败，返回是否已触发锁定。
func loginFailed(ip string) bool {
	loginMu.Lock()
	defer loginMu.Unlock()
	now := time.Now()
	// 分布式爆破会灌进大量来源 IP：超过阈值就先清掉早已过窗的失败记录，防止 map 无限涨
	if len(loginFails) > 4096 {
		for k, v := range loginFails {
			if v.until.IsZero() && now.Sub(v.first) > loginWindow {
				delete(loginFails, k)
			}
		}
	}
	e := loginFails[ip]
	if e == nil || now.Sub(e.first) > loginWindow {
		e = &loginFailState{first: now}
		loginFails[ip] = e
	}
	e.count++
	if e.count >= loginMaxFails {
		e.until = now.Add(loginLockTime)
		return true
	}
	return false
}

func loginSucceeded(ip string) {
	loginMu.Lock()
	delete(loginFails, ip)
	loginMu.Unlock()
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	ip := clientIP(r)
	if locked, wait := loginLocked(ip); locked {
		mins := int(wait.Minutes())
		if mins < 1 {
			mins = 1
		}
		writeErr(w, 429, fmt.Sprintf("登录失败次数过多，请 %d 分钟后再试", mins))
		return
	}
	cfg := s.adminAccount()
	// 常量时间比较，避免通过响应时间差异逐字节猜密码
	userOK := subtle.ConstantTimeCompare([]byte(req.Username), []byte(cfg.Username)) == 1
	passOK := subtle.ConstantTimeCompare([]byte(hash(cfg.Salt, req.Password)), []byte(cfg.PasswordHash)) == 1
	ok := userOK && passOK
	s.audit.Add(store.AuditEntry{
		User: req.Username, Action: "面板登录", Result: map[bool]string{true: "成功", false: "失败"}[ok],
		IP: r.RemoteAddr,
	})
	if !ok {
		if loginFailed(ip) {
			s.audit.Add(store.AuditEntry{
				User: req.Username, Action: "面板登录", Result: "失败",
				Detail: "失败次数过多，来源已锁定 " + loginLockTime.String(), IP: r.RemoteAddr,
			})
		}
		writeErr(w, 401, "用户名或密码错误")
		return
	}
	loginSucceeded(ip)
	s.setSessionCookie(w, r, s.newSession())
	http.SetCookie(w, &http.Cookie{Name: "panel_user", Value: req.Username, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil})
	writeOK(w, map[string]any{"username": req.Username})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if ck, err := r.Cookie("panel_session"); err == nil {
		s.mu.Lock()
		delete(s.sessions, ck.Value)
		s.mu.Unlock()
		s.saveSessions()
	}
	http.SetCookie(w, &http.Cookie{Name: "panel_session", Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	http.SetCookie(w, &http.Cookie{Name: "panel_user", Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	writeOK(w, nil)
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	// 顺带返回节点清单：右上角切换器直接用，省掉每页多发一次 /api/nodes
	nodes, _ := s.pve.GetNodes()
	node := ""
	if n := s.pickNode(r, nodes); n != nil {
		node = n.Node
	}
	list := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		list = append(list, map[string]any{"name": n.Node, "status": n.Status})
	}
	ui := s.uiSnapshot()
	writeOK(w, map[string]any{
		"username":  s.userOf(r),
		"instance":  s.cfg.PVE.Name,
		"node":      node,
		"nodeIp":    s.nodeIP(node), // 当前节点实际 IP：右上角胶囊与首页用它提升辨识度
		"nodes":     list,
		"pveUrl":    s.cfg.PVE.URL,
		"loginTime": time.Now().Format(time.RFC3339),
		"siteName":  ui.SiteName,
		"footer":    ui.Footer,
	})
}

// uiSnapshot 以读锁取一份站点文案快照（改文案时会写它）。
func (s *Server) uiSnapshot() uiSettings {
	s.uiMu.RLock()
	defer s.uiMu.RUnlock()
	return s.ui
}

// handleSiteInfo 公开的站点文案（登录页也要显示，未登录可读，不含任何凭据）。
func (s *Server) handleSiteInfo(w http.ResponseWriter, r *http.Request) {
	ui := s.uiSnapshot()
	writeOK(w, map[string]any{"siteName": ui.SiteName, "footer": ui.Footer})
}

// handleHealth 公开探活接口：只回状态，不带 PVE 错误详情（未登录也能访问，
// 把内部地址/证书错误回显出去等于白送一份网络拓扑）。
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if err := s.pve.Ping(); err != nil {
		writeErr(w, 503, "PVE 连接异常")
		return
	}
	writeOK(w, "PVE 连接正常")
}
