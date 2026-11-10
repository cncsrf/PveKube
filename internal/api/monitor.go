package api

import (
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"pvekube/internal/pve"
)

func (s *Server) monitorHistoryPath() string {
	return filepath.Join(s.cfg.DataDir, "monitor_history.jsonl")
}

// 监控总览 5 秒内复用：前端 30 秒轮询一次，短缓存只吸收连续切页 / 手快重复请求。
var (
	monCacheMu  sync.Mutex
	monCacheAt  time.Time
	monCacheKey string // 按节点分桶
	monCacheVal map[string]any
)

const monCacheTTL = 5 * time.Second

// 磁盘健康（smartctl）与温度传感器（sensors）各要跑一次远程命令、单次 400~500ms，且变化极慢，
// 单独缓存 30 秒：轮询时只重算 status + 虚拟机列表，总耗时从 ~580ms 降到 ~150ms。
type monSlowEntry struct {
	at    time.Time
	disks []pve.DiskInfo
	sens  []pve.SensorReading
}

var (
	monSlowMu sync.Mutex
	monSlow   = map[string]monSlowEntry{} // 按节点缓存：smartctl / sensors 各要跑一次远程命令
)

const monSlowTTL = 30 * time.Second

// GET /api/monitor —— 节点健康总览（CPU/内存/交换/根分区/温度/磁盘/虚拟机/健康评估）。
func (s *Server) handleMonitor(w http.ResponseWriter, r *http.Request) {
	nodes, err := s.pve.GetNodes()
	if err != nil {
		s.fail(w, r, "查询监控", "", err)
		return
	}
	node := s.pickNode(r, nodes)
	if node == nil {
		writeErr(w, 502, "没有可用的 PVE 节点")
		return
	}
	monCacheMu.Lock()
	if monCacheVal != nil && monCacheKey == node.Node && time.Since(monCacheAt) < monCacheTTL {
		out := monCacheVal
		monCacheMu.Unlock()
		writeOK(w, out)
		return
	}
	monCacheMu.Unlock()
	// 四项互不依赖，并发抓取：sensors / disks 各自要跑一次远程命令，串行会叠加延迟。
	var (
		wg      sync.WaitGroup
		st      map[string]any
		sensors []pve.SensorReading
		disks   []pve.DiskInfo
		vms     []pve.VM
	)
	run := func(fn func()) { wg.Add(1); go func() { defer wg.Done(); fn() }() }
	monSlowMu.Lock()
	slow := monSlow[node.Node]
	monSlowMu.Unlock()
	slowFresh := slow.disks != nil && time.Since(slow.at) < monSlowTTL

	run(func() { st, _ = s.nodeStatus(node.Node) })
	run(func() { vms, _ = s.pve.GetVMs() })
	run(func() {
		if slowFresh {
			sensors = slow.sens
			return
		}
		sensors, _ = s.pve.GetNodeSensors(node.Node)
	})
	run(func() {
		if slowFresh {
			disks = slow.disks
			return
		}
		disks, _ = s.pve.GetNodeDisks(node.Node)
	})
	wg.Wait()
	// 只统计当前节点上的虚拟机（另一台的请在右上角切过去看）
	var nodeVMs []pve.VM
	for _, v := range vms {
		if v.Node == "" || v.Node == node.Node {
			nodeVMs = append(nodeVMs, v)
		}
	}
	vms = nodeVMs
	if !slowFresh {
		monSlowMu.Lock()
		monSlow[node.Node] = monSlowEntry{at: time.Now(), disks: disks, sens: sensors}
		monSlowMu.Unlock()
	}

	cpuPct := node.CPU * 100
	memPct := 0.0
	if node.MaxMem > 0 {
		memPct = float64(node.Mem) / float64(node.MaxMem) * 100
	}
	swapUsed, swapTotal := mapInt64(st, "swap", "used"), mapInt64(st, "swap", "total")
	rootUsed, rootTotal := mapInt64(st, "rootfs", "used"), mapInt64(st, "rootfs", "total")
	rootPct := 0.0
	if rootTotal > 0 {
		rootPct = float64(rootUsed) / float64(rootTotal) * 100
	}
	model := mapStr(st, "cpuinfo", "model")
	loadavg := ""
	if la, ok := st["loadavg"].([]any); ok {
		parts := []string{}
		for _, x := range la {
			if f, ok := toFloat(x); ok {
				parts = append(parts, trimF(f))
			}
		}
		loadavg = strings.Join(parts, " / ")
	}

	var sensorViews []map[string]any
	var maxTemp float64
	tempWarn := false
	for _, srd := range sensors {
		if srd.Temp > maxTemp {
			maxTemp = srd.Temp
		}
		w := srd.Warning
		if w != "" && w != "<nil>" {
			tempWarn = true
		}
		sensorViews = append(sensorViews, map[string]any{
			"label": srd.Label, "temp": round1(srd.Temp), "warning": w,
		})
	}

	var diskViews []map[string]any
	for _, d := range disks {
		diskViews = append(diskViews, map[string]any{
			"dev": d.DevPath, "model": d.Model, "size": d.Size, "type": d.Type,
			"health": d.Health, "wearout": d.Wearout, "used": d.Used,
		})
	}

	var running, stopped int
	type vt struct {
		Name           string
		VMID           int
		CpuPct, MemPct float64
		Status         string
		Node           string
		MaxCPU         int
		MaxMem         int64
		MaxDisk        int64
	}
	var tops []vt
	for _, v := range vms {
		if v.Status == "running" {
			running++
		} else {
			stopped++
		}
		mp := 0.0
		if v.MaxMem > 0 {
			mp = float64(v.Mem) / float64(v.MaxMem) * 100
		}
		tops = append(tops, vt{Name: v.Name, VMID: v.VMID, CpuPct: v.CPU * 100, MemPct: mp,
			Status: v.Status, Node: v.Node, MaxCPU: v.MaxCPU, MaxMem: v.MaxMem, MaxDisk: v.MaxDisk})
	}
	sort.Slice(tops, func(i, j int) bool { return tops[i].CpuPct > tops[j].CpuPct })
	if len(tops) > 5 {
		tops = tops[:5]
	}
	var topViews []map[string]any
	for _, t := range tops {
		topViews = append(topViews, map[string]any{
			"name": t.Name, "vmid": t.VMID, "cpuPct": round1(t.CpuPct), "memPct": round1(t.MemPct),
			"status": t.Status, "node": t.Node, "maxcpu": t.MaxCPU, "maxmem": t.MaxMem, "maxdisk": t.MaxDisk,
		})
	}

	status := "ok"
	reasons := []string{}
	if cpuPct > 90 {
		status = "bad"
		reasons = append(reasons, "CPU 使用率过高（"+trimF(cpuPct)+"%）")
	}
	if memPct > 90 {
		status = "bad"
		reasons = append(reasons, "内存使用率过高（"+trimF(memPct)+"%）")
	}
	if rootPct > 90 {
		status = "bad"
		reasons = append(reasons, "根分区使用率过高（"+trimF(rootPct)+"%）")
	}
	for _, d := range disks {
		h := strings.ToUpper(strings.TrimSpace(d.Health))
		if h != "" && h != "PASSED" && h != "OK" && h != "UNKNOWN" {
			status = "bad"
			reasons = append(reasons, "磁盘 "+d.DevPath+" 健康异常："+d.Health)
			break
		}
	}
	if maxTemp >= 80 {
		status = "bad"
		reasons = append(reasons, "硬件温度过高（"+trimF(maxTemp)+"℃）")
	}
	if status != "bad" {
		if cpuPct > 75 {
			status = "warn"
			reasons = append(reasons, "CPU 使用率偏高（"+trimF(cpuPct)+"%）")
		}
		if memPct > 75 {
			status = "warn"
			reasons = append(reasons, "内存使用率偏高（"+trimF(memPct)+"%）")
		}
		if rootPct > 85 {
			status = "warn"
			reasons = append(reasons, "根分区使用率偏高（"+trimF(rootPct)+"%）")
		}
		if maxTemp >= 70 {
			status = "warn"
			reasons = append(reasons, "硬件温度偏高（"+trimF(maxTemp)+"℃）")
		}
		if tempWarn {
			status = "warn"
			reasons = append(reasons, "传感器告警")
		}
	}
	if status == "ok" {
		reasons = append(reasons, "各项指标正常")
	}

	out := map[string]any{
		"node": map[string]any{
			"name":       node.Node,
			"model":      model,
			"pveVersion": mapStr(st, "", "pveversion"),
			"uptime":     node.Uptime,
		},
		"cpu":    map[string]any{"pct": round1(cpuPct), "cores": node.MaxCPU, "loadavg": loadavg},
		"mem":    map[string]any{"used": node.Mem, "total": node.MaxMem, "pct": round1(memPct)},
		"swap":   map[string]any{"used": swapUsed, "total": swapTotal},
		"rootfs": map[string]any{"used": rootUsed, "total": rootTotal, "pct": round1(rootPct)},
		"sensors": sensorViews,
		"disks":   diskViews,
		"vms":     map[string]any{"total": len(vms), "running": running, "stopped": stopped, "top": topViews},
		"health":  map[string]any{"status": status, "reasons": reasons},
		"sampledAt": time.Now().Unix(),
	}

	monCacheMu.Lock()
	monCacheVal = out
	monCacheKey = node.Node
	monCacheAt = time.Now()
	monCacheMu.Unlock()
	writeOK(w, out)
}

