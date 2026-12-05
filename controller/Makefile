ARCH ?= $(shell go env GOARCH)

.PHONY: build test e2e-controller

# Linux binary (ARCH=arm64 for Apple Silicon and the Raspberry Pi, ARCH=amd64 for a PC or most VPS).
build:
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -o bin/netaccess-controller-linux ./cmd/netaccess-controller

test:
	go test ./...

# Runs Postgres and the controller in Docker, and tests them with test/e2e.sh.
e2e-controller: build
	docker build -q -t netaccess-controller-e2e -f test/Dockerfile .
	bash test/e2e.sh
