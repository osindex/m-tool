(() => {
  const bridge = window.MCoreMemoBridge;
  if (!bridge) return;

  bridge.registerAdapter({
    source: "web-gemini",
    extract() {
      const m = location.pathname.match(/\/app\/([a-zA-Z0-9_-]+)/);
      const externalId = m ? m[1] : location.pathname;
      const turns = [];
      const blocks = document.querySelectorAll("user-query, model-response");
      blocks.forEach((el) => {
        const role = el.tagName.toLowerCase() === "user-query" ? "user" : "assistant";
        const content = el.querySelector(".query-text, .markdown, message-content") || el;
        const text = bridge.extractFormattedText(content);
        if (text) {
          turns.push({ role, text });
        }
      });
      const title = (document.title || "").replace(/\s*[-|]\s*Gemini\s*$/i, "").trim();
      return { externalId, title, turns };
    },
  });
})();
