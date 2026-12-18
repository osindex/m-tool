# Privacy Policy

**MCore** is a local-first, no-login open-source desktop developer workbench (`https://github.com/osindex/m-tool`).

## Data Collection & Telemetry

- **No Telemetry or Analytics**: MCore does **not** collect, transmit, or sell any usage telemetry, crash analytics, keystrokes, terminal content, code files, notes, or personal data to the maintainers or any third-party analytics service.
- **Local-Only Storage**: Configuration (`data/config.json`), quick notes (`data/notes/`), CLI mesh task logs (`data/mesh/`), unified memory cards & indexed local CLI transcripts (`data/memory/`), and remembered terminal presets are stored strictly on your local disk under the MCore data directory.
- **Unified Local Memory & Optional Browser Sync**: MCore indexes local AI CLI transcripts (`~/.claude`, `~/.codex`, `~/.gemini/antigravity-cli`) and MCore chats/notes purely on-device for fast workspace-isolated search and MCP recall. The optional **MCore Memo** Chrome/Edge extension communicates strictly over `http://127.0.0.1` using a dedicated 256-bit pairing token, never sends data to any remote server, and marks captured web conversations as local-only (`mcp_visible: false`) by default so untrusted web content is never exposed to local CLIs unless explicitly authorized by the user.

## Network Connections

MCore only initiates outbound network requests for features explicitly configured or triggered by the user:

1. **Update Checks**: Checking GitHub Releases (`api.github.com/repos/osindex/m-tool/releases/latest` or a user-configured update URL) to detect new versions and download SHA-256 verified release archives when requested.
2. **User-Configured Proxy & AI Endpoints**: Connecting to proxy servers or OpenAI-compatible LLM API endpoints explicitly entered by the user.
3. **Local LAN Share**: Optional local-network (LAN) peer discovery and direct device-to-device file transfer/chat within the user's private local network.
4. **Code Signing Workflow**: The SignPath.io code-signing integration runs strictly inside GitHub Actions CI on public open-source build outputs and never accesses user devices or user data.

## Contact

For security or privacy inquiries, please open an issue at [https://github.com/osindex/m-tool/issues](https://github.com/osindex/m-tool/issues).
