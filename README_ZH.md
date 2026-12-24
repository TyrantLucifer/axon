<div align="center">

# ⚡ Axon

### 24/7 个人 Super Agent 控制面

**将 Claude Code、Codex、Pi、Gemini CLI、Antigravity CLI 与 DeepSeek Harness 统一收敛到同一个事件驱动 Go 微内核 —— 跨 Web 控制台、终端 TUI 与飞书/Lark 无缝编排。**

[![License](https://img.shields.io/badge/License-Apache_2.0-22d3ee.svg?style=flat-square)](LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.23+-00ADD8?style=flat-square&logo=go&logoColor=white)](go.mod)
[![npm](https://img.shields.io/badge/npm-@tyrantlucifer/axon--cli-CB3837?style=flat-square&logo=npm&logoColor=white)](npm/package.json)
[![Showcase](https://img.shields.io/badge/产品主页-GitHub_Pages-818cf8?style=flat-square&logo=github)](https://tyrantlucifer.github.io/axon/)

**[🌐 交互式产品主页](https://tyrantlucifer.github.io/axon/)** · **[🇺🇸 English README](README.md)** · **[📦 一键部署指南](docs/install.md)** · **[🏗️ 架构设计 RFC](docs/architecture_rfc.md)**

</div>

---

## 为什么做 Axon？

如今开发者同时在多个终端、云端开发机和手机上使用 **Claude Code**、**OpenAI Codex**、**Pi**、**Gemini CLI**、**Antigravity CLI** 与 **DeepSeek Harness**。会话散落在不同机器与目录里，合上电脑进程就断，换一个模型又得重新喂上下文。

**Axon**（`axond` + `axon`）是一个**单二进制、内置 React Web UI、可 24/7 常驻云端或本机的个人 Super Agent 控制面**：

- **多端无缝接管**：手机飞书 / Web 控制台发起任务，随时在终端 `axon attach` 接管同一个 `CanonicalSession`，零上下文丢失。
- **跨引擎 `/switch` 与历史认领**：会话中途一键切换 `Claude Code` ↔ `Codex` ↔ `Gemini CLI` ↔ `Antigravity CLI` ↔ `DeepSeek Harness` ↔ `Pi` 并携带结构化交接上下文；自动发现并认领本机存量 CLI 历史会话。
- **Super Agent 中央主脑与并行子智能体**：支持 `@review`、`@arch`、`@triage`、`@doc`、`@rsi` 等专家预设并行派活，结果自动汇总回主时间线。
- **OneMemory 共享 MCP 记忆库**：内置 `/mcp` 服务，向所有 Agent 暴露按 `corp` / `general` 分区隔离的长期 Markdown 记忆、跨会话检索与 Skills。
- **多节点 Yamux 算力网格**：一行 `axon node join` 把 MacBook、云端开发机、GPU 机器接入同一控制面，支持跨节点 PTY 终端与远程派活。
- **务实合规路由**：默认 `warn` 风险提示 + 可选 `strict` 严格隔离，保护企业代码与个人订阅互不越界。
- **零中断自升级**：会话排空（Drain）→ 金丝雀健康探针 → 原子切版 → 异常自动回滚。

---

## 60 秒快速开始

### 方式一：零依赖一键安装（macOS & Linux）

无需预先安装 Go 或 Node.js，自动拉取预编译 `axon` + `axond`（已内置完整 Web UI）、生成配置、启动守护进程并扫描已安装的 Coding Agent：

```bash
curl -fsSL https://raw.githubusercontent.com/TyrantLucifer/axon/main/scripts/install.sh | bash
```

### 方式二：通过 npm 安装 (`@tyrantlucifer/axon-cli`)

```bash
npm install -g @tyrantlucifer/axon-cli
axond &
axon status
```

### 方式三：Docker 容器部署

```bash
docker build -f deploy/docker/Dockerfile -t axon:latest .
docker run -d --name axon -p 7788:7788 -v axon-data:/home/axon/.axon axon:latest
```

### 方式四：源码编译

```bash
git clone https://github.com/TyrantLucifer/axon.git
cd axon
make build-all
./bin/axond --listen 127.0.0.1:7788
```

打开浏览器访问 **`http://127.0.0.1:7788`**，或在终端开启你的第一个会话：

```bash
axon engines list
axon new --title "重构鉴权中间件"
axon attach
```

---

## 支持的 Coding Agent 引擎

Axon **始终直接调用官方未修改 CLI 二进制**，绝不提取、复制或代理任何个人订阅 OAuth Token。

| 引擎 | 官方 CLI / 包名 | 协议 | 会话恢复 | MCP | 原生逃生舱 | 24/7 后台任务 |
| :--- | :--- | :--- | :---: | :---: | :---: | :---: |
| **Claude Code** | `claude` (`@anthropic-ai/claude-code`) | `stream-json` | ✅ | ✅ | ✅ | API Key 模式 |
| **Codex** | `codex` (`@openai/codex`) | `app-server` / JSONL | ✅ | ✅ | ✅ | API Key 模式 |
| **Pi** | `pi` (`@earendil-works/pi-coding-agent`) | 持久 RPC / JSON | ✅ | ✅ | ✅ | ✅ |
| **Gemini CLI** | `gemini` (`@google/gemini-cli`) | `stream-json` / ACP | ✅ | ✅ | ✅ | API Key 模式 |
| **Antigravity CLI** | `agy` | ACP / `stream-json` + 原生额度探测 | ✅ | ✅ | ✅ | API Key 模式 |
| **DeepSeek Harness** | `dsh` (`@deepseek-ai/dsh`) | Headless JSON + 子智能体桥接 | ✅ | ✅ | ✅ | ✅ |

---

## 架构设计

Axon 严格执行**三向解耦**（交互端 Surface ↔ 纯领域核心 `CanonicalSession` ↔ 执行引擎 Worker），并由 `scripts/arch_check.sh` 机械守卫 **A1–A6 架构红线**：

```mermaid
flowchart LR
  subgraph Surfaces["多端交互入口 (A2)"]
    Web["Web 控制台\n(React + Vite 内嵌)"]
    CLI["终端 CLI / TUI\n(axon attach / native)"]
    Feishu["飞书 / Lark 机器人\n(官方 OpenAPI WS)"]
  end

  subgraph Kernel["Axon 控制面微内核 (axond)"]
    Core["CanonicalSession & EventBus\n(internal/core 纯标准库 · A1)"]
    Store["SQLite WAL + 只追加 JSONL"]
    Router["合规与主脑路由 (A3)"]
    MCP["OneMemory 记忆库 & /mcp"]
    Mesh["NodeMesh 多节点网格 (A5)"]
  end

  subgraph Workers["官方原版 Agent CLIs (A4)"]
    Claude["Claude Code"]
    Codex["Codex"]
    Pi["Pi"]
    Gemini["Gemini CLI"]
    Agy["Antigravity CLI"]
    DeepSeek["DeepSeek Harness"]
  end

  Surfaces <--> Core
  Core <--> Store
  Core <--> Router
  Core <--> MCP
  Core <--> Mesh
  Core <--> Workers
  MCP -.->|标准 MCP 协议| Workers
```

---

## 30 秒接入飞书 / Lark 官方机器人（可选）

内置飞书开放平台官方 **OAuth 2.0 Device Flow 扫码一键建应用**，无需手动去开放平台折腾权限与回调：

```bash
axon feishu setup --qr --send-test
```

手机飞书/Lark 扫码确认后，Axon 自动持久化凭证（`0600`）、热启动官方 WebSocket 长连接并发送欢迎卡片。完整指令说明见 [docs/feishu_command_guide.md](docs/feishu_command_guide.md)。

---

## 开发与全量验证

```bash
# 探测本机 Go / Node / Agent CLI 环境
make spike

# 运行全量验证门禁（架构守卫 A1-A6 + 开源脱敏检查 + go vet + race 单测 + Web 构建与测试 + npm 测试）
make verify
```

详见 [CONTRIBUTING.md](CONTRIBUTING.md) 与 [AGENTS.md](AGENTS.md)。

---

## 开源协议

本项目基于 [Apache License 2.0](LICENSE) 协议开源。
