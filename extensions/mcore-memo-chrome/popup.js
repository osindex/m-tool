const SOURCE_LABELS = {
  "web-chatgpt": "ChatGPT",
  "web-claude": "Claude",
  "web-deepseek": "DeepSeek",
  "web-gemini": "Gemini",
  "web-other": "网页对话",
};

const elEnabled = document.getElementById("enabled");
const elPort = document.getElementById("port");
const elToken = document.getElementById("token");
const elStatus = document.getElementById("statusBadge");
const elSave = document.getElementById("saveBtn");
const elSyncNow = document.getElementById("syncNowBtn");
const elQueueBar = document.getElementById("queueBar");
const elQueueText = document.getElementById("queueText");
const elFlush = document.getElementById("flushBtn");
const elRecent = document.getElementById("recentList");

function setStatus(ok, text) {
  elStatus.className = `status ${ok ? "ok" : "warn"}`;
  elStatus.textContent = text;
}

function renderRecent(list) {
  elRecent.innerHTML = "";
  if (!Array.isArray(list) || list.length === 0) {
    const li = document.createElement("li");
    li.className = "empty";
    li.textContent = "暂无同步记录（打开 ChatGPT / Claude / DeepSeek / Gemini 对话后自动同步）";
    elRecent.appendChild(li);
    return;
  }
  list.forEach((it) => {
    const li = document.createElement("li");
    const t = document.createElement("div");
    t.className = "rec-title";
    t.textContent = it.title || "未命名对话";
    const m = document.createElement("div");
    m.className = "rec-meta";
    const d = new Date(it.syncedAt || Date.now());
    const hhmm = `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
    m.textContent = `${SOURCE_LABELS[it.source] || it.source} · ${it.turns || 0} 轮 · ${hhmm}`;
    li.appendChild(t);
    li.appendChild(m);
    elRecent.appendChild(li);
  });
}

function loadState() {
  chrome.runtime.sendMessage({ type: "MCORE_GET_STATE" }, (st) => {
    if (!st) return;
    elEnabled.checked = Boolean(st.enabled);
    elPort.value = st.port || 19477;
    elToken.value = "";
    elToken.placeholder = st.hasToken
      ? `已配置 (${st.tokenPreview})，留空保持不变或粘贴新 Token`
      : "粘贴 64 位配对 Token…";
    setStatus(Boolean(st.ping && st.ping.ok), (st.ping && st.ping.message) || "未连接");
    if (st.offlineCount > 0) {
      elQueueBar.classList.remove("hidden");
      elQueueText.textContent = `离线待重传队列：${st.offlineCount} 条`;
    } else {
      elQueueBar.classList.add("hidden");
    }
    renderRecent(st.recentSyncs);
  });
}

function saveSettings() {
  elSave.disabled = true;
  chrome.runtime.sendMessage(
    {
      type: "MCORE_SAVE_SETTINGS",
      enabled: elEnabled.checked,
      port: Number(elPort.value) || 19477,
      token: elToken.value.trim(),
    },
    (res) => {
      elSave.disabled = false;
      elToken.value = "";
      if (res && res.ping) {
        setStatus(Boolean(res.ping.ok), res.ping.message);
      }
      loadState();
    }
  );
}

elSave.addEventListener("click", saveSettings);
elEnabled.addEventListener("change", saveSettings);

elFlush.addEventListener("click", () => {
  chrome.runtime.sendMessage({ type: "MCORE_FLUSH_QUEUE" }, (res) => {
    if (res) {
      setStatus(res.remaining === 0, `已重传 ${res.flushed} 条，剩余 ${res.remaining} 条`);
    }
    loadState();
  });
});

elSyncNow.addEventListener("click", () => {
  chrome.tabs.query({ active: true, currentWindow: true }, (tabs) => {
    const tab = tabs && tabs[0];
    if (!tab || !tab.id) {
      setStatus(false, "未找到当前活动标签页");
      return;
    }
    chrome.tabs.sendMessage(tab.id, { type: "MCORE_FORCE_CAPTURE" }, (res) => {
      if (chrome.runtime.lastError) {
        setStatus(false, "当前页面不是支持的 AI 网页（ChatGPT / Claude / DeepSeek / Gemini）");
        return;
      }
      if (!res) {
        setStatus(false, "同步未返回结果");
        return;
      }
      if (res.status === "delivered") {
        setStatus(true, `已同步 ${res.count || 0} 轮对话到 MCore`);
        loadState();
      } else if (res.status === "queued") {
        setStatus(false, res.message || `MCore 离线，已暂存离线队列`);
        loadState();
      } else if (res.status === "paused") {
        setStatus(false, res.message || "自动同步已暂停");
      } else {
        setStatus(false, res.reason || res.message || "未检测到对话内容");
      }
    });
  });
});

loadState();
