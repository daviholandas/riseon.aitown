"""The Housekeeper's omp profile: one source of truth for two consumers (stdlib only).

* `mode="runner"`: the sandboxed one-shot repair run (the runner writes `config.yml` + `models.yml` + the `explorer`
  agent into a throwaway omp agent dir and starts omp with `--no-tools --tools <RUNNER_TOOLS>`).
* `mode="workstation"`: the operator's own interactive omp (`aitown housekeeper work`, `--config <overlay>`): model
  routing, retry/fallback, prewalk and efficiency settings only; credentials and base URLs stay the operator's own.

Exactly two LLM providers exist: omp's `minimax-code` and `zai` (both are Anthropic-Messages providers in omp 19.8.2:
`POST <baseUrl>/v1/messages`, bearer auth). Every fact below was checked against omp 19.8.2 (binary + docs + a scripted
fake server), not assumed; the model choices themselves are defaults, NOT benchmark-backed: they are cost/latency
informed guesses meant to be overridden with HOUSEKEEPER_MODEL / HOUSEKEEPER_FALLBACK_MODEL.
"""
from __future__ import annotations

import json
import re
from collections.abc import Mapping
from dataclasses import dataclass
from typing import Literal

MINIMAX = "minimax-code"
ZAI = "zai"
PROVIDERS = (MINIMAX, ZAI)

# Defaults (omp catalog 19.8.2: both 1M context, fixed prices, reasoning, Anthropic Messages wire shape).
DEFAULT_PRIMARY = "minimax-code/MiniMax-M4"
DEFAULT_FALLBACK = "zai/glm-5.4"
# Cheap routing target per provider for `smol`/`tiny` and the read-only `explorer` subagent (catalog: MiniMax-M3.1-Flash
# $0.15/$0.6, 1M ctx; glm-4.7-flashx $0.07/$0.4, 203k ctx). Not zai/glm-5.3-flash: omp calls it over /chat/completions.
CHEAP = {MINIMAX: "MiniMax-M3.1-Flash", ZAI: "glm-4.7-flashx"}

# Explicit thinking levels. omp's `auto` classifier costs an extra judge request per prompt and, without a native judge,
# resolves a bare selector to the model's top level (observed: effort `max`); a role suffix is honoured exactly and omp
# clamps a level a model lacks to the nearest supported one (observed: glm-5.4 has low/high/max, `medium` -> `low`).
# `high` and `low` exist on every reasoning model of both providers except glm-5.2 (high/max only), which clamps.
LEVEL_WORK = "high"
LEVEL_CHEAP = "low"

# Selectors the gateway profile cannot serve: the housekeeper gateway allows exactly `POST /v1/messages`, and omp talks
# `/chat/completions` to these (observed against omp 19.8.2), or the catalog has no price for them so `--max-cost`
# could not account their spend (pricingStatus `unknown`). Checked over every chat model of both providers.
UNSUPPORTED_FOR_RUNNER = {
    "minimax-code/MiniMax-M2.1-lightning": "omp calls it over /chat/completions and the catalog has no price",
    "minimax-code/MiniMax-M2.5-lightning": "omp calls it over /chat/completions",
    "zai/glm-5.3-flash": "omp calls it over /chat/completions",
    "zai/glm-4.5-flash": "the catalog has no price, so --max-cost cannot account it",
    "zai/glm-4.6v-flash": "the catalog has no price, so --max-cost cannot account it",
    "zai/glm-4.7-flash": "the catalog has no price, so --max-cost cannot account it",
}

PLACEHOLDER_KEY = "housekeeper-gateway-placeholder"

