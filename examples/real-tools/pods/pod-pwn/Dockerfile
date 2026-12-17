# syntax=docker/dockerfile:1.7
FROM debian:bookworm-slim

ARG APT_MIRROR=
ENV DEBIAN_FRONTEND=noninteractive

RUN if [ -n "$APT_MIRROR" ]; then \
      sed -i "s|http://deb.debian.org|${APT_MIRROR}|g; s|http://security.debian.org|${APT_MIRROR}|g" /etc/apt/sources.list.d/debian.sources 2>/dev/null || true; \
    fi && \
    apt-get update && \
    arch="$(dpkg --print-architecture)" && \
    cross_pkg="" && \
    if [ "$arch" != "amd64" ]; then cross_pkg="binutils-x86-64-linux-gnu"; fi && \
    if [ "$arch" != "arm64" ]; then cross_pkg="$cross_pkg binutils-aarch64-linux-gnu"; fi && \
    apt-get install -y --no-install-recommends \
      gdb gcc libc6-dev binutils $cross_pkg file ca-certificates bash && \
    rm -rf /var/lib/apt/lists/* && \
    mv /usr/bin/gdb /usr/bin/gdb.real && \
    printf '#!/bin/sh\nexec env -u PYTHONHOME -u PYTHONPATH -u LD_LIBRARY_PATH /usr/bin/gdb.real "$@"\n' > /usr/bin/gdb && \
    chmod +x /usr/bin/gdb
