FROM debian:13

ARG PIG_VERSION=1.13.0
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && curl -fsSL https://repo.pigsty.io/pig -o /tmp/install-pig \
    && bash /tmp/install-pig "$PIG_VERSION" \
    && rm -f /tmp/install-pig /tmp/pig_*.deb \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /root
CMD ["/bin/bash"]
