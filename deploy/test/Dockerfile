# A Debian 13 machine for the test of the install scripts: systemd boots it,
# and the scripts install their packages with apt. iproute2 makes the LAN
# interface before the gateway's script runs.
FROM debian:trixie
RUN apt-get update \
 && apt-get install -y --no-install-recommends systemd systemd-sysv iproute2 shellcheck \
 && rm -rf /var/lib/apt/lists/*
ARG ARCH
COPY dist/netaccess-${ARCH}/ /opt/netaccess/
COPY test/check.sh /opt/test/check.sh
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
