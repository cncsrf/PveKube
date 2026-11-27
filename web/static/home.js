/* ===== 首页（A 方案 · 通栏数据表）的数据与零件 =====
   依赖 api.js（API / fmt* / statusTag）与 app.js（spark / 导航）。 */
const HOME = {
  d: { ov: null, node: '', st: null, rrd: [], extras: {} },
  gb: b => Math.round((b || 0) / 1073741824),

  async load() {
    const ov = await API.get('/api/overview');
    if (!ov || !ov.node) throw new Error('没有可用的 PVE 节点');
    const node = ov.node.node;
    const [st, rrd, extras] = await Promise.all([
      API.get(`/api/nodes/${node}/status`).catch(() => null),
      // 取 day（1 分钟/点，共 1440 点），前端截最近 12 小时；1 小时窗口曲线几乎是直线
      API.get(`/api/nodes/${node}/rrddata?timeframe=day`).catch(() => []),
      API.get('/api/vms/extras').catch(() => ({})),
    ]);
    this.d = { ov, node, st, rrd: rrd || [], extras: extras || {} };
    return this.d;
  },

  /* Guest Agent 的 IP / OS 是异步刷新的（首轮返回空缓存，抓取期间也返回空），轮询几次到有数据为止 */
  afterExtras(fn) {
    let tries = 0;
    const tick = async () => {
      tries++;
      try {
        const ex = await API.get('/api/vms/extras') || {};
        if (Object.keys(ex).length) { this.d.extras = ex; fn && fn(); return; }
      } catch (e) { }
      if (tries < 5) setTimeout(tick, 2500);
    };
    setTimeout(tick, 2500);
  },

  /* 系统盘容量：cluster/resources 对部分 VM 返回 0，显示破折号比显示 0 GB 干净 */
  diskText(v) {
    const n = this.gb(v.maxdisk);
    return n > 0 ? n + ' GB' : '—';
  },


  /* 该 VM 的 IP / 系统（无 Agent 时给灰字） */
  vmIp(v) {
    const ex = this.d.extras[v.vmid] || {};
    if (ex.ip) return esc(ex.ip);
    return v.status === 'running' ? '<span class="muted">未启用 Agent</span>' : '—';
  },
  vmOs(v) {
    const ex = this.d.extras[v.vmid] || {};
    if (ex.os) return esc(ex.os);
    return v.status === 'running' ? '<span class="muted">未启用 Agent</span>' : '—';
  },

  /* 顶部四张统计卡（与 vms.html 同款口径） */
  fillStats() {
    const { ov, node } = this.d, n = ov.node;
    const set = (id, txt) => { const el = document.getElementById(id); if (el) el.textContent = txt; };
    set('stVm', ov.vmTotal);
    set('stVmLbl', `${n.node} · 运行中 ${ov.vmRunning} / 关机 ${ov.vmStopped}`);
    set('stCpu', fmtPct(n.cpu));
    set('stCpuLbl', `CPU 使用率 · ${n.maxcpu} 核`);
    set('stMem', fmtPct(n.mem / n.maxmem));
    set('stMemLbl', `内存 ${fmtSize(n.mem)} / ${fmtSize(n.maxmem)}`);
    set('stDisk', fmtPct(n.disk / n.maxdisk));
    set('stDiskLbl', `磁盘 ${fmtSize(n.disk)} / ${fmtSize(n.maxdisk)}`);
  },

  /* CPU 型号精简：去掉厂商标识、核心数与主频，只留「Xeon E5-2620 v2」这类短名（对齐 KVM nodes 页的 CPU 列）
     Intel(R) Xeon(R) CPU E5-2620 v2 @ 2.10GHz → Xeon E5-2620 v2
     Intel(R) Xeon(R) Silver 4210 CPU @ 2.20GHz → Xeon Silver 4210 */
  cpuName(model) {
    const s = String(model || '')
      .replace(/\((?:R|TM)\)/gi, ' ')
      .replace(/\s*@\s*[\d.]+\s*[GM]Hz.*$/i, '')
      .replace(/\b(?:CPU|Processor)\b/gi, ' ')
      .replace(/\b\d+-Core\b/gi, ' ')
      .replace(/^\s*Intel\s+/i, '')
      .replace(/^\s*Core\s+(?=i\d)/i, '')
      .replace(/\s+/g, ' ')
      .trim();
    return s || '—';
  },

  /* 宿主机信息：7 行键值（来源 /nodes/{node}/status）
     首行放节点 IP：节点名有时看不出是哪台机器，IP 最直观；SWAP 实际很少看，砍掉腾位置 */
  nodeInfoHTML() {
    const { st, ov } = this.d, n = ov.node;
    const c = (st && st.cpuinfo) || {}, rootfs = (st && st.rootfs) || {},
      mem = (st && st.memory) || {},
      ksmShared = (st && st.ksm && st.ksm.shared) || 0;
    const la = (st && st.loadavg) || [];
    const loadavg = Array.isArray(la) ? la.slice(0, 2).join(' / ') : String(la).split(/[,\s]+/).filter(Boolean).slice(0, 2).join(' / ');
    // 版本号取「9.0.3」这一段，完整串放 title（pve-manager/9.0.3/025864202ebb6109 太长，会把卡片撑宽）
    const pvev = (st && st.pveversion) || '';
    const pveShort = (pvev.match(/\d+\.\d+\.\d+/) || [pvev || '—'])[0];
    const rows = [
      ['节点 IP', `<span title="${ov.nodeIp || ''}">${ov.nodeIp || '—'}</span>`],
      ['PVE 版本', `<span title="${pvev || ''}">${pveShort}</span>`],
      ['CPU 型号', this.cpuName(c.model)],
      ['CPU 负载', `${fmtPct(n.cpu)} · 平均负载 ${loadavg || '—'}`],
      ['内存', `${fmtSize(mem.used || n.mem)} / ${fmtSize(mem.total || n.maxmem)}${ksmShared ? ' · KSM ' + fmtSize(ksmShared) : ''}`],
      ['根分区', `${fmtSize(rootfs.used || 0)} / ${fmtSize(rootfs.total || 0)}`],
      ['运行时间', fmtUptime(n.uptime)],
    ];
    return rows.map(([k, v]) => `<div class="kv"><span class="k">${k}</span><span class="v">${v}</span></div>`).join('');
  },

  /* 两张趋势图（最近 24 小时，CPU / 内存均为百分比、统一蓝色）
     对齐 118 首页做法：按 10 分钟分桶取平均降噪 + 贝塞尔平滑，曲线圆润不再像锯齿。
     PVE 的 day 粒度是 1 分钟 1 点共 1440 点，分桶后约 144 点。 */
  drawTrends(cpuId, memId) {
    const all = this.d.rrd || [];
    if (!all.length) return;
    const tmax = all[all.length - 1].time || 0;
    const rows = all.filter(r =>
      r.time && r.time >= tmax - 24 * 3600 &&
      r.cpu != null && r.memused != null && r.memtotal > 0);
    if (!rows.length) return;
    const BUCKET = 600;
    const buckets = [];
    rows.forEach(r => {
      const key = Math.floor(r.time / BUCKET);
      let b = buckets[buckets.length - 1];
      if (!b || b.key !== key) { b = { key, time: r.time, n: 0, cpu: 0, mem: 0 }; buckets.push(b); }
      b.n++; b.cpu += r.cpu; b.mem += r.memused / r.memtotal; b.time = r.time;
    });
    const avg = buckets.map(b => ({ time: b.time, cpu: b.cpu / b.n, mem: b.mem / b.n }));
    const xl = xLabelsFromRows(avg);
    const cpu = document.getElementById(cpuId);
    const mem = document.getElementById(memId);
    const pct = v => (v == null ? '—' : fmtPct(v));
    if (cpu) spark(cpu, [{ key: 'cpu', data: avg.map(r => r.cpu) }],
      { colors: ['#2f7bf0'], xLabels: xl, labels: ['CPU 使用率'], fmtVal: pct, smooth: true });
    if (mem) spark(mem, [{ key: 'mem', data: avg.map(r => r.mem) }],
      { colors: ['#2f7bf0'], xLabels: xl, labels: ['内存使用率'], fmtVal: pct, smooth: true });
  },

  /* CPU/内存使用率双行迷你条（与 vms.html 完全一致） */
  usageCell(v) {
    const running = v.status === 'running';
    const cpu = running ? Math.min(100, (v.cpu || 0) * 100) : 0;
    const hasMem = running && v.maxmem > 0 && v.mem != null;
    const mem = hasMem ? Math.min(100, v.mem / v.maxmem * 100) : 0;
    const num = n => n === 0 ? '0' : (n < 1 ? n.toFixed(2) : (n < 10 ? n.toFixed(1) : Math.round(n)));
    const color = p => p > 80 ? '#ef4444' : (p > 50 ? '#f59e0b' : '#22c55e');
    const bar = (p, c) => `<div class="ubar"><i style="width:${p}%;background:${c}"></i></div>`;
    const memLbl = hasMem ? `${num(mem)}% 内存` : (running ? '未知' : '0% 内存');
    return `<div class="usage-cell">` +
      `<div class="usage-row">${bar(cpu, color(cpu))}<span class="ulabel">${num(cpu)}% CPU</span></div>` +
      `<div class="usage-row">${bar(mem, hasMem ? color(mem) : '#94a3b8')}<span class="ulabel">${memLbl}</span></div>` +
      `</div>`;
  },

  /* 操作下拉：定位与收起在 app.js 的 toggleDD/placeDropdown 里（首页与虚机列表同一套） */
  openConsole(vmid) { window.open('console.html?vmid=' + vmid, '_blank'); },
  /* 删除：与虚机列表同款二次确认（输入 VMID 才执行），避免误点 */
  async del(vmid, name) {
    const input = window.prompt(`高危操作：删除虚拟机 vm ${vmid} (${name}) 将同时删除其磁盘与备份引用，且不可恢复！\n如确认，请输入 VMID（${vmid}）：`, '');
    if (input === null) return;
    if (input.trim() !== String(vmid)) { toast('VMID 不匹配，已取消', false); return; }
    try {
      await API.req('DELETE', `/api/vms/${vmid}?confirm=${vmid}`);
      toast('删除指令已下发');
      setTimeout(() => location.reload(), 3000);
    } catch (e) { toast(e.message, false); }
  },
  async power(vmid, action) {
    const names = { start: '开机', shutdown: '软关机', stop: '断电关机', reboot: '重启' };
    if (!await confirmAction(`确认对虚拟机 vm ${vmid} 执行「${names[action]}」？`)) return;
    try {
      await API.post(`/api/vms/${vmid}/${action}`);
      toast(`${names[action]}指令已下发`);
      setTimeout(() => location.reload(), 2500);
    } catch (e) { toast(e.message, false); }
  },
  /* 操作列：菜单项与虚机列表完全一致（对齐 KVM vm-list 的「控制台 / 更多」两列） */
  actionsCell(v) {
    const running = v.status === 'running';
    const dis = running ? '' : 'disabled';
    // 跳到详情页并可选带上 ?panel= / ?tab=（& 在属性里写成 &amp;，浏览器解码后仍是 &）
    const go = s => `onclick="location.href='vm-detail.html?vmid=${v.vmid}${s.replace(/&/g, '&amp;')}'"`;
    return `<div class="actions-cell">
      <div class="dropdown" data-dd="console-${v.vmid}">
        <span class="action-link" onclick="toggleDD('console-${v.vmid}')">控制台 <span class="arrow">▾</span></span>
        <div class="dropdown-menu">
          <button class="dropdown-item" ${dis} onclick="HOME.openConsole(${v.vmid})">网页控制台</button>
        </div>
      </div>
      <div class="dropdown" data-dd="more-${v.vmid}">
        <span class="action-link" onclick="toggleDD('more-${v.vmid}')">更多 <span class="arrow">▾</span></span>
        <div class="dropdown-menu">
          <button class="dropdown-item" ${running ? 'disabled' : ''} onclick="HOME.power(${v.vmid},'start')">开机</button>
          <button class="dropdown-item" ${dis} onclick="HOME.power(${v.vmid},'shutdown')">软关机</button>
          <button class="dropdown-item" ${dis} onclick="HOME.power(${v.vmid},'stop')">断电关机</button>
          <button class="dropdown-item" ${dis} onclick="HOME.power(${v.vmid},'reboot')">重启</button>
          <div class="dropdown-divider"></div>
          <button class="dropdown-item" onclick="openIsoPicker(${v.vmid})">挂载光盘</button>
          <button class="dropdown-item" onclick="ejectCdrom(${v.vmid})">弹出光盘</button>
          <button class="dropdown-item" ${go('&panel=boot')}>启动顺序</button>
          <div class="dropdown-divider"></div>
          <button class="dropdown-item" ${go('')}>查看详情</button>
          <button class="dropdown-item" ${go('&panel=edit')}>编辑配置</button>
          <button class="dropdown-item" ${go('&tab=migrate')}>迁移</button>
          <div class="dropdown-divider"></div>
          <button class="dropdown-item danger" onclick="HOME.del(${v.vmid}, '${(v.name || '').replace(/'/g, '')}')">删除</button>
        </div>
      </div>
    </div>`;
  },
};
