[English](ADR-0004-envoy-gateway-cert-manager-dns01.md) | [Português](../../pt-BR/adr/ADR-0004-envoy-gateway-cert-manager-dns01.md)

# ADR-0004: Envoy Gateway Isolation & cert-manager DNS-01 TLS

- **Status:** Accepted
- **Scope:** Spoke cluster ingress, TLS automation, and product publication

## Context

A self-hosted platform needs a strict architectural boundary between **internal control-plane UIs** (Forgejo, Woodpecker, Argo CD, Grafana) and **user-facing products**, while ensuring valid TLS certificates everywhere without exposing port `80/tcp` for HTTP-01 challenges or accidentally publishing internal admin portals to the internet.

## Decision

1. **Two Distinct Envoy Gateways (`spoke/clusters/main/platform/envoy-routes/`):**
   - `internal-gateway` (`*.internal.example.com`): Private to the Tailnet (`aitown.io/internal-ingress: "allowed"`).
   - `public-gateway` (`*.apps.example.com`): Public-facing (`443/tcp` only), strictly requiring namespaces to opt in with the label `aitown.io/public-ingress: "allowed"` plus explicit NetworkPolicies.
2. **Baseline Gateway Security (`spoke/policies/gateway-policy.yaml`):** Enforce TLS `1.3` minimum (`ClientTrafficPolicy`), `120 req/min` rate limiting (`BackendTrafficPolicy`), and strict response headers (`HSTS`, `nosniff`, `DENY` via `SecurityPolicy`).
3. **cert-manager Cloudflare DNS-01:** Issue all wildcard and product certificates via DNS-01 challenges; never open port `80/tcp`.
4. **Static Audit Enforcement:** `aitown security audit --static` validates `sec-spoke-gateway-isolation`, `sec-spoke-certmanager-dns01`, `sec-spoke-psa`, and `sec-spoke-netpol-deny` on every PR.

## Consequences

- **Fail-closed public ingress:** Creating a Kubernetes Deployment or even an `HTTPRoute` in a normal namespace cannot expose an endpoint publicly unless namespace labels and NetworkPolicies explicitly permit it.
- **Zero port-80 attack surface:** Both VPS nodes drop public port `80/tcp` at `nftables`, eliminating HTTP-01 redirect misconfigurations.
