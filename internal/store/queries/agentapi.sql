-- Agent reads and observational reports do not dirty source state. A short
-- transaction holds the server row before selecting publication or writing status.
-- name: AgentCRLs :many
SELECT anchor, number, this_update, next_update,
 CASE WHEN octet_length(der) <= 32768 THEN der ELSE NULL END::bytea AS der
FROM anchor_crls ORDER BY anchor LIMIT 5;

-- name: AgentCurrentCertificate :one
SELECT CASE WHEN octet_length(der) <= 4096 THEN der ELSE NULL END::bytea AS der
FROM certificates
WHERE server_id = sqlc.arg(server_id) AND purpose = sqlc.arg(purpose)
 AND spki_sha256 = sqlc.arg(spki_sha256) AND revoked_at IS NULL
 AND not_before <= sqlc.arg(at_time) AND not_after > sqlc.arg(at_time)
ORDER BY not_before DESC, serial DESC LIMIT 1;
