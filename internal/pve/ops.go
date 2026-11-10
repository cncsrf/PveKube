// 写操作封装：创建/删除/快照/配置调整/迁移/物理磁盘/备份列表。
// 均为 PVE 原生 API 的薄封装，参数校验在 api 层完成。
package pve

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// VNCProxyInfo 创建控制台代理的返回。
// Port 在不同 PVE 版本中可能返回字符串或数字，用 json.Number 兼容。
type VNCProxyInfo struct {
	Port   json.Number `json:"port"`
	Ticket string      `json:"ticket"`
	UPID   string      `json:"upid"`
}

// VNCProxy 为运行中的虚拟机创建 VNC 代理（websocket=1），票据有效期约 30 秒。
func (c *Client) VNCProxy(node string, vmid int) (*VNCProxyInfo, error) {
	f := url.Values{"websocket": {"1"}}
	b, err := c.post(fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/vncproxy", node, vmid), f)
	if err != nil {
		return nil, err
	}
	var info VNCProxyInfo
	if err := decodeJSON(b, &info); err != nil {
		return nil, err
	}
	if info.Ticket == "" {
		return nil, fmt.Errorf("vncproxy 响应异常（缺少 ticket），请确认虚拟机正在运行后重试")
	}
	return &info, nil
}

// VNCProxyAt 在指定节点上创建 VNC 代理。
// VNC 票据与节点上的 qemu 进程绑定：经集群转发（打 20.92 的 API 建 pve 上的票据）
// 拿到的 ticket 拿到目标节点上握手会被直接断开，所以必须直连该节点。
func (c *Client) VNCProxyAt(baseURL, node string, vmid int) (*VNCProxyInfo, error) {
	f := url.Values{"websocket": {"1"}}
	b, err := c.postAt(baseURL, fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/vncproxy", node, vmid), f)
	if err != nil {
		return nil, err
	}
	var info VNCProxyInfo
	if err := decodeJSON(b, &info); err != nil {
		return nil, err
	}
	if info.Ticket == "" {
		return nil, fmt.Errorf("vncproxy 响应异常（缺少 ticket），请确认虚拟机正在运行后重试")
	}
	return &info, nil
}

// CreateVM 创建虚拟机，返回任务 UPID。params 为最终下发给 PVE 的参数。
func (c *Client) CreateVM(node string, params url.Values) (string, error) {
	b, err := c.post(fmt.Sprintf("/api2/json/nodes/%s/qemu", node), params)
	if err != nil {
		return "", err
	}
	return upidOf(b)
}

// DeleteVM 删除虚拟机（purge 同时清除备份/复制等关联资源）。
// 不传 destroy-unreferenced-disks：该参数会让 PVE 扫描所有 images 存储找「同 vm-<id>-* 的游离磁盘」，
// 只要集群里有一个不可用的存储（例如 VG 不在某节点上），qmdestroy 就会直接报
// "no such logical volume XXX" 而整个删除失败，连配置都删不掉（2026-11-10 实测）。
// 配置里引用的磁盘 qmdestroy 本来就会一起释放，代价只是可能留下个别已 detach 的游离盘。
func (c *Client) DeleteVM(node string, vmid int, purge bool) (string, error) {
	q := url.Values{}
	if purge {
		q.Set("purge", "1")
	}
	b, err := c.del(fmt.Sprintf("/api2/json/nodes/%s/qemu/%d?%s", node, vmid, q.Encode()))
	if err != nil {
		return "", err
	}
	return upidOf(b)
}

// SnapshotCreate 拍摄快照。
func (c *Client) SnapshotCreate(node string, vmid int, name, desc string, includeRam bool) (string, error) {
	f := url.Values{"snapname": {name}}
	if desc != "" {
		f.Set("description", desc)
	}
	if includeRam {
		f.Set("vmstate", "1")
	}
	b, err := c.post(fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/snapshot", node, vmid), f)
	if err != nil {
		return "", err
	}
	return upidOf(b)
}

// SnapshotDelete 删除快照。
func (c *Client) SnapshotDelete(node string, vmid int, name string) (string, error) {
	b, err := c.del(fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/snapshot/%s", node, vmid, name))
	if err != nil {
		return "", err
	}
	return upidOf(b)
}

// SnapshotRollback 回滚快照（要求 VM 关机，PVE 对运行中的 VM 会拒绝部分场景）。
func (c *Client) SnapshotRollback(node string, vmid int, name string) (string, error) {
	b, err := c.post(fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/snapshot/%s/rollback", node, vmid, name), nil)
	if err != nil {
		return "", err
	}
	return upidOf(b)
}

// UpdateVMConfig 增量更新配置。
func (c *Client) UpdateVMConfig(node string, vmid int, params url.Values) (string, error) {
	b, err := c.put(fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/config", node, vmid), params)
	if err != nil {
		return "", err
	}
	return upidOf(b)
}

// BackupVM 发起备份（vzdump），返回任务 UPID。
// mode: snapshot（运行中在线备份，默认）/ suspend / stop；compress: zstd / gzip / 0（不压缩）。
func (c *Client) BackupVM(node string, vmid int, storage, mode, compress, notes string) (string, error) {
	f := url.Values{"vmid": {fmt.Sprintf("%d", vmid)}}
	if storage != "" {
		f.Set("storage", storage)
	}
	if mode == "" {
		mode = "snapshot"
	}
	f.Set("mode", mode)
	if compress != "" && compress != "0" {
		f.Set("compress", compress)
	}
	if notes != "" {
		f.Set("notes-template", notes)
	}
	b, err := c.post(fmt.Sprintf("/api2/json/nodes/%s/vzdump", node), f)
	if err != nil {
		return "", err
	}
	return upidOf(b)
}

// MigrateVM 迁移虚拟机。
func (c *Client) MigrateVM(node string, vmid int, target string, online bool) (string, error) {
	f := url.Values{"target": {target}}
	if online {
		f.Set("online", "1")
		f.Set("with-local-disks", "1")
	}
	b, err := c.post(fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/migrate", node, vmid), f)
	if err != nil {
		return "", err
	}
	return upidOf(b)
}

// MigrateCheck 迁移预检（PVE 的 migrate 预检接口，GET）。
func (c *Client) MigrateCheck(node string, vmid int, target string) (*MigrateCheckResult, error) {
	q := url.Values{"target": {target}}
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/migrate", node, vmid), q)
	if err != nil {
		return nil, err
	}
	var r MigrateCheckResult
	if err := decodeJSON(b, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// MigrateCheckResult 预检结果里面板用得到的部分。
type MigrateCheckResult struct {
	AllowedNodes    []string       `json:"allowed_nodes"`
	NotAllowedNodes map[string]any `json:"not_allowed_nodes"`
	Running         int            `json:"running"`
	LocalDisks      []MigrateDisk  `json:"local_disks"`
}

// MigrateDisk 预检里的本地磁盘条目（PVE 用 0/1 表示布尔）。
type MigrateDisk struct {
	VolID    string         `json:"volid"`
	Drive    string         `json:"drivename"`
	CDROM    int            `json:"cdrom"`
	Shared   int            `json:"shared"`
	Attached int            `json:"is_attached"`
	SnapRefs map[string]any `json:"referenced_in_snapshot"`
}

// Blockers 列出「预检数据里已能看出、但 PVE 要等任务执行时才报错」的阻塞项。
// 这两类 2026-11-10 在 vm 111 上实测过：任务下发成功、2 秒后 abort，面板却记了「成功」。
//  1. 光驱挂着本地存储的 ISO → can't migrate local disk: local cdrom image
//  2. 本地磁盘被快照引用 + 在线迁移 → online storage migration not possible if non-replicated snapshot exists
func (r *MigrateCheckResult) Blockers(target string, online bool) []string {
	var out []string
	if r == nil {
		return out
	}
	if len(r.AllowedNodes) > 0 && !containsStr(r.AllowedNodes, target) {
		out = append(out, fmt.Sprintf("目标节点 %s 在当前状态下不允许接收该虚拟机", target))
	}
	for _, d := range r.LocalDisks {
		if d.Attached == 0 || d.VolID == "" || d.VolID == "none" || d.Shared == 1 {
			continue // 未挂载 / 空光驱 / 共享存储都不影响迁移
		}
		if d.CDROM == 1 {
			out = append(out, fmt.Sprintf("光驱（%s）挂着本地存储的镜像 %s，跨节点迁移搬不动本地光盘，请先在「挂载光盘」里弹出", d.Drive, d.VolID))
			continue
		}
		if online && len(d.SnapRefs) > 0 {
			out = append(out, fmt.Sprintf("本地磁盘 %s 已被快照 %s 引用，PVE 不支持带快照的在线磁盘迁移，请先删除快照或关机后再迁移",
				d.VolID, strings.Join(snapNames(d.SnapRefs), "、")))
		}
	}
	return out
}

func snapNames(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func containsStr(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// PhysicalDisk 物理磁盘。
type PhysicalDisk struct {
	Device     string `json:"devpath"`
	Model      string `json:"model"`
	Serial     string `json:"serial"`
	Size       int64  `json:"size"`
	Type       string `json:"type"`
	Health     string `json:"health"`
	Wearout    string `json:"wearout"`
	Used       string `json:"used"`
	Vendor     string `json:"vendor"`
	RPM        int    `json:"rpm"`
}

// GetPhysicalDisks 节点物理磁盘列表。
func (c *Client) GetPhysicalDisks(node string) ([]PhysicalDisk, error) {
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/disks/list", node), nil)
	if err != nil {
		return nil, err
	}
	var disks []PhysicalDisk
	if err := decodeJSON(b, &disks); err != nil {
		return nil, err
	}
	sort.Slice(disks, func(i, j int) bool { return disks[i].Device < disks[j].Device })
	return disks, nil
}

// ListBackups 指定存储上的备份文件（按 VMID 过滤，vmid<=0 表示全部）。
func (c *Client) ListBackups(node, store string, vmid int) ([]ContentItem, error) {
	items, err := c.GetStorageContent(node, store, "backup")
	if err != nil {
		return nil, err
	}
	if vmid <= 0 {
		return items, nil
	}
	var out []ContentItem
	prefix := fmt.Sprintf("vzdump-qemu-%d-", vmid) // nolint:unused-arg
	for _, it := range items {
		if len(it.Volid) > 0 && containsSub(it.Volid, prefix) {
			out = append(out, it)
		}
	}
	return out, nil
}

// GetStoresByContent 返回支持指定内容类型的存储名列表。
func (c *Client) GetStoresByContent(node, content string) ([]string, error) {
	stores, err := c.GetNodeStorageByContent(node, content)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, s := range stores {
		if s.Enabled == 1 && s.Active == 1 {
			names = append(names, s.Storage)
		}
	}
	return names, nil
}

func upidOf(b []byte) (string, error) {
	// decodeJSON 已解包 "data"，这里直接接收字符串形式的 UPID
	var d string
	if err := decodeJSON(b, &d); err != nil {
		return "", err
	}
	return d, nil
}

func containsSub(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
