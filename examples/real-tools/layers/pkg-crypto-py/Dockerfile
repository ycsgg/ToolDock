# syntax=docker/dockerfile:1.7
FROM python:3.12-slim-bookworm AS builder

RUN pip install --no-cache-dir --prefer-binary --target /out/site-packages \
      numpy \
      "z3-solver==4.13.4.0" \
      pycryptodome \
      gmssl

FROM scratch
COPY --from=builder /out/ /
