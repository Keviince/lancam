"use strict";

const byID = (id) => document.getElementById(id);
const summary = byID("summary");
const adapter = byID("adapter");
const codecPolicy = byID("codec-policy");
const slotCount = byID("slot-count");
const saveSlotCount = byID("save-slot-count");
const slotCountNote = byID("slot-count-note");
const previewSlot = byID("preview-slot");
const previewImage = byID("preview-image");
const previewPlaceholder = byID("preview-placeholder");
const previewRotation = byID("preview-rotation");
const previewMirror = byID("preview-mirror");
const previewOrientationStatus = byID("preview-orientation-status");
const workspaceTabs = byID("workspace-tabs");
const workspaceItems = [...workspaceTabs.querySelectorAll("[role=tab]")].map((tab) => {
  const panel = byID(tab.getAttribute("aria-controls"));
  return { tab, panel, heading: panel.getAttribute("aria-labelledby") };
});
const previewWorkspace = workspaceItems[0];
const compactWorkspace = matchMedia("(width < 54rem), (height < 42rem)");
const suppliedToken = location.hash.slice(1);
if (/^[\w-]{32}$/.test(suppliedToken)) {
  sessionStorage.setItem("lancam-admin", suppliedToken);
  history.replaceState(null, "", location.pathname);
}
const admin = sessionStorage.getItem("lancam-admin");
const slotRows = new Map();
const stateLabels = { empty: "待连接", connecting: "连接中", live: "直播中", waiting: "等待画面", recovering: "恢复画面" };
let settings, currentQR, pairURL, last = new Map();
let firstTime = true;
let publicPair = true;
let online;
let savingOnline = false;
let quitting = false;
let qrVersion = 0;
let savingCodec = false;
let codecNames = new Map();
let previewChoices = "";
let previewTarget;
let previewVersion = 0;
let previewFrame = "0";
let previewURL;
let previewTimer;
let previewBusy = false;
let previewOrientation;
let orientationSave;
let activeWorkspace = previewWorkspace;

function renderWorkspace() {
  const compact = compactWorkspace.matches;
  const wasPreviewHidden = previewWorkspace.panel.hidden;
  document.body.classList.toggle("compact-workspace", compact);
  workspaceTabs.hidden = !compact;
  for (const { tab, panel, heading } of workspaceItems) {
    const selected = tab === activeWorkspace.tab;
    tab.setAttribute("aria-selected", selected);
    tab.tabIndex = selected ? 0 : -1;
    panel.hidden = compact && !selected;
    panel.tabIndex = compact ? 0 : -1;
    panel.setAttribute("aria-labelledby", compact ? tab.id : heading);
    if (compact) panel.setAttribute("role", "tabpanel");
    else panel.removeAttribute("role");
  }
  if (wasPreviewHidden && !previewWorkspace.panel.hidden && admin && !quitting) schedulePreview();
}

function resizeWorkspace() {
  const focused = document.activeElement;
  if (compactWorkspace.matches) {
    activeWorkspace = workspaceItems.find(({ panel }) => panel.contains(focused)) ?? activeWorkspace;
  }
  const moveFocus = !compactWorkspace.matches && workspaceTabs.contains(focused);
  renderWorkspace();
  if (moveFocus) activeWorkspace.panel.focus({ preventScroll: true });
}

function activateWorkspace(item) {
  if (!compactWorkspace.matches || activeWorkspace === item) return;
  activeWorkspace = item;
  renderWorkspace();
  window.scrollTo(0, 0);
}

function request(path, options = {}) {
  return fetch(path, {
    ...options,
    headers: { Authorization: `Bearer ${admin}`, "Content-Type": "application/json" },
    signal: options.signal ?? AbortSignal.timeout(4500),
  }).then(async (response) => {
    if (!response.ok) throw new Error((await response.text()).trim());
    return response;
  });
}

function clearPreview(message) {
  previewImage.hidden = true;
  previewImage.removeAttribute("src");
  previewPlaceholder.hidden = false;
  if (previewPlaceholder.textContent !== message) previewPlaceholder.textContent = message;
  if (previewURL) URL.revokeObjectURL(previewURL);
  previewURL = undefined;
  previewFrame = "0";
}

