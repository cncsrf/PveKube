// PVE 资源封装：节点、虚拟机（QEMU）、存储、ISO、监控数据、任务。
package pve

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Node 节点（cluster/resources 中 type=node 的条目）。
type Node struct {
	Node        string  `json:"node"`
	Status      string  `json:"status"`
	CPU         float64 `json:"cpu"`
	MaxCPU      int     `json:"maxcpu"`
	Mem         int64   `json:"mem"`
	MaxMem      int64   `json:"maxmem"`
	Disk        int64   `json:"disk"`
	MaxDisk     int64   `json:"maxdisk"`
	Uptime      int64   `json:"uptime"`
	PVERuntime  string  `json:"pveversion,omitempty"`
	Level       string  `json:"level,omitempty"`
}

// VM 虚拟机（cluster/resources 中 type=qemu 的条目）。
type VM struct {
	VMID    int     `json:"vmid"`
	Name    string  `json:"name"`
	Node    string  `json:"node"`
	Status  string  `json:"status"`
	CPU     float64 `json:"cpu"`
	MaxCPU  int     `json:"maxcpu"`
	Mem     int64   `json:"mem"`
	MaxMem  int64   `json:"maxmem"`
	Disk    int64   `json:"disk"`
	MaxDisk int64   `json:"maxdisk"`
	Uptime  int64   `json:"uptime"`
	Tags    string  `json:"tags,omitempty"`
	Agent   int     `json:"agent,omitempty"`
	NetIn   int64   `json:"netin"`
	NetOut  int64   `json:"netout"`
}

// GetNodes 返回全部在线节点，节点名升序。
func (c *Client) GetNodes() ([]Node, error) {
	b, err := c.get("/api2/json/cluster/resources", nil)
	if err != nil {
		return nil, err
	}
	var items []struct {
		Node
		Type string `json:"type"`
	}
	if err := decodeJSON(b, &items); err != nil {
		return nil, err
	}
	var nodes []Node
	for _, it := range items {
		if it.Type == "node" {
			nodes = append(nodes, it.Node)
		}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Node < nodes[j].Node })
	return nodes, nil
}

// GetVMs 返回全部 QEMU 虚拟机，VMID 升序。
func (c *Client) GetVMs() ([]VM, error) {
	b, err := c.get("/api2/json/cluster/resources", nil)
	if err != nil {
		return nil, err
	}
	var items []struct {
		VM
		Type string `json:"type"`
	}
	if err := decodeJSON(b, &items); err != nil {
		return nil, err
	}
	var vms []VM
	for _, it := range items {
		if it.Type == "qemu" {
			vms = append(vms, it.VM)
		}
	}
	sort.Slice(vms, func(i, j int) bool { return vms[i].VMID < vms[j].VMID })
	return vms, nil
}

// GetVMConfig 虚拟机硬件配置。
func (c *Client) GetVMConfig(node string, vmid int) (map[string]any, error) {
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/config", node, vmid), nil)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, decodeJSON(b, &m)
}

// GetVMStatus 虚拟机运行状态（含 IP 等 guest agent 信息之外的原始字段）。
func (c *Client) GetVMStatus(node string, vmid int) (map[string]any, error) {
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/status/current", node, vmid), nil)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, decodeJSON(b, &m)
}

// VmStart/Stop/Reboot 下发电源操作，返回任务 UPID。
func (c *Client) VmStart(node string, vmid int) (string, error) {
	return c.vmTask(node, vmid, "start")
}
// VmShutdown 是「软关机」：向客户机发 ACPI 关机信号，等系统自己关（PVE 的 停止=断电）。
func (c *Client) VmShutdown(node string, vmid int) (string, error) {
	return c.vmTask(node, vmid, "shutdown")
}
func (c *Client) VmStop(node string, vmid int) (string, error) {
	return c.vmTask(node, vmid, "stop")
}
func (c *Client) VmReboot(node string, vmid int) (string, error) {
	return c.vmTask(node, vmid, "reboot")
}

