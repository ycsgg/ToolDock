---
name: tooldock
description: Discover, dynamically mount, invoke, and unmount external containerized tools via ToolDock's ToolBus and self-service broker.
---

# ToolDock Self-Service Tool Mounting

Your container runs with ToolDock attached. External tools live in isolated ToolDock Pods and are exposed transparently on your `PATH` (`/opt/tool-shims/bin`).

## Workflow

1. **Check currently active tools**:
   ```bash
   toolrun --list
   ```
2. **Check whitelisted pods available to mount on demand** (when `tooldock-broker` is enabled):
   ```bash
   tooldock-available
   # Or structured JSON:
   tooldock-available --json
   ```
3. **Mount only the pods you need** (blocks until each pod is registered and ready):
   ```bash
   tooldock-mount <pod1> [pod2 ...]
   ```
   Once `tooldock-mount` returns `0`, all exported commands of those pods are immediately available on your `PATH`.
4. **Run the mounted tools directly** like local CLI commands (standard pipes, redirections, exit codes, and `/workspace` paths work natively):
   ```bash
   <tool-command> [args...]
   # Or explicitly target a specific pod (also works for unexported commands):
   toolrun <pod> <command> [args...]
   ```
5. **Unmount only when truly finished with heavy pods** (e.g., `browser`, `ml`, `sage`) or when `tooldock-mount` reports `max_active_pods` reached:
   ```bash
   tooldock-unmount <pod1> [pod2 ...]
   ```

## Best Practices & Rules

- **Avoid frequent mount/unmount churn**: Mount the pods you expect to use for the current task together (`tooldock-mount re crypto`) and keep commonly used pods mounted until the task finishes. Repeatedly unmounting and remounting wastes startup time and **destroys in-memory state** of stateful daemon pods (such as browser sessions/cookies/tabs or `adb`).
- **Wait for heavy pods to become ready**: `tooldock-mount` blocks until each pod registers and passes its daemon readiness check (sub-second for lightweight CLI pods, up to several seconds for heavy daemon pods like Chromium/Ghidra/Sage). Do not kill or retry in parallel while a mount is in progress.
- **Shared files go in `/workspace`**: Always place files shared with mounted tools under `/workspace` (not `/tmp`), because `/workspace` is the shared path-aligned volume across all pods.
- **Whitelist enforced**: You can only mount pods listed by `tooldock-available`.
