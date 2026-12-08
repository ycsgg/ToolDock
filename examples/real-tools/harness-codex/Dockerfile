# syntax=docker/dockerfile:1.7
FROM node:22-slim

RUN apt-get update && \
    apt-get install -y --no-install-recommends git ca-certificates && \
    npm install -g @openai/codex && \
    rm -rf /var/lib/apt/lists/* /root/.npm

RUN mkdir -p /root/.codex
COPY config.toml /root/.codex/config.toml
