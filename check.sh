#!/usr/bin/env bash
# Exercise the same read-only filesystem and user as the scheduled job.
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -m 755 "$tmp/work" "$tmp/work/source"
printf '%040d' 1 > "$tmp/work/revision"
printf 'module example.org/service\n\ngo 1.24.0\n' > "$tmp/work/source/go.mod"
docker run --rm --read-only --tmpfs /tmp:rw,size=1g --user 12021:12021 \
  --cap-drop ALL --security-opt no-new-privileges -v "$tmp/work:/work:ro" \
  upkeep:check scan /work | jq -se '
  any(.[]; .manager == "gomod" and .depName == "go" and .updates[0].newValue != null)
  and (last | .available == 1 and .checked == 1 and .incomplete == 0)'

image="registry.example.org/image@sha256:$(printf '%064d' 1)"
helm template demo charts/upkeep -n discovery --set "image=$image" --set 'sources={alpha,beta}' > "$tmp/render.yaml"
test "$(grep -c '^kind: CronJob$' "$tmp/render.yaml")" -eq 2
kubeconform -strict -summary -kubernetes-version 1.36.0 "$tmp/render.yaml"
if helm template demo charts/upkeep --set image=example:latest --set 'sources={alpha}' >/dev/null 2>&1; then
  echo 'accepted an unpinned image' >&2
  exit 1
fi

# Exercise the exact command Renovate uses, with an offline PyPI response.
docker run --rm --read-only --network none --tmpfs /tmp:rw,size=16m --cap-drop ALL \
  --security-opt no-new-privileges -v "$PWD/test/hashin.cjs:/hashin.cjs:ro" \
  --entrypoint node upkeep:check /hashin.cjs

# No App required. Exercise the same mounted config and token path as a job.
mkdir -m 755 "$tmp/auth"
printf 'dummy' > "$tmp/auth/token"
docker run --rm --read-only --network none --tmpfs /tmp:rw,size=1g --cap-drop ALL \
  --security-opt no-new-privileges -v "$tmp/auth:/run/upkeep:ro" \
  -e HOME=/tmp -e UPKEEP_REPOSITORY=example/service --entrypoint bash upkeep:check -ec '
  # A cold jq must not create cache state or emit startup logs into JSON.
  test "$(echo 42 | jq -c .)" = 42
  test ! -e /tmp/containerbase
  renovate-config-validator --strict /opt/upkeep/propose.js
  for mode in per-manifest all; do
    UPKEEP_CONTINUOUS=true UPKEEP_BATCH_MODE=$mode renovate-config-validator --strict /opt/upkeep/propose.js
  done
  node -e "const c=require(\"/opt/upkeep/propose.js\");if(c.automerge||c.dryRun!==\"full\"||c.allowScripts||c.requireConfig!==\"ignored\")process.exit(1)"
  UPKEEP_PROPOSE=true node -e "const c=require(\"/opt/upkeep/propose.js\");if(c.automerge||c.dryRun!==null||c.repositories[0]!==\"example/service\")process.exit(1)"'

docker run --rm --read-only --network none --tmpfs /tmp:rw,size=1g --cap-drop ALL \
  --security-opt no-new-privileges -v "$tmp/auth:/run/upkeep:ro" -v "$PWD/test/groups.mjs:/groups.mjs:ro" \
  -e HOME=/tmp -e UPKEEP_REPOSITORY=example/service --entrypoint node upkeep:check /groups.mjs

test -z "$(helm template demo charts/automation)"
cat > "$tmp/config.yaml" <<'VALUES'
enabled: true
journalClaim: journal
targets:
  - {repository: example/app, ciDriven: true, branch: main, namespace: gitops, source: app}
  - {repository: example/platform, branch: main, namespace: gitops, source: platform}
VALUES
helm template demo charts/automation -n updates -f "$tmp/config.yaml" --set-string "image=$image" > "$tmp/jobs.yaml"
test "$(grep -c '^kind: CronJob$' "$tmp/jobs.yaml")" -eq 3
test "$(grep -Fc 'name: UPKEEP_BATCH_MODE, value: "individual"' "$tmp/jobs.yaml")" -eq 2
for flags in 'batchMode=typo' 'targets[0].batchMode=typo'; do
  if helm template demo charts/automation -f "$tmp/config.yaml" --set-string "image=$image" --set "$flags" >/dev/null 2>&1; then
    echo "accepted invalid batching $flags" >&2
    exit 1
  fi
