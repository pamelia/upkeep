#!/usr/bin/env bash
# Scan only committed sources. Keep credentials, untracked files and Git metadata off the mount.
set -euo pipefail
root=$(cd "$(dirname "$0")" && pwd)
repo=${1:?expected a local repository path}
revision=$(git -C "$repo" rev-parse --verify HEAD)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -m 755 "$work/source"
git -C "$repo" archive "$revision" | tar -xf - -C "$work/source"
cd "$root"
docker run --rm --network none --cap-drop ALL --security-opt no-new-privileges \
    -v "$work/source:/source:ro" -w /source \
    -v "$root/renovate:/opt/upkeep:ro" -e RENOVATE_CONFIG_FILE=/opt/upkeep/config.js \
    -e LOG_LEVEL=info -e LOG_FORMAT=json \
    ghcr.io/renovatebot/renovate:45.61.0@sha256:0f16f4775c300d3edb661f6c93842921ff0a19bf1400bef28aad93bc4b7957aa |
    go run . "$revision"
