#!/usr/bin/env bash
# Boots the image of test/Dockerfile with systemd and runs test/check.sh in
# it. The container is privileged for nftables, tc and the LAN interface.
# This script runs on the Mac, so it sticks to bash 3.2.
set -euo pipefail

name=netaccess-deploy-test-$$
trap 'docker rm -f "$name" >/dev/null 2>&1 || true' EXIT
docker run -d --name "$name" --privileged --cgroupns=private \
  --tmpfs /run --tmpfs /run/lock netaccess-deploy-test >/dev/null

state=
for _ in $(seq 60); do
  state=$(docker exec "$name" systemctl is-system-running 2>/dev/null || true)
  [[ $state == running || $state == degraded ]] && break
  sleep 1
done
if [[ $state != running && $state != degraded ]]; then
  echo "FAIL: systemd did not boot in the container (state '$state')" >&2
  exit 1
fi
docker exec "$name" bash /opt/test/check.sh
