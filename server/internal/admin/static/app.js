'use strict';

function readFileView() {
  try {
    return localStorage.getItem('hsyncAdminFilesView') === 'grid' ? 'grid' : 'list';
  } catch (_) {
    return 'list';
  }
}

function saveFileView(view) {
  try {
    localStorage.setItem('hsyncAdminFilesView', view);
  } catch (_) {
    // storage may be unavailable; view still persists for this session
  }
}

const state = {
  csrf: '',
  version: '',
  tab: 'overview',
  devices: [],
  syncSets: [],
  trashFilter: '',
  files: { syncSetId: '', path: '', view: readFileView() },
};

const el = {
  loginView: document.getElementById('login-view'),
  loginForm: document.getElementById('login-form'),
  loginPassword: document.getElementById('login-password'),
  loginError: document.getElementById('login-error'),
  appView: document.getElementById('app-view'),
  tabs: document.getElementById('tabs'),
  content: document.getElementById('content'),
  version: document.getElementById('server-version'),
  logout: document.getElementById('logout-btn'),
  toast: document.getElementById('toast'),
  modal: document.getElementById('modal'),
  modalCard: document.getElementById('modal-card'),
  modalTitle: document.getElementById('modal-title'),
  modalBody: document.getElementById('modal-body'),
  modalClose: document.getElementById('modal-close'),
};

function esc(value) {
  return String(value == null ? '' : value).replace(/[&<>"']/g, (ch) => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
  }[ch]));
}

function fmtBytes(value) {
  let n = Number(value) || 0;
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  const text = i === 0 ? String(n) : n.toFixed(n >= 100 ? 0 : 1);
  return text + ' ' + units[i];
}

function fmtTime(ms) {
  if (!ms) return '—';
  const d = new Date(Number(ms));
  if (Number.isNaN(d.getTime())) return '—';
  return d.toLocaleString('zh-CN', { hour12: false });
}

const MODE_LABELS = {
  bidirectional: '双向',
  read_only: '只读',
  upload_only: '仅上传',
};

function modeLabel(mode) {
  return MODE_LABELS[mode] || mode;
}

function modeOptions(selected) {
  return Object.keys(MODE_LABELS).map((mode) =>
    `<option value="${mode}"${mode === selected ? ' selected' : ''}>${MODE_LABELS[mode]}（${mode}）</option>`
  ).join('');
}

const PREVIEW_EXT = {
  image: ['jpg', 'jpeg', 'png', 'gif', 'webp', 'bmp', 'svg'],
  pdf: ['pdf'],
  markdown: ['md', 'markdown'],
  text: ['txt', 'log', 'json', 'xml', 'yaml', 'yml', 'toml', 'ini', 'cfg', 'conf', 'csv',
    'go', 'js', 'mjs', 'ts', 'jsx', 'tsx', 'css', 'scss', 'html', 'htm', 'sh', 'bash', 'ps1',
    'py', 'java', 'kt', 'c', 'h', 'cpp', 'hpp', 'cs', 'rs', 'rb', 'php', 'sql', 'bat', 'cmd'],
  audio: ['mp3', 'wav', 'ogg', 'oga', 'm4a', 'flac', 'aac', 'opus'],
  video: ['mp4', 'webm', 'ogv', 'mov', 'm4v'],
};

function fileExt(name) {
  const index = name.lastIndexOf('.');
  return index < 0 ? '' : name.slice(index + 1).toLowerCase();
}

function previewKind(name) {
  const ext = fileExt(name);
  for (const kind of Object.keys(PREVIEW_EXT)) {
    if (PREVIEW_EXT[kind].includes(ext)) return kind;
  }
  return '';
}

function fileQuery(syncSetID, filePath) {
  return '?sync_set_id=' + encodeURIComponent(syncSetID) + '&path=' + encodeURIComponent(filePath);
}

function previewUrl(syncSetID, filePath) {
  return '/admin/api/files/preview' + fileQuery(syncSetID, filePath);
}

function thumbUrl(syncSetID, filePath, modTime) {
  return '/admin/api/files/thumb' + fileQuery(syncSetID, filePath) + '&v=' + encodeURIComponent(modTime || 0);
}

function downloadUrl(syncSetID, filePath) {
  return '/admin/api/files/download' + fileQuery(syncSetID, filePath);
}

let toastTimer = null;
function toast(message, isError) {
  el.toast.textContent = message;
  el.toast.classList.toggle('error', !!isError);
  el.toast.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { el.toast.hidden = true; }, 3200);
}

async function ensureCSRF() {
  if (state.csrf) return;
  try {
    const res = await fetch('/admin/api/session', { credentials: 'same-origin', cache: 'no-store' });
    if (res.ok) {
      const data = await res.json();
      if (data.authenticated && data.csrf_token) state.csrf = data.csrf_token;
    }
  } catch (_) {
    // fall through to the explicit error below
  }
  if (!state.csrf) throw new Error('会话已失效，请重新登录');
}

