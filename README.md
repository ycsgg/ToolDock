# ToolDock — AI Agent Operational Guide

ToolDock is a **tool-agnostic Docker 28+ composition engine and runtime bus** written in pure Go.
Its sole responsibility is to **assemble tools from declarative YAML + OCI images** and **expose them transparently to any Agent/Harness container** (open-source or closed-source blackbox) without modifying either the Harness image or the Tool images.

> **Core Invariant**: ToolDock does NOT bundle concrete tools. Concrete tools are supplied via OCI images (`layers` / `pods`) and wired together by `tooldock.yaml`.

---

## 1. Mental Model (Read This First)

ToolDock has exactly **3 primitives**:

1. **`tooldock/toolbus:local` (L0 Runtime Bus, owned by ToolDock)**
   - A tiny `FROM scratch` OCI image containing statically compiled `linux/arm64` and `linux/amd64` binaries: `tool-agent` and `tool-shim`.
   - Mounted read-only at `/opt/tooldock` into every Tool Pod via Docker 28+ `type: image`.
   - **Zero intrusion**: Any unmodified upstream image (`alpine`, `debian`, `ubuntu`, custom tool image) becomes a ToolDock Pod when `tooldock render` overrides its `entrypoint` to `/opt/tooldock/arch/<pod-arch>/tool-agent`.
2. **`layers` (L1/L2 Read-Only OCI Image Volumes, DAG)**
   - Pure read-only directory trees (`FROM scratch`) mounted via Docker 28+ `type: image, read_only: true`.
   - Connected by `requires: [other-layer]` to form a **DAG** (supports diamond sharing across Pods with single disk/page-cache copy).
   - Declares generic environment mutations (`set`, `prepend`, `append`) applied in topological order on top of the Pod's native runtime environment (never clobbering the base image's `PATH`).
3. **`pods` (L3 Execution Containers, Isolation Boundaries)**
   - Containers split by **isolation boundary** — NOT one container per tool:
     - Architecture (`linux/amd64` vs `linux/arm64`)
     - Linux capabilities (`SYS_PTRACE`, `NET_RAW`, `NET_ADMIN`)
     - Incompatible ABI / OS ecosystem (e.g., glibc vs musl, incompatible native libs)
     - Stateful background processes (`daemons` supervised by `tool-agent`)
   - Exposes commands onto `/opt/tool-shims/bin` (transparent CLI symlinks) and `/run/toolbus/catalog.json` (live JSON catalog).

### Runtime Execution Path

```text
Blackbox Harness (PATH=/opt/tool-shims/bin:$PATH)
   │  runs `<tool> args...` or `toolrun <pod> <cmd> args...`
   ▼
tool-shim (static binary in shared read-only shim volume)
   │  looks up /run/toolbus/registry/<pod>.json
   │  connects to /run/toolbus/<pod>.sock (Unix Domain Socket)
   │  - Pipes/files : SCM_RIGHTS passes stdin/stdout/stderr fds (zero-copy)
   │  - TTY mode    : remote Pod allocates PTY, passes PTY master fd back via SCM_RIGHTS
   │  - Control     : JSON frames for signals (SIGINT/SIGTERM), SIGWINCH, exit code
   ▼
tool-agent (injected into Pod via /opt/tooldock, init: true)
   └─ executes command inside Pod with merged DAG env, identical /workspace cwd,
      allowlisted Harness env (secrets stripped), and TOOLBUS_CHAIN loop protection
```

---

## 2. Prerequisites & Build Commands

- **Docker Engine `>= 28.0`** with containerd image store (`io.containerd.snapshotter.v1`) enabled.
- **Docker Compose `>= 2.32`** (`volumes: type: image` support).

