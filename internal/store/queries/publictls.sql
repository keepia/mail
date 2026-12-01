-- Exact selected versions, never the highest staged secret.
-- name: PublicTLSSecret :one
SELECT name, version, public, kek_id, sealed FROM control_secrets
WHERE name = sqlc.arg(name) AND version = sqlc.arg(version);

-- name: PublicTLSNextVersion :one
SELECT COALESCE(max(version), 0)::integer FROM control_secrets WHERE name = sqlc.arg(name);

-- name: PublicTLSEdges :many
SELECT e.server_id FROM public_tls_edge e ORDER BY e.server_id LIMIT 65;