// GET /api/monitor/history?range=1h|24h|7d —— 时序数据（PVE rrddata + 本地温度采样）。
func (s *Server) handleMonitorHistory(w http.ResponseWriter, r *http.Request) {
	range_ := r.URL.Query().Get("range")
	if range_ == "" {
		range_ = "1h"
	}
	tf := "hour"
	secs := int64(3600)
	switch range_ {
	case "24h", "day":
		tf = "day"
		secs = int64(86400)
	case "7d", "week":
		tf = "week"
		secs = int64(7 * 86400)
	default:
		tf = "hour"
		secs = int64(3600)
	}
	nodes, _ := s.pve.GetNodes()
	node := s.pickNode(r, nodes)
	prim := s.primaryNode(nodes)
	nodeName := ""
	legacy := false // 旧历史文件的行没有 node 字段，只有主节点的数据可能是这种
	if node != nil {
		nodeName = node.Node
		legacy = prim != nil && prim.Node == nodeName
	}
	var pts []map[string]any
	if node != nil {
		rows, _ := s.nodeRRD(node.Node, tf, "AVERAGE")
		// 节点 RRD 不记录磁盘吞吐（diskread/diskwrite 只在每台 VM 的 RRD 里），
		// 用同一时间窗内所有运行中 VM 的读/写速率按时间戳累加，否则这张图永远是 0。
		diskIO, diskTimes, diskTol := s.nodeDiskIO(node.Node, tf)
		for _, row := range rows {
			t, _ := toFloat(row["time"])
			cpu, _ := toFloat(row["cpu"])
			// rrddata 没有 "mem" 字段（只有 memused/memavailable/memtotal），取不到就会让内存趋势恒为 0
			mem, ok := toFloat(row["mem"])
			if !ok || mem == 0 {
				mem, _ = toFloat(row["memused"])
			}
			netin, _ := toFloat(row["netin"])
			netout, _ := toFloat(row["netout"])
			dr, _ := toFloat(row["diskread"])
			dw, _ := toFloat(row["diskwrite"])
			if len(diskTimes) > 0 {
				k := int64(t)
				v, ok := diskIO[k]
				if !ok {
					// 节点与 VM 的采样网格偶尔错开 1~2 分钟，取最近邻且不超过半个步长
					i := sort.Search(len(diskTimes), func(i int) bool { return diskTimes[i] >= k })
					best := int64(-1)
					if i < len(diskTimes) {
						best = diskTimes[i]
					}
					if i > 0 && (best < 0 || k-diskTimes[i-1] < best-k) {
						best = diskTimes[i-1]
					}
					if best >= 0 {
						diff := k - best
						if diff < 0 {
							diff = -diff
						}
						if diff <= diskTol {
							v, ok = diskIO[best], true
						}
					}
				}
				if ok {
					dr, dw = v[0], v[1]
				}
			}
			load, _ := toFloat(row["loadavg"])
			// Pressure Stall（IO）：some = 至少有一个任务因等待 IO 被阻塞的时间占比，
			// full = 所有可运行任务都被 IO 卡住的时间占比（%）。内存/CPU 的 PSI 长期为 0，不采。
			psiSome, _ := toFloat(row["pressureiosome"])
			psiFull, _ := toFloat(row["pressureiofull"])
			pts = append(pts, map[string]any{
				"time":       int64(t),
				"cpu":        round1(cpu * 100),
				"mem":        mem,
				"netIn":      netin,
				"netOut":     netout,
				"diskRead":   dr,
				"diskWrite":  dw,
				"load":       round1(load),
				"psiSome":    round2(psiSome),
				"psiFull":    round2(psiFull),
				"temp":       nil,
			})
		}
	}
	temps := s.loadTempHistory(secs, nodeName, legacy)
	if len(temps) > 0 {
		for _, p := range pts {
			p["temp"] = nearestTemp(temps, p["time"].(int64))
		}
	}
	writeOK(w, map[string]any{"range": range_, "points": pts})
}

