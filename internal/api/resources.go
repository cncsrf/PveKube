// 数据查询接口：总览、节点、虚拟机、ISO、审计。
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"time"

	"pvekube/internal/pve"
	"pvekube/internal/store"
)

// 存储池容量与物理磁盘属于低频变动数据：disks/list 内部要跑一次 smartctl（约 0.5s），
// 存储池还要逐池补 status。短期复用结果，避免刷新/切页反复打 PVE。
var (
	nodeResMu   sync.Mutex
	storeCache  = map[string]nodeResEntry{}
	diskCache   = map[string]nodeResEntry{}
	nodeVerCache = map[string]nodeResEntry{}
)

const nodeResTTL = 15 * time.Second

type nodeResEntry struct {
	at  time.Time
	val any
}

func nodeResGet(m map[string]nodeResEntry, node string) any {
	nodeResMu.Lock()
	defer nodeResMu.Unlock()
	if e, ok := m[node]; ok && time.Since(e.at) < nodeResTTL {
		return e.val
	}
	return nil
}

func nodeResPut(m map[string]nodeResEntry, node string, v any) {
	nodeResMu.Lock()
	defer nodeResMu.Unlock()
	m[node] = nodeResEntry{at: time.Now(), val: v}
}

// overview 仪表盘单机概览：第一个在线节点 + 全部 VM 摘要。
func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	nodes, err := s.pve.GetNodes()
	if err != nil {
		s.fail(w, r, "查询总览", "", err)
		return
	}
	vms, err := s.pve.GetVMs()
	if err != nil {
		s.fail(w, r, "查询总览", "", err)
		return
	}
	node := s.pickNode(r, nodes)
	if node == nil {
		writeErr(w, 502, "没有可用的 PVE 节点")
		return
	}
	// 面板按「当前节点」分区：只统计和列出这个节点上的虚拟机
	var mine []pve.VM
	var running int
	for _, v := range vms {
		if v.Node != "" && v.Node != node.Node {
			continue
		}
		mine = append(mine, v)
		if v.Status == "running" {
			running++
		}
	}
	// 新建的机器排前面：VMID 大的先显示，找刚建的机器不用翻到底
	sort.Slice(mine, func(i, j int) bool { return mine[i].VMID > mine[j].VMID })
	writeOK(w, map[string]any{
		"node":      node,
		"nodeIp":    s.nodeIP(node.Node),
		"vmTotal":   len(mine),
		"vmRunning": running,
		"vmStopped": len(mine) - running,
		"vms":       mine,
	})
}

// primaryNode 默认节点 = 面板 API 入口那台（cfg.PVE.URL 里的 IP）。
// 节点清单按名字排序，改名/加节点后顺序会变，靠「第一个在线」决定默认节点会漂。
func (s *Server) primaryNode(nodes []pve.Node) *pve.Node {
	host := ""
	if u, err := url.Parse(s.cfg.PVE.URL); err == nil {
		host = u.Hostname()
	}
	if host != "" {
		for i := range nodes {
			if nodes[i].Status != "online" {
				continue
			}
			if s.nodeIP(nodes[i].Node) == host {
				return &nodes[i]
			}
		}
	}
	for i := range nodes {
		if nodes[i].Status == "online" {
			return &nodes[i]
		}
	}
	if len(nodes) > 0 {
		return &nodes[0]
	}
	return nil
}

// panelNodeCookie 记住"当前节点"。集群共用一套 API 凭据，切节点只换筛选对象，不换连接。
const panelNodeCookie = "panel_node"

// pickNode 解析当前节点：Cookie 指定的节点仍在集群内就用它，否则退回主节点。
func (s *Server) pickNode(r *http.Request, nodes []pve.Node) *pve.Node {
	if r != nil {
		if ck, err := r.Cookie(panelNodeCookie); err == nil && ck.Value != "" {
			for i := range nodes {
				if nodes[i].Node == ck.Value {
					return &nodes[i]
				}
			}
		}
	}
	return s.primaryNode(nodes)
}

// curNode 取当前节点的名字（只需要名字的处理器用）。
func (s *Server) curNode(r *http.Request) (string, error) {
	nodes, err := s.pve.GetNodes()
	if err != nil {
		return "", err
	}
	n := s.pickNode(r, nodes)
	if n == nil {
		return "", fmt.Errorf("没有可用的 PVE 节点")
	}
	return n.Node, nil
}

