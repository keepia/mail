# Real-Postfix edge map probe

`TestPostfixIntegration` runs real Postfix against the real edge service
(`keepia-mail edge`, built from the checkout under test) over the private map
socket (keepia/mail#33). It is test tooling, never in a production image, and
never sends `DATA`, so no mail is accepted or delivered.

```sh
KEEPIA_EDGE_TEST_IMAGE=sha256:<verified keepia image ID> \
KEEPIA_POSTFIX_TEST_IMAGE=sha256:<verified postfix image ID> \
  sh scripts/edge-postfix-test.sh
```

The caller verifies both image IDs first (`tools/check-image-pins
-verify-built`); the test uses them only with `--pull never`. Without both
variables the ordinary Go suite skips it. The Keepia image is only the
runtime root: the test mounts statically built `keepia-mail`, this probe and
`tools/edge-probe`, so the service under test is always the current source.

Every container is `network=none`, read-only, without capabilities except
Postfix's five, with no-new-privileges and fixed memory and pid limits; SMTP
is loopback inside the Postfix container. The edge runs as 65532 with the
supplementary group 2525; Postfix runs as 10025 with 2525 and mounts only the
map volume, read-only. The replica, map and status volumes are uniquely named
and removed afterwards.

The phases and their assertions are listed in
[Edge service](../../docs/development/edge-service.md), "Tests". The synthetic
configuration is `testdata/main.cf` and `testdata/master.cf`: one loopback
`smtpd` without SASL, `reject_unauth_destination` and
`reject_unlisted_recipient`, and transports that only defer.
