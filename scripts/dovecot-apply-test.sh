#!/bin/bash
# The agent's Dovecot apply against real edge and store Dovecots
# (keepia/mail#40, part 4a). Each phase runs TestDovecotApplyNative
# (internal/agent/dovecot_native_test.go) as a new agent, as the agent runs:
# uid 65532 with group 1000, no capabilities, read-only root, the role
# volumes read-write and the doveadm API sockets read-only. Between phases
# this script starts, restarts and signals the Dovecots:
#
#   N9/N1  main's flat files migrate; the first set and keepia.conf are
#          written before Dovecot starts, then observed without a reload;
#   N3     a data-only G: users and master change, no reload, the marker
#          stays; master logins work, direct logins are refused;
#   N8     mail_crypt with the agent's pair: a message appended as the master
#          user is stored encrypted and reads back as plaintext;
#   N4     an old-generation edge session defers a normal reload with the
#          pointer unchanged; after it ends, the set reloads;
#   N5     a set Dovecot cannot load: the previous marker stays, keepia.conf
#          is restored byte for byte without a reload, apply_failed;
#   N7     keepia.conf lost while the agent runs keeps the key; lost while it
#          is down: a new key, 401, loud; a Dovecot restart loads it;
#   N11    anvil killed (SIGKILL of the pid processStatus lists) between two
#          agent runs: the journaled baseline defers normal reloads, loudly.
#
# The fixture configurations (scripts/testdata/dovecot-apply) carry the
# apply contract as listed deltas; check_deltas compares them with the
# production files on this commit (docs/development/agent.md, "Native
# Dovecot apply fixture").
#
#   KEEPIA_DOVECOT_TEST_IMAGE  verified mail-dovecot image ID
#   KEEPIA_GATE_TEST_IMAGE     verified Keepia image ID (the test binary
#                              runs in it, static)
#
# Every container, network and volume is created by this run and removed at
# its end.
set -euo pipefail
: "${KEEPIA_DOVECOT_TEST_IMAGE:?set the verified mail-dovecot image ID}"
: "${KEEPIA_GATE_TEST_IMAGE:?set the verified Keepia image ID}"
cd "$(dirname "$0")/.."
for id in "$KEEPIA_DOVECOT_TEST_IMAGE" "$KEEPIA_GATE_TEST_IMAGE"; do
	id_hex=${id#sha256:}
	case "$id ${#id_hex}" in
	sha256:*' 64') ;;
	*) id_hex=x ;;
	esac
	case $id_hex in
	*[!0-9a-f]*) echo "expected a verified image ID (sha256:<64 hex>), got $id" >&2; exit 1 ;;
	esac
done
dimg=$KEEPIA_DOVECOT_TEST_IMAGE
gimg=$KEEPIA_GATE_TEST_IMAGE
fixture=scripts/testdata/dovecot-apply
p="${KEEPIA_TEST_PREFIX:-keepia-apply}-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
failures=0
containers=()
volumes=()
networks=()
tmp=$(mktemp -d)

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; failures=$((failures + 1)); }

cleanup() {
	local rc=$? c
	set +e
	if [ "$rc" != 0 ] || [ "$failures" != 0 ]; then
		for c in edge store; do
			echo "---- last log lines of $p-$c"
			timeout 10 docker logs --tail 40 "$p-$c" 2>&1 | head -c 8192
		done
	fi
	for c in "${containers[@]}"; do timeout 30 docker rm -f -v "$c" >/dev/null 2>&1; done
	for c in "${volumes[@]}"; do timeout 30 docker volume rm "$c" >/dev/null 2>&1 || rc=1; done
	for c in "${networks[@]}"; do timeout 30 docker network rm "$c" >/dev/null 2>&1 || rc=1; done
	[ ! -f "$tmp/agent.test" ] || unlink "$tmp/agent.test"
	rmdir "$tmp" || rc=1
	[ "$rc" = 0 ] && [ "$failures" = 0 ] || rc=1
	exit "$rc"
}
trap cleanup EXIT

helper() {
	docker run --rm --pull never --network none --cap-drop ALL --security-opt no-new-privileges:true \
		--read-only --tmpfs /tmp:rw,size=16m "$@"
}
# put <volume> <file> <uid:gid> <mode>: stdin replaces the file.
put() {
	helper -i --user "$3" -v "$1:/v" --entrypoint sh "$dimg" -c \
		'umask 077; t="/v/$1.tmp"; cat >"$t" && chmod "$2" "$t" && mv -f "$t" "/v/$1"' _ "$2" "$4"
}
new_volume() {
	docker volume create "$p-$1" >/dev/null
	volumes+=("$p-$1")
}
# own <volume> <uid:gid> <mode>: the volume root's owner and mode.
own() {
	docker run --rm --pull never --network none --cap-drop ALL --cap-add CHOWN --cap-add FOWNER \
		--security-opt no-new-privileges:true --user 0:0 -v "$p-$1:/v" --entrypoint sh "$dimg" \
		-c 'chown "$1" /v && chmod "$2" /v' _ "$2" "$3"
}
# An internal network with an explicit random /24; an overlap is retried.
new_network() {
	local i a b err
	for i in $(seq 1 20); do
		a=$((64 + $(od -An -N1 -tu1 /dev/urandom) % 128))
		b=$(od -An -N1 -tu1 /dev/urandom | tr -d ' ')
		if err=$(docker network create --internal --subnet "10.$a.$b.0/24" "$p-net" 2>&1 >/dev/null); then
			networks+=("$p-net")
			prefix=10.$a.$b
			return 0
		fi
		case $err in *overlap*) ;; *) echo "$err" >&2; return 1 ;; esac
	done
	echo "no free /24" >&2
	return 1
}

