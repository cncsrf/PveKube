/* ===== 面板前端 API 封装 ===== */
const API = {
  async req(method, url, body) {
    const opt = { method, headers: {} };
    if (body !== undefined) {
      opt.headers['Content-Type'] = 'application/json';
      opt.body = JSON.stringify(body);
    }
    const resp = await fetch(url, opt);
    let json = null;
    try { json = await resp.json(); } catch (e) { /* 非 JSON */ }
    if (resp.status === 401 && !url.includes('/api/login')) {
      // 已在登录页则不再跳转，避免无限刷新
      if (!location.pathname.endsWith('login.html')) location.href = 'login.html';
      throw new Error('未登录');
    }
    if (!resp.ok || (json && json.code !== 0)) {
      throw new Error((json && json.msg) || ('HTTP ' + resp.status));
    }
    return json ? json.data : null;
  },
  get(url) { return this.req('GET', url); },
  post(url, body) { return this.req('POST', url, body); },
  put(url, body) { return this.req('PUT', url, body); },
  del(url) { return this.req('DELETE', url); },
};

/* 登录守卫：所有页面加载时调用 */
async function requireLogin() {
  try { return await API.get('/api/me'); }
  catch (e) { return null; }
}

/* 转义：所有拼进 innerHTML 的服务端数据都要过它。
   虚拟机名/快照描述/ISO 文件名来自 PVE，PVE 侧允许的字符比我们宽，直接插会被当 HTML 解析（存储型 XSS）。 */
function esc(v) {
  return String(v == null ? '' : v).replace(/[&<>"']/g, c => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
  }[c]));
}

/* ===== 格式化 ===== */
function fmtSize(bytes) {
  if (!bytes || bytes <= 0) return '—';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0, v = bytes;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  return v.toFixed(v >= 100 ? 0 : 1) + ' ' + units[i];
}
function fmtUptime(sec) {
  if (!sec || sec <= 0) return '—';
  const d = Math.floor(sec / 86400), h = Math.floor(sec % 86400 / 3600), m = Math.floor(sec % 3600 / 60);
  return d > 0 ? `${d} 天 ${h} 小时` : (h > 0 ? `${h} 小时 ${m} 分` : `${m} 分钟`);
}
function fmtPct(v) { return (v * 100).toFixed(v < 0.1 ? 1 : 0) + '%'; }
function fmtTime(ts) {
  if (!ts) return '—';
  const d = new Date(ts * 1000);
  const p = n => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}
function parseTags(str) {
  return (str || '').split(/[;,]/).map(s => s.trim()).filter(Boolean);
}
/* 运行状态：VirtKube 同款——彩色小圆点 + 文字，无背景色块 */
function statusTag(status) {
  return status === 'running'
    ? '<span class="status-badge running"><i class="dot"></i>运行中</span>'
    : '<span class="status-badge shutoff"><i class="dot"></i>已关机</span>';
}

/* ===== rrddata → spark() 时序 ===== */
function seriesFromRows(rows, keys) {
  return keys.map(k => ({ key: k, data: rows.filter(r => r[k] != null).map(r => r[k]) }));
}
function xLabelsFromRows(rows) {
  return rows.filter(r => Object.keys(r).some(k => k !== 'time' && r[k] != null))
    .map(r => {
      const d = new Date(r.time * 1000);
      return String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
    });
}

/* ===== 通用 UI ===== */
function toast(msg, ok = true) {
  const el = document.createElement('div');
  el.textContent = msg;
  el.style.cssText = `position:fixed;top:76px;left:50%;transform:translateX(-50%);z-index:999;padding:12px 20px;border-radius:8px;
    color:#fff;font-size:13px;box-shadow:0 6px 24px rgba(0,0,0,.2);background:${ok ? '#10b981' : '#ef4444'}`;
  document.body.appendChild(el);
  setTimeout(() => el.remove(), 2600);
}
async function confirmAction(msg) { return window.confirm(msg); }
