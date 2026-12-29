# Bootstrap do Bright

O Bright é instalado a partir da estação com uma única execução do Ansible, `nodes/bright/ansible/playbook.yml`. O
[roteiro de instalação](../../v2/bright-install.md) (em inglês) traz a ordem, os segredos, o tempo fora do ar e a volta.

1. Fase 1 (rede e métricas): Headscale, Caddy, VictoriaMetrics atrás do vmauth e o backup. Restaura o estado anterior do
   Headscale, então os nós já cadastrados reconectam com os endereços que tinham.
2. A mesma execução termina fechando o SSH público. Ela prova antes uma sessão SSH nova pela Tailnet e reverte sozinha
   se a segunda prova falhar.
3. A fase 2 (fábrica de agentes) ainda não é instalada por esse playbook: `nodes/bright/compose.factory.yaml` acrescenta
   Hermes, broker, proxies de saída e gateway de credenciais sobre o `compose.yaml`. É exercitada por `make e2e-bright`.
