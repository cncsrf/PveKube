/* ===== 健康监测页面 ===== */
const MON = { range: '24h', memTotal: 0 };

function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
}
function pctColor(v) {
  if (v >= 90) return '#ef4444';
  if (v >= 75) return '#f59e0b';
  return '#22c55e';
}
function setGauge(valId, barId, pct) {
  const v = (pct == null || isNaN(pct)) ? 0 : pct;
  document.getElementById(valId).innerHTML = Math.round(v) + '<small>%</small>';
  const bar = document.getElementById(barId);
  bar.style.width = Math.max(0, Math.min(100, v)) + '%';
  bar.style.background = pctColor(v);
}
function barCell(v) {
  const vv = Math.max(0, Math.min(100, v || 0));
  return '<div style="display:flex;align-items:center;gap:8px;justify-content:center">' +
    '<div style="width:64px;height:4px;border-radius:4px;background:#eef2f6;overflow:hidden">' +
    '<i style="display:block;height:100%;width:' + vv + '%;background:' + pctColor(vv) + '"></i></div>' +
    '<span style="min-width:36px;text-align:right">' + vv.toFixed(0) + '%</span></div>';
}

async function loadMonitor() {
  const d = await API.get('/api/monitor');
  MON.memTotal = d.mem.total || 0;

  // 四项仪表
  setGauge('gCpu', 'gCpuBar', d.cpu.pct);
  setGauge('gMem', 'gMemBar', d.mem.pct);
  if (d.swap.total > 0) {
    const sp = d.swap.used / d.swap.total * 100;
    document.getElementById('gSwap').innerHTML = Math.round(sp) + '<small>%</small>';
    document.getElementById('gSwapBar').style.width = sp + '%';
    document.getElementById('gSwapBar').style.background = pctColor(sp);
  } else {
    document.getElementById('gSwap').innerHTML = '未启用<small></small>';
    document.getElementById('gSwapBar').style.width = '0%';
  }
  setGauge('gRoot', 'gRootBar', d.rootfs.pct);

  renderDisks(d.disks);
  renderVmTop(d.vms);
}

function renderDisks(disks) {
  document.getElementById('diskCount').textContent = disks.length ? (disks.length + ' 块') : '';
  const tb = document.getElementById('diskRows');
  if (!disks.length) { tb.innerHTML = '<tr><td colspan="6" class="empty">未采集到磁盘信息</td></tr>'; return; }
  tb.innerHTML = disks.map(d => {
    const h = (d.health || '').toUpperCase();
    let hcell;
    if (h === 'PASSED' || h === 'OK') hcell = '<span class="health-tag ok">' + esc(d.health) + '</span>';
    else if (h && h !== 'UNKNOWN') hcell = '<span class="health-tag bad">' + esc(d.health) + '</span>';
    else hcell = '<span class="muted">' + esc(d.health || '—') + '</span>';
    const wear = (d.wearout && d.wearout !== 'N/A' && d.wearout !== '100') ? (d.wearout + '%') : (d.wearout || '—');
    return '<tr>' +
      '<td class="col-c mono">' + esc(d.dev || '') + '</td>' +
      '<td class="col-c muted">' + esc(d.model || '—') + '</td>' +
      '<td class="col-c">' + esc(d.type || '—') + '</td>' +
      '<td class="col-c">' + hcell + '</td>' +
      '<td class="col-c">' + esc(wear) + '</td>' +
      '<td class="col-c">' + esc(d.used || '—') + '</td>' +
      '</tr>';
  }).join('');
}

