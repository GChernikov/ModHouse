# GoReleaser supplies the already-built binaries in platform directories.
FROM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2

RUN apk add --no-cache git ca-certificates \
    && addgroup -S -g 65532 modhouse \
    && adduser -S -D -H -u 65532 -G modhouse modhouse \
    && mkdir -p /workspace \
    && chown 65532:65532 /workspace

ARG TARGETPLATFORM
COPY ${TARGETPLATFORM}/modhouse /usr/local/bin/modhouse
COPY LICENSE THIRD_PARTY_LICENSES.txt /usr/share/licenses/modhouse/

LABEL org.opencontainers.image.source="https://github.com/GChernikov/ModHouse" \
      org.opencontainers.image.description="SQL-first migration tool for ClickHouse" \
      org.opencontainers.image.licenses="Apache-2.0"

ENV HOME=/tmp
WORKDIR /workspace
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/modhouse"]
