ARG VERSION
FROM ghcr.io/slskd/slskd:${VERSION}

COPY --from=ghcr.io/liana64/landrun:0.1.17@sha256:bad5500bd0e4e1e2e9b85a3691a86ddae2b687f3cf178c557b5d92fe4b986348 /landrun /landrun

RUN \
    apt-get update \
    && apt-get install -y --no-install-recommends catatonit \
    && rm -rf /var/lib/apt/lists/*

USER nobody:nogroup

# soulseek peers listen on arbitrary ports
ENTRYPOINT ["/usr/bin/catatonit", "--", "/landrun", "--best-effort", "--log-level=info", "--env=*", "--ignore-missing", "--unrestricted-network", "--rox=/bin,/lib,/lib64,/usr,/slskd,/entrypoint.sh", "--ro=/etc,/proc,/sys/fs/cgroup,/dev/urandom", "--rw=/app,/config,/media,/tmp,/.net,/dev/null", "--", "/entrypoint.sh"]
CMD ["./slskd"]

LABEL org.opencontainers.image.source="https://github.com/slskd/slskd"
