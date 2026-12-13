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
