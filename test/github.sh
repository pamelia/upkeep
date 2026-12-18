#!/usr/bin/env bash
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
image="example.org/upkeep@sha256:$(printf '%064d' 1)"
helm template demo charts/automation -f examples/github/targets.yaml \
  --set "enabled=true,image=$image" > "$tmp/jobs.yaml"
test "$(grep -c '^kind:' "$tmp/jobs.yaml")" -eq 2
grep -q '^kind: CronJob$' "$tmp/jobs.yaml"
grep -q 'automountServiceAccountToken: false' "$tmp/jobs.yaml"
grep -q 'args: \["github", "worker"\]' "$tmp/jobs.yaml"
kubeconform -strict -summary -kubernetes-version 1.36.0 "$tmp/jobs.yaml"
for flags in 'targets[0].mode=typo' 'targets[0].merge.enabled=true' 'enableMerges=true' 'continuous=true'; do
  if helm template demo charts/automation -f examples/github/targets.yaml --set "enabled=true,image=$image,$flags" >/dev/null 2>&1; then
    echo "accepted unsafe settings $flags" >&2
    exit 1
  fi
done
mkdir "$tmp/auth"
printf 'ghs_localfixture' > "$tmp/auth/token"
run=(docker run --rm --network none --read-only --tmpfs "/tmp:rw,size=1g" --cap-drop ALL
  --security-opt no-new-privileges -v "$tmp/auth:/run/upkeep:ro" -e HOME=/tmp
  -e UPKEEP_PROPOSE=true -e UPKEEP_GITHUB_POLICY=abcdef -e UPKEEP_REPOSITORY=example/service)
echo '{"Repository":"example/service","Branch":"main","Mode":"ci","Propose":true,"Ecosystems":["npm"],"Merge":{"Enabled":true}}' > "$tmp/auth/target.json"
"${run[@]}" -v "$PWD/test/proposal.cjs:/test.cjs:ro" -e FIXTURE=github --entrypoint node upkeep:check /test.cjs
docker build -f Dockerfile.github -t upkeep:github .
echo '{"Repository":"example/service","Branch":"main","Mode":"ci","Propose":true,"Ecosystems":["cargo","bun","dockerfile","github-actions"],"BunNix":true,"Merge":{"Enabled":true}}' > "$tmp/auth/target.json"
"${run[@]}" --entrypoint renovate-config-validator upkeep:github --strict /opt/upkeep/propose.js
"${run[@]}" -v "$PWD/test/github.cjs:/test.cjs:ro" --entrypoint node upkeep:github /test.cjs

echo '{"Repository":"example/service","Branch":"main","Mode":"ci","Propose":true,"Ecosystems":["bun"],"BunNix":true,"Merge":{"Enabled":true}}' > "$tmp/auth/target.json"
# The worker deliberately drops inherited config overrides. Redirect only
# the test container's config file to the loopback GitHub and npm servers.
echo "module.exports = require('/tmp/config.js')" > "$tmp/fixture.js"
"${run[@]}" -v "$PWD/test/proposal.cjs:/test.cjs:ro" -e FIXTURE=bun \
  -v "$PWD/renovate/propose.js:/opt/upkeep/fixture-base.js:ro" \
  -v "$tmp/fixture.js:/opt/upkeep/propose.js:ro" --entrypoint node upkeep:github /test.cjs

# Explicit GitOps mode must leave the deployed manifests byte-for-byte unchanged.
cat > "$tmp/gitops.yaml" <<'YAML'
enabled: true
continuous: true
journalClaim: journal
targets:
  - {repository: example/service, branch: main, namespace: gitops, source: service}
YAML
helm template demo charts/automation -f "$tmp/gitops.yaml" --set-string "image=$image" > "$tmp/implicit"
helm template demo charts/automation -f "$tmp/gitops.yaml" --set-string "image=$image,targets[0].mode=gitops" > "$tmp/explicit"
cmp "$tmp/implicit" "$tmp/explicit"

"${run[@]}" -v "$PWD/test/batches.cjs:/test.cjs:ro" --entrypoint node upkeep:check /test.cjs
# The fixture seeds the private directory after it knows the generated base SHA.
for fixture in split cooldown expedite; do
  docker run --rm --network none --read-only --tmpfs /tmp:rw,size=1g --tmpfs /run/upkeep:rw,mode=1777 \
  --cap-drop ALL --security-opt no-new-privileges -e HOME=/tmp -e UPKEEP_PROPOSE=true \
  -e UPKEEP_GITHUB_POLICY=abcdef -e UPKEEP_REPOSITORY=example/service \
  -v "$PWD/test/proposal.cjs:/test.cjs:ro" -e FIXTURE="$fixture" --entrypoint node upkeep:check /test.cjs
done
"${run[@]}" -v "$PWD/test/security.cjs:/test.cjs:ro" --entrypoint node upkeep:check /test.cjs
