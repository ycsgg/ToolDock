#!/bin/sh
export PATH="/opt/blockchain-venv/bin:/usr/local/bin:/usr/bin:/bin"
export HOME="${HOME:-/root}"
if [ "$HOME" != "/root" ] && [ ! -e "$HOME/.solc-select" ] && [ -d /root/.solc-select ]; then
  ln -s /root/.solc-select "$HOME/.solc-select" 2>/dev/null || true
fi
exec env -u PYTHONHOME -u PYTHONPATH -u LD_LIBRARY_PATH "/opt/blockchain-venv/bin/@BIN@" "$@"
