FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build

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
