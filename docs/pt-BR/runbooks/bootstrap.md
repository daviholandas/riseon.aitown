# Bootstrap do Hub

1. Preencha a configuração da estação e verifique a chave SSH do Hub. Use `aitown provision init --target hub` para criar a conta de operação sem root.
2. Instale as ferramentas da VPS com `bootstrap/install-vps-tools.sh`. Envie uma revisão versionada com `aitown provision sync --target hub`. Instale o CLI no Hub.
3. Aplique os perfis de segredos do Hub. Execute o plano de provisionamento aprovado. O Headscale sobe primeiro se o endereço da Tailnet para o Caddy ainda não existir.
4. Cadastre Hub, VPS de produtos e estação com `aitown provision tailnet join`, atualize os endereços da Tailnet do Hub e dos produtos no perfil principal e aplique de novo. Rode o provisionamento e verifique a saúde do Hub.
5. De uma estação na Tailnet, feche o SSH público com `ansible-playbook -i <inventário> ansible/hub.yml --tags lockdown -e ssh_lockdown=true`. O playbook prova antes uma sessão SSH nova pela Tailnet e reverte sozinho se a segunda prova falhar.