function selectPreview(slot) {
  if (previewTarget?.session !== slot?.session) {
    previewVersion++;
    previewOrientation = undefined;
    previewOrientationStatus.textContent = "";
    clearPreview(slot ? "正在等待画面…" : "扫码连接后显示画面");
  }
  previewTarget = slot;
  for (const [number, row] of slotRows) {
    row.querySelector(".slot-main").setAttribute("aria-pressed", number === slot?.slot);
  }
  updateOrientationControls(slot?.orientation);
}

function updateOrientationControls(orientation) {
  if (orientation && (!previewOrientation || orientation.revision >= previewOrientation.revision)) {
    previewOrientation = orientation;
  }
  const saving = orientationSave?.version === previewVersion;
  previewRotation.disabled = previewMirror.disabled = saving || !previewOrientation;
  if (!saving) {
    previewRotation.value = String(previewOrientation?.rotation ?? 0);
    previewMirror.checked = previewOrientation?.mirrored ?? false;
  }
}

async function changePreviewOrientation(orientation) {
  const target = previewTarget;
  if (!target?.session || orientationSave?.version === previewVersion) return;
  const save = { version: previewVersion };
  orientationSave = save;
  previewOrientationStatus.textContent = "";
  updateOrientationControls();
  try {
    const response = await request("/api/orientation", {
      method: "POST",
      body: JSON.stringify({ slot: target.slot, session: target.session, orientation }),
    });
    const current = await response.json();
    if (save.version === previewVersion) updateOrientationControls(current);
  } catch (error) {
    if (save.version === previewVersion) previewOrientationStatus.textContent = error.message;
  } finally {
    if (orientationSave === save) orientationSave = undefined;
    if (save.version === previewVersion) updateOrientationControls();
  }
}

function renderPreviewChoices(slots) {
  const connected = slots.filter((item) => item.session);
  const signature = JSON.stringify(connected.map(({ slot, session, label }) => [slot, session, label]));
  if (signature !== previewChoices) {
    const selected = Number(previewSlot.value);
    previewSlot.replaceChildren();
    if (!connected.length) previewSlot.add(new Option("暂无可预览通道", ""));
    for (const item of connected) {
      const camera = `LanCam ${String(item.slot).padStart(2, "0")}`;
      previewSlot.add(new Option(item.label ? `${camera} · ${item.label}` : camera, item.slot));
    }
    previewSlot.disabled = !connected.length;
    if (connected.some((item) => item.slot === selected)) previewSlot.value = selected;
    previewChoices = signature;
  }
  selectPreview(connected.find((item) => item.slot === Number(previewSlot.value)));
}

async function pollPreview() {
  if (previewBusy || previewWorkspace.panel.hidden) return;
  previewBusy = true;
  const target = previewTarget;
  const version = previewVersion;
  try {
    if (document.hidden || !target?.frames || quitting) return;
    const query = new URLSearchParams({ slot: target.slot, session: target.session, after: previewFrame });
    const response = await request(`/api/preview?${query}`, { signal: AbortSignal.timeout(1600) });
    if (version !== previewVersion || response.status === 204 || previewWorkspace.panel.hidden || quitting) return;
    const jpeg = await response.blob();
    if (version !== previewVersion || previewWorkspace.panel.hidden || quitting) return;
    const previous = previewURL;
    previewURL = URL.createObjectURL(jpeg);
    previewImage.src = previewURL;
    previewImage.hidden = false;
    previewPlaceholder.hidden = true;
    previewFrame = response.headers.get("X-LanCam-Frame") ?? "0";
    if (previous) URL.revokeObjectURL(previous);
  } catch {
    if (version === previewVersion && !previewWorkspace.panel.hidden && !quitting) clearPreview("预览暂不可用，正在重试…");
  } finally {
    previewBusy = false;
    if (!quitting && !previewWorkspace.panel.hidden) schedulePreview(target?.frames ? 110 : 250);
  }
}

function schedulePreview(delay = 0) {
  clearTimeout(previewTimer);
  previewTimer = setTimeout(pollPreview, delay);
}

function msg(text, error = false) {
  if (summary.textContent !== text) summary.textContent = text;
  summary.dataset.error = error;
}

