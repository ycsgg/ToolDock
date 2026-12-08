#!/bin/sh
set -eu

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)"
POC_DIR="$ROOT_DIR/examples/poc"
GEN_DIR="$POC_DIR/generated-hardening"
SPEC_FILE="$GEN_DIR/tooldock-hardening.yaml"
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
  "$TOOLDOCK_BIN" down -o "$GEN_DIR" -v >/dev/null 2>&1 || true
  for cid in $(docker ps -aq --filter label=tooldock.project=tooldock-hardening --filter label=tooldock.managed=true); do
    docker rm -f "$cid" >/dev/null 2>&1 || true
  done
  rm -rf "$GEN_DIR"
}
trap cleanup EXIT

mkdir -p "$GEN_DIR"

cat > "$SPEC_FILE" << EOF
version: 1
project: tooldock-hardening

workspace:
  mount_path: /workspace
  uid: 1000
  gid: 1000

toolbus:
  image: tooldock/toolbus:local
  socket_dir: /run/toolbus
  shim_dir: /opt/tool-shims/bin
  broker:
    enabled: true

layers:
  layer-base:
    image: tooldock/poc-layer-base:local
    mount_target: /opt/layers/base
    env:
      prepend:
        PATH: /opt/layers/base/bin

pods:
  alpha:
    image: alpine:3.21
    autostart: false
    requires: [layer-base]
    exports:
      - name: write-owned
        bin: /bin/sh
        prepend_args: ["-c", "touch /workspace/owned.txt && printf '%s:%s home_rw=%s\\n' \"\$(id -u)\" \"\$(id -g)\" \"\$(touch \"\$HOME/ok\" && echo yes)\""]
        summary: "Write file in /workspace and report uid:gid + writable HOME"
      - name: slow-cmd
        bin: /bin/sh
        prepend_args: ["-c", "sleep 30"]
        summary: "Sleep for timeout test"

harness:
  image: alpine:3.21
  command: ["sleep", "infinity"]
EOF

echo "==> 1. Test unified CLI: tooldock up (with broker enabled, lazy OFF by default)"
"$TOOLDOCK_BIN" up -f "$SPEC_FILE" -o "$GEN_DIR"

for i in $(seq 1 30); do
  if docker compose -f "$GEN_DIR/docker-compose.generated.yml" exec -T harness test -e /opt/tool-shims/bin/tooldock-mount; then
    break
  fi
  sleep 0.2
done
pass "tooldock up launched broker + harness in one command"

echo "==> 2. Verify lazy cold-start is OFF by default"
if docker compose -f "$GEN_DIR/docker-compose.generated.yml" exec -T harness test -e /run/toolbus/lazy.json; then
  fail "lazy.json should NOT exist when lazy is not enabled"
fi
if docker compose -f "$GEN_DIR/docker-compose.generated.yml" exec -T harness test -e /opt/tool-shims/bin/write-owned; then
  fail "write-owned shim should NOT be pre-created when lazy is OFF"
fi
pass "Transparent cold-start is disabled by default"

echo "==> 3. Verify Harness /run/toolbus is strictly read-only (:ro) while sockets work"
ro_err="$(docker compose -f "$GEN_DIR/docker-compose.generated.yml" exec -T harness sh -lc 'touch /run/toolbus/tamper 2>&1 || true')"
assert_contains "$ro_err" "Read-only file system" "Harness cannot write/tamper /run/toolbus"

echo "==> 4. Mount alpha, verify UID/GID (1000:1000) alignment & writable HOME"
docker compose -f "$GEN_DIR/docker-compose.generated.yml" exec -T harness sh -lc 'TOOLBUS_CLIENT_ID=agent-a tooldock-mount alpha' >/dev/null
uid_out="$(docker compose -f "$GEN_DIR/docker-compose.generated.yml" exec -T harness sh -lc 'write-owned')"
assert_eq "$uid_out" "1000:1000 home_rw=yes" "Tool command executed as 1000:1000 with writable HOME"
owner="$(docker compose -f "$GEN_DIR/docker-compose.generated.yml" exec -T harness stat -c '%u:%g' /workspace/owned.txt)"
assert_eq "$owner" "1000:1000" "File written to /workspace is owned by 1000:1000 (not root)"

echo "==> 5. Verify command timeout control (toolrun --timeout & TOOLBUS_EXEC_TIMEOUT -> exit 124)"
set +e
t1_out="$(docker compose -f "$GEN_DIR/docker-compose.generated.yml" exec -T harness sh -lc 'toolrun --timeout 2s alpha sleep 30' 2>&1)"
t1_rc=$?
t2_out="$(docker compose -f "$GEN_DIR/docker-compose.generated.yml" exec -T harness sh -lc 'TOOLBUS_EXEC_TIMEOUT=2 slow-cmd' 2>&1)"
t2_rc=$?
set -e
assert_eq "$t1_rc" "124" "toolrun --timeout 2s returned exit code 124"
assert_contains "$t1_out" "timed out after 2s" "toolrun --timeout printed clear timeout message"
assert_eq "$t2_rc" "124" "TOOLBUS_EXEC_TIMEOUT=2 returned exit code 124"
assert_contains "$t2_out" "timed out after 2s" "TOOLBUS_EXEC_TIMEOUT printed clear timeout message"

echo "==> 6. Verify Broker lease persistence across broker container restart"
docker compose -f "$GEN_DIR/docker-compose.generated.yml" exec -T harness sh -lc 'TOOLBUS_CLIENT_ID=agent-b tooldock-mount alpha' >/dev/null
docker restart tooldock-hardening-tooldock-broker-1 >/dev/null
for i in $(seq 1 30); do
  if docker compose -f "$GEN_DIR/docker-compose.generated.yml" exec -T harness test -S /run/toolbus/broker.sock; then
    break
  fi
  sleep 0.2
done
rel_out="$(docker compose -f "$GEN_DIR/docker-compose.generated.yml" exec -T harness sh -lc 'TOOLBUS_CLIENT_ID=agent-a tooldock-unmount alpha')"
assert_contains "$rel_out" "still held by: agent-b" "Shared leases persisted across broker restart"

echo "==> 7. Verify unified CLI: tooldock status & tooldock logs & tooldock down"
status_out="$("$TOOLDOCK_BIN" status -o "$GEN_DIR")"
assert_contains "$status_out" "tooldock-hardening-dyn-alpha" "tooldock status shows broker-managed dynamic pods"
logs_out="$("$TOOLDOCK_BIN" logs -o "$GEN_DIR" --tail 5 tooldock-broker 2>&1)"
assert_contains "$logs_out" "tool-broker: ready" "tooldock logs streams broker logs"
"$TOOLDOCK_BIN" down -o "$GEN_DIR" -v >/dev/null
leftover="$(docker ps -aq --filter label=tooldock.project=tooldock-hardening --filter label=tooldock.managed=true)"
assert_eq "$leftover" "" "tooldock down cleanly removed broker and dynamic pods"

echo ""
echo "ALL 7 HARDENING & CLI CHECKS PASSED!"