done
for continuous in true false; do
  helm template demo charts/automation -f "$tmp/config.yaml" --set-string "image=$image" \
    --set "continuous=$continuous,batchMode=per-manifest,targets[0].batchMode=all" > "$tmp/batches.yaml"
  test "$(grep -Fc 'name: UPKEEP_BATCH_MODE, value: "all"' "$tmp/batches.yaml")" -eq 1
  test "$(grep -Fc 'name: UPKEEP_BATCH_MODE, value: "per-manifest"' "$tmp/batches.yaml")" -eq 1
  if grep -q '"batchMode"' "$tmp/batches.yaml"; then exit 1; fi
done
grep -q '"enableMerges":false' "$tmp/jobs.yaml"
grep -q '"enableRecovery":false' "$tmp/jobs.yaml"
grep -q '"ciDriven":true' "$tmp/jobs.yaml"
test "$(grep -Fc 'args: ["preview"]' "$tmp/jobs.yaml")" -eq 2
test "$(grep -Fc 'name: UPKEEP_PROPOSE, value: "false"' "$tmp/jobs.yaml")" -eq 2
if grep -q 'UPKEEP_NOTIFY_URL' "$tmp/jobs.yaml"; then exit 1; fi
helm template demo charts/automation -n updates -f "$tmp/config.yaml" --set-string "image=$image" \
  --set notificationSecret=notice --set propose=true > "$tmp/write.yaml"
test "$(grep -Fc 'command: ["renovate"]' "$tmp/write.yaml")" -eq 2
test "$(grep -Fc 'name: UPKEEP_NOTIFY_URL' "$tmp/write.yaml")" -eq 1
kubeconform -strict -summary -kubernetes-version 1.36.0 "$tmp/write.yaml"
kubeconform -strict -summary -kubernetes-version 1.36.0 "$tmp/jobs.yaml"
if helm template demo charts/automation -f "$tmp/config.yaml" --set-string "image=$image" --set enableMerges=true >/dev/null 2>&1; then
  echo 'accepted merge mode without probes' >&2
  exit 1
fi

helm template demo charts/automation -n updates -f "$tmp/config.yaml" --set-string "image=$image" \
  --set proposalsOnly=true,propose=true,repairMode=preview > "$tmp/repair.yaml"
test "$(grep -c '^kind:' "$tmp/repair.yaml")" -eq 2
test "$(grep -Fc 'command: ["/usr/local/bin/upkeep", "propose"]' "$tmp/repair.yaml")" -eq 2
kubeconform -strict -summary -kubernetes-version 1.36.0 "$tmp/repair.yaml"
if helm template demo charts/automation -f "$tmp/config.yaml" --set-string "image=$image" \
  --set propose=false,repairMode=propose >/dev/null 2>&1; then
  echo 'accepted repairs without proposal permission' >&2
  exit 1
fi

cat > "$tmp/delivery.yaml" <<'VALUES'
enabled: true
propose: true
repairMode: propose
journalClaim: journal
enableMerges: true
targets:
  - repository: example/app
    ciDriven: true
    branch: main
    namespace: gitops
    source: app
    cronJobs:
      - {manifest: k8s/lifecycle.yaml, namespace: db, name: backup, container: lifecycle, image: amazon/aws-cli}
    deliveries:
      - directory: web
        image: registry.example.org/app
        workflow: build.yaml
        manifests: [deploy/app.yaml]
        namespace: app
        deployments: {web: app}
        automation: releases
        policy: web
VALUES
helm template demo charts/automation -n updates -f "$tmp/delivery.yaml" --set-string "image=$image" > "$tmp/delivery-out.yaml"
grep -Fq 'resourceNames: ["web"]' "$tmp/delivery-out.yaml"
grep -Fq 'resourceNames: ["releases"]' "$tmp/delivery-out.yaml"
grep -Fq 'resourceNames: ["backup"]' "$tmp/delivery-out.yaml"
grep -Fq 'resources: ["cronjobs"]' "$tmp/delivery-out.yaml"
if grep -q '^kind: ClusterRole' "$tmp/delivery-out.yaml"; then exit 1; fi
kubeconform -strict -summary -kubernetes-version 1.36.0 "$tmp/delivery-out.yaml"
if helm template demo charts/automation -f "$tmp/delivery.yaml" --set-string "image=$image" --set enableRecovery=true >/dev/null 2>&1; then
  echo 'accepted rollback for image delivery' >&2
  exit 1