async function api(path, options) {
  const opts = Object.assign({}, options || {});
  const headers = Object.assign({}, opts.headers || {});
  if (opts.body !== undefined && opts.body !== null && typeof opts.body !== 'string') {
    headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(opts.body);
  }
  const method = (opts.method || 'GET').toUpperCase();
  // The login endpoint must work before a session exists, so it never waits for
  // a CSRF token that can only be obtained from an authenticated session.
  const needsCSRF = method !== 'GET' && method !== 'HEAD' && path !== '/admin/api/login';
  if (needsCSRF) {
    await ensureCSRF();
    headers['X-CSRF-Token'] = state.csrf;
  }
  opts.headers = headers;
  opts.credentials = 'same-origin';
  opts.cache = 'no-store';
  let res = await fetch(path, opts);
  if (res.status === 403 && method !== 'GET' && method !== 'HEAD') {
    let code = '';
    try {
      const payload = await res.clone().json();
      if (payload && payload.error) code = payload.error.code;
    } catch (_) {
      // non-JSON error body
    }
    if (code === 'csrf_failed') {
      // The token can go stale (for example after a server restart or a slow
      // tab). Refresh it from the session endpoint and retry exactly once.
      state.csrf = '';
      try {
        await ensureCSRF();
      } catch (_) {
        // reported below as the original 403
      }
      if (state.csrf) {
        opts.headers['X-CSRF-Token'] = state.csrf;
        res = await fetch(path, opts);
      }
    }
  }
  if (res.status === 401) {
    showLogin();
    throw new Error('登录已失效，请重新登录');
  }
  if (res.status === 204) return null;
  const text = await res.text();
  let data = null;
  if (text) {
    try { data = JSON.parse(text); } catch (_) { data = text; }
  }
  if (!res.ok) {
    const message = data && data.error
      ? data.error.message
      : (typeof data === 'string' && data ? data : '请求失败（' + res.status + '）');
    throw new Error(message);
  }
  return data;
}

function showLogin() {
  state.csrf = '';
  el.appView.hidden = true;
  el.loginView.hidden = false;
  el.loginError.hidden = true;
  window.setTimeout(() => el.loginPassword.focus(), 0);
}

function showApp() {
  el.loginView.hidden = true;
  el.appView.hidden = false;
  el.version.textContent = state.version ? 'v' + state.version : '';
  render();
}

function setActiveTab() {
  el.tabs.querySelectorAll('button[data-tab]').forEach((btn) => {
    btn.classList.toggle('active', btn.dataset.tab === state.tab);
  });
}

async function boot() {
  try {
    const res = await fetch('/admin/api/session', { credentials: 'same-origin', cache: 'no-store' });
    if (!res.ok) {
      showLogin();
      return;
    }
    const data = await res.json();
    state.version = data.version || '';
    if (data.authenticated) {
      state.csrf = data.csrf_token || '';
      showApp();
    } else {
      showLogin();
    }
  } catch (_) {
    showLogin();
  }
}

el.loginForm.addEventListener('submit', async (ev) => {
  ev.preventDefault();
  el.loginError.hidden = true;
  const button = el.loginForm.querySelector('button[type="submit"]');
  button.disabled = true;
  try {
    const data = await api('/admin/api/login', {
      method: 'POST',
      body: { password: el.loginPassword.value },
    });
    state.csrf = data.csrf_token || '';
    state.version = data.version || state.version;
    el.loginPassword.value = '';
    showApp();
  } catch (err) {
    if (state.csrf) return;
    el.loginError.textContent = err.message;
    el.loginError.hidden = false;
  } finally {
    button.disabled = false;
  }
});

el.logout.addEventListener('click', async () => {
  try {
    await api('/admin/api/logout', { method: 'POST' });
  } catch (_) {
    // ignore: session may already be gone
  }
  showLogin();
});

el.tabs.addEventListener('click', (ev) => {
  const btn = ev.target.closest('button[data-tab]');
  if (!btn) return;
  state.tab = btn.dataset.tab;
  setActiveTab();
  render();
});

el.modalClose.addEventListener('click', closeModal);

function closeModal() {
  el.modal.hidden = true;
  el.modalBody.innerHTML = '';
  el.modalCard.classList.remove('wide');
}

function openModal(title, html, wide) {
  el.modalTitle.textContent = title;
  el.modalBody.innerHTML = html;
  el.modalCard.classList.toggle('wide', !!wide);
  el.modal.hidden = false;
}

async function render() {
  if (!state.csrf) return;
  el.content.innerHTML = '<p class="muted">加载中…</p>';
  try {
    switch (state.tab) {
      case 'overview': await renderOverview(); break;
      case 'devices': await renderDevices(); break;
      case 'syncsets': await renderSyncSets(); break;
      case 'trash': await renderTrash(); break;
      case 'files': await renderFiles(); break;
      case 'changes': await renderChanges(); break;
      default: await renderOverview();
    }
  } catch (err) {
    el.content.innerHTML = '<div class="panel"><p class="error">' + esc(err.message) +
      '</p><button type="button" data-action="reload">重试</button></div>';
  }
}

async function loadSyncSets(force) {
  if (!force && state.syncSets.length) return state.syncSets;
  const data = await api('/admin/api/sync-sets');
  state.syncSets = data.items || [];
  return state.syncSets;
}

function syncSetName(id) {
  const found = state.syncSets.find((s) => s.id === id);
  return found ? found.name : id;
}

async function renderOverview() {
  const data = await api('/admin/api/overview');
  state.version = data.version || state.version;
  el.version.textContent = state.version ? 'v' + state.version : '';
  const devices = data.devices || { total: 0, online: 0 };
  const files = data.files || { count: 0, bytes: 0 };
  const trash = data.trash || { count: 0, bytes: 0 };
  const sets = data.sync_set_stats || [];
  const changes = data.recent_changes || [];

  const setRows = sets.length
    ? sets.map((s) => '<tr>' +
        '<td class="mono">' + esc(s.id) + '</td>' +
        '<td>' + esc(s.name) + '</td>' +
        '<td class="mono">' + esc(s.root_path || '(data/files)') + '</td>' +
        '<td><span class="badge">' + esc(modeLabel(s.mode)) + '</span></td>' +
        '<td>' + s.files + '</td>' +
        '<td>' + fmtBytes(s.bytes) + '</td>' +
      '</tr>').join('')
    : '<tr><td colspan="6" class="empty">暂无同步集</td></tr>';

  el.content.innerHTML =
    '<div class="cards">' +
      '<div class="card"><div class="label">设备</div><div class="value">' + devices.total +
        '</div><div class="sub">在线 ' + devices.online + ' 台</div></div>' +
      '<div class="card"><div class="label">同步集</div><div class="value">' + sets.length +
        '</div><div class="sub">服务端同步根</div></div>' +
      '<div class="card"><div class="label">文件</div><div class="value">' + files.count +
        '</div><div class="sub">占用 ' + fmtBytes(files.bytes) + '</div></div>' +
      '<div class="card"><div class="label">回收站</div><div class="value">' + trash.count +
        '</div><div class="sub">占用 ' + fmtBytes(trash.bytes) + '</div></div>' +
    '</div>' +
    '<div class="panel"><h2>同步集存储</h2><table><thead><tr>' +
      '<th>ID</th><th>名称</th><th>Root</th><th>模式</th><th>文件数</th><th>占用</th>' +
    '</tr></thead><tbody>' + setRows + '</tbody></table></div>' +
    '<div class="panel"><h2>最近变更</h2>' + changesTable(changes, true) + '</div>';
}

