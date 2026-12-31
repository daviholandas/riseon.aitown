"""Read-only image digest lookup tool backed by the Bright credential gateway."""

import http.client
import json
import re
import urllib.parse

IMAGE_DIGEST_TOOL = "resolve_image_digest"
DEFAULT_GATEWAY_URL = "http://aitown-credential-gateway:8080"
RESOLVE_PATH = "/image-digest/resolve"
DEFAULT_TIMEOUT = 15
MAX_RESPONSE_BYTES = 256 * 1024
MAX_IMAGE_LEN = 200
MAX_REPO_LEN = 128
MAX_TAG_LEN = 128

ALLOWED_REGISTRIES = {
    "docker.io",
    "mcr.microsoft.com",
    "ghcr.io",
    "quay.io",
    "registry.k8s.io",
    "gcr.io",
    "public.ecr.aws",
}
SUPPORTED_REGISTRIES_TEXT = (
    "docker.io, mcr.microsoft.com, ghcr.io, quay.io, "
    "registry.k8s.io, gcr.io/distroless, public.ecr.aws"
)

_REPO_SEGMENT = re.compile(r"[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*")
_TAG = re.compile(r"[A-Za-z0-9_][A-Za-z0-9._-]{0,127}")

TOOL_SCHEMA = {
    "name": IMAGE_DIGEST_TOOL,
    "description": (
        "Resolve a public container image tag to its canonical digest-pinned reference, "
        "media type, and supported platforms via the factory gateway (read-only manifest lookup; "
        "no image download or credentials). Supported registries: "
        f"{SUPPORTED_REGISTRIES_TEXT}."
    ),
    "parameters": {
        "type": "object",
        "properties": {
            "image": {
                "type": "string",
                "description": (
                    "Public registry and repository without a tag or digest "
                    "(for example 'alpine', 'docker.io/library/alpine', "
                    "'mcr.microsoft.com/dotnet/runtime', 'ghcr.io/octo-org/example', "
                    "'gcr.io/distroless/static-debian12')."
                ),
            },
            "tag": {
                "type": "string",
                "description": "Explicit image tag to resolve (for example '3.21' or '1.0.0').",
            },
        },
        "required": ["image", "tag"],
        "additionalProperties": False,
    },
}


def validate_inputs(image, tag):
    """Validate image and tag locally before calling the gateway. Returns an error string or None."""
    if not isinstance(image, str) or not image:
        return "image must be a non-empty string without a tag or digest."
    if not isinstance(tag, str) or not tag:
        return "tag must be a non-empty string (for example, '3.21' or '1.0.0')."
    if len(image) > MAX_IMAGE_LEN:
        return f"image exceeds {MAX_IMAGE_LEN} characters; shorten the repository path."
    if any(ord(ch) <= 0x20 or ord(ch) >= 0x7F for ch in image):
        return "image contains whitespace or invalid characters; pass a clean ASCII repository name."
    if "@" in image:
        return "image must not contain a digest (@...); pass the image name and tag separately."
    if "://" in image:
        return "image must not include a URL scheme; pass only registry/repository without https://."
    if any(ch in image for ch in ("?", "#", "\\")):
        return "image contains forbidden URL characters (?, # or \\); pass only registry/repository."
    if "%" in image:
        return "image must not contain percent-encoding (%); pass a plain repository name."
    if ":" in image:
        return "image must not contain a port or inline tag (:); pass the tag in the tag field and omit ports."
    if ".." in image or "//" in image or image.startswith("/") or image.endswith("/"):
        return "image contains path traversal or empty segments; pass registry/repository with single slashes."
    if len(tag) > MAX_TAG_LEN or ".." in tag or not _TAG.fullmatch(tag):
        return (
            "invalid tag format; use 1-128 ASCII letters, digits, dots, underscores or hyphens, "
            "starting with an alphanumeric or underscore and without '..'."
        )

    first, sep, rest = image.partition("/")
    if "." in first or first == "localhost":
        if first != first.lower():
            return "registry hostname must be lowercase."
        if first not in ALLOWED_REGISTRIES:
            return f"registry '{first}' is not allowlisted; supported registries are: {SUPPORTED_REGISTRIES_TEXT}."
        if not sep or not rest:
            return f"image '{image}' is missing a repository name after '{first}/'."
        registry, repo = first, rest
    else:
        registry, repo = "docker.io", image

    if registry == "docker.io" and "/" not in repo:
        repo = f"library/{repo}"
    if len(repo) > MAX_REPO_LEN:
        return f"repository name exceeds {MAX_REPO_LEN} characters."
    segments = repo.split("/")
    if not 1 <= len(segments) <= 4 or not all(_REPO_SEGMENT.fullmatch(seg) for seg in segments):
        return "invalid repository name; use lowercase letters, digits, dots, underscores or hyphens separated by single slashes."
    if registry == "gcr.io" and not repo.startswith("distroless/"):
        return (
            "only gcr.io/distroless images are allowlisted on gcr.io; "
            f"supported registries are: {SUPPORTED_REGISTRIES_TEXT}."
        )
    return None


