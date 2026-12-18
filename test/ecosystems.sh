#!/usr/bin/env bash
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
printf 'ghs_fixture' > "$tmp/token"
echo '{"Repository":"example/service","Branch":"main","Mode":"ci","Propose":true,"Ecosystems":["python","terraform","opentofu","compose","helm","pnpm","yarn","nix","cue","cuenv"],"Merge":{"Enabled":true}}' > "$tmp/target.json"
docker run --rm --network none --read-only --tmpfs /tmp:rw,size=2g --cap-drop ALL \
  --security-opt no-new-privileges -v "$tmp:/run/upkeep:ro" -e HOME=/tmp \
  -e UPKEEP_PROPOSE=true -e UPKEEP_GITHUB_POLICY=abcdef -e UPKEEP_REPOSITORY=example/service \
  -v "$PWD/test/ecosystems.cjs:/test.cjs:ro" --entrypoint bash "${1:-upkeep:ecosystems}" -ec '
  renovate-config-validator --strict /opt/upkeep/propose.js
  node /test.cjs'
