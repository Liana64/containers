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
COPY --from=ghcr.io/liana64/landrun:0.2.0@sha256:1b0710e7bf89a963438cf117af104e963bd1bcf1f839b0c97729ea85de2f9153 /landrun /landrun

ENTRYPOINT ["/usr/bin/catatonit", "--", "/landrun", "--best-effort", "--log-level=info", "--env=*", "--ignore-missing", "--rox=/bin,/usr,/lib,/cryptpad,/entrypoint.sh", "--ro=/etc,/config,/proc,/sys/fs/cgroup,/dev/urandom", "--rw=/data,/cryptpad/customize,/tmp,/dev/null", "--unrestricted-network", "--", "/entrypoint.sh"]
CMD []

LABEL org.opencontainers.image.source="https://github.com/cryptpad/cryptpad"
