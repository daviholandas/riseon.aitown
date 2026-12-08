[English](../../en/exposing-products.md) | [Português](exposing-products.md)

# Exposição Segura de Produtos

No **AI Town**, nenhum serviço implantado no cluster Spoke se torna acessível pela internet por acidente. A separação entre serviços internos de operação e aplicações públicas acontece no nível de DNS, Gateway, Namespace, NetworkPolicy e Certificados TLS.

## 1. Configuração DNS na Cloudflare (`proxied=false`)

Mantenha o proxy laranja da Cloudflare desabilitado (`proxied=false`, modo "DNS Only") para que o tráfego TLS/WireGuard/SSH chegue diretamente aos nós:

| Padrão DNS | Destino | Proxy | Finalidade |
|---|---|---|---|
| `hub.example.com` | Hub VPS | `false` | SSH (`22/tcp`), Headscale (`443/tcp`), DERP (`3478/udp`) |
| `spoke.example.com` | Spoke VPS | `false` | SSH (`22/tcp`) e endpoint administrativo do nó Spoke |
| `*.internal.example.com` | Tailnet / `internal-gateway` | `false` | Serviços privados (Hermes, Komodo, Hindsight, Forgejo, Woodpecker, Argo CD, Grafana) |
| `*.apps.example.com` | Spoke `public-gateway` | `false` | Somente aplicações publicadas explicitamente (`443/tcp`) |

## 2. Dois Gateways Distintos (Envoy Gateway)

Em `spoke/clusters/main/platform/envoy-routes/internal-routes.yaml`:

1. **`internal-gateway` (`*.internal.example.com`)**:
   - Vinculado somente à interface privada Tailnet.
   - Aceita `HTTPRoute` apenas de namespaces com o rótulo `aitown.io/internal-ingress: "allowed"`.
   - Publica privadamente `forgejo-internal`, `woodpecker-internal`, `argocd-internal` e `grafana-internal`.

2. **`public-gateway` (`*.apps.example.com`)**:
   - Escuta apenas na porta **`443/tcp`** (a porta `80/tcp` fica bloqueada no firewall `nftables`).
   - Rejeita rotas de qualquer namespace que **não** possua explicitamente o rótulo `aitown.io/public-ingress: "allowed"`.

## 3. Políticas Obrigatórias de Segurança do Gateway

Definidas em `spoke/policies/gateway-policy.yaml`:

- **`ClientTrafficPolicy`**: Exige versão mínima **TLS 1.3**.
- **`BackendTrafficPolicy`**: Limitação de taxa (`120 req/min`) contra abuso básico.
- **`SecurityPolicy`**: Injeta cabeçalhos `HSTS`, `X-Content-Type-Options: nosniff` e `X-Frame-Options: DENY`.

## 4. Emissão de Certificados TLS via `cert-manager` (DNS-01)

Todos os certificados (internos e de produtos públicos) são emitidos via desafio **Cloudflare DNS-01** no `cert-manager`, dispensando desafios HTTP-01 e mantendo a porta `80/tcp` fechada em ambos os servidores.

## 5. Passo a Passo para Publicar um Produto em `*.apps.example.com`

1. Garanta que o namespace da aplicação utilize Pod Security Admission **`restricted`** (padrão em `products`).
2. Mantenha a `NetworkPolicy` `default-deny` e crie uma regra específica permitindo tráfego **apenas** do seletor do pod do Envoy Gateway para a porta do serviço da aplicação.
3. Rotule exclusivamente o namespace do produto alvo com `aitown.io/public-ingress: "allowed"` (nunca adicione esse rótulo a `forge`, `ci`, `argocd` ou `monitoring`).
4. Crie um `HTTPRoute` apontando para `public-gateway` e valide após a sincronização do Argo CD.

## Próximos Passos

- [Runbook de DNS e TLS](runbooks/dns-and-tls.md)
- [ADR-0004: Isolamento com Envoy Gateway e cert-manager DNS-01](adr/ADR-0004-envoy-gateway-cert-manager-dns01.md)
