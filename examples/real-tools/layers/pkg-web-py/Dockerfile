# syntax=docker/dockerfile:1.7
FROM python:3.12-slim-bookworm AS builder

ARG PIP_INDEX_URL=https://pypi.org/simple
ENV PIP_INDEX_URL=${PIP_INDEX_URL}

RUN pip install --no-cache-dir --prefer-binary --target /out/site-packages \
      sqlmap \
      requests \
      httpx \
      beautifulsoup4 \
      lxml \
      pyjwt \
      urllib3 \
      aiohttp \
      httpie && \
    mkdir -p /out/bin && \
    if [ -d /out/site-packages/bin ]; then \
      cp -a /out/site-packages/bin/. /out/bin/ && \
      for f in /out/bin/*; do \
        if [ -f "$f" ] && head -n 1 "$f" | grep -q '^#!/usr/local/bin/python'; then \
          sed -i '1s|^#!/usr/local/bin/python.*|#!/opt/rt/py312/bin/python3|' "$f"; \
        fi; \
      done; \
    fi && \
    chmod 755 /out/bin/*

FROM scratch
COPY --from=builder /out/ /