```bash
# Build ToolBus multi-arch static image (tooldock/toolbus:local) and host CLI (./bin/tooldock)
make build

# CLI subcommands
./bin/tooldock validate -f <stack.yaml>
./bin/tooldock graph    -f <stack.yaml> [--pods podA,podB|none] [--layers layerA,podB:layerB]
./bin/tooldock render   -f <stack.yaml> -o <out-dir> [--pods podA,podB|none] [--layers layerA,podB:layerB] [--with-broker] [--lazy] [--idle-timeout N] [--no-harness]
./bin/tooldock up       -f <stack.yaml> -o <out-dir> [--pods podA,podB|none] [--layers layerA,podB:layerB] [--with-broker] [--lazy] [--idle-timeout N] [--no-harness]
./bin/tooldock status   -o <out-dir>
./bin/tooldock logs     -o <out-dir> [-f] [--tail 100] [service...]
./bin/tooldock down     -o <out-dir> [-v]
./bin/tooldock mcp serve [--socket /run/toolbus] [--catalog /opt/tool-shims/catalog.json] [--http 127.0.0.1:8787/mcp]
./bin/toolbus-mcp        [--socket /run/toolbus] [--catalog /opt/tool-shims/catalog.json] [--http 127.0.0.1:8787/mcp]
```

`tooldock render` produces 5 artifacts in `<out-dir>`:
- `docker-compose.generated.yml` — ready for `docker compose -f ... up -d`
- `configs/<pod>.json` — immutable per-Pod runtime config mounted at `/etc/tooldock/pod.json:ro`
- `catalog.json` — static planned tool catalog
- `tooldock-profile.sh` — login-shell hook mounted at `/etc/profile.d/tooldock.sh:ro` so `/bin/bash -lc` / `/bin/sh -lc` never strips `/opt/tool-shims/bin` from `PATH`
- `harness-attach.snippet.yml` — copy-paste Compose snippet for attaching an external blackbox Harness

---

## 3. Playbook A: How to Assemble New Tools

### Step 1: Decide `layer` vs `pod`

Use a small number of base/isolated **Pods** and compose most tools/runtimes/datasets onto them as **Layers**. Do **not** force OS-coupled tools into Layers, and do **not** create one Pod per lightweight CLI.

| Workload Type | Best Fit | Why |
| --- | --- | --- |
| Static Go/Rust binaries, pure scripts, JVM jars (`jadx`, `apktool`), Python `site-packages`, shared runtimes (`rt-python`, `rt-jdk`), large read-only datasets/wordlists | **`layer`** (`FROM scratch` OCI volume) | Zero rebuild to recombine; mount multiple layers onto a single unmodified base Pod (e.g., `debian:bookworm-slim`); shared page cache across Pods |
| Heavy `apt`/`apk` desktop/math suites (`Chromium`, `SageMath`), different CPU arch (`linux/amd64` on ARM64), special kernel caps (`SYS_PTRACE`, `NET_RAW`), or stateful `daemons` | **`pod`** (dedicated container) | Clean isolation boundary without fighting system `.so` trees |

> **ABI / libc rule**: Any `layer` containing dynamically linked binaries or `.so` extensions must match its target Pod's CPU architecture and libc (`glibc` vs `musl`). Standardizing general-purpose Pods on one base distro (e.g., `debian:bookworm-slim`) maximizes Layer reuse. Pure static binaries, scripts, and data layers work across any distro.

### Step 2: Build a Read-Only `layer` Image (when reusable)

Package only the self-contained directory tree into `FROM scratch`. Do NOT bake absolute mount paths inside the image; `mount_target` in `tooldock.yaml` controls where it appears.

```dockerfile
# Example: reusable package layer
FROM python:3.12-slim-bookworm AS builder
RUN pip install --no-cache-dir --prefer-binary --target /out/site-packages mypkg

FROM scratch
COPY --from=builder /out/ /
```

Build with:
```bash
docker buildx build -t myorg/pkg-mypkg:local --load ./layers/pkg-mypkg
```

### Step 3: Build a `pod` Image (only if stock `alpine`/`debian` isn't enough)

Build a normal container image. **Do NOT install `tool-agent`, `tool-shim`, or any ToolDock SDK inside it.**

```dockerfile
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends mytool && rm -rf /var/lib/apt/lists/*
```

