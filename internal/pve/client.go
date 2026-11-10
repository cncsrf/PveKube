// Package pve PVE REST API 客户端（轻量自封装，不依赖第三方 SDK）。
// 认证优先使用 API Token；否则用账号密码自动换取 ticket（有效期 2h，过期自动续期）。
package pve

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"pvekube/internal/config"
)

type Client struct {
	cfg     config.PVEInstance
	http    *http.Client
	httpBig *http.Client // 大文件传输专用：不设短超时（ISO 上传可能几十分钟）
	mu      sync.Mutex
	ticket  string
	csrf    string
	expiry  time.Time
	token   string // PVEAPIToken 的完整值；非空时走 Token 认证，不再换取 ticket

	// nodeBase 由上层注入：节点名 → 该节点 API 根地址（空串表示用配置里的入口节点）。
	// 集群里所有 /nodes/<node>/... 接口都必须直连目标节点，走入口节点代理时
	// 两节点 PVE 版本不一致会返回 "PVE API 596"（存储、ISO、快照、任务全中招）。
	nodeBase func(node string) string
}

// SetNodeBaseResolver 注入节点 API 地址解析函数，需在开始处理请求前调用。
func (c *Client) SetNodeBaseResolver(f func(node string) string) {
	c.nodeBase = f
}

// nodesPrefix 节点级接口的路径前缀。
const nodesPrefix = "/api2/json/nodes/"

// nodeOfPath 从 /api2/json/nodes/<node>/... 里取出节点名；非节点级接口返回空串。
func nodeOfPath(path string) string {
	if !strings.HasPrefix(path, nodesPrefix) {
		return ""
	}
	rest := path[len(nodesPrefix):]
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		rest = rest[:i]
	}
	return rest
}

func NewClient(cfg config.PVEInstance) *Client {
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: cfg.InsecureTLS},
	}
	c := &Client{
		cfg:     cfg,
		http:    &http.Client{Transport: tr, Timeout: 20 * time.Second},
		httpBig: &http.Client{Transport: tr, Timeout: 2 * time.Hour},
	}
	// API Token 优先于账号密码：配置了 tokenId + tokenSecret 就不再走 ticket 登录
	if cfg.TokenID != "" && cfg.TokenSecret != "" {
		c.token = cfg.User + "!" + cfg.TokenID + "=" + cfg.TokenSecret
	}
	return c
}

// setAuth 给请求带上认证信息：Token 认证用 Authorization 头，否则用 Cookie + CSRF。
func (c *Client) setAuth(req *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" {
		req.Header.Set("Authorization", "PVEAPIToken="+c.token)
		return
	}
	req.Header.Set("Cookie", "PVEAuthCookie="+c.ticket)
	// PVE 对所有写操作（POST/PUT/DELETE）都要求 CSRF 头，统一携带
	req.Header.Set("CSRFPreventionToken", c.csrf)
}

func (c *Client) Ping() error {
	_, err := c.get("/api2/json/cluster/status", nil)
	return err
}

