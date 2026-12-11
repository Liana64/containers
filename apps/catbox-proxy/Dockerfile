FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build

ARG TARGETOS
ARG TARGETARCH

ENV CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOTOOLCHAIN=local GOPROXY=off

WORKDIR /src

COPY ./apps/catbox-proxy/go.mod ./apps/catbox-proxy/main.go ./

RUN go build -trimpath -buildvcs=false -ldflags='-s -w' -o /catbox-proxy .

FROM scratch

COPY --from=build /catbox-proxy /app/catbox-proxy

USER 1000:1000

ENTRYPOINT ["/app/catbox-proxy"]

LABEL org.opencontainers.image.source="https://github.com/Liana64/containers"
