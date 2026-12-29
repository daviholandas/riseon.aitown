# Example `deploy` repository

Copy this layout into the private `deploy` repository that the handover node reads.

    <environment>/<app>/compose.yaml (+ .env encrypted with SOPS, + files the app mounts)

A directory is an application: adding one deploys it, changing it updates it, removing it stops the stack (volumes are
kept). The node, not this repository, decides which loopback ports and image repositories each app may use.

Rules for every service, enforced by the deployer: image pinned by digest, non-root `user`, `healthcheck`, `mem_limit`,
`cpus`, `pids_limit`, `cap_drop: [ALL]`, networks and volumes private to the app, ports published on `127.0.0.1` only. Files from this
repository can only be mounted read-only (`./www:/www:ro`); data goes to a named volume or `tmpfs`.
Encrypt before committing: `sops encrypt -i production/orders/.env`.
