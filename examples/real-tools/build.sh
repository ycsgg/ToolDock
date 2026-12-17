#!/bin/sh
set -eu

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)"
REAL_DIR="$ROOT_DIR/examples/real-tools"

# Optional mirror build arguments (all empty / official upstream by default):
#   APT_MIRROR=... PIP_INDEX_URL=... NPM_REGISTRY=...
#   CARGO_MIRROR=rsproxy RUSTUP_DIST_SERVER=... RUSTUP_UPDATE_ROOT=...
#
# Usage:
#   ./examples/real-tools/build.sh                  # Build everything (all 10 layers, 10 pods, harness)
#   ./examples/real-tools/build.sh core             # Fast core subset (Python/JDK layers, pwn/re/web/net/misc/browser, harness)
#   ./examples/real-tools/build.sh heavy            # Heavyweight lazy toolchains (ghidra, rust, sage, qemu, blockchain, cc)
#   ./examples/real-tools/build.sh layers           # Build all 10 read-only OCI layers
#   ./examples/real-tools/build.sh pods             # Build all 10 pod base images
#   ./examples/real-tools/build.sh harness          # Build only the blackbox Codex harness
#   ./examples/real-tools/build.sh <target> [...]   # Build specific component(s), e.g. rt-rust pod-cc

build_img() {
  tag="$1"
  ctx="$2"
  shift 2
  set -- docker buildx build -t "$tag" --load
  [ -n "${APT_MIRROR:-}" ] && set -- "$@" --build-arg "APT_MIRROR=$APT_MIRROR"
  [ -n "${PIP_INDEX_URL:-}" ] && set -- "$@" --build-arg "PIP_INDEX_URL=$PIP_INDEX_URL"
  [ -n "${NPM_REGISTRY:-}" ] && set -- "$@" --build-arg "NPM_REGISTRY=$NPM_REGISTRY"
  [ -n "${CARGO_MIRROR:-}" ] && set -- "$@" --build-arg "CARGO_MIRROR=$CARGO_MIRROR"
  [ -n "${RUSTUP_DIST_SERVER:-}" ] && set -- "$@" --build-arg "RUSTUP_DIST_SERVER=$RUSTUP_DIST_SERVER"
  [ -n "${RUSTUP_UPDATE_ROOT:-}" ] && set -- "$@" --build-arg "RUSTUP_UPDATE_ROOT=$RUSTUP_UPDATE_ROOT"
  "$@" "$ctx"
}

