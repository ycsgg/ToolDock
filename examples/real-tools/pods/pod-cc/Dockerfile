# syntax=docker/dockerfile:1.7
# Shared Native C/C++/LLVM Build Pod for ToolDock (gcc/g++, clang/libclang, lld, cmake, ninja, make, pkg-config, nasm, libssl-dev)
# Also acts as the canonical layer host for native language runtime layers (e.g. rt-rust).
FROM debian:bookworm-slim

ARG APT_MIRROR=

ENV DEBIAN_FRONTEND=noninteractive \
    LANG=C.UTF-8 \
    LC_ALL=C.UTF-8

RUN if [ -n "$APT_MIRROR" ]; then \
      sed -i "s|http://deb.debian.org|${APT_MIRROR}|g; s|http://security.debian.org|${APT_MIRROR}|g" /etc/apt/sources.list.d/debian.sources 2>/dev/null || true; \
    fi && \
    apt-get update && \
    apt-get install -y --no-install-recommends \
      build-essential \
      clang \
      libclang-dev \
      lld \
      cmake \
      ninja-build \
      pkg-config \
      nasm \
      libssl-dev \
      git \
      ca-certificates && \
    rm -rf /var/lib/apt/lists/* && \
    gcc --version && \
    clang --version && \
    ld.lld --version && \
    cmake --version && \
    ninja --version && \
    pkg-config --version && \
    nasm -v
