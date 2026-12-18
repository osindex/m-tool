# MCore Memo — Chrome / Edge 网页 AI 对话本地同步扩展

无需编译、零云端上传，将 **ChatGPT / Claude / DeepSeek / Gemini** 网页对话实时同步到 MCore 桌面端「记忆库」。

## 3 步快速安装
1. 在 MCore 桌面端进入左侧 **「记忆库」** → 点击右上角 **「🌐 网页同步」** → 点击 **「开启本地同步」** 并 **「复制 Token」**。
2. 在 Chrome 或 Edge 地址栏打开 `chrome://extensions/`（或 `edge://extensions/`），打开右上角 **「开发者模式」**，点击 **「加载已解压的扩展程序」**，选择本目录（`extensions/mcore-memo-chrome`）。
3. 点击浏览器工具栏里的 **MCore Memo** 图标，粘贴配对 Token 并点击 **「保存并测试连接」** 即可。

## 安全与隐私设计
- **纯本地回环**：仅请求 `http://127.0.0.1:<port>/v1/memory/web-sync`，绝不向任何第三方服务器发送数据。
- **独立 256-bit 令牌 + Origin 隔离**：与 MCore CLI 互调令牌完全分离；服务端严格校验 `Origin` 必须为浏览器扩展协议，拒绝一切网页 CSRF 探测。
- **默认防 Prompt 注入**：同步进来的网页对话默认标记为 **「仅本地可见」**（可在 MCore 搜索和 AI 提炼），不会自动暴露给本地 Claude / Codex / AGY MCP，除非你在 MCore 中手动授权并绑定工作区。
