// QEMU Guest Agent 封装：虚拟机 IP 与操作系统信息（需 VM 安装并运行 guest-agent）。
package pve

import (
	"fmt"
	"strings"
)

// VmExtra 虚拟机附加信息（面板通过 guest-agent 获取，获取失败则为空）。
type VmExtra struct {
	IP    string `json:"ip"`
	OS    string `json:"os"`
	Agent bool   `json:"agent"`
}

// GetAgentNetworks 返回网卡列表。
func (c *Client) GetAgentNetworks(node string, vmid int) ([]map[string]any, error) {
	// PVE 的 agent 命令名是 network-get-interfaces（不是 network-get-ifaces）
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/agent/network-get-interfaces", node, vmid), nil)
	if err != nil {
		return nil, err
	}
	// decodeJSON 已解包 {"data": ...}，此处只需再取 result
	var r struct {
		Result []map[string]any `json:"result"`
	}
	if err := decodeJSON(b, &r); err != nil {
		return nil, err
	}
	return r.Result, nil
}

// GetAgentOsInfo 返回客户机操作系统信息。
func (c *Client) GetAgentOsInfo(node string, vmid int) (map[string]any, error) {
	b, err := c.get(fmt.Sprintf("/api2/json/nodes/%s/qemu/%d/agent/get-osinfo", node, vmid), nil)
	if err != nil {
		return nil, err
	}
	var r struct {
		Result map[string]any `json:"result"`
	}
	if err := decodeJSON(b, &r); err != nil {
		return nil, err
	}
	return r.Result, nil
}

// primaryIP 从网卡列表挑一个非回环 IPv4。
func primaryIP(ifaces []map[string]any) string {
	for _, iface := range ifaces {
		name, _ := iface["name"].(string)
		if name == "lo" {
			continue
		}
		addrList, _ := iface["ip-addresses"].([]any)
		for _, a := range addrList {
			m, _ := a.(map[string]any)
			atype, _ := m["ip-address-type"].(string)
			addr, _ := m["ip-address"].(string)
			if atype == "ipv4" && addr != "" && !strings.HasPrefix(addr, "127.") {
				return addr
			}
		}
	}
	return ""
}

// GetVmExtra 组合获取单台 VM 的 IP 与 OS（agent 不可用时返回空值）。
func (c *Client) GetVmExtra(node string, vmid int) VmExtra {
	var ex VmExtra
	if ifaces, err := c.GetAgentNetworks(node, vmid); err == nil {
		ex.IP = primaryIP(ifaces)
		ex.Agent = true
	}
	if osinfo, err := c.GetAgentOsInfo(node, vmid); err == nil {
		if v, ok := osinfo["pretty-name"].(string); ok {
			ex.OS = v
		}
	}
	return ex
}
