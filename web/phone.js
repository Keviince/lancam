"use strict";

const byID = (id) => document.getElementById(id);
const slot = byID("slot");
const quality = byID("quality");
const codecSelect = byID("codec");
const camera = byID("camera");
const preview = byID("preview");
const rotation = byID("rotation");
const mirror = byID("mirror");
const orientationStatus = byID("orientation-status");
const start = byID("start");
const stop = byID("stop");
const indicator = byID("indicator");
const msg = byID("message");
const stats = byID("live-stats");
const form = document.querySelector("form");
const secure = Boolean(window.isSecureContext && navigator.mediaDevices?.getUserMedia && window.RTCPeerConnection);
const supplied = location.hash.slice(1);
const signalClient = onlineInvite();
if (/^[\w-]{32}$/.test(supplied)) {
  sessionStorage.setItem("lancam-invite", supplied);
  history.replaceState(null, "", location.pathname);
}
const invite = sessionStorage.getItem("lancam-invite");
let active = null;
let pollError = false;
let videoSettings;
const codecMimes = { h264: "video/h264", hevc: "video/h265", av1: "video/av1" };
const browserCodecs = window.RTCRtpSender?.getCapabilities?.("video")?.codecs;
const profiles = {
  "720-30": { width: 1280, bitrate: 5e6 }, "720-60": { width: 1280, bitrate: 8e6 },
  "1080-30": { width: 1920, bitrate: 10e6 }, "1080-60": { width: 1920, bitrate: 16e6 },
  "1440-30": { width: 2560, bitrate: 15e6 }, "1440-60": { width: 2560, bitrate: 24e6 },
  "2160-30": { width: 3840, bitrate: 30e6 }, "2160-60": { width: 3840, bitrate: 48e6 },
};

const setMessage = (text, state = "empty", error = false) => {
  if (msg.textContent !== text) msg.textContent = text;
  msg.dataset.error = error;
  indicator.dataset.state = state;
  indicator.textContent = { empty: "待机", connecting: "连接中", live: "共享中", waiting: "恢复连接" }[state];
};

function request(path, options = {}) {
  if (signalClient) return signalClient.request(path, options);
  return fetch(path, {
    ...options,
    headers: { Authorization: `Bearer ${invite}`, "Content-Type": "application/json" },
  }).then(async (response) => {
    if (!response.ok) throw new Error((await response.text()).trim());
    if (response.status !== 204) return response.json();
  });
}

function readOrientation() {
  return { rotation: Number(rotation.value), mirrored: mirror.checked };
}

function updatePreview() {
  const { dataset } = preview.parentElement;
  if (dataset.rotation === rotation.value && dataset.mirrored === String(mirror.checked)) return;
  dataset.rotation = rotation.value;
  dataset.mirrored = mirror.checked;
  sessionStorage.setItem("lancam-orientation", JSON.stringify(readOrientation()));
}

async function syncOrientation(session) {
  if (!session?.id || session.sendingOrientation) return;
  if (!session.orientationSync && !session.pendingOrientation) {
    if (mirror.checked) orientationStatus.textContent = "更新电脑端后可同步镜像。";
    return;
  }
  session.sendingOrientation = true;
  try {
    do {
      const orientation = session.pendingOrientation;
      session.pendingOrientation = undefined;
      const current = await request("/api/orientation", {
        method: "POST", signal: AbortSignal.timeout(4000),
        body: JSON.stringify({ slot: session.slot, session: session.id,
          orientation: session.orientationSync ? orientation : { rotation: Number(rotation.value) } }),
      });
      if (active !== session) return;
      if (current) {
        const settings = { ...current, ...session.pendingOrientation };
        rotation.value = String(settings.rotation);
        mirror.checked = settings.mirrored;
        updatePreview();
      }
      if (!session.orientationSync && mirror.checked) orientationStatus.textContent = "更新电脑端后可同步镜像。";
      else if (orientation) orientationStatus.textContent = "已同步到电脑";
      else if (orientationStatus.classList.contains("error")) orientationStatus.textContent = "";
      orientationStatus.classList.remove("error");
    } while (session.pendingOrientation);
  } catch {
    if (active === session) {
      orientationStatus.textContent = "暂时无法同步画面设置。";
      orientationStatus.classList.add("error");
    }
  } finally {
    session.sendingOrientation = false;
  }
}