# The only built-in tools the one-shot run gets (`yield` is added by --output-schema). Chosen by value vs. risk:
#  read/grep/glob/edit/write/bash  the working set (`edit` runs in `replace` mode, see `edit` below).
#  ast_grep                        structural search; omp-native (no language server, no network), so it runs in the lean
#                                  image (verified); ~0.8k schema tokens, cached after the first request.
#  task                            parallel read-only exploration on the cheap model through the `explorer` agent.
# Left out on purpose: ast_edit (preview-then-`resolve` two-step per rewrite, ~0.9k schema tokens; `edit` already covers
# small repairs), lsp (needs language servers the lean image does not ship; --no-lsp), eval (a 11k-char schema and a
# Python/JS kernel for what bash does), find (needs a native judge model; none exists for these providers), todo, web_search,
# github, browser, memory/recall tools (ADR-0013: no network tools, no forge access, no memory; the container and this
# list are the boundary).
RUNNER_TOOLS = "read,grep,glob,edit,write,bash,ast_grep,task"
EXPLORER_TOOLS = ("read", "grep", "glob", "ast_grep")

# Bundled subagents that would break the tool boundary or waste money: `scout`/`reviewer` ship with `web_search`
# (verified: a spawned scout got web_search under --no-tools) and `task`/`sonic` are full-capability workers that
# inherit nothing useful from a restricted parent. Only the custom read-only `explorer` stays spawnable.
DISABLED_AGENTS = ("task", "sonic", "scout", "reviewer", "security-reviewer")

# Context ceiling per request. Both defaults have 1M windows; omp's default threshold is derived from the window, which
# would let each request carry ~1M prompt tokens. 120k keeps per-request cost bounded (not benchmarked).
COMPACTION_THRESHOLD_TOKENS = 120_000

_PROVIDER = re.compile(r"^(" + "|".join(PROVIDERS) + r")$")
_MODEL = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,80}$")  # no `:` — the profile owns the thinking level


class ProfileError(ValueError):
    """The requested model chain cannot be rendered."""


@dataclass(frozen=True)
class Selector:
    provider: str
    model: str

    def __str__(self) -> str:
        return f"{self.provider}/{self.model}"

    def at(self, level: str) -> str:
        return f"{self.provider}/{self.model}:{level}"


def parse_selector(value: str, *, name: str = "model") -> Selector:
    provider, sep, model = (value or "").strip().partition("/")
    if not sep or not _PROVIDER.match(provider) or not _MODEL.match(model):
        raise ProfileError(f"{name} must be <provider>/<model> with provider one of {', '.join(PROVIDERS)} "
                           f"(no thinking suffix), got {value!r}")
    return Selector(provider, model)


def check_chain(primary: str, fallback: str | None, *, gateway: bool) -> tuple[Selector, Selector | None]:
    """Parse and validate a primary/fallback pair. The fallback is a model of the OTHER provider, so a chain can never
    hold the same underlying model twice. `gateway=True` also rejects models the housekeeper gateway cannot serve."""
    first = parse_selector(primary, name="primary model")
    second = parse_selector(fallback, name="fallback model") if (fallback or "").strip() else None
    if second is not None and second.provider == first.provider:
        raise ProfileError(f"the fallback model must belong to the other provider than {first.provider}, got {second}")
    if gateway:
        for sel in (first, second):
            if sel is not None and str(sel) in UNSUPPORTED_FOR_RUNNER:
                raise ProfileError(f"{sel} cannot run behind the housekeeper gateway: {UNSUPPORTED_FOR_RUNNER[str(sel)]}")
    return first, second


def _other(provider: str) -> str:
    return ZAI if provider == MINIMAX else MINIMAX


def _cheap(provider: str) -> Selector:
    return Selector(provider, CHEAP[provider])


