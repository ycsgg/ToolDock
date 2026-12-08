# ToolDock

面向任意 Agent Harness（开源或闭源黑盒）的**纯 Go 组合式 Docker 工具层组装引擎与运行时总线**。

ToolDock **不内置具体工具**，只负责两件事：
1. **声明式 DAG 组装（`tooldock`）**：读取配置文件（`tooldock.yaml`），按 DAG 拓扑解析只读 OCI 镜像层（`layers`）与执行容器（`pods`），生成 `docker-compose.generated.yml`、各 Pod 运行配置以及面向 LLM 网关的工具目录（`catalog.json`）。
2. **零侵入透明调用总线（`toolbus`）**：通过极简静态 Go 镜像 `tooldock/toolbus`（`tool-agent` + `tool-shim` / `toolrun`），以 Docker 28+ `type: image` 只读卷方式注入任意未修改的上游镜像，让只具备基础 Shell 能力的黑盒 Harness 透明调用跨容器、跨架构、有状态或独立权限的工具。

## 核心特性

- **零侵入 Harness**：黑盒容器只需挂载共享卷（`/workspace`、`/run/toolbus`、`/opt/tool-shims/bin:ro`）并把 `/opt/tool-shims/bin` 加入 `PATH`，无需 MCP 或任何插件 SDK。
- **零侵入 Tool Image**：任何标准镜像（`alpine`、`debian`、业务工具镜像）无需修改 Dockerfile 即可作为 Pod 接入，由 ToolDock 通过只读镜像卷注入静态 `tool-agent`。
- **Docker 28+ 原生 DAG 层共享**：利用 OCI Image Volume（`type: image, read_only: true`）实现菱形 DAG 依赖共享与拓扑顺序环境变量合并（`set` / `prepend` / `append`）。
- **高性能跨容器执行**：基于 Unix Domain Socket + `SCM_RIGHTS` 零拷贝 fd 传递（管道/重定向）与远程 PTY 代理（交互式终端、信号、`SIGWINCH`），支持跨 Pod 互调与 `TOOLBUS_CHAIN` 防环。
- **热插拔与网关发现**：Pod 启动/停止时自动维护 `/run/toolbus/registry/<pod>.json`、`/opt/tool-shims/bin` 软链与实时 `/run/toolbus/catalog.json`，供外部 LLM 网关动态注入工具提示词。

## 环境要求

- Docker Engine `>= 28.0`（启用 `io.containerd.snapshotter.v1`）
- Docker Compose `>= 2.32`（支持 `volumes: type: image`）
- 宿主机无需安装 Go（全部二进制通过 Docker 多阶段构建产出）

## 目录结构

```text
ToolDock/
  cmd/
    tooldock/           # 组装器 CLI（validate / graph / render）
    tool-agent/         # 注入 Pod 的运行代理（Daemon 托管 / 注册 / UDS 执行器）
    tool-shim/          # 透明 CLI Shim 与 toolrun 入口（静态编译，零 libc 依赖）
  internal/
    spec/               # tooldock.yaml 模型、校验、DAG 拓扑排序与环境变量合并
    render/             # Compose / Pod 配置 / Gateway Catalog 渲染器
    protocol/           # ToolBus 通信协议与注册表数据结构
    toolbus/            # Unix Socket + SCM_RIGHTS / PTY / flock 工具库
  docs/architecture.md  # 通用分层架构与运行时契约
  spec/                 # 配置规范与声明样例
  examples/poc/         # 零业务工具依赖的端到端能力验证 PoC
  Dockerfile            # 构建 tooldock/toolbus 镜像与本机 tooldock CLI
```

## 快速体验 PoC

```bash
# 1. 构建 ToolBus 镜像与本机 tooldock CLI
make build

# 2. 运行端到端 PoC（构建极简 DAG Layer -> 渲染 Compose -> 拉起 Pod 与黑盒 Harness -> 全自动验收）
make poc
```
