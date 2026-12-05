# End-to-end test image: a Debian 13 gateway, with the client in a network namespace.
FROM debian:trixie
RUN apt-get update && apt-get install -y --no-install-recommends \
        nftables iproute2 dnsmasq-base dhcpcd-base curl ca-certificates bind9-dnsutils iputils-ping tcpdump netcat-openbsd \
    && rm -rf /var/lib/apt/lists/*
COPY bin/netaccess-gateway-linux /usr/local/bin/netaccess-gateway
COPY test/e2e.sh /e2e.sh
CMD ["/e2e.sh"]