def _routing(first: Selector, second: Selector | None, mode: str) -> tuple[dict, dict]:
    """`modelRoles` and `retry.fallbackChains`. Chains point at the other provider and never contain the role's own
    model (verified: a chain without the primary is followed when the primary fails with a hard error)."""
    cheap_first = _cheap(first.provider)
    cheap_second = _cheap(second.provider) if second else None
    roles: dict[str, str] = {"default": first.at(LEVEL_WORK), "smol": cheap_first.at(LEVEL_CHEAP)}
    chains: dict[str, list[str]] = {}
    if second:
        chains["default"] = [second.at(LEVEL_WORK)]
        chains["smol"] = [cheap_second.at(LEVEL_CHEAP)]
    if mode == "runner":
        # `tiny` serves the one-line labels omp requests per spawned subagent (verified: they go to the provider).
        roles["tiny"] = cheap_first.at(LEVEL_CHEAP)
        if second:
            chains["tiny"] = [cheap_second.at(LEVEL_CHEAP)]
    else:
        # Interactive roles omp really has: slow (/slow), plan (plan mode), task (generic subagents), reviewer (a second
        # opinion from the OTHER provider when one exists), tiny/commit (cheap).
        roles.update({"slow": first.at("max"), "plan": first.at(LEVEL_WORK), "task": first.at(LEVEL_WORK),
                      "tiny": cheap_first.at(LEVEL_CHEAP), "commit": cheap_first.at(LEVEL_CHEAP)})
        roles["reviewer"] = (second or first).at(LEVEL_WORK)
        if second:
            chains["slow"] = [second.at("max")]
            chains["plan"] = [second.at(LEVEL_WORK)]
            chains["task"] = [second.at(LEVEL_WORK)]
            chains["reviewer"] = [first.at(LEVEL_WORK)]
            chains["tiny"] = chains["commit"] = [cheap_second.at(LEVEL_CHEAP)]
    return roles, chains


def omp_settings(primary: str, fallback: str | None, *, mode: Literal["runner", "workstation"]) -> dict:
    """The omp `config.yml` document as a plain mapping."""
    if mode not in ("runner", "workstation"):
        raise ProfileError(f"unknown mode {mode!r}")
    first, second = check_chain(primary, fallback, gateway=mode == "runner")
    roles, chains = _routing(first, second, mode)
    doc: dict = {
        "modelRoles": roles,
        "retry": {
            # Provider-layer retries (~10 attempts, ~49 s) run before omp's own; maxRetries bounds omp's second layer and
            # maxDelayMs makes a long Retry-After fail over to the other provider instead of sleeping (default 5 min).
            "maxRetries": 3,
            "maxDelayMs": 30_000,
            "fallbackChains": chains,
            # One run only: once the primary failed over, stay on the fallback instead of probing the primary again.
            "fallbackRevertPolicy": "never",
        },
        # Prewalk (strong planner -> cheap implementer) needs a native judge model; none exists for these providers.
        "prewalk": {"enabled": False, "auto": "off"},
        "edit": {
            # `replace` = exact `old_string` -> `new_string` (+ `replace_all`), the str_replace convention both model
            # families know; a miss or an ambiguous match fails loudly instead of being fuzzily applied. Verified: with
            # this setting both default models get that schema; omp's per-model default would be the `@@:open` DSL
            # (`sloppy`), and `hashline` silently degrades to `replace` on MiniMax-M4. Not benchmarked.
            "mode": "replace",
        },
        "astGrep": {"enabled": True},  # off by default in a clean agent dir (verified: tool unavailable until enabled)
        "compaction": {
            # `shake` is local (spills old tool output to local:// files, no model call); `soft` is the model-summary
            # fallback. The default order starts with `remote` (no such lane for these providers) and reaches `spotlight`,
            # a third-party service (spotlight.url) that must not see defect-related code, and `snapcompact` (PNG frames).
            "methodOrder": ["shake", "soft"],
            "thresholdTokens": COMPACTION_THRESHOLD_TOKENS,
        },
    }
    if mode == "runner":
        doc["compaction"]["idleEnabled"] = False  # one continuous run; the idle timer is for people who walk away
        doc["providers"] = {
            # Cache refresh replays/pre-warms a request on an idle timer; MiniMax/Z.ai cache semantics for it are
            # unverified and the run is continuous, so it would only add gateway traffic.
            "cacheWarming": "off",
        }
        doc["task"] = {
            "disabledAgents": list(DISABLED_AGENTS),
            "maxConcurrency": 3,
            "isolation": {"enabled": False},  # explorer is read-only; drops the `isolated` field from the task schema
            "agentSoftRequestBudget": {"explorer": 25},  # wrap-up notice at 25 requests, forced stop at 1.5x
        }
        # Defence in depth next to --no-tools (which already loads none of these): a spawned subagent re-reads settings.
        doc["web_search"] = {"enabled": False}
        doc["github"] = {"enabled": False}
        doc["browser"] = {"enabled": False}
        doc["memory"] = {"backend": "off"}
        doc["update"] = {"auto": False}
        doc["startup"] = {"checkUpdate": False}
    return doc


