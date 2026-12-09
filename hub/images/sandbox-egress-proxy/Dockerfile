FROM golang:1.27-alpine@sha256:cf2fc05a29c7c40e7e14c6528ed5ca016d2b82daa1104c8004d9679589c7ed4d AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/sandbox-egress-proxy ./cmd/sandbox-egress-proxy
COPY internal/egressproxy ./internal/egressproxy
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/sandbox-egress-proxy ./cmd/sandbox-egress-proxy

FROM alpine:3.21@sha256:bc21487101ae47172509130ee1092cc273a831968d64b617776d1f69c81e42ab
# `apk upgrade` pulls security fixes published after the pinned base digest (the CI image scan gates this).
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates
COPY --from=builder /out/sandbox-egress-proxy /usr/local/bin/sandbox-egress-proxy
USER 65532:65532
EXPOSE 3128
ENTRYPOINT ["/usr/local/bin/sandbox-egress-proxy"]
