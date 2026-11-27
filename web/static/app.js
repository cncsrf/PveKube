/* ===== 共享：导航注入 + 迷你图表（带悬浮提示） ===== */
(function () {
  // 单机优先：日常动线只围绕当前这台 PVE
  const nav = [
    ['index.html', '首页'],
    ['vms.html', '虚机列表'],
    ['disks.html', '存储管理'],
    ['iso.html', '镜像管理'],
    ['nodes.html', '节点概览'],
    ['monitor.html', '健康监测'],
    { label: '系统管理', items: [
        ['settings.html?tab=site', '站点信息'],
        ['settings.html?tab=account', '账号安全'],
        ['settings.html?tab=backup', '备份恢复'],
        ['settings.html?tab=env', '运行环境'],
        ['settings.html?tab=audit', '审计日志'],
    ] },
  ];
  const cur = location.pathname.split('/').pop().split('?')[0] || 'index.html';
  const curTab = new URLSearchParams(location.search).get('tab') || '';
  const pageOf = h => h.split('?')[0];
  const tabOf = h => { const m = h.match(/[?&]tab=([^&]+)/); return m ? m[1] : ''; };
  const logo = '<svg viewBox="0 0 24 24" fill="none"><rect x="3" y="3" width="8" height="8" rx="2" fill="#fff" opacity=".9"/><rect x="13" y="3" width="8" height="8" rx="2" fill="#fff" opacity=".6"/><rect x="3" y="13" width="8" height="8" rx="2" fill="#fff" opacity=".6"/><rect x="13" y="13" width="8" height="8" rx="2" fill="#fff" opacity=".9"/></svg>';
  // 右上角：当前 PVE 主机状态胶囊 + 弹出详情；头像指向系统配置（去掉小图标，更干净）
  const navRight = `
    <div class="nav-right">
      <div class="host-chip" id="hostChip" onclick="toggleHostMenu()">
        <span class="dot" id="hostDot"></span>
        <span id="hostLabel">连接中…</span>
      </div>
      <div class="host-pop" id="hostPop">
        <div class="host-pop-head">当前节点（点击切换）</div>
        <div class="host-pop-nodes" id="popNodes"><div class="hn-empty">加载中…</div></div>
        <div class="host-pop-row"><span class="k">名称</span><b id="popInst">—</b></div>
        <div class="host-pop-row"><span class="k">节点 IP</span><b id="popNodeIp">—</b></div>
        <div class="host-pop-row"><span class="k">API 入口</span><a id="popUrl" href="#" target="_blank" rel="noopener" class="mono">—</a></div>
        <div class="host-pop-mode" id="popMode">集群模式</div>
        <div class="host-pop-actions">
          <a id="popNative" href="#" target="_blank" rel="noopener" class="pop-link">打开 PVE 原生面板</a>
          <a href="nodes.html" class="pop-link">节点概览</a>
        </div>
      </div>
      <div class="user-menu" id="userMenu">
        <button class="avatar" id="avatar" type="button" title="账号"><i class="fa-regular fa-user"></i></button>
        <div class="user-pop" id="userPop">
          <a class="user-pop-item" href="settings.html?tab=site">站点信息</a>
          <a class="user-pop-item" href="settings.html?tab=account">账号安全</a>
          <a class="user-pop-item" href="settings.html?tab=audit">审计日志</a>
          <div class="user-pop-sep"></div>
          <button class="user-pop-item danger" type="button" id="logoutBtn">退出登录</button>
        </div>
      </div>
    </div>`;
  function renderNav(n) {
    if (Array.isArray(n)) {
      return '<a href="' + n[0] + '" class="' + (cur === n[0] ? 'active' : '') + '">' + n[1] + '</a>';
    }
    const items = n.items;
    const parentActive = items.some(i => pageOf(i[0]) === cur && (tabOf(i[0]) === curTab || (curTab === '' && i[0] === items[0][0])));
    const links = items.map((i, k) =>
      '<a href="' + i[0] + '" class="' + (pageOf(i[0]) === cur && (tabOf(i[0]) === curTab || (curTab === '' && k === 0)) ? 'active' : '') + '">' + i[1] + '</a>'
    ).join('');
    return '<div class="nav-dropdown' + (parentActive ? ' active' : '') + '">' +
      '<a class="nav-drop-trigger" href="' + items[0][0] + '">' + n.label + '</a>' +
      '<div class="nav-drop-menu">' + links + '</div></div>';
  }
  document.getElementById('navbar').innerHTML =
    '<div class="logo">' + logo + '<span id="siteName">维立方 PVE 管理面板</span></div>' +
    '<div class="nav-links">' + nav.map(renderNav).join('') + '</div>' +
    navRight;
  // 主机状态弹层：点胶囊开/关，点别处关闭
  window.toggleHostMenu = function () {
    document.getElementById('hostPop').classList.toggle('open');
  };
  document.addEventListener('click', e => {
    const pop = document.getElementById('hostPop');
    if (pop && !pop.contains(e.target) && !document.getElementById('hostChip').contains(e.target)) {
      pop.classList.remove('open');
    }
  });
  // 小人头像下拉：悬停即展开（对齐 KVM），触屏设备退化为点击
  const userMenu = document.getElementById('userMenu');
  const userPop = document.getElementById('userPop');
  const hoverable = window.matchMedia('(hover: hover)').matches;
  userMenu.addEventListener('mouseenter', () => {
    // 和右侧节点胶囊弹层互斥，避免两个浮层叠在一起
    const hp = document.getElementById('hostPop');
    if (hp) hp.classList.remove('open');
    if (!hoverable) userPop.classList.add('open');
  });
  document.getElementById('avatar').addEventListener('click', e => {
    e.stopPropagation();
    if (!hoverable) userPop.classList.toggle('open');
  });
  document.addEventListener('click', e => {
    if (!userPop.contains(e.target)) userPop.classList.remove('open');
  });
  document.addEventListener('keydown', e => {
    if (e.key === 'Escape') userPop.classList.remove('open');
  });
  document.getElementById('logoutBtn').addEventListener('click', function () {
    this.disabled = true;
    this.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i>正在退出…';
    // 后端会删会话并清 Cookie；即使请求失败也一律回登录页，避免卡在已失效的界面
    API.post('/api/logout').catch(() => { }).then(() => { location.href = 'login.html'; });
  });
  // 系统管理下拉：点触发按钮切换展开，点菜单外区域收起
  document.addEventListener('click', e => {
    const dd = document.querySelector('.nav-dropdown.open');
    if (dd && !dd.contains(e.target)) dd.classList.remove('open');
  });
  document.querySelectorAll('.nav-drop-trigger').forEach(t => {
    t.addEventListener('click', e => {
      e.preventDefault();
      t.closest('.nav-dropdown').classList.toggle('open');
    });
  });
  // 切换当前节点：只改 Cookie（集群共用一套凭据），刷新生效
  window.switchNode = function (node, cur) {
    if (!node || node === cur) return;
    API.post('/api/node', { node: node }).then(() => location.reload())
      .catch(e => toast('切换节点失败：' + e.message, false));
  };

  // 站点名称 / 页脚走 /api/me 一起带回，避免每页多一次请求
  function applyBrand(siteName, footer) {
    if (siteName) {
      const el = document.getElementById('siteName');
      if (el) el.textContent = siteName;
      document.title = document.title.replace(/ - .*$/, ' - ' + siteName);
    }
    const ft = document.querySelector('footer');
    if (ft && footer) ft.textContent = footer;
  }
  if (typeof API !== 'undefined') {
    API.get('/api/me').then(me => {
      // 胶囊带 IP：节点名可能是 pve 这种看不出来的名字，配上 IP 才好认
      document.getElementById('hostLabel').textContent =
        (me.instance || 'PVE 主机') + (me.node ? ' · ' + me.node : '') + (me.nodeIp ? ' · ' + me.nodeIp : '');
      document.getElementById('popInst').textContent = me.instance || '—';
      const pip = document.getElementById('popNodeIp');
      if (pip) pip.textContent = me.nodeIp || '—';
      const list = me.nodes || [];
      const box = document.getElementById('popNodes');
      if (box) {
        box.innerHTML = list.map(n =>
          '<button type="button" class="host-node' + (n.name === me.node ? ' on' : '') + '" data-node="' + n.name + '">' +
            '<span class="dot ' + (n.status === 'online' ? 'green' : 'gray') + '"></span>' +
            '<span class="hn-name">' + n.name + '</span>' +
            '<span class="hn-tag">' + (n.name === me.node ? '当前' : '切换') + '</span>' +
          '</button>').join('') || '<div class="hn-empty">没有可用节点</div>';
        box.querySelectorAll('.host-node').forEach(b => {
          b.addEventListener('click', function () { switchNode(this.dataset.node, me.node); });
        });
      }
      const mode = document.getElementById('popMode');
      if (mode) mode.textContent = list.length > 1 ? ('集群模式 · ' + list.length + ' 个节点') : '单机模式';
      const u = document.getElementById('popUrl');
      u.textContent = (me.pveUrl || '').replace('https://', '');
      if (me.pveUrl) u.href = me.pveUrl;
      const nat = document.getElementById('popNative');
      if (nat && me.pveUrl) nat.href = me.pveUrl;
      document.getElementById('hostDot').classList.add('green');
      applyBrand(me.siteName, me.footer);
    }).catch(() => {
      document.getElementById('hostLabel').textContent = '连接失败';
      document.getElementById('hostDot').classList.add('red');
    });
  }
})();