// nodeDiskIO 把该节点上所有运行中虚拟机的 diskread/diskwrite 按时间戳累加（字节/秒），
// 返回 时间点→[读,写]、排序后的时间点、以及网格对齐容差。
// PVE 的节点 rrddata 没有这两个字段，只有 /nodes/{n}/qemu/{vmid}/rrddata 才有。
func (s *Server) nodeDiskIO(node, tf string) (map[int64][2]float64, []int64, int64) {
	vms, err := s.pve.GetVMs()
	if err != nil {
		return nil, nil, 0
	}
	sum := make(map[int64][2]float64)
	for _, v := range vms {
		if v.Status != "running" || (v.Node != "" && v.Node != node) {
			continue
		}
		rows, err := s.vmRRD(node, v.VMID, tf, "AVERAGE")
		if err != nil {
			continue
		}
		for _, row := range rows {
			t, ok := toFloat(row["time"])
			if !ok {
				continue
			}
			rd, _ := toFloat(row["diskread"])
			wr, _ := toFloat(row["diskwrite"])
			k := int64(t)
			cur := sum[k]
			sum[k] = [2]float64{cur[0] + rd, cur[1] + wr}
		}
	}
	if len(sum) == 0 {
		return nil, nil, 0
	}
	times := make([]int64, 0, len(sum))
	for k := range sum {
		times = append(times, k)
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	step := int64(60)
	if len(times) > 1 && times[1]-times[0] > step {
		step = times[1] - times[0]
	}
	return sum, times, step + step/2
}

// ===== 后台温度采样 =====

// StartMonitorSampler 每分钟采样一次 CPU/内存/温度，写入本地历史文件供趋势图使用。
func (s *Server) StartMonitorSampler() {
	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		s.sampleMonitorOnce()
		for range ticker.C {
			s.sampleMonitorOnce()
		}
	}()
}

