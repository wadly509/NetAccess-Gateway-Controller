# End-to-end test image: a Debian 13 gateway, with the client in a network namespace.
# The controller's end-to-end test uses it too; sqlite3 lets it read the gateway's database.
FROM debian:trixie
RUN apt-get update && apt-get install -y --no-install-recommends \
        nftables iproute2 dnsmasq-base dhcpcd-base curl ca-certificates bind9-dnsutils iputils-ping tcpdump netcat-openbsd \
        sqlite3 \
    && rm -rf /var/lib/apt/lists/*
COPY bin/netaccess-gateway-linux /usr/local/bin/netaccess-gateway
COPY test/netns.sh /netns.sh
COPY test/e2e.sh /e2e.sh
CMD ["/e2e.sh"]
