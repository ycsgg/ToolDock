# syntax=docker/dockerfile:1.7
# Blockchain, Web3 & ZK ToolDock Pod (portable across linux/arm64 and linux/amd64)
# Includes:
# - Foundry suite: forge, cast, anvil, chisel (native multi-arch from official ghcr.io/foundry-rs/foundry)
# - Solidity & static analysis: solc, solc-select (preloaded offline: 0.8.28 default, 0.8.24, 0.8.20, 0.7.6, 0.6.12),
#   slither (slither-analyzer + crytic-compile), vyper
# - ZK / Circom / SnarkJS: circom (v2.2.3 native), snarkjs CLI, zk-node (Node.js 22 LTS + snarkjs, circomlibjs, ethers)

ARG NODE_IMAGE=node:22-bookworm-slim
ARG CIRCOM_BUILDER_IMAGE=rust:1-slim-bookworm

# Stage 1: Official multi-arch Foundry binaries (Ubuntu 22.04 glibc 2.35 -> compatible with Bookworm glibc 2.36)
FROM ghcr.io/foundry-rs/foundry:stable AS foundry-src

# Stage 2: Node.js LTS + ZK/Web3 JS packages (snarkjs, circomlibjs, ethers)
FROM ${NODE_IMAGE} AS node-src
ARG NPM_REGISTRY=https://registry.npmjs.org
WORKDIR /opt/zk-node
RUN npm init -y >/dev/null 2>&1 && \
    npm install --registry="${NPM_REGISTRY}" --omit=dev --no-audit --no-fund \
      snarkjs \
      circomlibjs \
      ethers && \
    npm cache clean --force

