# syntax=docker/dockerfile:1.7
FROM python:3.12-slim-bookworm AS builder

RUN mkdir -p /out && \
    cp -a /usr/local/. /out/ && \
    mkdir -p /out/lib && \
    for dir in /usr/lib/*-linux-gnu /lib/*-linux-gnu; do \
      [ -d "$dir" ] || continue; \
      for pat in 'libssl.so*' 'libcrypto.so*' 'libffi.so*' 'libexpat.so*' 'libsqlite3.so*' 'libz.so*' 'libbz2.so*' 'liblzma.so*' 'libreadline.so*' 'libtinfo.so*' 'libncursesw.so*' 'libmpdec.so*'; do \
        cp -a "$dir"/$pat /out/lib/ 2>/dev/null || true; \
      done; \
    done && \
    rm -rf /out/share/doc /out/share/man /out/lib/python3.12/test

# Self-contained read-only Python 3.12 runtime layer (mounted via Docker 28+ type=image)
FROM scratch
COPY --from=builder /out/ /
