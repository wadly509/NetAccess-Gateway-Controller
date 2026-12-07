ARCH ?= $(shell go env GOARCH)

.PHONY: build test e2e-controller e2e-dashboard

# Linux binary (ARCH=arm64 for Apple Silicon and the Raspberry Pi, ARCH=amd64 for a PC or most VPS).
build:
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -o bin/netaccess-controller-linux ./cmd/netaccess-controller

test:
	go test ./...

# Runs Postgres, the controller and a gateway in Docker, and tests them with
# test/e2e.sh. The gateway uses the image of its own end-to-end test.
e2e-controller: build
	$(MAKE) -C ../gateway build ARCH=$(ARCH)
	docker build -q -t netaccess-controller-e2e -f test/Dockerfile .
	docker build -q -t netaccess-gateway-e2e -f ../gateway/test/Dockerfile ../gateway
	bash test/e2e.sh

# Runs Postgres and the controller in Docker, and tests the dashboard with
# curl (test/e2e-dashboard.sh). It needs no gateway. Its image has its own
# name, so it can run next to e2e-controller.
e2e-dashboard: build
	docker build -q -t netaccess-controller-dashboard-e2e -f test/Dockerfile .
	bash test/e2e-dashboard.sh
