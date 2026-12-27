import { toast } from './lib/components.js';
import { createGlassRenderer } from './lib/glass-webgl.js';

const canvas = document.getElementById('previewCanvas');
const ctx = canvas.getContext('2d');
const glassCanvas = document.getElementById('glassCanvas');
const mjpegImg = document.getElementById('mjpegSource');
const idleOverlay = document.getElementById('idleOverlay');
const idleLabel = document.getElementById('idleLabel');

// Top HUD elements
const hudPill = document.getElementById('hudPill');
const statusDot = document.getElementById('statusDot');
const pillMode = document.getElementById('pillMode');
const pillRes = document.getElementById('pillRes');
const pillFps = document.getElementById('pillFps');
const pillBitrate = document.getElementById('pillBitrate');
const pillDevice = document.getElementById('pillDevice');

// Stream & drawer controls
const btnStreamToggle = document.getElementById('btnStreamToggle');
const streamBtnDot = document.getElementById('streamBtnDot');
const streamBtnLabel = document.getElementById('streamBtnLabel');
const btnQuickStart = document.getElementById('btnQuickStart');
const btnQuickDemo = document.getElementById('btnQuickDemo');
const btnCommands = document.getElementById('btnCommands');
const btnCloseCli = document.getElementById('btnCloseCli');
const cliDrawer = document.getElementById('cliDrawer');
const btnReset = document.getElementById('btnReset');
const btnCollapseDock = document.getElementById('btnCollapseDock');
const controlDock = document.getElementById('controlDock');
const dockNavbar = document.getElementById('dockNavbar');
const dockPanel = document.getElementById('dockPanel');

// Connection inputs
const modeSegmented = document.getElementById('modeSegmented');
const wifiGroup = document.getElementById('wifiGroup');
const androidGroup = document.getElementById('androidGroup');
const androidIngestInfo = document.getElementById('androidIngestInfo');
const streamUrlGroup = document.getElementById('streamUrlGroup');
const inputWifiIp = document.getElementById('inputWifiIp');
const inputWifiPort = document.getElementById('inputWifiPort');
const inputStreamUrl = document.getElementById('inputStreamUrl');
const selectFacing = document.getElementById('selectFacing');
const btnApplyConn = document.getElementById('btnApplyConn');

// Inline health dots
const probeV4L2 = document.getElementById('probeV4L2');
const probeScrcpy = document.getElementById('probeScrcpy');
const probeFFmpeg = document.getElementById('probeFFmpeg');
const chkAutoDetect = document.getElementById('chkAutoDetect');
const discoveredList = document.getElementById('discoveredList');

// Image sliders (lg-slider custom elements)
const sliders = {
  exposure: { el: document.getElementById('slExposure'), out: document.getElementById('valExposure'), fmt: (v) => Number(v).toFixed(2) },
  whiteBalance: { el: document.getElementById('slWhiteBalance'), out: document.getElementById('valWhiteBalance'), fmt: (v) => `${Math.round(v)}K` },
  sharpness: { el: document.getElementById('slSharpness'), out: document.getElementById('valSharpness'), fmt: (v) => Number(v).toFixed(2) },
  vignette: { el: document.getElementById('slVignette'), out: document.getElementById('valVignette'), fmt: (v) => Number(v).toFixed(2) },
  brightness: { el: document.getElementById('slBrightness'), out: document.getElementById('valBrightness'), fmt: (v) => Number(v).toFixed(2) },
  contrast: { el: document.getElementById('slContrast'), out: document.getElementById('valContrast'), fmt: (v) => Number(v).toFixed(2) },
  saturation: { el: document.getElementById('slSaturation'), out: document.getElementById('valSaturation'), fmt: (v) => Number(v).toFixed(2) },
  zoom: { el: document.getElementById('slZoom'), out: document.getElementById('valZoom'), fmt: (v) => `${Number(v).toFixed(2)}×` },
};

// Effects & Background
const rotateSegmented = document.getElementById('rotateSegmented');
const lutSegmented = document.getElementById('lutSegmented');
const slFilmGrain = document.getElementById('slFilmGrain');
const valFilmGrain = document.getElementById('valFilmGrain');
const chkMirror = document.getElementById('chkMirror');
const bgSegmented = document.getElementById('bgSegmented');
const chkAiBlurToggle = document.getElementById('chkAiBlurToggle');
const customBgGroup = document.getElementById('customBgGroup');
const selectCustomBg = document.getElementById('selectCustomBg');
const aiStageInfo = document.getElementById('aiStageInfo');

