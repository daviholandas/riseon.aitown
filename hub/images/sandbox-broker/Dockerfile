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
# Non-root broker (uid 1000 matches sandbox/Hermes uid so per-task workspace dirs are accessible).
# Supplementary groups (host docker GID, broker socket GID) come from compose `group_add`.
# Directories are pre-created so first-use named volumes inherit uid 1000 ownership.
RUN adduser -D -u 1000 broker && \
    mkdir -p /run/sandbox-broker /var/lib/aitown/workspaces && \
    chown 1000:1000 /run/sandbox-broker /var/lib/aitown/workspaces
USER 1000:1000
ENTRYPOINT ["/usr/local/bin/sandbox-broker"]
