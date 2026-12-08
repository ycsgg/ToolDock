#!/bin/sh
set -eu

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)"
REAL_DIR="$ROOT_DIR/examples/real-tools"
GEN_DIR="$REAL_DIR/generated-broker"
COMPOSE_FILE="$GEN_DIR/docker-compose.generated.yml"
TOOLDOCK_BIN="$ROOT_DIR/bin/tooldock"

pass() { printf '[PASS] %s\n' "$1"; }
fail() { printf '[FAIL] %s\n' "$1" >&2; exit 1; }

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
  for cid in $(docker ps -aq --filter label=tooldock.project=tooldock-real --filter label=tooldock.managed=true); do
    docker rm -f "$cid" >/dev/null 2>&1 || true
  done
}
trap cleanup EXIT

echo "==> 1. Render real-tools with --with-broker --pods none (0 pre-started tool pods!)"
"$TOOLDOCK_BIN" render -f "$REAL_DIR/tooldock.yaml" -o "$GEN_DIR" --with-broker --pods none
pass "Rendered broker-enabled real-tools stack with 0 static pods"

echo "==> 2. Start ONLY tooldock-broker + Codex blackbox harness"
docker compose -f "$COMPOSE_FILE" down -v --remove-orphans >/dev/null 2>&1 || true
docker compose -f "$COMPOSE_FILE" up -d

ready=0
for i in $(seq 1 30); do
  if docker compose -f "$COMPOSE_FILE" exec -T harness test -e /opt/tool-shims/bin/tooldock-mount; then
    ready=1
    break
  fi
  sleep 0.3
done
[ "$ready" = "1" ] || { docker compose -f "$COMPOSE_FILE" logs; fail "Broker did not register"; }
pass "Broker ready with 0 tool pods started"

echo "==> 3. Prepare challenge artifacts cleanly, then unmount build pods so Codex starts from 0 mounted pods"
docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc '
set -eu
tooldock-mount pwn re
rm -rf /workspace/challenge /workspace/.ch_src /workspace/codex_self_report.json /workspace/page.html
mkdir -p /workspace/challenge /workspace/.ch_src

cat > /workspace/.ch_src/vault.c << "EOF"
#include <stdio.h>
int main(void) {
    int x = 0, y = 0;
    if (scanf("%d %d", &x, &y) != 2) return 1;
    if (x + y == 50 && 2 * x - y == 16) {
        puts("FLAG{self_service_mount_ftw}");
        return 0;
    }
    puts("WRONG");
    return 1;
}
EOF
pwn-gcc -O1 -s /workspace/.ch_src/vault.c -o /workspace/challenge/vault

cat > /workspace/.ch_src/Token.java << "EOF"
public class Token {
    public static String getSecret() {
        return "TD-BROKER-9901";
    }
}
EOF
javac -d /workspace/challenge /workspace/.ch_src/Token.java
rm -rf /workspace/.ch_src

cat > /workspace/page.html << "EOF"
<!doctype html>
<html><body><div id="out">init</div><script>document.getElementById("out").textContent = "DYN_BROWSER_" + (9 * 9);</script></body></html>
EOF

tooldock-unmount pwn re
'
pass "Challenge prepared and all tool pods unmounted (0 active tool pods)"

echo "==> 4. Run Codex with ToolDock SKILL instructions — Codex must discover & mount needed pods itself"
skill_text="$(cat "$ROOT_DIR/skills/tooldock/SKILL.md")"
codex_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -lc "
set -eu
cat > /tmp/prompt.txt << 'PROMPT_EOF'
${skill_text}

---
Task (NO tool pods are mounted yet — you must use \`tooldock-available\` and \`tooldock-mount\` yourself to mount only the pods you need):
1. Reverse-engineer the stripped binary /workspace/challenge/vault (reads \`x y\` from stdin) and obtain its exact flag output.
2. Decompile /workspace/challenge/Token.class to recover the secret token string.
3. Render file:///workspace/page.html with JS execution to read the text in #out.
4. After completing step 3, unmount the browser pod via \`tooldock-unmount browser\`.

Write valid JSON to /workspace/codex_self_report.json with keys:
vault_x (int), vault_y (int), vault_flag (string), java_token (string), js_rendered (string).
PROMPT_EOF
codex exec --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox -- \"\$(cat /tmp/prompt.txt)\" < /dev/null
echo '--- SELF-SERVICE CODEX REPORT ---'
cat /workspace/codex_self_report.json
")"
printf '%s\n' "$codex_out"
assert_contains "$codex_out" '"vault_x": 22'                "Codex mounted tools itself and solved vault x=22"
assert_contains "$codex_out" '"vault_y": 28'                "Codex solved vault y=28"
assert_contains "$codex_out" 'FLAG{self_service_mount_ftw}' "Codex captured real vault flag"
assert_contains "$codex_out" 'TD-BROKER-9901'               "Codex mounted re pod and decompiled Token.class"
assert_contains "$codex_out" 'DYN_BROWSER_81'               "Codex mounted browser pod and rendered JS DOM"

if docker compose -f "$COMPOSE_FILE" exec -T harness test -e /opt/tool-shims/bin/browser-dump; then
  fail "browser-dump should be unmounted after Codex ran tooldock-unmount browser"
fi
pass "Codex cleanly unmounted pod-browser after use"

echo ""
echo "ALL SELF-SERVICE BROKER + BLACKBOX CODEX TESTS PASSED!"