fi

# A successful registry lookup alone does not exercise Go artifact updates.
docker run --rm --read-only --tmpfs /tmp:rw,size=1g --user 12021:12021 \
  --cap-drop ALL --security-opt no-new-privileges -e HOME=/tmp -e GOPROXY=https://proxy.golang.org \
  --entrypoint bash upkeep:check -ec '
  mkdir /tmp/module && cd /tmp/module
  go mod init example.org/service
  go mod edit -require=go.yaml.in/yaml/v3@v3.0.6
  echo "package service" > service.go
  echo "import _ \"go.yaml.in/yaml/v3\"" >> service.go
  go mod tidy
  grep -q "^go.yaml.in/yaml/v3 v3.0.6 h1:" go.sum
  go mod verify'

# Use an isolated registry, HTTP Git transport and GitHub API with no egress.
printf 'ghs_localfixture' > "$tmp/auth/token"
for fixture in dry-run npm python go go-held blocked fresh-blocked refresh per-manifest all batch-preview; do
  propose=true
  if [[ "$fixture" == dry-run || "$fixture" == batch-preview ]]; then propose=false; fi
  docker run --rm --read-only --network none --tmpfs /tmp:rw,size=1g --tmpfs /decisions:rw,mode=1777 --cap-drop ALL \
    --security-opt no-new-privileges -v "$tmp/auth:/run/upkeep:ro" \
    -v "$PWD/test/hashin.cjs:/hashin.cjs:ro" -v "$PWD/test/proposal.cjs:/test.cjs:ro" -e HOME=/tmp -e FIXTURE="$fixture" -e UPKEEP_PROPOSE="$propose" \
    -e UPKEEP_REPOSITORY=example/service --entrypoint node upkeep:check /test.cjs
done

docker run --rm --read-only --network none --tmpfs /tmp:rw,size=1g --cap-drop ALL \
  --security-opt no-new-privileges -v "$PWD/test/decisions.cjs:/test.cjs:ro" \
  --entrypoint node upkeep:check /test.cjs
docker run --rm --read-only --network none --cap-drop ALL \
  --security-opt no-new-privileges -v "$PWD/test/queue.cjs:/test.cjs:ro" \
  --entrypoint node upkeep:check /test.cjs
docker run --rm --read-only --network none --tmpfs /tmp:rw,size=1g --cap-drop ALL \
  --security-opt no-new-privileges -v "$PWD/test/preflight.cjs:/test.cjs:ro" \
  --entrypoint node upkeep:check /test.cjs
bash test/cuenv.sh
for flags in 'queueMode=apply' 'continuous=true,queueMode=bad' 'continuous=true,queueMode=apply,propose=false' \
  'continuous=true,queueMode=apply,targets[0].observeOnly=true'; do
  if helm template demo charts/automation -f "$tmp/delivery.yaml" --set-string "image=$image" --set "$flags" >/dev/null 2>&1; then
    echo "accepted unsafe queue configuration $flags" >&2
    exit 1
  fi
done
helm template demo charts/automation -f "$tmp/delivery.yaml" --set-string "image=$image" \
  --set continuous=true,queueMode=apply,independentQueues=true > "$tmp/queues.yaml"
grep -q 'name: UPKEEP_CRONJOB_MANIFESTS, value: .*k8s/lifecycle.yaml' "$tmp/queues.yaml"
grep -q '"independentQueues":true' "$tmp/queues.yaml"
grep -q 'name: UPKEEP_QUEUE, value: "apply"' "$tmp/queues.yaml"
kubeconform -strict -summary -kubernetes-version 1.36.0 "$tmp/queues.yaml"
# Keep the platform worker and scheduler slot without granting it observer access.
cat >> "$tmp/delivery.yaml" <<'VALUES'
  - {repository: example/platform, branch: main, namespace: platform, source: infra, proposalsOnly: true}
