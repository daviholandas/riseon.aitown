# Observabilidade

`aitown status --target bright --strict` verifica os contêineres e os endpoints do broker e do gateway de credenciais. No Bright, consulte os logs de cada serviço pelo Compose.

Node exporter e vmagent escutam na interface de loopback. O vmagent envia amostras ao VictoriaMetrics do Bright em `127.0.0.1:8428`; os dados ficam em `/var/lib/aitown/victoriametrics`. Consulte pelo Bright ou por um encaminhamento SSH confiável.