const OPTICS_TUNING = {
  refraction: 14,
  bezel: 0.45,
  curvature: 3,
  ior: 1.5,
  chroma: 0.08,
  blur: 2,
  specular: 0.7,
  lightAngle: -90,
};

let ws = null;
let appState = null;
let streamAttached = false;
let selectedMode = 'usb';
let lastErrorMsg = '';
let glassRenderer = null;

// Reactive GPU preview mirror so sliders/toggles reflect at 60fps with zero FFmpeg stall.
const previewFx = {
  exposure: 0,
  brightness: 0,
  contrast: 1,
  saturation: 1,
  whiteBalance: 5600,
  sharpness: 0,
  vignette: 0,
  zoom: 1,
  rotation: 0,
  flipH: false,
  colorLut: 'none',
  filmGrain: 0,
  bgMode: 'none',
};

const grainTile = document.createElement('canvas');
grainTile.width = 96;
grainTile.height = 96;
(() => {
  const gctx = grainTile.getContext('2d');
  const imgData = gctx.createImageData(96, 96);
  const d = imgData.data;
  for (let i = 0; i < d.length; i += 4) {
    const v = Math.floor(Math.random() * 255);
    d[i] = v;
    d[i + 1] = v;
    d[i + 2] = v;
    d[i + 3] = 255;
  }
  gctx.putImageData(imgData, 0, 0);
})();

const wsDebounceTimers = new Map();
function sendWSDebounced(key, type, payload, delayMs = 250) {
  if (wsDebounceTimers.has(key)) clearTimeout(wsDebounceTimers.get(key));
  wsDebounceTimers.set(key, setTimeout(() => {
    wsDebounceTimers.delete(key);
    sendWS(type, payload);
  }, delayMs));
}

function notify(message, icon = 'info') {
  if (!message) return;
  toast(message, { icon, duration: 3200 });
}

function resizeCanvas() {
  const dpr = Math.min(window.devicePixelRatio || 1, 2);
  canvas.width = Math.floor(window.innerWidth * dpr);
  canvas.height = Math.floor(window.innerHeight * dpr);
}
window.addEventListener('resize', () => {
  resizeCanvas();
  syncWebGLLenses();
});
resizeCanvas();

function buildCanvasFilterString() {
  let br = Math.max(0.15, 1 + previewFx.brightness + previewFx.exposure * 0.42);
  let ct = Math.max(0.2, previewFx.contrast + previewFx.sharpness * 0.08);
  let sat = Math.max(0, previewFx.saturation);
  let gray = 0;
  let sepia = 0;
  let hue = 0;

  switch (previewFx.colorLut) {
    case 'cinematic':
      ct *= 1.08;
      sat *= 0.92;
      sepia = 0.12;
      hue = -6;
      break;
    case 'warm_film':
      ct *= 1.04;
      sat *= 1.06;
      sepia = 0.28;
      hue = -6;
      break;
    case 'cool_teal':
      ct *= 1.06;
      sat *= 0.95;
      hue = -16;
      break;
    case 'bw_noir':
      ct *= 1.22;
      br *= 0.97;
      gray = 1;
      break;
    case 'vivid':
      ct *= 1.10;
      sat *= 1.32;
      break;
  }

  const parts = [
    `brightness(${br.toFixed(3)})`,
    `contrast(${ct.toFixed(3)})`,
    `saturate(${sat.toFixed(3)})`,
  ];
  if (gray > 0) parts.push(`grayscale(${gray})`);
  if (sepia > 0) parts.push(`sepia(${sepia.toFixed(2)})`);
  if (hue !== 0) parts.push(`hue-rotate(${hue}deg)`);

  if (previewFx.bgMode === 'soft_blur') {
    parts.push('blur(6px)');
  } else if (previewFx.bgMode === 'heavy_blur') {
    parts.push('blur(14px)');
  } else if (previewFx.bgMode === 'custom_image') {
    parts.push('blur(10px)');
  }
  return parts.join(' ');
}

