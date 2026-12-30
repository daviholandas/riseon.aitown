# DNS and TLS

Point the public Headscale hostname to the Bright. Headscale terminates TLS using ACME TLS-ALPN-01 on TCP 443 and serves DERP on UDP 3478. Use a DNS-only Cloudflare record for Headscale.

Caddy binds to the Bright's Tailnet address. It uses Cloudflare DNS-01 for the private Hermes hostname. Set `DOMAIN`, `INTERNAL_DOMAIN` and the Tailnet addresses in the Bright core profile. Provision renders the Headscale configuration from those settings.
