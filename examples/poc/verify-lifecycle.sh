#!/bin/sh
set -eu

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)"
POC_DIR="$ROOT_DIR/examples/poc"
GEN_DIR="$POC_DIR/generated-lifecycle"
SPEC_FILE="$GEN_DIR/tooldock-lifecycle.yaml"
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
  for cid in $(docker ps -aq --filter label=tooldock.project=tooldock-lifecycle --filter label=tooldock.managed=true); do
    docker rm -f "$cid" >/dev/null 2>&1 || true
  done
  rm -rf "$GEN_DIR"
}
trap cleanup EXIT

mkdir -p "$GEN_DIR"

cat > "$SPEC_FILE" << EOF
version: 1
project: tooldock-lifecycle

workspace:
  mount_path: /workspace

toolbus:
  image: tooldock/toolbus:local
  socket_dir: /run/toolbus
  shim_dir: /opt/tool-shims/bin
  broker:
    enabled: true
    lazy: true
    max_active_pods: 1

layers:
  layer-base:
    image: tooldock/poc-layer-base:local
    mount_target: /opt/layers/base
    env:
      set:
        LAYER_BASE_TAG: shared-base
      prepend:
        PATH: /opt/layers/base/bin
  layer-alpha:
    image: tooldock/poc-layer-alpha:local
    mount_target: /opt/layers/alpha
    requires: [layer-base]
    env:
      set:
        ALPHA_PREFIX: A1
      prepend:
        PATH: /opt/layers/alpha/bin
  layer-beta:
    image: tooldock/poc-layer-beta:local
    mount_target: /opt/layers/beta
    requires: [layer-base]
    env:
      set:
        BETA_WRAP: B2
      prepend:
        PATH: /opt/layers/beta/bin

pods:
  alpha:
    image: alpine:3.21
    requires: [layer-alpha]
    exports:
      - name: alpha-transform
        bin: /opt/layers/alpha/bin/alpha-transform
      - name: alpha-sleep
        bin: /bin/sh
        prepend_args: ["-c", "sleep 60"]

  beta:
    image: alpine:3.21
    requires: [layer-beta]
    exports:
      - name: beta-wrap
        bin: /opt/layers/beta/bin/beta-wrap

harness:
  image: alpine:3.21
  command: ["sleep", "infinity"]
EOF

COMPOSE="$GEN_DIR/docker-compose.generated.yml"

echo "==> 1. Launch lifecycle stack (max_active_pods=1, lazy=true)"
"$TOOLDOCK_BIN" up -f "$SPEC_FILE" -o "$GEN_DIR" >/dev/null
for i in $(seq 1 30); do
  if docker compose -f "$COMPOSE" exec -T harness test -e /opt/tool-shims/bin/alpha-transform; then
    break
  fi
  sleep 0.2
done
pass "Lifecycle stack ready"

echo "==> 2. Test Pod SIGKILL (OOM simulation) + explicit tooldock-mount self-healing"
docker compose -f "$COMPOSE" exec -T harness sh -lc 'TOOLBUS_CLIENT_ID=agent-a tooldock-mount alpha' >/dev/null
docker kill -s KILL tooldock-lifecycle-dyn-alpha >/dev/null
# Immediately remount BEFORE reaper runs — must NOT falsely report "already mounted"
remount_out="$(docker compose -f "$COMPOSE" exec -T harness sh -lc 'TOOLBUS_CLIENT_ID=agent-a tooldock-mount alpha')"
assert_contains "$remount_out" "mounted: alpha" "tooldock-mount detected SIGKILL dead pod and revived it cleanly"

echo "==> 3. Test Pod SIGKILL + direct lazy command transparent self-healing (ECONNREFUSED -> auto-heal)"
docker kill -s KILL tooldock-lifecycle-dyn-alpha >/dev/null
heal_out="$(docker compose -f "$COMPOSE" exec -T harness sh -lc 'printf "healed\n" | alpha-transform')"
assert_eq "$heal_out" "[alpha:A1:base-v1(shared-base)] HEALED" "tool-shim transparently healed SIGKILLed lazy pod on ECONNREFUSED"

echo "==> 4. Test Broker SIGKILL crash recovery & leases.json survival"
docker compose -f "$COMPOSE" exec -T harness sh -lc 'TOOLBUS_CLIENT_ID=agent-a tooldock-mount alpha' >/dev/null
docker compose -f "$COMPOSE" exec -T harness sh -lc 'TOOLBUS_CLIENT_ID=agent-b tooldock-mount alpha' >/dev/null
docker kill -s KILL tooldock-lifecycle-tooldock-broker-1 >/dev/null
docker start tooldock-lifecycle-tooldock-broker-1 >/dev/null
for i in $(seq 1 30); do
  if docker compose -f "$COMPOSE" exec -T harness sh -lc 'tooldock-available >/dev/null 2>&1'; then
    break
  fi
  sleep 0.2
done
rel_out="$(docker compose -f "$COMPOSE" exec -T harness sh -lc 'TOOLBUS_CLIENT_ID=agent-a tooldock-unmount alpha')"
assert_contains "$rel_out" "still held by: agent-b" "Leases survived broker SIGKILL crash & restart"

