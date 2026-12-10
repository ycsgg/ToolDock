# syntax=docker/dockerfile:1.7

FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS builder
WORKDIR /src

ARG TARGETOS
ARG TARGETARCH
ARG CLI_OS
ARG CLI_ARCH

COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal

RUN go test -v ./...

# Build static multi-arch Linux ToolBus binaries (zero libc dependency)
RUN set -eu; \
    BIN_ARCH="${TARGETARCH:-$(go env GOARCH)}"; \
    OUT_CLI_OS="${CLI_OS:-${TARGETOS:-$(go env GOOS)}}"; \
    OUT_CLI_ARCH="${CLI_ARCH:-${BIN_ARCH}}"; \
    mkdir -p /out/arch/linux-arm64 /out/arch/linux-amd64 /out/bin /cli; \
    CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o /out/arch/linux-arm64/tool-agent  ./cmd/tool-agent; \
    CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o /out/arch/linux-arm64/tool-shim   ./cmd/tool-shim; \
    CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o /out/arch/linux-arm64/tool-broker ./cmd/tool-broker; \
    CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o /out/arch/linux-arm64/toolbus-mcp ./cmd/toolbus-mcp; \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/arch/linux-amd64/tool-agent  ./cmd/tool-agent; \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/arch/linux-amd64/tool-shim   ./cmd/tool-shim; \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/arch/linux-amd64/tool-broker ./cmd/tool-broker; \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/arch/linux-amd64/toolbus-mcp ./cmd/toolbus-mcp; \
    cp "/out/arch/linux-${BIN_ARCH}/tool-agent"  /out/bin/tool-agent; \
    cp "/out/arch/linux-${BIN_ARCH}/tool-shim"   /out/bin/tool-shim; \
    cp "/out/arch/linux-${BIN_ARCH}/tool-broker" /out/bin/tool-broker; \
    cp "/out/arch/linux-${BIN_ARCH}/toolbus-mcp" /out/bin/toolbus-mcp; \
    CGO_ENABLED=0 GOOS="${OUT_CLI_OS}" GOARCH="${OUT_CLI_ARCH}" go build -trimpath -ldflags="-s -w" -o /cli/tooldock ./cmd/tooldock; \
    CGO_ENABLED=0 GOOS="${OUT_CLI_OS}" GOARCH="${OUT_CLI_ARCH}" go build -trimpath -ldflags="-s -w" -o /cli/toolbus-mcp ./cmd/toolbus-mcp

# Tiny read-only OCI image mounted into Pods at /opt/tooldock via Docker 28+ type=image
FROM scratch AS toolbus
COPY --from=builder /out/ /

# Export stage for building the host `tooldock` and `toolbus-mcp` binaries without requiring host Go
FROM scratch AS cli-export
COPY --from=builder /cli/tooldock /tooldock
COPY --from=builder /cli/toolbus-mcp /toolbus-mcp
