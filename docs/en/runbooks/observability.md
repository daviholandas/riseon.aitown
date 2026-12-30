# Observability

`aitown status --target bright --strict` checks container health and the broker and credential gateway endpoints. On the Bright, inspect individual service logs through Compose.

Node exporter and vmagent listen on loopback. vmagent sends samples to the Bright's VictoriaMetrics at `127.0.0.1:8428`; storage lives under `/var/lib/aitown/victoriametrics`. Query from the Bright or through a trusted SSH forward.
