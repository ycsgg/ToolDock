#!/bin/sh
set -eu

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)"
POC_DIR="$ROOT_DIR/examples/poc"
GEN_DIR="$POC_DIR/generated"
COMPOSE_FILE="$GEN_DIR/docker-compose.generated.yml"
TOOLDOCK_BIN="$ROOT_DIR/bin/tooldock"

pass() { printf '[PASS] %s\n' "$1"; }
fail() { printf '[FAIL] %s\n' "$1" >&2; exit 1; }

assert_eq() {
  actual="$1"
  expected="$2"
  label="$3"
  if [ "$actual" != "$expected" ]; then
    printf '  expected: %s\n  actual  : %s\n' "$expected" "$actual" >&2
    fail "$label"
  fi
  pass "$label"
}

assert_contains() {
  haystack="$1"
  needle="$2"
  label="$3"
  case "$haystack" in
    *"$needle"*) pass "$label" ;;
    *)
      printf '  expected substring: %s\n  actual output     : %s\n' "$needle" "$haystack" >&2
      fail "$label"
      ;;
  esac
}

cleanup() {
  if [ -f "$COMPOSE_FILE" ]; then
    docker compose -f "$COMPOSE_FILE" down -v --remove-orphans >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

if [ ! -x "$TOOLDOCK_BIN" ]; then
  fail "missing $TOOLDOCK_BIN (run 'make build' first)"
fi

echo "==> 1. Build 3 tiny read-only DAG layer fixture images"
docker buildx build -t tooldock/poc-layer-base:local  --load "$POC_DIR/layers/layer-base"  >/dev/null
docker buildx build -t tooldock/poc-layer-alpha:local --load "$POC_DIR/layers/layer-alpha" >/dev/null
docker buildx build -t tooldock/poc-layer-beta:local  --load "$POC_DIR/layers/layer-beta"  >/dev/null
pass "Built 3 scratch DAG layer images"

echo "==> 2. Validate, inspect DAG graph, and render Compose + configs"
"$TOOLDOCK_BIN" validate -f "$POC_DIR/tooldock.yaml"
"$TOOLDOCK_BIN" graph    -f "$POC_DIR/tooldock.yaml"
"$TOOLDOCK_BIN" render   -f "$POC_DIR/tooldock.yaml" -o "$GEN_DIR"
pass "tooldock validate / graph / render succeeded"

echo "==> 3. Start ToolDock pods and unmodified blackbox harness"
docker compose -f "$COMPOSE_FILE" down -v --remove-orphans >/dev/null 2>&1 || true
docker compose -f "$COMPOSE_FILE" up -d

# Wait until all 4 pods have registered on ToolBus
echo "==> Waiting for all 4 pods to register on ToolBus..."
ready=0
for i in $(seq 1 40); do
  count="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -c 'ls /run/toolbus/registry/*.json 2>/dev/null | wc -l' | tr -d '[:space:]')"
  if [ "$count" = "4" ]; then
    ready=1
    break
  fi
  sleep 0.5
done
if [ "$ready" != "1" ]; then
  docker compose -f "$COMPOSE_FILE" logs
  fail "Timed out waiting for all 4 pods to register"
fi
pass "All 4 pods registered on ToolBus"

echo "==> 4. Verify live discovery & login-shell PATH persistence (/etc/profile.d/tooldock.sh)"
if ! login_which="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'command -v toolrun' 2>&1)"; then
  echo "--- DIAGNOSTICS (verify.sh check 4 failed: $login_which) ---" >&2
  docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'echo "PATH=$PATH"; ls -la /etc/profile.d /opt/tool-shims/bin /run/toolbus /run/toolbus/registry; cat /etc/profile.d/tooldock.sh 2>&1' >&2 || true
  docker compose -f "$COMPOSE_FILE" logs >&2 || true
  fail "Login shell (sh -lc) could not find toolrun"
fi
assert_eq "$login_which" "/opt/tool-shims/bin/toolrun" "Login shell (sh -lc) preserves /opt/tool-shims/bin on PATH"
list_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness toolrun --list)"
assert_contains "$list_out" "alpha-transform" "toolrun --list shows alpha-transform"
assert_contains "$list_out" "x86-uname"       "toolrun --list shows x86-uname"
assert_contains "$list_out" "counter"         "toolrun --list shows counter"
cat_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness cat /run/toolbus/catalog.json)"
assert_contains "$cat_out" '"name": "beta-wrap"' "Live /run/toolbus/catalog.json exposes tools for gateway"