function changesTable(items, compact) {
  if (!items.length) {
    return '<p class="empty">暂无变更记录</p>';
  }
  const rows = items.map((c) => '<tr>' +
    '<td class="mono">' + c.seq + '</td>' +
    '<td>' + esc(fmtTime(c.created_at)) + '</td>' +
    (compact ? '' : '<td class="mono">' + esc(c.sync_set_id) + '</td>') +
    '<td><span class="badge">' + esc(c.op) + '</span></td>' +
    '<td class="mono">' + esc(c.path) + '</td>' +
    '<td>' + (c.kind === 'dir' ? '目录' : fmtBytes(c.size)) + '</td>' +
    '<td>' + esc(c.device_name || '管理员') + '</td>' +
  '</tr>').join('');
  return '<table><thead><tr><th>Seq</th><th>时间</th>' +
    (compact ? '' : '<th>同步集</th>') +
    '<th>操作</th><th>路径</th><th>大小</th><th>来源设备</th>' +
    '</tr></thead><tbody>' + rows + '</tbody></table>';
}

async function renderDevices() {
  const data = await api('/admin/api/devices');
  state.devices = data.items || [];
  const rows = state.devices.length
    ? state.devices.map((d) => {
        let status;
        if (d.revoked_at) {
          status = '<span class="badge bad">已吊销</span>';
        } else if (!d.enrolled) {
          status = '<span class="badge">待登记</span>';
        } else if (d.online) {
          status = '<span class="badge ok">在线</span>';
        } else {
          status = '<span class="badge">离线</span>';
        }
        return '<tr>' +
          '<td>' + esc(d.name) + '</td>' +
          '<td>' + status + '</td>' +
          '<td>' + esc(fmtTime(d.created_at)) + '</td>' +
          '<td>' + esc(fmtTime(d.last_seen_at)) + '</td>' +
          '<td class="mono">' + esc(d.id) + '</td>' +
          '<td class="actions">' + (d.revoked_at
            ? '<button type="button" class="danger small" data-action="delete-device" data-id="' +
              esc(d.id) + '" data-name="' + esc(d.name) + '">删除</button>'
            : '<button type="button" class="danger small" data-action="revoke-device" data-id="' +
              esc(d.id) + '" data-name="' + esc(d.name) + '">吊销</button>') + '</td>' +
        '</tr>';
      }).join('')
    : '<tr><td colspan="6" class="empty">暂无设备</td></tr>';

  el.content.innerHTML =
    '<div class="panel">' +
      '<div class="panel-head"><h2>新增设备</h2></div>' +
      '<form id="device-form" class="form-row">' +
        '<div class="field grow"><label>设备名称</label>' +
          '<input name="name" required maxlength="128" placeholder="例如 pc、phone"></div>' +
        '<button type="submit" class="primary">新增设备</button>' +
      '</form>' +
      '<p class="hint">新增后注册令牌只显示一次，填到客户端向导即可完成设备公钥登记；登记后该令牌不再可用于其他设备。</p>' +
    '</div>' +
    '<div class="panel"><div class="panel-head"><h2>设备列表（' + state.devices.length + '）</h2>' +
      '<button type="button" class="small" data-action="reload">刷新</button></div>' +
      '<table><thead><tr><th>名称</th><th>状态</th><th>创建时间</th><th>最近在线</th>' +
      '<th>ID</th><th>操作</th></tr></thead><tbody>' + rows + '</tbody></table></div>';
}

function showSyncSetError(message, input) {
  const box = document.getElementById('syncset-error');
  if (box) {
    box.textContent = message;
    box.hidden = false;
  }
  if (input) input.focus();
  toast(message, true);
}

