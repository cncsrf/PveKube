// 虚拟机写操作与扩展信息接口。
// 安全约定：快照名/存储名等拼进 URL 的参数统一经 sanitize 校验（字母数字与 - _ .）。
package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"pvekube/internal/pve"
	"pvekube/internal/store"
)

var safeNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_\-.]{0,63}$`)

// 网卡设备名（net0 / net1 …）
var netDevRe = regexp.MustCompile(`^net\d+$`)

// PVE 标签仅允许字母数字与 _ + . -（不支持中文），输入按分隔符拆分后逐个校验、丢弃非法项
var tagRe = regexp.MustCompile(`^[A-Za-z0-9_+.\-]{1,40}$`)

func sanitizeTags(s string) string {
	var out []string
	for _, t := range regexp.MustCompile(`[;,.，,、\s]+`).Split(s, -1) {
		if t == "" {
			continue
		}
		if tagRe.MatchString(t) {
			out = append(out, t)
		}
	}
	return strings.Join(out, ",")
}

func sanitizeName(s, what string) error {
	if !safeNameRe.MatchString(s) {
		return fmt.Errorf("%s 含非法字符", what)
	}
	return nil
}

// ---- 创建 / 删除 ----

type createVMReq struct {
	Name     string `json:"name"`
	VMID     int    `json:"vmid"`
	Cores    int    `json:"cores"`
	MemoryMB int    `json:"memoryMB"`
	DiskGB   int    `json:"diskGB"`
	Storage  string `json:"storage"`
	ISO      string `json:"iso"`   // volid，如 local:iso/xxx.iso；可为空
	Bridge   string `json:"bridge"`
	OSType   string `json:"ostype"` // l26 / win11 / win2022 ...
	BIOS     string `json:"bios"`   // seabios / ovmf
	Machine  string `json:"machine"`
	Tags     string `json:"tags"`
	Onboot   bool   `json:"onboot"`
	// Agent 用指针：请求未带该字段时默认开启 QEMU Guest Agent（前端默认也是开启）
	Agent    *bool  `json:"agent"`
	StartAfter bool `json:"startAfter"`
}

func (s *Server) handleVMCreate(w http.ResponseWriter, r *http.Request) {
	var req createVMReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.Name == "" || req.Cores <= 0 || req.MemoryMB <= 0 || req.DiskGB <= 0 {
		writeErr(w, 400, "名称 / CPU / 内存 / 磁盘大小为必填项")
		return
	}
	if err := sanitizeName(req.Name, "虚拟机名称"); err != nil {
		writeErr(w, 400, err.Error())
		return
	}

	node, err := s.curNode(r)
	if err != nil {
		s.fail(w, r, "创建虚拟机", req.Name, err)
		return
	}

	// VMID 未指定时自动分配（取现有最大 +1，从 100 起）
	if req.VMID <= 0 {
		vms, _ := s.pve.GetVMs()
		max := 99
		for _, v := range vms {
			if v.VMID > max {
				max = v.VMID
			}
		}
		req.VMID = max + 1
	}

	p := url.Values{}
	p.Set("vmid", strconv.Itoa(req.VMID))
	p.Set("name", req.Name)
	p.Set("cores", strconv.Itoa(req.Cores))
	p.Set("memory", strconv.Itoa(req.MemoryMB))
	p.Set("sockets", "1")
	storage := req.Storage
	if storage == "" {
		// 默认取支持磁盘镜像且启用的存储，优先块设备类（lvmthin/zfspool/lvm/rbd），dir 兜底
		allStores, err := s.pve.GetNodeStorageByContent(node, "images")
		if err != nil {
			s.fail(w, r, "创建虚拟机", req.Name, err)
			return
		}
		var blockDev, other string
		for _, st := range allStores {
			if st.Enabled != 1 || st.Active != 1 {
				continue
			}
			switch st.Type {
			case "lvmthin", "zfspool", "lvm", "rbd":
				if blockDev == "" {
					blockDev = st.Storage
				}
			default:
				if other == "" {
					other = st.Storage
				}
			}
		}
		storage = blockDev
		if storage == "" {
			storage = other
		}
		if storage == "" {
			writeErr(w, 400, "节点上没有可创建磁盘镜像的存储")
			return
		}
	}
	p.Set("scsihw", "virtio-scsi-single")
	// 短格式 storage:GB 对 dir/lvmthin/zfs 等所有存储类型通用，由 PVE 自动分配卷名
	p.Set("scsi0", fmt.Sprintf("%s:%d,iothread=1,ssd=1", storage, req.DiskGB))
	p.Set("net0", fmt.Sprintf("virtio,bridge=%s,firewall=1", bridgeOr(req.Bridge)))
	if req.ISO != "" {
		p.Set("ide2", req.ISO+",media=cdrom")
	}
	p.Set("ostype", ostypeOr(req.OSType))
	if req.BIOS == "ovmf" {
		p.Set("bios", "ovmf")
		p.Set("machine", "q35")
		p.Set("efidisk0", fmt.Sprintf("%s:1,efitype=4m", storage))
	}
	if req.Machine == "q35" {
		p.Set("machine", "q35")
	}
	if req.Onboot {
		p.Set("onboot", "1")
	}
	// 默认开启：仅当请求明确传 agent:false 时才关闭
	if req.Agent == nil || *req.Agent {
		p.Set("agent", "1")
	}
	if req.Tags != "" {
		if tags := sanitizeTags(req.Tags); tags != "" {
			p.Set("tags", tags)
		}
	}
	// 引导顺序：挂了 ISO 就必须光盘优先，否则新建的空盘永远进不了安装界面
	// （PVE 的 boot 是「按顺序尝试」，光盘在前、硬盘兜底，装完弹出光盘即可自然落到硬盘）。
	if req.ISO != "" {
		p.Set("boot", "order=ide2;scsi0")
	} else {
		p.Set("boot", "order=scsi0")
	}
	p.Set("vga", "std")

	upid, err := s.pve.CreateVM(node, p)
	if err != nil {
		s.fail(w, r, "创建虚拟机", fmt.Sprintf("%s (vm %d)", req.Name, req.VMID), err)
		return
	}
	s.audit.Add(store.AuditEntry{
		User: s.userOf(r), Action: "创建虚拟机",
		Target: fmt.Sprintf("vm %d (%s) @ %s", req.VMID, req.Name, node),
		Result: "成功", Detail: upid, IP: r.RemoteAddr,
	})
	writeOK(w, map[string]any{"upid": upid, "vmid": req.VMID, "node": node})
}

func bridgeOr(b string) string {
	if b == "" {
		return "vmbr0"
	}
	return b
}

func ostypeOr(o string) string {
	switch o {
	case "win11", "win10", "win2022", "win2019", "win8", "win7":
		return "win" + strings.TrimPrefix(o, "win")
	case "":
		return "l26"
	default:
		return o
	}
}

func (s *Server) handleVMDelete(w http.ResponseWriter, r *http.Request) {
	vmid, _ := strconv.Atoi(r.PathValue("vmid"))
	vm, err := s.findVM(vmid)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	// 删除要求显式确认 VMID
	if r.URL.Query().Get("confirm") != strconv.Itoa(vmid) {
		writeErr(w, 400, "删除虚拟机为高危操作，请在确认框输入 VMID")
		return
	}
	upid, err := s.pve.DeleteVM(vm.Node, vmid, true)
	if err != nil {
		s.fail(w, r, "删除虚拟机", vmLabel(vmid, vm.Name), err)
		return
	}
	s.recordAudit(w, r, "删除虚拟机", vmLabel(vmid, vm.Name), upid)
	writeOK(w, map[string]any{"upid": upid})
}

// ---- 快照 ----

type snapshotReq struct {
	Name      string `json:"name"`
	Desc      string `json:"desc"`
	IncludeRam bool `json:"includeRam"`
}

func (s *Server) handleSnapshotCreate(w http.ResponseWriter, r *http.Request) {
	vmid, _ := strconv.Atoi(r.PathValue("vmid"))
	var req snapshotReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.Name == "" {
		req.Name = "snap-" + time.Now().Format("20060102150405")
	}
	if err := sanitizeName(req.Name, "快照名"); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	vm, err := s.findVM(vmid)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	upid, err := s.pve.SnapshotCreate(vm.Node, vmid, req.Name, req.Desc, req.IncludeRam)
	if err != nil {
		s.fail(w, r, "创建快照", vmLabel(vmid, vm.Name)+"/"+req.Name, err)
		return
	}
	s.recordAudit(w, r, "创建快照", vmLabel(vmid, vm.Name)+"/"+req.Name, upid)
	writeOK(w, map[string]any{"upid": upid})
}

func (s *Server) handleSnapshotDelete(w http.ResponseWriter, r *http.Request) {
	vmid, _ := strconv.Atoi(r.PathValue("vmid"))
	name := r.PathValue("snap")
	if err := sanitizeName(name, "快照名"); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	vm, err := s.findVM(vmid)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	upid, err := s.pve.SnapshotDelete(vm.Node, vmid, name)
	if err != nil {
		s.fail(w, r, "删除快照", vmLabel(vmid, vm.Name)+"/"+name, err)
		return
	}
	s.recordAudit(w, r, "删除快照", vmLabel(vmid, vm.Name)+"/"+name, upid)
	writeOK(w, map[string]any{"upid": upid})
}

func (s *Server) handleSnapshotRollback(w http.ResponseWriter, r *http.Request) {
	vmid, _ := strconv.Atoi(r.PathValue("vmid"))
	name := r.PathValue("snap")
	if err := sanitizeName(name, "快照名"); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	vm, err := s.findVM(vmid)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	upid, err := s.pve.SnapshotRollback(vm.Node, vmid, name)
	if err != nil {
		s.fail(w, r, "回滚快照", vmLabel(vmid, vm.Name)+"/"+name, err)
		return
	}
	s.recordAudit(w, r, "回滚快照", vmLabel(vmid, vm.Name)+"/"+name, upid)
	writeOK(w, map[string]any{"upid": upid})
}

// ---- 配置调整（在线热改 CPU / 内存，其余项关机生效） ----

type configReq struct {
	Cores  *int    `json:"cores"`
	Memory *int    `json:"memoryMB"`
	Onboot *bool   `json:"onboot"`
	Agent  *bool   `json:"agent"`
	Tags   *string `json:"tags"`
	Name   *string `json:"name"`
	// 引导顺序：设备名用分号分隔，如 "ide2;scsi0"（不含 order= 前缀）
	Boot *string `json:"boot"`
	// 光驱：空串或 "none" = 弹出光盘（设备保留）；否则为 ISO 卷标识，如 local:iso/x.iso
	CDRom *string `json:"cdrom"`
	// Cloud-Init（仅在虚拟机配有 cloudinit 盘时才有意义，PVE 侧不会校验）
	Ciuser       *string `json:"ciuser"`
	Cipassword   *string `json:"cipassword"`
	SSHKeys      *string `json:"sshkeys"`
	IPConfig0    *string `json:"ipconfig0"`
	Nameserver   *string `json:"nameserver"`
	Searchdomain *string `json:"searchdomain"`
}

// 引导设备名白名单：ide2 / sata0 / scsi1 / virtio0 / nvme0 / net0 …
var bootDevRe = regexp.MustCompile(`^(?:(?:ide|sata|scsi|virtio|nvme)\d+|net\d+)$`)

// ISO 卷标识：存储名:iso/文件名，禁掉逗号分号空白，避免拼进 PVE 表单时注入额外参数
var isoVolidRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.\-]*:iso/[^,;\s]{1,200}$`)