// Render live MJPEG frames onto pure obsidian source canvas with 60fps GPU effects
function renderLoop() {
  const w = canvas.width;
  const h = canvas.height;
  ctx.fillStyle = '#080808';
  ctx.fillRect(0, 0, w, h);

  if (streamAttached && mjpegImg.complete && mjpegImg.naturalWidth > 0) {
    const iw = mjpegImg.naturalWidth;
    const ih = mjpegImg.naturalHeight;
    const rad = ((previewFx.rotation || 0) * Math.PI) / 180;
    const rotSwap = previewFx.rotation === 90 || previewFx.rotation === 270;
    const effW = rotSwap ? ih : iw;
    const effH = rotSwap ? iw : ih;
    const baseScale = effW < effH ? Math.min(w / effW, h / effH) : Math.max(w / effW, h / effH);
    const dw = iw * baseScale * Math.max(1, previewFx.zoom);
    const dh = ih * baseScale * Math.max(1, previewFx.zoom);

    ctx.save();
    ctx.translate(w / 2, h / 2);
    if (rad !== 0) ctx.rotate(rad);
    if (previewFx.flipH) ctx.scale(-1, 1);
    ctx.filter = buildCanvasFilterString();
    ctx.drawImage(mjpegImg, -dw / 2, -dh / 2, dw, dh);
    ctx.restore();

    // White balance temperature overlay
    if (previewFx.whiteBalance !== 5600) {
      const shift = (previewFx.whiteBalance - 5600) / 3000;
      ctx.save();
      if (shift < 0) {
        ctx.fillStyle = `rgba(255, 165, 90, ${Math.min(0.22, Math.abs(shift) * 0.16).toFixed(3)})`;
      } else {
        ctx.fillStyle = `rgba(95, 170, 255, ${Math.min(0.22, shift * 0.16).toFixed(3)})`;
      }
      ctx.fillRect(0, 0, w, h);
      ctx.restore();
    }

    // Vignette / Matte studio radial falloff
    let vig = previewFx.vignette;
    if (previewFx.bgMode === 'heavy_blur') vig = Math.max(vig, 0.40);
    if (previewFx.bgMode === 'custom_image') vig = Math.max(vig, 0.55);
    if (vig > 0.01) {
      ctx.save();
      const grad = ctx.createRadialGradient(w / 2, h / 2, Math.min(w, h) * 0.25, w / 2, h / 2, Math.hypot(w, h) * 0.55);
      grad.addColorStop(0, 'rgba(0,0,0,0)');
      grad.addColorStop(1, `rgba(0,0,0,${Math.min(0.85, vig * 0.85).toFixed(3)})`);
      ctx.fillStyle = grad;
      ctx.fillRect(0, 0, w, h);
      ctx.restore();
    }

    // Film grain pattern overlay
    if (previewFx.filmGrain > 0.01) {
      ctx.save();
      ctx.globalAlpha = Math.min(0.25, previewFx.filmGrain * 0.22);
      ctx.globalCompositeOperation = 'overlay';
      const pattern = ctx.createPattern(grainTile, 'repeat');
      if (pattern) {
        ctx.translate(Math.floor(Math.random() * 48), Math.floor(Math.random() * 48));
        ctx.fillStyle = pattern;
        ctx.fillRect(-48, -48, w + 96, h + 96);
      }
      ctx.restore();
    }
  }
  requestAnimationFrame(renderLoop);
}
requestAnimationFrame(renderLoop);

// Real-time WebGL optical refraction over the live video canvas
try {
  glassRenderer = createGlassRenderer(glassCanvas, canvas);
  glassRenderer.start();
} catch (err) {
  console.warn('WebGL liquid glass unavailable, falling back to CSS:', err);
  glassCanvas.classList.add('hidden');
}

function rectLens(el, radius) {
  if (!el || el.classList.contains('hidden')) return null;
  const r = el.getBoundingClientRect();
  if (r.width < 2 || r.height < 2) return null;
  return {
    x: r.left,
    y: r.top,
    width: r.width,
    height: r.height,
    radius: radius === 'capsule' ? Math.min(r.width, r.height) / 2 : radius,
    ...OPTICS_TUNING,
  };
}