func (s *Server) sampleMonitorOnce() {
	nodes, err := s.pve.GetNodes()
	if err != nil {
		return
	}
	for i := range nodes {
		s.sampleNodeOnce(&nodes[i])
	}
	s.trimMonitorHistory()
}

// sampleNodeOnce 采样单个节点：温度只有节点级接口能给，CPU/内存取自 cluster/resources。
func (s *Server) sampleNodeOnce(node *pve.Node) {
	if node == nil {
		return
	}
	sensors, _ := s.pve.GetNodeSensors(node.Node)
	cpuPct := node.CPU * 100
	memPct := 0.0
	if node.MaxMem > 0 {
		memPct = float64(node.Mem) / float64(node.MaxMem) * 100
	}
	maxTemp := 0.0
	for _, sd := range sensors {
		if sd.Temp > maxTemp {
			maxTemp = sd.Temp
		}
	}
	line := map[string]any{
		"node": node.Node,
		"time": int64(time.Now().Unix()),
		"temp": round1(maxTemp),
		"cpu":  round1(cpuPct),
		"mem":  round1(memPct),
	}
	b, err := json.Marshal(line)
	if err != nil {
		return
	}
	f, err := os.OpenFile(s.monitorHistoryPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}
	f.Write(append(b, '\n'))
	f.Close()
}

