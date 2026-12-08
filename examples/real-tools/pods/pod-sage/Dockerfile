# syntax=docker/dockerfile:1.7
FROM debian:bookworm-slim

RUN apt-get update && \
    apt-get install -y --no-install-recommends \
      sagemath && \
    rm -rf /var/lib/apt/lists/*
