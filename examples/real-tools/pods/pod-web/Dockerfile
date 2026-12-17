# syntax=docker/dockerfile:1.7
FROM debian:bookworm-slim

ARG APT_MIRROR=
ENV DEBIAN_FRONTEND=noninteractive

RUN if [ -n "$APT_MIRROR" ]; then \
      sed -i "s|http://deb.debian.org|${APT_MIRROR}|g; s|http://security.debian.org|${APT_MIRROR}|g" /etc/apt/sources.list.d/debian.sources 2>/dev/null || true; \
    fi && \
    apt-get update && \
    apt-get install -y --no-install-recommends \
      curl dnsutils whois jq ca-certificates bash && \
    rm -rf /var/lib/apt/lists/*
