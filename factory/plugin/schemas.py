"""Tool schemas (what the model sees)."""

_REPO = {"type": "string", "description": "owner/repo, e.g. example-org/my-service"}

GOVERNANCE_CLASSIFY = {
    "name": "governance_classify",
    "description": ("Classify a change's risk (routine|feature|sensitive|infra) with the versioned AI Town policy and "
                    "return which gates require human review/merge via Forge branch rules and whether an "
                    "independent security review is required (mandatory for sensitive/infra, 25% deterministic "
                    "sample otherwise). You may raise the class, never lower it."),
    "parameters": {"type": "object", "properties": {
        "repo": _REPO,
        "pr": {"type": "integer", "description": "PR number (files are read from GitHub)"},
        "paths": {"type": "array", "items": {"type": "string"}, "description": "Changed paths when there is no PR yet"},
        "requested_risk": {"type": "string", "enum": ["routine", "feature", "sensitive", "infra"]},
    }, "required": ["repo"]},
}

FACTORY_CI_STATUS = {
    "name": "factory_ci_status",
    "description": (
        "Read-only CI status (check runs, commit statuses, and Woodpecker workflow/step statuses plus redacted "
        "failure log tails via the credential gateway) for a commit SHA, branch or PR number."
    ),
    "parameters": {"type": "object", "properties": {
        "repo": _REPO,
        "ref": {"type": "string", "description": "SHA, branch, or PR number"},
        "include_logs": {
            "type": "boolean",
            "description": "When true, include full workflow/step summaries and longer redacted log tails for failing steps.",
        }},
        "required": ["repo", "ref"]},
}

FACTORY_PIPELINE_TEMPLATE = {
    "name": "factory_pipeline_template",
    "description": (
        "Read-only access to the approved, digest-pinned Woodpecker CI templates bundled with aitown-governance. "
        "Omit `ecosystem` to list available ecosystems and pinned images; pass `ecosystem` (e.g. dotnet-app, go-cli, "
        "node-app, python-app, container-delivery) to fetch verbatim YAML files to install under `.woodpecker/`, or `catalog` for digest-pinned runtimes, PSA-restricted services and composition recipes."
    ),
    "parameters": {
        "type": "object",
        "properties": {
            "ecosystem": {
                "type": "string",
                "description": "Optional ecosystem template name (e.g. dotnet-app, go-cli, node-app, python-app, container-delivery, catalog).",
            },
            "include_delivery": {
                "type": "boolean",
                "description": "When true, also include `.woodpecker/container-delivery.yaml` alongside ci.yaml and security.yaml.",
            },
        },
        "additionalProperties": False,
    },
}

FACTORY_DEPLOY_STATUS = {
    "name": "factory_deploy_status",
    "description": "Read-only Argo CD Application status (sync, health, revision, images) via the hermes-observer SA.",
    "parameters": {"type": "object", "properties": {
        "application": {"type": "string", "description": "Application name; omit for all"},
        "namespace": {"type": "string", "description": "Argo CD namespace (default argocd)"}}},
}

FACTORY_RUNTIME_EVENTS = {
    "name": "factory_runtime_events",
    "description": "Read-only recent Kubernetes events in a namespace (newest first) via the hermes-observer SA.",
    "parameters": {"type": "object", "properties": {
        "namespace": {"type": "string"}, "limit": {"type": "integer", "minimum": 1, "maximum": 100}},
        "required": ["namespace"]},
}

FACTORY_STATUS = {
    "name": "factory_status",
    "description": ("Return live AI Town Factory operational summary: Kanban dispatcher state, active board counts, "
                    "running workers, Lead model, GitOps drift, host CPU/RAM/disk, VictoriaMetrics TSDB metrics, and Argo CD apps."),
    "parameters": {"type": "object", "properties": {
        "board": {"type": "string", "description": "Optional Kanban board slug; defaults to active board."}},
        "required": []},
}

FACTORY_MONITOR_TRIAGE = {"name": "factory_monitor_triage", "description": "Collect monitor signals and create consolidated Lead triage; dry-run previews planned actions.", "parameters": {"type": "object", "properties": {"board": {"type": "string"}, "dry_run": {"type": "boolean"}}, "required": []}}

FACTORY_DISPATCH_CONTROL = {
    "name": "factory_dispatch_control",
    "description": ("Inspect or control the Kanban gateway dispatcher and boards (Lead only). "
                    "Supports actions: status, dispatch, dry_run, pause, resume, switch_board, create_board. "
                    "Pause/resume saves the setting; the gateway reads it at startup. Restart only operationally "
                    "from the workstation after confirming zero active runs; do not restart from the web."),
    "parameters": {"type": "object", "properties": {
        "action": {"type": "string", "enum": ["status", "dispatch", "dry_run", "pause", "resume", "switch_board", "create_board"]},
        "board": {"type": "string", "description": "Board slug for dispatch, switch_board, or create_board."},
        "name": {"type": "string", "description": "Optional friendly board name for create_board."}},
        "required": ["action"]},
}

