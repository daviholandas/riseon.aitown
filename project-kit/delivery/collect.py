import argparse
import json
import re
from pathlib import Path


def collect(artifacts, repository, images):
    if not images:
        raise ValueError("the image matrix is empty")
    expected = {f"factory-image-{image['name']}": image for image in images}
    actual = {item.name for item in artifacts.iterdir()}
    # download-artifact extracts a single match directly into the target path.
    flat = len(expected) == 1 and actual == {f"{artifact}.txt" for artifact in expected}
    if not flat and actual != expected.keys():
        missing = ", ".join(sorted(expected.keys() - actual)) or "none"
        extra = ", ".join(sorted(actual - expected.keys())) or "none"
        raise ValueError(f"image artifacts do not match the matrix (missing: {missing}; extra: {extra})")

    result = {}
    for artifact, image in expected.items():
        directory = artifacts if flat else artifacts / artifact
        ref = (directory / f"{artifact}.txt").read_text(encoding="utf-8").strip()
        prefix = "ghcr.io/" + repository.lower() + image["repository_suffix"]
        if not re.fullmatch(re.escape(prefix) + r"@sha256:[0-9a-f]{64}", ref):
            raise ValueError(f"{artifact} does not contain a valid digest for {prefix}")
        result[image["name"]] = ref
    return result


def main():
    parser = argparse.ArgumentParser(description="Collect GHCR references from the compose matrix artifacts")
    parser.add_argument("artifacts", type=Path)
    parser.add_argument("repository")
    parser.add_argument("images", type=json.loads)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    try:
        result = collect(args.artifacts, args.repository, args.images)
        args.output.write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")
    except (OSError, ValueError) as error:
        parser.exit(1, f"{error}\n")
    print(json.dumps(result, separators=(",", ":")))


if __name__ == "__main__":
    main()
