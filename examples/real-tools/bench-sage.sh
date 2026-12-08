#!/bin/sh
set -eu

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)"
REAL_DIR="$ROOT_DIR/examples/real-tools"
GEN_DIR="$REAL_DIR/generated-sage-bench"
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
    for line in res.stdout.strip().splitlines()[:6]:
        print(f"    stdout: {line}")
if res.returncode != 0 and res.stderr.strip():
    for line in res.stderr.strip().splitlines()[:6]:
        print(f"    stderr: {line}")
sys.exit(res.returncode)
PYEOF
}

echo "==> Image size:"
docker images tooldock/real-pod-sage:local --format '  {{.Repository}}:{{.Tag}}  {{.Size}}'

echo "==> 1. Render broker stack (0 static pods)"
"$TOOLDOCK_BIN" render -f "$REAL_DIR/tooldock.yaml" -o "$GEN_DIR" --with-broker --pods none >/dev/null
docker compose -f "$COMPOSE_FILE" down -v --remove-orphans >/dev/null 2>&1 || true
docker compose -f "$COMPOSE_FILE" up -d >/dev/null

for i in $(seq 1 30); do
  if docker compose -f "$COMPOSE_FILE" exec -T harness test -e /opt/tool-shims/bin/tooldock-mount; then
    break
  fi
  sleep 0.2
done

echo "==> 2. Benchmark self-service mount & SageMath execution latency"

# 1. Cold mount of pod-sage (create + start + tool-agent registration)
measure_ms "tooldock-mount sage (1st cold mount)" \
  docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'tooldock-mount sage'

# 2. First cold sage -c execution (LLL + fpylll + numpy + polynomial factoring)
measure_ms "sage -c (1st cold exec: LLL + fpylll + numpy + factor)" \
  docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc '
    sage -c "
import numpy as np
from fpylll import IntegerMatrix, LLL
A = IntegerMatrix.from_matrix([[1, 0, 100], [0, 1, 101], [0, 0, 102]])
LLL.reduction(A)
M = Matrix(ZZ, [[1, 1, 1], [1, 2, 4], [1, 3, 9]]).LLL()
R.<x> = PolynomialRing(ZZ)
f = factor(x^4 - 1)
print(\"SAGE_OK\", int(np.sum(np.array([1,2,3]))), A[0], M.det(), f)
"
  '

# 3. Second warm sage -c execution (same pod, page-cache warm)
measure_ms "sage -c (2nd warm exec: same mounted pod)" \
  docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc '
    sage -c "
from fpylll import IntegerMatrix, LLL
A = IntegerMatrix.from_matrix([[1, 0, 100], [0, 1, 101], [0, 0, 102]])
LLL.reduction(A)
print(\"WARM_OK\", A[0])
"
  '

# 4. Warm sage-python lightweight invocation
measure_ms "sage-python -c (direct python + fpylll, bypassing sage preparser)" \
  docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc '
    sage-python -c "from fpylll import IntegerMatrix, LLL; import numpy as np; A=IntegerMatrix.from_matrix([[1,0,100],[0,1,101]]); LLL.reduction(A); print(\"PY_OK\", A[0], np.__version__)"
  '

# 5. Unmount sage
measure_ms "tooldock-unmount sage" \
  docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'tooldock-unmount sage'

# 6. Re-mount sage (2nd mount after unmount)
measure_ms "tooldock-mount sage (2nd remount)" \
  docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'tooldock-mount sage'

# 7. Compare against lightweight pod-crypto mount for reference
measure_ms "tooldock-mount crypto (lightweight bare debian + 2 DAG layers)" \
  docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'tooldock-mount crypto'

measure_ms "tooldock-mount browser (Chromium CDP daemon + ready_cmd)" \
  docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'tooldock-mount browser'

echo "==> Done!"
