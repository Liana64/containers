FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build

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
