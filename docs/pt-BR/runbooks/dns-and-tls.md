[English](../../en/runbooks/dns-and-tls.md) | [Português](dns-and-tls.md)

# Runbook: DNS, TLS e Exposição Pública Controlada

Este runbook documenta a emissão de certificados, a nomeação Headscale MagicDNS e como o roteamento HTTP interno vs. público funciona entre os nós **Hub** e **Spoke** sem abrir a porta `80/tcp` na internet pública.

## 1. Layout de Registros DNS (Cloudflare)

Apenas `headscale.<dominio>` exige DNS sem proxy (`proxied=false`) para que ACME TLS-ALPN-01 (`443/tcp`) e DERP STUN (`3478/udp`) cheguem diretamente ao Hub. O tráfego público de produtos usa registros `CNAME` explícitos de 1º nível `app-<nome>.<dominio>` com proxy da Cloudflare (`proxied=true`, compatível com Universal SSL gratuito) via túnel outbound `cloudflared`, enquanto `hub.*`, `spoke.*` e painéis permanecem no Split-DNS privado do Headscale:

| Padrão de Registro | Destino | Proxy | Finalidade |
|---|---|---|---|
| `headscale.<dominio>` | IPv4/IPv6 do Hub | `false` | Headscale ACME (`443/tcp`) e DERP (`3478/udp`) |
| `*.internal.example.com` (`hub`, `spoke`, painéis) | IPs Tailnet / Internal Gateway | DNS Tailnet | Nós privados e serviços do plano de controle |
| `app-<nome>.example.com` (`tunnel` padrão) | `<tunnel-id>.cfargotunnel.com` (`CNAME`) | `true` | Cloudflare Universal SSL + WAF/DDoS -> `cloudflared` outbound -> Envoy `public-gateway` (0 portas públicas no Spoke) |
| `app-<nome>.example.com` (`direct` opt-in) | IPv4/IPv6 do Spoke Public Gateway | `false` | Workloads públicos opt-in diretos (`443/tcp` apenas) |

## 2. Arquitetura TLS do Hub

- **Headscale (`:443/tcp` + `:3478/udp`)**: Obtém seu certificado ACME via **TLS-ALPN-01** diretamente na porta `443`. A porta `80/tcp` permanece fechada pelo `nftables`.
- **Caddy (Proxy Reverso Tailnet)**: Obtém certificados wildcard para `*.internal.example.com` via **Cloudflare DNS-01** usando um token de API restrito exclusivamente a `Zone:DNS:Edit` na zona alvo, injetado em runtime via streaming SOPS.
- O Caddy escuta apenas nas interfaces Tailnet / loopback para que as interfaces do Hub (Komodo, Hermes Dashboard) nunca fiquem acessíveis pela internet pública.

## 3. Arquitetura de TLS & Gateway do Spoke

O cluster Spoke separa o tráfego na camada do Envoy Gateway (`spoke/clusters/main/platform/envoy-routes/internal-routes.yaml` e `spoke/policies/gateway-policy.yaml`):

1. **`internal-gateway` (`*.internal.example.com`)**
   - Vinculado exclusivamente à conectividade privada da Tailnet.
   - Aceita objetos `HTTPRoute` de namespaces contendo `aitown.io/internal-ingress: "allowed"`.
   - Hospeda `forgejo-internal`, `woodpecker-internal`, `argocd-internal` e `grafana-internal`.

2. **`public-gateway` (`*.example.com` para rotas de 1º nível `app-<nome>.example.com`)**
   - No modo padrão `tunnel` (`spoke_public_ingress_mode: "tunnel"`), alcançável estritamente pelo túnel outbound `cloudflared` (`spoke/clusters/main/platform/cloudflare-tunnel/deployment.yaml`) com **zero portas HTTP/HTTPS abertas** no firewall do Spoke (`443/tcp` abre somente no modo opt-in `direct`). O modo `direct` não é suportado pelos manifestos distribuídos (`public-gateway` é `ClusterIP`), e o `nftables` do host não bloqueia a porta 443 que o ServiceLB do K3s publica para o `internal-gateway`: mantenha-a fechada no firewall do provedor.
   - **Fechado por padrão por política de namespace**: rejeita rotas a menos que o namespace do workload defina explicitamente o rótulo `aitown.io/public-ingress: "allowed"` e forneça uma NetworkPolicy dedicada liberando tráfego a partir do Envoy Gateway.
   - Protegido por políticas do Envoy Gateway em `spoke/policies/gateway-policy.yaml`:
     - `ClientTrafficPolicy`: versão mínima TLS `1.3` e cabeçalhos de segurança nativos (`HSTS`, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy`) via `headers.lateResponseHeaders`.
     - `BackendTrafficPolicy`: rate limiting de `120 req/min`.

3. **`cert-manager` DNS-01**
   - Todos os certificados TLS do Spoke são emitidos via desafios ACME Cloudflare DNS-01, mantendo o HTTP-01 (`80/tcp`) permanentemente desnecessário e bloqueado.

## 4. Rotacionando o Token Cloudflare DNS-01

1. Crie um novo token de API Cloudflare restrito estritamente à zona alvo (`Zone:DNS:Edit`).
2. Atualize o perfil de segredo SOPS da workstation (`cloudflare-dns`) usando `aitown configure secrets`.
3. Reenvie os segredos para Hub e Spoke via `make secrets-apply`.
4. Verifique a saúde da renovação de certificados com `./bin/aitown smoke` e `./bin/aitown security audit --static`.

## 5. Checklist Antes de Expor Qualquer Produto em `app-<nome>.example.com`

- Confirme que o Pod Security Admission do namespace está em `restricted` (padrão para `products`).
- Confirme que existe uma `NetworkPolicy` `default-deny` no namespace do produto acompanhada de regra explícita liberando tráfego estritamente do seletor de pod do Envoy Gateway para a porta da app.
- Adicione `aitown.io/public-ingress: "allowed"` somente àquele namespace específico de produto — nunca a `forge`, `ci`, `monitoring` ou `argocd`.
- Anexe um `HTTPRoute` referenciando `public-gateway` e verifique TLS 1.3 + cabeçalhos de segurança após o sync do Argo CD.

## Documentação Relacionada

- [Exposição Segura de Produtos](../exposing-products.md)
- [Modelo de Segurança](../security-model.md)
- [Runbook de Bootstrap](bootstrap.md)