function syncWebGLLenses() {
  if (!glassRenderer) return;
  const lenses = [
    rectLens(hudPill, 'capsule'),
    rectLens(dockNavbar, 'capsule'),
    !controlDock.classList.contains('collapsed') ? rectLens(dockPanel, 20) : null,
    !cliDrawer.classList.contains('hidden') ? rectLens(cliDrawer, 20) : null,
  ].filter(Boolean);
  glassRenderer.setLenses(lenses);
}

const layoutObserver = new ResizeObserver(() => syncWebGLLenses());
[hudPill, dockNavbar, dockPanel, cliDrawer].forEach((el) => {
  if (el) layoutObserver.observe(el);
});

function ensurePreviewStream(active) {
  if (active && !streamAttached) {
    mjpegImg.src = `/stream/preview.mjpg?t=${Date.now()}`;
    streamAttached = true;
  } else if (!active && streamAttached) {
    mjpegImg.removeAttribute('src');
    streamAttached = false;
  }
}

function formatResolution(w, h) {
  if (w === 3840 && h === 2160) return '2160p';
  if (w === 2560 && h === 1440) return '1440p';
  if (w === 1920 && h === 1080) return '1080p';
  if (w === 1280 && h === 720) return '720p';
  return `${w}×${h}`;
}

function connectWS() {
  const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
  ws = new WebSocket(`${proto}//${location.host}/ws`);

  ws.onmessage = (evt) => {
    try {
      const msg = JSON.parse(evt.data);
      if (msg.error) notify(msg.error, 'alert');
      if (msg.type === 'init' && msg.data) {
        if (msg.data.state) applyState(msg.data.state);
        if (msg.data.probe) applyProbe(msg.data.probe);
        if (msg.data.plan) applyPlan(msg.data.plan);
        if (msg.data.discoveredDevices) renderDiscoveredDevices(msg.data.discoveredDevices);
      } else if (msg.type === 'state' && msg.data) {
        applyState(msg.data);
      } else if (msg.type === 'discovered_devices') {
        renderDiscoveredDevices(msg.data || []);
      } else if (msg.type === 'probe' && msg.data) {
        if (msg.data.probe) applyProbe(msg.data.probe);
        if (msg.data.plan) applyPlan(msg.data.plan);
      } else if (msg.type === 'ack' && msg.data && msg.data.plan) {
        applyPlan(msg.data.plan);
      }
    } catch (err) {
      console.error('WS parse error', err);
    }
  };

  ws.onclose = () => setTimeout(connectWS, 1500);
}

function sendWS(type, payload = {}) {
  if (!ws || ws.readyState !== WebSocket.OPEN) {
    notify('Control link disconnected', 'alert');
    return;
  }
  ws.send(JSON.stringify({ type, payload }));
}