### Step 4: Wire Them Together in `tooldock.yaml`

```yaml
version: 1
project: my-stack

workspace:
  host_path: ./workspace          # optional; omit to use named volume <project>-workspace
  mount_path: /workspace          # MUST match Harness working directory path
  uid: 1000                       # optional; tool-agent runs child commands as uid:gid for file ownership alignment
  gid: 1000

toolbus:
  image: tooldock/toolbus:local
  socket_dir: /run/toolbus
  shim_dir: /opt/tool-shims/bin
  conflict_policy: error          # error (fail fast) | first
  max_hops: 8                     # max cross-pod call depth
  exec_timeout_sec: 0             # optional global command timeout in seconds (0 = unlimited; exits 124 on timeout)
  forward_env:                    # optional extra allowlist patterns (secrets are stripped by default)
    - MY_APP_*

layers:
  rt-example:
    image: myorg/rt-example:local
    mount_target: /opt/rt/example
    env:
      set:
        EXAMPLE_HOME: /opt/rt/example
      prepend:
        PATH: /opt/rt/example/bin
        LD_LIBRARY_PATH: /opt/rt/example/lib

  pkg-foo:
    image: myorg/pkg-foo:local
    mount_target: /opt/pkgs/foo
    requires: [rt-example]        # DAG edge: auto-mounts rt-example first
    env:
      prepend:
        PATH: /opt/pkgs/foo/bin
        PYTHONPATH: /opt/pkgs/foo/site-packages
    exports:                      # optional layer-owned exports (inherited by any pod mounting this layer)
      - name: foo                 # becomes /opt/tool-shims/bin/foo
        bin: /opt/pkgs/foo/bin/foo
        prepend_args: []          # optional fixed leading args
        env: {}                   # optional command-specific env
        summary: "Short description shown by toolrun --list / catalog.json"

pods:
  worker:
    image: debian:bookworm-slim   # unmodified stock image!
    autostart: false              # optional: pure on-demand host pod for --layers
    accepts_layers: [rt-example]  # root layer IDs (or "*") this pod can dynamically host
    layer_host_priority: 10       # active pod picks highest priority; fallback auto-activation picks lowest
    requires: [pkg-foo]           # static layers (merged & diamond-deduplicated with --layers)

  stateful:
    image: myorg/pod-daemon:local
    sharing: exclusive            # shared (default) | exclusive (per-agent isolated container)
    lazy: true                    # optional per-pod transparent cold-start
    idle_timeout_sec: 600         # optional per-pod idle auto-reclaim
    shm_size: 1gb
    daemons:
      - name: bg-service
        cmd: ["/usr/bin/my-daemon", "--port", "9222"]
        restart: on-failure       # never | on-failure | always
        ready_cmd: ["curl", "-sf", "http://127.0.0.1:9222/health"]
        ready_timeout_sec: 20     # pod registers on ToolBus only after ready_cmd exits 0
    exports:
      - name: bg-cli
        bin: /usr/bin/my-cli
        summary: "CLI interacting with the persistent bg-service daemon"
```

### Step 5: Render & Start (Full or On-Demand Subset)

```bash
# Render all pods (without a built-in harness service if attaching an external Harness)
./bin/tooldock render -f tooldock.yaml -o .tooldock --no-harness

# Or assemble only a subset of pods on demand (DAG layers auto-pruned)
./bin/tooldock render -f tooldock.yaml -o .tooldock --pods worker,stateful --no-harness

# Or compose layers dynamically onto compatible pods (diamond DAG auto-deduplicated)
# - Implicit `<layer>` attaches to the highest-priority active compatible pod, or auto-activates the lowest-priority fallback pod
# - Explicit `<pod>:<layer>` binds a layer directly to a specific pod
./bin/tooldock graph  -f tooldock.yaml --pods none --layers pkg-foo,pkg-bar
./bin/tooldock render -f tooldock.yaml -o .tooldock --pods none --layers pkg-foo,pkg-bar --no-harness

# Launch the tool stack
docker compose -f .tooldock/docker-compose.generated.yml up -d
```