// bootOrderParam 校验并归一化引导顺序（分号分隔的设备名，最多 4 个）。
func bootOrderParam(s string) (string, error) {
	out := make([]string, 0, 4)
	for _, p := range strings.Split(s, ";") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !bootDevRe.MatchString(p) {
			return "", fmt.Errorf("引导设备 %q 不合法", p)
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return "", fmt.Errorf("引导顺序不能为空")
	}
	if len(out) > 4 {
		return "", fmt.Errorf("引导设备最多 4 个")
	}
	return strings.Join(out, ";"), nil
}

// cdromDevKey 找出虚拟机当前的光驱设备名（PVE 里光驱可能挂在 ide2/sata0/scsi1…），
// 找不到就按本面板创建 VM 时的约定用 ide2。
func cdromDevKey(cfg map[string]any) string {
	keys := make([]string, 0, len(cfg))
	for k := range cfg {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.Contains(fmt.Sprint(cfg[k]), "media=cdrom") {
			return k
		}
	}
	return "ide2"
}

// backupReq 手动备份参数。
type backupReq struct {
	Storage  string `json:"storage"`
	Mode     string `json:"mode"`     // snapshot / suspend / stop
	Compress string `json:"compress"` // zstd / gzip / 0
	Notes    string `json:"notes"`
}