function applyState(st) {
  appState = st;
  const active = st.telemetry.status === 'streaming' || st.telemetry.status === 'connecting';

  statusDot.className = `tally-dot ${st.telemetry.status}`;
  pillMode.textContent = (
    st.connection.mode === 'demo' ? 'TEST'
      : st.connection.mode === 'android' ? 'APP'
        : st.connection.mode || 'usb'
  ).toUpperCase();
  pillRes.textContent = formatResolution(st.telemetry.width, st.telemetry.height);
  pillFps.textContent = `${Math.round(st.telemetry.fps || 0)}fps`;
  pillBitrate.textContent = `${(st.telemetry.bitrateKbps / 1000).toFixed(1)} Mbps`;
  pillDevice.textContent = st.connection.v4l2Device;
  idleLabel.textContent = st.connection.mode === 'android' && st.telemetry.status === 'connecting'
    ? `WAITING FOR ANDROID APP · :9000`
    : `NO SIGNAL · ${st.connection.v4l2Device}`;

  if (st.telemetry.phone && st.telemetry.phone.connected) {
    const p = st.telemetry.phone;
    androidIngestInfo.textContent = `${p.activeLens || 'main'} · ${p.batteryPercent}% · ${p.thermalStatus || 'nominal'}`;
  } else {
    androidIngestInfo.textContent = 'TCP :9000 · WS :8090 (auto-switches on connect)';
  }

  if (active) {
    streamBtnLabel.textContent = 'Stop';
    streamBtnDot.classList.remove('hidden');
    btnStreamToggle.setAttribute('tone', 'clear');
    idleOverlay.classList.add('hidden');
    ensurePreviewStream(true);
  } else {
    streamBtnLabel.textContent = 'Start';
    streamBtnDot.classList.add('hidden');
    btnStreamToggle.setAttribute('tone', 'light');
    idleOverlay.classList.remove('hidden');
    ensurePreviewStream(false);
  }

  if (st.telemetry.lastError && st.telemetry.lastError !== lastErrorMsg) {
    lastErrorMsg = st.telemetry.lastError;
    notify(st.telemetry.lastError, 'alert');
  } else if (!st.telemetry.lastError) {
    lastErrorMsg = '';
  }

  selectedMode = st.connection.mode;
  syncModeUI(selectedMode);
  modeSegmented.value = selectedMode;
  if (document.activeElement !== inputWifiIp) inputWifiIp.value = st.connection.wifiIp || '';
  if (document.activeElement !== inputWifiPort) inputWifiPort.value = st.connection.wifiPort || 5555;
  if (document.activeElement !== inputStreamUrl) inputStreamUrl.value = st.connection.streamUrl || '';
  selectFacing.value = st.connection.cameraFacing || 'back';

  for (const [key, item] of Object.entries(sliders)) {
    if (!item.el.contains(document.activeElement) && st.adjustments[key] !== undefined) {
      item.el.value = st.adjustments[key];
      if (!wsDebounceTimers.has(`adj:${key}`)) {
        previewFx[key] = st.adjustments[key];
      }
    }
    item.out.textContent = item.fmt(item.el.value);
  }

  lutSegmented.value = st.effects.colorLut || 'none';
  rotateSegmented.value = String(st.effects.rotation || 0);
  if (!slFilmGrain.contains(document.activeElement)) {
    slFilmGrain.value = st.effects.filmGrain;
    if (!wsDebounceTimers.has('fx:filmGrain')) {
      previewFx.filmGrain = st.effects.filmGrain || 0;
    }
  }
  valFilmGrain.textContent = Number(slFilmGrain.value).toFixed(2);
  chkMirror.checked = !!st.effects.flipH;

  previewFx.colorLut = st.effects.colorLut || 'none';
  previewFx.rotation = st.effects.rotation || 0;
  previewFx.flipH = !!st.effects.flipH;
  previewFx.bgMode = st.background.mode || 'none';

  bgSegmented.value = st.background.mode || 'none';
  chkAiBlurToggle.checked = st.background.mode === 'soft_blur' || st.background.mode === 'heavy_blur';
  customBgGroup.style.opacity = st.background.mode === 'custom_image' ? '1' : '0.45';

  if (!cliDrawer.classList.contains('hidden')) {
    refreshCliInspector();
  }

  requestAnimationFrame(syncWebGLLenses);
}

function setDotStatus(el, ok) {
  const dot = el.querySelector('.dot');
  if (dot) dot.className = `dot ${ok ? 'ok' : 'warn'}`;
}

function applyProbe(probe) {
  if (probe.v4l2) {
    setDotStatus(probeV4L2, probe.v4l2.exists && probe.v4l2.writable);
  }
  setDotStatus(probeScrcpy, !!probe.scrcpyFound);
  setDotStatus(probeFFmpeg, !!probe.ffmpegFound);
  if (probe.aiStage) {
    aiStageInfo.textContent = probe.aiStage.workerAlive
      ? `${probe.aiStage.backend} (connected)`
      : probe.aiStage.backend;
  }
}

function applyPlan(plan) {
  if (!plan) return;
  document.getElementById('cliIngest').textContent = plan.ingest ? plan.ingest.shell : '(FFmpeg direct ingest)';
  document.getElementById('cliFFmpeg').textContent = plan.filter ? plan.filter.shell : '';
}

async function refreshCliInspector() {
  try {
    const res = await fetch('/api/commands');
    const data = await res.json();
    if (data.v4l2SetupCmd) {
      document.getElementById('cliV4L2').textContent = data.v4l2SetupCmd.join(' ');
    }
    if (data.plan) applyPlan(data.plan);
  } catch (e) {
    console.error(e);
  }
}

