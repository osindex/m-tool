# MCore

基于 [MyGo](https://mygo.run/zh)（纯 Go 原生 GPU UI）打造的免登录、开箱即用本地代理与全能开发者桌面工作台。

## 核心模块

1. **代理工作台（标准协议 + 插件扩展）**：
   - 内置纯 Go 标准开放协议引擎，原生支持 **VLESS（`vless://` TCP / TLS / WS）**、**Shadowsocks（SIP002 / Legacy AEAD & CFB）**、**SOCKS5（RFC 1928）**、**HTTP / HTTPS CONNECT**，可直接拖入 `.txt` / `.uri`（含 Base64 订阅）、标准 `.json` 或 Clash `.yaml` 文件一键启动。
   - 支持 **直连模式 / PAC 智能分流 / 全局系统代理 / 仅本地端口** 实时热切换；支持端口冲突自动避让与页面内动态修改 IP/端口。
   - 开放 **外部代理插件机制（`plugins/*/plugin.json`）**，可将私有/自定义协议核心作为独立二进制插件放入 `plugins/` 目录自动发现和热挂载，核心仓库保持纯粹开放。
2. **多标签嵌入式终端 & AI 工具链**：支持多工作区并行开多个独立终端标签页，各终端独立切换「直连环境 / 代理模式」（原地注入环境变量，不退出当前会话）；内置 `codex` / `agy` / `claude` / `ego-lite (ego-browser)` 状态检测、代理加速一键安装配置、**最高权限（免确认）快捷启动开关**与一键启动。
3. **局域网传输与聊天**：零配置局域网自动发现 + 手动 IP:端口直连，支持自定义本机局域网昵称与给对方设备备注名称，支持群聊/1v1 私聊、拖拽文件高速互传（SHA-256 校验）以及免装客户端的浏览器下载链接。
4. **开发工具与镜像加速**：一键检测 `Git` / `Node.js` / `pnpm` / `Go` / `Python` / `Scoop` / `Homebrew` 安装与 PATH 状态，支持一键修复写入用户 PATH、一键安装，以及 npm/Go/pip/Homebrew 国内镜像加速与 Git 仅加速 GitHub 代理。
5. **图片编辑**：文生图与拖拽多图层改图（SHA-256 自动去重、灵活尺寸与轮播安全区）、提示词对话助手、本地历史画廊。
6. **代码编辑**：工作区文件树、原生语法高亮编辑器（`Ctrl+S` 保存、拖拽打开）与实时 Diff 对比。
7. **大模型设置与一键更新**：免登录直配任意 OpenAI 兼容网关（支持走 MCore 本地代理），内置基于 GitHub Releases (`osindex/m-tool`) 的一键检查更新、SHA-256 校验与原地热升级（自动保留 `data/`、`proxies/` 与 `plugins/`）。

## 外部代理协议插件规范 (`plugins/<id>/plugin.json`)

将自定义协议插件目录放入 `<程序目录>/plugins/` 或 `<数据目录>/plugins/`，点击代理页「刷新」即可自动加载：

```json
{
  "id": "my-proto",
  "name": "My Protocol Plugin",
  "version": "1.0.0",
  "description": "Custom proxy protocol engine",
  "binary": "mcore-plugin-myproto.exe",
  "binary_darwin": "mcore-plugin-myproto",
  "binary_linux": "mcore-plugin-myproto",
  "extensions": [".txt", ".tsv", ".json"]
}
```

插件可执行文件需实现 3 个子命令：

- `parse --file <path>`：向 stdout 输出 JSON `{"preferred":"可选默认节点名","nodes":[{"name":"节点名","region":"地区","isp":"线路","protocol":"协议标签","host":"1.2.3.4","port":443,"method":"加密方式"}]}`
- `start --file <path> --node <name> --socks <addr> --http <addr> [--remote-dns <dns>]`：监听本地 SOCKS5/HTTP 端口，就绪后向 stdout 打印一行 `READY`；MCore 停止或切换节点时会终止该进程。
- `probe --file <path> --node <name> [--url <url>]`：向 stdout 输出 JSON `{"ok":true,"millis":128,"status":204,"error":""}`

## 开发与构建

需要 Go 1.27+：

```powershell
# 运行 UI 静态检查与全部单元测试
go tool mygo vet .
go test -v -count=1 ./...

# 开发模式启动
go tool mygo dev

# 构建 Windows 绿色版
go tool mygo build -platform windows/amd64 -skip-installer
```

## 自动发版与一键更新

推送 `v*` 标签即可触发 `.github/workflows/release.yml` 自动构建 Windows 绿色便携版 ZIP 与 macOS Universal 包并发布到 GitHub Releases，客户端点击「检查更新 → 一键下载并重启升级」即可自动完成升级：

```bash
git tag v0.1.0
git push origin v0.1.0
```

## 安全、代码签名与隐私（Code Signing & Privacy）

- **开源协议**：本项目基于 [MIT License](./LICENSE) 开源。
- **Windows 代码签名**：官方 Windows 发布版本由 [SignPath.io](https://signpath.io) 提供免费开源代码签名，证书由 [SignPath Foundation](https://signpath.org) 签发。签名范围、构建溯源与审批流程详见 [CODE_SIGNING_POLICY.md](./CODE_SIGNING_POLICY.md)，SignPath 工件配置模板见 [docs/signpath-artifact-config.xml](./docs/signpath-artifact-config.xml)。
- **隐私政策**：MCore 无登录、无任何遥测与埋点，所有数据仅保存在本地，详见 [PRIVACY.md](./PRIVACY.md)。