func (s *Server) handleVMConfigUpdate(w http.ResponseWriter, r *http.Request) {
	vmid, _ := strconv.Atoi(r.PathValue("vmid"))
	var req configReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	vm, err := s.findVM(vmid)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	p := url.Values{}
	if req.Cores != nil {
		if *req.Cores < 1 || *req.Cores > 64 {
			writeErr(w, 400, "CPU 核心数超出范围")
			return
		}
		p.Set("cores", strconv.Itoa(*req.Cores))
	}
	if req.Memory != nil {
		if *req.Memory < 16 || *req.Memory > 1048576 {
			writeErr(w, 400, "内存大小超出范围 (MB)")
			return
		}
		p.Set("memory", strconv.Itoa(*req.Memory))
	}
	if req.Onboot != nil {
		p.Set("onboot", bool01(*req.Onboot))
	}
	if req.Agent != nil {
		p.Set("agent", bool01(*req.Agent))
	}
	if req.Tags != nil {
		if tags := sanitizeTags(*req.Tags); tags != "" {
			p.Set("tags", tags)
		}
	}
	if req.Name != nil && *req.Name != "" {
		if err := sanitizeName(*req.Name, "虚拟机名称"); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		p.Set("name", *req.Name)
	}
	if req.Boot != nil {
		order, err := bootOrderParam(*req.Boot)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		p.Set("boot", "order="+order)
	}
	// 光驱：弹出与挂载都走 p.Set(光驱设备名, ...)，设备留着，方便随时再挂回去
	if req.CDRom != nil {
		v := strings.TrimSpace(*req.CDRom)
		key := "ide2"
		if cfg, err := s.pve.GetVMConfig(vm.Node, vmid); err == nil {
			key = cdromDevKey(cfg)
		}
		if v == "" || v == "none" {
			p.Set(key, "none,media=cdrom")
		} else {
			if !isoVolidRe.MatchString(v) {
				writeErr(w, 400, "镜像标识不合法")
				return
			}
			p.Set(key, v+",media=cdrom")
		}
	}
	// Cloud-Init 参数：留空视为不修改（PVE 清空字段要用 delete=xxx，面板暂不做）
	if req.Ciuser != nil && strings.TrimSpace(*req.Ciuser) != "" {
		p.Set("ciuser", strings.TrimSpace(*req.Ciuser))
	}
	if req.Cipassword != nil && strings.TrimSpace(*req.Cipassword) != "" {
		p.Set("cipassword", strings.TrimSpace(*req.Cipassword))
	}
	if req.SSHKeys != nil && strings.TrimSpace(*req.SSHKeys) != "" {
		// PVE 侧要求 sshkeys 为 URL 编码后的多行文本
		p.Set("sshkeys", url.QueryEscape(strings.TrimSpace(*req.SSHKeys)))
	}
	if req.IPConfig0 != nil && strings.TrimSpace(*req.IPConfig0) != "" {
		v := strings.TrimSpace(*req.IPConfig0)
		if v == "dhcp" {
			v = "ip=dhcp"
		} else if !strings.HasPrefix(v, "ip=") {
			v = "ip=" + v
		}
		p.Set("ipconfig0", v)
	}
	if req.Nameserver != nil && strings.TrimSpace(*req.Nameserver) != "" {
		p.Set("nameserver", strings.TrimSpace(*req.Nameserver))
	}
	if req.Searchdomain != nil && strings.TrimSpace(*req.Searchdomain) != "" {
		p.Set("searchdomain", strings.TrimSpace(*req.Searchdomain))
	}
	if len(p) == 0 {
		writeErr(w, 400, "没有需要修改的配置项")
		return
	}
	upid, err := s.pve.UpdateVMConfig(vm.Node, vmid, p)
	if err != nil {
		s.fail(w, r, "调整配置", vmLabel(vmid, vm.Name), err)
		return
	}
	s.recordAudit(w, r, "调整配置", vmLabel(vmid, vm.Name)+" "+p.Encode(), upid)
	writeOK(w, map[string]any{"upid": upid})
}