function changeOrientation(update) {
  updatePreview();
  orientationStatus.textContent = "";
  orientationStatus.classList.remove("error");
  if (active) {
    active.pendingOrientation = { ...active.pendingOrientation, ...update };
    syncOrientation(active);
  }
}

async function loadSlots() {
  if (active) return;
  try {
    const signal = AbortSignal.timeout(4000);
    const [choices, settings] = await Promise.all([request("/api/slots", { signal }), request("/api/video", { signal })]);
    if (active) return;
    renderCodecs(settings);
    const selected = slot.value;
    slot.replaceChildren();
    for (const item of choices) {
      const name = `LanCam ${String(item.slot).padStart(2, "0")}`;
      const used = item.state !== "empty";
      const option = new Option(used ? `${name}（已占用）` : name, item.slot);
      option.disabled = used;
      slot.add(option);
    }
    const preferred = [...slot.options].find((item) => item.value === selected && !item.disabled)
      ?? [...slot.options].find((item) => !item.disabled);
    slot.selectedIndex = preferred?.index ?? -1;
    start.disabled = !secure || !preferred || !selectedCodec();
    if (pollError && preferred) setMessage("请选择一个通道开始共享。");
    if (!preferred) setMessage("所有通道正在使用，请等待其他设备停止共享。", "empty", true);
    pollError = !preferred;
  } catch (error) {
    if (active) return;
    start.disabled = true;
    pollError = true;
    setMessage(error.message, "empty", true);
  }
}

function setActiveControls(isActive) {
  const moveFocus = document.activeElement === (isActive ? start : stop);
  for (const control of [slot, camera, quality, byID("label")]) control.disabled = isActive;
  codecSelect.disabled = isActive || videoSettings?.preferred !== "auto";
  byID("capture-settings").hidden = isActive;
  const details = byID("capture-details");
  if (details) details.hidden = isActive;
  const summary = byID("capture-summary");
  summary.hidden = !isActive;
  if (isActive) {
    summary.textContent = [slot.selectedOptions[0]?.text, camera.selectedOptions[0]?.text,
      quality.selectedOptions[0]?.text].filter(Boolean).join(" / ");
  }
  start.hidden = isActive;
  stop.hidden = !isActive;
  if (moveFocus) (isActive ? stop : start).focus({ preventScroll: true });
}

function matchingCodecs(codec) {
  return browserCodecs?.filter((entry) => {
    if (entry.mimeType.toLowerCase() !== codecMimes[codec]) return false;
    const fmtp = entry.sdpFmtpLine ?? "";
    if (codec === "h264") return /(?:^|;)\s*packetization-mode=1(?:;|$)/.test(fmtp);
    if (codec === "hevc") return !/(?:^|;)\s*profile-id=(?!1(?:;|$))\d+/.test(fmtp);
    if (codec === "av1") return !/(?:^|;)\s*profile=(?!0(?:;|$))\d+/.test(fmtp);
    return true;
  });
}

function selectedCodec() {
  const choices = [...codecSelect.options].filter((option) => !option.disabled && option.value !== "auto");
  return choices.find((option) => option.value === codecSelect.value)?.value
    ?? (codecSelect.value === "auto" ? choices[0]?.value : undefined);
}

function updateQuality() {
  const highest = [...quality.options].find((option) => option.value === "2160-60");
  highest.disabled = !selectedCodec() || selectedCodec() === "h264";
  if (highest.disabled && quality.value === highest.value) quality.value = "2160-30";
  const tip = byID("codec-tip");
  const wasLimited = highest.disabled && selectedCodec();
  tip.textContent = !selectedCodec() ? "手机浏览器与 Windows 没有可用的共同编码。"
    : videoSettings.preferred !== "auto" ? "编码由电脑端指定。"
      : wasLimited ? "选择 H.265 或 AV1 后可尝试 4K 60 fps。" : "";
}

function renderCodecs(settings) {
  const old = codecSelect.value || "auto";
  videoSettings = settings;
  codecSelect.replaceChildren();
  if (settings.preferred === "auto") codecSelect.add(new Option("自动 · 优先兼容", "auto"));
  for (const item of settings.codecs) {
    if (settings.preferred !== "auto" && settings.preferred !== item.codec) continue;
    const supported = !browserCodecs || matchingCodecs(item.codec)?.length > 0;
    const note = !item.available ? "（电脑解码不可用）" : !supported ? "（浏览器不支持发送）" : "";
    const option = new Option(item.name + note, item.codec);
    option.disabled = !item.available || !supported;
    codecSelect.add(option);
  }
  const selectable = [...codecSelect.options].find((option) => option.value === old && !option.disabled);
  codecSelect.value = settings.preferred === "auto" && selectable ? old : settings.preferred;
  codecSelect.disabled = settings.preferred !== "auto";
  updateQuality();
}