/* ===== 迷你折线图（canvas，无依赖，带悬浮十字线与数值提示） ===== */
window.spark = function (canvas, series, opts) {
  opts = opts || {};
  canvas.__sparkOpts = { series, opts };
  drawSpark(canvas, opts.hover === undefined ? -1 : opts.hover);

  // 只绑定一次交互事件
  if (!canvas.__hoverBound) {
    canvas.__hoverBound = true;
    const tip = document.createElement('div');
    tip.className = 'chart-tooltip';
    canvas.parentElement.style.position = 'relative';
    canvas.parentElement.appendChild(tip);

    canvas.addEventListener('mousemove', e => {
      const st = canvas.__sparkOpts;
      if (!st) return;
      const rect = canvas.getBoundingClientRect();
      const n = Math.max(...st.series.map(s => s.data.length));
      if (!n) return;
      const padL = st.opts.yAxis === false ? 6 : 42, padR = 8;
      const rel = e.clientX - rect.left;
      const i = Math.max(0, Math.min(n - 1, Math.round((rel - padL) / (rect.width - padL - padR) * (n - 1))));
      if (i !== st.opts.hover) {
        st.opts.hover = i;
        drawSpark(canvas, i);
      }
      // 提示框内容
      const labels = st.opts.xLabels || [];
      const rows = [];
      if (labels[i]) rows.push(`<div style="opacity:.75;margin-bottom:2px">${labels[i]}</div>`);
      st.series.forEach((s, si) => {
        if (!s.data.length) return;
        const v = s.data[Math.min(i, s.data.length - 1)];
        const color = (st.opts.colors || ['#2f7bf0', '#10b981', '#f59e0b'])[si % 3];
        const fv = st.opts.fmtVal ? st.opts.fmtVal(v) : Math.round(v);
        const name = (st.opts.labels && st.opts.labels[si]) || '系列' + (si + 1);
        rows.push(`<div><i style="display:inline-block;width:8px;height:8px;border-radius:2px;background:${color};margin-right:6px"></i>${name} <b style="margin-left:6px">${fv}</b></div>`);
      });
      tip.innerHTML = rows.join('');
      tip.style.display = 'block';
      const pw = canvas.parentElement.clientWidth;
      let tx = rel + 14;
      if (tx + tip.offsetWidth > pw - 4) tx = rel - tip.offsetWidth - 14;
      tip.style.left = Math.max(0, tx) + 'px';
      tip.style.top = (e.clientY - rect.top - tip.offsetHeight / 2) + 'px';
    });
    canvas.addEventListener('mouseleave', () => {
      tip.style.display = 'none';
      const st = canvas.__sparkOpts;
      if (st && st.opts.hover !== undefined) { st.opts.hover = undefined; drawSpark(canvas, -1); }
    });
  }
};

