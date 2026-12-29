#!/usr/bin/env python3
"""Report repository pins that lag behind the latest upstream release.

Renovate proposes updates, but a pin can silently fall behind whenever Renovate is not scanning the repository,
or an update is declined. This check queries the upstream registries
directly and fails on any pin that is not the newest release, unless it is listed in
`security/freshness-exemptions.yaml` with a reason and an expiry date (`expired_at`). An expired entry no longer
exempts its pin and fails `--strict`.

Covered pins:
  * security/images.lock.yaml          image tags (Docker Hub, GHCR, Quay)
  * nodes/bright/images/hermes/Dockerfile         HERMES_AGENT_VERSION against the newest vX.Y.Z Hermes Agent release
  * security/artifacts.lock.yaml        GitHub release assets (entries whose URL is a github.com release download)

Not covered (deliberately): `.mise.toml` and `nodes/bright/sandbox/mise.toml` (heterogeneous tool registries - `mise outdated`
covers them) and non-GitHub artifact URLs (sqlite.org, downloads.claude.ai).

Usage: python3 scripts/check-freshness.py [--strict] [--json]
  default   print the report and exit 0 (report mode)
  --strict  exit 1 when any non-exempt pin lags or any exemption is expired or has no valid `expired_at`
  --json    machine-readable report on stdout

Set `GH_TOKEN` or `GITHUB_TOKEN` to authenticate api.github.com requests (avoids the anonymous rate limit).
Requires PyYAML.
"""
from __future__ import annotations

import datetime
import json
import os
import re
import sys
import urllib.error
import urllib.request
from pathlib import Path

try:
    import yaml
except ImportError:
    sys.exit("check-freshness: PyYAML is required (run `uv run --with pyyaml python3 scripts/check-freshness.py` "
             "or `pip install pyyaml`)")

ROOT = Path(__file__).resolve().parents[1]
UA = {"User-Agent": "aitown-freshness/1.0"}
ACCEPT = ("application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.list.v2+json,"
          "application/vnd.oci.image.manifest.v1+json,application/vnd.docker.distribution.manifest.v2+json")
PLAIN_TAG = re.compile(r"^v?\d+(\.\d+){1,3}$")


def get(url: str, headers: dict | None = None) -> tuple[bytes, dict]:
    req = urllib.request.Request(url, headers={**UA, **(headers or {})})
    gh_token = os.environ.get("GH_TOKEN") or os.environ.get("GITHUB_TOKEN")
    if gh_token and url.startswith("https://api.github.com/"):
        # Unredirected: the token must never follow a redirect to another host.
        req.add_unredirected_header("Authorization", f"Bearer {gh_token}")
    with urllib.request.urlopen(req, timeout=45) as resp:
        return resp.read(), {k.lower(): v for k, v in resp.headers.items()}


def verkey(tag: str) -> tuple[int, ...]:
    return tuple(int(x) for x in re.findall(r"\d+", tag)[:4]) or (0,)


def newest_plain(tags: list[str]) -> str | None:
    plain = [t for t in tags if t and PLAIN_TAG.match(t)]
    return max(plain, key=verkey) if plain else None


# --- registries -------------------------------------------------------------------------------------------------

def token(host: str, repo: str) -> str:
    if host == "registry-1.docker.io":
        url = f"https://auth.docker.io/token?service=registry.docker.io&scope=repository:{repo}:pull"
    else:
        url = f"https://{host}/token?service={host}&scope=repository:{repo}:pull"
    return json.loads(get(url)[0])["token"]


def split_image(image: str) -> tuple[str, str]:
    parts = image.split("/")
    if "." in parts[0] or ":" in parts[0]:
        host, repo = parts[0], "/".join(parts[1:])
    else:
        host, repo = "docker.io", image
    if host == "docker.io":
        host, repo = "registry-1.docker.io", (repo if "/" in repo else f"library/{repo}")
    return host, repo


def image_tags(image: str) -> list[str]:
    host, repo = split_image(image)
    if host == "quay.io":
        tags, page = [], 1
        while page <= 5:
            data = json.loads(get(f"https://quay.io/api/v1/repository/{repo}/tag/?limit=100&page={page}&onlyActiveTags=true")[0])
            tags += [t["name"] for t in data.get("tags", [])]
            if not data.get("has_additional"):
                break
            page += 1
        return tags

    return _tag_list(host, repo)


def _tag_list(host: str, repo: str) -> list[str]:
    tok = token(host, repo)
    tags, url = [], f"https://{host}/v2/{repo}/tags/list?n=1000"
    while url and len(tags) < 20000:
        body, headers = get(url, {"Authorization": f"Bearer {tok}"})
        tags += json.loads(body).get("tags") or []
        match = re.search(r'<([^>]+)>;\s*rel="next"', headers.get("link", ""))
        url = match.group(1) if match else None
        if url and url.startswith("/"):
            url = f"https://{host}{url}"
    return tags


def github_latest_release(repo: str) -> str | None:
    data = json.loads(get(f"https://api.github.com/repos/{repo}/releases/latest")[0])
    return data.get("tag_name")


def hermes_latest_release() -> str | None:
    """Newest vX.Y.Z release; `releases/latest` can be a date, canary or rc tag."""
    data = json.loads(get("https://api.github.com/repos/NousResearch/hermes-agent/releases?per_page=100")[0])
    tags = [r["tag_name"] for r in data if not r.get("draft") and not r.get("prerelease")
            and re.fullmatch(r"v\d{1,3}\.\d+\.\d+", r.get("tag_name", ""))]
    return max(tags, key=verkey) if tags else None


