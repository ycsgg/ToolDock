# syntax=docker/dockerfile:1.7
FROM python:3.12-slim-bookworm AS builder

ARG PIP_INDEX_URL=https://pypi.org/simple
ENV PIP_INDEX_URL=${PIP_INDEX_URL}

RUN pip install --no-cache-dir --prefer-binary --target /out/site-packages \
      pycryptodome \
      gmssl \
      tenseal \
      gmpy2 \
      sympy \
      ecdsa \
      cryptography \
      numpy \
      "z3-solver==4.13.4.0"

FROM scratch
COPY --from=builder /out/ /