function drawSpark(canvas, hoverIdx) {
  const { series, opts } = canvas.__sparkOpts;
  const dpr = window.devicePixelRatio || 1;
  const W = canvas.clientWidth, H = canvas.clientHeight || (opts.height || 160);
  canvas.width = W * dpr; canvas.height = H * dpr;
  const ctx = canvas.getContext('2d'); ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  const colors = opts.colors || ['#2f7bf0', '#10b981', '#f59e0b'];
  const nonEmpty = series.filter(s => s.data.length > 0);
  if (nonEmpty.length === 0) {
    ctx.fillStyle = '#8492a6'; ctx.font = '12px system-ui';
    ctx.fillText('暂无监控数据', W / 2 - 40, H / 2);
    return;
  }
  let max = 0, min = Infinity;
  nonEmpty.forEach(s => s.data.forEach(v => { if (v > max) max = v; if (v < min) min = v; }));
  if (max === min) max = min + 1;
  max = max * 1.1; min = Math.max(0, min * 0.9);
  // 可选固定量程：百分比类图若不钳制，接近 100% 的平稳曲线会把纵轴撑出 102% 这种假刻度
  if (opts.yMax != null) max = Math.min(max, opts.yMax);
  if (opts.yMin != null) min = Math.max(min, opts.yMin);
  if (max <= min) max = min + 1;
  const padL = opts.yAxis === false ? 6 : 42, padR = 8, padT = 10, padB = 18;
  const n = Math.max(...nonEmpty.map(s => s.data.length));
  const x = i => padL + (W - padL - padR) * i / (n - 1);
  const y = v => padT + (H - padT - padB) * (1 - (v - min) / (max - min));
  ctx.font = '10px system-ui'; ctx.fillStyle = '#8492a6'; ctx.strokeStyle = '#eef1f6';
  const rows = opts.yAxis === false ? 2 : 4;
  for (let r = 0; r <= rows; r++) {
    const yy = padT + (H - padT - padB) * r / rows;
    ctx.beginPath(); ctx.moveTo(padL, yy); ctx.lineTo(W - padR, yy); ctx.stroke();
    if (opts.yAxis !== false) {
      const val = max - (max - min) * r / rows;
      ctx.fillText(opts.fmtVal ? opts.fmtVal(val) : (val < 10 ? val.toFixed(1) : val.toFixed(0)), 2, yy + 3);
    }
  }
  nonEmpty.forEach((s, si) => {
    const c = colors[(series.indexOf(s)) % colors.length];
    const len = s.data.length;
    ctx.beginPath();
    if (opts.smooth && len > 2) {
      // 相邻点中点作锚，二次贝塞尔穿过每个点，曲线更圆润、不再像锯齿
      ctx.moveTo(x(0), y(s.data[0]));
      for (let i = 1; i < len - 1; i++) {
        ctx.quadraticCurveTo(x(i), y(s.data[i]),
          (x(i) + x(i + 1)) / 2, (y(s.data[i]) + y(s.data[i + 1])) / 2);
      }
      ctx.quadraticCurveTo(x(len - 1), y(s.data[len - 1]), x(len - 1), y(s.data[len - 1]));
    } else {
      s.data.forEach((v, i) => i ? ctx.lineTo(x(i), y(v)) : ctx.moveTo(x(i), y(v)));
    }
    ctx.strokeStyle = c; ctx.lineWidth = 1.8; ctx.stroke();
    ctx.lineTo(x(len - 1), H - padB); ctx.lineTo(x(0), H - padB); ctx.closePath();
    const g = ctx.createLinearGradient(0, padT, 0, H - padB);
    g.addColorStop(0, c + '33'); g.addColorStop(1, c + '05');
    ctx.fillStyle = g; ctx.fill();
  });
  // 悬浮：十字线 + 数据点
  if (hoverIdx >= 0) {
    const hx = x(Math.min(hoverIdx, n - 1));
    ctx.strokeStyle = '#9db6dd'; ctx.setLineDash([3, 3]); ctx.lineWidth = 1;
    ctx.beginPath(); ctx.moveTo(hx, padT); ctx.lineTo(hx, H - padB); ctx.stroke();
    ctx.setLineDash([]);
    nonEmpty.forEach((s, si) => {
      if (!s.data.length) return;
      const i = Math.min(hoverIdx, s.data.length - 1);
      const c = colors[(series.indexOf(s)) % colors.length];
      ctx.beginPath(); ctx.arc(x(i), y(s.data[i]), 3.2, 0, 7);
      ctx.fillStyle = c; ctx.fill();
      ctx.strokeStyle = '#fff'; ctx.lineWidth = 1.4; ctx.stroke();
    });
  }
  if (opts.xLabels && opts.xLabels.length) {
    ctx.fillStyle = '#8492a6'; ctx.font = '10px system-ui';
    const xl = opts.xLabels;
    xl.forEach((t, i) => {
      if (i % Math.ceil(xl.length / 6) === 0) ctx.fillText(t, x(i) - 10, H - 4);
    });
  }
}

