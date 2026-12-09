# Exposing Products & Managing TLS Certificates (`docs/en/exposing-products.md`)

> **[English](exposing-products.md) | [Português (BR)](../pt-BR/exposing-products.md)**

AI Town keeps control planes completely dark on the public internet while allowing clean, HTTPS-only public exposure for opted-in product apps on 1st-level `<app>.<domain>` hostnames (convention: `app-<name>.<domain>`, compatible with Cloudflare Free Universal SSL).

## Domain & DNS Topology (Minimal Public Exposure + Cloudflare Tunnel)

By default (`public_ingress_mode = "tunnel"`, `expose_node_dns_records = false`), only **`headscale.<domain>`** is exposed unproxied in public DNS; node FQDNs (`hub.internal.<domain>`, `spoke.internal.<domain>`) and admin UIs resolve privately inside Headscale Split-DNS:

| Hostname | Target / DNS Record | Visibility | Certificate Issuer |
|---|---|---|---|
| `headscale.<domain>` | Hub Public IP (`A`/`AAAA`, `proxied = false`) | Public `:443/tcp` & `:3478/udp` | Headscale built-in ACME TLS-ALPN-01 |
| `*.internal.<domain>` (`hub`, `spoke`, `hermes`, `komodo`, `forge`, `registry`, `ci`, `argocd`, `grafana`) | Hub/Spoke Tailnet IPs (`100.64.x.x`) | **Tailnet only** (Headscale `extra_records`) | Caddy (Hub) & cert-manager (Spoke) via **Cloudflare DNS-01** |
| `app-<name>.<domain>` (`tunnel` mode default) | Proxied `CNAME` `<tunnel-id>.cfargotunnel.com` (`proxied = true`) | Cloudflare Edge WAF/DDoS -> outbound `cloudflared` (**0 public Spoke ports**) | Cloudflare Free Universal SSL + internal `cert-manager` DNS-01 to Envoy `public-gateway` |
| `app-<name>.<domain>` (`direct` mode opt-in) | Spoke Public IP (`A`/`AAAA`, `proxied = false`) | Public **HTTPS `:443` only** (`port 80` closed) | cert-manager ClusterIssuer via **Cloudflare DNS-01** |

To enable `cloudflared` in the default `tunnel` mode:
1. Create a Cloudflare Tunnel in Zero Trust pointing each published `app-<name>.<domain>` -> `https://envoy-gateway-system-public-gateway.gateway-system.svc.cluster.local:443` (never to `internal-gateway`).
2. Import the tunnel token via SOPS profile `spoke-cloudflared` (`secrets/examples/cloudflared-tunnel.example.yaml`), set `cloudflare_tunnel_id`, and add exposed labels (e.g., `["app-demo"]`) to `public_app_subdomains` in `terraform.tfvars` (only if not already created via Zero Trust UI).
3. `spoke/clusters/main/platform/cloudflare-tunnel/deployment.yaml` runs rootless `cloudflared` inside `gateway-system`, confined by `constrain-cloudflared` `NetworkPolicy`.

## Exposing a Product Application Safely

1. Copy `spoke/clusters/main/products/_template/` to `spoke/clusters/main/products/<app>/`. The directory name becomes the namespace `product-<app>`; the `ApplicationSet`s in `products/applicationsets.yaml` sync `onboarding/` (namespace, quotas, NetworkPolicies; platform-owned) and `workload/` (your Deployment/Service/HTTPRoute) with separate AppProjects. Reference images by digest, e.g. `registry.internal.<domain>/<org>/<app>@sha256:<digest>` (the `container-delivery` pipeline prints it). Keep staging internal-only; production opts in as below.
2. Explicitly opt the namespace into public routing only if public internet access is intentional:
   ```yaml
   apiVersion: v1
   kind: Namespace
   metadata:
     name: product-myapp
     labels:
       aitown.io/public-ingress: "allowed"
       pod-security.kubernetes.io/enforce: restricted
   ```
3. Attach an `HTTPRoute` to `public-gateway` (`namespace: gateway-system`) for `app-<name>.<domain>`.
4. The ingress `NetworkPolicy` from `gateway-system` pods to your container port lives in `onboarding/` (platform-owned); adjust the port there — product workloads cannot ship `NetworkPolicy` objects.
5. `public-tls-policy`, `public-ratelimit-policy` (120 req/min default), and `public-security-headers` (HSTS, `X-Frame-Options: DENY`, `nosniff`) in `spoke/policies/gateway-policy.yaml` automatically protect every public route.
6. **Admin UIs (`argocd`, `forgejo`, `woodpecker`, `grafana`, `hermes`, `komodo`) MUST NEVER carry `aitown.io/public-ingress: "allowed"`.**
