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
COPY --from=ghcr.io/liana64/landrun:0.1.17@sha256:bad5500bd0e4e1e2e9b85a3691a86ddae2b687f3cf178c557b5d92fe4b986348 /landrun /landrun

USER nobody:nogroup
WORKDIR /config
VOLUME ["/config"]

ENTRYPOINT ["/usr/bin/catatonit", "--", "/landrun", "--best-effort", "--log-level=info", "--env=*", "--ignore-missing", "--rox=/bin,/usr,/lib,/app,/entrypoint.sh", "--ro=/etc,/proc,/sys/fs/cgroup,/dev/urandom", "--rw=/config,/tmp,/var/lib/ntfy,/var/cache/ntfy,/dev/null", "--bind-tcp=8080", "--connect-tcp=53,443", "--", "/entrypoint.sh"]

LABEL org.opencontainers.image.source="https://github.com/binwiederhier/ntfy"
