// 运行环境：聚合 PVE 主机「概要」页可读信息 + 面板自身配置，供系统配置页一次性展示。
// 设计原则：只读、逐项容错——某个辅助接口取不到不影响整页；不新增任何第三方依赖。
package api

import (
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"

	"pvekube/internal/pve"
)

// envGet 读取任意只读 PVE 接口；失败返回 nil，由前端显示「—」。
func (s *Server) envGet(path string) any {
	v, err := s.pve.GetRaw(path)
	if err != nil {
		return nil
	}
	return v
}

func envMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func envList(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	return nil
}

func envStr(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	return fmt.Sprintf("%v", v)
}

func envNum(m map[string]any, key string) float64 {
	f, _ := toFloat(m[key])
	return f
}

// envIOWait 近 1 小时 iowait 平均值（PVE 概要页「IO 延迟」的口径，单位已是 %）。
func envIOWait(rrd []map[string]any) float64 {
	var sum float64
	var n int
	for _, row := range rrd {
		if f, ok := toFloat(row["iowait"]); ok {
			sum += f
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return math.Round(sum/float64(n)*100) / 100
}

// 运行环境这类只读信息变化很慢：30 秒内复用上次结果，切页/刷新不再重复打十几个 PVE 接口。
var (
	envCacheMu  sync.Mutex
	envCacheAt  time.Time
	envCacheKey string // 按节点分桶，切节点不能拿到上一个节点的缓存
	envCacheVal map[string]any
)

const envCacheTTL = 30 * time.Second

// handleEnv GET /api/env
func (s *Server) handleEnv(w http.ResponseWriter, r *http.Request) {
	nodes, err := s.pve.GetNodes()
	if err != nil {
		s.fail(w, r, "查询节点", "", err)
		return
	}
	n := s.pickNode(r, nodes)
	if n == nil {
		writeErr(w, 500, "没有可用节点")
		return
	}
	node := n.Node

	envCacheMu.Lock()
	if envCacheVal != nil && envCacheKey == node && time.Since(envCacheAt) < envCacheTTL {
		out := envCacheVal
		envCacheMu.Unlock()
		writeOK(w, out)
		return
	}
	envCacheMu.Unlock()
	base := "/api2/json/nodes/" + node

	// 主状态与各辅助接口互不依赖，全部并发抓取：总耗时 ≈ 最慢的一项，而不是逐项相加。
	var (
		wg                   sync.WaitGroup
		statusRaw            any
		versionRaw, subRaw   any
		reposRaw, updatesRaw any
		timeRaw, dnsRaw      any
		networkRaw, hostsRaw any
		clusterRaw           any
		rrd                  []map[string]any
		disks                []pve.DiskInfo
		stores               []pve.Storage
	)
	run := func(fn func()) { wg.Add(1); go func() { defer wg.Done(); fn() }() }
	run(func() { statusRaw, _ = s.nodeStatus(node) })
	run(func() { versionRaw = s.envGet(base + "/version") })
	run(func() { subRaw = s.envGet(base + "/subscription") })
	run(func() { reposRaw = s.envGet(base + "/apt/repositories") })
	run(func() { updatesRaw = s.envGet(base + "/apt/update") })
	run(func() { timeRaw = s.envGet(base + "/time") })
	run(func() { dnsRaw = s.envGet(base + "/dns") })
	run(func() { networkRaw = s.envGet(base + "/network") })
	run(func() { hostsRaw = s.envGet(base + "/hosts") })
	run(func() { clusterRaw = s.envGet("/api2/json/cluster/status") })
	run(func() { rrd, _ = s.nodeRRD(node, "hour", "AVERAGE") })
	run(func() { disks, _ = s.pve.GetNodeDisks(node) })
	run(func() { stores, _ = s.pve.GetNodeStorageByContent(node, "") })
	wg.Wait()

	status, _ := statusRaw.(map[string]any)
	if status == nil {
		status = map[string]any{}
	}
	version := envMap(versionRaw)
	sub := envMap(subRaw)
	repos := envMap(reposRaw)
	updates := envList(updatesRaw)
	nodeTime := envMap(timeRaw)
	dns := envMap(dnsRaw)
	network := envList(networkRaw)
	hosts := envMap(hostsRaw)
	cluster := envList(clusterRaw)

	// 存储池列表接口不返回容量，逐个补一次 status（并发，池多时明显省时间）
	var swg sync.WaitGroup
	for i := range stores {
		i := i
		swg.Add(1)
		go func() {
			defer swg.Done()
			st, err := s.pve.GetStorageStatus(node, stores[i].Storage)
			if err != nil {
				return
			}
			if f, ok := toFloat(st["total"]); ok {
				stores[i].MaxDisk = int64(f)
			}
			if f, ok := toFloat(st["used"]); ok {
				stores[i].Disk = int64(f)
			}
		}()
	}
	swg.Wait()

	// 软件源状态：把 PVE 的 standard-repos 转成可读文案
	var repoStates []map[string]any
	for _, item := range envList(repos["standard-repos"]) {
		m := envMap(item)
		if envNum(m, "status") != 1 {
			continue
		}
		text := envStr(m, "name")
		switch envStr(m, "handle") {
		case "enterprise":
			text = "已启用生产就绪的企业存储库"
		case "ceph-squid-enterprise":
			text = "已启用 Ceph Squid 企业存储库"
		}
		repoStates = append(repoStates, map[string]any{"text": text, "tone": "ok"})
	}
	subStatus := envStr(sub, "status")
	if subStatus == "" {
		subStatus = "unknown"
	}
	if len(repoStates) > 0 && subStatus != "active" {
		repoStates = append(repoStates, map[string]any{"text": "企业存储库需要有效订阅", "tone": "warn"})
	}

	// 已启用的软件源条目
	var repoLines []string
	for _, f := range envList(repos["files"]) {
		fm := envMap(f)
		for _, rp := range envList(fm["repositories"]) {
			rm := envMap(rp)
			if envNum(rm, "Enabled") != 1 {
				continue
			}
			comp := ""
			if cs := envList(rm["Components"]); len(cs) > 0 {
				comp = fmt.Sprintf("%v", cs[0])
			}
			suite := ""
			if ss := envList(rm["Suites"]); len(ss) > 0 {
				suite = fmt.Sprintf("%v", ss[0])
			}
			uri := ""
			if us := envList(rm["URIs"]); len(us) > 0 {
				uri = fmt.Sprintf("%v", us[0])
			}
			line := comp
			if suite != "" {
				line += " (" + suite + ")"
			}
			if uri != "" {
				line += " · " + uri
			}
			if line != "" {
				repoLines = append(repoLines, line)
			}
		}
	}

	// 网络接口摘要
	var netLines []string
	var netIfaces []map[string]any
	for _, item := range network {
		m := envMap(item)
		line := envStr(m, "iface") + " · " + envStr(m, "type")
		if cidr := envStr(m, "cidr"); cidr != "" {
			line += " · " + cidr
		}
		if envNum(m, "active") == 1 {
			line += " · 已启用"
		}
		netLines = append(netLines, line)
		netIfaces = append(netIfaces, map[string]any{
			"iface":  envStr(m, "iface"),
			"type":   envStr(m, "type"),
			"cidr":   envStr(m, "cidr"),
			"gw":     envStr(m, "gateway"),
			"active": envNum(m, "active") == 1,
			"auto":   envNum(m, "autostart") == 1,
			"note":   envStr(m, "comments"),
		})
	}

	// 集群信息
	clusterInfo := map[string]any{}
	for _, item := range cluster {
		m := envMap(item)
		switch envStr(m, "type") {
		case "cluster":
			clusterInfo["name"] = envStr(m, "name")
			clusterInfo["nodes"] = envNum(m, "nodes")
			clusterInfo["quorate"] = envNum(m, "quorate") == 1
			clusterInfo["version"] = envNum(m, "version")
		case "node":
			// 按名字匹配当前节点：cluster/status 里的 local 恒为 API 入口那台（20.92），
			// 切到另一节点后会张冠李戴，所以不能拿 local 判断
			if envStr(m, "name") == node {
				clusterInfo["online"] = envNum(m, "online") == 1
				clusterInfo["level"] = envStr(m, "level")
			}
		}
	}
	clusterInfo["ip"] = s.nodeIP(node)

	// 面板工作模式：集群里不止一个节点就是集群模式
	nodeCount := 0
	for _, item := range cluster {
		if envStr(envMap(item), "type") == "node" {
			nodeCount++
		}
	}
	mode := "单机模式"
	if nodeCount > 1 {
		mode = fmt.Sprintf("集群模式（%d 节点）", nodeCount)
	}

	out := map[string]any{
		"node":        node,
		"nodeStatus":  n.Status,
		"nodeUptime":  n.Uptime,
		"nodeLevel":   n.Level,
		"status":      status,
		"ioWait":      envIOWait(rrd),
		"version":     version,
		"subscription": map[string]any{
			"status":   subStatus,
			"message":  envStr(sub, "message"),
			"serverid": envStr(sub, "serverid"),
			"level":    envStr(sub, "level"),
			"product":  envStr(sub, "productname"),
			"regdate":  envStr(sub, "regdate"),
			"due":      envStr(sub, "nextduedate"),
		},
		"repos": map[string]any{
			"states": repoStates,
			"lines":  repoLines,
			"errors": envList(repos["errors"]),
		},
		"updateCount": len(updates),
		"time":        nodeTime,
		"dns":         dns,
		"network":     netLines,
		"ifaces":      netIfaces,
		"hosts":       envStr(hosts, "data"),
		"cluster":     clusterInfo,
		"disks":       disks,
		"storage":     stores,
		"panel": map[string]any{
			"instance":  s.cfg.PVE.Name,
			"pveUser":   s.cfg.PVE.User,
			"pveUrl":    s.cfg.PVE.URL,
			"dataDir":   s.cfg.DataDir,
			"listen":    s.cfg.Listen,
			"username":  s.cfg.Admin.Username,
			"sessionHr": 24,
			"mode":      mode,
		},
	}

	envCacheMu.Lock()
	envCacheVal = out
	envCacheKey = node
	envCacheAt = time.Now()
	envCacheMu.Unlock()
	writeOK(w, out)
}
