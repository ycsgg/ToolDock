#!/bin/sh
set -eu

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)"
POC_DIR="$ROOT_DIR/examples/poc"
GEN_DIR="$POC_DIR/generated-multi"
WS_ROOT="$POC_DIR/workspaces-multi"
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
  docker rm -f tooldock-multi-harness-a tooldock-multi-harness-b >/dev/null 2>&1 || true
  if [ -f "$COMPOSE_FILE" ]; then
    "$TOOLDOCK_BIN" down -o "$GEN_DIR" -v >/dev/null 2>&1 || true
  fi
  for cid in $(docker ps -aq --filter label=tooldock.project=tooldock-multi --filter label=tooldock.managed=true); do
    docker rm -f "$cid" >/dev/null 2>&1 || true
  done
  docker volume rm tooldock-multi-toolbus-bus tooldock-multi-toolbus-shims >/dev/null 2>&1 || true
  rm -rf "$GEN_DIR" "$WS_ROOT"
}
trap cleanup EXIT

echo "==> 1. Render shared ToolDock pool (0 static pods, lazy broker enabled)"
mkdir -p "$WS_ROOT/agent-a" "$WS_ROOT/agent-b"
"$TOOLDOCK_BIN" render -f "$POC_DIR/tooldock-multi.yaml" -o "$GEN_DIR" --no-harness
docker compose -f "$COMPOSE_FILE" down -v --remove-orphans >/dev/null 2>&1 || true
docker compose -f "$COMPOSE_FILE" up -d >/dev/null

echo "==> 2. Attach 2 independent blackbox Harness containers (agent-a & agent-b) to the SAME ToolDock pool"
for agent in agent-a agent-b; do
  docker run -d --name "tooldock-multi-harness-${agent#agent-}" \
    --network tooldock-multi_default \
    -w "/workspaces/$agent" \
    -e "TOOLBUS_CLIENT_ID=$agent" \
    -e "TOOLBUS_SOCKET_DIR=/run/toolbus" \
    -e "PATH=/opt/tool-shims/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" \
    -v "$WS_ROOT/$agent:/workspaces/$agent" \
    -v tooldock-multi-toolbus-bus:/run/toolbus:ro \
    -v tooldock-multi-toolbus-shims:/opt/tool-shims/bin:ro \
    -v "$GEN_DIR/tooldock-profile.sh:/etc/profile.d/tooldock.sh:ro" \
    alpine:3.21 sleep infinity >/dev/null
done

for i in $(seq 1 30); do
  if docker exec tooldock-multi-harness-a test -e /opt/tool-shims/bin/alpha-transform; then
    break
  fi
  sleep 0.2
done
pass "2 independent Harness containers attached to 1 shared ToolDock pool"

echo "==> 3. Verify shared Pod reuse + subdir workspace isolation (ONLY 1 pod-alpha container)"
out_a="$(docker exec tooldock-multi-harness-a sh -lc 'printf "from-a\n" > msg.txt && alpha-transform msg.txt')"
out_b="$(docker exec tooldock-multi-harness-b sh -lc 'printf "from-b\n" > msg.txt && alpha-transform msg.txt')"
assert_eq "$out_a" "[alpha:A1:base-v1(shared-base)] FROM-A" "agent-a transformed /workspaces/agent-a/msg.txt"
assert_eq "$out_b" "[alpha:A1:base-v1(shared-base)] FROM-B" "agent-b transformed /workspaces/agent-b/msg.txt without collision"

alpha_cnt="$(docker ps -q --filter label=tooldock.project=tooldock-multi --filter label=tooldock.base_pod=alpha | wc -l | tr -d '[:space:]')"
assert_eq "$alpha_cnt" "1" "Both agents share exactly 1 running pod-alpha container"

echo "==> 4. Verify per-client TMPDIR isolation inside shared pod-alpha"
tmp_a="$(docker exec tooldock-multi-harness-a sh -lc 'show-tmpdir')"
tmp_b="$(docker exec tooldock-multi-harness-b sh -lc 'show-tmpdir')"
assert_eq "$tmp_a" "/tmp/tooldock-agent-a" "agent-a received isolated TMPDIR"
assert_eq "$tmp_b" "/tmp/tooldock-agent-b" "agent-b received isolated TMPDIR"

echo "==> 5. Verify exclusive stateful Daemon Pod isolation (2 separate containers, same command name)"
ca1="$(docker exec tooldock-multi-harness-a sh -lc 'counter inc')"
ca2="$(docker exec tooldock-multi-harness-a sh -lc 'counter inc')"
cb1="$(docker exec tooldock-multi-harness-b sh -lc 'counter inc')"
assert_eq "$ca1,$ca2,$cb1" "1,2,1" "Exclusive daemon state isolated: agent-a=2, agent-b=1"

daemon_cnt="$(docker ps -q --filter label=tooldock.project=tooldock-multi --filter label=tooldock.base_pod=daemon | wc -l | tr -d '[:space:]')"
assert_eq "$daemon_cnt" "2" "Broker created 2 isolated exclusive daemon containers (one per agent)"

echo "==> 6. Verify client-scoped toolrun --list hides other client's exclusive instance"
list_a="$(docker exec tooldock-multi-harness-a sh -lc 'toolrun --list')"
case "$list_a" in
  *agent-b*) fail "agent-a should NOT see agent-b's exclusive pod instance" ;;
  *) pass "agent-a toolrun --list hides agent-b's exclusive instance" ;;
esac

echo "==> 7. Verify shared Pod lease refcount prevents premature unmount"
docker exec tooldock-multi-harness-a sh -lc 'tooldock-mount alpha' >/dev/null
docker exec tooldock-multi-harness-b sh -lc 'tooldock-mount alpha' >/dev/null
rel_out="$(docker exec tooldock-multi-harness-a sh -lc 'tooldock-unmount alpha')"
assert_contains "$rel_out" "still held by: agent-b" "agent-a unmount only released its lease while agent-b still holds alpha"
still_b="$(docker exec tooldock-multi-harness-b sh -lc 'printf "still-alive\n" | alpha-transform')"
assert_eq "$still_b" "[alpha:A1:base-v1(shared-base)] STILL-ALIVE" "Shared pod-alpha stayed alive for agent-b"

final_u="$(docker exec tooldock-multi-harness-b sh -lc 'tooldock-unmount alpha')"
assert_contains "$final_u" "unmounted: alpha" "Last lease holder unmounting actually stopped shared pod-alpha"

echo "==> 8. Verify exclusive Pod unmount only stops caller's own container"
ua_d="$(docker exec tooldock-multi-harness-a sh -lc 'tooldock-unmount daemon')"
assert_contains "$ua_d" "unmounted: daemon" "agent-a unmounted its exclusive daemon"
cb_after="$(docker exec tooldock-multi-harness-b sh -lc 'counter get')"
assert_eq "$cb_after" "1" "agent-b's exclusive daemon remained completely unaffected (count=1)"

echo ""
echo "ALL 8 MULTI-INSTANCE SHARING CHECKS PASSED!"