# Stage 3: Circom v2.2.3 compiler (uses optional prebuilt circom-linux-amd64 in context if present, else downloads on amd64 or builds from source)
FROM ${CIRCOM_BUILDER_IMAGE} AS circom-builder
ARG TARGETARCH
ARG CIRCOM_VERSION=v2.2.3
ARG CIRCOM_FROM_SOURCE=0
ARG CARGO_MIRROR=
ARG APT_MIRROR=
COPY venv-wrapper.sh circom-linux-amd64* /tmp/prebuilt/
RUN mkdir -p /out && \
    arch="${TARGETARCH:-$(dpkg --print-architecture)}" && \
    if [ "$arch" = "amd64" ] && [ -f /tmp/prebuilt/circom-linux-amd64 ]; then \
      cp /tmp/prebuilt/circom-linux-amd64 /out/circom && \
      chmod 755 /out/circom; \
    else \
      if [ -n "$APT_MIRROR" ]; then \
        sed -i "s|http://deb.debian.org|${APT_MIRROR}|g; s|http://security.debian.org|${APT_MIRROR}|g" /etc/apt/sources.list.d/debian.sources 2>/dev/null || true; \
      fi && \
      DEBIAN_FRONTEND=noninteractive apt-get update && \
      DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        curl ca-certificates git && \
      rm -rf /var/lib/apt/lists/* && \
      if [ "$arch" = "amd64" ] && [ "$CIRCOM_FROM_SOURCE" != "1" ]; then \
        curl -fsSL -o /out/circom \
          "https://github.com/iden3/circom/releases/download/${CIRCOM_VERSION}/circom-linux-amd64" && \
        chmod 755 /out/circom; \
      else \
        if [ "$CARGO_MIRROR" = "rsproxy" ]; then \
          mkdir -p "${CARGO_HOME:-/usr/local/cargo}" && \
          printf '[source.crates-io]\nreplace-with = "rsproxy-sparse"\n\n[source.rsproxy-sparse]\nregistry = "sparse+https://rsproxy.cn/index/"\n' > "${CARGO_HOME:-/usr/local/cargo}/config.toml"; \
        fi && \
        git clone --depth 1 --branch "${CIRCOM_VERSION}" https://github.com/iden3/circom.git /src/circom && \
        cd /src/circom && \
        cargo build --release && \
        strip target/release/circom && \
        cp target/release/circom /out/circom && \
        chmod 755 /out/circom; \
      fi; \
    fi

# Stage 4: Isolated Python 3.12 virtualenv for solc-select, slither-analyzer, crytic-compile, vyper
FROM python:3.12-slim-bookworm AS py-venv-builder
ARG PIP_INDEX_URL=https://pypi.org/simple
ARG APT_MIRROR=
ENV PIP_INDEX_URL=${PIP_INDEX_URL}
RUN if [ -n "$APT_MIRROR" ]; then \
      sed -i "s|http://deb.debian.org|${APT_MIRROR}|g; s|http://security.debian.org|${APT_MIRROR}|g" /etc/apt/sources.list.d/debian.sources 2>/dev/null || true; \
    fi && \
    DEBIAN_FRONTEND=noninteractive apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      gcc libc6-dev && \
    rm -rf /var/lib/apt/lists/* && \
    python3 -m venv /opt/blockchain-venv && \
    /opt/blockchain-venv/bin/pip install --no-cache-dir --prefer-binary \
      solc-select \
      crytic-compile \
      slither-analyzer \
      vyper

# Stage 5: Lean multi-arch runtime image
FROM python:3.12-slim-bookworm
ARG APT_MIRROR=

ENV DEBIAN_FRONTEND=noninteractive \
    LANG=C.UTF-8 \
    LC_ALL=C.UTF-8 \
    NODE_PATH=/opt/zk-node/node_modules

RUN if [ -n "$APT_MIRROR" ]; then \
      sed -i "s|http://deb.debian.org|${APT_MIRROR}|g; s|http://security.debian.org|${APT_MIRROR}|g" /etc/apt/sources.list.d/debian.sources 2>/dev/null || true; \
    fi && \
    arch="$(dpkg --print-architecture)" && \
    extra_pkgs="" && \
    if [ "$arch" = "arm64" ]; then \
      dpkg --add-architecture amd64 && \
      extra_pkgs="qemu-user libc6:amd64 libstdc++6:amd64 zlib1g:amd64"; \
    fi && \
    apt-get update && \
    apt-get install -y --no-install-recommends \
      bash \
      ca-certificates \
      curl \
      git \
      jq \
      libstdc++6 \
      zlib1g \
      $extra_pkgs && \
    rm -rf /var/lib/apt/lists/*

# Foundry suite (forge, cast, anvil, chisel)
COPY --from=foundry-src /usr/local/bin/forge /usr/local/bin/forge
COPY --from=foundry-src /usr/local/bin/cast /usr/local/bin/cast
COPY --from=foundry-src /usr/local/bin/anvil /usr/local/bin/anvil
COPY --from=foundry-src /usr/local/bin/chisel /usr/local/bin/chisel

# Node.js 22 runtime + snarkjs / circomlibjs / ethers
COPY --from=node-src /usr/local/bin/node /usr/local/bin/node
COPY --from=node-src /opt/zk-node /opt/zk-node

# Circom ZK compiler
COPY --from=circom-builder /out/circom /usr/local/bin/circom

# Isolated Python venv (solc-select, slither, crytic-compile, vyper)
COPY --from=py-venv-builder /opt/blockchain-venv /opt/blockchain-venv

# Wrapper scripts
COPY --chmod=755 venv-wrapper.sh /usr/local/lib/venv-wrapper.sh
COPY --chmod=755 zk-node-wrapper.sh /usr/local/bin/zk-node

RUN for bin in solc solc-select slither vyper; do \
      sed "s|@BIN@|$bin|g" /usr/local/lib/venv-wrapper.sh > "/usr/local/bin/$bin" && \
      chmod 755 "/usr/local/bin/$bin"; \
    done && \
    rm -f /usr/local/lib/venv-wrapper.sh && \
    printf '#!/bin/sh\nexport NODE_PATH="/opt/zk-node/node_modules${NODE_PATH:+:$NODE_PATH}"\nexec /opt/zk-node/node_modules/.bin/snarkjs "$@"\n' > /usr/local/bin/snarkjs && \
    chmod 755 /usr/local/bin/snarkjs

# Preload common Solidity compiler versions for offline CTF/audit usage & link into Foundry svm cache
RUN /usr/local/bin/solc-select install 0.8.28 0.8.24 0.8.20 0.7.6 0.6.12 && \
    /usr/local/bin/solc-select use 0.8.28 && \
    for ver in 0.8.28 0.8.24 0.8.20 0.7.6 0.6.12; do \
      art="/root/.solc-select/artifacts/solc-${ver}/solc-${ver}"; \
      if [ -x "$art" ]; then \
        mkdir -p "/root/.svm/${ver}"; \
        ln -sf "$art" "/root/.svm/${ver}/solc-${ver}"; \
      fi; \
    done && \
    chmod -R a+rX /root/.solc-select /root/.svm && \
    forge --version && \
    cast --version && \
    anvil --version && \
    chisel --version && \
    solc --version && \
    slither --version && \
    vyper --version && \
    circom --version && \
    zk-node -e "const snarkjs = require('snarkjs'); const circomlibjs = require('circomlibjs'); const ethers = require('ethers'); console.log('ZK_NODE_OK', typeof snarkjs.groth16, typeof circomlibjs.buildPoseidon, ethers.version);"
