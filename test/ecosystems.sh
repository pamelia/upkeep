#!/usr/bin/env bash
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# Keep the host temp directory private. Only the synthetic fixtures are
# mounted for the image's non-root user, which has a different UID on Linux.
mkdir -m 755 "$tmp/auth"
printf 'ghs_fixture' > "$tmp/auth/token"
echo '{"Repository":"example/service","Branch":"main","Mode":"ci","Propose":true,"Ecosystems":["python","terraform","opentofu","compose","helm","pnpm","yarn","nix","cue","cuenv"],"Merge":{"Enabled":true}}' > "$tmp/auth/target.json"
chmod 644 "$tmp/auth/token" "$tmp/auth/target.json"
docker run --rm --network none --read-only --tmpfs /tmp:rw,size=2g --cap-drop ALL \
  --security-opt no-new-privileges -v "$tmp/auth:/run/upkeep:ro" -e HOME=/tmp \
  -e UPKEEP_PROPOSE=true -e UPKEEP_GITHUB_POLICY=abcdef -e UPKEEP_REPOSITORY=example/service \
  -v "$PWD/test/ecosystems.cjs:/test.cjs:ro" --entrypoint bash "${1:-upkeep:ecosystems}" -ec '
  renovate-config-validator --strict /opt/upkeep/propose.js
  node /test.cjs'
