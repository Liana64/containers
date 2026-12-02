ARG VERSION
FROM docker.io/library/alpine:3.24

ARG TARGETPLATFORM
ARG VERSION
ARG CHANNEL

ENV UMASK="0002" \
    TZ="Etc/UTC"

ENV \
    DOTNET_EnableDiagnostics="0" \
    LIDARR__UPDATE__BRANCH="${CHANNEL}"

USER root
WORKDIR /app

#hadolint ignore=DL3018,DL3059
RUN \
    apk add --no-cache \
    bash \
    ca-certificates \
    catatonit \
    chromaprint \
    coreutils \
    curl \
    icu-libs \
    jo \
    jq \
    libintl \
    nano \
    sqlite-libs \
    trurl \
    tzdata \
    && \
    case "${TARGETPLATFORM}" in \
    'linux/amd64') export ARCH='x64' ;; \
    'linux/arm64') export ARCH='arm64' ;; \
    esac \
    && mkdir -p /app/bin \
    && curl -fsSL "https://lidarr.servarr.com/v1/update/${LIDARR__UPDATE__BRANCH}/updatefile?version=${VERSION}&os=linuxmusl&runtime=netcore&arch=${ARCH}" \
    | tar xzf - -C /app/bin --strip-components=1 \
    && printf "UpdateMethod=docker\nBranch=%s\nPackageVersion=%s\nPackageAuthor=[Liana64](https://github.com/Liana64)\n" "${LIDARR__UPDATE__BRANCH}" "${VERSION}" > /app/package_info \
    && chown -R root:root /app && chmod -R 755 /app \
    && rm -rf /tmp/* /app/bin/Lidarr.Update /app/bin/fpcalc

COPY ./apps/lidarr/entrypoint.sh /entrypoint.sh
COPY --from=ghcr.io/liana64/landrun:0.1.17@sha256:bad5500bd0e4e1e2e9b85a3691a86ddae2b687f3cf178c557b5d92fe4b986348 /landrun /landrun

USER nobody:nogroup
WORKDIR /config
VOLUME ["/config"]

ENTRYPOINT ["/usr/bin/catatonit", "--", "/landrun", "--best-effort", "--log-level=info", "--env=*", "--ignore-missing", "--rox=/bin,/usr,/lib,/app,/entrypoint.sh", "--ro=/etc,/proc,/sys/fs/cgroup,/dev/urandom", "--rw=/config,/tmp,/media,/dev/null", "--bind-tcp=8686", "--connect-tcp=53,80,443,465,587,5432,7878,8080,8096,8191,8686,8989,9696", "--", "/entrypoint.sh"]

LABEL org.opencontainers.image.source="https://github.com/Lidarr/Lidarr"