# agent <phase>: one phase as a new agent.
agent() {
	docker run --rm --pull never --network "$p-net" --user 65532:65532 --group-add 1000 --cap-drop ALL \
		--security-opt no-new-privileges:true --read-only --tmpfs /tmp:rw,size=16m -v "$p-bin:/probe:ro" \
		-v "$p-state:/state" -v "$p-edge-dovecot:/var/lib/keepia/edge-dovecot" \
		-v "$p-store-dovecot:/var/lib/keepia/store-dovecot" \
		-v "$p-edge-api:/run/keepia/edge-dovecot-api:ro" -v "$p-store-api:/run/keepia/store-dovecot-api:ro" \
		-e KEEPIA_DOVECOT_APPLY_PHASE="$1" -e KEEPIA_APPLY_STATE=/state -e KEEPIA_EDGE_IMAP="$edge_ip" \
		-e KEEPIA_STORE_IMAP="$store_ip" -e KEEPIA_APPLY_PASSWORD="$password" -e KEEPIA_APPLY_MASTER="$master" \
		--entrypoint /probe/agent.test "$gimg" -test.run '^TestDovecotApplyNative$' -test.v -test.count=1
}

# phase <name> <description>
phase() {
	local out
	if out=$(agent "$1" 2>&1) && grep -q '^--- PASS: TestDovecotApplyNative' <<<"$out"; then
		pass "$1: $2"
	else
		fail "$1: $2"
		echo "$out" | tail -n 40
	fi
}

# dovecot_create <role> <ip>: uid 1000, no capabilities, read-only root,
# started through the fixture's keepia-dovecot-start (per-start token); the
# agent volume read-only.
dovecot_create() {
	local mail=()
	[ "$1" != store ] || mail=(--tmpfs /srv/vmail:uid=1000,gid=1000,mode=0750,size=16m)
	docker create --name "$p-$1" --pull never --network "$p-net" --ip "$2" --user 1000:1000 \
		--cap-drop ALL --security-opt no-new-privileges:true --read-only --memory 256m --pids-limit 128 \
		--tmpfs /run/dovecot:uid=1000,gid=1000,mode=0700,size=32m --tmpfs /tmp:uid=1000,gid=1000,mode=0700,size=16m \
		${mail[@]+"${mail[@]}"} -v "$p-$1-static:/etc/dovecot:ro" -v "$p-$1-dovecot:/var/lib/keepia/$1-dovecot:ro" \
		-v "$p-$1-api:/run/keepia/dovecot-api" "$dimg" sh /etc/dovecot/keepia-dovecot-start >/dev/null
	containers+=("$p-$1")
}

# check_deltas: the fixture differs from production by the listed deltas.
check_deltas() {
	local first
	first=$(grep -E '^[!a-z]' deploy/edge/dovecot/dovecot.conf | grep -v '^dovecot_' | head -n1)
	if [ "$first" != '!include_try /var/lib/keepia/edge-dovecot/keepia.conf' ]; then
		fail "deltas: production edge does not include keepia.conf first ($first)"
	fi
	for r in edge store; do
		first=$(grep -E '^[!a-z]' "$fixture/$r.conf" | grep -v '^dovecot_' | head -n1)
		[ "$first" = "!include_try /var/lib/keepia/$r-dovecot/keepia.conf" ] ||
			fail "deltas: fixture $r does not include keepia.conf first"
		grep -Fxq 'shutdown_clients = no' "$fixture/$r.conf" || fail "deltas: fixture $r without shutdown_clients = no"
		grep -Fxq '  KEEPIA_START = %{env:KEEPIA_START}' "$fixture/$r.conf" || fail "deltas: fixture $r without KEEPIA_START"
	done
	grep -Fxq 'doveadm_allowed_commands = reload who "proxy kick" "process status"' "$fixture/edge.conf" ||
		fail "deltas: the edge allowlist is not the contract's"
	grep -Fxq 'doveadm_allowed_commands = reload' "$fixture/store.conf" || fail "deltas: the store allowlist is not reload"
	# The store's users passdb is required: with the master passdb alone,
	# logins hang waiting for the authentication process.
	if ! sed -n '/^passdb users {$/,/^}$/p' "$fixture/store.conf" | grep -Fxq '  passwd_file_path = /var/lib/keepia/store-dovecot/users' ||
		! sed -n '/^userdb users {$/,/^}$/p' "$fixture/store.conf" | grep -Fxq '  passwd_file_path = /var/lib/keepia/store-dovecot/users' ||
		! sed -n '/^passdb master {$/,/^}$/p' "$fixture/store.conf" | grep -Fxq '  master = yes' ||
		! sed -n '/^mail_plugins {$/,/^}$/p' "$fixture/store.conf" | grep -Fxq '  mail_crypt = yes'; then
		fail "deltas: the store fixture lacks the users passdb/userdb, the master passdb or mail_crypt"
	fi
	[ "$failures" != 0 ] || pass "deltas: the fixtures carry the listed apply contract"
}

