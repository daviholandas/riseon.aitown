# Test harness image for tests/e2e/dispatch: the fake GitHub needs git and its
# http-backend, the probe needs bash, and the driver needs the Docker CLI to
# restart containers and inspect what is left behind.
FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
RUN apk upgrade --no-cache && apk add --no-cache bash ca-certificates chromium coreutils docker-cli git git-daemon nodejs
RUN adduser -D -u 1000 fixture && mkdir -p /srv/git && chown fixture:fixture /srv/git
WORKDIR /e2e
COPY web/dashboard/dev/cdp.mjs tests/e2e/dispatch/dashboard.mjs ./
USER 1000:1000
