# syntax=docker/dockerfile:1.7
FROM debian:bookworm-slim

ARG APT_MIRROR=
ENV DEBIAN_FRONTEND=noninteractive

RUN if [ -n "$APT_MIRROR" ]; then \
      sed -i "s|http://deb.debian.org|${APT_MIRROR}|g; s|http://security.debian.org|${APT_MIRROR}|g" /etc/apt/sources.list.d/debian.sources 2>/dev/null || true; \
    fi && \
    arch="$(dpkg --print-architecture)" && \
    multiarch_pkgs="" && \
    if [ "$arch" != "amd64" ]; then \
      dpkg --add-architecture amd64 && \
      multiarch_pkgs="$multiarch_pkgs libc6:amd64 libstdc++6:amd64 zlib1g:amd64"; \
    fi && \
    if [ "$arch" != "i386" ]; then \
      dpkg --add-architecture i386 && \
      multiarch_pkgs="$multiarch_pkgs libc6:i386 libstdc++6:i386"; \
    fi && \
    if [ "$arch" != "arm64" ]; then \
      dpkg --add-architecture arm64 && \
      multiarch_pkgs="$multiarch_pkgs libc6:arm64 libstdc++6:arm64 zlib1g:arm64"; \
    fi && \
    apt-get update && \
    apt-get install -y --no-install-recommends \
      qemu-user \
      qemu-system-x86 \
      qemu-system-arm \
      qemu-system-misc \
      qemu-utils \
      gdb-multiarch \
      cpio \
      gzip \
      xz-utils \
      file \
      bash \
      ca-certificates \
      $multiarch_pkgs \
      libc6-armhf-cross \
      libc6-riscv64-cross \
      libc6-mips-cross \
      libc6-mipsel-cross && \
    find /usr/bin -maxdepth 1 -name 'qemu-system-*' \
      ! -name 'qemu-system-x86_64' \
      ! -name 'qemu-system-i386' \
      ! -name 'qemu-system-aarch64' \
      ! -name 'qemu-system-arm' \
      ! -name 'qemu-system-riscv64' \
      ! -name 'qemu-system-riscv32' \
      -delete && \
    rm -rf /var/lib/apt/lists/*

COPY qemu-sysroot-wrapper.sh /usr/local/lib/qemu-sysroot-wrapper.sh
RUN chmod 755 /usr/local/lib/qemu-sysroot-wrapper.sh && \
    mv /usr/bin/gdb-multiarch /usr/bin/gdb-multiarch.real && \
    printf '#!/bin/sh\nexec env -u PYTHONHOME -u PYTHONPATH -u LD_LIBRARY_PATH /usr/bin/gdb-multiarch.real "$@"\n' > /usr/bin/gdb-multiarch && \
    chmod 755 /usr/bin/gdb-multiarch && \
    for pair in \
      "qemu-arm:/usr/arm-linux-gnueabihf" \
      "qemu-riscv64:/usr/riscv64-linux-gnu" \
      "qemu-mips:/usr/mips-linux-gnu" \
      "qemu-mipsel:/usr/mipsel-linux-gnu"; do \
      bin="${pair%%:*}"; \
      sysroot="${pair#*:}"; \
      mv "/usr/bin/$bin" "/usr/bin/$bin.real"; \
      sed -e "s|@BIN@|$bin|g" -e "s|@SYSROOT@|$sysroot|g" \
        /usr/local/lib/qemu-sysroot-wrapper.sh > "/usr/bin/$bin"; \
      chmod 755 "/usr/bin/$bin"; \
    done && \
    rm -f /usr/local/lib/qemu-sysroot-wrapper.sh
