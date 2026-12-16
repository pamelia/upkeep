#!/usr/bin/env bash
set -euo pipefail
./discover.sh . | jq -e --arg sha "$(git rev-parse HEAD)" '
  .revision == $sha and
  any(.managers.gomod[].deps[]; .depName == "go") and
  any(.managers["github-actions"][].deps[]; .depName == "actions/checkout")'
