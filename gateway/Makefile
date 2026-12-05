ARCH ?= $(shell go env GOARCH)

.PHONY: build test e2e

# Linux binary for the gateway VM (ARCH=arm64 for UTM on Apple Silicon, ARCH=amd64 for a PC).
build:
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -o bin/netaccess-gateway-linux ./cmd/netaccess-gateway

test:
	go test ./...

# Runs test/e2e.sh in a privileged Debian 13 container (needs Docker and internet).
e2e: build
	docker build -q -t netaccess-gateway-e2e -f test/Dockerfile .
	docker run --rm --privileged netaccess-gateway-e2e