async function renderSyncSets() {
  const sets = await loadSyncSets(true);

  const rows = sets.length
    ? sets.map((s) => '<tr>' +
        '<td class="mono">' + esc(s.id) + '</td>' +
        '<td>' + esc(s.name) + '</td>' +
        '<td class="mono">' + esc(s.root_path || '(data/files)') + '</td>' +
        '<td><select data-role="mode" data-id="' + esc(s.id) + '">' + modeOptions(s.mode) + '</select></td>' +
        '<td>' + s.files + ' / ' + fmtBytes(s.bytes) + '</td>' +
        '<td class="actions">' +
          '<button type="button" class="small" data-action="save-mode" data-id="' + esc(s.id) + '">保存模式</button>' +
          '<button type="button" class="small" data-action="open-grants" data-id="' + esc(s.id) + '">设备授权</button>' +
          '<button type="button" class="small" data-action="browse-set" data-id="' + esc(s.id) + '">浏览</button>' +
        '</td>' +
      '</tr>').join('')
    : '<tr><td colspan="6" class="empty">暂无同步集</td></tr>';

  el.content.innerHTML =
    '<div class="panel">' +
      '<div class="panel-head"><h2>创建同步集</h2></div>' +
      '<form id="syncset-form" class="form-row" novalidate>' +
        '<div class="field"><label>ID</label><input name="id" required maxlength="64" placeholder="photos"></div>' +
        '<div class="field"><label>名称</label><input name="name" required maxlength="128" placeholder="Photos"></div>' +
        '<div class="field grow"><label>Root（相对 data/files）</label><input name="root" placeholder="photos，留空表示整个 data/files"></div>' +
        '<div class="field"><label>模式</label><select name="mode">' + modeOptions('bidirectional') + '</select></div>' +
        '<div class="field"><label>删除确认阈值</label><input name="threshold" type="number" min="0" value="20"></div>' +
        '<button type="submit" class="primary">创建</button>' +
      '</form>' +
      '<p id="syncset-error" class="error" hidden></p>' +
      '<p class="hint">ID 仅限小写字母、数字、下划线和短横线。Root 必须位于 data/files 内，且不能与已有同步集重叠。</p>' +
    '</div>' +
    '<div class="panel"><div class="panel-head"><h2>同步集（' + sets.length + '）</h2>' +
      '<button type="button" class="small" data-action="reload">刷新</button></div>' +
      '<table><thead><tr><th>ID</th><th>名称</th><th>Root</th><th>模式</th><th>文件 / 占用</th>' +
      '<th>操作</th></tr></thead><tbody>' + rows + '</tbody></table></div>';
}

function grantCountText(grants) {
  const total = grants.filter((g) => !g.revoked).length;
  const enabled = grants.filter((g) => g.enabled && !g.revoked).length;
  return '已授权 ' + enabled + ' / ' + total + ' 台设备';
}

function grantsModalHTML(syncSetID, grants) {
  const name = syncSetName(syncSetID);
  const items = grants.length
    ? grants.map((g) => {
        const stateHTML = '<span class="grant-state">' +
          (g.revoked ? '已吊销' : (g.enabled ? '已授权' : '未授权')) + '</span>';
        return '<label class="grant-item" data-enabled="' + (g.enabled ? '1' : '0') + '"' +
          (g.revoked ? ' data-revoked="1"' : '') + '>' +
          '<input type="checkbox" value="' + esc(g.device_id) + '"' +
            ' data-enabled="' + (g.enabled ? '1' : '0') + '"' +
            (g.enabled ? ' checked' : '') + (g.revoked ? ' disabled' : '') + '>' +
          '<span class="grant-name">' + esc(g.device_name) + '</span>' +
          (g.revoked ? '<span class="badge bad">已吊销</span>' : '') +
          stateHTML +
        '</label>';
      }).join('')
    : '<p class="empty">暂无设备，请先在“设备”页新增。</p>';

  return '<form id="grants-form" data-set="' + esc(syncSetID) + '">' +
    '<div class="grant-context">' +
      '<div class="grant-context-main">' +
        '<span class="grant-context-label">正在为同步集授权设备</span>' +
        '<span class="grant-context-set">' + esc(name) +
          '<span class="badge mono">' + esc(syncSetID) + '</span></span>' +
      '</div>' +
      '<span id="grant-count" class="grant-count">' + grantCountText(grants) + '</span>' +
    '</div>' +
    '<p class="hint">勾选表示允许该设备同步此同步集；取消勾选后保存即撤销授权。</p>' +
    '<div class="grants-grid">' + items + '</div>' +
    '<p id="grants-error" class="error" hidden></p>' +
    '<div class="grant-actions">' +
      (grants.length ? '<button type="button" class="small" data-action="grant-all">全选</button>' +
        '<button type="button" class="small" data-action="grant-none">全不选</button>' : '') +
      '<span class="grow"></span>' +
      '<button type="submit" class="primary"' + (grants.length ? '' : ' disabled') + '>保存授权</button>' +
    '</div>' +
  '</form>';
}

async function openGrantsModal(syncSetID) {
  openModal('设备授权', '<p class="muted">加载中…</p>');
  try {
    await refreshGrantsBody(syncSetID);
  } catch (err) {
    el.modalBody.innerHTML = '<p class="error">' + esc(err.message) + '</p>';
  }
}

async function refreshGrantsBody(syncSetID) {
  const grants = await api('/admin/api/sync-sets/' + encodeURIComponent(syncSetID) + '/grants');
  el.modalBody.innerHTML = grantsModalHTML(syncSetID, grants.items || []);
}

function setGrantRowState(box) {
  const row = box.closest('.grant-item');
  if (!row) return;
  row.dataset.enabled = box.checked ? '1' : '0';
  const label = row.querySelector('.grant-state');
  if (label) label.textContent = box.checked ? '已授权' : '未授权';
}

function updateGrantCount(form) {
  const counter = document.getElementById('grant-count');
  if (!form || !counter) return;
  const boxes = Array.from(form.querySelectorAll('input[type="checkbox"]:not(:disabled)'));
  counter.textContent = '已授权 ' + boxes.filter((box) => box.checked).length +
    ' / ' + boxes.length + ' 台设备';
}