/* ===== 窗口尺寸变化：按新宽度重绘图表，不再整页刷新 ===== */
let __resizeTimer = null;
window.addEventListener('resize', () => {
  clearTimeout(__resizeTimer);
  __resizeTimer = setTimeout(() => {
    document.querySelectorAll('canvas').forEach(c => {
      if (c.__sparkOpts) spark(c, c.__sparkOpts.series, c.__sparkOpts.opts);
    });
  }, 180);
});

/* ===== 表格「操作」列下拉（首页 / 虚机列表共用） =====
   菜单是 position:fixed，必须由 JS 给 top/left。不给就用它在单元格里的静态位置，
   靠页面底部的行看起来就是「菜单被表格裁掉、点了没反应」。规则：
   默认贴在触发器下沿；下方放不下就向上翻；左右夹在视口内；菜单比视口还高时内部滚动。 */
function placeDropdown(el) {
  const trigger = el.querySelector('.action-link');
  const menu = el.querySelector('.dropdown-menu');
  if (!trigger || !menu) return;
  const pad = 8, vh = window.innerHeight, vw = window.innerWidth;
  const r = trigger.getBoundingClientRect();
  // 顶部导航是 sticky 的，菜单上翻时别盖住它
  const nav = document.querySelector('.navbar');
  const topBound = (nav ? nav.offsetHeight : 0) + 4;
  const botBound = vh - pad;
  menu.style.maxHeight = Math.max(160, botBound - topBound) + 'px';
  menu.style.overflowY = 'auto';
  const mw = menu.offsetWidth || 124;
  const mh = menu.offsetHeight || 200;
  let top = r.bottom + 4;
  if (top + mh > botBound) top = Math.max(topBound, r.top - mh - 4);
  if (top + mh > botBound) top = Math.max(topBound, botBound - mh);
  const left = Math.max(pad, Math.min(r.left + r.width - mw, vw - mw - pad));
  menu.style.top = Math.round(top) + 'px';
  menu.style.left = Math.round(left) + 'px';
}

