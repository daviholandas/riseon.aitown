"""AI Town Factory Control Panel — backwards-compatible facade for Desktop, Telegram and the dashboard API.

The runtime logic lives in cohesive sibling modules; this module only re-exports them so existing callers
(`plugin/dashboard/plugin_api.py`, `plugin/tools.py`, `plugin/__init__.py`, `plugin/meso_loop.py`, tests)
keep importing `control_panel`:

- `panel_core`: `FactoryContext`, Hermes root, lazy YAML helpers, `panel.yaml`, in-memory secrets, platform env.
- `boards`: Kanban adapter, boards/cards/transitions, workflow launch, DevSecOps stage + Meso-Loop extraction.
- `decisions`: attention queue, decision requests, gate/batch/recovery/policy actions, factory defect routing.
- `metrics`: VictoriaMetrics, flow + DORA+Sec metrics, agents/probes, delivery (`staging`/`production`), workspaces.

`plugin_api.py` loads this file via a synthetic parent package so relative imports work without
adding the plugin directory to `sys.path`; direct standalone path imports append `_PLUGIN_DIR`
to `sys.path` in the fallback branch so `plugin/tools.py` never shadows Hermes's `tools` package.
No module of the panel imports PyYAML at top level (`ruamel.yaml` is enough).
"""
from __future__ import annotations

import shutil  # noqa: F401  (re-exported: tests patch `control_panel.shutil.which`)
import sys
import urllib.request  # noqa: F401  (re-exported: tests patch `control_panel.urllib.request.urlopen`)
from pathlib import Path

_PLUGIN_DIR = Path(__file__).resolve().parent

try:
    from . import boards, decisions, metrics, panel_core, sandboxes_panel  # noqa: F401
    from . import factory_platform as fp  # noqa: F401
    from . import gates_and_blockers as gb  # noqa: F401
    from . import project_contract as pc  # noqa: F401
    from .boards import *  # noqa: F401,F403
    from .decisions import *  # noqa: F401,F403
    from .guards import redact  # noqa: F401
    from .metrics import *  # noqa: F401,F403
    from .panel_core import *  # noqa: F401,F403
    from .sandboxes_panel import *  # noqa: F401,F403
    from .integrations import *  # noqa: F401,F403
    from .policy import engine as policy_engine  # noqa: F401
except ImportError:  # loaded outside package context (e.g. direct path import)
    if str(_PLUGIN_DIR) not in sys.path:
        sys.path.append(str(_PLUGIN_DIR))
    import boards  # type: ignore  # noqa: F401
    import decisions  # type: ignore  # noqa: F401
    import factory_platform as fp  # type: ignore  # noqa: F401
    import gates_and_blockers as gb  # type: ignore  # noqa: F401
    import metrics  # type: ignore  # noqa: F401
    import panel_core  # type: ignore  # noqa: F401
    import project_contract as pc  # type: ignore  # noqa: F401
    import sandboxes_panel  # type: ignore  # noqa: F401
    from boards import *  # type: ignore  # noqa: F401,F403
    from decisions import *  # type: ignore  # noqa: F401,F403
    from guards import redact  # type: ignore  # noqa: F401
    from metrics import *  # type: ignore  # noqa: F401,F403
    from panel_core import *  # type: ignore  # noqa: F401,F403
    from sandboxes_panel import *  # type: ignore  # noqa: F401,F403
    from integrations import *  # type: ignore  # noqa: F401,F403
    from policy import engine as policy_engine  # type: ignore  # noqa: F401

try:
    from .monitor_loop import collect_monitor_signals as get_monitor_signals, run_monitor_cycle as run_monitor_triage
except ImportError:
    if str(_PLUGIN_DIR) not in sys.path:
        sys.path.append(str(_PLUGIN_DIR))
    from monitor_loop import collect_monitor_signals as get_monitor_signals, run_monitor_cycle as run_monitor_triage
