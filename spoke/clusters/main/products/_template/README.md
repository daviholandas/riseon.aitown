# Product Exposure Template

`_template/` is **never synced**: the `product-onboarding` / `product-workloads` ApplicationSets
(`../applicationsets.yaml`) exclude it. Copy it to `spoke/clusters/main/products/<app>-<stage>/` (`<stage>` is
`staging` or `prod`) to onboard a product. The directory name decides the namespace: `product-<app>-<stage>`.

| Directory | Owner | Argo CD project | Contents |
|---|---|---|---|
| `onboarding/` | Platform | `product-onboarding` | `Namespace` (PSA `restricted`, ingress labels), default-deny + gateway-ingress + egress `NetworkPolicy`s, `ResourceQuota`, `LimitRange` |
| `workload/` | Product team | `products` | `Deployment`, `Service`, `HTTPRoute`, `ConfigMap`, ... (namespaced workload kinds only) |

- **Staging namespaces** (`product-<app>-staging`) omit `aitown.io/public-ingress: "allowed"` so they stay strictly internal (`ClusterIP` / `internal-gateway`).
- **Production namespaces** (`product-<app>-prod`) explicitly add `aitown.io/public-ingress: "allowed"` in `onboarding/namespace.yaml` and attach an `HTTPRoute` to `gateway-system/public-gateway` under a 1st-level `<app>.<domain>` hostname (convention: `app-<name>.<domain>`, compatible with Cloudflare Free Universal SSL), backed by Let's Encrypt wildcard certificates (`cert-manager` DNS-01) and Envoy TLS 1.3 + rate-limiting policies.
- The workload image is an immutable digest from the Forgejo OCI registry: `registry.internal.example.com/<org>/<app>@sha256:<digest>`.
- Replace every `product-demo-prod` with the real namespace in **both** subdirectories before committing.