function toggleDD(id) {
  document.querySelectorAll('.dropdown.open').forEach(d => { if (d.dataset.dd !== id) d.classList.remove('open'); });
  const el = document.querySelector('.dropdown[data-dd="' + id + '"]');
  if (!el) return;
  if (el.classList.contains('open')) { el.classList.remove('open'); return; }
  el.classList.add('open');
  placeDropdown(el);
}

/* 点空白处收起；任何滚动（含表格横向滚动）、窗口尺寸变化也收起 ——
   fixed 定位不会跟随触发器移动，留着就会飘在别处 */
document.addEventListener('click', e => {
  if (!e.target.closest('.dropdown')) document.querySelectorAll('.dropdown.open').forEach(d => d.classList.remove('open'));
});
window.addEventListener('scroll', () => {
  document.querySelectorAll('.dropdown.open').forEach(d => d.classList.remove('open'));
}, true);
window.addEventListener('resize', () => {
  document.querySelectorAll('.dropdown.open').forEach(d => d.classList.remove('open'));
});

/* ===== 列表页「挂载光盘」弹层 =====
   接口与详情页同源：GET /api/vms/{id} 读当前光驱 → GET /api/iso?node= 列该节点镜像 →
   PUT /api/vms/{id}/config {cdrom} 挂载 / 弹出（空串 = 弹出，设备保留，随时能再挂回）。
   DOM 首次调用时才创建，不给列表页增加体积。 */
let ISO_TARGET = 0;

