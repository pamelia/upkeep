#!/usr/bin/env bash
# Exit 42 only for findings. An error or missing embedded Go scan fails the build.
set -euo pipefail
runner=${1:?expected a local runner image}
report=$(mktemp)
trap 'rm -f "$report"' EXIT
trivy image --image-src docker --config '' --ignorefile '' --scanners vuln \
  --severity HIGH,CRITICAL --ignore-unfixed --no-progress --format json --output "$report" "$runner"
count=$(jq -er '
  if any(.Results[]; .Type == "gobinary" and (.Target | endswith("/cuenv")))
  then [.Results[].Vulnerabilities[]?] | length
  else error("Missing cuenv Go binary scan") end' "$report")
if ((count > 0)); then
  jq -r '.Results[] | .Target as $target | .Vulnerabilities[]? |
    [$target, .VulnerabilityID, .Severity, .PkgName, .InstalledVersion, .FixedVersion] | @tsv' "$report" >&2
  exit 42
fi