---

## 4. Playbook B: How to Mount Assembled Tools into ANY Agent / Harness Container

Any existing Harness container (e.g., `codex`, `claude-code`, or any custom/closed-source agent container) can consume a running ToolDock stack with **zero code changes** by attaching **3 mounts + 2 env vars**.

### Required Contract

1. **Workspace mount**: Same absolute path as `workspace.mount_path` (e.g., `/workspace`) so `cwd` and relative/absolute file paths match 1:1 across Harness and all Pods.
2. **Bus volume (`ro`)**: `<project>-toolbus-bus:/run/toolbus:ro` (read-only for Harness — Linux allows connecting to `0666` Unix sockets on `:ro` mounts while preventing agents from accidentally deleting or corrupting ToolBus metadata/sockets).
3. **Shims volume (`ro`)**: `<project>-toolbus-shims:/opt/tool-shims/bin:ro` (static `tool-shim` binary + `toolrun` + exported command symlinks).
4. **Login-shell `PATH` protection (`ro`, strongly recommended)**: `<out-dir>/tooldock-profile.sh:/etc/profile.d/tooldock.sh:ro` so harnesses that execute commands via login shells (`/bin/bash -lc`, `/bin/sh -lc`, e.g., Codex CLI) do not lose `/opt/tool-shims/bin` when `/etc/profile` resets `PATH`.
5. **Environment**:
   - `PATH=/opt/tool-shims/bin:$PATH`
   - `TOOLBUS_SOCKET_DIR=/run/toolbus`

### Option 1: Attach via External `docker-compose.yml` (Recommended)

`tooldock render` automatically generates `<out-dir>/harness-attach.snippet.yml` with the exact volume names for your project:

```yaml
services:
  my-agent-harness:
    image: your-blackbox-harness:latest
    working_dir: /workspace
    environment:
      - TOOLBUS_SOCKET_DIR=/run/toolbus
      - PATH=/opt/tool-shims/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
    volumes:
      - ./workspace:/workspace                        # or <project>-workspace:/workspace
      - my-stack-toolbus-bus:/run/toolbus:ro
      - my-stack-toolbus-shims:/opt/tool-shims/bin:ro
      - ./.tooldock/tooldock-profile.sh:/etc/profile.d/tooldock.sh:ro

volumes:
  my-stack-toolbus-bus:
    external: true
  my-stack-toolbus-shims:
    external: true
```

### Option 2: Attach via `docker run`

```bash
docker run --rm -it \
  -w /workspace \
  -e TOOLBUS_SOCKET_DIR=/run/toolbus \
  -e PATH=/opt/tool-shims/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
  -v "$(pwd)/workspace:/workspace" \
  -v my-stack-toolbus-bus:/run/toolbus:ro \
  -v my-stack-toolbus-shims:/opt/tool-shims/bin:ro \
  -v "$(pwd)/.tooldock/tooldock-profile.sh:/etc/profile.d/tooldock.sh:ro" \
  your-blackbox-harness:latest
```

### Option 3: Declare `harness:` Directly Inside `tooldock.yaml`

If you want one unified Compose file (for CI, testing, or standalone runs), add a `harness:` block to `tooldock.yaml` (supports `image`, `platform`, `command`, `env`, `ports`, `extra_hosts`, `extra_volumes`, `network_mode`). See [examples/real-tools/tooldock.yaml](examples/real-tools/tooldock.yaml) for a working Codex CLI blackbox harness example.

---

## 5. Playbook C: Runtime Inspection, Hot-Plug & Self-Service Broker

ToolDock keeps the mounted tool list automatically synchronized whenever Pods start or stop:

- **CLI inspection inside the Harness**:
  - `toolrun --list` — human-readable list of currently running Pods and exported commands
  - `toolrun --catalog` — prints live JSON catalog (`pods[]` and `tools[]`) to stdout
  - `toolrun <pod> <cmd> [args...]` — explicit pod-targeted execution (works for unexported commands or resolving naming collisions like multiple `python3` environments)