async function renderTrash() {
  await loadSyncSets();
  if (!state.trashFilter && state.syncSets.length === 1) {
    state.trashFilter = state.syncSets[0].id;
  }
  const setOptions = '<option value="">全部同步集</option>' + state.syncSets.map((s) =>
    '<option value="' + esc(s.id) + '"' + (s.id === state.trashFilter ? ' selected' : '') + '>' +
    esc(s.name) + '（' + esc(s.id) + '）</option>').join('');
  const query = state.trashFilter
    ? '?limit=200&sync_set_id=' + encodeURIComponent(state.trashFilter)
    : '?limit=200';
  const data = await api('/admin/api/trash' + query);
  const items = data.items || [];
  const rows = items.length
    ? items.map((t) => '<tr>' +
        '<td class="mono">' + esc(t.original_path) + '</td>' +
        '<td class="mono">' + esc(t.sync_set_id) + '</td>' +
        '<td>' + fmtBytes(t.size) + '</td>' +
        '<td>' + esc(t.reason === 'overwrite' ? '覆盖' : '删除') + '</td>' +
        '<td>' + esc(fmtTime(t.created_at)) + '</td>' +
        '<td>' + esc(fmtTime(t.expires_at)) + '</td>' +
        '<td class="actions">' +
          '<button type="button" class="small" data-action="trash-restore" data-id="' + esc(t.id) +
            '" data-path="' + esc(t.original_path) + '">恢复</button>' +
          '<button type="button" class="danger small" data-action="trash-purge" data-id="' + esc(t.id) +
            '" data-path="' + esc(t.original_path) + '">永久删除</button>' +
        '</td>' +
      '</tr>').join('')
    : '<tr><td colspan="7" class="empty">回收站为空</td></tr>';

  el.content.innerHTML =
    '<div class="panel"><div class="panel-head"><h2>回收站（' + items.length + '）</h2>' +
      '<div class="form-row"><select id="trash-set-select">' + setOptions + '</select>' +
      '<button type="button" class="small" data-action="reload">刷新</button></div></div>' +
      '<table><thead><tr><th>原路径</th><th>同步集</th><th>大小</th><th>原因</th>' +
      '<th>删除时间</th><th>过期时间</th><th>操作</th></tr></thead><tbody>' + rows + '</tbody></table>' +
      '<p class="hint">永久删除不可恢复，需要输入 DELETE 二次确认。</p></div>';
}

function filesShellHTML(sets) {
  const setOptions = sets.map((s) =>
    '<option value="' + esc(s.id) + '"' + (s.id === state.files.syncSetId ? ' selected' : '') + '>' +
    esc(s.name) + '（' + esc(s.id) + '）</option>').join('');
  const view = state.files.view === 'grid' ? 'grid' : 'list';
  return (
    '<div class="panel">' +
      '<div class="panel-head"><h2>文件浏览</h2>' +
        '<div class="form-row">' +
          '<div class="view-toggle">' +
            '<button type="button" class="small' + (view === 'list' ? ' active' : '') +
              '" data-action="view-list">列表</button>' +
            '<button type="button" class="small' + (view === 'grid' ? ' active' : '') +
              '" data-action="view-grid">网格</button>' +
          '</div>' +
          '<button type="button" class="small" data-action="reload">刷新</button>' +
        '</div>' +
      '</div>' +
      '<div class="form-row spaced"><div class="field grow"><label>同步集</label>' +
      '<select id="files-set-select">' + setOptions + '</select></div></div>' +
      '<p id="files-hint" class="hint" hidden></p>' +
      '<div id="files-body"></div>' +
    '</div>'
  );
}

async function renderFiles() {
  const sets = await loadSyncSets();
  if (!state.files.syncSetId && sets.length) {
    state.files.syncSetId = sets[0].id;
  }
  el.content.innerHTML = filesShellHTML(sets);
  await refreshFilesBody();
}

// Re-fetch the current folder and repaint only #files-body (breadcrumb +
// table/grid), leaving the panel shell (title, view toggle, sync-set selector)
// intact so folder navigation does not flash the whole panel.
async function refreshFilesBody() {
  const body = document.getElementById('files-body');
  if (!body) {
    await renderFiles();
    return;
  }
  // Show immediate feedback while the folder listing is being fetched.
  const loadingPath = state.files.path || '';
  body.innerHTML = fileCrumbs(loadingPath) +
    '<p class="empty loading">加载中…</p>';
  const sets = await loadSyncSets();
  const selected = sets.find((s) => s.id === state.files.syncSetId);
  const view = state.files.view === 'grid' ? 'grid' : 'list';

  const listBtn = el.content.querySelector('[data-action="view-list"]');
  const gridBtn = el.content.querySelector('[data-action="view-grid"]');
  if (listBtn) listBtn.classList.toggle('active', view === 'list');
  if (gridBtn) gridBtn.classList.toggle('active', view === 'grid');

  const select = document.getElementById('files-set-select');
  if (select && select.value !== state.files.syncSetId) {
    select.value = state.files.syncSetId;
  }
  const hint = document.getElementById('files-hint');
  if (hint) {
    if (selected) {
      hint.textContent = '浏览 data/files/' + (selected.root_path || '') +
        '，路径限制在同步集根目录内。点击文件名可在线预览。列表视图可删除（进入回收站，不受同步模式限制）。';
      hint.hidden = false;
    } else {
      hint.hidden = true;
      hint.textContent = '';
    }
  }

  if (!selected) {
    body.innerHTML = '<p class="empty">请先创建同步集</p>';
    return;
  }
  const data = await api('/admin/api/files?sync_set_id=' + encodeURIComponent(state.files.syncSetId) +
    '&path=' + encodeURIComponent(state.files.path)).catch((err) => {
      body.innerHTML = fileCrumbs(loadingPath) + '<p class="empty">加载失败，请重试</p>';
      throw err;
    });
  const currentPath = data.path || '';
  body.innerHTML = view === 'grid'
    ? filesGrid(state.files.syncSetId, currentPath, data.items || [])
    : filesTable(state.files.syncSetId, currentPath, data.items || []);
}

