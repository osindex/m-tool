const DEFAULT_PORT = 19477;
const MAX_OFFLINE_QUEUE = 50;
const MAX_RECENT = 15;

const ALLOWED_AI_HOSTS = new Set([
  "chatgpt.com",
  "chat.openai.com",
  "claude.ai",
  "chat.deepseek.com",
  "gemini.google.com",
]);

// Restrict chrome.storage.local to trusted extension contexts (popup/service worker) so content scripts
// cannot directly read the pairing token or offline queue.
if (chrome.storage && chrome.storage.local && typeof chrome.storage.local.setAccessLevel === "function") {
  void chrome.storage.local.setAccessLevel({ accessLevel: "TRUSTED_CONTEXTS" }).catch(() => {});
}

// Serialize all chrome.storage.local read-modify-write queue mutations to prevent lost updates.
let storageChain = Promise.resolve();
function withStorageLock(fn) {
  const next = storageChain.then(fn, fn);
  storageChain = next.catch(() => {});
  return next;
}

function isTrustedExtensionPageSender(sender) {
  if (!sender || sender.id !== chrome.runtime.id) return false;
  if (sender.tab) return false; // Never allow content scripts running inside web pages!
  const extOrigin = chrome.runtime.getURL("");
  return typeof sender.url === "string" && sender.url.startsWith(extOrigin);
}

function isAllowedAITabSender(sender) {
  if (!sender || sender.id !== chrome.runtime.id || !sender.tab || !sender.tab.url) {
    return false;
  }
  try {
    const u = new URL(sender.tab.url);
    return u.protocol === "https:" && ALLOWED_AI_HOSTS.has(u.hostname.toLowerCase());
  } catch (_err) {
    return false;
  }
}

async function getConfig() {
  return chrome.storage.local.get({
    enabled: true,
    port: DEFAULT_PORT,
    token: "",
    offlineQueue: [],
    recentSyncs: [],
    lastStatus: { ok: false, message: "尚未配对" },
  });
}

function normalizePort(raw) {
  const n = Number(raw);
  if (!Number.isInteger(n) || n < 1024 || n > 65535) return DEFAULT_PORT;
  return n;
}

function conversationKey(payload) {
  return `${payload.source}|${payload.external_id || payload.url || payload.title}`;
}

async function postToMCore(port, token, payload) {
  const res = await fetch(`http://127.0.0.1:${port}/v1/memory/web-sync`, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      "X-MCore-Web-Token": token,
    },
    body: JSON.stringify(payload),
  });
  if (!res.ok) {
    const errText = await res.text().catch(() => "");
    const err = new Error(errText || `HTTP ${res.status}`);
    err.status = res.status;
    throw err;
  }
  return res.json();
}

async function pingMCore(port, token) {
  if (!token) {
    return { ok: false, message: "请先粘贴 MCore 记忆库的配对 Token" };
  }
  try {
    const res = await fetch(`http://127.0.0.1:${port}/v1/memory/web-ping`, {
      method: "GET",
      headers: {
        "X-MCore-Web-Token": token,
      },
    });
    if (res.status === 401) {
      return { ok: false, message: "Token 不匹配，请在 MCore 复制最新配对 Token" };
    }
    if (!res.ok) {
      return { ok: false, message: `连接异常（HTTP ${res.status}）` };
    }
    const data = await res.json();
    const st = data.stats || {};
    return {
      ok: true,
      message: `已连接 MCore（${st.total_cards || 0} 卡片 · ${st.total_convs || 0} 对话）`,
      stats: st,
    };
  } catch (_err) {
    return { ok: false, message: "未检测到运行中的 MCore 同步服务（请确认已开启「🌐 网页同步」）" };
  }
}

function payloadRev(payload) {
  if (payload && Number.isFinite(Number(payload.updated_at_ms))) {
    return Number(payload.updated_at_ms);
  }
  return Number((payload && payload.updated_at) || 0) * 1000;
}

