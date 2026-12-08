FROM golang:1.27-alpine AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/sandbox-egress-proxy ./cmd/sandbox-egress-proxy
COPY internal/egressproxy ./internal/egressproxy
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/sandbox-egress-proxy ./cmd/sandbox-egress-proxy

FROM alpine:3.21
RUN apk add --no-cache ca-certificates
COPY --from=builder /out/sandbox-egress-proxy /usr/local/bin/sandbox-egress-proxy
USER 65532:65532
EXPOSE 3128
ENTRYPOINT ["/usr/local/bin/sandbox-egress-proxy"]