def _scalar(value) -> str:
    return json.dumps(value)  # JSON scalars are valid YAML scalars


def _emit(doc: Mapping, indent: int = 0) -> list[str]:
    pad = "  " * indent
    lines: list[str] = []
    for key, value in doc.items():
        if isinstance(value, Mapping):
            if value:
                lines.append(f"{pad}{key}:")
                lines.extend(_emit(value, indent + 1))
            else:
                lines.append(f"{pad}{key}: {{}}")
        elif isinstance(value, (list, tuple)):
            lines.append(f"{pad}{key}: [{', '.join(_scalar(v) for v in value)}]")
        else:
            lines.append(f"{pad}{key}: {_scalar(value)}")
    return lines


def render_omp_config(primary: str, fallback: str | None, *, mode: Literal["runner", "workstation"]) -> str:
    """YAML for omp's `config.yml` / a `--config` overlay."""
    header = [f"# Housekeeper omp profile ({mode}); generated by housekeeper_runner.profile, do not edit.",
              "# Model choices are defaults, not benchmark-backed."]
    return "\n".join([*header, *_emit(omp_settings(primary, fallback, mode=mode))]) + "\n"


def render_models_yml(base_urls: Mapping[str, str]) -> str:
    """`models.yml` for the runner: only providers with a configured gateway base URL, each with the placeholder key."""
    providers = {}
    for provider in PROVIDERS:
        url = (base_urls.get(provider) or "").strip()
        if url:
            providers[provider] = {"baseUrl": url, "apiKey": PLACEHOLDER_KEY}
    if not providers:
        raise ProfileError("no provider base URL configured")
    return json.dumps({"providers": providers}, indent=1) + "\n"  # JSON is valid YAML


def render_explorer_agent() -> str:
    """Custom omp subagent `explorer` (agent dir `agents/explorer.md`): read-only, cheap model, plain-text
    reply."""
    tools = "\n".join(f"  - {t}" for t in EXPLORER_TOOLS)
    return f"""---
name: explorer
description: "Read-only explorer on the cheap model: locates code, traces call sites and reads files for you, and returns a compact summary. Cannot edit files or run commands; use it to fan out several independent look-ups in one task call."
tools:
{tools}
model:
  - "@smol"
thinkingLevel: {LEVEL_CHEAP}
readSummarize: false
---

Answer the assignment by searching and reading the code; report only what the parent needs, with `path:start-end`
references instead of pasted code. Never read whole large files; use `grep`/`ast_grep` first and read ranges.
You are read-only: you cannot edit files or run commands. If the assignment needs that, say so in your reply and stop.
"""


def cli(argv: list[str]) -> int:
    """`python -m housekeeper_runner omp-config --primary P --fallback F --mode runner|workstation` -> YAML on stdout."""
    import argparse
    import sys

    parser = argparse.ArgumentParser(prog="housekeeper_runner omp-config", description=cli.__doc__)
    parser.add_argument("--primary", default=DEFAULT_PRIMARY, help=f"provider/model (default {DEFAULT_PRIMARY})")
    parser.add_argument("--fallback", default=DEFAULT_FALLBACK,
                        help=f"provider/model of the other provider, '' for none (default {DEFAULT_FALLBACK})")
    parser.add_argument("--mode", choices=("runner", "workstation"), required=True)
    args = parser.parse_args(argv)
    try:
        text = render_omp_config(args.primary, args.fallback, mode=args.mode)
    except ProfileError as exc:
        print(f"housekeeper-runner: omp-config: {exc}", file=sys.stderr)
        return 2
    sys.stdout.write(text)
    return 0
