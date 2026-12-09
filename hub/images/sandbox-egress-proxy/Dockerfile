FROM golang:1.27.5-alpine3.25@sha256:373193bcdbf03ded14f4fce730caddd5fd877bebf719d7829c50a75589e45c8d AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/sandbox-egress-proxy ./cmd/sandbox-egress-proxy
COPY internal/egressproxy ./internal/egressproxy
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/sandbox-egress-proxy ./cmd/sandbox-egress-proxy

FROM alpine:3.25.0@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc
# `apk upgrade` pulls security fixes published after the pinned base digest (the CI image scan gates this).
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates
COPY --from=builder /out/sandbox-egress-proxy /usr/local/bin/sandbox-egress-proxy
USER 65532:65532
EXPOSE 3128
ENTRYPOINT ["/usr/local/bin/sandbox-egress-proxy"]
