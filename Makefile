SHELL := /bin/sh
HOST_OS := $(shell uname -s | tr '[:upper:]' '[:lower:]')
HOST_ARCH_RAW := $(shell uname -m)
HOST_ARCH := $(if $(filter arm64 aarch64,$(HOST_ARCH_RAW)),arm64,amd64)

.PHONY: build build-toolbus build-cli poc poc-down clean

build: build-toolbus build-cli

build-toolbus:
	docker buildx build --target toolbus -t tooldock/toolbus:local --load .

build-cli:
	mkdir -p bin
	docker buildx build --target cli-export \
		--build-arg CLI_OS=$(HOST_OS) \
		--build-arg CLI_ARCH=$(HOST_ARCH) \
		--output type=local,dest=./bin .
	chmod +x ./bin/tooldock ./bin/toolbus-mcp

poc:
	./examples/poc/verify.sh

poc-down:
	@if [ -f examples/poc/generated/docker-compose.generated.yml ]; then \
		docker compose -f examples/poc/generated/docker-compose.generated.yml down -v --remove-orphans; \
	fi

clean: poc-down
	rm -rf bin examples/poc/generated examples/poc/workspace
