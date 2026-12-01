#!/bin/sh
# Real verifier interoperability only; no listener, daemon or production fixture.
# ci-pull-images must have pulled the repository's pinned upstream image first.
set -eu
cd "$(dirname "$0")/.."
KEEPIA_DOVECOT_TEST_IMAGE=$(sed -n 's/^    image: \(dovecot\/dovecot:[^ ]*\)$/\1/p' docker-compose.yml | sort -u)
case "$KEEPIA_DOVECOT_TEST_IMAGE" in
  dovecot/dovecot:*@sha256:*) ;;
  *) echo 'expected one pinned Dovecot image' >&2; exit 1 ;;
esac
export KEEPIA_DOVECOT_TEST_IMAGE
# Refuse an absent image instead of implicitly fetching it during a test.
docker image inspect "$KEEPIA_DOVECOT_TEST_IMAGE" --format '{{.Architecture}} {{.Id}}'
GOMAXPROCS=2 go test -count=1 -v -run '^TestDovecotInterop$' ./internal/password
