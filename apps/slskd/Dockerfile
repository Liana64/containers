ARG VERSION
FROM ghcr.io/slskd/slskd:${VERSION}

COPY --from=ghcr.io/liana64/landrun:0.2.0@sha256:1b0710e7bf89a963438cf117af104e963bd1bcf1f839b0c97729ea85de2f9153 /landrun /landrun

RUN \
    apt-get update \
    && apt-get install -y --no-install-recommends catatonit \
    && rm -rf /var/lib/apt/lists/*

USER nobody:nogroup

# soulseek peers listen on arbitrary ports
ENTRYPOINT ["/usr/bin/catatonit", "--", "/landrun", "--best-effort", "--log-level=info", "--env=*", "--ignore-missing", "--unrestricted-network", "--rox=/bin,/lib,/lib64,/usr,/slskd,/entrypoint.sh", "--ro=/etc,/proc,/sys/fs/cgroup,/dev/urandom", "--rw=/app,/config,/media,/tmp,/.net,/dev/null", "--", "/entrypoint.sh"]
CMD ["./slskd"]

LABEL org.opencontainers.image.source="https://github.com/slskd/slskd"
