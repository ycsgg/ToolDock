# syntax=docker/dockerfile:1.7
FROM python:3.12-slim-bookworm AS builder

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
    pip install --no-cache-dir --prefer-binary --target /out/site-packages \
      web3 \
      eth-abi \
      eth-account \
      eth-utils \
      "eth-hash[pycryptodome]" \
      rlp \
      py-solc-x \
      pycryptodome \
      crytic-compile

FROM scratch
COPY --from=builder /out/ /
