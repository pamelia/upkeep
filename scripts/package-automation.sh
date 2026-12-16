#!/usr/bin/env bash
# Package the release with immutable defaults without editing the source chart.
set -euo pipefail
worker=${1:?expected a worker digest}
runner=${2:-}
destination=${3:-.}
pin='^[a-z0-9._/-]+@sha256:[a-f0-9]{64}$'
[[ $worker =~ $pin && ( -z $runner || $runner =~ $pin ) ]] || { echo "Invalid image digest" >&2; exit 1; }
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp -R charts/automation "$work/automation"
values="$work/automation/values.yaml"
sed -e "s|^image: \"\"$|image: \"$worker\"|" \
    -e "s|^cuenvRunnerImage: \"\"$|cuenvRunnerImage: \"$runner\"|" "$values" > "$work/values.yaml"
grep -Fxq "image: \"$worker\"" "$work/values.yaml"
grep -Fxq "cuenvRunnerImage: \"$runner\"" "$work/values.yaml"
mv "$work/values.yaml" "$values"
helm package "$work/automation" --destination "$destination"
