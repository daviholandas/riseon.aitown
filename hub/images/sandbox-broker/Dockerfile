FROM golang:1.27-alpine AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/sandbox-broker ./cmd/sandbox-broker
COPY internal/sandboxbroker ./internal/sandboxbroker
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/sandbox-broker ./cmd/sandbox-broker

FROM alpine:3.21
RUN apk add --no-cache ca-certificates
COPY --from=builder /out/sandbox-broker /usr/local/bin/sandbox-broker
ENTRYPOINT ["/usr/local/bin/sandbox-broker"]
