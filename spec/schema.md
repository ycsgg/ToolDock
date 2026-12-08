# `tooldock.yaml` 配置规范（v1）

```yaml
version: 1
project: my-stack                # 可选，用于命名 Compose 项目与共享卷前缀

workspace:
  host_path: ./workspace         # 可选，绑定宿主机目录；省略则使用命名卷
  mount_path: /workspace         # Harness 与全部 Pod 保持一致的绝对路径

toolbus:
  image: tooldock/toolbus:local  # ToolDock 总线镜像（含多架构 tool-agent / tool-shim）
  socket_dir: /run/toolbus       # 共享总线卷挂载点
  shim_dir: /opt/tool-shims/bin  # 共享 Shim 卷挂载点
  harness_arch: linux/arm64      # 默认匹配宿主机架构，用于向 shim_dir 写入匹配 Harness 的 tool-shim
  conflict_policy: error         # error（默认）| first
  max_hops: 8                    # 跨 Pod 互调最大跳数
  forward_env:                   # 额外允许从 Harness 透传到 Pod 的环境变量名或前缀（*）
    - MY_CUSTOM_*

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
    platform: linux/amd64        # 可选，支持异构架构仿真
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
  platform: linux/arm64
  command: ["sleep", "infinity"]
  env:
    SECRET_API_KEY: "should-not-leak-to-pods"
```
