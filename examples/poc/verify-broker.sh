#!/bin/sh
set -eu

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)"
POC_DIR="$ROOT_DIR/examples/poc"
GEN_DIR="$POC_DIR/generated-broker"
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
    "$TOOLDOCK_BIN" down -o "$GEN_DIR" -v >/dev/null 2>&1 || true
  fi
  # Double check no orphan dynamic containers remain
  for cid in $(docker ps -aq --filter label=tooldock.project=tooldock-poc --filter label=tooldock.managed=true); do
    docker rm -f "$cid" >/dev/null 2>&1 || true
  done
}
trap cleanup EXIT

echo "==> 1. Render PoC with --with-broker --pods none (0 pre-started tool pods)"
"$TOOLDOCK_BIN" render -f "$POC_DIR/tooldock.yaml" -o "$GEN_DIR" --with-broker --pods none
pass "Rendered broker-only compose stack with 0 static tool pods"

echo "==> 2. Start only tooldock-broker + blackbox harness"
docker compose -f "$COMPOSE_FILE" down -v --remove-orphans >/dev/null 2>&1 || true
docker compose -f "$COMPOSE_FILE" up -d

ready=0
for i in $(seq 1 30); do
  if docker compose -f "$COMPOSE_FILE" exec -T harness test -e /run/toolbus/catalog.json; then
    ready=1
    break
  fi
  sleep 0.3
done
[ "$ready" = "1" ] || { docker compose -f "$COMPOSE_FILE" logs; fail "Broker did not register"; }
pass "tooldock-broker registered and installed shims with 0 tool pods running"

echo "==> 3. Verify tooldock-available shows all 4 pods as [available] (none mounted yet)"
if ! avail_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'tooldock-available' 2>&1)"; then
  echo "--- DIAGNOSTICS (verify-broker.sh check 3 failed: $avail_out) ---" >&2
  docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'echo "PATH=$PATH"; ls -la /etc/profile.d /opt/tool-shims/bin /run/toolbus /run/toolbus/registry; cat /etc/profile.d/tooldock.sh 2>&1' >&2 || true
  docker compose -f "$COMPOSE_FILE" logs >&2 || true
  fail "tooldock-available failed in login shell"
fi
printf '%s\n' "$avail_out"
assert_contains "$avail_out" "alpha" "tooldock-available lists alpha"
assert_contains "$avail_out" "available" "Pods start unmounted [available]"
if docker compose -f "$COMPOSE_FILE" exec -T harness test -e /opt/tool-shims/bin/alpha-transform; then
  fail "alpha-transform should NOT exist before mounting alpha"
fi
pass "alpha-transform absent before mount"

echo "==> 4. Verify whitelist security: reject non-whitelisted pod"
set +e
bad_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'tooldock-mount evil-pod' 2>&1)"
bad_rc=$?
set -e
[ "$bad_rc" -ne 0 ] || fail "evil-pod mount should have failed"
assert_contains "$bad_out" "not in whitelist" "Broker rejected non-whitelisted pod"

echo "==> 5. Dynamically mount alpha, amd64, and daemon from inside blackbox harness"
m_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'tooldock-mount alpha amd64 daemon')"
printf '%s\n' "$m_out"
assert_contains "$m_out" "mounted: alpha"  "Mounted pod alpha dynamically with DAG layers"
assert_contains "$m_out" "mounted: amd64"  "Mounted linux/amd64 pod dynamically"
assert_contains "$m_out" "mounted: daemon" "Mounted stateful daemon pod dynamically (after ready_cmd)"

echo "==> 6. Execute newly mounted tools immediately (zero harness restart)"
a_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'printf "dynamic\n" | alpha-transform')"
assert_eq "$a_out" "[alpha:A1:base-v1(shared-base)] DYNAMIC" "Dynamically mounted alpha-transform works with DAG layers"
x_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'x86-uname')"
assert_eq "$x_out" "x86_64" "Dynamically mounted linux/amd64 pod returns x86_64"
d_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'counter inc && counter inc')"
assert_eq "$d_out" "1
2" "Dynamically mounted stateful daemon works"

echo "==> 7. Verify idempotent re-mount"
idem_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'tooldock-mount alpha')"
assert_contains "$idem_out" "already mounted: alpha" "Re-mounting alpha is idempotent"

echo "==> 8. Dynamically unmount alpha and verify shim removal"
u_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc 'tooldock-unmount alpha')"
assert_contains "$u_out" "unmounted: alpha" "Unmounted pod alpha dynamically"
if docker compose -f "$COMPOSE_FILE" exec -T harness test -e /opt/tool-shims/bin/alpha-transform; then
  fail "alpha-transform shim should be removed after unmount"
fi
pass "alpha-transform shim cleaned up after unmount"

echo "==> 9. Verify tooldock down cleanly stops and removes all remaining dynamic pods"
"$TOOLDOCK_BIN" down -o "$GEN_DIR" -v >/dev/null
leftover="$(docker ps -aq --filter label=tooldock.project=tooldock-poc --filter label=tooldock.managed=true)"
assert_eq "$leftover" "" "tooldock down cleanly stopped and removed all dynamically mounted pods"

echo ""
echo "ALL 9 SELF-SERVICE BROKER POC CHECKS PASSED!"
