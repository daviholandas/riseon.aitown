---
name: aitown-security-audit
description: Run static and live security invariant audits for AI Town Hub and Spoke.
---

# Security Audit

- Always run `aitown security audit --static --json` locally before opening any pull request.
- Run `aitown security audit --json` against live Hub and Spoke hosts after any network, IAM, sandbox, or firewall change.
- Never bypass `StrictHostKeyChecking=yes`, never grant `docker.sock` to Hermes, never expose public ports other than Hub `:443/3478` (keeping Spoke HTTP/HTTPS at zero public ports via `cloudflared` tunnel and closing SSH `:22` via `aitown security lockdown-ssh` post-bootstrap), and never replace DNS-01 TLS with HTTP-01 port 80.
