#!/bin/sh
set -eu

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)"
POC_DIR="$ROOT_DIR/examples/poc"
GEN_DIR="$POC_DIR/generated-lazy"
COMPOSE_FILE="$GEN_DIR/docker-compose.generated.yml"
TOOLDOCK_BIN="$ROOT_DIR/bin/tooldock"

pass() { printf '[PASS] %s\n' "$1"; }
fail() { printf '[FAIL] %s\n' "$1" >&2; exit 1; }

assert_eq() {
  if [ "$1" != "$2" ]; then
    printf '  expected: %s\n  actual  : %s\n' "$2" "$1" >&2
    fail "$3"
  fi
  pass "$3"
}

assert_contains() {
  case "$1" in
    *"$2"*) pass "$3" ;;
    *)
      printf '  expected substring: %s\n  actual output     : %s\n' "$2" "$1" >&2
      fail "$3"
      ;;
  esac
}

cleanup() {
  if [ -f "$COMPOSE_FILE" ]; then
    docker compose -f "$COMPOSE_FILE" down -v --remove-orphans >/dev/null 2>&1 || true
  fi
  for cid in $(docker ps -aq --filter label=tooldock.project=tooldock-poc --filter label=tooldock.managed=true); do
    docker rm -f "$cid" >/dev/null 2>&1 || true
  done
  rm -rf "$GEN_DIR"
}
trap cleanup EXIT

echo "==> 1. Render PoC with --lazy --idle-timeout 4 (0 static pods)"
"$TOOLDOCK_BIN" render -f "$POC_DIR/tooldock.yaml" -o "$GEN_DIR" --lazy --idle-timeout 4
docker compose -f "$COMPOSE_FILE" down -v --remove-orphans >/dev/null 2>&1 || true
docker compose -f "$COMPOSE_FILE" up -d >/dev/null

for i in $(seq 1 30); do
  if docker compose -f "$COMPOSE_FILE" exec -T harness test -e /opt/tool-shims/bin/alpha-transform; then
    break
  fi
  sleep 0.2
done

echo "==> 2. Verify 0 tool containers running yet, while all lazy shims & toolrun --list are ready"
dyn_cnt="$(docker ps -q --filter label=tooldock.project=tooldock-poc --filter label=tooldock.managed=true | wc -l | tr -d '[:space:]')"
assert_eq "$dyn_cnt" "0" "0 dynamic tool containers running before first call"
list_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'toolrun --list')"
assert_contains "$list_out" "[lazy   ]" "toolrun --list advertises lazy pods before cold-start"

echo "==> 3. Transparent cold-start multi-pod Unix pipeline (wakes BOTH alpha & beta silently!)"
pipe_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'printf "cold-pipe\n" | alpha-transform | beta-wrap')"
assert_eq "$pipe_out" "<B2>[alpha:A1:base-v1(shared-base)] COLD-PIPE</B2>" "Multi-pod pipeline transparently cold-started alpha & beta with zero stdout pollution"

echo "==> 4. Transparent cold-start of heterogeneous linux/amd64 pod & stateful daemon pod"
x86_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'x86-uname')"
assert_eq "$x86_out" "x86_64" "linux/amd64 pod transparently cold-started on first call"
c1="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'counter inc')"
c2="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'counter inc')"
assert_eq "$c1,$c2" "1,2" "Stateful daemon pod cold-started cleanly and stayed warm for 2nd call"

echo "==> 5. Verify idle auto-reclaim after idle_timeout=4s and transparent re-wake"
sleep 7
reaped_cnt="$(docker ps -q --filter label=tooldock.project=tooldock-poc --filter label=tooldock.managed=true | wc -l | tr -d '[:space:]')"
assert_eq "$reaped_cnt" "0" "All idle dynamic pods automatically reaped after 4s idle timeout"

if ! docker compose -f "$COMPOSE_FILE" exec -T harness test -e /opt/tool-shims/bin/alpha-transform; then
  fail "alpha-transform lazy shim should still remain after idle reap"
fi
pass "Lazy shims preserved after idle auto-reclaim"

rewake_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'printf "rewake\n" | alpha-transform')"
assert_eq "$rewake_out" "[alpha:A1:base-v1(shared-base)] REWAKE" "Pod transparently re-woke on next call after idle reclaim"

echo "==> 6. Verify cold-start interactive TTY on idle/unmounted pod via toolrun"
docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'tooldock-unmount alpha' >/dev/null
tty_out="$(python3 - "$COMPOSE_FILE" << 'PYEOF'
import fcntl, os, pty, select, struct, sys, termios, time
compose_file = sys.argv[1]
pid, fd = pty.fork()
if pid == 0:
    os.execvp("docker", [
        "docker", "compose", "-f", compose_file, "exec", "-t", "harness",
        "toolrun", "alpha", "sh", "-c", 'printf "LAZY_TTY=%s SIZE=%s\n" "$(tty)" "$(stty size)"'
    ])
fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", 25, 90, 0, 0))
buf = b""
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
_, status = os.waitpid(pid, 0)
os.close(fd)
print(buf.decode("utf-8", errors="replace"))
sys.exit(os.waitstatus_to_exitcode(status))
PYEOF
)"
assert_contains "$tty_out" "LAZY_TTY=/dev/pts/" "Transparent cold-start via toolrun works in interactive TTY mode"
assert_contains "$tty_out" "SIZE=25 90"         "Cold-started TTY preserves exact window size (25x90)"

echo ""
echo "ALL TRANSPARENT COLD-START + IDLE-RECLAIM POC CHECKS PASSED!"
