[English](../../en/exposing-products.md) | [Português](exposing-products.md)

# Exposição Segura de Produtos

No **AI Town**, nenhum serviço implantado no cluster Spoke se torna acessível pela internet por acidente. A separação entre serviços internos de operação e aplicações públicas acontece no nível de DNS, Gateway, Namespace, NetworkPolicy e Certificados TLS.

## 1. Topologia DNS na Cloudflare (Exposição Pública Mínima + Cloudflare Tunnel)

Por padrão (`public_ingress_mode = "tunnel"`, `expose_node_dns_records = false`), **somente `headscale.<dominio>`** é publicado sem proxy no DNS público; nomes dos nós (`hub.internal.<dominio>`, `spoke.internal.<dominio>`) e todos os painéis internos resolvem exclusivamente via Split-DNS do Headscale:

| Padrão DNS | Destino / Registro DNS | Visibilidade | Finalidade |
|---|---|---|---|
| `headscale.<dominio>` | IP Público do Hub (`A`/`AAAA`, `proxied = false`) | Público `:443/tcp` & `:3478/udp` | Coordenação WireGuard Headscale ACME TLS-ALPN-01 + DERP |
| `*.internal.<dominio>` (`hub`, `spoke`, `hermes`, `komodo`, `forge`, `registry`, `ci`, `argocd`, `grafana`) | IPs Tailnet (`100.64.x.x`) via Split-DNS Headscale | **Somente Tailnet** | Nós e serviços administrativos internos |
| `app-<nome>.<dominio>` (modo `tunnel` padrão) | `CNAME` `<tunnel-id>.cfargotunnel.com` (`proxied = true`) | Edge WAF/DDoS Cloudflare -> `cloudflared` outbound (**0 portas abertas no Spoke**) | Universal SSL gratuito (1º nível) + Envoy `public-gateway` (`cert-manager` DNS-01) |
| `app-<nome>.<dominio>` (modo `direct` opt-in) | IP Público do Spoke (`A`/`AAAA`, `proxied = false`) | HTTPS público direto `:443/tcp` (porta `80` fechada) | Exposição direta opt-in no Envoy `public-gateway` |

Para ativar o túnel outbound `cloudflared` no modo padrão `tunnel`:
1. Crie um Cloudflare Tunnel em Zero Trust apontando cada `app-<nome>.<dominio>` -> `https://envoy-gateway-system-public-gateway.gateway-system.svc.cluster.local:443` (nunca para `internal-gateway`).
2. Importe o token via perfil SOPS `spoke-cloudflared` (`secrets/examples/cloudflared-tunnel.example.yaml`), defina `cloudflare_tunnel_id` e adicione os rótulos em `public_app_subdomains` no `terraform.tfvars` (se não gerenciar o CNAME direto pelo painel Zero Trust).
3. O manifesto `spoke/clusters/main/platform/cloudflare-tunnel/deployment.yaml` executa o `cloudflared` rootless em `gateway-system`, confinado pela `NetworkPolicy` `constrain-cloudflared`.

## 2. Dois Gateways Distintos (Envoy Gateway)

Em `spoke/clusters/main/platform/envoy-routes/internal-routes.yaml`:

1. **`internal-gateway` (`*.internal.example.com`)**:
   - Vinculado somente à interface privada Tailnet.
   - Aceita `HTTPRoute` apenas de namespaces com o rótulo `aitown.io/internal-ingress: "allowed"`.
   - Publica privadamente `forgejo-internal`, `woodpecker-internal`, `argocd-internal` e `grafana-internal`.

2. **`public-gateway` (`*.example.com` para subdomínios de 1º nível `app-<nome>.example.com`)**:
   - Escuta apenas na porta **`443/tcp`** (a porta `80/tcp` fica bloqueada no firewall `nftables`).
   - Rejeita rotas de qualquer namespace que **não** possua explicitamente o rótulo `aitown.io/public-ingress: "allowed"`.

## 3. Políticas Obrigatórias de Segurança do Gateway

Definidas em `spoke/policies/gateway-policy.yaml`:

- **`ClientTrafficPolicy`**: Exige versão mínima **TLS 1.3**.
- **`BackendTrafficPolicy`**: Limitação de taxa (`120 req/min`) contra abuso básico.
- **`EnvoyExtensionPolicy` (Lua)**: Injeta cabeçalhos `HSTS`, `X-Content-Type-Options: nosniff` e `X-Frame-Options: DENY`.

## 4. Emissão de Certificados TLS via `cert-manager` (DNS-01)

Todos os certificados (internos e de produtos públicos) são emitidos via desafio **Cloudflare DNS-01** no `cert-manager`, dispensando desafios HTTP-01 e mantendo a porta `80/tcp` fechada em ambos os servidores.

## 5. Passo a Passo para Publicar um Produto em `app-<nome>.example.com`

1. Copie `spoke/clusters/main/products/_template/` para `spoke/clusters/main/products/<app>/`. O nome do diretório vira o namespace `product-<app>`; os `ApplicationSet`s de `products/applicationsets.yaml` sincronizam `onboarding/` (namespace, quotas, NetworkPolicies; responsabilidade da plataforma) e `workload/` (seu Deployment/Service/HTTPRoute) com AppProjects distintos. Referencie imagens por digest, por exemplo `registry.internal.<dominio>/<org>/<app>@sha256:<digest>` (o pipeline `container-delivery` imprime esse valor). Mantenha o staging somente interno; a produção faz opt-in conforme abaixo.
2. O namespace usa Pod Security Admission **`restricted`** (definido em `onboarding/`).
3. A `NetworkPolicy` `default-deny` e a regra que permite tráfego **apenas** do Envoy Gateway para a porta do serviço ficam em `onboarding/` (plataforma); ajuste a porta lá — workloads de produto não podem enviar objetos `NetworkPolicy`.
4. Rotule exclusivamente o namespace do produto alvo com `aitown.io/public-ingress: "allowed"` (nunca adicione esse rótulo a `forge`, `ci`, `ci-build`, `argocd` ou `monitoring`).
5. Crie um `HTTPRoute` apontando para `public-gateway` e valide após a sincronização do Argo CD.

## Próximos Passos

- [Runbook de DNS e TLS](runbooks/dns-and-tls.md)
- [ADR-0004: Isolamento com Envoy Gateway e cert-manager DNS-01](adr/ADR-0004-envoy-gateway-cert-manager-dns01.md)