// login 用密码换取 ticket。已持有未过期 ticket 时直接复用；Token 认证时无需登录。
func (c *Client) login() error {
	if c.token != "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ticket != "" && time.Now().Before(c.expiry) {
		return nil
	}
	form := url.Values{"username": {c.cfg.User}, "password": {c.cfg.Password}}
	resp, err := c.http.Post(strings.TrimSuffix(c.cfg.URL, "/")+"/api2/json/access/ticket",
		"application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("连接 PVE: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		Data struct {
			Ticket    string `json:"ticket"`
			CSRF      string `json:"CSRFPreventionToken"`
			Username  string `json:"username"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return fmt.Errorf("解析登录响应: %w", err)
	}
	if out.Data.Ticket == "" {
		return fmt.Errorf("PVE 认证失败（检查账号密码）")
	}
	c.ticket, c.csrf = out.Data.Ticket, out.Data.CSRF
	c.expiry = time.Now().Add(110 * time.Minute) // 官方 2h，提前 10 分钟续期
	return nil
}

// do 执行一次 API 调用。401 时自动重新登录重试一次。
// 节点级接口自动改走目标节点的 API 地址（见 nodeBase）。
func (c *Client) do(method, path string, query url.Values, form url.Values) ([]byte, error) {
	return c.doBase(c.baseFor(path), method, path, query, form)
}

// baseFor 选择这次请求要发往的 API 根地址。
func (c *Client) baseFor(path string) string {
	if c.nodeBase == nil {
		return c.cfg.URL
	}
	node := nodeOfPath(path)
	if node == "" {
		return c.cfg.URL
	}
	if base := c.nodeBase(node); base != "" {
		return base
	}
	return c.cfg.URL
}

// doBase 同 do，但可以指定 API 根地址（集群里少数接口必须直连目标节点，见 VNCProxyAt）。
func (c *Client) doBase(base, method, path string, query url.Values, form url.Values) ([]byte, error) {
	body, err := c.doOnce(base, method, path, query, form)
	if err == errUnauthorized {
		c.mu.Lock()
		c.ticket = "" // 强制重登
		c.mu.Unlock()
		body, err = c.doOnce(base, method, path, query, form)
	}
	return body, err
}

var errUnauthorized = fmt.Errorf("unauthorized")

func (c *Client) doOnce(base, method, path string, query url.Values, form url.Values) ([]byte, error) {
	if err := c.login(); err != nil {
		return nil, err
	}
	u := strings.TrimSuffix(base, "/") + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return nil, err
	}
	c.setAuth(req)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求 PVE: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == 401:
		return nil, errUnauthorized
	case resp.StatusCode >= 400:
		return nil, &APIError{Status: resp.StatusCode, Body: string(b)}
	}
	return b, nil
}

// APIError PVE 返回的业务错误（含原始报文，便于前端提示）。
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("PVE API %d: %s", e.Status, e.Body)
}

func (c *Client) get(path string, query url.Values) ([]byte, error) {
	return c.do(http.MethodGet, path, query, nil)
}

// GetRaw 读取任意只读 PVE 接口，返回已解包的 data（对象或数组）。
// 用于「运行环境」聚合那些没有单独封装的辅助接口（订阅、软件源、时间、DNS 等）。
func (c *Client) GetRaw(path string) (any, error) {
	b, err := c.get(path, nil)
	if err != nil {
		return nil, err
	}
	var v any
	if err := decodeJSON(b, &v); err != nil {
		return nil, err
	}
	return v, nil
}
func (c *Client) post(path string, form url.Values) ([]byte, error) {
	return c.do(http.MethodPost, path, nil, form)
}

// postAt 向指定 API 根地址发 POST（用于必须直连某个集群节点的接口）。
func (c *Client) postAt(base, path string, form url.Values) ([]byte, error) {
	return c.doBase(base, http.MethodPost, path, nil, form)
}
func (c *Client) put(path string, form url.Values) ([]byte, error) {
	return c.do(http.MethodPut, path, nil, form)
}
func (c *Client) del(path string) ([]byte, error) {
	return c.do(http.MethodDelete, path, nil, nil)
}

// AuthCookie 返回当前 PVE 会话 Cookie 值（供 WebSocket 等扩展通道使用），必要时自动登录。
// 注意：Token 认证没有会话 Cookie，PVE 的 vncwebsocket 也不认 Token，
// 所以纯 Token 部署下网页控制台不可用，这里直接报错让上层提示。
func (c *Client) AuthCookie() (string, error) {
	if c.token != "" {
		return "", fmt.Errorf("当前使用 API Token 认证，网页控制台需要账号密码登录（请在 config.json 填写 pve.password）")
	}
	if err := c.login(); err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ticket, nil
}

// decodeJSON 解包 PVE 的 {"data": ...} 包装。
func decodeJSON(b []byte, v any) error {
	var wrap struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(b, &wrap); err != nil {
		return err
	}
	if len(wrap.Data) == 0 || string(wrap.Data) == "null" {
		return nil
	}
	return json.Unmarshal(wrap.Data, v)
}