VALUES
mixed_queue() {
  helm template demo charts/automation -f "$tmp/delivery.yaml" --set-string "image=$image" \
    --set continuous=true,queueMode=apply,independentQueues=true "$@"
}
mixed_queue > "$tmp/mixed.yaml"
grep -q '"proposalsOnly":true' "$tmp/mixed.yaml"
grep -q 'name: UPKEEP_REPOSITORY, value: "example/platform"' "$tmp/mixed.yaml"
grep -Fq 'resourceNames: ["web"]' "$tmp/mixed.yaml"
test "$(grep -Fc 'args: ["worker"]' "$tmp/mixed.yaml")" -eq 2
if grep -Eq '^kind: ClusterRole|namespace: "platform"' "$tmp/mixed.yaml"; then
  echo 'proposal-only target granted observer access' >&2
  exit 1
fi
kubeconform -strict -summary -kubernetes-version 1.36.0 "$tmp/mixed.yaml"
for flags in 'independentQueues=false' 'targets[0].proposalsOnly=true' 'targets[1].proposalsOnly=false' \
    'targets[1].proposalsOnly=typo' 'targets[1].ciDriven=true' 'targets[1].probes[0].url=https://example.org' \
    'targets[1].repository=Example/App'; do
  if mixed_queue --set "$flags" >/dev/null 2>&1; then
    echo "accepted invalid proposal-only configuration $flags" >&2
    exit 1
  fi
done
helm template demo charts/automation -n updates -f "$tmp/config.yaml" --set-string "image=$image" \
  --set continuous=true > "$tmp/run.yaml"
test "$(grep -c '^kind: Deployment$' "$tmp/run.yaml")" -eq 1
if grep -q '^kind: CronJob$' "$tmp/run.yaml"; then exit 1; fi
test "$(grep -Fc 'args: ["worker"]' "$tmp/run.yaml")" -eq 2
test "$(grep -Fc 'mountPath: /run/app' "$tmp/run.yaml")" -eq 1
test "$(grep -Fc 'mountPath: /var/run/secrets/kubernetes.io/serviceaccount' "$tmp/run.yaml")" -eq 1
kubeconform -strict -summary -kubernetes-version 1.36.0 "$tmp/run.yaml"

runner="registry.example.org/runner@sha256:$(printf '%064d' 2)"
for flags in "targets[0].cuenvRunnerImage=$runner" 'continuous=true,targets[0].cuenvRunnerImage=latest'; do
  if helm template demo charts/automation -f "$tmp/config.yaml" --set-string "image=$image" --set "$flags" >/dev/null 2>&1; then
    echo "accepted invalid cuenv runner configuration" >&2
    exit 1
  fi
done
helm template demo charts/automation -f "$tmp/config.yaml" --set continuous=true \
  --set-string "image=$image,targets[0].cuenvRunnerImage=$runner" > "$tmp/cuenv.yaml"
kubeconform -strict -summary -kubernetes-version 1.36.0 "$tmp/cuenv.yaml"
test "$(grep -Fc 'name: UPKEEP_CUENV_PREFLIGHT' "$tmp/cuenv.yaml")" -eq 1
test "$(grep -Fc "$runner" "$tmp/cuenv.yaml")" -eq 1
test "$(grep -Fc 'mountPath: /run/upkeep' "$tmp/cuenv.yaml")" -eq 2
test "$(grep -Fc 'mountPath: /decisions' "$tmp/cuenv.yaml")" -eq 2
test "$(grep -Fc 'mountPath: /run/cuenv' "$tmp/cuenv.yaml")" -eq 2

