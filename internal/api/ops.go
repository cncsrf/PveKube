// 操作接口：虚拟机电源操作（带审计）、监控数据。
// 电源操作属写操作，强制二次确认参数由前端在弹窗中完成，这里只做参数与状态校验。
package api

import (
	"fmt"
	"net/http"
	"strconv"

	"pvekube/internal/store"
)

func (s *Server) handleVMAction(w http.ResponseWriter, r *http.Request) {
	vmid, _ := strconv.Atoi(r.PathValue("vmid"))
	action := r.PathValue("action")
	switch action {
	case "start", "shutdown", "stop", "reboot":
	default:
		writeErr(w, 400, "不支持的操作: "+action)
		return
	}

	vms, err := s.pve.GetVMs()
	if err != nil {
		s.fail(w, r, action, strconv.Itoa(vmid), err)
		return
	}
	var vm *pveVMRef
	for i := range vms {
		if vms[i].VMID == vmid {
			vm = &pveVMRef{node: vms[i].Node, status: vms[i].Status, name: vms[i].Name}
			break
		}
	}
	if vm == nil {
		writeErr(w, 404, "虚拟机不存在")
		return
	}
	if err := vm.validate(action); err != nil {
		writeErr(w, 409, err.Error())
		return
	}

	var upid string
	switch action {
	case "start":
		upid, err = s.pve.VmStart(vm.node, vmid)
	case "shutdown":
		upid, err = s.pve.VmShutdown(vm.node, vmid)
	case "stop":
		upid, err = s.pve.VmStop(vm.node, vmid)
	case "reboot":
		upid, err = s.pve.VmReboot(vm.node, vmid)
	}
	target := fmt.Sprintf("vm %d (%s)", vmid, vm.name)
	if err != nil {
		s.fail(w, r, action, target, err)
		return
	}
	s.audit.Add(store.AuditEntry{
		User: s.userOf(r), Action: "电源操作:" + actionLabel(action), Target: target, Result: "成功", Detail: upid, IP: r.RemoteAddr,
	})
	writeOK(w, map[string]any{"upid": upid, "node": vm.node})
}

type pveVMRef struct {
	node, status, name string
}

// actionLabel：动作英文键 → 审计日志里的中文（断电关机 = PVE 的 stop）。
func actionLabel(action string) string {
	switch action {
	case "start":
		return "开机"
	case "shutdown":
		return "软关机"
	case "stop":
		return "断电关机"
	case "reboot":
		return "重启"
	}
	return action
}

func (v *pveVMRef) validate(action string) error {
	switch action {
	case "start":
		if v.status == "running" {
			return fmt.Errorf("虚拟机已在运行中")
		}
	case "shutdown", "stop", "reboot":
		if v.status != "running" {
			return fmt.Errorf("虚拟机未在运行")
		}
	}
	return nil
}

// rrddata 通用：?timeframe=hour|day|week|month|year&cf=avg
func (s *Server) handleNodeRRD(w http.ResponseWriter, r *http.Request) {
	s.rrd(w, r, func(node string, tf, cf string) ([]map[string]any, error) {
		return s.nodeRRD(node, tf, cf)
	})
}

func (s *Server) handleVMRRD(w http.ResponseWriter, r *http.Request) {
	vmid, _ := strconv.Atoi(r.PathValue("vmid"))
	vms, err := s.pve.GetVMs()
	if err != nil {
		s.fail(w, r, "查询监控", strconv.Itoa(vmid), err)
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
	rows, err := s.vmRRD(node, vmid, tf(r), cf(r))
	if err != nil {
		s.fail(w, r, "查询监控", strconv.Itoa(vmid), err)
		return
	}
	writeOK(w, rows)
}

func (s *Server) rrd(w http.ResponseWriter, r *http.Request, f func(node, tf, cf string) ([]map[string]any, error)) {
	node := r.PathValue("node")
	if !validNode(node) {
		writeErr(w, 400, "节点名不合法")
		return
	}
	rows, err := f(node, tf(r), cf(r))
	if err != nil {
		s.fail(w, r, "查询监控", node, err)
		return
	}
	writeOK(w, rows)
}

func tf(r *http.Request) string {
	v := r.URL.Query().Get("timeframe")
	if v == "" {
		v = "hour"
	}
	return v
}
func cf(r *http.Request) string {
	v := r.URL.Query().Get("cf")
	if v == "" {
		v = "AVERAGE"
	}
	return v
}
