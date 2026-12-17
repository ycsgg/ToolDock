# Real-Tools Reference Stack (Production Multi-Domain Workbench)

This example is a full-scale, production-grade ToolDock reference stack covering **Binary Pwn, Reverse Engineering (ELF/eBPF/APK/Ghidra), Cryptography & CAS (SageMath 10.10), Web/Pentest, Network Scanning, Forensics, Headless Browser CDP, Cross-Arch QEMU Emulation, Blockchain/Web3/ZK, and Native C/C++/Rust Systems Builds**.

Rather than cramming 60+ conflicting toolchains into one bloated 15 GB megacontainer—or spawning 60 separate containers—it demonstrates every ToolDock primitive working together:

- **3-Runtime Diamond Dependency DAG** (`10` read-only `FROM scratch` OCI layers):
  - `rt-python312` shared across `pkg-crypto-py`, `pkg-web-py`, `pkg-pwn-py`, `pkg-misc-py`, and `pkg-blockchain-py`
  - `rt-jdk21` (glibc) shared across `pkg-jadx` and `pkg-ghidra` (Ghidra 11.4.2 headless with arm64 native decompiler)
  - `rt-rust` (Rust 1.97.1) dynamically mounted onto `pod-cc`'s native C/C++/LLVM linker environment
- **Dynamic Layer Composition & Host Priority** (`accepts_layers` + `layer_host_priority` + layer-owned `exports`):
  - Selecting `--layers pkg-crypto-py,pkg-web-py` with `pwn` active merges all Python packages onto `pwn` (priority `50`) behind a single unified `python3` + `sqlmap`, `http`, `pwn`, `checksec`.
  - Selecting `--pods none --layers pkg-crypto-py,pkg-web-py` automatically activates the bare stock `debian:bookworm-slim` fallback host `py-tools` (priority `10`, zero custom Pod Dockerfile needed).
  - Selecting `--layers rt-rust` automatically attaches Rust onto `cc` (`accepts_layers: [rt-rust]`).
- **Least-Privilege Capability Isolation**:
  - `pwn` is the only pod with `SYS_PTRACE` / `seccomp:unconfined`.
  - `net` is the only pod with `NET_RAW` / `NET_ADMIN`.
  - All other pods (`re`, `web`, `misc`, `sage`, `browser`, `qemu`, `blockchain`, `cc`, `py-tools`) run completely unprivileged.
- **Lazy Cold-Start + Idle Auto-Reclaim (`tooldock-broker`)**:
  - Heavyweight toolchains (`sage`, `browser`, `qemu`, `blockchain`, `cc`) declare `lazy: true` (`idle_timeout_sec: 180`). Their shims appear immediately on `PATH` with **0 idle RAM**, wake transparently on first invocation, and auto-reclaim after 180s idle.
- **Stateful Supervised Daemon & Multi-Agent Exclusive Isolation**:
  - `browser` supervises a persistent headless Chromium CDP daemon (`ready_cmd` gated) with `sharing: exclusive` so concurrent agents sharing one ToolDock pool automatically get isolated browser instances.

---

## Architecture Overview

```text
                    rt-python312 (python3)
       ┌──────────┬──────────┼──────────┬───────────────┐
 pkg-crypto-py pkg-web-py pkg-pwn-py pkg-misc-py pkg-blockchain-py
       └──────────┴──────────┴──────────┴───────────────┘
                   │ dynamically composed via --layers
                   ▼
      pwn (SYS_PTRACE, prio 50)  or  py-tools (stock debian, prio 10)

           rt-jdk21 (javac)                  rt-rust (cargo/rustc/clippy/...)
            ┌─────┴─────┐                                │
         pkg-jadx   pkg-ghidra                           ▼
            └─────┬─────┘                     cc (clang/g++/lld/cmake/nasm)
                  ▼
     re (r2, objdump, llvm-objdump, bpftool)

Standalone / Capability-Isolated Pods:
  • web        (unprivileged: curl, dig)
  • net        (NET_RAW/NET_ADMIN: nmap, nc)
  • misc       (unprivileged: tshark, capinfos, binwalk, exiftool, jq, rg, xxd, file, 7z)
  • browser    (lazy, exclusive, daemon: headless Chromium CDP -> browser-cdp, browser-dump)
  • sage       (lazy: conda-forge SageMath 10.10 -> sage, sage-python)
  • qemu       (lazy: multi-arch qemu-user, qemu-system, cross sysroots, gdb-multiarch, cpio)
  • blockchain (lazy: Foundry, solc-select offline, slither, vyper, circom 2.2.3, snarkjs, zk-node)
```

---

## Quick Start

### 1. Build ToolDock & Example Images

```bash
# Build tooldock/toolbus:local and ./bin/tooldock
make build

# Option A: Build the entire 10-layer + 10-pod workbench + Codex harness
./examples/real-tools/build.sh

# Option B: Build a faster core subset first, then add heavy pods as needed
./examples/real-tools/build.sh core
./examples/real-tools/build.sh pod-cc rt-rust          # build individual targets
./examples/real-tools/build.sh heavy                   # sage, qemu, blockchain, cc, rt-rust

# Optional: pass custom mirrors at build time (all default to official upstream)
APT_MIRROR=http://mirrors.example.com \
PIP_INDEX_URL=https://pypi.example.com/simple \
./examples/real-tools/build.sh core
```

### 2. Inspect Dynamic Composition with `tooldock graph`

```bash
# Full stack (eager pods + lazy heavy pods)
./bin/tooldock graph -f examples/real-tools/tooldock.yaml

# Pure Python crypto + web stack on bare unmodified debian:bookworm-slim (py-tools)
./bin/tooldock graph -f examples/real-tools/tooldock.yaml \
  --pods none --layers pkg-crypto-py,pkg-web-py

# Merge 4 Python layers into pwn (diamond-deduplicated rt-python312) + Rust on cc
./bin/tooldock graph -f examples/real-tools/tooldock.yaml \
  --pods pwn,re --layers pkg-crypto-py,pkg-web-py,pkg-misc-py,rt-rust

# Blockchain + Web3 Python layer (Foundry/Slither/Circom + web3/eth-abi)
./bin/tooldock graph -f examples/real-tools/tooldock.yaml \
  --pods blockchain --layers pkg-blockchain-py
```

### 3. Render & Run

```bash
# Start full workbench with built-in blackbox Codex harness
./bin/tooldock up -f examples/real-tools/tooldock.yaml -o examples/real-tools/generated \
  --layers pkg-crypto-py,pkg-web-py,pkg-misc-py,rt-rust

# Or start headless tool pool (--no-harness) to attach your own Agent container
./bin/tooldock up -f examples/real-tools/tooldock.yaml -o examples/real-tools/generated \
  --no-harness --lazy --idle-timeout 180
```

### 4. Verification Scripts

```bash
# End-to-end verification (dynamic DAG, pwn/gdb PTY, re/jadx/ghidra, web/net/misc, lazy pods)
# Set RUN_CODEX=1 to also run the live blackbox Codex autonomous challenge.
./examples/real-tools/verify.sh

# Transparent cold-start benchmark for lazy heavy pods (sage, browser, cc+rust, etc.)
./examples/real-tools/verify-lazy-sage.sh
./examples/real-tools/bench-sage.sh

# Self-service broker test where Codex starts with 0 tool pods and mounts what it needs
./examples/real-tools/verify-broker-codex.sh
```
