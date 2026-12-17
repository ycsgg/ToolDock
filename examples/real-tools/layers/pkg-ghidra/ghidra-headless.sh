#!/bin/sh
if [ $# -gt 0 ] && [ "$1" = "analyzeHeadless" ]; then
  shift
fi
exec "${GHIDRA_INSTALL_DIR:-/opt/pkgs/ghidra}/support/analyzeHeadless" "$@"
