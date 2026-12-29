# Example `deploy` repository

Copy this layout into the private `deploy` repository that doco-cd polls.

    .doco-cd.staging.yaml      stacks of staging
    .doco-cd.production.yaml   stacks of production
    <environment>/<app>/compose.yaml (+ .env encrypted with SOPS)

Rules for every service: image pinned by digest, non-root `user`, `healthcheck`, `mem_limit`, `cpus`, `pids_limit`,
`cap_drop: [ALL]`, `no-new-privileges`, networks private to the app, ports published on `127.0.0.1` only.
Use only `compose.yaml` and `.env` (no `environment`/`env_files` in `.doco-cd.*.yaml`): the rollback guard re-renders
the stack from those files. Encrypt before committing: `sops encrypt -i production/orders/.env`.
