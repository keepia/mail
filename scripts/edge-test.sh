#!/bin/sh
# The pinned Dovecot with the shipped Lua passdb against the real edge
# service (keepia-mail edge, the verified Keepia image), synthetic signed
# replicas only (keepia/mail#34): the adapter and service matrices, the
# configuration and include hardening, the idle close order regression test,
# the login flood through the production dovecot.conf (#46 B1), the edge
# pair under load with Argon2id hashes, real IMAP connections and LMTP
# latency (TestDovecotWorkload, keepia/mail#35) and the short soak (KEEPIA_EDGE_SOAK rounds, default 5; 0 skips it).
# Both images are used by ID or digest; nothing is pulled.
set -eu
: "${KEEPIA_EDGE_TEST_IMAGE:?set the verified Keepia image ID}"
KEEPIA_EDGE_SOAK=${KEEPIA_EDGE_SOAK:-5}
cd "$(dirname "$0")/.."
KEEPIA_DOVECOT_TEST_IMAGE=$(sed -n 's/^    image: \(dovecot\/dovecot:[^ ]*\)$/\1/p' docker-compose.yml | sort -u)
case "$KEEPIA_DOVECOT_TEST_IMAGE" in
  *'
'*) echo 'expected one pinned Dovecot image' >&2; exit 1 ;;
  dovecot/dovecot:*@sha256:*) ;;
  *) echo 'expected one pinned Dovecot image' >&2; exit 1 ;;
esac
if [ "$KEEPIA_EDGE_SOAK" = 0 ]; then
  unset KEEPIA_EDGE_SOAK
fi
export KEEPIA_EDGE_TEST_IMAGE KEEPIA_DOVECOT_TEST_IMAGE ${KEEPIA_EDGE_SOAK+KEEPIA_EDGE_SOAK}
docker image inspect "$KEEPIA_EDGE_TEST_IMAGE" "$KEEPIA_DOVECOT_TEST_IMAGE" --format '{{.Architecture}} {{.Id}}'
out=$(mktemp)
trap 'rm -f "$out"' EXIT
GOMAXPROCS=2 go test -count=1 -v -timeout=20m -run '^TestDovecot' ./tools/edge-probe | tee "$out"
# Every test ran; none skipped for a missing image.
for name in TestDovecotAdapter TestDovecotAdapterWithoutService TestDovecotService TestDovecotConfiguration TestDovecotIdleCloseOrder TestDovecotLoginFlood TestDovecotWorkload; do
  grep -q "^--- PASS: $name " "$out" || { echo "$name did not pass" >&2; exit 1; }
done
if [ -n "${KEEPIA_EDGE_SOAK+x}" ]; then
  grep -q '^--- PASS: TestDovecotSoak ' "$out" || { echo 'TestDovecotSoak did not pass' >&2; exit 1; }
fi
