[English](ADR-0004-envoy-gateway-cert-manager-dns01.md) | [Português](../../pt-BR/adr/ADR-0004-envoy-gateway-cert-manager-dns01.md)

# ADR-0004: Envoy Gateway Isolation & cert-manager DNS-01 TLS

> **Note (V2):** the nodes are now named `bright` (VPS 1, formerly "Hub") and `handover` (VPS 2, formerly "Spoke" or "products node"). This record keeps the names of its time.

- **Status:** Accepted
- **Scope:** Spoke cluster ingress, TLS automation, and product publication

## Context

A self-hosted platform needs a strict architectural boundary between **internal control-plane UIs** (Forgejo, Woodpecker, Argo CD, Grafana) and **user-facing products**, while ensuring valid TLS certificates everywhere without exposing port `80/tcp` for HTTP-01 challenges or accidentally publishing internal admin portals to the internet.

## Decision

1. **Two Distinct Envoy Gateways + Zero-Port Cloudflare Tunnel (`spoke/clusters/main/platform/`):**
   - `internal-gateway` (`*.internal.example.com`): Private to the Tailnet (`aitown.io/internal-ingress: "allowed"`).
   - `public-gateway` (`*.example.com` for 1st-level `app-<name>.example.com` products): Defaulted to `spoke_public_ingress_mode: "tunnel"` via rootless `cloudflared` (`cloudflare-tunnel/deployment.yaml`, NetworkPolicy `constrain-cloudflared`) behind Cloudflare-proxied 1st-level CNAMEs (`Free Universal SSL` + `WAF/DDoS`), leaving **zero open HTTP/HTTPS ports** on the Spoke firewall (`443/tcp` direct mode is opt-in), and requiring `aitown.io/public-ingress: "allowed"` on product namespaces.
   - Amendment: `public-gateway` is now a `ClusterIP` Service because single-node K3s can bind node port 443 to one `LoadBalancer` only, so `direct` mode is not supported by the shipped manifests and needs a new design decision.
2. **Baseline Gateway Security (`spoke/policies/gateway-policy.yaml`):** Enforce TLS `1.3` minimum (`ClientTrafficPolicy`), `120 req/min` rate limiting (`BackendTrafficPolicy`), and strict response headers (`HSTS`, `nosniff`, `DENY` via `EnvoyExtensionPolicy` Lua filter).
3. **cert-manager Cloudflare DNS-01 & GitSecOps:** Issue all wildcard and product certificates via DNS-01 challenges; never open port `80/tcp`; require `gitleaks`/`trivy`/`--digestfile` gates in Woodpecker delivery.
4. **Static Audit Enforcement:** `aitown security audit --static` validates `sec-spoke-gateway-isolation`, `sec-spoke-zero-port-tunnel`, `sec-gitsecops-pipeline`, `sec-spoke-certmanager-dns01`, `sec-spoke-psa`, and `sec-spoke-netpol-deny` on every PR.

## Consequences

- **Fail-closed public ingress:** Creating a Kubernetes Deployment or even an `HTTPRoute` in a normal namespace cannot expose an endpoint publicly unless namespace labels and NetworkPolicies explicitly permit it.
- **Zero port-80 attack surface:** Both VPS nodes drop public port `80/tcp` at `nftables`, eliminating HTTP-01 redirect misconfigurations.
