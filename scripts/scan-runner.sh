#!/usr/bin/env bash
# Withhold the optional runner on findings (42) or missing coverage (43).
set -euo pipefail
runner=${1:?expected a local runner image}
report=$(mktemp)
trap 'rm -f "$report"' EXIT
trivy image --image-src docker --config '' --ignorefile '' --scanners vuln \
  --severity HIGH,CRITICAL --ignore-unfixed --no-progress --list-all-pkgs --format json --output "$report" "$runner"
version=$(./scripts/cuenv --pinned-version)
result=$(jq -er --arg version "$version" '
  def versioned($name):
    any(.Packages[]?; .Name == $name and (.Version | type == "string" and length > 0));
  if (.Results | type) != "array" or (.Results | length) == 0 then
    error("Missing image scan results")
  elif any(.Results[]; (.Vulnerabilities | length) > 0) then "findings"
  elif any(.Results[];
    (.Target | test("^/?(usr/local/bin|opt/containerbase/bin)/cuenv$")) and
    ((.Type == "gobinary" and any(.Packages[]?; .Name == "stdlib")) or
     (.Type == "rustbinary" and any(.Packages[]?; .Name == "cuenv" and .Version == $version)
                            and versioned("rscue-evaluator") and versioned("zip"))))
  then "covered"
  else "unverified" end' "$report")
if [[ $result == unverified ]]; then
  echo "Missing cuenv binary dependency coverage" >&2
  exit 43
fi
if [[ $result == findings ]]; then
  jq -r '.Results[] | .Target as $target | .Vulnerabilities[]? |
    [$target, .VulnerabilityID, .Severity, .PkgName, .InstalledVersion, .FixedVersion] | @tsv' "$report" >&2
  exit 42
fi
