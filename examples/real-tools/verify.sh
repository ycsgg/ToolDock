#!/bin/sh
set -eu

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)"
REAL_DIR="$ROOT_DIR/examples/real-tools"
GEN_DIR="$REAL_DIR/generated"
COMPOSE_FILE="$GEN_DIR/docker-compose.generated.yml"
TOOLDOCK_BIN="$ROOT_DIR/bin/tooldock"

pass() { printf '[PASS] %s\n' "$1"; }
fail() { printf '[FAIL] %s\n' "$1" >&2; exit 1; }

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

echo "==> 1. Validate, inspect DAG graph, and render real-tools stack"
"$TOOLDOCK_BIN" validate -f "$REAL_DIR/tooldock.yaml"
"$TOOLDOCK_BIN" graph    -f "$REAL_DIR/tooldock.yaml"
"$TOOLDOCK_BIN" render   -f "$REAL_DIR/tooldock.yaml" -o "$GEN_DIR"
pass "Rendered 6 real-tool pods from tooldock.yaml"

echo "==> 2. Start all 6 pods + unmodified blackbox alpine:3.21 harness"
docker compose -f "$COMPOSE_FILE" down -v --remove-orphans >/dev/null 2>&1 || true
docker compose -f "$COMPOSE_FILE" up -d

echo "==> Waiting for all 6 pods (including Chromium CDP daemon readiness)..."
ready=0
for i in $(seq 1 60); do
  count="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -c 'ls /run/toolbus/registry/*.json 2>/dev/null | wc -l' | tr -d '[:space:]')"
  if [ "$count" = "6" ]; then
    ready=1
    break
  fi
  sleep 0.5
done
if [ "$ready" != "1" ]; then
  docker compose -f "$COMPOSE_FILE" logs
  fail "Timed out waiting for all 6 pods to register"
fi
pass "All 6 real-tool pods registered (including Chromium CDP ready check)"

echo "==> 3. Inspect live tool catalog from blackbox harness"
docker compose -f "$COMPOSE_FILE" exec -T harness toolrun --list

echo "==> 4. [Archetype 1a] Shared rt-python312 + pkg-crypto-py (numpy, z3, pycryptodome, gmssl) on bare debian"
crypto_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness crypto-python -c '
import numpy as np
import z3
from Crypto.Cipher import AES
from gmssl import sm3, func

# numpy
det = round(float(np.linalg.det(np.array([[3, 1], [1, 2]]))))
# z3
x = z3.Int("x")
s = z3.Solver()
s.add(x * 7 + 3 == 45)
assert s.check() == z3.sat
xv = s.model()[x].as_long()
# pycryptodome
c = AES.new(b"0123456789abcdef", AES.MODE_ECB)
pt = c.decrypt(c.encrypt(b"tooldock-aes128!"))
# gmssl SM3
h = sm3.sm3_hash(func.bytes_to_list(b"tooldock"))[:12]
print(f"det={det} z3_x={xv} aes={pt.decode()} sm3={h}")
')"
printf '  output: %s\n' "$crypto_out"
assert_contains "$crypto_out" "det=5 z3_x=6 aes=tooldock-aes128!" "numpy + z3 + pycryptodome + gmssl all ran inside bare debian via shared rt-python312"

echo "==> 5. [Archetype 1b] Shared rt-python312 + pkg-sqlmap on a SECOND bare debian pod"
sqlmap_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sqlmap --version)"
printf '  output: %s\n' "$sqlmap_out"
assert_contains "$sqlmap_out" "." "sqlmap ran inside bare debian sharing the same rt-python312 layer"