function enqueueOffline(payload, statusMsg) {
  return withStorageLock(async () => {
    const cfg = await getConfig();
    const queue = Array.isArray(cfg.offlineQueue) ? [...cfg.offlineQueue] : [];
    const key = conversationKey(payload);
    const rev = payloadRev(payload);
    const idx = queue.findIndex((item) => item.key === key);
    const entry = { key, rev, payload, queuedAt: Date.now() };
    if (idx >= 0) {
      // Never replace a newer queued revision with an older snapshot.
      if (rev >= Number(queue[idx].rev || 0)) {
        queue[idx] = entry;
      }
    } else {
      queue.push(entry);
    }
    while (queue.length > MAX_OFFLINE_QUEUE) {
      queue.shift();
    }
    const patch = { offlineQueue: queue };
    if (statusMsg) {
      patch.lastStatus = { ok: false, message: statusMsg };
    }
    await chrome.storage.local.set(patch);
    return queue.length;
  });
}

function removeSupersededAndRecordRecent(payload, result) {
  return withStorageLock(async () => {
    const cfg = await getConfig();
    const key = conversationKey(payload);
    const rev = payloadRev(payload);
    const queue = Array.isArray(cfg.offlineQueue) ? cfg.offlineQueue : [];
    // Drop any older or equal queued snapshot for this exact conversation BEFORE any flush!
    const nextQueue = queue.filter((it) => it.key !== key || Number(it.rev || 0) > rev);

    const list = Array.isArray(cfg.recentSyncs) ? [...cfg.recentSyncs] : [];
    const id = result.id || payload.external_id || payload.title;
    const filtered = list.filter((it) => it.id !== id);
    filtered.unshift({
      id,
      source: payload.source,
      title: payload.title || "未命名对话",
      turns: Array.isArray(payload.turns) ? payload.turns.length : 0,
      syncedAt: Date.now(),
    });
    await chrome.storage.local.set({
      offlineQueue: nextQueue,
      recentSyncs: filtered.slice(0, MAX_RECENT),
      lastStatus: { ok: true, message: `最近同步: ${payload.title || "对话"}` },
    });
    return nextQueue.length;
  });
}

async function flushOfflineQueue(options = {}) {
  const manual = Boolean(options.manual);
  const cfg = await getConfig();
  if (!manual && !cfg.enabled) {
    return { flushed: 0, remaining: Array.isArray(cfg.offlineQueue) ? cfg.offlineQueue.length : 0, paused: true };
  }
  const port = normalizePort(cfg.port);
  const token = (cfg.token || "").trim();
  const snapshot = Array.isArray(cfg.offlineQueue) ? [...cfg.offlineQueue] : [];
  if (!token || snapshot.length === 0) {
    return { flushed: 0, remaining: snapshot.length };
  }

  let flushed = 0;
  let dropped = 0;
  const succeededKeys = new Map(); // key -> rev
  const invalidKeys = new Map();   // key -> rev (only drop exact/older invalid rev, NEVER a newer capture!)

  for (const item of snapshot) {
    if (!manual) {
      const liveCfg = await getConfig();
      if (!liveCfg.enabled) {
        break;
      }
    }
    try {
      const res = await postToMCore(port, token, item.payload);
      flushed++;
      succeededKeys.set(item.key, Number(item.rev || 0));
      await removeSupersededAndRecordRecent(item.payload, res);
    } catch (err) {
      if (err && err.status === 400) {
        // Permanently malformed payload: evict ONLY this rev (never a newer rev queued concurrently).
        invalidKeys.set(item.key, Number(item.rev || 0));
        dropped++;
        continue;
      }
      // Network error, 401, or 500 storage failure: keep in queue and stop retrying for now.
      break;
    }
  }

  const remainingCount = await withStorageLock(async () => {
    const latest = await getConfig();
    const cur = Array.isArray(latest.offlineQueue) ? latest.offlineQueue : [];
    const next = cur.filter((it) => {
      const itRev = Number(it.rev || 0);
      if (invalidKeys.has(it.key) && itRev <= invalidKeys.get(it.key)) return false;
      if (succeededKeys.has(it.key) && itRev <= succeededKeys.get(it.key)) return false;
      return true;
    });
    await chrome.storage.local.set({ offlineQueue: next });
    return next.length;
  });

  return { flushed, dropped, remaining: remainingCount };
}

