# syntax=docker/dockerfile:1.7
# Shared Read-Only Rust 1.97.1 Runtime Layer for ToolDock (mounted at /opt/rt/rust)
# Portable across linux/amd64 and linux/arm64; pairs with pod-cc (or any Debian glibc pod).
FROM rust:1.97.1-bookworm AS builder

# Optional mirrors (empty by default = official rust-lang.org / crates.io)
ARG RUSTUP_DIST_SERVER=
ARG RUSTUP_UPDATE_ROOT=
ARG CARGO_MIRROR=

ENV RUSTUP_HOME=/usr/local/rustup \
    CARGO_HOME=/usr/local/cargo

RUN if [ -n "$RUSTUP_DIST_SERVER" ]; then export RUSTUP_DIST_SERVER="$RUSTUP_DIST_SERVER"; fi && \
    if [ -n "$RUSTUP_UPDATE_ROOT" ]; then export RUSTUP_UPDATE_ROOT="$RUSTUP_UPDATE_ROOT"; fi && \
    rustup component add rustfmt clippy

COPY --chmod=755 rust-wrapper.sh /tmp/rust-wrapper.sh

RUN mkdir -p /out/bin /out/cargo-bin && \
    cp -a /usr/local/rustup /out/rustup && \
    cp -a /usr/local/cargo/bin/. /out/cargo-bin/ && \
    if [ "$CARGO_MIRROR" = "rsproxy" ]; then \
      printf '[source.crates-io]\nreplace-with = "rsproxy-sparse"\n\n[source.rsproxy-sparse]\nregistry = "sparse+https://rsproxy.cn/index/"\n' > /out/cargo-config.toml; \
    fi && \
    for bin in cargo rustc rustfmt cargo-clippy rustdoc rustup; do \
      sed "s|@BIN@|$bin|g" /tmp/rust-wrapper.sh > "/out/bin/$bin" && \
      chmod 755 "/out/bin/$bin"; \
    done && \
    chmod -R a+rX /out

FROM scratch
COPY --from=builder /out/ /