function fileCrumbs(currentPath) {
  const crumbs = ['<button type="button" class="link" data-action="file-open" data-path="">根目录</button>'];
  if (currentPath) {
    const parts = currentPath.split('/');
    parts.forEach((part, index) => {
      const sub = parts.slice(0, index + 1).join('/');
      crumbs.push('<span>/</span>');
      crumbs.push('<button type="button" class="link" data-action="file-open" data-path="' +
        esc(sub) + '">' + esc(part) + '</button>');
    });
  }
  return '<div class="breadcrumb">' + crumbs.join('') + '</div>';
}

function filesTable(syncSetID, currentPath, items) {
  const rows = [];
  if (currentPath) {
    rows.push('<tr><td colspan="4"><button type="button" class="small" data-action="file-up">' +
      '.. 返回上级</button></td></tr>');
  }
  items.forEach((item) => {
    let nameCell;
    let actionCell = '';
    if (item.kind === 'dir') {
      nameCell = '<button type="button" class="link" data-action="file-open" data-path="' +
        esc(item.path) + '">' + esc(item.name) + '/</button>';
    } else if (previewKind(item.name)) {
      nameCell = '<button type="button" class="link" data-action="preview-file" data-path="' +
        esc(item.path) + '">' + esc(item.name) + '</button>';
      actionCell = '<a class="link" href="' + esc(downloadUrl(syncSetID, item.path)) + '">下载</a>';
    } else {
      nameCell = esc(item.name);
      actionCell = '<a class="link" href="' + esc(downloadUrl(syncSetID, item.path)) + '">下载</a>';
    }
    actionCell += ' <button type="button" class="small" data-action="file-delete" data-path="' +
      esc(item.path) + '" data-kind="' + esc(item.kind) + '">删除</button>';
    rows.push('<tr><td>' + nameCell + '</td>' +
      '<td>' + (item.kind === 'dir' ? '目录' : fmtBytes(item.size)) + '</td>' +
      '<td>' + esc(fmtTime(item.mod_time)) + '</td>' +
      '<td class="actions">' + actionCell + '</td></tr>');
  });
  if (!items.length) {
    rows.push('<tr><td colspan="4" class="empty">空目录</td></tr>');
  }
  return fileCrumbs(currentPath) +
    '<table><thead><tr><th>名称</th><th>大小</th><th>修改时间</th><th>操作</th></tr></thead><tbody>' +
    rows.join('') + '</tbody></table>';
}

function filesGrid(syncSetID, currentPath, items) {
  const tiles = [];
  if (currentPath) {
    tiles.push('<button type="button" class="file-tile" data-action="file-up">' +
      '<span class="tile-art dir">..</span><span class="tile-name">返回上级</span></button>');
  }
  items.forEach((item) => {
    if (item.kind === 'dir') {
      tiles.push('<button type="button" class="file-tile" data-action="file-open" data-path="' +
        esc(item.path) + '">' +
        '<span class="tile-art dir">目录</span>' +
        '<span class="tile-name">' + esc(item.name) + '</span></button>');
      return;
    }
    const kind = previewKind(item.name);
    let art;
    if (kind === 'image') {
      art = '<span class="tile-art thumb"><img loading="lazy" alt="" src="' +
        esc(thumbUrl(syncSetID, item.path, item.mod_time)) + '"></span>';
    } else {
      const label = (fileExt(item.name) || 'file').toUpperCase().slice(0, 5);
      art = '<span class="tile-art badge-art" data-kind="' + esc(kind || 'other') + '">' +
        esc(label) + '</span>';
    }
    const nameAndMeta = '<span class="tile-name">' + esc(item.name) + '</span>' +
      '<span class="tile-meta">' + fmtBytes(item.size) + (kind ? '' : ' · 下载') + '</span>';
    if (kind) {
      tiles.push('<button type="button" class="file-tile" data-action="preview-file" data-path="' +
        esc(item.path) + '">' + art + nameAndMeta + '</button>');
    } else {
      tiles.push('<a class="file-tile" href="' + esc(downloadUrl(syncSetID, item.path)) + '">' +
        art + nameAndMeta + '</a>');
    }
  });
  if (!items.length) {
    tiles.push('<p class="empty">空目录</p>');
  }
  return fileCrumbs(currentPath) + '<div class="file-grid">' + tiles.join('') + '</div>';
}

async function openPreview(syncSetID, filePath) {
  const name = filePath.split('/').pop();
  const url = previewUrl(syncSetID, filePath);
  const download = downloadUrl(syncSetID, filePath);
  const kind = previewKind(name);
  const actions = '<div class="preview-actions"><span class="muted mono">' + esc(filePath) + '</span>' +
    '<a class="button-link" href="' + esc(download) + '">下载</a></div>';

  if (kind === 'markdown' || kind === 'text') {
    openModal(name, actions + '<div class="preview-body"><p class="muted">加载中…</p></div>', true);
    try {
      const res = await fetch(url, { credentials: 'same-origin', cache: 'no-store' });
      if (res.status === 401) {
        closeModal();
        showLogin();
        return;
      }
      if (!res.ok) {
        let message = '预览失败（' + res.status + '）';
        try {
          const data = await res.json();
          if (data && data.error) message = data.error.message;
        } catch (_) {
          // non-JSON error body
        }
        throw new Error(message);
      }
      const truncated = res.headers.get('X-Preview-Truncated') === 'true';
      const hint = truncated ? '<p class="hint">文件较大，仅显示前 2 MiB。</p>' : '';
      if (kind === 'markdown') {
        // Server-rendered Markdown is sanitized with bluemonday before it is
        // inserted here; the response also carries a sandboxing CSP.
        const html = await res.text();
        el.modalBody.innerHTML = actions + hint + '<div class="markdown-body">' + html + '</div>';
      } else {
        const text = await res.text();
        el.modalBody.innerHTML = actions + hint + '<pre class="preview-text">' + esc(text) + '</pre>';
      }
    } catch (err) {
      el.modalBody.innerHTML = actions + '<p class="error">' + esc(err.message) + '</p>';
    }
    return;
  }

  let view;
  if (kind === 'image') {
    view = '<img class="preview-image" alt="" src="' + esc(url) + '">';
  } else if (kind === 'pdf') {
    view = '<iframe class="preview-frame" title="PDF 预览" src="' + esc(url) + '"></iframe>';
  } else if (kind === 'audio') {
    view = '<audio class="preview-media" controls preload="metadata" src="' + esc(url) + '"></audio>';
  } else if (kind === 'video') {
    view = '<video class="preview-media" controls preload="metadata" src="' + esc(url) + '"></video>';
  } else {
    view = '<p class="empty">该类型不支持在线预览，请下载后查看。</p>';
  }
  openModal(name, actions + '<div class="preview-body">' + view + '</div>', true);
}