function ensureIsoModal() {
  let ov = document.getElementById('isoPickModal');
  if (ov) return ov;
  ov = document.createElement('div');
  ov.id = 'isoPickModal';
  ov.className = 'modal-overlay';
  ov.innerHTML =
    '<div class="modal-box">' +
      '<h3><i class="fa-solid fa-compact-disc"></i> 挂载光盘</h3>' +
      '<p class="modal-sub">虚拟机：<b id="ipName">—</b></p>' +
      '<div class="edit-field"><label>光驱镜像</label>' +
        '<select id="ipSelect"><option value="none">读取中…</option></select>' +
        '<span class="hint" id="ipHint">—</span>' +
      '</div>' +
      '<div class="banner blue" id="ipRunTip" style="display:none"><i class="fa-solid fa-circle-info"></i> 虚拟机运行中：换盘后要重启才会从新介质引导。</div>' +
      '<div class="modal-actions">' +
        '<button class="btn-sm" onclick="closeIsoPicker()">取消</button>' +
        '<button class="btn-sm primary" id="ipSave" onclick="saveIsoPicker()">保存</button>' +
      '</div>' +
    '</div>';
  ov.addEventListener('click', e => { if (e.target === ov) closeIsoPicker(); });
  document.addEventListener('keydown', e => { if (e.key === 'Escape') closeIsoPicker(); });
  document.body.appendChild(ov);
  return ov;
}

async function openIsoPicker(vmid) {
  const ov = ensureIsoModal();
  ISO_TARGET = vmid;
  const sel = document.getElementById('ipSelect');
  const hint = document.getElementById('ipHint');
  document.getElementById('ipName').textContent = 'vm ' + vmid;
  document.getElementById('ipRunTip').style.display = 'none';
  sel.innerHTML = '<option value="none">读取中…</option>';
  hint.textContent = '—';
  ov.classList.add('open');

  let d = null;
  try { d = await API.get('/api/vms/' + vmid); } catch (e) { /* 详情取不到仍旧可列出镜像 */ }
  const vm = (d && d.vm) || {}, cfg = (d && d.config) || {};
  document.getElementById('ipName').textContent = 'vm ' + vmid + (vm.name ? '（' + vm.name + '）' : '');
  if (vm.status === 'running') document.getElementById('ipRunTip').style.display = '';
  // 光驱设备不写死 ide2：按 media=cdrom 反查（老机器可能在 sata0 / scsi1）
  const cdKey = Object.keys(cfg).sort().find(k => /media=cdrom/.test(String(cfg[k])));
  const cur = cdKey ? String(cfg[cdKey]).split(',')[0] : '';
  const mounted = cur && cur !== 'none';

  let isos = [];
  try { isos = await API.get('/api/iso?node=' + encodeURIComponent(vm.node || '')) || []; } catch (e) { isos = []; }
  sel.innerHTML = '<option value="none">不挂载（弹出光盘）</option>' + isos.map(i =>
    `<option value="${esc(i.volid)}">${esc(String(i.filename || i.volid).split('/').pop())}（${fmtSize(i.size)}）</option>`).join('');
  // 已挂载但不在本节点列表里的镜像（换了节点、换了存储）也要能显示出来
  if (mounted && !isos.some(i => i.volid === cur)) {
    sel.insertAdjacentHTML('beforeend', `<option value="${esc(cur)}">${esc(cur.split('/').pop())}（当前挂载）</option>`);
  }
  sel.value = mounted ? cur : 'none';
  hint.textContent = mounted ? '已挂载 ' + cur.split('/').pop() : '光驱为空，需要装系统或修复时再挂上 ISO';
}

function closeIsoPicker() {
  const ov = document.getElementById('isoPickModal');
  if (ov) ov.classList.remove('open');
  ISO_TARGET = 0;
}

async function saveIsoPicker() {
  if (!ISO_TARGET) return;
  const vmid = ISO_TARGET;
  const v = document.getElementById('ipSelect').value;
  const btn = document.getElementById('ipSave');
  btn.disabled = true;
  try {
    await API.put(`/api/vms/${vmid}/config`, { cdrom: v === 'none' ? '' : v });
    closeIsoPicker();
    toast(v === 'none' ? '光盘已弹出' : '镜像已挂载');
  } catch (e) { toast(e.message, false); } finally { btn.disabled = false; }
}

/* 弹出光盘：空串 → PVE 侧 <光驱>=none,media=cdrom（设备保留，不删槽位） */
async function ejectCdrom(vmid) {
  try {
    await API.put(`/api/vms/${vmid}/config`, { cdrom: '' });
    toast('光盘已弹出');
  } catch (e) { toast(e.message, false); }
}
