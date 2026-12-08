# syntax=docker/dockerfile:1.7
FROM python:3.12-slim-bookworm AS builder

RUN pip install --no-cache-dir --target /out/site-packages sqlmap && \
    mkdir -p /out/bin && \
    printf '#!/bin/sh\nexec python3 /opt/pkgs/sqlmap/site-packages/bin/sqlmap "$@"\n' > /out/bin/sqlmap && \
    chmod +x /out/bin/sqlmap

FROM scratch
COPY --from=builder /out/ /