async function loadBackgrounds() {
  try {
    const res = await fetch('/api/backgrounds');
    const data = await res.json();
    if (Array.isArray(data.items)) {
      selectCustomBg.innerHTML = '';
      for (const item of data.items) {
        const opt = document.createElement('option');
        opt.value = item.id;
        opt.textContent = item.label.replace(' (Built-in)', '');
        selectCustomBg.appendChild(opt);
      }
    }
  } catch (e) {
    console.error(e);
  }
}

let cachedDiscovered = [];

function renderDiscoveredDevices(devices) {
  cachedDiscovered = Array.isArray(devices) ? devices : [];
  if (!chkAutoDetect.checked) {
    discoveredList.innerHTML = '<span class="discovered-empty">Auto-Detect paused</span>';
    return;
  }
  if (!cachedDiscovered.length) {
    discoveredList.innerHTML = '<span class="discovered-empty">Listening for Android beacons on LAN…</span>';
    return;
  }
  discoveredList.innerHTML = '';
  for (const dev of cachedDiscovered) {
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'discovered-item';
    btn.innerHTML = `<span class="dot"></span><span>${escapeHtml(dev.device)} · ${escapeHtml(dev.ip)}</span>`;
    btn.addEventListener('click', () => {
      selectedMode = 'wifi';
      modeSegmented.value = 'wifi';
      syncModeUI('wifi');
      inputWifiIp.value = dev.ip;
      sendWS('set_connection', {
        mode: 'wifi',
        wifiIp: dev.ip,
        wifiPort: parseInt(inputWifiPort.value, 10) || 5555,
        cameraFacing: selectFacing.value,
        autoStart: true,
      });
      notify(`Connecting to ${dev.device} (${dev.ip})`, 'check');
      requestAnimationFrame(syncWebGLLenses);
    });
    discoveredList.appendChild(btn);
  }
  requestAnimationFrame(syncWebGLLenses);
}

async function loadDiscovered() {
  try {
    const res = await fetch('/api/discover');
    const data = await res.json();
    if (Array.isArray(data.devices)) {
      renderDiscoveredDevices(data.devices);
    }
  } catch (e) {
    console.error(e);
  }
}

function escapeHtml(str) {
  return String(str || '').replace(/[&<>"']/g, (ch) => ({
    '&': '&amp;',
    '<': '&lt;',
    '>': '&gt;',
    '"': '&quot;',
    "'": '&#39;',
  }[ch]));
}

chkAutoDetect.addEventListener('change', () => {
  if (chkAutoDetect.checked) {
    loadDiscovered();
  } else {
    renderDiscoveredDevices(cachedDiscovered);
  }
  requestAnimationFrame(syncWebGLLenses);
});

function syncModeUI(mode) {
  wifiGroup.classList.toggle('hidden', mode !== 'wifi');
  androidGroup.classList.toggle('hidden', mode !== 'android');
  streamUrlGroup.classList.toggle('hidden', mode !== 'rtsp' && mode !== 'srt');
}

// Navbar tabs
const navButtons = [...dockNavbar.querySelectorAll(':scope > button')];
navButtons.forEach((btn, idx) => {
  btn.addEventListener('click', () => {
    dockNavbar.setCurrent(idx);
    document.querySelectorAll('.tab-pane').forEach((p) => p.classList.remove('active'));
    document.querySelector(`.tab-pane[data-pane="${btn.dataset.tab}"]`)?.classList.add('active');
    requestAnimationFrame(syncWebGLLenses);
  });
});

btnCollapseDock.addEventListener('click', () => {
  controlDock.classList.toggle('collapsed');
  requestAnimationFrame(syncWebGLLenses);
});

// Transport segmented control
modeSegmented.addEventListener('change', (e) => {
  selectedMode = e.detail.value;
  syncModeUI(selectedMode);
  requestAnimationFrame(syncWebGLLenses);
});

btnApplyConn.addEventListener('click', () => {
  sendWS('set_connection', {
    mode: selectedMode,
    wifiIp: inputWifiIp.value.trim(),
    wifiPort: parseInt(inputWifiPort.value, 10) || 5555,
    streamUrl: inputStreamUrl.value.trim(),
    cameraFacing: selectFacing.value,
    autoStart: true,
  });
  notify(`Connecting via ${selectedMode.toUpperCase()}`, 'check');
});

