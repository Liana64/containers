FROM docker.io/library/alpine:3.20

ARG TARGETPLATFORM
ARG VERSION
ARG CHANNEL

ENV UMASK="0002" \
    TZ="Etc/UTC"

ENV NTFY_LISTEN_HTTP=":8080" \
    NTFY_CACHE_FILE="/config/cache.db" \
    NTFY_AUTH_FILE="/config/auth.db"

USER root
WORKDIR /app

#hadolint ignore=DL3018
RUN \
    apk add --no-cache \
        bash \
        ca-certificates \
        catatonit \
        curl \
        jo \
        jq \
        nano \
        tzdata \
    && \
    case "${TARGETPLATFORM}" in \
    'linux/amd64') export ARCH='amd64' ;; \
    'linux/arm64') export ARCH='arm64' ;; \
    esac \
    && mkdir -p /app/bin \
    && curl -fsSL "https://github.com/binwiederhier/ntfy/releases/download/v${VERSION}/ntfy_${VERSION}_linux_${ARCH}.tar.gz" \
        | tar xzf - -C /app/bin --strip-components=1 \
    && chown -R root:root /app && chmod -R 755 /app \
    && rm -rf /tmp/*

COPY ./apps/ntfy/entrypoint.sh /entrypoint.sh
COPY --from=ghcr.io/liana64/landrun:0.2.0@sha256:1b0710e7bf89a963438cf117af104e963bd1bcf1f839b0c97729ea85de2f9153 /landrun /landrun

USER nobody:nogroup
WORKDIR /config
VOLUME ["/config"]

ENTRYPOINT ["/usr/bin/catatonit", "--", "/landrun", "--best-effort", "--log-level=info", "--env=*", "--ignore-missing", "--rox=/bin,/usr,/lib,/app,/entrypoint.sh", "--ro=/etc,/proc,/sys/fs/cgroup,/dev/urandom", "--rw=/config,/tmp,/var/lib/ntfy,/var/cache/ntfy,/dev/null", "--bind-tcp=8080", "--connect-tcp=53,443", "--", "/entrypoint.sh"]

LABEL org.opencontainers.image.source="https://github.com/binwiederhier/ntfy"
