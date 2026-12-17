#!/bin/sh
# Multi-architecture objdump dispatcher for pod-re (Debian Bookworm).
# Dispatches to the matching GNU cross-binutils objdump based on explicit -m/--architecture
# or the target binary's architecture detected via `file`, falling back to native objdump.real.

pick_bin() {
  case "$1" in
    x86_64|x86-64|i386|i386:*|x86|amd64)
      if [ -x /usr/bin/x86_64-linux-gnu-objdump ]; then
        echo /usr/bin/x86_64-linux-gnu-objdump
      else
        echo /usr/bin/objdump.real
      fi
      ;;
    aarch64|aarch64:*|arm64)
      if [ -x /usr/bin/aarch64-linux-gnu-objdump ]; then
        echo /usr/bin/aarch64-linux-gnu-objdump
      else
        echo /usr/bin/objdump.real
      fi
      ;;
    arm|arm:*|armv7*)
      if [ -x /usr/bin/arm-linux-gnueabihf-objdump ]; then
        echo /usr/bin/arm-linux-gnueabihf-objdump
      else
        echo /usr/bin/objdump.real
      fi
      ;;
    riscv|riscv:*)
      if [ -x /usr/bin/riscv64-linux-gnu-objdump ]; then
        echo /usr/bin/riscv64-linux-gnu-objdump
      else
        echo /usr/bin/objdump.real
      fi
      ;;
    *)
      echo /usr/bin/objdump.real
      ;;
  esac
}

BIN=""
EXPECT_ARCH=0
SKIP_NEXT=0
TARGET_FILE=""

for arg in "$@"; do
  if [ "$EXPECT_ARCH" = "1" ]; then
    BIN="$(pick_bin "$arg")"
    EXPECT_ARCH=0
    break
  fi
  if [ "$SKIP_NEXT" = "1" ]; then
    SKIP_NEXT=0
    continue
  fi
  case "$arg" in
    -m|--architecture)
      EXPECT_ARCH=1
      ;;
    -m*)
      BIN="$(pick_bin "${arg#-m}")"
      break
      ;;
    --architecture=*)
      BIN="$(pick_bin "${arg#--architecture=}")"
      break
      ;;
    -j|--section|-M|--disassembler-options|-b|--target|--start-address|--stop-address|--adjust-vma|--prefix-strip)
      SKIP_NEXT=1
      ;;
    -*)
      ;;
    *)
      if [ -z "$TARGET_FILE" ] && [ -f "$arg" ]; then
        TARGET_FILE="$arg"
      fi
      ;;
  esac
done

if [ -z "$BIN" ] && [ -n "$TARGET_FILE" ]; then
  FTYPE="$(file -bL "$TARGET_FILE" 2>/dev/null || true)"
  case "$FTYPE" in
    *x86-64*|*80386*|*PE32*|*MS-DOS*)
      BIN="$(pick_bin x86_64)"
      ;;
    *"ARM aarch64"*|*AArch64*)
      BIN="$(pick_bin aarch64)"
      ;;
    *ARM,*|*EABI*)
      BIN="$(pick_bin arm)"
      ;;
    *RISC-V*)
      BIN="$(pick_bin riscv)"
      ;;
  esac
fi

exec "${BIN:-/usr/bin/objdump.real}" "$@"
