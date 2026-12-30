[English](../../en/adr/ADR-0004-envoy-gateway-cert-manager-dns01.md) | [Português](ADR-0004-envoy-gateway-cert-manager-dns01.md)

# ADR-0004: Isolamento com Envoy Gateway & cert-manager DNS-01 TLS

> **Nota (V2):** os nós agora se chamam `bright` (VPS 1, antes "Hub") e `handover` (VPS 2, antes "Spoke" ou "nó de produtos"). Este registro mantém os nomes da época.

- **Status:** Aceito
- **Escopo:** Ingress do cluster Spoke, automação de TLS e publicação de produtos

## Contexto

Uma plataforma auto-hospedada precisa de uma fronteira arquitetural rigorosa entre **interfaces internas do plano de controle** (Forgejo, Woodpecker, Argo CD, Grafana) e **produtos voltados ao usuário**, garantindo certificados TLS válidos em tudo sem expor a porta `80/tcp` para desafios HTTP-01 nem publicar acidentalmente portais administrativos internos na internet.

## Decisão

1. **Dois Gateways Envoy Distintos + Túnel Cloudflare Porta Zero (`spoke/clusters/main/platform/`):**
   - `internal-gateway` (`*.internal.example.com`): Privado à Tailnet (`aitown.io/internal-ingress: "allowed"`).
   - `public-gateway` (`*.example.com` para produtos em 1º nível `app-<nome>.example.com`): Padrão em `spoke_public_ingress_mode: "tunnel"` via `cloudflared` rootless (`cloudflare-tunnel/deployment.yaml`, NetworkPolicy `constrain-cloudflared`) atrás de `CNAME`s de 1º nível proxied pela Cloudflare (`Universal SSL` gratuito + `WAF/DDoS`), mantendo **zero portas HTTP/HTTPS abertas** no firewall do Spoke (modo direto `443/tcp` opt-in) e exigindo o rótulo `aitown.io/public-ingress: "allowed"` nos namespaces de produto.
   - Emenda: o `public-gateway` agora é um Service `ClusterIP`, porque o K3s de um nó só associa a porta 443 do nó a um único `LoadBalancer`; o modo `direct` não é suportado pelos manifestos distribuídos e exige nova decisão de design.
2. **Segurança Base do Gateway (`spoke/policies/gateway-policy.yaml`):** Exigir TLS `1.3` mínimo (`ClientTrafficPolicy`), rate limiting de `120 req/min` (`BackendTrafficPolicy`) e cabeçalhos de resposta estritos (`HSTS`, `nosniff`, `DENY` via `EnvoyExtensionPolicy` (filtro Lua)).
3. **cert-manager Cloudflare DNS-01 & GitSecOps:** Emitir todos os certificados wildcard e de produtos via desafios DNS-01; nunca abrir a porta `80/tcp`; impor portões `gitleaks`/`trivy`/`--digestfile` na entrega Woodpecker.
4. **Aplicação por Auditoria Estática:** `aitown security audit --static` valida `sec-spoke-gateway-isolation`, `sec-spoke-zero-port-tunnel`, `sec-gitsecops-pipeline`, `sec-spoke-certmanager-dns01`, `sec-spoke-psa` e `sec-spoke-netpol-deny` em todo PR.

## Consequências

- **Ingress público fechado por padrão (fail-closed):** Criar um Deployment Kubernetes ou mesmo um `HTTPRoute` em um namespace comum não consegue expor um endpoint publicamente a menos que os rótulos de namespace e NetworkPolicies permitam explicitamente.
- **Superfície de ataque zero na porta 80:** Ambos os nós VPS bloqueiam publicamente a porta `80/tcp` no `nftables`, eliminando configurações incorretas de redirecionamento HTTP-01.