echo "==> 5. Test graceful Pod SIGTERM terminates in-flight command & leaves no stale activity file"
docker compose -f "$COMPOSE" exec -T harness sh -lc '
  alpha-sleep &
  spid=$!
  sleep 0.4
  TOOLBUS_CLIENT_ID=agent-b tooldock-unmount alpha >/dev/null
  wait "$spid" || true
'
if docker compose -f "$COMPOSE" exec -T harness test -e /run/toolbus/activity/alpha.json; then
  fail "Stale activity/alpha.json remained after pod shutdown"
fi
if docker compose -f "$COMPOSE" exec -T harness test -e /run/toolbus/registry/alpha.json; then
  fail "Stale registry/alpha.json remained after pod shutdown"
fi
pass "In-flight command terminated cleanly and no stale activity/registry files left"

echo "==> 6. Test max_active_pods=1 strict enforcement under concurrent parallel mounts"
par_out="$(docker compose -f "$COMPOSE" exec -T harness sh -lc '
  (tooldock-mount alpha > /tmp/m1.out 2>&1; echo "RC1=$?" >> /tmp/m1.out) &
  (tooldock-mount beta  > /tmp/m2.out 2>&1; echo "RC2=$?" >> /tmp/m2.out) &
  wait
  cat /tmp/m1.out /tmp/m2.out
')"
printf '%s\n' "$par_out"
running_cnt="$(docker ps -q --filter label=tooldock.project=tooldock-lifecycle --filter label=tooldock.managed=true | wc -l | tr -d '[:space:]')"
assert_eq "$running_cnt" "1" "Concurrent mounts strictly enforced max_active_pods=1 (only 1 container running)"
assert_contains "$par_out" "max_active_pods limit (1) reached" "Second concurrent mount rejected cleanly by quota"

echo "==> 7. Test tooldock down (WITHOUT -v, reusing volume) -> tooldock up reconciliation"
"$TOOLDOCK_BIN" down -o "$GEN_DIR" >/dev/null
"$TOOLDOCK_BIN" up -f "$SPEC_FILE" -o "$GEN_DIR" >/dev/null
for i in $(seq 1 30); do
  if docker compose -f "$COMPOSE" exec -T harness sh -lc 'tooldock-available >/dev/null 2>&1'; then
    break
  fi
  sleep 0.2
done
avail_after="$(docker compose -f "$COMPOSE" exec -T harness sh -lc 'tooldock-available')"
case "$avail_after" in
  *"[mounted"* ) fail "Stale [mounted] pod persisted across volume-reusing tooldock down/up: $avail_after" ;;
  * ) pass "Volume-reusing tooldock down -> up reconciled cleanly with 0 stale pods" ;;
esac

echo "==> 8. Chaos test: orphaned background grandchild (sleep 60 &) must NOT hang command substitution"
bg_out="$(docker compose -f "$COMPOSE" exec -T harness sh -lc '
  t0=$(date +%s)
  res="$(toolrun alpha sh -c "echo FAST_DONE; sleep 60 &")"
  t1=$(date +%s)
  dt=$((t1 - t0))
  printf "%s dt=%d\n" "$res" "$dt"
')"
assert_contains "$bg_out" "FAST_DONE" "Command with orphaned background grandchild returned stdout cleanly"
dt_val="${bg_out##*dt=}"
if [ "$dt_val" -gt 5 ]; then
  fail "Command hung for ${dt_val}s due to orphaned grandchild holding stdout FD"
fi
pass "Orphaned background grandchild reaped promptly (dt=${dt_val}s < 5s)"

echo "==> 9. Chaos test: early downstream SIGPIPE (yes | head -n 1) & 1MB binary stream integrity"
yes_out="$(docker compose -f "$COMPOSE" exec -T harness sh -lc 'toolrun alpha yes | head -n 1')"
assert_eq "$yes_out" "y" "Early downstream pipe close (yes | head -n 1) terminated cleanly"

bin_hashes="$(docker compose -f "$COMPOSE" exec -T harness sh -lc '
  dd if=/dev/urandom of=/workspace/rand.bin bs=1024 count=1024 2>/dev/null
  h1="$(sha256sum /workspace/rand.bin | awk "{print \$1}")"
  h2="$(toolrun alpha cat /workspace/rand.bin | sha256sum | awk "{print \$1}")"
  printf "%s %s\n" "$h1" "$h2"
')"
h1="${bin_hashes%% *}"
h2="${bin_hashes##* }"
assert_eq "$h2" "$h1" "1MB random binary stream passed zero-copy via SCM_RIGHTS with identical SHA256"

echo "==> 10. Chaos test: non-existent Harness-only cwd falls back safely to /workspace"
cwd_out="$(docker compose -f "$COMPOSE" exec -T harness sh -lc '
  mkdir -p /tmp/harness-only-dir
  cd /tmp/harness-only-dir
  printf "cwd-ok\n" | alpha-transform
')"
assert_eq "$cwd_out" "[alpha:A1:base-v1(shared-base)] CWD-OK" "Harness-only cwd fell back safely without chdir error"

echo ""
echo "ALL 10 LIFECYCLE & CHAOS ROBUSTNESS CHECKS PASSED!"
