#!/bin/sh
if [ -z "${QEMU_LD_PREFIX:-}" ] && [ -d "@SYSROOT@" ]; then
  export QEMU_LD_PREFIX="@SYSROOT@"
fi
exec "/usr/bin/@BIN@.real" "$@"
