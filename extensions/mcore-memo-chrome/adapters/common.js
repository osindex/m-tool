(() => {
  const DEBOUNCE_MS = 2500;
  const MAX_TURNS = 80;
  const MAX_TURN_CHARS = 5000;

  function sliceCodePoints(str, max) {
    if (!str || max <= 0) return "";
    // Code-point-safe slicing avoids splitting UTF-16 emoji surrogate pairs.
    const cps = Array.from(str);
    return cps.length <= max ? str : cps.slice(0, max).join("");
  }

  function cleanText(raw) {
    if (!raw) return "";
    const normalized = String(raw)
      .replace(/\r\n/g, "\n")
      .replace(/\n{3,}/g, "\n\n")
      .trim();
    return sliceCodePoints(normalized, MAX_TURN_CHARS);
  }

  // Extracts readable text while preserving fenced code blocks for developer workflows.
  function extractFormattedText(rootEl) {
    if (!rootEl) return "";
    const clone = rootEl.cloneNode(true);
    clone.querySelectorAll("button, svg, style, script, nav, [aria-hidden='true']").forEach((el) => el.remove());
    clone.querySelectorAll("pre").forEach((pre) => {
      const code = pre.querySelector("code");
      const langClass = code ? Array.from(code.classList).find((c) => c.startsWith("language-")) : "";
      const lang = langClass ? langClass.replace("language-", "") : "";
      const content = (code ? code.textContent : pre.textContent) || "";
      const marker = document.createTextNode(`\n\`\`\`${lang}\n${content.trim()}\n\`\`\`\n`);
      pre.replaceWith(marker);
    });
    return cleanText(clone.innerText || clone.textContent || "");
  }

  function simpleHash(str) {
    let h = 2166136261;
    for (let i = 0; i < str.length; i++) {
      h ^= str.charCodeAt(i);
      h = Math.imul(h, 16777619);
    }
    return (h >>> 0).toString(16);
  }

  function sendToBackground(message) {
    return new Promise((resolve) => {
      chrome.runtime.sendMessage(message, (resp) => {
        if (chrome.runtime.lastError) {
          resolve({ ok: false, status: "failed", message: chrome.runtime.lastError.message || "扩展后台通信失败" });
          return;
        }
        resolve(resp || { ok: false, status: "failed", message: "后台无响应" });
      });
    });
  }

  function registerAdapter(adapter) {
    if (!adapter || typeof adapter.extract !== "function") return;
    let timer = null;
    let lastSig = "";
    let lastHref = location.href;

    async function runCapture(forceManual) {
      try {
        const res = adapter.extract();
        if (!res || !Array.isArray(res.turns) || res.turns.length === 0) {
          return { ok: false, status: "empty", reason: "当前页面未检测到对话内容" };
        }
        const turns = res.turns
          .map((t) => ({
            role: t.role === "assistant" ? "assistant" : "user",
            text: cleanText(t.text),
          }))
          .filter((t) => t.text.length > 0)
          .slice(-MAX_TURNS);
        if (turns.length === 0) {
          return { ok: false, status: "empty", reason: "当前页面对话内容为空" };
        }
        const nowMs = Date.now();
        const payload = {
          source: adapter.source || "web-other",
          external_id: String(res.externalId || "").trim(),
          title: sliceCodePoints(cleanText(res.title || document.title || ""), 140),
          url: location.href,
          turns,
          updated_at: Math.floor(nowMs / 1000),
          updated_at_ms: nowMs,
        };
        const sig = simpleHash(JSON.stringify([payload.external_id, payload.title, payload.turns]));
        if (!forceManual && sig === lastSig) {
          return { ok: true, status: "unchanged", skipped: true };
        }

        const ack = await sendToBackground({
          type: "MCORE_SYNC_CONVERSATION",
          payload,
          forceManual: Boolean(forceManual),
        });
        // Only mark this signature as synced once actually delivered or queued (NOT when paused/failed).
        if (ack && (ack.status === "delivered" || ack.status === "queued")) {
          lastSig = sig;
        }
        return {
          ok: Boolean(ack && ack.ok),
          status: (ack && ack.status) || "failed",
          count: turns.length,
          title: payload.title,
          message: (ack && ack.message) || "",
          reason: (ack && ack.message) || "",
        };
      } catch (err) {
        return { ok: false, status: "failed", reason: String(err) };
      }
    }

    function scheduleCapture() {
      if (timer) clearTimeout(timer);
      timer = setTimeout(() => {
        timer = null;
        void runCapture(false);
      }, DEBOUNCE_MS);
    }

    const observer = new MutationObserver(() => {
      if (location.href !== lastHref) {
        lastHref = location.href;
        lastSig = "";
      }
      scheduleCapture();
    });
    if (document.body) {
      observer.observe(document.body, { childList: true, subtree: true, characterData: true });
    }
    setTimeout(() => { void runCapture(false); }, 3000);

    chrome.runtime.onMessage.addListener((msg, _sender, sendResponse) => {
      if (msg && msg.type === "MCORE_FORCE_CAPTURE") {
        runCapture(true).then(sendResponse);
        return true;
      }
      return false;
    });
  }

  window.MCoreMemoBridge = {
    cleanText,
    sliceCodePoints,
    extractFormattedText,
    registerAdapter,
  };
})();
