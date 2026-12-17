#!/bin/sh
set -eu

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)"
REAL_DIR="$ROOT_DIR/examples/real-tools"
GEN_DIR="$REAL_DIR/generated-lazy-sage"
COMPOSE_FILE="$GEN_DIR/docker-compose.generated.yml"
TOOLDOCK_BIN="$ROOT_DIR/bin/tooldock"

cleanup() {
  if [ -f "$COMPOSE_FILE" ]; then
    docker compose -f "$COMPOSE_FILE" down -v --remove-orphans >/dev/null 2>&1 || true
  fi
  for cid in $(docker ps -aq --filter label=tooldock.project=tooldock-real --filter label=tooldock.managed=true); do
    docker rm -f "$cid" >/dev/null 2>&1 || true
  done
  rm -rf "$GEN_DIR"
}
trap cleanup EXIT

measure_ms() {
  label="$1"
  shift
  python3 - "$label" "$@" << 'PYEOF'
import subprocess, sys, time
label = sys.argv[1]
cmd = sys.argv[2:]
t0 = time.perf_counter()
res = subprocess.run(cmd, capture_output=True, text=True)
dt_ms = (time.perf_counter() - t0) * 1000.0
print(f"[{dt_ms:7.1f} ms] {label} (rc={res.returncode})")
if res.stdout.strip():
    for line in res.stdout.strip().splitlines()[:4]:
        print(f"    stdout: {line}")
if res.returncode != 0 and res.stderr.strip():
    for line in res.stderr.strip().splitlines()[:6]:
        print(f"    stderr: {line}")
sys.exit(res.returncode)
PYEOF
}

echo "==> 1. Render real-tools with --pods sage,browser --layers pkg-crypto-py --lazy (0 static tool pods!)"
"$TOOLDOCK_BIN" render -f "$REAL_DIR/tooldock.yaml" -o "$GEN_DIR" --pods sage,browser --layers pkg-crypto-py --lazy >/dev/null
docker compose -f "$COMPOSE_FILE" down -v --remove-orphans >/dev/null 2>&1 || true
docker compose -f "$COMPOSE_FILE" up -d >/dev/null

for i in $(seq 1 30); do
  if docker compose -f "$COMPOSE_FILE" exec -T harness test -e /opt/tool-shims/bin/sage; then
    break
  fi
  sleep 0.2
done

echo "==> 2. Verify 0 dynamic tool pods running before invoking lazy tools directly"
cnt="$(docker ps -q --filter label=tooldock.project=tooldock-real --filter label=tooldock.managed=true | wc -l | tr -d '[:space:]')"
echo "    running dynamic tool pods = $cnt"
[ "$cnt" = "0" ] || { echo "Expected 0 running dynamic pods"; exit 1; }

echo "==> 3. Invoke sage, python3 (pkg-crypto-py), and browser-cdp DIRECTLY (zero manual tooldock-mount!)"
measure_ms "1st cold direct 'sage -c' (auto-wakes SageMath 10.10 pod + runs LLL)" \
  docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc \
  'sage -c "from fpylll import IntegerMatrix, LLL; A=IntegerMatrix.from_matrix([[1,0,100],[0,1,101]]); LLL.reduction(A); print(\"LAZY_SAGE_OK\", A[0])"'

measure_ms "2nd warm direct 'sage -c' (direct UDS, zero broker hop)" \
  docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc \
  'sage -c "print(\"WARM_SAGE_OK\", factor(2^32 + 1))"'

measure_ms "python3 -c (bare debian py-tools + rt-python312 + pkg-crypto-py)" \
  docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc \
  'python3 -c "import z3, numpy as np; print(\"LAZY_CRYPTO_OK\", np.__version__)"'

measure_ms "1st cold direct 'browser-cdp' (auto-wakes Chromium CDP daemon + ready_cmd)" \
  docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'browser-cdp | head -n 3'

echo "==> ALL REAL-TOOLS TRANSPARENT COLD-START CHECKS PASSED!"
