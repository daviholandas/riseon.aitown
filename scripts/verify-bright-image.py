"""Verify a Bright image and its provenance using the operator's Cosign public key."""
import base64
import json
import os
import re
import subprocess
import sys
from pathlib import Path


def main():
    repository, revision, ref = sys.argv[1:]
    digest = ref.rsplit("@", 1)[-1]
    if not re.fullmatch(r"sha256:[0-9a-f]{64}", digest) or digest == "sha256:" + "0" * 64:
        sys.exit(f"Invalid image digest: {ref}")
    image = ref.rsplit("@", 1)[0].rsplit("/", 1)[-1]
    if not re.fullmatch(r"aitown-[a-z0-9-]+", image):
        sys.exit(f"Unexpected image name in {ref}")
    if not re.fullmatch(r"[0-9a-f]{40}", revision):
        sys.exit("Set the full source revision of the published images.")
    if not os.environ.get("AITOWN_SIGNING_PUBLIC_KEY") and os.environ.get("AITOWN_SIGNING_PUBLIC_KEY_FILE"):
        os.environ["AITOWN_SIGNING_PUBLIC_KEY"] = Path(os.environ["AITOWN_SIGNING_PUBLIC_KEY_FILE"]).read_text()
    if not os.environ.get("AITOWN_SIGNING_PUBLIC_KEY"):
        sys.exit("Supply the trusted Cosign public key.")
    flags = ["--key", "env://AITOWN_SIGNING_PUBLIC_KEY", "--rekor-threshold=0", "--timestamp-threshold=0"]
    subprocess.run(["cosign", "verify", *flags, ref], stdout=subprocess.DEVNULL, check=True)
    output = subprocess.check_output(["cosign", "verify-attestation", "--type", "slsaprovenance1", *flags, ref])
    source = f"https://github.com/{repository}"
    workflow = f"{source}/.github/workflows/bright-images.yml"
    # Every image of one commit is signed with the same key and built by the same workflow, so the signature and the
    # commit alone do not prove WHICH image this is: the attestation must name the image it was built for. Without
    # this, anyone able to write to the registry could republish another image of the same commit under a name that
    # gets more privileges (the dispatcher holds the GitHub App key).
    for line in output.splitlines():
        statement = json.loads(base64.b64decode(json.loads(line)["payload"]))
        predicate = statement["predicate"]
        builder = predicate.get("runDetails", {}).get("builder", {}).get("id")
        built_image = predicate.get("buildDefinition", {}).get("externalParameters", {}).get("image")
        deps = predicate.get("buildDefinition", {}).get("resolvedDependencies", [])
        if (builder == workflow and built_image == image.removeprefix("aitown-")
                and any(d.get("uri") == f"git+{source}" and d.get("digest", {}).get("gitCommit") == revision for d in deps)):
            return
    sys.exit(f"No signed provenance for {ref} from {workflow} at revision {revision} built as {image.removeprefix('aitown-')}")


if __name__ == "__main__":
    main()