async function updateQR() {
  const ip = adapter.value;
  if (!settings) return;
  const version = ++qrVersion;
  byID("public-pair").setAttribute("aria-pressed", publicPair);
  byID("local-pair").setAttribute("aria-pressed", !publicPair);
  byID("local-settings").hidden = publicPair || Boolean(settings.localPairError);
  byID("local-certificate").hidden = publicPair || Boolean(settings.localPairError);
  byID("online-settings").hidden = !publicPair;
  byID("qr-area").hidden = true;
  if (publicPair) {
    pairURL = online?.invite;
    byID("pair-help").textContent = pairURL ? "把移动设备和电脑接入同一网络，再扫码打开共享页面。"
      : online?.message || (online?.state === "connecting" ? "正在连接信令服务…" : "首次使用请配置信令服务，连接后即可扫码。");
  } else if (ip && !settings.localPairError) {
    const origin = firstTime ? `http://${ip}:${settings.setup}` : `https://${ip}:${settings.https}`;
    pairURL = `${origin}/#${settings.invite}`;
    byID("pair-help").textContent = firstTime
      ? "用手机或平板的相机扫码，按网页指引安装并信任证书。"
      : "已信任证书的设备可直接扫码，选择一个空闲通道。";
  } else {
    pairURL = undefined;
    byID("pair-help").textContent = settings.localPairError || "目前找不到可用的 IPv4 地址。连接 Wi-Fi 或网线后重启 LanCam。";
  }
  byID("copy").disabled = !pairURL;
  byID("copy-status").textContent = "";
  byID("pair-link").hidden = true;
  byID("pair-link").value = "";
  byID("first").setAttribute("aria-pressed", firstTime);
  byID("direct").setAttribute("aria-pressed", !firstTime);
  if (!pairURL) return;
  try {
    const response = await request(publicPair ? "/api/qr?online=1" : `/api/qr?ip=${encodeURIComponent(ip)}&setup=${firstTime ? 1 : 0}`);
    const png = await response.blob();
    if (version !== qrVersion) return;
    if (currentQR) URL.revokeObjectURL(currentQR);
    currentQR = URL.createObjectURL(png);
    byID("qr").src = currentQR;
    byID("qr-area").hidden = false;
  } catch (error) {
    if (version !== qrVersion) return;
    byID("qr-area").hidden = true;
    byID("pair-help").textContent = "二维码暂时不可用，可复制配对链接。";
  }
}

function renderOnline(status, fill = false) {
  const changed = JSON.stringify(online) !== JSON.stringify(status);
  online = status;
  if (fill) {
    byID("online-signal").value = status.signal;
    byID("online-key").placeholder = status.signal ? "留空可保留现有密钥" : "部署服务时设置的 HOST_KEY";
  }
  byID("online-disable").disabled = savingOnline || status.state === "off";
  if (changed && publicPair) updateQR();
}

async function saveOnline(disable) {
  if (savingOnline) return;
  savingOnline = true;
  byID("online-save").disabled = true;
  byID("online-disable").disabled = true;
  const note = byID("online-form-note");
  try {
    const form = disable ? { disable } : { signal: byID("online-signal").value, key: byID("online-key").value };
    const response = await request("/api/online", { method: "POST", body: JSON.stringify(form) });
    renderOnline(await response.json(), true);
    byID("online-key").value = "";
    note.textContent = disable ? "已关闭 HTTPS 配对。" : "已保存。信令服务连接成功后会显示二维码。";
    note.dataset.error = false;
  } catch (error) {
    note.textContent = error.message;
    note.dataset.error = true;
  } finally {
    savingOnline = false;
    byID("online-save").disabled = false;
    byID("online-disable").disabled = !online || online.state === "off";
  }
}

function addSlot(slot) {
  const row = document.createElement("div");
  row.className = "slot-row";
  row.innerHTML = `<button type="button" class="slot-main" aria-pressed="false">
    <span class="slot-info"><strong></strong><small></small></span></button>
    <div class="slot-actions"><span class="status"></span><button type="button" class="quiet small disconnect">断开</button></div>`;
  const number = String(slot).padStart(2, "0");
  row.querySelector("strong").textContent = `LanCam ${number}`;
  row.querySelector(".slot-main").addEventListener("click", () => {
    previewSlot.value = slot;
    selectPreview(last.get(slot));
    if (compactWorkspace.matches) {
      activateWorkspace(previewWorkspace);
      previewWorkspace.tab.focus({ preventScroll: true });
    }
  });
  const button = row.querySelector(".disconnect");
  button.setAttribute("aria-label", `断开 LanCam ${number}`);
  button.addEventListener("click", async () => {
    button.disabled = true;
    try {
      await request("/api/disconnect", {
        method: "POST",
        body: JSON.stringify({ slot, session: button.dataset.session }),
      });
    } catch (error) {
      msg(error.message, true);
    } finally {
      button.disabled = false;
    }
  });
  byID("slots").append(row);
  slotRows.set(slot, row);
  return row;
}