async function renderChanges() {
  const data = await api('/admin/api/changes?limit=200');
  el.content.innerHTML =
    '<div class="panel"><div class="panel-head"><h2>最近变更</h2>' +
      '<button type="button" class="small" data-action="reload">刷新</button></div>' +
      changesTable(data.items || [], false) + '</div>';
}

el.content.addEventListener('click', async (ev) => {
  const target = ev.target.closest('[data-action]');
  if (!target) return;
  const action = target.dataset.action;
  try {
    if (action === 'reload') {
      if (state.tab === 'files' && document.getElementById('files-body')) {
        await refreshFilesBody();
      } else {
        await render();
      }
    } else if (action === 'view-list' || action === 'view-grid') {
      state.files.view = action === 'view-grid' ? 'grid' : 'list';
      saveFileView(state.files.view);
      await refreshFilesBody();
    } else if (action === 'preview-file') {
      await openPreview(state.files.syncSetId, target.dataset.path || '');
    } else if (action === 'revoke-device') {
      const name = target.dataset.name || target.dataset.id;
      if (!window.confirm('确认吊销设备“' + name + '”？吊销后该设备立即无法同步。')) return;
      await api('/admin/api/devices/' + encodeURIComponent(target.dataset.id) + '/revoke', { method: 'POST' });
      toast('设备已吊销');
      await render();
    } else if (action === 'delete-device') {
      const name = target.dataset.name || target.dataset.id;
      if (!window.confirm('确认永久删除设备“' + name + '”？其同步集授权与未完成上传将一并清除，此操作不可恢复。')) return;
      target.disabled = true;
      target.textContent = '删除中…';
      try {
        await api('/admin/api/devices/' + encodeURIComponent(target.dataset.id), { method: 'DELETE' });
        toast('设备已删除');
        await render();
      } finally {
        if (target.isConnected) {
          target.disabled = false;
          target.textContent = '删除';
        }
      }
    } else if (action === 'save-mode') {
      const id = target.dataset.id;
      const select = el.content.querySelector('select[data-role="mode"][data-id="' + id + '"]');
      if (!select) return;
      await api('/admin/api/sync-sets/' + encodeURIComponent(id) + '/mode', {
        method: 'POST',
        body: { mode: select.value },
      });
      toast('模式已更新');
      await render();
    } else if (action === 'open-grants') {
      await openGrantsModal(target.dataset.id);
    } else if (action === 'browse-set') {
      state.files.syncSetId = target.dataset.id;
      state.files.path = '';
      state.tab = 'files';
      setActiveTab();
      await render();
    } else if (action === 'trash-restore') {
      const original = target.dataset.path || '';
      const dest = window.prompt('恢复到路径（留空则恢复到原路径：' + original + '）', '');
      if (dest === null) return;
      await api('/admin/api/trash/' + encodeURIComponent(target.dataset.id) + '/restore', {
        method: 'POST',
        body: dest ? { path: dest } : {},
      });
      toast('已恢复');
      await render();
    } else if (action === 'trash-purge') {
      const path = target.dataset.path || '';
      const answer = window.prompt('永久删除不可恢复。请输入 DELETE 确认删除：\n' + path, '');
      if (answer !== 'DELETE') {
        if (answer !== null) toast('未删除：确认文本不匹配', true);
        return;
      }
      await api('/admin/api/trash/' + encodeURIComponent(target.dataset.id) + '?confirm=true', { method: 'DELETE' });
      toast('已永久删除');
      await render();
    } else if (action === 'file-open') {
      state.files.path = target.dataset.path || '';
      await refreshFilesBody();
    } else if (action === 'file-delete') {
      const filePath = target.dataset.path || '';
      const isDir = target.dataset.kind === 'dir';
      const tip = isDir
        ? '确认删除目录及其全部内容？删除后进入回收站，可恢复。'
        : '确认删除文件？删除后进入回收站，可恢复。';
      const answer = window.prompt(tip + '\n' + filePath + '\n请输入 DELETE 确认：', '');
      if (answer !== 'DELETE') {
        if (answer !== null) toast('未删除：确认文本不匹配', true);
        return;
      }
      await api('/admin/api/files?sync_set_id=' + encodeURIComponent(state.files.syncSetId) +
        '&path=' + encodeURIComponent(filePath) + '&recursive=true&confirm=true', { method: 'DELETE' });
      toast('已删除，可在回收站恢复');
      await refreshFilesBody();
    } else if (action === 'file-up') {
      const parts = (state.files.path || '').split('/').filter(Boolean);
      parts.pop();
      state.files.path = parts.join('/');
      await refreshFilesBody();
    } else if (action === 'copy-token') {
      const input = document.getElementById('token-value');
      if (input) {
        input.select();
        try {
          await navigator.clipboard.writeText(input.value);
        } catch (_) {
          document.execCommand('copy');
        }
        toast('已复制');
      }
    }
  } catch (err) {
    toast(err.message, true);
  }
});

