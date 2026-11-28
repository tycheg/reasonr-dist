# syntax=docker/dockerfile:1
# The reasonrd image (plan 0024, decision 7): the official linux build on
# debian:trixie-slim — glibc, so that binary plugins load. The build
# context holds linux-amd64/reasonrd and linux-arm64/reasonrd (the release
# workflow; make image — the one of its platform).
# A plugin is added by COPY and plugins: in the configuration:
#
#   FROM ghcr.io/tycheg/reasonrd:0.2.1
#   COPY acme-kind.so /opt/reasonr/plugins/
FROM debian:trixie-slim
ARG TARGETARCH
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/* \
	&& useradd --system --uid 10001 --home-dir /var/lib/reasonr --create-home reasonr
COPY --chmod=755 linux-${TARGETARCH}/reasonrd /usr/local/bin/reasonrd
USER reasonr
WORKDIR /var/lib/reasonr
EXPOSE 8080
ENTRYPOINT ["reasonrd"]
