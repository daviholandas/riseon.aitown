# DNS e TLS

Aponte o hostname público do Headscale para o Bright. O Headscale termina TLS com ACME TLS-ALPN-01 na porta TCP 443 e serve DERP na porta UDP 3478. Use um registro Cloudflare somente DNS para o Headscale.

O Caddy escuta no endereço da Tailnet do Bright. Ele usa Cloudflare DNS-01 para o hostname privado do Hermes. Defina `DOMAIN`, `INTERNAL_DOMAIN` e os endereços da Tailnet no perfil principal do Bright. O provisionamento gera a configuração do Headscale a partir desses valores.
