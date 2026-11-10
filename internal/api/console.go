// 网页控制台：创建 PVE VNC 代理，并把浏览器 WebSocket 与 PVE 的 VNC WebSocket 对拷。
package api

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"pvekube/internal/wsproxy"
)

// vncSession 一次 VNC 代理会话票据（PVE 的 vncticket 有效期仅约 30 秒，需立即使用）。
type vncSession struct {
	Node    string
	Port    int
	Ticket  string
	Expires time.Time
}

var (
	vncMu       sync.Mutex
	vncSessions = map[int]*vncSession{} // vmid -> 最近一次代理票据
)

// handleVNCProxy 创建 VNC 代理，返回连接参数。
func (s *Server) handleVNCProxy(w http.ResponseWriter, r *http.Request) {
	vmid, _ := strconv.Atoi(r.PathValue("vmid"))
	vm, err := s.findVM(vmid)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	if vm.Status != "running" {
		writeErr(w, 409, "控制台要求虚拟机处于运行状态")
		return
	}
	// 票据必须在目标节点上创建，否则拿到另一节点上会被直接断开
	apiPort := "8006"
	if u, err := url.Parse(s.cfg.PVE.URL); err == nil && u.Port() != "" {
		apiPort = u.Port()
	}
	base := "https://" + s.nodeHost(vm.Node, apiPort)
	info, err := s.pve.VNCProxyAt(base, vm.Node, vmid)
	if err != nil {
		s.fail(w, r, "创建控制台", vmLabel(vmid, vm.Name), err)
		return
	}
	if info.Ticket == "" {
		writeErr(w, 502, "VNC 代理响应异常")
		return
	}
	port, _ := info.Port.Int64()
	vncMu.Lock()
	// 顺手清掉过期票据：vncSessions 只增不减会一直涨（每个 vmid 一条，正常量级不大，但不该无限留）
	for k, v := range vncSessions {
		if time.Now().After(v.Expires) {
			delete(vncSessions, k)
		}
	}
	vncSessions[vmid] = &vncSession{
		Node: vm.Node, Port: int(port), Ticket: info.Ticket,
		Expires: time.Now().Add(30 * time.Second),
	}
	vncMu.Unlock()
	s.recordAudit(w, r, "打开控制台", vmLabel(vmid, vm.Name), info.UPID)
	writeOK(w, map[string]any{"port": port, "ticket": info.Ticket, "upid": info.UPID})
}

// handleVNCWS 浏览器 WebSocket 入口（Cookie 会话鉴权），与 PVE 对拷。
func (s *Server) handleVNCWS(w http.ResponseWriter, r *http.Request) {
	// WS 无法自定义 Header，复用面板 Cookie 鉴权
	if !s.validSession(r) {
		http.Error(w, "未登录", http.StatusUnauthorized)
		return
	}
	// 跨站 WebSocket 劫持防护：浏览器的 WS 握手会带 Origin，非本站来源一律拒绝
	// （同源页面不带 Origin 的情况放过，避免误伤非浏览器客户端）
	if origin := r.Header.Get("Origin"); origin != "" {
		if u, err := url.Parse(origin); err != nil || u.Host != r.Host {
			http.Error(w, "来源不合法", http.StatusForbidden)
			return
		}
	}
	vmid, _ := strconv.Atoi(r.PathValue("vmid"))
	port, _ := strconv.Atoi(r.URL.Query().Get("port"))
	ticket := r.URL.Query().Get("ticket")

	vncMu.Lock()
	sess := vncSessions[vmid]
	valid := sess != nil && sess.Port == port && sess.Ticket == ticket && time.Now().Before(sess.Expires)
	vncMu.Unlock()
	if !valid {
		http.Error(w, "VNC 票据无效或已过期，请重新连接", http.StatusForbidden)
		return
	}

	// 接管浏览器连接
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "服务器不支持 WebSocket 升级", http.StatusInternalServerError)
		return
	}
	bConn, bBuf, err := hj.Hijack()
	if err != nil {
		return
	}
	defer bConn.Close()
	respKey := r.Header.Get("Sec-WebSocket-Key")
	if respKey == "" {
		return
	}
	bw := bufio.NewWriter(bConn)
	if err := wsproxy.RespondAccept(bw, respKey); err != nil {
		return
	}
	if err := bw.Flush(); err != nil {
		return
	}
	bWs := wsproxy.NewConn(bConn, bBuf.Reader, false)

	// 连接 PVE 的 vncwebsocket：VNC 端口只在运行该 VM 的节点上监听，集群里必须直连目标节点
	u, err := url.Parse(s.cfg.PVE.URL)
	if err != nil {
		return
	}
	apiPort := u.Port()
	if apiPort == "" {
		apiPort = "8006"
	}
	path := fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/vncwebsocket?port=%d&vncticket=%s",
		sess.Node, vmid, port, url.QueryEscape(sess.Ticket))
	cookie, err := s.pve.AuthCookie()
	if err != nil {
		return
	}
	pConn, err := wsproxy.DialClient(s.nodeHost(sess.Node, apiPort), path, cookie)
	if err != nil {
		return
	}
	defer pConn.Close()
	_ = bBuf // 浏览器握手后不会有残余数据，忽略缓冲

	// 双向对拷
	done := make(chan struct{}, 2)
	go func() {
		pipeFrames(pConn, bWs)
		done <- struct{}{}
	}()
	go func() {
		pipeFrames(bWs, pConn)
		done <- struct{}{}
	}()
	<-done
}

// ===== 节点 API 地址 =====

type nodeIPEntry struct {
	at time.Time
	ip string
}

var (
	nodeIPMu sync.Mutex
	nodeIPs  = map[string]nodeIPEntry{}
)

// nodeHost 返回节点 API 的 host:port。集群里 VNC 端口只在运行 VM 的节点上监听，
// 所以必须直连目标节点，不能统一走配置里的入口节点。
func (s *Server) nodeHost(node, port string) string {
	if ip := s.nodeIP(node); ip != "" {
		return net.JoinHostPort(ip, port)
	}
	if u, err := url.Parse(s.cfg.PVE.URL); err == nil {
		return u.Host
	}
	return node
}

// nodeIP 从 cluster/status 取节点管理 IP（节点 IP 基本不变，缓存 5 分钟）。
func (s *Server) nodeIP(node string) string {
	nodeIPMu.Lock()
	e, ok := nodeIPs[node]
	nodeIPMu.Unlock()
	if ok && time.Since(e.at) < 5*time.Minute {
		return e.ip
	}
	for _, it := range envList(s.envGet("/api2/json/cluster/status")) {
		m := envMap(it)
		if envStr(m, "type") != "node" || envStr(m, "ip") == "" {
			continue
		}
		nodeIPMu.Lock()
		nodeIPs[envStr(m, "name")] = nodeIPEntry{at: time.Now(), ip: envStr(m, "ip")}
		nodeIPMu.Unlock()
	}
	nodeIPMu.Lock()
	defer nodeIPMu.Unlock()
	return nodeIPs[node].ip
}

// pipeFrames 把 src 的数据帧逐帧写到 dst。
func pipeFrames(src, dst *wsproxy.Conn) {
	for {
		_, payload, err := src.ReadFrame()
		if err != nil {
			dst.Close()
			return
		}
		if err := dst.WriteData(payload); err != nil {
			src.Close()
			return
		}
	}
}
