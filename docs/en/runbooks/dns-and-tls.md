[English](dns-and-tls.md) | [Português](../../pt-BR/runbooks/dns-and-tls.md)

# Runbook: DNS, TLS, and Controlled Public Exposure

This runbook documents certificate issuance, Headscale MagicDNS naming, and how internal vs. public HTTP routing works across the **Hub** and **Spoke** nodes without opening port `80/tcp` on the public internet.

## 1. DNS Record Layout (Cloudflare)

Only `headscale.<domain>` requires unproxied DNS (`proxied=false`) so ACME TLS-ALPN-01 (`443/tcp`) and DERP STUN (`3478/udp`) reach the Hub directly. Public product traffic uses 1st-level `app-<name>.<domain>` Cloudflare-proxied Tunnel `CNAME` records (`proxied=true`, compatible with Free Universal SSL) routed via outbound `cloudflared`, while `hub.*`, `spoke.*`, and admin UIs stay inside Headscale Split-DNS:

| Record Pattern | Target | Proxy | Purpose |
|---|---|---|---|
| `headscale.<domain>` | Hub IPv4/IPv6 | `false` | Headscale ACME (`443/tcp`) & DERP (`3478/udp`) |
| `*.internal.example.com` (`hub`, `spoke`, admin UIs) | Tailnet IPs / Internal Gateway | Tailnet DNS | Private nodes & control-plane services |
| `app-<name>.example.com` (`tunnel` default) | `<tunnel-id>.cfargotunnel.com` (`CNAME`) | `true` | Cloudflare Free Universal SSL WAF/DDoS -> outbound `cloudflared` -> Envoy `public-gateway` (0 public Spoke ports) |
| `app-<name>.example.com` (`direct` opt-in) | Spoke Public Gateway IPv4/IPv6 | `false` | Direct opted-in public product workloads (`443/tcp` only) |

## 2. Hub TLS Architecture

- **Headscale (`:443/tcp` + `:3478/udp`)**: Obtains its ACME certificate via **TLS-ALPN-01** directly on port `443`. Port `80/tcp` remains closed by `nftables`.
- **Caddy (Tailnet Reverse Proxy)**: Obtains wildcard certificates for `*.internal.example.com` via **Cloudflare DNS-01** using an API token scoped solely to `Zone:DNS:Edit` on the target zone, injected at runtime via SOPS streaming.
- Caddy listens only on Tailnet / loopback interfaces so Hub UIs (Komodo, Hermes Dashboard) are never reachable from the public internet.

## 3. Spoke TLS & Gateway Architecture

The Spoke cluster separates traffic at the Envoy Gateway layer (`spoke/clusters/main/platform/envoy-routes/internal-routes.yaml` and `spoke/policies/gateway-policy.yaml`):

1. **`internal-gateway` (`*.internal.example.com`)**
   - Bound exclusively to Tailnet-private connectivity.
   - Accepts `HTTPRoute` objects from namespaces carrying `aitown.io/internal-ingress: "allowed"`.
   - Hosts `forgejo-internal`, `woodpecker-internal`, `argocd-internal`, and `grafana-internal`.

2. **`public-gateway` (`*.example.com` for 1st-level `app-<name>.example.com` routes)**
   - In the default `tunnel` mode (`spoke_public_ingress_mode: "tunnel"`), reachable strictly via outbound `cloudflared` (`spoke/clusters/main/platform/cloudflare-tunnel/deployment.yaml`) with **zero open HTTP/HTTPS ports** on the Spoke firewall (`443/tcp` opens only when `direct` mode is opted in). `direct` mode is not supported by the shipped manifests (`public-gateway` is `ClusterIP`), and host `nftables` does not block the port 443 that K3s ServiceLB publishes for `internal-gateway`: keep it closed in the provider firewall.
   - **Default-closed by namespace policy**: rejects routes unless the workload namespace explicitly sets the label `aitown.io/public-ingress: "allowed"` and provides a dedicated NetworkPolicy allowing traffic from Envoy Gateway.
   - Protected by Envoy Gateway policies in `spoke/policies/gateway-policy.yaml`:
     - `ClientTrafficPolicy`: TLS `1.3` minimum version and native security headers (`HSTS`, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy`) via `headers.lateResponseHeaders`.
     - `BackendTrafficPolicy`: `120 req/min` rate limiting.

3. **`cert-manager` DNS-01**
   - All Spoke TLS certificates are issued via Cloudflare DNS-01 ACME challenges, keeping HTTP-01 (`80/tcp`) permanently unnecessary and blocked.

## 4. Rotating the Cloudflare DNS-01 Token

1. Create a replacement Cloudflare API token restricted strictly to the target zone (`Zone:DNS:Edit`).
2. Update the workstation SOPS secret profile (`cloudflare-dns`) using `aitown configure secrets`.
3. Re-stream secrets to Hub and Spoke via `make secrets-apply`.
4. Verify certificate renewal health with `./bin/aitown smoke` and `./bin/aitown security audit --static`.

## 5. Checklist Before Exposing Any Product on `app-<name>.example.com`

- Confirm namespace Pod Security Admission is `restricted` (default for `products`).
- Confirm a default-deny `NetworkPolicy` exists in the product namespace alongside an explicit allow rule strictly from the Envoy Gateway pod selector to the app port.
- Add `aitown.io/public-ingress: "allowed"` only to that specific product namespace—never to `forge`, `ci`, `monitoring`, or `argocd`.
- Attach an `HTTPRoute` referencing `public-gateway` and verify TLS 1.3 + security headers after Argo CD syncs.

## Related Documentation

- [Exposing Products Safely](../exposing-products.md)
- [Security Model](../security-model.md)
- [Bootstrap Runbook](bootstrap.md)