FACTORY_LAUNCH_WORKFLOW = {
    "name": "factory_launch_workflow",
    "description": ("Create a workflow chain of Kanban cards from a template (routine-fix, feature-slice, architecture-initiative, repo-onboarding, baseline-remediation) "
                    "or a single quick card (with template_id='card'), automatically subscribing Telegram notifications. "
                    "Use an existing owner/repo. Migrate external repositories separately with factory_migrate_repository first."),
    "parameters": {"type": "object", "properties": {
        "template_id": {"type": "string", "description": "Template slug (routine-fix, feature-slice, architecture-initiative, repo-onboarding, baseline-remediation) or 'card'."},
        "summary": {"type": "string", "description": "Short task/workflow summary or card title."},
        "repo": {"type": "string", "description": "Existing target repository owner/repo. External URLs must be migrated separately."},
        "description": {"type": "string", "description": "Detailed scope and acceptance criteria."},
        "assignee": {"type": "string", "enum": ["engineer", "reviewer"], "description": "Used only when template_id='card' (default engineer)."},
        "board": {"type": "string", "description": "Target Kanban board slug (defaults to active board)."},
        "auto_dispatch": {"type": "boolean", "description": "Trigger dispatch immediately if gateway dispatcher is active (default true)."}},
        "required": ["template_id"]},
}


FACTORY_GITHUB_INTEGRATION = {
    "name": "factory_github_integration",
    "description": "Read the connected GitHub App and repositories selected in its installation. Refresh discovery without changing access, migrating or launching onboarding. Repository authorization is managed in GitHub; never request credentials.",
    "parameters": {"type": "object", "properties": {"refresh": {"type": "boolean"}}, "additionalProperties": False},
}


FACTORY_VERIFY_IMPORT = {
    "name": "factory_verify_import",
    "description": (
        "Read-only proof of a private GitHub import: the credential gateway reads the branches and tags of the source "
        "with the App installation token, the destination is read with the Lead Forgejo token, and the tool reports "
        "whether every ref matches (default branch head SHA, branches, tags). Use it to answer 'is the destination "
        "equivalent to its private source?' without a personal token, without gh and without reimporting anything. "
        "It writes nothing, deletes nothing, protects nothing and bypasses no gate; never supply credentials."
    ),
    "parameters": {"type": "object", "properties": {
        "source_url": {"type": "string", "description": "Canonical https://github.com/owner/repo source of the import, without credentials."},
        "repo": _REPO},
        "required": ["source_url", "repo"], "additionalProperties": False},
}


FACTORY_MIGRATE_REPOSITORY = {
    "name": "factory_migrate_repository",
    "description": (
        "Import a public HTTPS Git repository or a private GitHub source selected in the connected App installation into "
        "Forgejo, protect its default branch and verify role access. Creates no Kanban cards and starts no onboarding. "
        "Ask the operator before launching repo-onboarding separately with the returned owner/repo. "
        "mode='snapshot' imports NO Git history: it creates a NEW repository with a single initial commit without parents "
        "on branch main, imports no other branches, tags, pull requests or refs, never deletes or replaces anything, and "
        "requires source_auth='github' plus an explicit snapshot_ref. Snapshot mode inspects the destination read-only "
        "before writing, refuses when it already exists (replacing it needs a separate explicit operator authorization for "
        "a destructive action) and stops with a diagnostic when the source revision contains Git LFS pointers or submodules."
    ),
    "parameters": {"type": "object", "properties": {
        "source_url": {"type": "string", "description": "Canonical HTTPS repository URL on an allowed host, without credentials."},
        "source_auth": {"type": "string", "enum": ["none", "github"], "description": "none for public sources; github for private GitHub sources currently selected in the connected App installation, discovered with factory_github_integration. Never supply keys or tokens in arguments."},
        "clean": {"type": "boolean", "description": "Default false. true DELETES an existing destination repository (all its branches, PRs and issues) before migrating again. Only set it when the operator explicitly asks. Rejected in snapshot mode, which never deletes."},
        "mode": {"type": "string", "enum": ["history", "snapshot"], "description": "history (default) imports the full Git history; snapshot creates a new repository with a single parentless commit on main and never deletes."},
        "snapshot_ref": {"type": "string", "description": "Source branch name for mode='snapshot', such as master. Required in snapshot mode; no refs/ prefix."}},
        "required": ["source_url"]},
}