func (s *Server) trimMonitorHistory() {
	const maxLines = 5000 // 约 3.5 天 @ 1 分钟
	p := s.monitorHistoryPath()
	data, err := os.ReadFile(p)
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) <= maxLines {
		return
	}
	lines = lines[len(lines)-maxLines:]
	_ = os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0644)
}

type tempSample struct {
	Node string  `json:"node"`
	Time int64   `json:"time"`
	Temp float64 `json:"temp"`
}

// loadTempHistory 读本地温度采样；node 为空串时返回全部（兼容旧数据判断由 legacy 决定）。
func (s *Server) loadTempHistory(secs int64, node string, legacy bool) []tempSample {
	p := s.monitorHistoryPath()
	data, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	cutoff := time.Now().Unix() - secs
	var out []tempSample
	for _, ln := range strings.Split(string(data), "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		var t tempSample
		if json.Unmarshal([]byte(ln), &t) != nil {
			continue
		}
		if t.Time < cutoff {
			continue
		}
		if t.Node == "" {
			if !legacy { // 旧数据没有节点标记，只归给主节点
				continue
			}
		} else if t.Node != node {
			continue
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time < out[j].Time })
	return out
}

func nearestTemp(temps []tempSample, t int64) float64 {
	var best float64
	bestSet := false
	for _, s := range temps {
		if s.Time <= t {
			best = s.Temp
			bestSet = true
		} else {
			break
		}
	}
	if !bestSet && len(temps) > 0 {
		// t 早于所有采样点时，最近的是第一个点（早期版本取的是最后一个，图上会跳成最新值）
		return temps[0].Temp
	}
	return best
}

// ===== 小工具 =====

func mapInt64(st map[string]any, group, key string) int64 {
	if st == nil {
		return 0
	}
	g, ok := st[group].(map[string]any)
	if !ok {
		return 0
	}
	f, ok := toFloat(g[key])
	if !ok {
		return 0
	}
	return int64(f)
}

func mapStr(st map[string]any, group, key string) string {
	if st == nil {
		return ""
	}
	var m map[string]any
	if group == "" {
		m = st
	} else {
		g, ok := st[group].(map[string]any)
		if !ok {
			return ""
		}
		m = g
	}
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func round1(f float64) float64 { return math.Round(f*10) / 10 }

// round2 保留两位小数：PSI 数值常在 0~5% 之间，一位小数会把大多数点压成 0。
func round2(f float64) float64 { return math.Round(f*100) / 100 }

func trimF(f float64) string {
	if f >= 100 {
		return strconv.FormatFloat(f, 'f', 0, 64)
	}
	return strings.TrimRight(strings.TrimRight(strconv.FormatFloat(f, 'f', 1, 64), "0"), ".")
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