# --- pin collection ---------------------------------------------------------------------------------------------

def read(path: str) -> str:
    return (ROOT / path).read_text(encoding="utf-8")


def image_pins() -> list[dict]:
    pins = []
    for match in re.finditer(r'image:\s*"([^":@\s]+):([^":@\s]+)"\s*\n\s*digest:\s*"sha256:[a-f0-9]{64}"'
                             r'(?:\s*\n\s*indirect:\s*true)?(?:\s*\n\s*via:\s*"([^"]*)")?', read("security/images.lock.yaml")):
        image, tag, via = match.group(1), match.group(2), match.group(3) or ""
        pins.append({"kind": "image", "name": image, "pinned": tag, "via": via})
    return pins


def artifact_pins() -> list[dict]:
    pins = []
    for block in re.split(r"\n  - name:", read("security/artifacts.lock.yaml"))[1:]:
        name = block.split("\n", 1)[0].strip()
        version = re.search(r'^\s*version:\s*"?([^"\n]+)"?', block, re.M)
        url = re.search(r'^\s*url:\s*"([^"]+)"', block, re.M)
        if not (version and url):
            continue
        repo = re.match(r"https://github\.com/([^/]+/[^/]+)/releases/", url.group(1))
        if repo:
            pins.append({"kind": "artifact", "name": name, "pinned": version.group(1).strip(), "repo": repo.group(1)})
    return pins


def hermes_pins() -> list[dict]:
    match = re.search(r"^ARG HERMES_AGENT_VERSION=(\S+)$", read("nodes/bright/images/hermes/Dockerfile"), re.M)
    return [{"kind": "hermes", "name": "NousResearch/hermes-agent", "pinned": match.group(1)}] if match else []


def exemptions(today: datetime.date) -> tuple[dict[str, str], list[str]]:
    """Active exemptions (pin -> reason) and the problems that must fail `--strict` (expired or malformed)."""
    path = ROOT / "security/freshness-exemptions.yaml"
    if not path.exists():
        return {}, []
    active, problems = {}, []
    for entry in (yaml.safe_load(path.read_text(encoding="utf-8")) or {}).get("exemptions") or []:
        pin, reason, expires = entry.get("pin"), entry.get("reason"), entry.get("expired_at")
        if isinstance(expires, str):
            try:
                expires = datetime.date.fromisoformat(expires)
            except ValueError:
                expires = None
        if not (pin and reason and type(expires) is datetime.date):
            problems.append(f"exemption {pin or '?'}: needs `pin`, `reason` and an `expired_at: YYYY-MM-DD`")
        elif expires < today:
            problems.append(f"exemption {pin}: expired on {expires.isoformat()}")
        else:
            active[pin] = reason
    return active, problems


# --- evaluation -------------------------------------------------------------------------------------------------

def evaluate(pin: dict) -> dict:
    try:
        if pin["kind"] == "hermes":
            latest = hermes_latest_release()
        elif pin["kind"] == "image":
            if not PLAIN_TAG.match(pin["pinned"]):
                return {**pin, "status": "skip",
                        "detail": "variant tag (suffix or non-semver); compare against its base image manually"}
            latest = newest_plain(image_tags(pin["name"]))
        elif pin["kind"] == "artifact":
            latest = github_latest_release(pin["repo"])
    except (urllib.error.URLError, KeyError, ValueError, json.JSONDecodeError) as err:
        return {**pin, "status": "error", "detail": f"{type(err).__name__}: {err}"}
    if latest is None:
        return {**pin, "status": "skip", "detail": "no comparable release tag upstream"}
    if verkey(latest) < verkey(pin["pinned"]):
        # Some registries return a partial or unordered tag list; never claim "ok" on a set that lacks the pin.
        return {**pin, "latest": latest, "status": "unverified",
                "detail": "upstream tag list does not contain the pinned version; compare manually"}
    lag = verkey(latest) > verkey(pin["pinned"])
    return {**pin, "latest": latest, "status": "lag" if lag else "ok"}


def main() -> int:
    strict = "--strict" in sys.argv
    as_json = "--json" in sys.argv
    exempt, problems = exemptions(datetime.date.today())
    pins = image_pins() + artifact_pins() + hermes_pins()
    results = []
    for pin in pins:
        key = f"{pin['kind']}:{pin['name']}"
        if key in exempt:
            results.append({**pin, "status": "exempt", "detail": exempt[key]})
            continue
        results.append(evaluate(pin))

    if as_json:
        print(json.dumps(results, indent=2, sort_keys=True))
    else:
        for res in sorted(results, key=lambda r: (r["status"] != "lag", r["kind"], r["name"])):
            latest = res.get("latest", "-")
            detail = f"  ({res['detail']})" if res.get("detail") else ""
            print(f"{res['status'].upper():7} {res['kind']:8} {res['name']:55} pinned={res['pinned']:22} latest={latest}{detail}")
        lags = [r for r in results if r["status"] == "lag"]
        print(f"\n{len(results)} pins checked, {len(lags)} lagging, "
              f"{sum(1 for r in results if r['status'] == 'exempt')} exempt, "
              f"{sum(1 for r in results if r['status'] == 'unverified')} unverified, "
              f"{sum(1 for r in results if r['status'] in ('error', 'skip'))} unresolved.")
    for problem in problems:
        print(f"ERROR: {problem}", file=sys.stderr)
    if strict and (problems or any(r["status"] == "lag" for r in results)):
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