el.content.addEventListener('change', async (ev) => {
  const target = ev.target;
  if (target.id === 'trash-set-select') {
    state.trashFilter = target.value;
    try {
      await render();
    } catch (err) {
      toast(err.message, true);
    }
  } else if (target.id === 'files-set-select') {
    state.files.syncSetId = target.value;
    state.files.path = '';
    try {
      await refreshFilesBody();
    } catch (err) {
      toast(err.message, true);
    }
  }
});

el.content.addEventListener('submit', async (ev) => {
  const form = ev.target;
  // A control named "id" shadows form.id in the DOM, so read the attribute.
  const formID = form.getAttribute('id');
  ev.preventDefault();
  try {
    if (formID === 'device-form') {
      const name = form.querySelector('input[name="name"]').value.trim();
      const data = await api('/admin/api/devices', { method: 'POST', body: { name } });
      openModal('设备已创建：' + data.device.name,
        '<p class="hint">请立即把注册令牌填入客户端向导，关闭后无法再次查看。</p>' +
        '<div class="token-box"><input id="token-value" readonly value="' + esc(data.token) + '">' +
        '<button type="button" class="small" data-action="copy-token">复制</button></div>');
      form.reset();
      toast('设备已创建');
      await render();
    } else if (formID === 'syncset-form') {
      const idInput = form.querySelector('input[name="id"]');
      const nameInput = form.querySelector('input[name="name"]');
      const id = idInput.value.trim();
      const name = nameInput.value.trim();
      const root = form.querySelector('input[name="root"]').value.trim();
      const thresholdRaw = form.querySelector('input[name="threshold"]').value.trim();
      const threshold = thresholdRaw === '' ? 20 : Number(thresholdRaw);
      const errorBox = document.getElementById('syncset-error');
      if (errorBox) {
        errorBox.hidden = true;
        errorBox.textContent = '';
      }
      if (!id) {
        showSyncSetError('请填写同步集 ID', idInput);
        return;
      }
      if (!/^[a-z0-9][a-z0-9_-]{0,63}$/.test(id)) {
        showSyncSetError('ID 只能包含小写字母、数字、下划线和短横线，且以字母或数字开头（最长 64 字符）', idInput);
        return;
      }
      if (!name) {
        showSyncSetError('请填写同步集名称', nameInput);
        return;
      }
      if (name.length > 128) {
        showSyncSetError('同步集名称过长（最多 128 字符）', nameInput);
        return;
      }
      if (!Number.isFinite(threshold) || threshold < 0) {
        showSyncSetError('删除确认阈值必须是不小于 0 的数字');
        return;
      }
      const button = form.querySelector('button[type="submit"]');
      if (button) {
        button.disabled = true;
        button.textContent = '创建中…';
      }
      try {
        await api('/admin/api/sync-sets', {
          method: 'POST',
          body: {
            id,
            name,
            root,
            mode: form.querySelector('select[name="mode"]').value,
            delete_threshold: threshold,
          },
        });
        toast('同步集已创建：' + id);
        await loadSyncSets(true);
        await render();
      } finally {
        const currentForm = document.getElementById('syncset-form');
        const currentButton = currentForm && currentForm.querySelector('button[type="submit"]');
        if (currentButton) {
          currentButton.disabled = false;
          currentButton.textContent = '创建';
        }
      }
    }
  } catch (err) {
    toast(err.message, true);
    if (formID === 'syncset-form') {
      const box = document.getElementById('syncset-error');
      if (box) {
        box.textContent = err.message;
        box.hidden = false;
      }
    }
  }
});

el.modalBody.addEventListener('click', (ev) => {
  const target = ev.target.closest('[data-action]');
  if (!target) return;
  const action = target.dataset.action;
  if (action === 'grant-all' || action === 'grant-none') {
    const form = document.getElementById('grants-form');
    if (!form) return;
    const check = action === 'grant-all';
    form.querySelectorAll('input[type="checkbox"]:not(:disabled)').forEach((box) => {
      box.checked = check;
      setGrantRowState(box);
    });
    updateGrantCount(form);
  }
});

el.modalBody.addEventListener('change', (ev) => {
  const box = ev.target;
  if (box.type !== 'checkbox' || !box.closest('#grants-form')) return;
  setGrantRowState(box);
  updateGrantCount(document.getElementById('grants-form'));
});

el.modalBody.addEventListener('submit', async (ev) => {
  const form = ev.target;
  if (form.getAttribute('id') !== 'grants-form') return;
  ev.preventDefault();
  const errorBox = document.getElementById('grants-error');
  if (errorBox) {
    errorBox.hidden = true;
    errorBox.textContent = '';
  }
  const syncSetID = form.dataset.set;
  const grant = [];
  const revoke = [];
  form.querySelectorAll('input[type="checkbox"]').forEach((box) => {
    if (box.disabled) return;
    const was = box.dataset.enabled === '1';
    if (box.checked && !was) grant.push(box.value);
    if (!box.checked && was) revoke.push(box.value);
  });
  if (!grant.length && !revoke.length) {
    toast('授权没有变化');
    return;
  }
  const button = form.querySelector('button[type="submit"]');
  if (button) {
    button.disabled = true;
    button.textContent = '保存中…';
  }
  try {
    await api('/admin/api/sync-sets/' + encodeURIComponent(syncSetID) + '/grants', {
      method: 'POST',
      body: { grant, revoke },
    });
    toast('授权已更新：' + syncSetName(syncSetID));
    await refreshGrantsBody(syncSetID);
  } catch (err) {
    toast(err.message, true);
    if (errorBox) {
      errorBox.textContent = err.message;
      errorBox.hidden = false;
    }
    if (button) {
      button.disabled = false;
      button.textContent = '保存授权';
    }
  }
});

boot();
