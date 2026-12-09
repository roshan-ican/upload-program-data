const ALLOWED_EXTS = [".bin", ".hex", ".elf", ".fw", ".dfu", ".uf2", ".img"];

const statusDot = document.getElementById("status-dot");
const statusSubtitle = document.getElementById("status-subtitle");
const ackBadge = document.getElementById("ack-badge");
const portBadge = document.getElementById("port-badge");
const dropZone = document.getElementById("drop-zone");
const browseBtn = document.getElementById("browse-btn");
const fileLabel = document.getElementById("file-label");
const progressLabel = document.getElementById("progress-label");
const progressPct = document.getElementById("progress-pct");
const progressFill = document.getElementById("progress-fill");
const progressSpeed = document.getElementById("progress-speed");
const progressBytes = document.getElementById("progress-bytes");
const recoveryBanner = document.getElementById("recovery-banner");
const recoveryTitle = document.getElementById("recovery-title");
const recoveryHint = document.getElementById("recovery-hint");
const successBanner = document.getElementById("success-banner");
const retryBtn = document.getElementById("retry-btn");
const logOutput = document.getElementById("log-output");
const clearLogsBtn = document.getElementById("clear-logs-btn");
const portInput = document.getElementById("port-input");
const portsDataList = document.getElementById("usb-ports-list");
const baudInput = document.getElementById("baud-input");
const mockToggle = document.getElementById("mock-toggle");
const refreshPortsBtn = document.getElementById("refresh-ports-btn");
const applySettingsBtn = document.getElementById("apply-settings-btn");

function appendLog(level, message, timestamp) {
  const ts = timestamp || new Date().toTimeString().slice(0, 8);
  const tag = (level || "info").toUpperCase().padEnd(5, " ");
  logOutput.textContent += `[${ts}] ${tag} ${message}\n`;
  logOutput.scrollTop = logOutput.scrollHeight;
}

function formatBytes(bytes) {
  const n = bytes || 0;
  if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(2)} MB`;
  if (n >= 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${n} B`;
}

function isAllowedFileName(name) {
  const lower = (name || "").toLowerCase();
  return ALLOWED_EXTS.some((ext) => lower.endsWith(ext));
}

function renderStatus(st) {
  if (!st) return;

  statusDot.className = "dot";
  portBadge.className = "badge";
  ackBadge.className = "badge badge-dim";

  if (st.state === "connected" || st.state === "done") {
    statusDot.classList.add("dot-green");
    portBadge.classList.add("connected");
    portBadge.textContent = st.portName ? `${st.portName} @ ${st.baudRate}` : "Connected";
    ackBadge.className = "badge connected";
    ackBadge.textContent = "TCU_OK";
  } else if (st.state === "uploading") {
    statusDot.classList.add("dot-blue");
    portBadge.classList.add("uploading");
    portBadge.textContent = st.portName ? `Flashing ${st.portName}` : "Uploading";
    ackBadge.className = "badge uploading";
    ackBadge.textContent = "UPLOADING";
  } else if (st.state === "error") {
    statusDot.classList.add("dot-red");
    portBadge.textContent = st.portName || "Error";
    ackBadge.textContent = "ERR";
  } else {
    statusDot.classList.add("dot-gray");
    portBadge.textContent = "Disconnected";
    ackBadge.textContent = "TCU?";
  }

  statusSubtitle.textContent = st.message || "Waiting for SMBD PCB on USB…";

  const pct = Math.max(0, Math.min(100, Math.round(st.progress || 0)));
  progressPct.textContent = `${pct}%`;
  progressFill.style.width = `${pct}%`;
  progressBytes.textContent = `${formatBytes(st.bytesSent)} / ${formatBytes(st.totalBytes)}`;

  if (st.speedKBps > 0 && (st.state === "uploading" || st.state === "done")) {
    progressSpeed.textContent = `${st.speedKBps.toFixed(1)} KB/s (${st.baudRate} 8N1)`;
  } else {
    progressSpeed.textContent = `Default speed: ${st.baudRate || 115200} 8N1`;
  }

  if (st.state === "uploading") {
    progressLabel.textContent = st.fileName ? `Uploading ${st.fileName}…` : "Uploading firmware…";
  } else if (st.state === "done") {
    progressLabel.textContent = "Verified & complete";
  } else if (st.state === "error") {
    progressLabel.textContent = "Upload failed";
  } else if (st.state === "connected") {
    progressLabel.textContent = "Ready to upload";
  } else {
    progressLabel.textContent = "Waiting for board…";
  }

  recoveryBanner.classList.toggle("hidden", st.state !== "error");
  if (st.state === "error") {
    recoveryTitle.textContent = st.message || "Upload failed";
    recoveryHint.textContent = st.recoveryHint || "Press the board's physical Reset button and try flashing again.";
  }

  successBanner.classList.toggle("hidden", st.state !== "done");
}