- **Live catalog file**:
  `/run/toolbus/catalog.json` on the bus volume is updated atomically whenever any Pod starts or stops, and `/opt/tool-shims/bin` symlinks are added/removed accordingly.
- **Self-Service On-Demand Mounting (`tooldock-broker` Sidecar)**:
  Enable via `toolbus.broker.enabled: true` in `tooldock.yaml` or `--with-broker` at render time (optionally set `autostart: false` on heavy Pods, or render with `--pods none` to start with 0 tool pods):
  ```bash
  ./bin/tooldock render -f tooldock.yaml -o .tooldock --with-broker --pods none
  docker compose -f .tooldock/docker-compose.generated.yml up -d
  ```
  - Only the tiny `FROM scratch` `tooldock-broker` sidecar mounts `/var/run/docker.sock`; the Harness and all Tool Pods never see Docker socket.
  - The broker enforces a strict whitelist from `tooldock.yaml` (agents cannot request arbitrary images, caps, or host mounts), labels every dynamic container (`tooldock.managed=true`, `tooldock.project=<project>`), and automatically tears them down on `docker compose down`.
  - Commands exposed to the Harness (see [skills/tooldock/SKILL.md](skills/tooldock/SKILL.md) for an agent-ready skill doc):
    - `tooldock-available [--json]` — inspect whitelisted Pods (`mounted`, `lazy`, or `available`) and their exported tools
    - `tooldock-mount [--quiet] <pod> [pod2 ...]` — start whitelisted Pod(s) with full DAG layers and wait until ready on ToolBus
    - `tooldock-unmount <pod> [pod2 ...]` — stop and remove broker-managed Pod(s) to free memory
- **Transparent Cold-Start & Idle Auto-Reclaim (`--lazy`, `--idle-timeout` — opt-in, disabled by default)**:
  Disabled by default so Pods only cold-start when you explicitly opt in via `--lazy` (or `toolbus.broker.lazy: true` / per-Pod `lazy: true`):
  ```bash
  ./bin/tooldock up -f tooldock.yaml -o .tooldock --lazy --idle-timeout 600
  ```
  - All lazy Pod commands appear immediately on `/opt/tool-shims/bin` and `toolrun --list` (`[lazy]`) with **0 tool containers running**.
  - On first invocation of any lazy command (including Unix pipelines, `toolrun`, or interactive TTY), `tool-shim` quietly wakes the target Pod via `tooldock-broker` (never writing to `stdout`), then connects **directly** to the Pod's Unix socket. Subsequent warm calls bypass the broker completely with zero proxy overhead.
  - When `idle_timeout_sec > 0`, `tool-broker` automatically stops & removes idle dynamically mounted Pods (never interrupting active commands) while preserving their shims for instant wake on the next call.

---

## 6. Playbook D: Multi-Instance Sharing (1 Shared Tool Pool, N Concurrent Agents)

Multiple independent Agent/Harness containers can share **one** ToolDock pool (`--no-harness --lazy --idle-timeout 600`) instead of spinning up N copies of heavy pods like `sage` or `re`:

1. **Declare Pod sharing mode in `tooldock.yaml`**:
   - `sharing: shared` *(default)* — stateless CLI Pods (`sage`, `re`, `crypto`, `web`, `pwn`, `net`, `ml`). All Agents share a **single container**; `tool-agent` isolates each client's `TMPDIR` (`/tmp/tooldock-<client-id>`) and process groups (`Setpgid: true`), and `tooldock-broker` tracks per-client mount leases so one Agent calling `tooldock-unmount` will not kill a shared Pod still held by another Agent.
   - `sharing: exclusive` — stateful Daemon Pods (`browser`, `android`). `tool-broker` automatically instantiates an isolated per-client container (`<project>-dyn-<pod>-<client-id>`) and `tool-shim` routes transparently by `TOOLBUS_CLIENT_ID` without changing any command names.
