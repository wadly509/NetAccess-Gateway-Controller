# Controller image for the end-to-end test. curl and openssl let the test
# call the API and read the served certificate from inside the container.
FROM debian:trixie-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl openssl \
 && rm -rf /var/lib/apt/lists/*
COPY bin/netaccess-controller-linux /usr/local/bin/netaccess-controller
COPY test/controller.json /etc/netaccess/controller.json
ENTRYPOINT ["netaccess-controller"]
CMD ["run"]
