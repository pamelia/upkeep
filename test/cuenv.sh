#!/usr/bin/env bash
# Exercise the real socket boundary without any network or cluster access.
set -euo pipefail
image=${1:-upkeep:check}
runner_image=${2:-upkeep-runner:check}
./scripts/build-runner.sh "$image" "$runner_image"
auth=$(mktemp -d)
chmod 755 "$auth"
printf 'ghs_localfixture' > "$auth/token"
volume=$(docker volume create)
runner=''
cleanup() {
  if [[ -n "$runner" ]]; then docker rm -f "$runner" >/dev/null; fi
  rm -rf "$auth"
  docker volume rm "$volume" >/dev/null
}
trap cleanup EXIT
flags=(--read-only --network none --tmpfs "/tmp:rw,size=1g" --cap-drop ALL --security-opt no-new-privileges)
docker run --rm "${flags[@]}" -v "$volume:/run/cuenv" --user 0:0 --entrypoint chmod "$image" 1777 /run/cuenv
runner=$(docker run -d "${flags[@]}" -e UPKEEP_REPOSITORY=example/service -v "$volume:/run/cuenv" "$runner_image")
for attempt in {1..20}; do
  if docker exec "$runner" test -S /run/cuenv/preflight.sock; then break; fi
  if [[ "$attempt" == 20 ]]; then echo "runner did not start" >&2; exit 1; fi
  sleep 0.2
done
docker run --rm "${flags[@]}" -e HOME=/tmp -e UPKEEP_CUENV_PREFLIGHT=true -e UPKEEP_REPOSITORY=example/service \
  -v "$volume:/run/cuenv:ro" -v "$PWD/test/cuenv.cjs:/test.cjs:ro" --tmpfs /decisions:rw,mode=1777 \
  --entrypoint node "$image" /test.cjs
# Only fixed metadata may cross the log boundary, even for broken snapshots.
docker logs "$runner" 2>&1 | jq -se '
  all(.[]; .component == "cuenv" and .repository == "example/service" and
    .level == "INFO" and (.time | test("^[0-9T:Z.-]+$"))) and
  (first | .msg == "started" and (keys == ["component","level","msg","repository","time"])) and
  all(.[1:][]; .msg == "preflight completed" and
    (keys == ["component","durationMs","level","msg","repository","status","time"]) and
    (.durationMs | type == "number" and . >= 0)) and
  ([.[1:][].status] | unique == ["failed","ready","retry","skip"])'

for fixture in cuenv-pass cuenv-fail cuenv-preview cuenv-unavailable; do
  propose=true
  if [[ "$fixture" == cuenv-preview ]]; then propose=false; fi
  if [[ "$fixture" == cuenv-unavailable ]]; then
    docker rm -f "$runner" >/dev/null
    runner=''
  fi
  docker run --rm "${flags[@]}" -e HOME=/tmp -e UPKEEP_CUENV_PREFLIGHT=true -e UPKEEP_REPOSITORY=example/service \
    -e FIXTURE="$fixture" -e UPKEEP_PROPOSE="$propose" --tmpfs /decisions:rw,mode=1777 \
    -v "$volume:/run/cuenv:ro" -v "$auth:/run/upkeep:ro" -v "$PWD/test/proposal.cjs:/test.cjs:ro" \
    --entrypoint node "$image" /test.cjs
done