function notifyStop(session) {
  if (!session.id) return;
  request("/api/disconnect", {
    method: "POST", keepalive: true,
    body: JSON.stringify({ slot: session.slot, session: session.id }),
  }).catch(() => {});
}

function endSession(session, message = "已停止共享。", error = false, reload = true) {
  if (active !== session) return;
  active = null;
  session.abort.abort();
  clearInterval(session.statsTimer);
  clearTimeout(session.connectionTimer);
  session.peer?.close();
  session.stream?.getTracks().forEach((track) => track.stop());
  session.lock?.release().catch(() => {});
  notifyStop(session);
  preview.srcObject = null;
  preview.parentElement.classList.remove("active");
  orientationStatus.textContent = "";
  stats.textContent = "";
  setActiveControls(false);
  setMessage(message, "empty", error);
  if (reload) loadSlots();
}

function waitForCandidates(peer) {
  if (peer.iceGatheringState === "complete") return Promise.resolve();
  return new Promise((resolve) => {
    const finish = () => {
      clearTimeout(timer);
      peer.removeEventListener("icegatheringstatechange", changed);
      resolve();
    };
    const changed = () => { if (peer.iceGatheringState === "complete") finish(); };
    const timer = setTimeout(finish, 2400);
    peer.addEventListener("icegatheringstatechange", changed);
  });
}

async function keepAwake(session) {
  if (!navigator.wakeLock || document.hidden || session.lock?.released === false) return;
  try {
    session.lock = await navigator.wakeLock.request("screen");
    if (active !== session) await session.lock.release();
  } catch { /* Some browsers disable wake locks in battery-saving mode. */ }
}

async function readStats(session) {
  try {
    const report = await session.peer.getStats(session.track);
    if (active !== session) return;
    for (const item of report.values()) {
      if (item.type !== "outbound-rtp" || !item.frameWidth) continue;
      const fps = item.framesPerSecond;
      const { timestamp, bytesSent } = item;
      const previous = session.previous;
      const bitrate = previous && timestamp > previous.timestamp
        ? ((bytesSent - previous.bytesSent) * 8 / (timestamp - previous.timestamp) / 1000).toFixed(1)
        : null;
      session.previous = { timestamp, bytesSent };
      stats.textContent = [session.codec.toUpperCase(), `${item.frameWidth}×${item.frameHeight}`, fps ? `${Math.round(fps)} fps` : "",
        bitrate ? `${bitrate} Mbps` : ""].filter(Boolean).join(" · ");
      break;
    }
  } catch { /* The peer may have closed while the stats request was pending. */ }
}

