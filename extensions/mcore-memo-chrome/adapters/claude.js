(() => {
  const bridge = window.MCoreMemoBridge;
  if (!bridge) return;

  bridge.registerAdapter({
    source: "web-claude",
    extract() {
      const m = location.pathname.match(/\/chat\/([a-zA-Z0-9-]+)/);
      const externalId = m ? m[1] : location.pathname;
      const turns = [];
      const candidates = document.querySelectorAll(
        '[data-testid="user-message"], [data-testid="assistant-message"], .font-claude-message, .font-claude-response'
      );
      candidates.forEach((el) => {
        const isUser = el.matches('[data-testid="user-message"]');
        const text = bridge.extractFormattedText(el);
        if (!text) return;
        const role = isUser ? "user" : "assistant";
        if (turns.length > 0 && turns[turns.length - 1].role === role && turns[turns.length - 1].text === text) {
          return;
        }
        turns.push({ role, text });
      });
      const title = (document.title || "").replace(/\s*[-|]\s*Claude\s*$/i, "").trim();
      return { externalId, title, turns };
    },
  });
})();
