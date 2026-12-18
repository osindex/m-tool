(() => {
  const bridge = window.MCoreMemoBridge;
  if (!bridge) return;

  bridge.registerAdapter({
    source: "web-deepseek",
    extract() {
      const m = location.pathname.match(/\/s\/([a-zA-Z0-9-]+)/);
      const externalId = m ? m[1] : location.pathname;
      const turns = [];
      const blocks = document.querySelectorAll(".ds-message, [data-message-id], .ds-markdown");
      blocks.forEach((el) => {
        if (el.classList.contains("ds-markdown") && el.closest(".ds-message")) return;
        const isAssistant = el.classList.contains("ds-markdown") || Boolean(el.querySelector(".ds-markdown"));
        const text = bridge.extractFormattedText(el);
        if (!text) return;
        const role = isAssistant ? "assistant" : "user";
        if (turns.length > 0 && turns[turns.length - 1].text === text) return;
        turns.push({ role, text });
      });
      const title = (document.title || "").replace(/\s*[-|]\s*DeepSeek.*$/i, "").trim();
      return { externalId, title, turns };
    },
  });
})();