func (c *Client) vmTask(node string, vmid int, action string) (string, error) {
	b, err := c.post(fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/status/%s", node, vmid, action), nil)
	if err != nil {
		return "", err
	}
	// decodeJSON 已解包 {"data": ...}，这里直接接收字符串形式的 UPID；
	// 早期版本又套了一层 struct{Data string}，导致 "cannot unmarshal string into ..."
	return upidOf(b)
}

// GetTaskStatus 轮询任务执行状态。
func (c *Client) GetTaskStatus(node, upid string) (map[string]any, error) {
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/tasks/%s/status", node, upid), nil)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, decodeJSON(b, &m)
}

// GetTaskLog 读取任务日志文本（尾部 limit 行），任务失败时用来还原真实原因。
func (c *Client) GetTaskLog(node, upid string, limit int) ([]string, error) {
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/tasks/%s/log", node, upid), q)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		T string `json:"t"`
	}
	if err := decodeJSON(b, &rows); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.T)
	}
	return out, nil
}

// Snapshot 轻量结构。
type Snapshot struct {
	Name    string `json:"name"`
	Desc    string `json:"description"`
	VMState int    `json:"vmstate"`
	SnapTime int64 `json:"snaptime"`
	Parent  string `json:"parent,omitempty"`
}

func (c *Client) GetSnapshots(node string, vmid int) ([]Snapshot, error) {
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/snapshot", node, vmid), nil)
	if err != nil {
		return nil, err
	}
	var snaps []Snapshot
	if err := decodeJSON(b, &snaps); err != nil {
		return nil, err
	}
	// 过滤 YouAreHere 占位
	var out []Snapshot
	for _, s := range snaps {
		if s.Name != "current" {
			out = append(out, s)
		}
	}
	return out, nil
}

// Storage 存储池。
type Storage struct {
	Storage  string `json:"storage"`
	Content  string `json:"content"`
	Type     string `json:"type"`
	Enabled  int    `json:"enabled"`
	Active   int    `json:"active"`
	Disk     int64  `json:"disk"`
	MaxDisk  int64  `json:"maxdisk"`
	Node     string `json:"node,omitempty"`
	Pluggin  string `json:"plugintype,omitempty"`
}

func (c *Client) GetNodeStorage(node string) ([]Storage, error) {
	return c.GetNodeStorageByContent(node, "iso")
}

// GetNodeStorageByContent 按内容类型过滤存储池；content 传空返回全部。
func (c *Client) GetNodeStorageByContent(node, content string) ([]Storage, error) {
	q := url.Values{}
	if content != "" {
		q.Set("content", content)
	}
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/storage", node), q)
	if err != nil {
		return nil, err
	}
	var st []Storage
	return st, decodeJSON(b, &st)
}

// StorageContent 存储内容条目（ISO / 备份）。
type ContentItem struct {
	Volid   string `json:"volid"`
	Content string `json:"content"`
	Size    int64  `json:"size"`
	Filename string `json:"filename,omitempty"`
	Ctime   int64  `json:"ctime"`
}

func (c *Client) GetStorageContent(node, store, content string) ([]ContentItem, error) {
	q := url.Values{"content": {content}}
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/storage/%s/content", node, store), q)
	if err != nil {
		return nil, err
	}
	var items []ContentItem
	return items, decodeJSON(b, &items)
}

// RRDData 监控时序。
func (c *Client) GetRRDData(node, timeframe, cf string) ([]map[string]any, error) {
	q := url.Values{"timeframe": {timeframe}, "cf": {cf}}
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/rrddata", node), q)
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	return rows, decodeJSON(b, &rows)
}

// GetRRDDataAt 直连指定节点取节点时序（同 GetVersionAt：入口节点代理跨版本节点会 596）。
func (c *Client) GetRRDDataAt(baseURL, node, timeframe, cf string) ([]map[string]any, error) {
	q := url.Values{"timeframe": {timeframe}, "cf": {cf}}
	b, err := c.doBase(baseURL, http.MethodGet, fmt.Sprintf("/api2/json/nodes/%s/rrddata", node), q, nil)
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	return rows, decodeJSON(b, &rows)
}

// GetVMRRDData 虚拟机监控时序。
func (c *Client) GetVMRRDData(node string, vmid int, timeframe, cf string) ([]map[string]any, error) {
	q := url.Values{"timeframe": {timeframe}, "cf": {cf}}
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/rrddata", node, vmid), q)
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	return rows, decodeJSON(b, &rows)
}

