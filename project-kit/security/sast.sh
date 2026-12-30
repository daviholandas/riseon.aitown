#!/usr/bin/env bash
set -euo pipefail

source_dir="$(cd "${1:?Usage: sast.sh PROJECT}" && pwd -P)"
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT

image=semgrep/semgrep:1.190.0@sha256:7addb2e70ff1a67e571b3b5ace219c6148b3cb0ba533008a6e1cf5d6ef164402
revision=f1d2b562b414783763fd02a6ed2736eaed622efa
git init -q "$scratch/catalog"
git -C "$scratch/catalog" fetch -q --depth 1 https://github.com/opengrep/opengrep-rules.git "$revision"
git -C "$scratch/catalog" checkout -q --detach FETCH_HEAD

# Select rule files across the catalog. Other YAML files include test data and statistics.
mkdir "$scratch/rules"
(
    cd "$scratch/catalog"
    git grep -lz '^rules:' -- '*.yaml' '*.yml' ':!*.test.yaml' ':!*.test.yml' |
        xargs -0 -r cp --parents -t "$scratch/rules" --
)

docker run --rm --network none \
    -v "$source_dir:/src:ro" -v "$scratch/rules:/rules:ro" -w /src \
    "$image" semgrep scan --metrics=off --disable-version-check --error --strict \
    --severity ERROR --jobs 2 --no-git-ignore --config /rules .
