"use strict";

const $ = (id) => document.getElementById(id);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

let boot = null;
let conn = null;
let currentView = "dashboard";
let pollBusy = false;
let lastStatus = null;
const speedCache = new Map();

function svc() {
  return window.go.desktop.Service;
}

async function backend() {
  for (let i = 0; i < 150; i++) {
    try {
      if (window.go && window.go.desktop && window.go.desktop.Service) {
        return window.go.desktop.Service;
      }
    } catch (_) {}
    await sleep(100);
  }
  throw new Error("桌面后端未就绪");
}

function errText(err) {
  if (!err) return "未知错误";
  if (typeof err === "string") return err;
  if (err.message) return err.message;
  try { return JSON.stringify(err); } catch (_) { return String(err); }
}

function escapeHtml(value) {
  return String(value == null ? "" : value)
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

function fmtBytes(n) {
  n = Math.max(0, Number(n) || 0);
  if (n < 1024) return Math.round(n) + " B";
  const units = ["KB", "MB", "GB", "TB"];
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  return v.toFixed(1) + " " + units[i];
}

function fmtRate(n) {
  n = Number(n);
  if (!isFinite(n) || n <= 0) return "--";
  if (n < 1024) return Math.round(n) + " B/s";
  const units = ["KB/s", "MB/s", "GB/s", "TB/s"];
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  return v.toFixed(1) + " " + units[i];
}

function fmtTime(value, fallback) {
  if (!value) return fallback || "—";
  const d = new Date(value);
  if (isNaN(d.getTime()) || d.getFullYear() < 2000) return fallback || "—";
  const pad = (x) => String(x).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

function fmtClock(value) {
  const d = new Date(value);
  if (isNaN(d.getTime())) return "";
  const pad = (x) => String(x).padStart(2, "0");
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

let toastTimer = null;
function toast(message) {
  const el = $("toast");
  el.textContent = message;
  el.classList.remove("hidden");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => el.classList.add("hidden"), 3200);
}

function showWizard() {
  $("wizard").classList.remove("hidden");
  if (boot) {
    $("wizConfigPath").textContent = boot.configPath || "—";
    if (boot.lastError) showWizError(boot.lastError);
  }
}

function hideWizard() {
  $("wizard").classList.add("hidden");
}

function showWizError(message, second) {
  const el = second ? $("wizError2") : $("wizError");
  el.textContent = message || "";
  el.classList.toggle("hidden", !message);
}

function switchView(view) {
  currentView = view;
  document.querySelectorAll(".nav-item").forEach((btn) => {
    btn.classList.toggle("active", btn.dataset.view === view);
  });
  document.querySelectorAll(".view").forEach((el) => {
    el.classList.toggle("hidden", el.id !== "view-" + view);
  });
  const titles = {
    dashboard: ["同步概览", "当前同步状态与最近活动"],
    conflicts: ["冲突文件", "两边同时修改时保留下来的本地副本"],
    syncsets: ["同步集管理", "管理服务端授权与本地目录映射"],
    settings: ["设置", "忽略规则、开机自启与手动扫描"],
  };
  $("pageTitle").textContent = titles[view][0];
  if (view === "settings") {
    $("pageSub").textContent = titles[view][1];
    loadSettings();
  } else if (view === "syncsets") {
    $("pageSub").textContent = titles[view][1];
    loadManagedSyncSets();
  } else {
    updateSubtitle(lastStatus);
  }
}

function updateSubtitle(st) {
  if (!st) return;
  const where = st.serverUrl || "";
  const device = st.deviceName || "";
  $("pageSub").textContent = device ? `${device} · ${where}` : where || "尚未连接服务器";
}

async function init() {
  bindUI();
  try {
    await backend();
  } catch (e) {
    $("pageSub").textContent = errText(e);
    return;
  }
  try {
    boot = await svc().Bootstrap();
    $("version").textContent = "v" + (boot.version || "");
    if (boot.configured) {
      enterApp();
    } else {
      showWizard();
    }
  } catch (e) {
    $("pageSub").textContent = errText(e);
  }
  setInterval(pollStatus, 1000);
}

function enterApp() {
  hideWizard();
  updateSubtitle(boot);
  pollStatus();
}

async function pollStatus() {
  if (pollBusy || !boot || !boot.configured) return;
  pollBusy = true;
  try {
    const st = await svc().GetStatus();
    lastStatus = st;
    renderStatus(st);
  } catch (_) {
    // Transient errors are retried on the next tick.
  } finally {
    pollBusy = false;
  }
}

function overallState(st) {
  const sets = st.syncSets || [];
  if (!st.running) {
    if (st.starting) return { text: "连接中", cls: "warn", dot: "warn", hint: "正在验证服务器与同步集…" };
    if (!sets.length) return { text: "未配置", cls: "warn", dot: "warn", hint: "请在“同步集”中添加已授权目录" };
    if (st.lastError) return { text: "连接失败", cls: "err", dot: "err", hint: "请检查服务器与 token" };
    return { text: "未运行", cls: "warn", dot: "warn", hint: "同步引擎尚未启动" };
  }
  if (st.paused) return { text: "已暂停", cls: "warn", dot: "warn", hint: "恢复后将继续同步" };
  const errored = sets.find((s) => s.state === "error");
  if (errored && errored.lastError) {
    return { text: "同步出错", cls: "err", dot: "err", hint: errored.lastError };
  }
  if (sets.some((s) => s.state === "syncing")) {
    return { text: "同步中", cls: "sync", dot: "sync", hint: "正在传输或比对文件" };
  }
  return { text: "空闲", cls: "ok", dot: "ok", hint: "所有同步集已是最新" };
}

function renderStatus(st) {
  updateSubtitle(st);

  const state = overallState(st);
  const statState = $("statState");
  statState.textContent = state.text;
  statState.className = "state-" + state.cls;
  $("statStateHint").textContent = state.hint;
  $("sideStatus").textContent = state.text;
  $("sideDot").className = "dot " + state.dot;

  let upFiles = 0, downFiles = 0, upBytes = 0, downBytes = 0;
  (st.syncSets || []).forEach((s) => {
    upFiles += s.uploadedFiles || 0;
    downFiles += s.downloadedFiles || 0;
    upBytes += s.uploadedBytes || 0;
    downBytes += s.downloadedBytes || 0;
  });
  $("statUp").textContent = fmtBytes(upBytes);
  $("statUpHint").textContent = upFiles + " 个文件";
  $("statDown").textContent = fmtBytes(downBytes);
  $("statDownHint").textContent = downFiles + " 个文件";

  const conflicts = st.conflicts || [];
  $("statConflict").textContent = conflicts.length;
  const badge = $("conflictBadge");
  badge.textContent = conflicts.length;
  badge.classList.toggle("hidden", conflicts.length === 0);

  const pauseBtn = $("btnPause");
  pauseBtn.textContent = st.paused ? "恢复同步" : "暂停同步";
  pauseBtn.disabled = !st.running;
  $("btnRescan").disabled = !st.running;

  const banner = $("errorBanner");
  if (st.lastError) {
    banner.classList.remove("hidden");
    banner.innerHTML = `<span>${escapeHtml(st.lastError)}</span>` +
      (st.running ? "" : `<button class="btn ghost" id="btnRetry" style="margin-left:12px">重试</button>`);
    const retry = $("btnRetry");
    if (retry) retry.onclick = async () => {
      try { await svc().RetryStart(); toast("正在重新连接…"); } catch (e) { toast(errText(e)); }
    };
  } else {
    banner.classList.add("hidden");
  }

  renderTransfers(st.transfers || [], st.pendingUploads || 0);
  renderSyncSets(st.syncSets || []);
  renderActivities(st.activities || []);
  renderConflicts(conflicts);

  if (currentView === "settings") {
    updateSettingsStatus(st);
  }
}

function renderTransfers(transfers, pending) {
  const box = $("transfers");
  if (!transfers.length) {
    $("transferCount").textContent = pending > 0 ? `剩余 ${pending} 个上传任务` : "";
    box.innerHTML = '<div class="empty">当前没有传输任务</div>';
    speedCache.clear();
    return;
  }
  const now = Date.now();
  const seen = new Set();
  let sumDone = 0, sumTotal = 0, totalSpeed = 0;
  const rows = transfers.map((t) => {
    const key = `${t.syncSetId}|${t.direction}|${t.path}`;
    seen.add(key);
    let prev = speedCache.get(key);
    let speed = 0;
    if (prev) {
      const dt = (now - prev.at) / 1000;
      if (dt > 0.2) {
        const inst = Math.max(0, (t.done - prev.done) / dt);
        speed = prev.speed ? prev.speed * 0.4 + inst * 0.6 : inst;
      } else {
        speed = prev.speed || 0;
      }
    }
    speedCache.set(key, { done: t.done, at: now, speed });
    sumDone += t.done || 0;
    sumTotal += t.total || 0;
    totalSpeed += speed;
    const pct = t.total > 0 ? Math.min(100, (t.done / t.total) * 100) : 0;
    const dir = t.direction === "upload" ? "up" : "down";
    const arrow = t.direction === "upload" ? "↑" : "↓";
    const meta = `${fmtBytes(t.done)} / ${fmtBytes(t.total)} · ${fmtRate(speed)}`;
    return `<div class="transfer">
      <div class="transfer-dir ${dir}">${arrow}</div>
      <div class="transfer-body">
        <div class="transfer-path" title="${escapeHtml(t.path)}">${escapeHtml(t.path)}</div>
        <div class="bar"><i style="width:${pct.toFixed(1)}%"></i></div>
      </div>
      <div class="transfer-meta">${meta}</div>
    </div>`;
  });
  for (const key of speedCache.keys()) {
    if (!seen.has(key)) speedCache.delete(key);
  }
  let summary = `${transfers.length} 个任务 · ${fmtBytes(sumDone)} / ${fmtBytes(sumTotal)} · 总速率 ${fmtRate(totalSpeed)}`;
  if (pending > 0) summary += ` · 剩余 ${pending} 个`;
  $("transferCount").textContent = summary;
  box.innerHTML = rows.join("");
}

function modeLabel(mode) {
  return ({ bidirectional: "双向", read_only: "只读", upload_only: "仅上传" })[mode] || mode || "—";
}

function renderSyncSets(sets) {
  const box = $("syncSets");
  if (!sets.length) {
    box.innerHTML = '<div class="empty">尚未配置同步目录</div>';
    return;
  }
  box.innerHTML = sets.map((s) => {
    const statePill = s.state === "syncing"
      ? '<span class="pill accent">同步中</span>'
      : s.state === "error"
        ? '<span class="pill err">出错</span>'
        : '<span class="pill ok">已就绪</span>';
    const last = s.lastSync ? "上次同步 " + fmtTime(s.lastSync) : "尚未同步";
    return `<div class="set">
      <div class="set-top">
        <span class="set-name">${escapeHtml(s.name || s.id)}</span>
        <span class="set-id">${escapeHtml(s.id)}</span>
        ${statePill}
        <span class="pill set-mode">${escapeHtml(modeLabel(s.mode))}</span>
      </div>
      <div class="set-root">${escapeHtml(s.root || "")}</div>
      <div class="set-foot">
        <span>${escapeHtml(last)}</span>
        <button class="btn" data-open-set="${escapeHtml(s.id)}">打开目录</button>
      </div>
      ${s.lastError ? `<div class="form-error" style="margin-top:8px">${escapeHtml(s.lastError)}</div>` : ""}
    </div>`;
  }).join("");
  box.querySelectorAll("[data-open-set]").forEach((btn) => {
    btn.onclick = async () => {
      try { await svc().OpenSyncFolder(btn.dataset.openSet); } catch (e) { toast(errText(e)); }
    };
  });
}

function renderActivities(items) {
  const box = $("activities");
  if (!items.length) {
    box.innerHTML = '<div class="empty">暂无活动</div>';
    return;
  }
  const rows = items.slice(-120).reverse().map((a) => {
    const level = a.level === "warn" || a.level === "error" ? a.level : "";
    return `<div class="act ${level}">
      <span class="act-time">${fmtTime(a.time)}</span>
      <span class="act-msg">${escapeHtml(a.message)}</span>
    </div>`;
  });
  box.innerHTML = rows.join("");
}

function renderConflicts(items) {
  if (currentView !== "conflicts") return;
  const box = $("conflicts");
  if (!items.length) {
    box.innerHTML = '<div class="empty">暂无冲突</div>';
    return;
  }
  const sorted = items.slice().reverse();
  box.innerHTML = sorted.map((c) => {
    return `<div class="conflict">
      <div class="conflict-body">
        <div class="conflict-orig">${escapeHtml(c.original)}</div>
        <div class="conflict-copy">${escapeHtml(c.copy)}</div>
        <div class="conflict-meta">${fmtTime(c.time, "历史冲突")}</div>
      </div>
      <button class="btn" data-reveal-set="${escapeHtml(c.syncSetId)}" data-reveal-path="${escapeHtml(c.copy)}">定位</button>
    </div>`;
  }).join("");
  box.querySelectorAll("[data-reveal-set]").forEach((btn) => {
    btn.onclick = async () => {
      try { await svc().RevealConflict(btn.dataset.revealSet, btn.dataset.revealPath); } catch (e) { toast(errText(e)); }
    };
  });
}

function updateSettingsStatus(st) {
  $("btnRescanSettings").disabled = !st.running;
}

/* ---------- Sync set management ---------- */

let managedCache = null;

function managedState(item) {
  if (!item.configured) return { text: "未配置", cls: "" };
  if (item.state === "syncing") return { text: "同步中", cls: "accent" };
  if (item.state === "error") return { text: "出错", cls: "err" };
  return { text: "已就绪", cls: "ok" };
}

async function loadManagedSyncSets() {
  const box = $("managedSets");
  box.innerHTML = '<div class="empty">加载中…</div>';
  try {
    const overview = await svc().ListSyncSets();
    managedCache = overview;
    renderManagedSyncSets(overview);
  } catch (e) {
    box.innerHTML = `<div class="empty">加载失败：${escapeHtml(errText(e))}</div>`;
  }
}

function renderManagedSyncSets(overview) {
  const box = $("managedSets");
  const sets = (overview && overview.sets) || [];
  if (!sets.length) {
    box.innerHTML = '<div class="empty">服务端没有已授权的同步集</div>';
    return;
  }
  box.innerHTML = sets.map((item) => {
    const state = managedState(item);
    const authorized = item.authorized
      ? ""
      : '<span class="pill err">未授权</span>';
    const mode = item.mode ? `<span class="pill">${escapeHtml(modeLabel(item.mode))}</span>` : "";
    const root = item.configured
      ? `<div class="managed-root">本地目录：${escapeHtml(item.localRoot)}</div>`
      : `<div class="managed-root">尚未配置本地目录</div>`;
    const meta = item.configured
      ? `<div class="managed-meta"><span>${escapeHtml(state.text)}</span><span>${item.lastSync ? "上次同步 " + fmtTime(item.lastSync) : "尚未同步"}</span></div>`
      : "";
    const actions = item.configured
      ? `<button class="btn" data-open-set="${escapeHtml(item.id)}">打开目录</button>
         <button class="btn danger" data-remove-set="${escapeHtml(item.id)}">移除</button>`
      : `<button class="btn primary" data-add-set="${escapeHtml(item.id)}">添加</button>`;
    return `<div class="managed">
      <div class="managed-main">
        <div class="managed-top">
          <span class="set-name">${escapeHtml(item.name || item.id)}</span>
          <span class="set-id">${escapeHtml(item.id)}</span>
          <span class="pill ${state.cls}">${escapeHtml(state.text)}</span>
          ${mode}${authorized}
        </div>
        ${root}${meta}
        ${item.lastError ? `<div class="form-error" style="margin-top:8px">${escapeHtml(item.lastError)}</div>` : ""}
      </div>
      <div class="managed-actions">${actions}</div>
    </div>`;
  }).join("");

  box.querySelectorAll("[data-open-set]").forEach((btn) => {
    btn.onclick = async () => {
      try { await svc().OpenSyncFolder(btn.dataset.openSet); } catch (e) { toast(errText(e)); }
    };
  });
  box.querySelectorAll("[data-add-set]").forEach((btn) => {
    btn.onclick = () => addManagedSyncSet(btn.dataset.addSet);
  });
  box.querySelectorAll("[data-remove-set]").forEach((btn) => {
    btn.onclick = () => removeManagedSyncSet(btn.dataset.removeSet);
  });
}

async function addManagedSyncSet(id) {
  const item = ((managedCache && managedCache.sets) || []).find((s) => s.id === id);
  if (!item) return;
  let dir = "";
  try {
    dir = await svc().PickDirectory("");
  } catch (e) {
    toast(errText(e));
    return;
  }
  if (!dir) return;
  const ok = await confirmDialog(
    "添加同步集",
    `将在 ${dir} 启动“${item.name || item.id}”的同步。该目录中的现有文件会按服务端模式参与同步，继续？`,
    "添加并同步",
  );
  if (!ok) return;
  try {
    await svc().AddSyncSet(id, dir);
    toast("已添加同步集，正在启动同步");
    pollStatus();
    setTimeout(loadManagedSyncSets, 1500);
  } catch (e) {
    toast(errText(e));
  }
}

async function removeManagedSyncSet(id) {
  const item = ((managedCache && managedCache.sets) || []).find((s) => s.id === id);
  if (!item) return;
  const ok = await confirmDialog(
    "移除同步集",
    `将停止“${item.name || item.id}”的本地同步并从配置中移除。不会删除服务端数据，也不会删除本地文件。继续？`,
    "移除",
  );
  if (!ok) return;
  try {
    await svc().RemoveSyncSet(id);
    toast("已移除本地同步集");
    pollStatus();
    setTimeout(loadManagedSyncSets, 1200);
  } catch (e) {
    toast(errText(e));
  }
}

let confirmResolve = null;

function confirmDialog(title, text, okLabel) {
  if (confirmResolve) {
    confirmResolve(false);
    confirmResolve = null;
  }
  $("confirmTitle").textContent = title;
  $("confirmText").textContent = text;
  $("confirmOk").textContent = okLabel || "确认";
  $("confirmModal").classList.remove("hidden");
  return new Promise((resolve) => { confirmResolve = resolve; });
}

function closeConfirm(value) {
  $("confirmModal").classList.add("hidden");
  if (confirmResolve) {
    confirmResolve(value);
    confirmResolve = null;
  }
}

/* ---------- Settings ---------- */

let settingsCache = null;

async function loadSettings() {
  try {
    const st = await svc().GetSettings();
    settingsCache = st;
    $("settingsDevice").textContent = `${st.deviceName} · ${st.serverUrl}`;
    $("configPath").textContent = st.configPath || "—";
    const toggle = $("autostartToggle");
    toggle.checked = !!st.autostart;
    toggle.disabled = !st.autostartSupported;
    $("workersInput").value = st.workers || 4;
    $("settingsSets").innerHTML = (st.syncSets || []).map((s) => {
      return `<div class="ignore-set">
        <div class="ignore-head">
          <span class="set-name">${escapeHtml(s.name || s.id)}</span>
          <span class="set-id">${escapeHtml(s.id)}</span>
          <span class="ignore-root">${escapeHtml(s.localRoot || "")}</span>
        </div>
        <textarea class="ignore-editor" spellcheck="false" data-id="${escapeHtml(s.id)}">${escapeHtml((s.ignore || []).join("\n"))}</textarea>
      </div>`;
    }).join("");
    $("btnOpenConfig").onclick = async () => {
      try { await svc().OpenConfigFolder(); } catch (e) { toast(errText(e)); }
    };
    $("btnRescanSettings").onclick = doRescan;
  } catch (e) {
    toast(errText(e));
  }
}

async function saveSettings() {
  const ignores = {};
  document.querySelectorAll("textarea.ignore-editor").forEach((el) => {
    ignores[el.dataset.id] = el.value.split(/\r?\n/).map((v) => v.trim()).filter(Boolean);
  });
  const workers = Number($("workersInput").value);
  if (!Number.isInteger(workers) || workers < 1 || workers > 16) {
    toast("并发上传数必须是 1 到 16 之间的整数");
    return;
  }
  const btn = $("btnSaveSettings");
  btn.disabled = true;
  $("saveHint").textContent = "保存中…";
  try {
    await svc().SaveSettings({ ignores, autostart: $("autostartToggle").checked, workers });
    $("saveHint").textContent = "";
    toast("设置已保存，同步引擎正在重启");
    setTimeout(loadSettings, 1200);
    pollStatus();
  } catch (e) {
    $("saveHint").textContent = "";
    toast(errText(e));
  } finally {
    btn.disabled = false;
  }
}

async function doRescan() {
  try {
    await svc().Rescan();
    toast("已触发重新扫描");
  } catch (e) {
    toast(errText(e));
  }
}

/* ---------- Wizard ---------- */

function renderWizardSets(info) {
  $("wizDevice").textContent = "设备 " + info.deviceName;
  $("wizServerInfo").textContent = info.serverVersion ? "服务端 " + info.serverVersion : "";
  const box = $("wizSets");
  const sets = info.syncSets || [];
  if (!sets.length) {
    box.innerHTML = '<div class="empty">该 token 没有已授权的同步集，请先在服务端 grant</div>';
    return;
  }
  box.innerHTML = sets.map((s) => {
    return `<div class="wiz-set" data-id="${escapeHtml(s.id)}">
      <input type="checkbox" checked />
      <div class="wiz-set-body">
        <div class="wiz-set-title">
          <span class="set-name">${escapeHtml(s.name || s.id)}</span>
          <span class="set-id">${escapeHtml(s.id)}</span>
          <span class="pill">${escapeHtml(modeLabel(s.mode))}</span>
        </div>
        <div class="wiz-root">
          <input type="text" spellcheck="false" placeholder="选择本地目录" value="" />
          <button class="btn">选择</button>
        </div>
      </div>
    </div>`;
  }).join("");
  box.querySelectorAll(".wiz-set").forEach((row) => {
    const browse = row.querySelector("button");
    const input = row.querySelector("input[type=text]");
    browse.onclick = async () => {
      try {
        const picked = await svc().PickDirectory("");
        if (picked) input.value = picked;
      } catch (e) {
        toast(errText(e));
      }
    };
  });
}

async function connectServer() {
  showWizError("");
  const serverUrl = $("wizServer").value.trim();
  const token = $("wizToken").value.trim();
  const btn = $("btnConnect");
  btn.disabled = true;
  btn.textContent = "连接中…";
  try {
    conn = await svc().CheckConnection(serverUrl, token);
    if (!(conn.syncSets || []).length) {
      showWizError("该 token 没有已授权的同步集，请先在服务端对该设备执行 sync-set grant，然后重新测试连接");
      return;
    }
    renderWizardSets(conn);
    $("wizStep1").classList.add("hidden");
    $("wizStep2").classList.remove("hidden");
    document.querySelectorAll(".step").forEach((el) => {
      el.classList.toggle("active", el.dataset.step === "2");
    });
  } catch (e) {
    showWizError(errText(e));
  } finally {
    btn.disabled = false;
    btn.textContent = "测试连接";
  }
}

async function startSync() {
  showWizError("", true);
  const rows = Array.from(document.querySelectorAll(".wiz-set"));
  const picks = [];
  for (const row of rows) {
    const checked = row.querySelector("input[type=checkbox]").checked;
    if (!checked) continue;
    const localRoot = row.querySelector("input[type=text]").value.trim();
    if (!localRoot) {
      showWizError("请为已勾选的同步集选择本地目录", true);
      return;
    }
    picks.push({ id: row.dataset.id, localRoot });
  }
  if (!picks.length) {
    showWizError("请至少勾选一个同步目录", true);
    return;
  }
  const workers = Number($("wizWorkers").value);
  if (!Number.isInteger(workers) || workers < 1 || workers > 16) {
    showWizError("并发上传数必须是 1 到 16 之间的整数", true);
    return;
  }
  const btn = $("btnStart");
  btn.disabled = true;
  btn.textContent = "正在保存…";
  try {
    await svc().SaveSetup({
      serverUrl: $("wizServer").value.trim(),
      token: $("wizToken").value.trim(),
      workers,
      syncSets: picks,
    });
    boot.configured = true;
    boot.deviceName = conn ? conn.deviceName : boot.deviceName;
    enterApp();
    toast("配置已保存，开始同步");
  } catch (e) {
    showWizError(errText(e), true);
  } finally {
    btn.disabled = false;
    btn.textContent = "开始同步";
  }
}

/* ---------- Wiring ---------- */

function bindUI() {
  document.querySelectorAll(".nav-item").forEach((btn) => {
    btn.onclick = () => switchView(btn.dataset.view);
  });
  $("btnPause").onclick = async () => {
    const paused = lastStatus && lastStatus.paused;
    try {
      if (paused) await svc().Resume();
      else await svc().Pause();
      toast(paused ? "同步已恢复" : "同步已暂停");
      pollStatus();
    } catch (e) {
      toast(errText(e));
    }
  };
  $("btnRescan").onclick = doRescan;
  $("btnSaveSettings").onclick = saveSettings;
  $("btnRefreshSets").onclick = loadManagedSyncSets;
  $("btnManageSets").onclick = () => switchView("syncsets");
  $("confirmCancel").onclick = () => closeConfirm(false);
  $("confirmOk").onclick = () => closeConfirm(true);
  $("confirmModal").onclick = (ev) => {
    if (ev.target === $("confirmModal")) closeConfirm(false);
  };
  $("btnConnect").onclick = connectServer;
  $("btnStart").onclick = startSync;
  $("btnBackWizard").onclick = () => {
    $("wizStep2").classList.add("hidden");
    $("wizStep1").classList.remove("hidden");
    document.querySelectorAll(".step").forEach((el) => {
      el.classList.toggle("active", el.dataset.step === "1");
    });
  };
  $("wizTokenFile").onchange = (ev) => {
    const file = ev.target.files && ev.target.files[0];
    if (!file) return;
    const reader = new FileReader();
    reader.onload = () => {
      $("wizToken").value = String(reader.result || "").trim();
      $("wizImportHint").textContent = "已导入 " + file.name;
    };
    reader.onerror = () => toast("读取 token 文件失败");
    reader.readAsText(file);
  };
  document.addEventListener("keydown", (ev) => {
    if (ev.key === "Escape" && !$("wizard").classList.contains("hidden")) {
      // The wizard is mandatory on first run; keep it open.
    }
  });
}

document.addEventListener("DOMContentLoaded", init);
