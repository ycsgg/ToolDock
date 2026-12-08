# ToolDock 架构设计（Docker 28+）

## 1. 职责边界

ToolDock 是一个**与具体工具无关的组合引擎与运行时总线**：

- **ToolDock 负责**：声明式 DAG 依赖解析、容器编排生成、零侵入运行时注入、跨容器透明命令调用、Daemon 守护进程托管、安全隔离边界与实时工具目录暴露。
- **ToolDock 不负责**：内置任何特定语言/领域的具体工具（Python、JDK、CTF 工具链等）。具体工具一律由外部通过「**配置文件 + OCI 镜像**」提供。

## 2. 三组件模型（Layer + Pod + ToolBus）

```text
[ Blackbox Harness Container ]  (任意开源/闭源镜像，零代码修改)
  PATH=/opt/tool-shims/bin:$PATH
  mounts: /workspace (rw), /run/toolbus (rw), /opt/tool-shims/bin (ro)
     │
     │  直接运行 `<exported-cmd> ...` 或 `toolrun <pod> <cmd...>`
     ▼
  tool-shim (纯 Go 静态二进制，无 libc 依赖)
     │  读 /run/toolbus/registry/*.json 路由
     │  Unix Socket: /run/toolbus/<pod>.sock
     │  JSON 控制帧 + SCM_RIGHTS fd 透传（管道零拷贝 / PTY master 代理）
     ▼
[ Execution Pod (任意未修改上游镜像) ]
  init: true (PID 1 tini 负责僵尸进程回收)
  entrypoint: /opt/tooldock/arch/<pod-arch>/tool-agent
  mounts:
    - type: image, source: tooldock/toolbus, target: /opt/tooldock, ro
    - type: image, source: <layer-1>, target: <mount_target>, ro  (按 DAG 自动展开)
    - type: image, source: <layer-2>, target: <mount_target>, ro
    - /workspace (rw, 与 Harness 绝对路径一致)
    - /run/toolbus (rw)
    - /opt/tool-shims/bin (rw, 仅 tool-agent 在锁保护下同步软链)
```

### 2.1 Layer（只读依赖节点，构成 DAG）

取代耦合具体语言的“Runtime / Package”划分，所有可复用的只读镜像层统一抽象为 `layers`：

- 本质是一个只读 OCI 镜像（通过 Docker 28+ `type: image, read_only: true` 挂载）。
- 通过 `requires: [layerA, layerB]` 形成有向无环图（DAG），天然支持**菱形共享**（多个 Pod 共享同一基础层，磁盘与内核 Page Cache 只存一份）。
- 通过通用的环境变量操作符（`set` / `prepend` / `append` + 自定义分隔符 `:`）声明对 `PATH`、`PYTHONPATH`、`LD_LIBRARY_PATH`、`JAVA_HOME` 等的影响，组装器按拓扑顺序合并（上游基础层先应用，下游特化层与 Pod 层覆盖或前置）。

### 2.2 Pod（执行容器，按隔离边界划分）

Pod 对应实际运行的容器边界（按**架构 `arm64`/`amd64`、Linux Capabilities、共享内存、ABI 冲突、常驻状态**划分）：

- 可直接引用**未修改的上游基础镜像**（如 `alpine`、`debian` 或团队自有工具镜像）。
- 声明 `requires` 引用任意数量的 `layers`（组装器自动展开传递闭包、检测环路与挂载路径冲突）。
- 支持可选 `daemons`（由 `tool-agent` 托管生命周期与就绪检查的有状态后台进程）。
- 声明 `exports`（对外暴露的透明命令名、目标二进制、前置参数、附加环境变量及给 LLM 网关的描述）。

### 2.3 ToolBus（零侵入运行时总线）

由纯 Go（`CGO_ENABLED=0`）静态编译，打成一个仅含 `linux/arm64` 与 `linux/amd64` 二进制的极小镜像 `tooldock/toolbus`：

- **`tool-agent`**：
  - 自动在 Pod 内托管 `daemons` 并在退出时优雅终止。
  - 启动时在 `/run/toolbus/.lock`（`flock`）保护下写入 `/run/toolbus/registry/<pod>.json`、刷新 `/opt/tool-shims/bin` 软链并聚合实时 `/run/toolbus/catalog.json`；收到 `SIGTERM` 时自动摘除自己。
  - 若 Pod 架构与 Harness 架构不同，自动在 Pod 本地生成匹配本 Pod 架构的 Shim 目录并前置到 `PATH`，保证跨架构 Pod 之间也能通过 ToolBus 互相调用。
  - 监听 `/run/toolbus/<pod>.sock` 执行命令。
- **`tool-shim` / `toolrun`**：
  - 通过 `argv[0]` 自动识别透明命令；通过 `toolrun <pod> <cmd...>` 支持显式路由与同名冲突兜底；提供 `toolrun --list` 与 `toolrun --catalog` 查询实时可用工具。
  - **非交互模式**：通过 `SCM_RIGHTS` 直接把 Harness 侧的 `stdin`/`stdout`/`stderr` fd 传给目标 Pod 进程，实现零用户态拷贝与原生管道串联。
  - **交互式 TTY 模式**：目标 Pod 分配真实 PTY 并通过 `SCM_RIGHTS` 回传 PTY master fd，`tool-shim` 接管原始终端模式并通过 JSON 控制信道透传 `SIGWINCH` 与 `SIGINT`/`SIGTERM`。

## 3. 安全与可靠性契约

1. **绝不暴露 Docker Socket**：Harness 与所有 Tool Pod 均不挂载 `/var/run/docker.sock`。
2. **环境变量白名单透传**：`tool-shim` 默认只透传安全运行变量（`TERM`、`LANG`、`LC_*`、`TZ`、`HTTP(S)_PROXY`、`NO_PROXY`、`TMPDIR`、`TOOLBUS_*` 等 + 配置显式允许项），防止 Harness 里的密钥泄露到工具容器。
3. **路径与权限对齐**：Harness 与全部 Pod 挂载相同的 `workspace.mount_path`（默认 `/workspace`），确保 `cwd` 与相对/绝对路径直接互通。
4. **跨 Pod 互调防环**：每次跨容器调用在 `TOOLBUS_CHAIN` 中追加当前 Pod 名；检测到环路或超过 `max_hops`（默认 `8`）立即以退出码 `125` 报错终止。
5. **命名冲突策略**：在 `tooldock render` 静态校验阶段与运行时注册阶段均检查导出命令冲突（支持 `conflict_policy: error | first`，默认 `error` 快速失败，并禁止覆盖关键基础命令）。