2. **Isolate workspaces via Shared Root + Per-Agent Subdir Mount (zero path rewriting)**:
   - Shared ToolDock pool mounts `./workspaces -> /workspaces` (`workspace.mount_path: /workspaces`).
   - Each Agent container mounts **only its own subdir** at the identical absolute path and sets `TOOLBUS_CLIENT_ID`:
   ```bash
   # Agent A
   docker run --rm -it \
     -w /workspaces/agent-a \
     -e TOOLBUS_CLIENT_ID=agent-a \
     -e TOOLBUS_SOCKET_DIR=/run/toolbus \
     -e PATH=/opt/tool-shims/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
     -v "$(pwd)/workspaces/agent-a:/workspaces/agent-a" \
     -v my-stack-toolbus-bus:/run/toolbus:ro \
     -v my-stack-toolbus-shims:/opt/tool-shims/bin:ro \
     -v "$(pwd)/.tooldock/tooldock-profile.sh:/etc/profile.d/tooldock.sh:ro" \
     your-agent-harness:latest
   ```
   - Agent A's `cwd` (`/workspaces/agent-a`) maps 1:1 inside shared Pods while Agent A cannot see `/workspaces/agent-b` inside its own container.

---

## 6b. Playbook E: Standalone MCP Server (`toolbus-mcp` / `tooldock mcp serve`)

ToolDock includes a standalone, zero-dependency **Model Context Protocol (MCP) JSON-RPC 2.0 server** that exposes any ToolDock stack directly as MCP tools — compatible with **Claude Desktop**, **Claude Code**, **Codex CLI**, **Cursor**, **Lancer**, and any other MCP client.

### Transports

- **Stdio (default)**: newline-delimited JSON-RPC 2.0 over `stdin`/`stdout` (diagnostic logs go to `stderr`).
  ```bash
  ./bin/toolbus-mcp --socket /run/toolbus --catalog /opt/tool-shims/catalog.json
  # Equivalent via the unified CLI:
  ./bin/tooldock mcp serve --socket /run/toolbus --catalog /opt/tool-shims/catalog.json
  ```
- **Streamable HTTP (`--http`)**:
  ```bash
  ./bin/toolbus-mcp --socket /run/toolbus --catalog /opt/tool-shims/catalog.json --http 127.0.0.1:8787/mcp
  ```

### Supported MCP Methods & Tool Schema

- Implements `initialize`, `notifications/initialized`, `ping`, `tools/list`, and `tools/call`.
- Reads live ToolBus registry entries (and lazy broker pods) from `--socket` (default `TOOLBUS_SOCKET_DIR` or `/run/toolbus`), falling back to `--catalog` (`catalog.json`) when the live registry is empty.
- Each exported ToolDock tool is exposed with JSON Schema parameters:
  - `args` (`string[]`): command-line arguments
  - `stdin` (`string`, optional): standard input text
  - `cwd` (`string`, optional): working directory inside the shared workspace
  - `timeout_sec` (`integer`, optional): execution timeout in seconds
- When the catalog is empty (or when `--expose-run` is passed), exposes a generic `tooldock_run` tool accepting `command`, optional `pod`, `args`, `stdin`, `cwd`, and `timeout_sec`.
- Executes `tools/call` directly over ToolBus Unix Domain Sockets (using SCM_RIGHTS stdio pipe passing) and returns MCP `content: [{type: "text", text: ...}]` with `isError: true` on non-zero exit codes or transport errors.

### Example Client Configurations

**Claude Desktop / Claude Code / Cursor (`mcp.json`)**:
```json
{
  "mcpServers": {
    "tooldock": {
      "command": "/path/to/toolbus-mcp",
      "args": ["--socket", "/run/toolbus", "--catalog", "/opt/tool-shims/catalog.json"]
    }
  }
}
```

**Codex CLI (`config.toml`)**:
```toml
[mcp_servers.tooldock]
command = "/path/to/toolbus-mcp"
args = ["--socket", "/run/toolbus", "--catalog", "/opt/tool-shims/catalog.json"]
```

---

