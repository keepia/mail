#!/bin/bash
# Native part-1 resource fixture. Called by full Compose after verified images
# and its isolated control network exist. Every benchmark owns/drops its DB.
set -euo pipefail
: "${PUBLICATION_IMAGE:?verified Keepia image ID required}"
: "${PUBLICATION_NETWORK:?existing control-private network required}"
: "${PUBLICATION_PROJECT:?fixture namespace required}"
: "${TEST_DATABASE_URL:?synthetic test database URL required}"
: "${CONTROL_GOMEMLIMIT:?actual Compose control Go memory limit required}"

publication_tmp=$(mktemp -d)
publication_name="${PUBLICATION_PROJECT}-publication-resource"
cleanup_publication() {
 docker rm -f "$publication_name" >/dev/null 2>&1 || true
 if [ -f "$publication_tmp/publication-test" ]; then
  unlink "$publication_tmp/publication-test"
 fi
 rmdir "$publication_tmp"
}
trap cleanup_publication EXIT
chmod 755 "$publication_tmp"
CGO_ENABLED=0 GOOS=linux go test -c -trimpath -o "$publication_tmp/publication-test" ./internal/desiredstate
echo "publication probe architecture: host=$(uname -m) go=$(go env GOARCH)"
for benchmark in '^BenchmarkPublicationMaximum$/^edges-1$' '^BenchmarkPublicationMaximum$/^edges-64$' '^BenchmarkPublicationOverlap$/^edges-64$'; do
 timeout 240 docker run --name "$publication_name" --pull never \
  --network "$PUBLICATION_NETWORK" --cap-drop ALL \
  --security-opt no-new-privileges:true --user 65532:65532 --read-only \
  --memory 256m --memory-swap 256m --cpus 2 --pids-limit 128 \
  --tmpfs /tmp:rw,noexec,nosuid,size=64m,mode=1777 \
  --env TEST_DATABASE_URL --env CI=true --env GOMAXPROCS=2 --env GOMEMLIMIT="$CONTROL_GOMEMLIMIT" \
  --env KEEPIA_PUBLICATION_RESOURCE_NATIVE=1 \
  --entrypoint /publication-test \
  -v "$publication_tmp/publication-test:/publication-test:ro" \
  "$PUBLICATION_IMAGE" -test.run '^$' \
  -test.bench "$benchmark" \
  -test.benchtime=1x -test.count=1 -test.timeout=180s -test.v
 state=$(docker inspect -f '{{.State.ExitCode}} {{.State.OOMKilled}} {{.RestartCount}}' "$publication_name")
 if [ "$state" != '0 false 0' ]; then
  echo "FAIL publication resource: exit/oom/restarts [$state]" >&2
  exit 1
 fi
 docker rm "$publication_name" >/dev/null
done
echo 'ok publication resource: one/64-edge candidates and bounded64-edge reader/hash/export/operator overlap passed under control256MiB/2CPU/pids128'
