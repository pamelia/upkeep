#!/usr/bin/env bash
# Add the checksum-verified native Linux CLI to the exact local worker build.
set -euo pipefail
base=${1:?expected a local Upkeep image}
runner=${2:?expected a runner image tag}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp "$(./scripts/cuenv --linux-binary)" "$work/cuenv"
docker build --build-arg "UPKEEP_IMAGE=$base" --tag "$runner" -f - "$work" <<'DOCKER'
ARG UPKEEP_IMAGE=upkeep:check
FROM ${UPKEEP_IMAGE}
COPY --chmod=755 cuenv /usr/local/bin/cuenv
ENTRYPOINT ["node", "/opt/upkeep/cuenv-runner.js"]
DOCKER
docker run --rm --network none --read-only --cap-drop ALL --security-opt no-new-privileges \
  --entrypoint /usr/local/bin/cuenv "$runner" --version