echo "==> 5. Verify Diamond DAG layer sharing & topological env merge"
info_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness base-info)"
assert_contains "$info_out" "tag=base-v1(shared-base)" "Shared layer-base library & env available in pod-alpha"
assert_contains "$info_out" "order=alpha:base"         "Topological env prepend order: alpha precedes base"

echo "==> 6. Verify multi-pod transparent Unix pipeline (SCM_RIGHTS zero-copy)"
pipe_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -c 'printf "hello\nworld\n" | alpha-transform | beta-wrap')"
expected_pipe='<B2>[alpha:A1:base-v1(shared-base)] HELLO</B2>
<B2>[alpha:A1:base-v1(shared-base)] WORLD</B2>'
assert_eq "$pipe_out" "$expected_pipe" "Transparent pipeline Harness -> pod-alpha -> pod-beta"

echo "==> 7. Verify shared /workspace path & cwd consistency"
ws_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -c 'mkdir -p /workspace/sub && cd /workspace/sub && printf "file-data\n" > in.txt && alpha-transform in.txt')"
assert_eq "$ws_out" "[alpha:A1:base-v1(shared-base)] FILE-DATA" "Relative path in subdirectory resolves identically across containers"

echo "==> 8. Verify secret isolation & allowlist env forwarding"
env_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness alpha-env-check)"
assert_eq "$env_out" "SECRET= ALLOWED=allowed-value-ok CHAIN=alpha" "Secret env stripped; allowlisted env forwarded; TOOLBUS_CHAIN tracked"

echo "==> 9. Verify exact exit code propagation"
set +e
docker compose -f "$COMPOSE_FILE" exec -T harness alpha-exit 42
rc=$?
set -e
assert_eq "$rc" "42" "Exact exit code 42 propagated from pod-alpha to Harness"

echo "==> 10. Verify SIGINT forwarding to remote process group"
sig_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -c '
  alpha-sleep > /tmp/sig.out &
  pid=$!
  for _ in $(seq 1 30); do
    grep -q READY /tmp/sig.out 2>/dev/null && break
    sleep 0.1
  done
  kill -INT "$pid"
  wait "$pid" || true
  cat /tmp/sig.out
')"
assert_contains "$sig_out" "CAUGHT_INT" "SIGINT delivered cleanly to remote process in pod-alpha"

echo "==> 11. Verify heterogeneous architecture pod (linux/amd64) & cross-arch mesh"
x86_arch="$(docker compose -f "$COMPOSE_FILE" exec -T harness x86-uname)"
assert_eq "$x86_arch" "x86_64" "linux/amd64 pod transparently returns x86_64"
x86_mesh="$(docker compose -f "$COMPOSE_FILE" exec -T harness x86-call-alpha)"
assert_eq "$x86_mesh" "[alpha:A1:base-v1(shared-base)] FROM-X86" "Cross-pod mesh: linux/amd64 pod transparently calls native-arch pod-alpha"

echo "==> 12. Verify cross-pod mesh & loop protection (TOOLBUS_CHAIN)"
mesh_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness alpha-call-beta)"
assert_eq "$mesh_out" "<B2>from-alpha</B2>" "Cross-pod mesh: pod-alpha transparently invokes pod-beta"