build_target() {
  case "$1" in
    # --- Shared Python 3.12 Runtime & Package Layers ---
    rt-python312)
      echo "==> Building Layer: rt-python312 (shared Python 3.12 runtime)"
      build_img tooldock/real-rt-python312:local "$REAL_DIR/layers/rt-python312"
      ;;
    pkg-crypto-py)
      echo "==> Building Layer: pkg-crypto-py (pycryptodome, gmssl, tenseal/SEAL, gmpy2, z3, sympy, ecdsa, cryptography, numpy)"
      build_img tooldock/real-pkg-crypto-py:local "$REAL_DIR/layers/pkg-crypto-py"
      ;;
    pkg-web-py)
      echo "==> Building Layer: pkg-web-py (sqlmap, requests, httpx, bs4, lxml, pyjwt, aiohttp, httpie)"
      build_img tooldock/real-pkg-web-py:local "$REAL_DIR/layers/pkg-web-py"
      ;;
    pkg-pwn-py)
      echo "==> Building Layer: pkg-pwn-py (pwntools + pwn/checksec CLIs)"
      build_img tooldock/real-pkg-pwn-py:local "$REAL_DIR/layers/pkg-pwn-py"
      ;;
    pkg-misc-py)
      echo "==> Building Layer: pkg-misc-py (Pillow/PIL)"
      build_img tooldock/real-pkg-misc-py:local "$REAL_DIR/layers/pkg-misc-py"
      ;;
    pkg-blockchain-py)
      echo "==> Building Layer: pkg-blockchain-py (web3, eth-abi, eth-account, eth-utils, rlp, py-solc-x, pycryptodome, crytic-compile)"
      build_img tooldock/real-pkg-blockchain-py:local "$REAL_DIR/layers/pkg-blockchain-py"
      ;;

    # --- Shared JDK 21 Runtime & Package Layers ---
    rt-jdk21)
      echo "==> Building Layer: rt-jdk21 (Eclipse Temurin 21 glibc runtime)"
      build_img tooldock/real-rt-jdk21:local "$REAL_DIR/layers/rt-jdk21"
      ;;
    pkg-jadx)
      echo "==> Building Layer: pkg-jadx (JADX DEX/APK/Java decompiler)"
      build_img tooldock/real-pkg-jadx:local "$REAL_DIR/layers/pkg-jadx"
      ;;
    pkg-ghidra)
      echo "==> Building Layer: pkg-ghidra (Ghidra 11.4.2 headless + arm64 native decompiler)"
      build_img tooldock/real-pkg-ghidra:local "$REAL_DIR/layers/pkg-ghidra"
      ;;

    # --- Shared Native Runtime Layers ---
    rt-rust)
      echo "==> Building Layer: rt-rust (Rust 1.97.1 read-only layer: cargo/rustc/rustfmt/clippy/rustdoc/rustup)"
      build_img tooldock/real-rt-rust:local "$REAL_DIR/layers/rt-rust"
      ;;

    # --- Capability-Isolated & Specialized Pod Bases ---
    pod-sage)
      echo "==> Building Pod: pod-sage (SageMath 10.10 via official conda-forge/micromamba, lazy)"
      build_img tooldock/real-pod-sage:local "$REAL_DIR/pods/pod-sage"
      ;;
    pod-pwn)
      echo "==> Building Pod: pod-pwn (gdb + gcc + SYS_PTRACE base, no embedded Python)"
      build_img tooldock/real-pod-pwn:local "$REAL_DIR/pods/pod-pwn"
      ;;
    pod-re)
      echo "==> Building Pod: pod-re (Debian Bookworm glibc radare2 6.2.6 + multiarch binutils + llvm-objdump + bpftool)"
      build_img tooldock/real-pod-re:local "$REAL_DIR/pods/pod-re"
      ;;
    pod-web)
      echo "==> Building Pod: pod-web (curl + dig + whois + jq)"
      build_img tooldock/real-pod-web:local "$REAL_DIR/pods/pod-web"
      ;;
    pod-net)
      echo "==> Building Pod: pod-net (nmap + netcat-openbsd, NET_RAW/NET_ADMIN)"
      build_img tooldock/real-pod-net:local "$REAL_DIR/pods/pod-net"
      ;;
    pod-browser)
      echo "==> Building Pod: pod-browser (headless Chromium CDP daemon, exclusive/lazy)"
      build_img tooldock/real-pod-browser:local "$REAL_DIR/pods/pod-browser"
      ;;
    pod-misc)
      echo "==> Building Pod: pod-misc (tshark, binwalk, exiftool, jq, rg, xxd, file, 7z)"
      build_img tooldock/real-pod-misc:local "$REAL_DIR/pods/pod-misc"
      ;;
    pod-qemu)
      echo "==> Building Pod: pod-qemu (QEMU user+system multi-arch, cross sysroots, gdb-multiarch, qemu-img, cpio, lazy)"
      build_img tooldock/real-pod-qemu:local "$REAL_DIR/pods/pod-qemu"
      ;;
    pod-blockchain)
      echo "==> Building Pod: pod-blockchain (Foundry, solc-select offline, slither, vyper, circom 2.2.3, snarkjs, zk-node, lazy)"
      build_img tooldock/real-pod-blockchain:local "$REAL_DIR/pods/pod-blockchain"
      ;;
    pod-cc)
      echo "==> Building Pod: pod-cc (C/C++/LLVM/LLD/CMake/Ninja/NASM + rt-rust host, lazy)"
      build_img tooldock/real-pod-cc:local "$REAL_DIR/pods/pod-cc"
      ;;

    # --- Blackbox Harness ---
    harness|harness-codex)
      echo "==> Building Blackbox Harness: harness-codex"
      build_img tooldock/real-harness-codex:local "$REAL_DIR/harness-codex"
      ;;

    # --- Convenience Groups ---
    layers)
      for t in rt-python312 pkg-crypto-py pkg-web-py pkg-pwn-py pkg-misc-py pkg-blockchain-py rt-jdk21 pkg-jadx pkg-ghidra rt-rust; do
        build_target "$t"
      done
      ;;
    pods)
      for t in pod-sage pod-pwn pod-re pod-web pod-net pod-browser pod-misc pod-qemu pod-blockchain pod-cc; do
        build_target "$t"
      done
      ;;
    core)
      for t in rt-python312 pkg-crypto-py pkg-web-py pkg-pwn-py pkg-misc-py rt-jdk21 pkg-jadx pkg-ghidra pod-pwn pod-re pod-web pod-net pod-browser pod-misc harness; do
        build_target "$t"
      done
      ;;
    heavy)
      for t in pkg-blockchain-py rt-rust pod-sage pod-qemu pod-blockchain pod-cc; do
        build_target "$t"
      done
      ;;
    all)
      build_target layers
      build_target pods
      build_target harness
      ;;
    *)
      echo "Unknown target: $1" >&2
      echo "Valid targets: all, core, heavy, layers, pods, harness," >&2
      echo "  rt-python312, pkg-crypto-py, pkg-web-py, pkg-pwn-py, pkg-misc-py, pkg-blockchain-py," >&2
      echo "  rt-jdk21, pkg-jadx, pkg-ghidra, rt-rust," >&2
      echo "  pod-sage, pod-pwn, pod-re, pod-web, pod-net, pod-browser, pod-misc, pod-qemu, pod-blockchain, pod-cc" >&2
      exit 1
      ;;
  esac
}

if [ $# -eq 0 ]; then
  build_target all
else
  for arg in "$@"; do
    build_target "$arg"
  done
fi

echo "==> Requested real-tools images built successfully!"
