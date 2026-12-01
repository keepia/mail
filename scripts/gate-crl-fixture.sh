#!/bin/sh
# Shared by the native CRL harness and its synthetic, Docker-free regressions.
gate_crl_publish() (
 source_file=$1
 probe_dir=$2
 temporary=$(mktemp "$probe_dir/ca.pem.XXXXXX") || exit 1
 trap 'rm -f "$temporary"' EXIT HUP INT TERM
 cp "$source_file" "$temporary" || exit 1
 chmod 0400 "$temporary" || exit 1
 cmp -s "$source_file" "$temporary" || exit 1
 mv -f "$temporary" "$probe_dir/ca.pem" || exit 1
 # Verify the actual installed bytes before the caller can start Dovecot.
 cmp -s "$source_file" "$probe_dir/ca.pem" || exit 1
)

gate_crl_session() {
 case $1 in
  imap) grep -Eq 'imap-login: Info: Logged in:' ;;
  lmtp) grep -Eq 'lmtp\([^)]*\): (Info: )?Connect from ' ;;
  *) return 2 ;;
 esac
}