// GetVMRRDDataAt 直连指定节点取虚机时序。
func (c *Client) GetVMRRDDataAt(baseURL, node string, vmid int, timeframe, cf string) ([]map[string]any, error) {
	q := url.Values{"timeframe": {timeframe}, "cf": {cf}}
	b, err := c.doBase(baseURL, http.MethodGet, fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/rrddata", node, vmid), q, nil)
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	return rows, decodeJSON(b, &rows)
}

// GetVersion PVE 版本信息。
func (c *Client) GetVersion(node string) (map[string]any, error) {
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/version", node), nil)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, decodeJSON(b, &m)
}

// GetVersionAt 直连指定节点的 API 根地址取版本。
// 集群里让入口节点代理 /nodes/{n}/version 时，两节点 PVE 版本不一致（如 9.0 对 9.1）
// 会直接返回 596，所以和 VNC 一样改成直连目标节点。
func (c *Client) GetVersionAt(baseURL, node string) (map[string]any, error) {
	b, err := c.doBase(baseURL, http.MethodGet, fmt.Sprintf("/api2/json/nodes/%s/version", node), nil, nil)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, decodeJSON(b, &m)
}

// GetNodeStatus 节点详细状态：CPU 型号/内核/负载/SWAP/根分区/KSM 等。
func (c *Client) GetNodeStatus(node string) (map[string]any, error) {
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/status", node), nil)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, decodeJSON(b, &m)
}

// GetNodeStatusAt 直连指定节点取节点状态（CPU 型号 / 根分区 / 负载都靠它，跨版本代理会 596）。
func (c *Client) GetNodeStatusAt(baseURL, node string) (map[string]any, error) {
	b, err := c.doBase(baseURL, http.MethodGet, fmt.Sprintf("/api2/json/nodes/%s/status", node), nil, nil)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, decodeJSON(b, &m)
}

// GetStorageStatus 存储池容量（PVE 的 /storage 列表接口不返回用量，需逐个查 status）。
func (c *Client) GetStorageStatus(node, store string) (map[string]any, error) {
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/storage/%s/status", node, store), nil)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, decodeJSON(b, &m)
}

// toFloat 把 PVE 返回的数字/字符串字段统一转 float64（接口对数值类型不严格）。
func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	}
	return 0, false
}

// SensorReading 单条温度传感器读数（°C）。
type SensorReading struct {
	Label   string  `json:"label"`
	Temp    float64 `json:"temp"`
	Warning string  `json:"warning"`
}

// GetNodeSensors 读取节点硬件传感器（lm-sensors）。PVE 不同版本返回结构略有差异，做容错解析；不可用时由调用方降级处理。
func (c *Client) GetNodeSensors(node string) ([]SensorReading, error) {
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/sensors", node), nil)
	if err != nil {
		return nil, err
	}
	var raw []map[string]any
	if err := decodeJSON(b, &raw); err != nil {
		return nil, err
	}
	var out []SensorReading
	for _, board := range raw {
		boardName := fmt.Sprintf("%v", board["board"])
		sens, ok := board["sensors"].([]any)
		if !ok {
			continue
		}
		for _, s := range sens {
			m, ok := s.(map[string]any)
			if !ok {
				continue
			}
			t, ok := toFloat(m["temp"])
			if !ok {
				continue
			}
			if t > 200 { // 防御：某些版本返回毫摄氏度
				t /= 1000
			}
			label := fmt.Sprintf("%v", m["label"])
			if label == "" || label == "<nil>" {
				label = fmt.Sprintf("%v", m["text"])
			}
			if label == "" || label == "<nil>" {
				label = boardName
			}
			out = append(out, SensorReading{Label: label, Temp: t, Warning: fmt.Sprintf("%v", m["warning"])})
		}
	}
	return out, nil
}

// DiskInfo 物理磁盘信息（来自 /nodes/{node}/disks/list）。
type DiskInfo struct {
	DevPath string `json:"devpath"`
	Model   string `json:"model"`
	Size    int64  `json:"size"`
	Type    string `json:"type"`
	Health  string `json:"health"`
	Serial  string `json:"serial"`
	Wearout string `json:"wearout"`
	Used    string `json:"used"`
}

// GetNodeDisks 物理磁盘列表（含型号、容量、健康、磨损度）。
func (c *Client) GetNodeDisks(node string) ([]DiskInfo, error) {
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/disks/list", node), nil)
	if err != nil {
		return nil, err
	}
	var disks []DiskInfo
	if err := decodeJSON(b, &disks); err != nil {
		return nil, err
	}
	return disks, nil
}
