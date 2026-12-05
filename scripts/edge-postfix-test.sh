#!/bin/sh
# Real Postfix against the real edge service (keepia-mail edge, built from
# this checkout), synthetic signed replicas only: postmap and
# unauthenticated RCPT and relay checks (keepia/mail#33). Both images must be
# verified IDs (tools/check-image-pins -verify-built); nothing is pulled.
set -eu
: "${KEEPIA_EDGE_TEST_IMAGE:?set the verified Keepia image ID}"
: "${KEEPIA_POSTFIX_TEST_IMAGE:?set the verified Postfix image ID}"
export KEEPIA_EDGE_TEST_IMAGE KEEPIA_POSTFIX_TEST_IMAGE
cd "$(dirname "$0")/.."
docker image inspect "$KEEPIA_EDGE_TEST_IMAGE" "$KEEPIA_POSTFIX_TEST_IMAGE" --format '{{.Architecture}} {{.Id}}'
GOMAXPROCS=2 go test -count=1 -v -timeout=10m -run '^TestPostfixIntegration$' ./tools/edge-postfix-probe