async function handleSyncConversation(payload, forceManual) {
  const cfg = await getConfig();
  if (!cfg.enabled && !forceManual) {
    return { ok: false, status: "paused", skipped: true, message: "自动同步已暂停" };
  }
  const port = normalizePort(cfg.port);
  const token = (cfg.token || "").trim();
  if (!token) {
    const qLen = await enqueueOffline(payload, "未配置 Token，已暂存离线队列");
    return { ok: false, status: "queued", queued: qLen, message: `未配置 Token，已暂存离线队列（${qLen} 条）` };
  }
  try {
    const res = await postToMCore(port, token, payload);
    const remainingQueue = await removeSupersededAndRecordRecent(payload, res);
    if (cfg.enabled && remainingQueue > 0) {
      await flushOfflineQueue({ manual: false });
    }
    return { ok: true, status: "delivered", result: res, message: "已同步到 MCore 记忆库" };
  } catch (err) {
    if (err && err.status === 400) {
      return { ok: false, status: "failed", error: err.message, message: `同步被拒绝: ${err.message}` };
    }
    const qLen = await enqueueOffline(payload, `MCore 离线，已入队列: ${err.message}`);
    return { ok: false, status: "queued", queued: qLen, error: err.message, message: `MCore 未连接，已暂存离线队列（${qLen} 条）` };
  }
}

chrome.runtime.onStartup.addListener(() => {
  void flushOfflineQueue({ manual: false });
});

chrome.runtime.onMessage.addListener((msg, sender, sendResponse) => {
  if (!msg || !msg.type || !sender || sender.id !== chrome.runtime.id) {
    return false;
  }

  // Content scripts from allowed AI web domains may ONLY submit conversation captures bound to sender.tab.url.
  if (msg.type === "MCORE_SYNC_CONVERSATION" && msg.payload) {
    if (!isAllowedAITabSender(sender)) {
      sendResponse({ ok: false, status: "failed", message: "拒绝来自未授权页面的同步请求" });
      return true;
    }
    const boundPayload = { ...msg.payload, url: sender.tab.url };
    handleSyncConversation(boundPayload, Boolean(msg.forceManual)).then(sendResponse);
    return true;
  }

  // Privileged state / token / settings / flush actions are strictly restricted to the extension's own popup page.
  if (!isTrustedExtensionPageSender(sender)) {
    sendResponse({ ok: false, message: "未授权调用" });
    return true;
  }

  if (msg.type === "MCORE_GET_STATE") {
    getConfig().then(async (cfg) => {
      const ping = await pingMCore(normalizePort(cfg.port), (cfg.token || "").trim());
      sendResponse({
        enabled: cfg.enabled,
        port: normalizePort(cfg.port),
        hasToken: Boolean((cfg.token || "").trim()),
        tokenPreview: cfg.token ? `${cfg.token.slice(0, 8)}••••••••${cfg.token.slice(-6)}` : "",
        offlineCount: Array.isArray(cfg.offlineQueue) ? cfg.offlineQueue.length : 0,
        recentSyncs: Array.isArray(cfg.recentSyncs) ? cfg.recentSyncs : [],
        ping,
      });
    });
    return true;
  }

  if (msg.type === "MCORE_SAVE_SETTINGS") {
    const port = normalizePort(msg.port);
    const enabled = Boolean(msg.enabled);
    withStorageLock(async () => {
      const prev = await getConfig();
      const incomingTok = typeof msg.token === "string" ? msg.token.trim() : "";
      const token = incomingTok !== "" ? incomingTok : (prev.token || "").trim();
      await chrome.storage.local.set({ port, token, enabled });
      return { port, token, enabled };
    }).then(async ({ port: p, token: t, enabled: en }) => {
      const ping = await pingMCore(p, t);
      if (ping.ok && en) {
        await flushOfflineQueue({ manual: false });
      }
      sendResponse({ ok: true, ping });
    });
    return true;
  }

  if (msg.type === "MCORE_FLUSH_QUEUE") {
    flushOfflineQueue({ manual: true }).then(sendResponse);
    return true;
  }

  return false;
});
