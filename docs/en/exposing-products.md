# Exposing Products & Managing TLS Certificates (`docs/en/exposing-products.md`)

> **[English](exposing-products.md) | [Português (BR)](../pt-BR/exposing-products.md)**

AI Town keeps control planes completely dark on the public internet while allowing clean, HTTPS-only public exposure for opted-in product apps on `.apps.<domain>`.

## Domain & DNS Topology (Cloudflare DNS-Only)

Configure Cloudflare DNS (`proxied = false` — orange cloud **OFF**) so ACME TLS-ALPN-01 on Headscale works directly:

| Hostname | Target Node | Visibility | Certificate Issuer |
|---|---|---|---|
| `headscale.<domain>` | Hub Public IPv4/IPv6 | Public `:443/tcp` & `:3478/udp` | Headscale built-in ACME TLS-ALPN-01 |
| `*.internal.<domain>` (`hermes`, `komodo`, `hindsight`, `forge`, `registry`, `ci`, `argocd`, `grafana`) | Hub/Spoke Tailnet IPs | **Tailnet only** (Headscale `extra_records`) | Caddy (Hub) & cert-manager (Spoke) via **Cloudflare DNS-01** |
| `*.apps.<domain>` | Spoke Public IPv4/IPv6 | Public **HTTPS `:443` only** (`port 80` closed) | cert-manager ClusterIssuer via **Cloudflare DNS-01** |

## Exposing a Product Application Safely

1. Deploy your product manifests under `spoke/clusters/main/products/<app>/` (starting from `products/_template/`).
2. Explicitly opt the namespace into public routing only if public internet access is intentional:
   ```yaml
   apiVersion: v1
   kind: Namespace
   metadata:
     name: products-myapp
     labels:
       aitown.io/public-ingress: "allowed"
       pod-security.kubernetes.io/enforce: restricted
   ```
3. Attach an `HTTPRoute` to `public-gateway` (`namespace: gateway-system`) for `<app>.apps.<domain>`.
4. Add a `NetworkPolicy` allowing ingress strictly from `gateway-system` pods to your application container port.
5. `public-tls-policy`, `public-ratelimit-policy` (120 req/min default), and `public-security-headers` (HSTS, `X-Frame-Options: DENY`, `nosniff`) in `spoke/policies/gateway-policy.yaml` automatically protect every public route.
6. **Admin UIs (`argocd`, `forgejo`, `woodpecker`, `grafana`, `hermes`, `komodo`) MUST NEVER carry `aitown.io/public-ingress: "allowed"`.**