func bool01(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// ---- 批量操作 ----

type batchReq struct {
	IDs    []int  `json:"ids"`
	Action string `json:"action"` // start / stop / reboot
}

func (s *Server) handleBatch(w http.ResponseWriter, r *http.Request) {
	var req batchReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	switch req.Action {
	case "start", "stop", "reboot":
	default:
		writeErr(w, 400, "不支持的批量操作: "+req.Action)
		return
	}
	if len(req.IDs) == 0 || len(req.IDs) > 50 {
		writeErr(w, 400, "请选择 1~50 台虚拟机")
		return
	}
	results := map[string]string{}
	for _, vmid := range req.IDs {
		vm, err := s.findVM(vmid)
		if err != nil {
			results[strconv.Itoa(vmid)] = "不存在"
			continue
		}
		var upid string
		var opErr error
		switch req.Action {
		case "start":
			if vm.Status == "running" {
				results[strconv.Itoa(vmid)] = "已在运行"
				continue
			}
			upid, opErr = s.pve.VmStart(vm.Node, vmid)
		case "stop":
			if vm.Status != "running" {
				results[strconv.Itoa(vmid)] = "未在运行"
				continue
			}
			upid, opErr = s.pve.VmStop(vm.Node, vmid)
		case "reboot":
			if vm.Status != "running" {
				results[strconv.Itoa(vmid)] = "未在运行"
				continue
			}
			upid, opErr = s.pve.VmReboot(vm.Node, vmid)
		}
		if opErr != nil {
			results[strconv.Itoa(vmid)] = "失败: " + opErr.Error()
			continue
		}
		results[strconv.Itoa(vmid)] = "已下发 " + upid
	}
	s.recordAudit(w, r, "批量"+req.Action, fmt.Sprintf("%d 台: %v", len(req.IDs), req.IDs), "")
	writeOK(w, results)
}

// ---- 备份 ----

// handleVMBackup 手动备份（vzdump）：默认 snapshot 模式 + zstd 压缩，运行中的虚拟机可在线备份。
func (s *Server) handleVMBackup(w http.ResponseWriter, r *http.Request) {
	vmid, _ := strconv.Atoi(r.PathValue("vmid"))
	var req backupReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.Storage == "" {
		writeErr(w, 400, "请选择备份存储")
		return
	}
	if err := sanitizeName(req.Storage, "存储名"); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	switch req.Mode {
	case "", "snapshot", "suspend", "stop":
	default:
		writeErr(w, 400, "备份模式仅支持 snapshot / suspend / stop")
		return
	}
	switch req.Compress {
	case "", "zstd", "gzip", "0":
	default:
		writeErr(w, 400, "压缩方式仅支持 zstd / gzip / 不压缩")
		return
	}
	vm, err := s.findVM(vmid)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	upid, err := s.pve.BackupVM(vm.Node, vmid, req.Storage, req.Mode, req.Compress, req.Notes)
	if err != nil {
		s.fail(w, r, "备份虚拟机", vmLabel(vmid, vm.Name), err)
		return
	}
	s.recordAudit(w, r, "备份虚拟机", vmLabel(vmid, vm.Name)+" → "+req.Storage, upid)
	writeOK(w, map[string]any{"upid": upid})
}

// ---- 迁移 ----

func (s *Server) handleMigrateCheck(w http.ResponseWriter, r *http.Request) {
	vmid, _ := strconv.Atoi(r.PathValue("vmid"))
	target := r.URL.Query().Get("target")
	if target == "" {
		writeErr(w, 400, "缺少目标节点")
		return
	}
	vm, err := s.findVM(vmid)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	res, err := s.pve.MigrateCheck(vm.Node, vmid, target)
	if err != nil {
		s.fail(w, r, "迁移预检", vmLabel(vmid, vm.Name)+"→"+target, err)
		return
	}
	blockers := s.migrateBlockers(res, vm, vmid, target, vm.Status == "running")
	if blockers == nil {
		blockers = []string{}
	}
	writeOK(w, map[string]any{"ok": len(blockers) == 0, "blockers": blockers, "check": res})
}

func (s *Server) handleMigrate(w http.ResponseWriter, r *http.Request) {
	vmid, _ := strconv.Atoi(r.PathValue("vmid"))
	var req struct {
		Target string `json:"target"`
		Online bool   `json:"online"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Target == "" {
		writeErr(w, 400, "缺少目标节点")
		return
	}
	vm, err := s.findVM(vmid)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	online := req.Online || vm.Status == "running"
	// 提交前先过一遍预检：任务一旦下发，真正失败的原因只写在任务日志里，
	// 面板这边只会拿到一个 UPID。已知的阻塞项必须先拦下来，
	// 否则审计里会出现「迁移成功」而虚拟机根本没动（2026-11-10 vm 111 实测）。
	chk, _ := s.pve.MigrateCheck(vm.Node, vmid, req.Target) // 预检失败不拦，交给 PVE 自己报
	if blockers := s.migrateBlockers(chk, vm, vmid, req.Target, online); len(blockers) > 0 {
		msg := strings.Join(blockers, "；")
		s.audit.Add(store.AuditEntry{
			User: s.userOf(r), Action: "迁移虚拟机", Target: vmLabel(vmid, vm.Name) + "→" + req.Target,
			Result: "失败", Detail: msg, IP: r.RemoteAddr,
		})
		writeErr(w, 400, msg)
		return
	}
	upid, err := s.pve.MigrateVM(vm.Node, vmid, req.Target, online)
	if err != nil {
		s.fail(w, r, "迁移虚拟机", vmLabel(vmid, vm.Name)+"→"+req.Target, err)
		return
	}
	s.recordAudit(w, r, "迁移虚拟机", vmLabel(vmid, vm.Name)+"→"+req.Target, upid)
	s.watchMigrate(upid, req.Target, vmLabel(vmid, vm.Name), s.userOf(r), r.RemoteAddr)
	writeOK(w, map[string]any{"upid": upid})
}

// migrateBlockers 汇总「提交前就能确定会失败」的迁移阻塞项。
//  1. PVE 预检能看出来的（本地 ISO、被快照引用的本地磁盘）交给 pve.MigrateCheckResult.Blockers；
//  2. 只有经验能判断的：源节点 PVE 版本比目标节点新时的**在线**迁移。
//     9.1 起在线迁移会给 virtio 网卡传 nets-host-mtu，9.0 的目标节点不认，任务必然
//     报 "Unknown option: nets-host-mtu" / "target node ... is too old"（2026-11-10 vm 111 实测）。
//     离线迁移是先把虚拟机关掉再搬盘，目标节点不执行 qm start，所以不受影响。
func (s *Server) migrateBlockers(chk *pve.MigrateCheckResult, vm *vmRef, vmid int, target string, online bool) []string {
	var out []string
	if chk != nil {
		out = append(out, chk.Blockers(target, online)...)
	}
	if !online || target == vm.Node {
		return out
	}
	sv, tv := s.nodeVersion(vm.Node), s.nodeVersion(target)
	if sv == "" || tv == "" || cmpVer(sv, tv) <= 0 {
		return out
	}
	// 只有 virtio 网卡才会触发 MTU 参数；其它网卡模型（e1000 等）在线迁移通常没问题，不拦
	cfg, err := s.pve.GetVMConfig(vm.Node, vmid)
	if err != nil {
		return out
	}
	devs := virtioNetDevs(cfg)
	if len(devs) == 0 {
		return out
	}
	out = append(out, fmt.Sprintf(
		"源节点 PVE %s 比目标节点 %s 新，在线迁移会因参数不兼容失败（%s 是 virtio 网卡，新版本要传 nets-host-mtu，旧版本不认）"+
			"；请先关机再迁移（离线迁移），或把 %s 升级到 %s",
		sv, tv, strings.Join(devs, "、"), target, sv))
	return out
}

// virtioNetDevs 列出用 virtio 模型的网卡（net0 = virtio=BC:24:...）。
func virtioNetDevs(cfg map[string]any) []string {
	var out []string
	for k, v := range cfg {
		if !netDevRe.MatchString(k) {
			continue
		}
		if strings.Contains(fmt.Sprint(v), "virtio=") {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// cmpVer 比较 "9.1" / "9.0.3" 这类版本号：a 比 b 新返回 1，相同 0，更旧 -1。
func cmpVer(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(strings.TrimSpace(pa[i]))
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(strings.TrimSpace(pb[i]))
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	return 0
}

// taskNodeOf 取 UPID 里的节点名（第 2 段）。
func taskNodeOf(upid string) string {
	segs := strings.SplitN(upid, ":", 3)
	if len(segs) < 3 || segs[0] != "UPID" || !safeNameRe.MatchString(segs[1]) {
		return ""
	}
	return segs[1]
}

// watchMigrate 后台跟踪迁移任务，把真实结果补进审计。
// 接口返回的「成功」只代表任务下发成功；跨节点迁移常见「下发成功、2 秒后 abort」，
// 只在任务日志里留一句 ERROR，不跟踪就会一直显示成功。
func (s *Server) watchMigrate(upid, target, label, user, ip string) {
	node := taskNodeOf(upid)
	if node == "" {
		return
	}
	go func() {
		deadline := time.Now().Add(30 * time.Minute)
		for time.Now().Before(deadline) {
			time.Sleep(3 * time.Second)
			st, err := s.pve.GetTaskStatus(node, upid)
			if err != nil || st == nil || fmt.Sprint(st["status"]) == "running" {
				continue
			}
			exit := fmt.Sprint(st["exitstatus"])
			if strings.Contains(exit, "OK") {
				s.audit.Add(store.AuditEntry{User: user, Action: "迁移结果", Target: label + " → " + target,
					Result: "成功", Detail: "已迁到 " + target, IP: ip})
			} else {
				reason := exit
				if lines, lerr := s.pve.GetTaskLog(node, upid, 200); lerr == nil {
					reason = taskErrorLines(lines, exit)
				}
				s.audit.Add(store.AuditEntry{User: user, Action: "迁移结果", Target: label + " → " + target,
					Result: "失败", Detail: reason + "（虚拟机仍在原节点）", IP: ip})
			}
			return
		}
	}()
}

// taskErrorLines 从任务日志里挑出 PVE 的真实失败原因。
// PVE 日志末尾一定有一行 "TASK ERROR: xxx"，多半只是复述任务状态（如 "migration problems"），
// 真正有用的在上面几行，例如：
//
//	ERROR: online migrate failure - target node IP-20-92 is too old for preserving VirtIO-net MTU
func taskErrorLines(lines []string, fallback string) string {
	var real, generic []string
	for _, l := range lines {
		t := strings.TrimSpace(stripLogTime(l))
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "TASK ERROR") {
			generic = append(generic, t)
			continue
		}
		if strings.Contains(t, "ERROR") {
			real = append(real, t)
		}
	}
	pick := fallback
	if len(real) > 0 {
		pick = real[len(real)-1]
	} else if len(generic) > 0 {
		pick = generic[len(generic)-1]
	}
	return pick + migrateErrHint(pick)
}

// stripLogTime 去掉任务日志的时间戳前缀（"2026-11-10 15:20:24 "）。
func stripLogTime(l string) string {
	if len(l) > 20 && l[4] == '-' && l[7] == '-' && l[10] == ' ' && l[13] == ':' && l[19] == ' ' {
		return l[20:]
	}
	return l
}

// migrateErrHint 给 PVE 原文补一句中文处置建议（只命中已知模式才追加）。
func migrateErrHint(msg string) string {
	switch {
	case strings.Contains(msg, "too old for preserving VirtIO-net MTU"), strings.Contains(msg, "is too old for"):
		return "（目标节点 PVE 版本比源节点旧，不支持在线迁移：先关机再迁移做离线迁移，或把目标节点升级到同一版本）"
	case strings.Contains(msg, "local cdrom image"):
		return "（光驱挂着本地存储的 ISO：先在「挂载光盘」里弹出）"
	case strings.Contains(msg, "non-replicated snapshot exists"):
		return "（本地磁盘被快照引用：先删快照，或关机后再迁移）"
	}
	return ""
}

// ---- 任务状态 ----

// taskRef 解析路径里的任务标识：upid 经 base64 传输（原始 UPID 含冒号，不适合做路径段）。
func taskRef(r *http.Request) (node, upid string, ok bool) {
	raw, err := base64.RawURLEncoding.DecodeString(r.PathValue("b64"))
	if err != nil {
		return "", "", false
	}
	upid = string(raw)
	// UPID 格式：UPID:<节点>:<pid>:<pstart>:<starttime>:<类型>:<id>:<user>@<realm>:
	// 节点是第 2 段（早期版本按第一段取，拿到的是常量 "UPID"，任务查询必然失败）
	node = taskNodeOf(upid)
	if node == "" {
		return "", "", false
	}
	return node, upid, true
}

func (s *Server) handleTaskStatus(w http.ResponseWriter, r *http.Request) {
	node, upid, ok := taskRef(r)
	if !ok {
		writeErr(w, 400, "无效的任务标识")
		return
	}
	res, err := s.pve.GetTaskStatus(node, upid)
	if err != nil {
		s.fail(w, r, "查询任务", upid, err)
		return
	}
	writeOK(w, res)
}

// handleTaskLog 读取任务日志尾部，前端在任务失败时用来显示真实原因。
func (s *Server) handleTaskLog(w http.ResponseWriter, r *http.Request) {
	node, upid, ok := taskRef(r)
	if !ok {
		writeErr(w, 400, "无效的任务标识")
		return
	}
	lines, err := s.pve.GetTaskLog(node, upid, 200)
	if err != nil {
		s.fail(w, r, "读取任务日志", upid, err)
		return
	}
	writeOK(w, map[string]any{"lines": lines})
}

// ---- agent 附加信息（IP / OS），带 10 分钟缓存 ----

type extrasCache struct {
	mu        sync.Mutex
	data      map[int]pve.VmExtra
	fetchedAt time.Time
	fetching  bool
}

var extras = &extrasCache{data: map[int]pve.VmExtra{}}

const extrasTTL = 10 * time.Minute

func (s *Server) handleVMExtras(w http.ResponseWriter, r *http.Request) {
	extras.mu.Lock()
	if time.Since(extras.fetchedAt) < extrasTTL || extras.fetching {
		extras.mu.Unlock()
		writeOK(w, extrasSnapshot())
		return
	}
	extras.fetching = true
	extras.mu.Unlock()

	go func() {
		vms, err := s.pve.GetVMs()
		if err != nil {
			extras.mu.Lock(); extras.fetching = false; extras.mu.Unlock()
			return
		}
		sort.Slice(vms, func(i, j int) bool { return vms[i].VMID < vms[j].VMID })
		next := map[int]pve.VmExtra{}
		var mu sync.Mutex
		var wg sync.WaitGroup
		sem := make(chan struct{}, 4) // 并发限制，避免刷爆 PVE
		for _, v := range vms {
			if v.Status != "running" {
				continue
			}
			wg.Add(1)
			go func(v pve.VM) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				ex := s.pve.GetVmExtra(v.Node, v.VMID)
				mu.Lock(); next[v.VMID] = ex; mu.Unlock()
			}(v)
		}
		wg.Wait()
		extras.mu.Lock()
		extras.data = next
		extras.fetchedAt = time.Now()
		extras.fetching = false
		extras.mu.Unlock()
	}()

	writeOK(w, extrasSnapshot())
}

// extrasSnapshot 加锁复制一份，避免后台抓取 goroutine 同时替换 map 造成并发读写
func extrasSnapshot() map[int]pve.VmExtra {
	extras.mu.Lock()
	defer extras.mu.Unlock()
	out := make(map[int]pve.VmExtra, len(extras.data))
	for k, v := range extras.data {
		out[k] = v
	}
	return out
}

// ---- 辅助 ----

type vmRef struct {
	Node, Name, Status string
}

func (s *Server) findVM(vmid int) (*vmRef, error) {
	vms, err := s.pve.GetVMs()
	if err != nil {
		return nil, err
	}
	for _, v := range vms {
		if v.VMID == vmid {
			return &vmRef{Node: v.Node, Name: v.Name, Status: v.Status}, nil
		}
	}
	return nil, fmt.Errorf("虚拟机 vm %d 不存在", vmid)
}

func vmLabel(vmid int, name string) string {
	return fmt.Sprintf("vm %d (%s)", vmid, name)
}

// recordAudit 统一审计入口
func (s *Server) recordAudit(w http.ResponseWriter, r *http.Request, action, target, detail string) {
	s.audit.Add(store.AuditEntry{
		User: s.userOf(r), Action: action, Target: target, Result: "成功", Detail: detail, IP: r.RemoteAddr,
	})
}