btnStreamToggle.addEventListener('click', () => {
  const active = appState && (appState.telemetry.status === 'streaming' || appState.telemetry.status === 'connecting');
  sendWS('pipeline_action', { action: active ? 'stop' : 'start' });
  notify(active ? 'Stream stopped' : 'Starting stream', active ? 'info' : 'check');
});

btnQuickStart.addEventListener('click', () => {
  sendWS('pipeline_action', { action: 'start' });
  notify('Connecting camera pipeline', 'check');
});

btnQuickDemo.addEventListener('click', () => {
  sendWS('set_connection', { mode: 'demo', autoStart: true });
  notify('Test feed active', 'check');
});

btnReset.addEventListener('click', () => {
  sendWS('reset_defaults', {});
  notify('Controls reset', 'check');
});

btnCommands.addEventListener('click', () => {
  cliDrawer.classList.toggle('hidden');
  if (!cliDrawer.classList.contains('hidden')) refreshCliInspector();
  requestAnimationFrame(syncWebGLLenses);
});
btnCloseCli.addEventListener('click', () => {
  cliDrawer.classList.add('hidden');
  requestAnimationFrame(syncWebGLLenses);
});

// Image adjustment sliders: instant GPU preview + 250ms debounced backend sync
for (const [key, item] of Object.entries(sliders)) {
  const pushValue = (immediate = false) => {
    const val = parseFloat(item.el.value);
    item.out.textContent = item.fmt(val);
    previewFx[key] = val;
    if (immediate) {
      if (wsDebounceTimers.has(`adj:${key}`)) {
        clearTimeout(wsDebounceTimers.get(`adj:${key}`));
        wsDebounceTimers.delete(`adj:${key}`);
      }
      sendWS('set_adjustments', { [key]: val });
    } else {
      sendWSDebounced(`adj:${key}`, 'set_adjustments', { [key]: val }, 250);
    }
  };
  item.el.addEventListener('input', () => pushValue(false));
  item.el.addEventListener('change', () => pushValue(true));
}

// Orientation & Look / Effects
rotateSegmented.addEventListener('change', (e) => {
  const rot = parseInt(e.detail.value, 10) || 0;
  previewFx.rotation = rot;
  sendWS('set_effects', { rotation: rot });
});

lutSegmented.addEventListener('change', (e) => {
  previewFx.colorLut = e.detail.value;
  sendWS('set_effects', { colorLut: e.detail.value });
});

const pushFilmGrain = (immediate = false) => {
  const val = parseFloat(slFilmGrain.value);
  valFilmGrain.textContent = Number(val).toFixed(2);
  previewFx.filmGrain = val;
  if (immediate) {
    if (wsDebounceTimers.has('fx:filmGrain')) {
      clearTimeout(wsDebounceTimers.get('fx:filmGrain'));
      wsDebounceTimers.delete('fx:filmGrain');
    }
    sendWS('set_effects', { filmGrain: val });
  } else {
    sendWSDebounced('fx:filmGrain', 'set_effects', { filmGrain: val }, 250);
  }
};
slFilmGrain.addEventListener('input', () => pushFilmGrain(false));
slFilmGrain.addEventListener('change', () => pushFilmGrain(true));

chkMirror.addEventListener('change', () => {
  previewFx.flipH = chkMirror.checked;
  sendWS('set_effects', { flipH: chkMirror.checked });
});

// Matte / AI Background
bgSegmented.addEventListener('change', (e) => {
  previewFx.bgMode = e.detail.value;
  sendWS('set_background', {
    mode: e.detail.value,
    customImage: selectCustomBg.value,
  });
});

chkAiBlurToggle.addEventListener('change', () => {
  const mode = chkAiBlurToggle.checked ? 'soft_blur' : 'none';
  previewFx.bgMode = mode;
  sendWS('set_background', {
    mode,
    customImage: selectCustomBg.value,
  });
});

selectCustomBg.addEventListener('change', () => {
  if (appState && appState.background.mode === 'custom_image') {
    sendWS('set_background', { customImage: selectCustomBg.value });
  }
});

loadBackgrounds();
loadDiscovered();
refreshCliInspector();
connectWS();
requestAnimationFrame(syncWebGLLenses);
