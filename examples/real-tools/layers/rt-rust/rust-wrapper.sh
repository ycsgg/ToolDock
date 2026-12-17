#!/bin/sh
export RUSTUP_HOME="/opt/rt/rust/rustup"
export CARGO_HOME="${CARGO_HOME:-/tmp/cargo}"
if [ ! -f "$CARGO_HOME/config.toml" ] && [ -f /opt/rt/rust/cargo-config.toml ]; then
  mkdir -p "$CARGO_HOME" 2>/dev/null || true
  cp /opt/rt/rust/cargo-config.toml "$CARGO_HOME/config.toml" 2>/dev/null || true
fi
export PATH="/opt/rt/rust/bin:/opt/rt/rust/cargo-bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
exec "/opt/rt/rust/cargo-bin/@BIN@" "$@"
