---
name: aitown-spoke-ops
description: Operate the Spoke K3s cluster (Argo CD, Forgejo, Woodpecker CI, Envoy Gateway, cert-manager).
---

# Spoke Operations

- K3s runs single-node with Traefik disabled, secrets encryption enabled, AppArmor profiles, and Pod Security Admission (`restricted` for `ci`/`renovate`/`products`).
- Argo CD reconciles `spoke/clusters/main/root-application.yaml` automatically.
- Internal services (`argocd`, `forge`, `ci`, `monitoring`) bind only `internal-gateway` inside Tailnet; opt-in product namespaces require label `aitown.io/public-ingress: "allowed"` to bind `public-gateway` (`:443`).
- Inspect cluster readiness with `aitown ssh --target spoke -- sudo k3s kubectl get applications -n argocd` or `aitown smoke --target spoke --json`.
