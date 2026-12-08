[English](../../en/runbooks/dns-and-tls.md) | [Português](dns-and-tls.md)

# Runbook: DNS, TLS e Exposição Pública Controlada

Este runbook documenta a emissão de certificados, a nomeação Headscale MagicDNS e como o roteamento HTTP interno vs. público funciona entre os nós **Hub** e **Spoke** sem abrir a porta `80/tcp` na internet pública.

## 1. Layout de Registros DNS (Cloudflare)

Todos os registros DNS do plano de controle devem manter o proxy laranja da Cloudflare desabilitado (`proxied=false`) para que o tráfego TCP/UDP bruto (SSH, Headscale TLS-ALPN-01, DERP STUN/UDP, WireGuard, Envoy TLS passthrough/termination) chegue diretamente aos seus nós VPS.

| Padrão de Registro | Destino | Proxy | Finalidade |
|---|---|---|---|
| `hub.example.com` | IPv4/IPv6 do Hub | `false` | SSH (`22/tcp`), Headscale ACME (`443/tcp`), DERP (`3478/udp`) |
| `spoke.example.com` | IPv4/IPv6 do Spoke | `false` | SSH (`22/tcp`) e endpoint de controle do nó Spoke |
| `*.internal.example.com` | IPs Tailnet / Internal Gateway | `false` | Serviços privados (Hermes, Komodo, Hindsight, Forgejo, Woodpecker, Argo CD, Grafana) |
| `*.apps.example.com` | IPv4/IPv6 do Spoke Public Gateway | `false` | Somente workloads públicos de produto habilitados explicitamente (`443/tcp` apenas) |

## 2. Arquitetura TLS do Hub

- **Headscale (`:443/tcp` + `:3478/udp`)**: Obtém seu certificado ACME via **TLS-ALPN-01** diretamente na porta `443`. A porta `80/tcp` permanece fechada pelo `nftables`.
- **Caddy (Proxy Reverso Tailnet)**: Obtém certificados wildcard para `*.internal.example.com` via **Cloudflare DNS-01** usando um token de API restrito exclusivamente a `Zone:DNS:Edit` na zona alvo, injetado em runtime via streaming SOPS.
- O Caddy escuta apenas nas interfaces Tailnet / loopback para que as interfaces do Hub (Komodo, Hindsight UI, Hermes Dashboard) nunca fiquem acessíveis pela internet pública.

## 3. Arquitetura de TLS & Gateway do Spoke

O cluster Spoke separa o tráfego na camada do Envoy Gateway (`spoke/clusters/main/platform/envoy-routes/internal-routes.yaml` e `spoke/policies/gateway-policy.yaml`):

1. **`internal-gateway` (`*.internal.example.com`)**
   - Vinculado exclusivamente à conectividade privada da Tailnet.
   - Aceita objetos `HTTPRoute` de namespaces contendo `aitown.io/internal-ingress: "allowed"`.
   - Hospeda `forgejo-internal`, `woodpecker-internal`, `argocd-internal` e `grafana-internal`.

2. **`public-gateway` (`*.apps.example.com`)**
   - Exposto somente em `443/tcp`.
   - **Fechado por padrão por política de namespace**: rejeita rotas a menos que o namespace do workload defina explicitamente o rótulo `aitown.io/public-ingress: "allowed"` e forneça uma NetworkPolicy dedicada liberando tráfego a partir do Envoy Gateway.
   - Protegido por políticas do Envoy Gateway em `spoke/policies/gateway-policy.yaml`:
     - `ClientTrafficPolicy`: versão mínima TLS `1.3`.
     - `BackendTrafficPolicy`: rate limiting de `120 req/min`.
     - `SecurityPolicy`: `HSTS`, `X-Content-Type-Options: nosniff` e `X-Frame-Options: DENY`.

3. **`cert-manager` DNS-01**
   - Todos os certificados TLS do Spoke são emitidos via desafios ACME Cloudflare DNS-01, mantendo o HTTP-01 (`80/tcp`) permanentemente desnecessário e bloqueado.

## 4. Rotacionando o Token Cloudflare DNS-01

1. Crie um novo token de API Cloudflare restrito estritamente à zona alvo (`Zone:DNS:Edit`).
2. Atualize o perfil de segredo SOPS da workstation (`cloudflare-dns`) usando `aitown secrets`.
3. Reenvie os segredos para Hub e Spoke via `make secrets-apply`.
4. Verifique a saúde da renovação de certificados com `./bin/aitown smoke` e `./bin/aitown security audit --static`.

## 5. Checklist Antes de Expor Qualquer Produto em `*.apps.example.com`

- Confirme que o Pod Security Admission do namespace está em `restricted` (padrão para `products`).
- Confirme que existe uma `NetworkPolicy` `default-deny` no namespace do produto acompanhada de regra explícita liberando tráfego estritamente do seletor de pod do Envoy Gateway para a porta da app.
- Adicione `aitown.io/public-ingress: "allowed"` somente àquele namespace específico de produto — nunca a `forge`, `ci`, `monitoring` ou `argocd`.
- Anexe um `HTTPRoute` referenciando `public-gateway` e verifique TLS 1.3 + cabeçalhos de segurança após o sync do Argo CD.

## Documentação Relacionada

- [Exposição Segura de Produtos](../exposing-products.md)
- [Modelo de Segurança](../security-model.md)
- [Runbook de Bootstrap](bootstrap.md)
