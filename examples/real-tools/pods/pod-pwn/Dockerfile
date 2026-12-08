# syntax=docker/dockerfile:1.7
FROM debian:bookworm-slim
RUN apt-get update && \
    apt-get install -y --no-install-recommends \
      gdb gcc libc6-dev file python3 python3-pip && \
    pip3 install --break-system-packages --no-cache-dir --prefer-binary pwntools && \
    rm -rf /var/lib/apt/lists/*
