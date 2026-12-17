# syntax=docker/dockerfile:1.7
FROM debian:bookworm-slim AS builder

ARG APT_MIRROR=
ARG GHIDRA_VERSION=11.4.2
ARG GHIDRA_DATE=20250826
ARG GHIDRA_URL=https://github.com/NationalSecurityAgency/ghidra/releases/download/Ghidra_${GHIDRA_VERSION}_build/ghidra_${GHIDRA_VERSION}_PUBLIC_${GHIDRA_DATE}.zip

RUN if [ -n "$APT_MIRROR" ]; then \
      sed -i "s|http://deb.debian.org|${APT_MIRROR}|g; s|http://security.debian.org|${APT_MIRROR}|g" /etc/apt/sources.list.d/debian.sources 2>/dev/null || true; \
    fi && \
    apt-get update && \
    apt-get install -y --no-install-recommends curl ca-certificates unzip && \
    rm -rf /var/lib/apt/lists/* && \
    curl -fsSL -o /tmp/ghidra.zip "${GHIDRA_URL}" && \
    mkdir -p /out && \
    unzip -q /tmp/ghidra.zip -d /tmp/ghidra-unpack && \
    mv /tmp/ghidra-unpack/ghidra_*/* /out/ && \
    rm -rf /tmp/ghidra.zip /tmp/ghidra-unpack /out/docs && \
    chmod +x /out/support/analyzeHeadless

FROM alpine:3.21 AS arm64-natives
ARG TARGETARCH
COPY --from=builder /out/Ghidra/Features/Decompiler/src/decompile/cpp /src/cpp
RUN mkdir -p /natives && \
    if [ "${TARGETARCH}" = "arm64" ] || [ "$(uname -m)" = "aarch64" ]; then \
      apk add --no-cache build-base bison flex zlib-dev zlib-static && \
      cd /src/cpp && \
      mkdir -p ghi_opt sla_opt && \
      make -j"$(nproc)" ARCH_TYPE= MAKE_STATIC=-static ghidra_opt sleigh_opt && \
      strip ghidra_opt sleigh_opt && \
      mkdir -p /natives/Ghidra/Features/Decompiler/os/linux_arm_64 && \
      cp ghidra_opt /natives/Ghidra/Features/Decompiler/os/linux_arm_64/decompile && \
      cp sleigh_opt /natives/Ghidra/Features/Decompiler/os/linux_arm_64/sleigh && \
      chmod 755 /natives/Ghidra/Features/Decompiler/os/linux_arm_64/decompile /natives/Ghidra/Features/Decompiler/os/linux_arm_64/sleigh; \
    fi

FROM scratch
COPY --from=builder /out/ /
COPY --from=arm64-natives /natives/ /
COPY --chmod=755 ghidra-headless.sh /support/ghidra-headless
