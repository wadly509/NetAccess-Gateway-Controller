ARCH ?= $(shell go env GOARCH)
BUNDLE := netaccess-$(ARCH)

.PHONY: dist test

# The bundle to copy to a Debian 13 machine: both binaries, the install
# scripts, the systemd units and the example gateway config
# (ARCH=arm64 for a Raspberry Pi or UTM on Apple Silicon, ARCH=amd64 for a PC or most VPS).
dist:
	$(MAKE) -C ../gateway build ARCH=$(ARCH)
	$(MAKE) -C ../controller build ARCH=$(ARCH)
	rm -rf dist/$(BUNDLE) && mkdir -p dist/$(BUNDLE)
	cp ../gateway/bin/netaccess-gateway-linux dist/$(BUNDLE)/netaccess-gateway
	cp ../controller/bin/netaccess-controller-linux dist/$(BUNDLE)/netaccess-controller
	cp ../gateway/deploy/gateway.example.json ../gateway/deploy/netaccess-gateway.service \
		../controller/deploy/netaccess-controller.service dist/$(BUNDLE)/
	cp common.sh install-gateway.sh install-controller.sh install-all-in-one.sh \
		netaccess-backup netaccess-backup.service netaccess-backup.timer dist/$(BUNDLE)/
	tar -C dist -czf dist/$(BUNDLE).tar.gz $(BUNDLE)

# Runs the install scripts, the backup and the restore in a Debian 13
# container booted with systemd (needs Docker and internet, about 3 minutes).
test: dist
	docker build -q --build-arg ARCH=$(ARCH) -t netaccess-deploy-test -f test/Dockerfile .
	bash test/run.sh