def resolve_image_digest(image, tag, *, gateway_url=DEFAULT_GATEWAY_URL, timeout=DEFAULT_TIMEOUT):
    """Call the credential gateway's read-only image-digest endpoint directly (bypassing proxies)."""
    error = validate_inputs(image, tag)
    if error:
        return {"error": error}

    parsed = urllib.parse.urlsplit(gateway_url)
    if parsed.scheme not in {"http", "https"} or not parsed.hostname or parsed.username or parsed.password:
        return {"error": "image digest gateway URL is misconfigured; contact the operator."}
    port = parsed.port or (443 if parsed.scheme == "https" else 80)
    conn_cls = http.client.HTTPSConnection if parsed.scheme == "https" else http.client.HTTPConnection
    conn = conn_cls(parsed.hostname, port, timeout=timeout)
    payload = json.dumps({"image": image, "tag": tag}).encode("utf-8")
    try:
        conn.request("POST", RESOLVE_PATH, body=payload, headers={"Content-Type": "application/json"})
        with conn.getresponse() as resp:
            raw = resp.read(MAX_RESPONSE_BYTES + 1)
            if len(raw) > MAX_RESPONSE_BYTES:
                return {"error": "image digest gateway response exceeded the size limit; retry later."}
            try:
                data = json.loads(raw.decode("utf-8"))
            except (UnicodeDecodeError, ValueError):
                return {"error": f"image digest gateway returned an unreadable response (HTTP {resp.status}); retry later."}
            if not isinstance(data, dict):
                return {"error": "image digest gateway returned an invalid JSON payload; retry later."}
            if not 200 <= resp.status < 300:
                msg = data.get("error")
                if isinstance(msg, str) and msg.strip():
                    return {"error": msg.strip()}
                return {"error": f"image digest lookup failed (HTTP {resp.status}); verify the image name and tag."}
            if not isinstance(data.get("digest"), str) or not isinstance(data.get("reference"), str):
                return {"error": "image digest gateway response is missing digest or reference."}
            return {
                "reference": data["reference"],
                "registry": data.get("registry", ""),
                "repository": data.get("repository", ""),
                "tag": data.get("tag", tag),
                "digest": data["digest"],
                "media_type": data.get("media_type", ""),
                "platforms": data.get("platforms") if isinstance(data.get("platforms"), list) else [],
                "cached": bool(data.get("cached", False)),
            }
    except (OSError, http.client.HTTPException):
        return {"error": "could not reach the image digest gateway; wait briefly and retry."}
    finally:
        conn.close()


def handle_resolve_image_digest(args, **kwargs):
    """Hermes tool handler returning a JSON string."""
    if not isinstance(args, dict):
        return json.dumps({"error": "arguments must be an object with image and tag strings."})
    unexpected = sorted(set(args.keys()) - {"image", "tag"})
    if unexpected:
        return json.dumps({"error": f"unexpected argument(s): {', '.join(unexpected)}; pass only image and tag."})
    result = resolve_image_digest(args.get("image"), args.get("tag"))
    return json.dumps(result)


def register_image_digest_tool(ctx):
    """Register resolve_image_digest under the terminal toolset so all three roles receive it."""
    ctx.register_tool(
        name=IMAGE_DIGEST_TOOL,
        toolset="terminal",
        schema=TOOL_SCHEMA,
        handler=handle_resolve_image_digest,
    )
