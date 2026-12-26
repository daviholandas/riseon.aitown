---
name: factory-devops
description: "Use for infrastructure, pipeline, promotion or diagnosis cards."
version: 1.0.0
metadata:
  hermes:
    tags: [factory, infrastructure]
---

# Infrastructure procedure

- For pipelines, call `factory_pipeline_template` to fetch approved digest-pinned templates verbatim, pin actions and images by digest, and enforce least privilege, non-root execution and resource limits.
- For multi-stack repositories, also call `factory_pipeline_template(ecosystem="catalog")` to compose workflows and PSA-`restricted` `services:` (`postgres-17`, `redis-7`) for integration tests, using only digest-pinned images and zero DinD.
- For promotion, open a GitOps PR using the exact image digest produced by CI for the specified SHA; record the source SHA and CI run.
- For diagnosis, read status and logs, report evidence and propose a fix; do not rerun to conceal failures.
- Never write to the cluster, sync Argo CD, weaken checks or change branch protection. Changes reach the cluster only through PR and GitOps.