echo '---- setup'
docker image inspect "$dimg" "$gimg" --format '{{.Architecture}} {{.Id}}'
check_deltas
if [ -n "${KEEPIA_APPLY_TEST_BINARY:-}" ]; then
	cp "$KEEPIA_APPLY_TEST_BINARY" "$tmp/agent.test"
else
	CGO_ENABLED=0 GOOS=linux go test -c -trimpath -o "$tmp/agent.test" ./internal/agent
fi
new_network
edge_ip=$prefix.10 store_ip=$prefix.11
for v in bin state edge-static store-static edge-dovecot store-dovecot edge-api store-api; do new_volume "$v"; done
own bin 0:0 0755
own state 65532:65532 0700
for r in edge store; do
	own "$r-static" 0:0 0755
	own "$r-dovecot" 65532:1000 0750
	own "$r-api" 1000:1000 0750
done
containers+=("$p-init")
docker create --name "$p-init" --pull never --network none -v "$p-bin:/probe" "$dimg" >/dev/null
docker cp -q "$tmp/agent.test" "$p-init:/probe/agent.test"
docker rm "$p-init" >/dev/null
unlink "$tmp/agent.test"

password=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
master=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
# The edge proxies to the store as the master user (fallback delta: a
# passwd-file proxy passdb instead of the Lua passdb).
for u in a@example.test b@example.test; do
	printf '%s:{PLAIN}%s::::::proxy=y host=%s port=143 master=master pass=%s\n' "$u" "$password" "$store_ip" "$master"
done | put "$p-edge-static" passdb 0:0 0444
for r in edge store; do
	put "$p-$r-static" dovecot.conf 0:0 0444 <"$fixture/$r.conf"
	put "$p-$r-static" keepia-dovecot-start 0:0 0555 <scripts/testdata/dovecot-reload/keepia-dovecot-start
done

echo '---- N9, N1: migration and first apply'
phase migrate-write "flat files migrate; set 1 and keepia.conf before Dovecot starts"
dovecot_create store "$store_ip"
dovecot_create edge "$edge_ip"
docker start "$p-store" "$p-edge" >/dev/null
phase first "both roles observed at set 1 without a reload"

echo '---- N3: data-only G'
phase data-only "users and master change without a reload; master login works, direct login refused"

echo '---- N8: mail_crypt'
phase crypt "a message appended through IMAP reads back as plaintext"
# Stored encrypted: the file starts with mail_crypt's header and does not
# hold the plaintext.
if docker exec "$p-store" sh -c 'f=$(grep -rl CRYPTED /srv/vmail/example.test/a/Maildir) && ! grep -q plaintext-marker-40 $f'; then
	pass "crypt: the stored file is encrypted"
else
	fail "crypt: the stored file is not encrypted"
fi

echo '---- N4: deferral'
phase deferral "an old-generation session defers the reload, the pointer unchanged; then it applies"

echo '---- N5: refused configuration'
phase refused "the previous marker stays, keepia.conf restored byte for byte, no second reload"

echo '---- N7: API key'
phase key-running "keepia.conf lost while the agent runs: the same key"
phase key-down "keepia.conf lost while the agent is down: a new key, 401, unhealthy"
docker restart "$p-store" >/dev/null
phase key-after-restart "the Dovecot restart loads the new key: observed"

echo '---- N11: anvil restart'
phase anvil-baseline "the anvil baseline is journaled"
anvil=$(docker run --rm --pull never --network none --user 65532:65532 --cap-drop ALL -v "$p-state:/state:ro" \
	--entrypoint cat "$dimg" /state/anvil.pid)
case $anvil in '' | *[!0-9]*) fail "anvil pid: $anvil" ;; *)
	# The fixture kills only the pid processStatus listed for anvil,
	# inside the edge container it was read from.
	docker exec "$p-edge" sh -c 'kill -KILL "$1"' _ "$anvil"
	phase anvil-restarted "an agent restart still sees the anvil restart: deferred, loud"
	;;
esac

echo "---- $failures failure(s)"
