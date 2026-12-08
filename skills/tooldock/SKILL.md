---
name: tooldock
description: Discover, dynamically mount, invoke, and unmount external containerized tools via ToolDock's ToolBus and self-service broker (supports lazy cold-start and multi-agent sharing).
---

# ToolDock Tool Discovery & Mounting

Your container runs with ToolDock attached. External tools live in isolated ToolDock Pods and are exposed transparently on your `PATH` (`/opt/tool-shims/bin`).

## Workflow

1. **Check available commands on ToolBus**:
   ```bash
   toolrun --list
   ```
   - `[running]`: Pod is already active — invoke its commands directly.
   - `[lazy]`: Pod supports **transparent cold-start** — invoke its commands directly and ToolDock will wake the Pod automatically on first use (no manual mount needed).
2. **Check whitelisted pods when explicit mounting is used**:
   ```bash
   tooldock-available
   # Or structured JSON (includes sharing mode: shared vs exclusive):
   tooldock-available --json
   ```
3. **Mount pods explicitly** (only needed for `[available]` non-lazy pods, or to pre-warm multiple pods together):
   ```bash
   tooldock-mount <pod1> [pod2 ...]
   ```
   Once `tooldock-mount` returns `0`, all exported commands of those pods are immediately available on your `PATH`.
4. **Run tools directly** like local CLI commands (standard pipes, redirections, interactive TTY, exit codes, and workspace paths work natively):
   ```bash
   <tool-command> [args...]
   # Or explicitly target a specific pod (also works for unexported commands):
   toolrun <pod> <command> [args...]
   # Bound potentially hanging commands with an explicit timeout (kills remote process group, returns exit 124):
   toolrun --timeout 30s <pod> <command> [args...]
   TOOLBUS_EXEC_TIMEOUT=30 <tool-command> [args...]
   ```
5. **Unmount only when truly finished with heavy pods** (e.g., `browser`, `ml`, `sage`) or when `tooldock-mount` reports `max_active_pods` reached:
   ```bash
   tooldock-unmount <pod1> [pod2 ...]
   ```
   - On `shared` pods in a multi-agent pool, `tooldock-unmount` only releases your client's lease and keeps the pod alive if another agent is still holding it.
   - On `exclusive` pods (e.g., `browser`), `tooldock-unmount` stops only your own isolated instance.

## Best Practices & Rules

- **Avoid frequent mount/unmount churn**: Mount the pods you expect to use for the current task together (`tooldock-mount re crypto`) and keep commonly used pods mounted until the task finishes. Repeatedly unmounting and remounting wastes startup time and **destroys in-memory state** of stateful daemon pods (such as browser sessions/cookies/tabs or `adb`).
- **Wait for cold-starts / mounts to complete**: First invocation of a `[lazy]` pod or `tooldock-mount` blocks until the pod registers and passes its daemon readiness check (~0.2s for CLI pods, ~1s+ for heavy daemon pods like Chromium). Do not kill or retry in parallel while startup is in progress.
- **Keep shared files inside your working directory** (e.g., `/workspace` or `/workspaces/<your-agent-id>`, not `/tmp`): ToolDock aligns your workspace path 1:1 with tool pods, and isolates your `TMPDIR` automatically in shared pods.
- **Do not modify `TOOLBUS_CLIENT_ID`**: In multi-agent pools, this env var routes you to your private `exclusive` pods, per-client `TMPDIR`, and shared lease accounting.
- **Whitelist enforced**: You can only mount pods listed by `tooldock-available`.
