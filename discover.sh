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
    ghcr.io/renovatebot/renovate:45.32.2@sha256:4947fcc4524d19633a8ba8f83429e9afa174b15b572b316b819900b645e41e69 |
    go run . "$revision"