## 7. Hard Rules & Common Pitfalls for AI Agents

1. **NEVER mount `/var/run/docker.sock`** into the Harness or any Tool Pod. ToolBus operates purely over Unix Domain Sockets in `/run/toolbus`.
2. **Never shadow system shell binaries** (`sh`, `bash`, `env`, `true`, `false`, `toolrun`, `tool-shim` are reserved). For multiple interpreters (e.g., multiple Python envs), export distinct names like `crypto-python`, `pwn-python`, or use `toolrun <pod> python3`.
3. **Absolute workspace path MUST match**: If the Harness writes `/workspace/sub/a.bin` and runs `gdb a.bin` from `/workspace/sub`, the Pod must have the exact same `/workspace` mount point.
4. **Architecture alignment**:
   - `toolbus.harness_arch`, `harness.platform`, and `pods.<id>.platform` default to `auto` (omitted): ToolDock automatically resolves the target architecture from `DOCKER_DEFAULT_PLATFORM`, the active Docker daemon architecture, or the host architecture (and matches `harness.platform` when explicitly set).
   - `toolbus.harness_arch` selects which `tool-shim` binary is placed in `/opt/tool-shims/bin`, and each Pod's effective platform selects the matching `tool-agent` binary automatically from `/opt/tooldock/arch/<platform>/tool-agent`.
   - If a `layer` contains native compiled `.so`/binaries (e.g. Python C extensions), its build architecture must match the Pod that mounts it.
5. **Secrets stay in the Harness**: `tool-shim` only forwards safe allowlisted env vars (`TERM`, `LANG`, `LC_*`, `TZ`, `TMPDIR`, `HTTP(S)_PROXY`, `NO_PROXY`, `TOOLBUS_*`, plus `toolbus.forward_env`). API keys like `OPENAI_API_KEY` or `CODEX_API_KEY` are never leaked into Tool Pods.
6. **Cross-Pod Mesh & Loop Safety**: Pods can call tools in other Pods transparently (even across `arm64` ↔ `amd64`). `TOOLBUS_CHAIN` tracks the call chain and aborts cycles or depth `> max_hops` with exit code `125`.
7. **Network isolation note**: If a Pod needs to talk to another Pod by service name (`pod-<id>`), both must share the Compose network; if a container needs to reach a host-side service, add `extra_hosts: ["host.docker.internal:host-gateway"]`.

---

## 8. Repository Layout & Reference Examples

```text
ToolDock/
  cmd/
    tooldock/              # Assembler CLI (validate / graph / render / mcp serve)
    tool-agent/            # Pod runtime daemon & UDS exec server
    tool-shim/             # Static CLI shim & toolrun client
    toolbus-mcp/           # Standalone MCP JSON-RPC 2.0 server (stdio & Streamable HTTP)
  internal/
    mcp/                   # MCP server, ToolBus UDS client, stdio & HTTP transports
    spec/                  # YAML schema, validation, DAG topo-sort & cycle detection
    render/                # Compose, Pod config, catalog & attach-snippet generator
    protocol/              # Wire protocol & registry schemas
    toolbus/               # SCM_RIGHTS fd-passing, env ops, flock registry sync
  docs/architecture.md     # Detailed architecture & runtime contracts
  spec/schema.md           # Full tooldock.yaml schema reference
  examples/
    poc/                   # Fast zero-tool 16-check verification suite (make poc)
    real-tools/            # Production 10-layer / 11-pod workbench (Pwn, RE/Ghidra/JADX, Crypto/Sage, Web/Net, Forensics, Chromium, QEMU, Blockchain/ZK, C/C++/Rust) + Codex harness
```

Quick verification commands:
```bash
make build                          # Build toolbus image + ./bin/tooldock
make poc                            # Run 16-check fast PoC (including interactive TTY)
./examples/real-tools/build.sh      # Build all 10 layers, 10 pods & Codex harness (or `build.sh core`)
./examples/real-tools/verify.sh     # Run end-to-end verification (set RUN_CODEX=1 for live Codex test)
```
