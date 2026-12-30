# MCore 公共仓库插件开发与发布指南

MCore 插件系统完全开源、免登录，任何个人或团队都可以直接把插件清单（`market-catalog.json`）与动态插件包（`.zip`）托管在公开的 GitHub / Gitee / GitLab / GitHub Pages / 静态 HTTPS 仓库中，用户无需重新编译 MCore 客户端即可一键订阅、校验并安装。

## 1. 支持的插件类型

| `runtime` | 适用场景 | 安装方式 |
| --- | --- | --- |
| `bundle` | 完整 Web UI 工作台 + 可选本地跨平台 Go Sidecar | 从公共仓库 HTTPS 下载 ZIP（强制 SHA-256 校验与 Zip-Slip/符号链接防线），或本地「导入本地 ZIP」 |
| `skill` | 声明式 AI 提示词 / 工程规范 | 一键启用后自动注入 MCore「对话」系统提示词 |
| `native-port` | MCore 内置轻量化原生面板（如 Git 工作台、工作区审计） | 零下载，随客户端原生渲染 |
| `ui-schema` | 外部 CLI 输出声明式 JSON 面板协议 | 按需渲染原生指标卡/表格/动作按钮 |

## 2. 将插件发布到任意公共 GitHub 仓库

1. 准备插件目录（可参考 `plugins-examples/hello-workbench/`）：
   ```text
   my-plugin/
   ├── plugin-bundle.json
   └── web/
       └── index.html
   ```
2. 使用打包脚本生成 `.zip` 与 SHA-256 清单片段：
   ```powershell
   pwsh -File scripts/pack-plugin.ps1 `
     -PluginDir plugins-examples/hello-workbench `
     -ReleaseBaseURL "https://github.com/<你的用户名>/<你的插件仓库>/releases/download/v1.0.0"
   ```
3. 将生成的 `.zip` 上传到 GitHub Release，把脚本输出的 JSON 片段加入仓库根目录的 `market-catalog.json` 并推送到 `main`。
4. 在 MCore 左侧进入 **「插件市场」** → 在「公共插件仓库源」填入：
   - 简写：`你的用户名/你的插件仓库`（或 `你的用户名/你的插件仓库@main`）
   - 多仓库订阅：用逗号分隔，例如 `osindex/m-tool, yourname/mcore-plugins`
   - 任意静态 HTTPS：`https://example.com/market-catalog.json`
   点击 **「保存并同步」** 即可发现并一键安装。

## 3. 动态插件沙箱与宿主机桥接 API

动态插件运行在随机端口的 `127.0.0.1` 本地网关上，静态资源通过 Go `os.Root` 内核级隔离（防符号链接逃逸），入口通过 URL Fragment `#mcore_token=<token>` 传递单实例令牌（零 Cookie、零 URL Query Token），所有特权请求必须携带 `X-MCORE-Plugin-Token` 请求头并通过同源 `Origin` 校验，内置以下宿主机桥接接口（不会向插件暴露原始 API Key）：

- `GET /host/info`：获取当前工作区路径、插件隔离数据目录、主题模式、默认模型与 AI 可用状态。
- `GET / PUT / DELETE /host/kv/<key>`：读写插件独立持久化 KV 存储（`<HomeDir>/app-plugins/packages/<id>/data/kv.json`，客户端原地升级时完整保留）。
- `POST /host/dialog/open`：调用系统原生文件选择器。
- `POST /host/shell/open`：在文件管理器中打开路径（严格限制在插件数据目录或当前工作区目录内，禁止打开可执行/脚本后缀并校验证实路径，越界返回 `403`）。
- `POST /host/ai/chat/completions`：通过宿主机代理调用已配置的大模型接口（不暴露 `APIKey`）。
- `/api/*`：当 `plugin-bundle.json` 声明 `sidecar` 二进制时，Sidecar 仅继承白名单环境变量（不透传宿主机密钥），通过私有 `stdout` 管道完成临时 TLS 1.3 证书钉扎 + HMAC 握手（`mcore-sidecar-ready:<addr>:<cert_sha256>`）与无密钥 `/healthz` 质询校验后提供反代。

## 4. 目录隔离说明

- 代理协议插件（如 Mihomo）：仍位于 `<HomeDir>/plugins/`，完全不受影响。
- 应用扩展插件（插件市场）：独立存放于 `<HomeDir>/app-plugins/`，便携版升级自动保留。
