# `tooldock.yaml` 配置规范（v1）

```yaml
version: 1
project: my-stack                # 可选，用于命名 Compose 项目与共享卷前缀

workspace:
  host_path: ./workspace         # 可选，绑定宿主机目录；省略则使用命名卷
  mount_path: /workspace         # Harness 与全部 Pod 保持一致的绝对路径
  uid: 1000                      # 可选，Pod 内执行子命令时对齐的 UID（防写出 root 属主文件）
  gid: 1000                      # 可选，Pod 内执行子命令时对齐的 GID

toolbus:
  image: tooldock/toolbus:local  # ToolDock 总线镜像（含多架构 tool-agent / tool-shim / tool-broker）
  socket_dir: /run/toolbus       # 共享总线卷挂载点（Harness 侧只读 :ro）
  shim_dir: /opt/tool-shims/bin  # 共享 Shim 卷挂载点
  harness_arch: auto             # 可选，默认 auto（自动检测 DOCKER_DEFAULT_PLATFORM / Docker Daemon / 宿主机架构；也可显式指定 linux/amd64 或 linux/arm64）
  conflict_policy: error         # error（默认）| first
  max_hops: 8                    # 跨 Pod 互调最大跳数
  exec_timeout_sec: 0            # 可选，全局单次命令超时秒数（0 为不限；超时返回 124）
  forward_env:                   # 额外允许从 Harness 透传到 Pod 的环境变量名或前缀（*）
    - MY_CUSTOM_*
  broker:                        # 可选，启用 tooldock-broker Sidecar（自助挂载 / 透明冷启动 / 多实例共享）
    enabled: true
    lazy: false                  # 默认关闭；设为 true 对非 autostart Pod 开启透明冷启动
    max_active_pods: 10          # 同时运行 Pod 上限（0 为不限）
    idle_timeout_sec: 600        # 动态 Pod 空闲回收秒数（0 为不回收）
    mount_timeout_sec: 30        # 单 Pod 启动就绪超时秒数

# 只读 OCI 镜像层（DAG 节点）
layers:
  <layer-id>:
    image: <oci-image-ref>       # 必填
    mount_target: /opt/layers/x  # 必填，容器内绝对路径，同一 Pod 闭包内不可冲突
    requires: [<layer-id>, ...]  # 可选，DAG 上游依赖
    env:                         # 可选，按拓扑顺序合并（下游覆盖/前置上游）
      set:
        KEY: value
      prepend:
        PATH: /opt/layers/x/bin
      append:
        LD_LIBRARY_PATH: /opt/layers/x/lib

# 执行容器（任意未修改镜像 + 注入 tool-agent）
pods:
  <pod-id>:
    image: <oci-image-ref>       # 必填
    platform: auto               # 可选，默认 auto（自动跟随当前宿主机/Daemon 架构）；仅在需要异构架构仿真时显式指定如 linux/amd64 或 linux/arm64
    sharing: shared              # 可选，shared（默认，多 Agent 共享）| exclusive（按 TOOLBUS_CLIENT_ID 独占实例）
    autostart: true              # 可选，false 表示启动时不预启，按需挂载
    lazy: false                  # 可选，默认关闭；true 表示覆盖全局开关启用透明冷启动
    idle_timeout_sec: 300        # 可选，覆盖全局空闲回收秒数
    exec_timeout_sec: 60         # 可选，覆盖全局单次命令超时秒数
    uid: 1000                    # 可选，覆盖 workspace.uid（含 NET_RAW/NET_ADMIN 的 Pod 默认保持 root）
    gid: 1000                    # 可选，覆盖 workspace.gid
    requires: [<layer-id>, ...]  # 可选，自动展开传递闭包并挂载只读镜像卷
    cap_add: [SYS_PTRACE]        # 可选
    security_opt: [...]          # 可选
    shm_size: 2gb                # 可选
    network_mode: ...            # 可选
    env:                         # 可选，Pod 级环境变量（在所有 Layer 之后合并）
      set: {}
      prepend: {}
      append: {}
    daemons:                     # 可选，由 tool-agent 托管的常驻后台进程
      - name: my-daemon
        cmd: ["/bin/sh", "-c", "..."]
        restart: on-failure      # never | on-failure | always
        ready_cmd: ["..."]       # 可选，启动后轮询直到返回 0 才注册对外工具
        ready_timeout_sec: 10
    exports:                     # 可选，暴露到 /opt/tool-shims/bin 与 catalog.json 的命令
      - name: my-tool
        bin: /opt/layers/x/bin/my-tool
        prepend_args: ["--flag"]
        env:
          TOOL_MODE: fast
        summary: "One-line description for LLM gateway prompt injection"

# 可选：用于本地测试或直接附带启动一个黑盒 Harness 容器
harness:
  image: alpine:3.21
  platform: auto                 # 可选，默认 auto（自动跟随当前宿主机/Daemon 架构）
  command: ["sleep", "infinity"]
  env:
    SECRET_API_KEY: "should-not-leak-to-pods"
```
