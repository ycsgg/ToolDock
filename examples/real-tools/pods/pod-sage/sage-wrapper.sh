#!/bin/bash

export CONDA_PREFIX="/opt/sage"
export PATH="/opt/sage/bin:${PATH:-/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin}"
export TMPDIR="${TMPDIR:-/tmp}"
export HOME="${HOME:-$TMPDIR}"
export DOT_SAGE="${DOT_SAGE:-$TMPDIR/.sage}"
export MAXIMA_USERDIR="${MAXIMA_USERDIR:-/opt/sage/share/maxima-cache}"
export MPLCONFIGDIR="${MPLCONFIGDIR:-$TMPDIR/.matplotlib}"
export IPYTHONDIR="${IPYTHONDIR:-$TMPDIR/.ipython}"
export LANG="${LANG:-C.UTF-8}"
export LC_ALL="${LC_ALL:-C.UTF-8}"
export PYTHONUTF8="${PYTHONUTF8:-1}"

# Source conda-forge package activation hooks without requiring interactive conda init
if [ -d /opt/sage/etc/conda/activate.d ]; then
  for _hook in /opt/sage/etc/conda/activate.d/*.sh; do
    if [ -r "$_hook" ]; then
      # shellcheck disable=SC1090
      . "$_hook"
    fi
  done
  unset _hook
fi

# Compatibility shim for classic SageMath CLI subcommands that sage.cli 10.10 does not parse directly
case "${1:-}" in
  -python|--python|-python3|--python3)
    shift
    exec /opt/sage/bin/python "$@"
    ;;
  -pip|--pip)
    shift
    exec /opt/sage/bin/python -m pip "$@"
    ;;
  -gp|--gp)
    shift
    exec /opt/sage/bin/gp "$@"
    ;;
  -preparse|--preparse)
    shift
    exec /opt/sage/bin/python -c '
import sys
from sage.repl.preparse import preparse_file_named_to_stream
for path in sys.argv[1:]:
    with open(path + ".py", "w", encoding="utf-8") as out:
        preparse_file_named_to_stream(path, out)
' "$@"
    ;;
  -version)
    shift
    exec /opt/sage/bin/sage --version "$@"
    ;;
esac

exec /opt/sage/bin/sage "$@"