# Only an actual, clean cuenv scan may make the runner available.
mkdir "$tmp/mock"
cat > "$tmp/mock/trivy" <<'TRIVY'
#!/usr/bin/env bash
set -eu
while [[ $1 != --output ]]; do shift; done
printf '%s\n' "$REPORT" > "$2"
TRIVY
chmod +x "$tmp/mock/trivy"
check_scan() {
  local rc=0
  REPORT="$1" PATH="$tmp/mock:$PATH" ./scripts/scan-runner.sh "$runner" 2>"$tmp/scan.err" || rc=$?
  test "$rc" -eq "$2"
}
binary='"Type":"gobinary","Target":"usr/local/bin/cuenv","Packages":[{"Name":"stdlib"}]'
rust='"Type":"rustbinary","Target":"opt/containerbase/bin/cuenv"'
root=$(jq -nc --arg v "$(./scripts/cuenv --pinned-version)" '{Name:"cuenv",Version:$v}')
evaluator='{"Name":"rscue-evaluator","Version":"0.18.0"}'
zip='{"Name":"zip","Version":"9.8.2"}'
packages="\"Packages\":[$root,$evaluator,$zip]"
check_scan "{\"Results\":[{$binary}]}" 0
check_scan "{\"Results\":[{$rust,$packages}]}" 0
check_scan "{\"Results\":[{$binary},{\"Vulnerabilities\":[{\"Severity\":\"HIGH\"}]}]}" 42
check_scan "{\"Results\":[{$rust,$packages,\"Vulnerabilities\":[{\"Severity\":\"CRITICAL\"}]}]}" 42
check_scan "{\"Results\":[{$rust,\"Packages\":[$evaluator,$zip]}]}" 43
check_scan "{\"Results\":[{$rust,\"Packages\":[{\"Name\":\"cuenv\",\"Version\":\"0.0.0\"},$evaluator,$zip]}]}" 43
check_scan "{\"Results\":[{$rust,\"Packages\":[$root,$evaluator]}]}" 43
check_scan "{\"Results\":[{$rust,\"Packages\":[$root,$zip]}]}" 43
check_scan "{\"Results\":[{$rust,\"Packages\":[$root,$evaluator,{\"Name\":\"zip\"}]}]}" 43
check_scan "{\"Results\":[{$rust}]}" 43
check_scan "{\"Results\":[{$rust,\"Packages\":[{\"Name\":\"zip\"}]}]}" 43
check_scan '{"Results":[{"Type":"gobinary","Target":"usr/local/bin/cuenv"}]}' 43
check_scan '{"Results":[{"Type":"gobinary","Target":"usr/local/bin/upkeep","Packages":[{"Name":"stdlib"}]}]}' 43
grep -q 'Missing cuenv binary dependency coverage' "$tmp/scan.err"
check_scan '{"Results":[]}' 5
check_scan '{}' 5

# The release package pins both images. A global switch should be sufficient
# without exposing either the images or the opt-in flags to the coordinator.
./scripts/package-automation.sh "$image" "$runner" "$tmp"
packages=("$tmp"/upkeep-automation-*.tgz)
chart=${packages[0]}
render_runner() {
  helm template demo "$chart" -f "$tmp/config.yaml" --set continuous=true "$@"
}
render_runner > "$tmp/disabled.yaml"
if grep -q 'UPKEEP_CUENV_PREFLIGHT' "$tmp/disabled.yaml"; then exit 1; fi
render_runner --set cuenvPreflight=true > "$tmp/all-runners.yaml"
test "$(grep -Fc "image: \"$image\"" "$tmp/all-runners.yaml")" -eq 3
test "$(grep -Fc "image: \"$runner\"" "$tmp/all-runners.yaml")" -eq 2
test "$(grep -Fc 'name: UPKEEP_CUENV_PREFLIGHT' "$tmp/all-runners.yaml")" -eq 2
kubeconform -strict -summary -kubernetes-version 1.36.0 "$tmp/all-runners.yaml"
render_runner --set 'cuenvPreflight=true,targets[0].cuenvPreflight=false' > "$tmp/optout.yaml"
render_runner --set 'targets[1].cuenvPreflight=true' > "$tmp/optin.yaml"
for manifest in "$tmp/optout.yaml" "$tmp/optin.yaml"; do
  test "$(grep -Fc "image: \"$runner\"" "$manifest")" -eq 1
  grep -Eq '^ +- name: cuenv-1$' "$manifest"
  if grep -Eq '^ +- name: cuenv-0$' "$manifest"; then exit 1; fi
done
custom="registry.example.org/custom@sha256:$(printf '%064d' 3)"
render_runner --set cuenvPreflight=true --set-string "targets[0].cuenvRunnerImage=$custom" > "$tmp/custom.yaml"
test "$(grep -Fc "image: \"$custom\"" "$tmp/custom.yaml")" -eq 1
test "$(grep -Fc "image: \"$runner\"" "$tmp/custom.yaml")" -eq 1
if grep -Eq '"cuenv(Preflight|RunnerImage)"' "$tmp/custom.yaml"; then exit 1; fi
for flags in 'cuenvPreflight=false' 'targets[0].cuenvPreflight=false' 'cuenvRunnerImage=latest'; do
  if render_runner --set-string "$flags" >/dev/null 2>&1; then
    echo "accepted invalid cuenv setting $flags" >&2
    exit 1
  fi