async function share(event) {
  event.preventDefault();
  if (active || !(invite || signalClient) || !secure || !slot.value) return;
  const codec = selectedCodec();
  if (!codec) return;
  const session = { slot: Number(slot.value), codec, abort: new AbortController() };
  active = session;
  const cameraDirection = camera.value;
  const label = byID("label").value.trim() || "手机相机";
  const [height, fps] = quality.value.split("-").map(Number);
  const { width, bitrate } = profiles[quality.value];
  setActiveControls(true);
  setMessage("正在打开相机…", "connecting");
  try {
    const stream = await navigator.mediaDevices.getUserMedia({
      audio: false,
      video: { facingMode: { ideal: cameraDirection }, width: { ideal: width, max: width },
        height: { ideal: height, max: height }, frameRate: { ideal: fps, max: fps }, aspectRatio: { ideal: 16 / 9 } },
    });
    if (active !== session) {
      stream.getTracks().forEach((track) => track.stop());
      return;
    }
    session.stream = stream;
    const [track] = stream.getVideoTracks();
    session.track = track;
    track.contentHint = fps === 60 ? "motion" : "detail";
    track.addEventListener("ended", () => endSession(session, "相机已被关闭，请重新开始共享。", true));
    preview.srcObject = stream;
    preview.parentElement.classList.add("active");
    preview.play().catch(() => {});
    keepAwake(session);

    const peer = new RTCPeerConnection({ iceServers: [] });
    session.peer = peer;
    const transceiver = peer.addTransceiver(track, { direction: "sendonly", streams: [stream] });
    const choices = matchingCodecs(codec);
    if (choices?.length && transceiver.setCodecPreferences) {
      const rtx = browserCodecs.filter((entry) => entry.mimeType.toLowerCase() === "video/rtx");
      transceiver.setCodecPreferences([...choices, ...rtx]);
    }
    peer.onconnectionstatechange = () => {
      if (active !== session) return;
      const state = peer.connectionState;
      if (state === "connected") {
        clearTimeout(session.connectionTimer);
        setMessage(`正在共享到 LanCam ${String(session.slot).padStart(2, "0")}`, "live");
      } else if (state === "disconnected") {
        clearTimeout(session.connectionTimer);
        setMessage("连接中断，正在等待网络恢复…", "waiting");
        session.connectionTimer = setTimeout(() => endSession(session, "连接已中断，请重新共享。", true), 8500);
      } else if (state === "failed" || state === "closed") {
        endSession(session, "视频连接已结束，请检查电脑和手机是否在同一网络。", true);
      }
    };
    setMessage("正在连接电脑…", "connecting");
    await peer.setLocalDescription(await peer.createOffer());
    const sender = transceiver.sender;
    const parameters = sender.getParameters();
    if (parameters.encodings?.length) {
      parameters.encodings[0].maxBitrate = bitrate;
      parameters.encodings[0].maxFramerate = fps;
      parameters.degradationPreference = fps === 60 ? "maintain-framerate" : "maintain-resolution";
      await sender.setParameters(parameters).catch(() => {});
    }
    await waitForCandidates(peer);
    if (active !== session) return;
    const orientation = readOrientation();
    session.pendingOrientation = undefined;
    const answer = await request("/api/offer", {
      method: "POST",
      signal: session.abort.signal,
      body: JSON.stringify({ slot: session.slot, codec, label, orientation, sdp: peer.localDescription.sdp }),
    });
    session.id = answer.session;
    session.orientationSync = answer.orientationSync === true;
    if (active !== session) {
      notifyStop(session);
      return;
    }
    session.connectionTimer = setTimeout(() => endSession(session,
      "连接超时。请确认两台设备在同一 Wi-Fi，且 Windows 防火墙允许 LanCam。", true), 12000);
    await peer.setRemoteDescription({ type: answer.type, sdp: answer.sdp });
    if (active !== session) return;
    syncOrientation(session);
    session.statsTimer = setInterval(() => {
      readStats(session);
      if (!document.hidden) syncOrientation(session);
    }, 1100);
  } catch (error) {
    const message = error.name === "NotAllowedError" ? "相机访问被拒绝。请检查浏览器的网站权限。"
      : error.name === "NotReadableError" ? "无法打开相机，可能正在被其他应用使用。"
      : error.message;
    endSession(session, message, true);
  }
}

form.addEventListener("submit", share);
try {
  const saved = JSON.parse(sessionStorage.getItem("lancam-orientation"));
  if ([0, 90, 180, 270].includes(saved?.rotation)) rotation.value = String(saved.rotation);
  mirror.checked = saved?.mirrored === true;
} catch { /* Keep the defaults if the tab stored an invalid value. */ }
updatePreview();
rotation.addEventListener("change", () => changeOrientation({ rotation: Number(rotation.value) }));
mirror.addEventListener("change", () => changeOrientation({ mirrored: mirror.checked }));
codecSelect.addEventListener("change", () => {
  updateQuality();
  start.disabled = !secure || !slot.value || !selectedCodec();
});
stop.addEventListener("click", () => { if (active) endSession(active); });
window.addEventListener("pagehide", () => { if (active) endSession(active, "已停止共享。", false, false); });
document.addEventListener("visibilitychange", () => {
  if (active && !document.hidden) {
    keepAwake(active);
    syncOrientation(active);
  }
});
if (!invite && !signalClient) {
  setMessage("邀请链接无效，请从电脑控制台重新扫描二维码。", "empty", true);
} else if (!secure) {
  setMessage(signalClient ? "浏览器无法访问相机。请用 Safari 或 Chrome 打开 HTTPS 链接。"
    : "浏览器无法访问相机。请先信任电脑的证书，再使用 Safari 或 Chrome 打开 HTTPS 链接。", "empty", true);
} else {
  loadSlots();
  setInterval(() => { if (!document.hidden) loadSlots(); }, signalClient ? 4000 : 2500);
}
