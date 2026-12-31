# Sidecar of the proof: the fake provider and the MCP relay. It is the only
# network neighbour of a CLI container.
# Build context: proof/agent-clis
FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c
COPY build/proof-server /usr/local/bin/proof-server
USER 65534:65534
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/proof-server"]
