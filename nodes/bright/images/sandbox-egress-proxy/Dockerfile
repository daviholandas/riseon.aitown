FROM golang:1.27.5-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/sandbox-egress-proxy ./cmd/sandbox-egress-proxy
COPY internal/egressproxy ./internal/egressproxy
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/sandbox-egress-proxy ./cmd/sandbox-egress-proxy

FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
# `apk upgrade` pulls security fixes published after the pinned base digest (the CI image scan gates this).
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates
COPY --from=builder /out/sandbox-egress-proxy /usr/local/bin/sandbox-egress-proxy
USER 65532:65532
EXPOSE 3128
ENTRYPOINT ["/usr/local/bin/sandbox-egress-proxy"]
