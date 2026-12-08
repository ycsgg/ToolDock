# syntax=docker/dockerfile:1.7
FROM alpine:3.21 AS builder

ARG JADX_VERSION=1.5.1
RUN apk add --no-cache curl unzip && \
    mkdir -p /out && \
    curl -fsSL "https://github.com/skylot/jadx/releases/download/v${JADX_VERSION}/jadx-${JADX_VERSION}.zip" -o /tmp/jadx.zip && \
    unzip -q /tmp/jadx.zip -d /out && \
    chmod +x /out/bin/jadx /out/bin/jadx-gui && \
    rm -f /tmp/jadx.zip

FROM scratch
COPY --from=builder /out/ /
