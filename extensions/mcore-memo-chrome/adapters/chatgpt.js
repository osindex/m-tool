(() => {
  const bridge = window.MCoreMemoBridge;
  if (!bridge) return;

  bridge.registerAdapter({
    source: "web-chatgpt",
    extract() {
      const m = location.pathname.match(/\/c\/([a-zA-Z0-9-]+)/);
      const externalId = m ? m[1] : location.pathname;
      const nodes = document.querySelectorAll("[data-message-author-role]");
      const turns = [];
      nodes.forEach((node) => {
        const rawRole = (node.getAttribute("data-message-author-role") || "").toLowerCase();
        if (rawRole !== "user" && rawRole !== "assistant") return;
        const body = node.querySelector(".markdown, .whitespace-pre-wrap") || node;
        const text = bridge.extractFormattedText(body);
        if (text) {
          turns.push({ role: rawRole, text });
        }
      });
      const title = (document.title || "").replace(/\s*[-|]\s*ChatGPT\s*$/i, "").trim();
      return { externalId, title, turns };
    },
  });
})();