// handleSetNode POST /api/node —— 切换当前节点（写 Cookie，浏览器之后所有请求自动带上）。
func (s *Server) handleSetNode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Node string `json:"node"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Node == "" {
		writeErr(w, 400, "缺少节点名")
		return
	}
	nodes, err := s.pve.GetNodes()
	if err != nil {
		s.fail(w, r, "切换节点", req.Node, err)
		return
	}
	for _, n := range nodes {
		if n.Node != req.Node {
			continue
		}
		http.SetCookie(w, &http.Cookie{Name: panelNodeCookie, Value: n.Node, Path: "/",
			MaxAge: 365 * 24 * 3600, SameSite: http.SameSiteLaxMode})
		s.recordAudit(w, r, "切换节点", n.Node, "")
		writeOK(w, map[string]any{"node": n.Node})
		return
	}
	writeErr(w, 404, "集群里没有这个节点")
}

// nodeVersion 取节点 PVE 大版本（9.0 / 9.1）。集群跨节点代理该接口在版本不一致时会 596，
// 所以直连目标节点；版本只有升级才变，按 nodeResTTL 缓存。
func (s *Server) nodeVersion(node string) string {
	if v := nodeResGet(nodeVerCache, node); v != nil {
		return v.(string)
	}
	ver := ""
	if m, err := s.pve.GetVersionAt(s.apiBase(node), node); err == nil {
		// /nodes/{n}/version 给 release=9.1、version=9.1.1，表格里按大版本对比更直观
		if r, ok := m["release"].(string); ok && r != "" {
			ver = r
		} else if v, ok := m["version"].(string); ok {
			ver = v
		}
	}
	if ver != "" {
		nodeResPut(nodeVerCache, node, ver)
	}
	return ver
}

// apiBase 直连节点 API 的根地址（端口取配置 URL 的，缺省 8006）。
func (s *Server) apiBase(node string) string {
	port := "8006"
	if u, err := url.Parse(s.cfg.PVE.URL); err == nil && u.Port() != "" {
		port = u.Port()
	}
	return "https://" + s.nodeHost(node, port)
}

// 节点状态 / 节点时序 / 虚机时序：一律直连目标节点。
// 让入口节点（20.92）代理另一台节点时，两节点 PVE 版本不一致（9.0 对 9.1）会返回 "PVE API 596"，
// 表现为首页「PVE 版本 / CPU 型号 / 根分区」全是 —、趋势图空、监控页缺数。
func (s *Server) nodeStatus(node string) (map[string]any, error) {
	return s.pve.GetNodeStatusAt(s.apiBase(node), node)
}

func (s *Server) nodeRRD(node, timeframe, cf string) ([]map[string]any, error) {
	return s.pve.GetRRDDataAt(s.apiBase(node), node, timeframe, cf)
}

func (s *Server) vmRRD(node string, vmid int, timeframe, cf string) ([]map[string]any, error) {
	return s.pve.GetVMRRDDataAt(s.apiBase(node), node, vmid, timeframe, cf)
}

// validNode 校验路径里的节点名：PVE 节点名就是主机名，只允许字母数字与 - _ .
// 节点名会被拼进 PVE 的 API 路径，不校验等于把路径拼接交给调用方。
func validNode(node string) bool { return safeNameRe.MatchString(node) }

func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	nodes, err := s.pve.GetNodes()
	if err != nil {
		s.fail(w, r, "查询节点", "", err)
		return
	}
	type nodeRow struct {
		pve.Node
		IP      string `json:"ip"`
		Version string `json:"pveVersion"`
	}
	rows := make([]nodeRow, 0, len(nodes))
	for _, n := range nodes {
		rows = append(rows, nodeRow{Node: n, IP: s.nodeIP(n.Node), Version: s.nodeVersion(n.Node)})
	}
	writeOK(w, rows)
}

func (s *Server) handleNodeVersion(w http.ResponseWriter, r *http.Request) {
	node := r.PathValue("node")
	if !validNode(node) {
		writeErr(w, 400, "节点名不合法")
		return
	}
	// 直连节点取，避免入口节点代理时因版本不一致报 596
	v, err := s.pve.GetVersionAt(s.apiBase(node), node)
	if err != nil {
		s.fail(w, r, "查询版本", node, err)
		return
	}
	writeOK(w, v)
}

func (s *Server) handleVMs(w http.ResponseWriter, r *http.Request) {
	vms, err := s.pve.GetVMs()
	if err != nil {
		s.fail(w, r, "查询虚拟机列表", "", err)
		return
	}
	// 列表按当前节点过滤：另一台节点的机器请在右上角切过去看
	if r.URL.Query().Get("all") != "1" {
		if node, err := s.curNode(r); err == nil {
			var mine []pve.VM
			for _, v := range vms {
				if v.Node == "" || v.Node == node {
					mine = append(mine, v)
				}
			}
			vms = mine
		}
	}
	// 新建的机器排前面（VMID 大的先显示）
	sort.Slice(vms, func(i, j int) bool { return vms[i].VMID > vms[j].VMID })
	writeOK(w, vms)
}

func (s *Server) handleNodeStorage(w http.ResponseWriter, r *http.Request) {
	node := r.PathValue("node")
	if !validNode(node) {
		writeErr(w, 400, "节点名不合法")
		return
	}
	if v := nodeResGet(storeCache, node); v != nil {
		writeOK(w, v)
		return
	}
	stores, err := s.pve.GetNodeStorageByContent(node, "")
	if err != nil {
		s.fail(w, r, "查询存储池", node, err)
		return
	}
	// PVE 列表接口不返回容量，各存储池 status 互不依赖，并发补齐
	var wg sync.WaitGroup
	for i := range stores {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			st, err := s.pve.GetStorageStatus(node, stores[i].Storage)
			if err != nil {
				return
			}
			if v, ok := st["total"].(float64); ok {
				stores[i].MaxDisk = int64(v)
			}
			if v, ok := st["used"].(float64); ok {
				stores[i].Disk = int64(v)
			}
		}(i)
	}
	wg.Wait()
	nodeResPut(storeCache, node, stores)
	writeOK(w, stores)
}

// handleNodeStatus 节点详细状态（CPU 型号/内核/负载/SWAP/根分区等）。
func (s *Server) handleNodeStatus(w http.ResponseWriter, r *http.Request) {
	node := r.PathValue("node")
	if !validNode(node) {
		writeErr(w, 400, "节点名不合法")
		return
	}
	st, err := s.nodeStatus(node)
	if err != nil {
		s.fail(w, r, "查询节点状态", node, err)
		return
	}
	writeOK(w, st)
}

func (s *Server) handleVMDetail(w http.ResponseWriter, r *http.Request) {
	vmid, _ := strconv.Atoi(r.PathValue("vmid"))
	vms, err := s.pve.GetVMs()
	if err != nil {
		s.fail(w, r, "查询虚拟机", strconv.Itoa(vmid), err)
		return
	}
	var vm *pve.VM
	for i := range vms {
		if vms[i].VMID == vmid {
			vm = &vms[i]
			break
		}
	}
	if vm == nil {
		writeErr(w, 404, "虚拟机不存在")
		return
	}
	cfgData, _ := s.pve.GetVMConfig(vm.Node, vmid) // 配置失败不阻塞
	writeOK(w, map[string]any{"vm": vm, "config": cfgData})
}

func (s *Server) handleVMSnapshots(w http.ResponseWriter, r *http.Request) {
	vmid, _ := strconv.Atoi(r.PathValue("vmid"))
	vms, err := s.pve.GetVMs()
	if err != nil {
		s.fail(w, r, "查询快照", strconv.Itoa(vmid), err)
		return
	}
	var node string
	for _, v := range vms {
		if v.VMID == vmid {
			node = v.Node
			break
		}
	}
	if node == "" {
		writeErr(w, 404, "虚拟机不存在")
		return
	}
	snaps, err := s.pve.GetSnapshots(node, vmid)
	if err != nil {
		s.fail(w, r, "查询快照", strconv.Itoa(vmid), err)
		return
	}
	writeOK(w, snaps)
}

func (s *Server) handleISO(w http.ResponseWriter, r *http.Request) {
	nodes, err := s.pve.GetNodes()
	if err != nil || len(nodes) == 0 {
		s.fail(w, r, "查询镜像", "", errOr("无可用节点", err))
		return
	}
	node := s.pickNode(r, nodes)
	if node == nil {
		writeErr(w, 502, "没有可用的 PVE 节点")
		return
	}
	// ?node= 让虚拟机详情页按「VM 所在节点」列镜像（当前节点可能不是它）
	if q := r.URL.Query().Get("node"); q != "" {
		if !validNode(q) {
			writeErr(w, 400, "节点名不合法")
			return
		}
		for i := range nodes {
			if nodes[i].Node == q {
				node = &nodes[i]
			}
		}
	}
	stores, err := s.pve.GetNodeStorage(node.Node)
	if err != nil {
		s.fail(w, r, "查询存储", node.Node, err)
		return
	}
	type isoItem struct {
		pve.ContentItem
		Storage string `json:"storage"`
	}
	var out []isoItem
	for _, st := range stores {
		items, err := s.pve.GetStorageContent(node.Node, st.Storage, "iso")
		if err != nil {
			continue // 个别存储不支持 iso 内容
		}
		for _, it := range items {
			out = append(out, isoItem{ContentItem: it, Storage: st.Storage})
		}
	}
	writeOK(w, out)
}

// handleAudit 审计日志分页：?page=1&size=20&keyword=&result=成功|失败
func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	size, _ := strconv.Atoi(q.Get("size"))
	if size <= 0 {
		size = 20
	}
	if size > 200 {
		size = 200
	}
	entries, total, err := s.audit.List(page, size, q.Get("keyword"), q.Get("result"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if entries == nil {
		entries = []store.AuditEntry{}
	}
	writeOK(w, map[string]any{
		"items": entries,
		"total": total,
		"page":  page,
		"size":  size,
	})
}

func errOr(msg string, err error) error {
	if err != nil {
		return err
	}
	return &apiMsg{msg}
}

type apiMsg struct{ s string }

func (m *apiMsg) Error() string { return m.s }