function renderSlots(slots) {
  const now = performance.now();
  const next = new Map();
  let live = 0;
  for (const slot of slots) {
    const row = slotRows.get(slot.slot) ?? addSlot(slot.slot);
    const status = row.querySelector(".status");
    status.dataset.state = slot.state;
    status.textContent = stateLabels[slot.state];
    row.querySelector(".slot-main").disabled = !slot.session;
    const button = row.querySelector(".disconnect");
    button.hidden = !slot.session;
    button.dataset.session = slot.session ?? "";
    if (slot.state === "live") live++;
    const pieces = [];
    if (slot.label) pieces.push(slot.label);
    if (slot.codec && codecNames.has(slot.codec)) pieces.push(codecNames.get(slot.codec));
    if (slot.width && slot.height) pieces.push(`${slot.width} × ${slot.height}`);
    const previous = last.get(slot.slot);
    if (slot.state === "live" && slot.session === previous?.session) {
      const delta = (now - previous.now) / 1000;
      if (delta > 0) {
        pieces.push(`${Math.round((slot.frames - previous.frames) / delta)} fps`);
        pieces.push(`${((slot.bytes - previous.bytes) * 8 / delta / 1e6).toFixed(1)} Mbps`);
      }
    }
    const details = row.querySelector("small");
    details.textContent = pieces.join(" · ");
    details.title = details.textContent;
    next.set(slot.slot, { ...slot, now });
  }
  last = next;
  renderPreviewChoices(slots);
  byID("count").textContent = `${live} / ${slots.length}`;
  msg("本机服务已连接");
}

function renderCodecs(video) {
  if (savingCodec || !video) return;
  if (!codecPolicy.options.length) {
    codecPolicy.add(new Option("自动 · 允许手机选择", "auto"));
    for (const item of video.codecs) {
      codecNames.set(item.codec, item.name);
      const option = new Option(item.name + (item.available ? "" : "（解码器不可用）"), item.codec);
      option.disabled = !item.available;
      codecPolicy.add(option);
    }
  }
  codecPolicy.value = video.preferred;
  codecPolicy.disabled = false;
}

function showSavedSlotCount(count, saved = false) {
  slotCountNote.classList.remove("error");
  const prefix = saved ? "已保存。" : "";
  if (settings.slotsOverride) {
    slotCountNote.textContent = `${prefix}当前为 ${settings.slots.length} 路。下次启动时去掉 -slots 参数即可使用已保存的 ${count} 路。`;
  } else if (count !== settings.slots.length) {
    slotCountNote.textContent = `${prefix}当前为 ${settings.slots.length} 路，重开 LanCam 后切换为 ${count} 路。`;
  } else {
    slotCountNote.textContent = `${prefix}当前为 ${count} 路，修改后重开 LanCam 生效。`;
  }
}

async function poll() {
  try {
    const data = await (await request("/api/panel")).json();
    if (quitting) return;
    if (!settings) {
      settings = data;
      for (let count = 1; count <= data.maxSlots; count++) {
        slotCount.add(new Option(`${count} 路`, count));
      }
      slotCount.value = data.savedSlotCount;
      slotCount.disabled = false;
      showSavedSlotCount(data.savedSlotCount);
      for (const item of data.endpoints ?? []) adapter.add(new Option(`${item.ip} · ${item.name}`, item.ip));
      adapter.disabled = !adapter.options.length;
      byID("exit").disabled = false;
      byID("fingerprint").textContent = data.fingerprint.match(/../g)?.join(" ") ?? "";
      byID("ports").textContent = `HTTPS ${data.https} · UDP ${data.udp} · HTTP ${data.setup}`;
      renderOnline(data.online, true);
      if (data.online.state === "off") byID("online-settings").open = true;
      if (!publicPair) updateQR();
    }
    if (!savingOnline) renderOnline(data.online);
    renderCodecs(data.video);
    renderSlots(data.slots);
  } catch (error) {
    if (!quitting) msg(settings ? "无法连接本机服务，请确认 LanCam 正在运行。" : error.message, true);
  } finally {
    if (!quitting) setTimeout(poll, 1000);
  }
}