async function flashPath(path) {
  if (!path) return;
  const filename = path.split(/[/\\]/).pop();
  fileLabel.textContent = filename;
  fileLabel.classList.remove("hidden");

  if (!isAllowedFileName(filename)) {
    const msg = `Unsupported file "${filename}". Allowed: ${ALLOWED_EXTS.join(", ")}`;
    appendLog("error", msg);
    recoveryTitle.textContent = "Unsupported file type";
    recoveryHint.textContent = msg;
    recoveryBanner.classList.remove("hidden");
    return;
  }

  appendLog("info", `Selected firmware: ${path}`);
  try {
    await window.go.main.App.FlashFile(path);
  } catch (err) {
    appendLog("error", String(err));
    recoveryTitle.textContent = String(err);
    recoveryHint.textContent = "Press the board's physical Reset button and try flashing again.";
    recoveryBanner.classList.remove("hidden");
  }
}

async function browseForFirmware() {
  try {
    const path = await window.go.main.App.BrowseFirmware();
    if (path) {
      await flashPath(path);
    }
  } catch (err) {
    appendLog("error", `Browse failed: ${err}`);
  }
}

async function refreshUSBPorts() {
  try {
    const ports = await window.go.main.App.ListUSBPorts();
    portsDataList.innerHTML = "";
    (ports || []).forEach((p) => {
      const opt = document.createElement("option");
      opt.value = p.name;
      opt.label = p.product ? `${p.name} — ${p.product}` : p.name;
      portsDataList.appendChild(opt);
    });
    appendLog("info", `Found ${(ports || []).length} USB serial port(s).`);
  } catch (err) {
    appendLog("error", `Port scan failed: ${err}`);
  }
}

browseBtn.addEventListener("click", (e) => {
  e.stopPropagation();
  browseForFirmware();
});

dropZone.addEventListener("click", () => browseForFirmware());

retryBtn.addEventListener("click", async () => {
  try {
    await window.go.main.App.RetryLastFile();
  } catch (err) {
    appendLog("error", String(err));
  }
});

clearLogsBtn.addEventListener("click", () => {
  logOutput.textContent = "";
});

refreshPortsBtn.addEventListener("click", () => refreshUSBPorts());

applySettingsBtn.addEventListener("click", async () => {
  const port = portInput.value.trim();
  const baud = parseInt(baudInput.value, 10) || 115200;
  const mock = mockToggle.checked;
  try {
    await window.go.main.App.UpdateSettings(port, baud, mock);
    appendLog("info", `Settings applied (port=${port || "auto-USB"}, baud=${baud}, mock=${mock}).`);
  } catch (err) {
    appendLog("error", `Update settings failed: ${err}`);
  }
});

async function init() {
  if (window.runtime) {
    window.runtime.EventsOn("uploader:status", renderStatus);
    window.runtime.EventsOn("uploader:log", (entry) => {
      appendLog(entry.level, entry.message, entry.timestamp);
    });
    window.runtime.OnFileDrop((_x, _y, paths) => {
      if (paths && paths.length > 0) {
        flashPath(paths[0]);
      }
    }, true);
  }

  if (window.go && window.go.main && window.go.main.App) {
    const [status, settings] = await Promise.all([
      window.go.main.App.GetStatus(),
      window.go.main.App.GetSettings(),
    ]);
    renderStatus(status);
    if (settings) {
      portInput.value = settings.portOverride || "";
      baudInput.value = settings.baudRate || 115200;
      mockToggle.checked = Boolean(settings.mockMode);
    }
  }
}

init();