function renderVmTop(vms) {
  document.getElementById('vmCount').textContent = '共 ' + vms.total + ' 台（运行 ' + vms.running + ' / 关机 ' + vms.stopped + '）';
  const tb = document.getElementById('vmTopRows');
  if (!vms.top || !vms.top.length) { tb.innerHTML = '<tr><td colspan="8" class="empty">暂无虚拟机占用数据</td></tr>'; return; }
  const gb = b => Math.round((b || 0) / 1073741824);
  const diskText = b => (b > 0 ? gb(b) + ' GB' : '—');
  tb.innerHTML = vms.top.map(t => {
    return '<tr>' +
      '<td class="muted">' + t.vmid + '</td>' +
      '<td style="max-width:230px"><a class="vm-name" href="vm-detail.html?vmid=' + t.vmid + '" title="' + esc(t.name || ('vm-' + t.vmid)) + '">' + esc(t.name || ('vm-' + t.vmid)) + '</a></td>' +
      '<td class="col-c">' + statusTag(t.status) + '</td>' +
      '<td class="col-c">' + esc(t.node || '—') + '</td>' +
      '<td class="col-c">' + (t.maxcpu || 0) + '核/' + gb(t.maxmem) + 'G</td>' +
      '<td class="col-c">' + diskText(t.maxdisk) + '</td>' +
      '<td class="col-c">' + barCell(t.cpuPct) + '</td>' +
      '<td class="col-c">' + barCell(t.memPct) + '</td>' +
      '</tr>';
  }).join('');
}

async function loadHistory() {
  const h = await API.get('/api/monitor/history?range=' + MON.range);
  const pts = h.points || [];
  const labels = pts.map(p => {
    const d = new Date(p.time * 1000);
    return String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
  });
  const total = MON.memTotal || 1;
  window.spark(document.getElementById('cpuChart'), [{ data: pts.map(p => p.cpu) }],
    { colors: ['#2f7bf0'], yAxis: true, fmtVal: v => Math.round(v) + '%', xLabels: labels });
  window.spark(document.getElementById('memChart'), [{ data: pts.map(p => +(p.mem / total * 100).toFixed(1)) }],
    { colors: ['#10b981'], yAxis: true, fmtVal: v => Math.round(v) + '%', xLabels: labels });
  window.spark(document.getElementById('netChart'),
    [{ data: pts.map(p => +(p.netIn / 1048576).toFixed(2)) }, { data: pts.map(p => +(p.netOut / 1048576).toFixed(2)) }],
    { colors: ['#2f7bf0', '#8b5cf6'], yAxis: true, labels: ['入', '出'], fmtVal: v => v.toFixed(1) + ' MB/s', xLabels: labels });
  window.spark(document.getElementById('ioChart'),
    [{ data: pts.map(p => +(p.diskRead / 1048576).toFixed(2)) }, { data: pts.map(p => +(p.diskWrite / 1048576).toFixed(2)) }],
    { colors: ['#10b981', '#f59e0b'], yAxis: true, labels: ['读', '写'], fmtVal: v => v.toFixed(1) + ' MB/s', xLabels: labels });
  window.spark(document.getElementById('loadChart'), [{ data: pts.map(p => p.load) }],
    { colors: ['#8b5cf6'], yAxis: true, fmtVal: v => v.toFixed(2), xLabels: labels });
  // IO 压力（PVE 原生 pressureiosome / pressureiofull）
  window.spark(document.getElementById('psiChart'),
    [{ data: pts.map(p => p.psiSome || 0) }, { data: pts.map(p => p.psiFull || 0) }],
    { colors: ['#f59e0b', '#ef4444'], yAxis: true, labels: ['some', 'full'], fmtVal: v => v.toFixed(2) + '%', xLabels: labels });
}

function setRangeLbl() {
  // 卡片右上角描述已移除；元素不存在时直接跳过，避免空引用报错
  const map = { '1h': '近 1 小时', '24h': '近 24 小时', '7d': '近 7 天' };
  const t = map[MON.range];
  const cpu = document.getElementById('cpuRangeLbl');
  const mem = document.getElementById('memRangeLbl');
  if (cpu) cpu.textContent = t;
  if (mem) mem.textContent = t;
}

async function loadAll() {
  try { await loadMonitor(); } catch (e) { toast('监控概览加载失败：' + e.message, false); }
  try { await loadHistory(); } catch (e) { toast('趋势数据加载失败：' + e.message, false); }
}

document.getElementById('rangeSeg').addEventListener('click', e => {
  const b = e.target.closest('button[data-range]');
  if (!b) return;
  document.querySelectorAll('#rangeSeg button').forEach(x => x.classList.remove('active'));
  b.classList.add('active');
  MON.range = b.dataset.range;
  setRangeLbl();
  loadHistory().catch(err => toast('趋势加载失败：' + err.message, false));
});

setRangeLbl();
loadAll();
setInterval(loadAll, 30000);