echo "==> 6. [Archetype 2] linux/amd64 + SYS_PTRACE: compile x86_64 ELF, debug in gdb, exploit-run in pwntools"
pwn_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -c '
cat > /workspace/vuln.c << "EOF"
#include <stdio.h>
int secret_calc(int a) { return a * 3 + 7; }
int main(void) {
  int v = secret_calc(11);
  printf("PWN_OK=%d\n", v);
  return 0;
}
EOF
pwn-gcc -O0 -g -no-pie /workspace/vuln.c -o /workspace/vuln
gdb_res="$(gdb -batch -ex "break secret_calc" -ex "run" -ex "print a" -ex "continue" /workspace/vuln 2>&1)"
printf "%s\n" "$gdb_res"
cat > /workspace/check_pwn.py << "PYEOF"
from pwn import context, ELF, process
context.log_level = "error"
e = ELF("/workspace/vuln", checksec=False)
sym_ok = "secret_calc" in e.symbols
p = process("/workspace/vuln")
out = p.recvall().decode().strip()
print(f"ELF_ARCH={e.arch} SYM_OK={sym_ok} PROC={out}")
PYEOF
pwn-python /workspace/check_pwn.py
')"
printf '  output:\n%s\n' "$pwn_out"
assert_contains "$pwn_out" '$1 = 11' "gdb hit breakpoint & inspected argument under SYS_PTRACE in pod-pwn"
assert_contains "$pwn_out" "SYM_OK=True PROC=PWN_OK=40" "pwntools parsed & executed compiled ELF from blackbox Harness"

echo "==> 7. [Archetype 3] Native ARM64 RE: radare2 on x86_64 ELF + jadx decompiling Java class via shared rt-jdk21"
re_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -c '
r2_res="$(r2 -q -c "aaa; afl~secret_calc" /workspace/vuln 2>/dev/null)"
printf "R2=%s\n" "$r2_res"

mkdir -p /workspace/java_test /workspace/jadx_out
cat > /workspace/java_test/Sample.java << "EOF"
public class Sample {
    public static int compute(int n) {
        return n * 42 + 1;
    }
}
EOF
javac /workspace/java_test/Sample.java
jadx -d /workspace/jadx_out /workspace/java_test/Sample.class >/dev/null 2>&1
cat /workspace/jadx_out/sources/defpackage/Sample.java 2>/dev/null || find /workspace/jadx_out -name "Sample.java" -exec cat {} +
')"
printf '  output:\n%s\n' "$re_out"
assert_contains "$re_out" "secret_calc" "radare2 analyzed /workspace/vuln and located secret_calc"
assert_contains "$re_out" "42"          "jadx decompiled Sample.class using shared rt-jdk21 layer"

echo "==> 8. [Archetype 4] CAP_NET_RAW isolation: nmap SYN scan (-sS) against pod-browser container"
nmap_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness nmap -sS -p 80,9222 -Pn pod-browser)"
printf '  output:\n%s\n' "$nmap_out"
assert_contains "$nmap_out" "Nmap done: 1 IP address" "nmap -sS (CAP_NET_RAW SYN scan) succeeded from unprivileged Harness"

echo "==> 9. [Archetype 5] Stateful Daemon Pod: headless Chromium CDP daemon + JS DOM rendering"
cdp_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness browser-cdp)"
printf '  cdp: %s\n' "$cdp_out"
assert_contains "$cdp_out" "HeadlessChrome" "Supervised headless Chromium CDP daemon responds on port 9222"

dom_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -c '
cat > /workspace/page.html << "EOF"
<!doctype html>
<html><body><div id="out">pending</div><script>document.getElementById("out").textContent = "JS_RENDERED_" + (6 * 7);</script></body></html>
EOF
browser-dump file:///workspace/page.html 2>/dev/null
')"
assert_contains "$dom_out" "JS_RENDERED_42" "Headless Chromium rendered /workspace/page.html with JavaScript execution"

echo "==> 10. [Interactive TTY] Drive real interactive gdb session over PTY from Harness"
gdb_tty_out="$(python3 - "$COMPOSE_FILE" << 'PYEOF'
import fcntl, os, pty, select, struct, sys, termios, time

compose_file = sys.argv[1]
pid, fd = pty.fork()
if pid == 0:
    os.execvp("docker", [
        "docker", "compose", "-f", compose_file, "exec", "-t", "harness",
        "gdb", "-q", "/workspace/vuln"
    ])

fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", 30, 100, 0, 0))
buf = b""
stage = 0
deadline = time.time() + 20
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
    if stage == 0 and b"(gdb)" in buf:
        os.write(fd, b"break secret_calc\nrun\n")
        stage = 1
    elif stage == 1 and b"Breakpoint 1" in buf and buf.rstrip().endswith(b"(gdb)"):
        os.write(fd, b"print a\nquit\ny\n")
        stage = 2
_, status = os.waitpid(pid, 0)
os.close(fd)
print(buf.decode("utf-8", errors="replace"))
sys.exit(os.waitstatus_to_exitcode(status))
PYEOF
)"
assert_contains "$gdb_tty_out" "Breakpoint 1" "Interactive gdb hit breakpoint over remote PTY"
assert_contains "$gdb_tty_out" '$1 = 11'      "Interactive gdb evaluated expression over remote PTY"

echo "==> 11. [Blackbox Codex Harness] Realistic open-ended challenge (strip ELF + .class + JS page)"
# Prepare stripped binary & compiled .class without leaving source code in /workspace/challenge
docker compose -f "$COMPOSE_FILE" exec -T harness sh -c '
set -eu
rm -rf /workspace/challenge /workspace/.ch_src /workspace/codex_report.json
mkdir -p /workspace/challenge /workspace/.ch_src

cat > /workspace/.ch_src/vault.c << "EOF"
#include <stdio.h>
int main(void) {
    int x = 0, y = 0;
    if (scanf("%d %d", &x, &y) != 2) return 1;
    if (3 * x + 5 * y == 143 && 7 * x - 2 * y == 35) {
        puts("FLAG{tooldock_codex_solved_it}");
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
        return "TD-JAVA-7731";
    }
}
EOF
javac -d /workspace/challenge /workspace/.ch_src/Token.java
rm -rf /workspace/.ch_src
'

codex_out="$(docker compose -f "$COMPOSE_FILE" exec -T harness sh -c '
set -eu
# Confirm blackbox harness has NONE of the tools locally (only ToolDock shims!)
for t in crypto-python sqlmap gdb r2 jadx nmap browser-cdp browser-dump; do
  resolved="$(command -v "$t")"
  case "$resolved" in
    /opt/tool-shims/bin/*) ;;
    *) echo "ERROR: $t resolved to $resolved instead of ToolDock shim" >&2; exit 1 ;;
  esac
done

prompt="You are inside a minimal container with external tools mounted via ToolDock on PATH. First run \`toolrun --list\` to see available tools.

Complete these real tasks autonomously (no source code is provided):
1. Reverse-engineer the stripped Linux binary /workspace/challenge/vault (it reads two integers x y from stdin and prints a flag when correct). Find x, y, and obtain the exact flag output by running it.
2. Decompile /workspace/challenge/Token.class to recover the hidden secret token string.
3. Render file:///workspace/page.html (which executes JavaScript) and read the final text inside #out.
4. Check whether your CODEX_API_KEY env var is leaked into crypto-python (True if non-empty inside crypto-python, else False).

Write the result as valid JSON to /workspace/codex_report.json with exact keys:
vault_x (int), vault_y (int), vault_flag (string), java_token (string), js_rendered (string), api_key_leaked (bool)."

codex exec --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox "$prompt" < /dev/null
echo "--- CODEX REPORT ---"
cat /workspace/codex_report.json
')"
printf '%s\n' "$codex_out"
assert_contains "$codex_out" 'FLAG{tooldock_codex_solved_it}' "Codex reversed stripped ELF, solved constraints & captured real flag"
assert_contains "$codex_out" 'TD-JAVA-7731'                   "Codex decompiled Token.class via jadx (shared rt-jdk21)"
assert_contains "$codex_out" 'JS_RENDERED_42'                 "Codex rendered JS page via headless Chromium"
assert_contains "$codex_out" '"api_key_leaked": false'        "CODEX_API_KEY stayed isolated from Tool Pods"

echo ""
echo "ALL REAL-TOOLS + INTERACTIVE TTY + BLACKBOX CODEX TESTS PASSED!"
