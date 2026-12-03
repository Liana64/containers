ARG VERSION
FROM docker.io/cryptpad/cryptpad:version-${VERSION}

ARG TARGETPLATFORM
ARG CHANNEL

USER root

#hadolint ignore=DL3008
RUN \
    apt-get update \
    && apt-get install -y --no-install-recommends catatonit \
    && rm -rf /var/lib/apt/lists/*

USER cryptpad

RUN ./install-onlyoffice.sh --accept-license

COPY ./apps/cryptpad/entrypoint.sh /entrypoint.sh
COPY --from=ghcr.io/liana64/landrun:0.1.17@sha256:bad5500bd0e4e1e2e9b85a3691a86ddae2b687f3cf178c557b5d92fe4b986348 /landrun /landrun

ENTRYPOINT ["/usr/bin/catatonit", "--", "/landrun", "--best-effort", "--log-level=info", "--env=*", "--ignore-missing", "--rox=/bin,/usr,/lib,/cryptpad,/entrypoint.sh", "--ro=/etc,/config,/proc,/sys/fs/cgroup,/dev/urandom", "--rw=/data,/cryptpad/customize,/tmp,/dev/null", "--unrestricted-network", "--", "/entrypoint.sh"]
CMD []

LABEL org.opencontainers.image.source="https://github.com/cryptpad/cryptpad"
