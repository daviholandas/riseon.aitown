# Product Exposure Template

Copy this directory when onboarding a product delivered to the Spoke cluster.

- **Staging namespaces** (`product-<name>-staging`) omit `aitown.io/public-ingress: "allowed"` so they stay strictly internal (`ClusterIP` / `internal-gateway`).
- **Production namespaces** (`product-<name>-prod`) explicitly add `aitown.io/public-ingress: "allowed"` and attach an `HTTPRoute` to `gateway-system/public-gateway` under `*.apps.<domain>`, backed by Let's Encrypt wildcard certificates (`cert-manager` DNS-01) and Envoy TLS 1.3 + rate-limiting policies.