for (const item of workspaceItems) item.tab.addEventListener("click", () => activateWorkspace(item));
workspaceTabs.addEventListener("keydown", (event) => {
  const index = workspaceItems.findIndex(({ tab }) => tab === event.target);
  if (index < 0) return;
  let next;
  switch (event.key) {
    case "ArrowLeft": next = (index + workspaceItems.length - 1) % workspaceItems.length; break;
    case "ArrowRight": next = (index + 1) % workspaceItems.length; break;
    case "Home": next = 0; break;
    case "End": next = workspaceItems.length - 1; break;
    default: return;
  }
  event.preventDefault();
  activateWorkspace(workspaceItems[next]);
  workspaceItems[next].tab.focus({ preventScroll: true });
});
compactWorkspace.addEventListener("change", resizeWorkspace);
resizeWorkspace();
adapter.addEventListener("change", updateQR);
previewSlot.addEventListener("change", () => { selectPreview(last.get(Number(previewSlot.value))); });
previewRotation.addEventListener("change", () => changePreviewOrientation({ rotation: Number(previewRotation.value) }));
previewMirror.addEventListener("change", () => changePreviewOrientation({ mirrored: previewMirror.checked }));
slotCount.addEventListener("change", () => {
  saveSlotCount.disabled = Number(slotCount.value) === settings.savedSlotCount;
  showSavedSlotCount(settings.savedSlotCount);
});
byID("slot-count-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  if (saveSlotCount.disabled) return;
  const count = Number(slotCount.value);
  slotCount.disabled = true;
  saveSlotCount.disabled = true;
  try {
    await request("/api/slot-count", { method: "POST", body: JSON.stringify({ count }) });
    settings.savedSlotCount = count;
    showSavedSlotCount(count, true);
  } catch (error) {
    slotCountNote.textContent = error.message;
    slotCountNote.classList.add("error");
  } finally {
    slotCount.disabled = false;
    saveSlotCount.disabled = count === settings.savedSlotCount;
  }
});
codecPolicy.addEventListener("change", async () => {
  savingCodec = true;
  codecPolicy.disabled = true;
  const message = byID("codec-note");
  try {
    await request("/api/video", { method: "POST", body: JSON.stringify({ codec: codecPolicy.value }) });
    message.textContent = "已保存，对下一次共享生效。";
    message.classList.remove("error");
  } catch (error) {
    message.textContent = error.message;
    message.classList.add("error");
  } finally {
    savingCodec = false;
    codecPolicy.disabled = false;
  }
});
byID("first").addEventListener("click", () => { firstTime = true; updateQR(); });
byID("direct").addEventListener("click", () => { firstTime = false; updateQR(); });
byID("public-pair").addEventListener("click", () => {
  publicPair = true;
  updateQR();
  if (online?.state === "off") byID("online-settings").open = true;
});
byID("local-pair").addEventListener("click", () => { publicPair = false; updateQR(); });
byID("online-form").addEventListener("submit", (event) => { event.preventDefault(); saveOnline(false); });
byID("online-disable").addEventListener("click", () => saveOnline(true));
byID("copy").addEventListener("click", async () => {
  const url = pairURL;
  if (!url) return;
  try {
    await navigator.clipboard.writeText(url);
    if (url === pairURL) byID("copy-status").textContent = "配对链接已复制。";
  } catch {
    if (url !== pairURL) return;
    const field = byID("pair-link");
    byID("copy-status").textContent = "请手动复制下方链接。";
    field.value = url;
    field.hidden = false;
    field.focus();
    field.select();
  }
});
byID("exit").addEventListener("click", async () => {
  if (!window.confirm("退出 LanCam 并断开所有手机？")) return;
  quitting = true;
  try {
    await request("/api/exit", { method: "POST" });
    byID("exit").disabled = true;
    byID("copy").disabled = true;
    msg("LanCam 已退出。");
  } catch (error) {
    quitting = false;
    msg(error.message, true);
    poll();
    schedulePreview();
  }
});
if (admin) {
  poll();
  schedulePreview();
}
else msg("请从 LanCam 程序打开这个控制台。", true);
