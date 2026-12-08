#!/bin/sh
set -eu

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)"
REAL_DIR="$ROOT_DIR/examples/real-tools"

echo "==> Building Layer: rt-python312"
docker buildx build -t tooldock/real-rt-python312:local --load "$REAL_DIR/layers/rt-python312"

echo "==> Building Layer: pkg-crypto-py (numpy, z3, pycryptodome, gmssl)"
docker buildx build -t tooldock/real-pkg-crypto-py:local --load "$REAL_DIR/layers/pkg-crypto-py"

echo "==> Building Layer: pkg-sqlmap (sqlmap)"
docker buildx build -t tooldock/real-pkg-sqlmap:local --load "$REAL_DIR/layers/pkg-sqlmap"

echo "==> Building Layer: rt-jdk21"
docker buildx build -t tooldock/real-rt-jdk21:local --load "$REAL_DIR/layers/rt-jdk21"

echo "==> Building Layer: pkg-jadx (jadx)"
docker buildx build -t tooldock/real-pkg-jadx:local --load "$REAL_DIR/layers/pkg-jadx"

echo "==> Building Pod: pod-re (radare2)"
docker buildx build -t tooldock/real-pod-re:local --load "$REAL_DIR/pods/pod-re"

echo "==> Building Pod: pod-pwn (native gdb + SYS_PTRACE + pwntools)"
docker buildx build -t tooldock/real-pod-pwn:local --load "$REAL_DIR/pods/pod-pwn"

echo "==> Building Pod: pod-net (nmap)"
docker buildx build -t tooldock/real-pod-net:local --load "$REAL_DIR/pods/pod-net"

echo "==> Building Pod: pod-browser (chromium)"
docker buildx build -t tooldock/real-pod-browser:local --load "$REAL_DIR/pods/pod-browser"

echo "==> Building Pod: pod-sage (SageMath + fpylll + numpy)"
docker buildx build -t tooldock/real-pod-sage:local --load "$REAL_DIR/pods/pod-sage"

echo "==> Building Blackbox Harness: codex"
docker buildx build -t tooldock/real-harness-codex:local --load "$REAL_DIR/harness-codex"

echo "==> All real-tools images built!"
