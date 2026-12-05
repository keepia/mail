#!/bin/sh
# Real Postfix against the real edge service (keepia-mail edge, built from
# this checkout), synthetic signed replicas only: postmap, unauthenticated
# RCPT and relay checks (keepia/mail#33), and SMTP SASL through the pinned
# Dovecot with the shipped keepia.lua, sender ownership, cross-group 553,
# null sender and authenticated external deferral (keepia/mail#34). The
# Keepia and Postfix images must be verified IDs (tools/check-image-pins
# -verify-built), Dovecot is the digest Compose pins; nothing is pulled.
set -eu
: "${KEEPIA_EDGE_TEST_IMAGE:?set the verified Keepia image ID}"
: "${KEEPIA_POSTFIX_TEST_IMAGE:?set the verified Postfix image ID}"
cd "$(dirname "$0")/.."
KEEPIA_DOVECOT_TEST_IMAGE=$(sed -n 's/^    image: \(dovecot\/dovecot:[^ ]*\)$/\1/p' docker-compose.yml | sort -u)
case "$KEEPIA_DOVECOT_TEST_IMAGE" in
  *'
'*) echo 'expected one pinned Dovecot image' >&2; exit 1 ;;
  dovecot/dovecot:*@sha256:*) ;;
  *) echo 'expected one pinned Dovecot image' >&2; exit 1 ;;
esac
export KEEPIA_EDGE_TEST_IMAGE KEEPIA_POSTFIX_TEST_IMAGE KEEPIA_DOVECOT_TEST_IMAGE
docker image inspect "$KEEPIA_EDGE_TEST_IMAGE" "$KEEPIA_POSTFIX_TEST_IMAGE" "$KEEPIA_DOVECOT_TEST_IMAGE" --format '{{.Architecture}} {{.Id}}'
out=$(mktemp)
trap 'rm -f "$out"' EXIT
GOMAXPROCS=2 go test -count=1 -v -timeout=10m -run '^TestPostfixIntegration$' ./tools/edge-postfix-probe | tee "$out"
# The test ran (no skip for a missing image).
grep -q '^--- PASS: TestPostfixIntegration ' "$out"
