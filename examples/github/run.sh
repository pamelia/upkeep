#!/usr/bin/env bash
# One isolated pass. Schedule this from cron or GitHub Actions.
set -euo pipefail
cd "$(dirname "$0")"
umask 077
JOB_DIR=$(mktemp -d)
JOB_USER="$(id -u):$(id -g)"
export JOB_DIR JOB_USER
trap 'rm -rf "$JOB_DIR"' EXIT
docker compose run --rm -T --no-deps prepare
docker compose run --rm -T --no-deps worker