done
# A release without a clean runner still works with preflight off.
./scripts/package-automation.sh "$image" "" "$tmp"
render_runner > /dev/null
if render_runner --set cuenvPreflight=true >/dev/null 2>&1; then
  echo "accepted preflight with no available runner" >&2
  exit 1
fi
render_runner --set cuenvPreflight=true --set-string "cuenvRunnerImage=$custom" > "$tmp/global-custom.yaml"
test "$(grep -Fc "image: \"$custom\"" "$tmp/global-custom.yaml")" -eq 2

# Exercise coordinator startup and a quiet reconcile with an ephemeral App
# identity. Keep the scan window in the future so no dispatch is needed.
docker run --rm --read-only --network none --tmpfs /tmp:rw,mode=1777 \
  --tmpfs /state:rw,mode=1777 --tmpfs /settings:rw,mode=1777 --tmpfs /run/app:rw,mode=1777 \
  --cap-drop ALL --security-opt no-new-privileges -e UPKEEP_RECONCILE_HOOK=/tmp/hook \
  --entrypoint bash upkeep:check -ec '
  echo 1 > /run/app/app-id
  echo fixture > /run/app/slug
  openssl genrsa -traditional -out /run/app/private-key.pem 2048
  echo "{\"targets\":[{\"repository\":\"example/service\"}]}" > /settings/config.json
  echo "exit 0" > /tmp/hook
  export UPKEEP_SCAN_MINUTE=$(( (10#$(date -u +%M) + 10) % 60 ))
  upkeep run &
  pid=$!
  for _ in {1..50}; do
    if upkeep ready 2>/dev/null; then break; fi
    sleep 0.1
  done
  upkeep ready
  kill -TERM "$pid"
  wait "$pid"' | jq -se '
  all(.[]; .component == "coordinator") and
  (first | .msg == "started" and .targets == 1) and
  any(.[]; .msg == "reconcile completed" and .status == "success" and .durationMs >= 0)'

# Simulate a worker restart in the same slot. The scheduler publishes
# timestamps atomically as decimal bytes without a trailing newline.
docker run --rm --read-only --network none --tmpfs /tmp:rw,size=1g \
  --tmpfs /run/upkeep:rw,mode=1777 --tmpfs /decisions:rw,mode=1777 \
  --cap-drop ALL --security-opt no-new-privileges -e UPKEEP_PROPOSAL_HOOK=/tmp/hook \
  -e UPKEEP_REPOSITORY=example/service \
  --entrypoint bash upkeep:check -ec '
  if upkeep ready 2>/dev/null; then exit 1; fi
  printf %s "$(date +%s)" > /tmp/reconciled
  upkeep ready
  echo "echo scan >> /tmp/result" > /tmp/hook
  printf %s "$(date +%s)" > /run/upkeep/slot
  for n in 1 2; do
    upkeep worker &
    pid=$!
    sleep 2
    kill -TERM "$pid"
    wait "$pid"
  done
  test "$(cat /tmp/result)" = scan' | jq -se '
  all(.[]; .component == "worker" and .repository == "example/service") and
  ([.[].msg] == ["started","scan started","scan completed","started","scan skipped"]) and
  (.[1].slot != null and .[1].slot == .[2].slot and .[2].slot == .[4].slot) and
  .[2].status == "success" and .[2].durationMs >= 0 and .[4].reason == "already_claimed"'

# A token refresh between scan slots only wakes queue maintenance.
docker run --rm --read-only --network none --tmpfs /tmp:rw,size=1g \
  --tmpfs /run/upkeep:rw,mode=1777 --tmpfs /decisions:rw,mode=1777 \
  --cap-drop ALL --security-opt no-new-privileges -e UPKEEP_PROPOSAL_HOOK=/tmp/scan \
  -e UPKEEP_QUEUE=preview -e UPKEEP_QUEUE_HOOK=/tmp/maintain \
  --entrypoint bash upkeep:check -ec '
  echo "echo scan >> /tmp/result" > /tmp/scan
  echo "echo queue >> /tmp/result" > /tmp/maintain
  echo example > /run/upkeep/token
  upkeep worker &
  pid=$!
  sleep 2
  kill -TERM "$pid"
  wait "$pid"
  test "$(head -1 /tmp/result)" = queue
  if grep -q scan /tmp/result; then exit 1; fi
  echo "Maintenance ran between scan slots"'

./test/github.sh

docker build -f Dockerfile.ecosystems -t upkeep:ecosystems .
./test/ecosystems.sh