set +e
loop_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness alpha-loop 2>&1)"
loop_rc=$?
set -e
assert_eq "$loop_rc" "125" "Loop detection exits with code 125"
assert_contains "$loop_out" "loop detected" "Loop detection reports cycle chain"

echo "==> 13. Verify stateful Daemon pod"
c1="$(docker compose -f "$COMPOSE_FILE" exec -T harness counter inc)"
c2="$(docker compose -f "$COMPOSE_FILE" exec -T harness counter inc)"
c3="$(docker compose -f "$COMPOSE_FILE" exec -T harness counter get)"
assert_eq "$c1,$c2,$c3" "1,2,2" "Stateful daemon retains in-memory counter across CLI calls"

echo "==> 14. Verify explicit toolrun fallback for unexported command"
raw_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness toolrun alpha echo raw-ok)"
assert_eq "$raw_out" "raw-ok" "Explicit toolrun <pod> <cmd> executes arbitrary command in pod"

echo "==> 15. Verify interactive TTY mode (PTY allocation, window size, interactive I/O)"
tty_out="$(python3 - "$COMPOSE_FILE" << 'PYEOF'
import fcntl, os, pty, select, struct, sys, termios, time

compose_file = sys.argv[1]
pid, fd = pty.fork()
if pid == 0:
    os.execvp("docker", [
        "docker", "compose", "-f", compose_file, "exec", "-t", "harness",
        "toolrun", "alpha", "sh", "-c",
        'printf "TTY=%s SIZE=%s\n" "$(tty)" "$(stty size)"; read -r line; printf "ECHO=%s\n" "$line"'
    ])

# Set distinctive PTY size (33 rows x 111 cols) before command reads it
fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", 33, 111, 0, 0))
buf = b""
sent = False
deadline = time.time() + 15
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.2)
    if r:
        try:
            chunk = os.read(fd, 4096)
            if not chunk:
                break
            buf += chunk
        except OSError:
            break
    if not sent and b"SIZE=" in buf:
        os.write(fd, b"interactive-hello\n")
        sent = True
    if b"ECHO=interactive-hello" in buf:
        break
_, status = os.waitpid(pid, 0)
os.close(fd)
print(buf.decode("utf-8", errors="replace"))
sys.exit(os.waitstatus_to_exitcode(status))
PYEOF
)"
assert_contains "$tty_out" "TTY=/dev/pts/"         "Interactive TTY allocates real remote PTY in pod-alpha"
assert_contains "$tty_out" "SIZE=33 111"           "Interactive TTY propagates exact window size (33x111)"
assert_contains "$tty_out" "ECHO=interactive-hello" "Interactive TTY round-trips stdin/stdout cleanly"

echo "==> 16. Verify live hot-unplug & hot-replug (shim + catalog auto-sync)"
docker compose -f "$COMPOSE_FILE" stop pod-beta >/dev/null
sleep 1
if docker compose -f "$COMPOSE_FILE" exec -T harness test -e /opt/tool-shims/bin/beta-wrap; then
  fail "beta-wrap shim should be removed after stopping pod-beta"
fi
cat_after_stop="$(docker compose -f "$COMPOSE_FILE" exec -T harness cat /run/toolbus/catalog.json)"
case "$cat_after_stop" in
  *'"beta-wrap"'*) fail "beta-wrap should disappear from live catalog.json after stop" ;;
  *) pass "Stopping pod-beta removed beta-wrap shim and updated catalog.json" ;;
esac

docker compose -f "$COMPOSE_FILE" start pod-beta >/dev/null
for i in $(seq 1 20); do
  if docker compose -f "$COMPOSE_FILE" exec -T harness test -e /opt/tool-shims/bin/beta-wrap; then
    break
  fi
  sleep 0.3
done
replug_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -c 'printf "back\n" | beta-wrap')"
assert_eq "$replug_out" "<B2>back</B2>" "Restarting pod-beta restored beta-wrap shim and execution"

echo ""
echo "ALL 16 POC CHECKS PASSED!"
