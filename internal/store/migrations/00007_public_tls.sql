-- Public TLS is separate from the six-name internal PKI and core generation G.
-- Only public material and exact references to sealed private keys live here.
-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION public_tls_names_valid(names text[]) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
 SELECT cardinality(names) BETWEEN 1 AND 10
 AND cardinality(names) = (SELECT count(DISTINCT n) FROM unnest(names) n)
 AND names = (SELECT array_agg(n ORDER BY n COLLATE "C") FROM unnest(names) n)
 AND NOT EXISTS (SELECT 1 FROM unnest(names) n WHERE n IS NULL OR octet_length(n)>253
   OR n !~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$'
   OR n ~ '^[0-9.]+$'
   OR n ~ '\.(internal|local|localhost|invalid|test|onion|home\.arpa)$');
$$;
-- +goose StatementEnd
CREATE TABLE public_tls_certificate (
    version integer PRIMARY KEY CHECK (version > 0),
    secret_name text NOT NULL DEFAULT 'tls/edge' CHECK (secret_name = 'tls/edge'),
    chain_pem bytea NOT NULL CHECK (octet_length(chain_pem) BETWEEN 1 AND 65536),
    names text[] NOT NULL CHECK (public_tls_names_valid(names)),
    fingerprint text NOT NULL CHECK (fingerprint ~ '^[0-9a-f]{64}$'),
    serial text NOT NULL CHECK (length(serial) BETWEEN 1 AND 128),
    not_before timestamptz NOT NULL,
    not_after timestamptz NOT NULL CHECK (not_after > not_before),
    FOREIGN KEY (secret_name, version) REFERENCES control_secrets(name, version)
);
CREATE TABLE public_tls_profile (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    mode text NOT NULL CHECK (mode IN ('acme', 'imported')),
    revision bigint NOT NULL CHECK (revision > 0),
    epoch bigint NOT NULL CHECK (epoch > 0),
    tls_sequence bigint NOT NULL CHECK (tls_sequence > 0),
    names text[] NOT NULL CHECK (public_tls_names_valid(names)),
    terms_url text CHECK (length(terms_url) BETWEEN 1 AND 2048),
    terms_sha256 text CHECK (terms_sha256 ~ '^[0-9a-f]{64}$'),
    agreed_at timestamptz,
    active_version integer REFERENCES public_tls_certificate(version),
    next_due timestamptz,
    retry_at timestamptz,
    attempted_at timestamptz,
    last_error text CHECK (last_error IN ('dns_unavailable','issuer_unavailable','issuer_rate_limited','challenge_not_ready','authorization_failed','invalid_certificate','policy_refused','apply_failed','expired','control_rollback')),
    CHECK ((terms_url IS NULL AND terms_sha256 IS NULL AND agreed_at IS NULL) OR (terms_url IS NOT NULL AND terms_sha256 IS NOT NULL AND agreed_at IS NOT NULL)),
    CHECK (mode <> 'acme' OR agreed_at IS NOT NULL)
);
CREATE TABLE public_tls_edge (
    profile_id boolean NOT NULL DEFAULT true REFERENCES public_tls_profile(id),
    server_id bigint PRIMARY KEY REFERENCES servers(id)
);
CREATE TABLE acme_account (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    issuer text NOT NULL CHECK (issuer = 'https://acme-v02.api.letsencrypt.org/directory'),
    kid text NOT NULL CHECK (length(kid) BETWEEN 1 AND 2048 AND kid ~ '^https://acme-v02[.]api[.]letsencrypt[.]org/[^?#]*$'),
    status text NOT NULL CHECK (status IN ('valid','deactivated','revoked')),
    secret_name text NOT NULL DEFAULT 'acme/account' CHECK (secret_name = 'acme/account'),
    secret_version integer NOT NULL,
    FOREIGN KEY (secret_name, secret_version) REFERENCES control_secrets(name, version)
);
CREATE TABLE acme_order (
    profile_id boolean PRIMARY KEY DEFAULT true REFERENCES public_tls_profile(id),
    revision bigint NOT NULL CHECK (revision > 0),
    epoch bigint NOT NULL CHECK (epoch > 0),
    status text NOT NULL CHECK (status IN ('staged','pending','ready','processing','valid','invalid','uncertain')),
    order_url text CHECK (length(order_url) BETWEEN 1 AND 2048 AND order_url ~ '^https://acme-v02[.]api[.]letsencrypt[.]org/[^?#]*$'),
    leaf_name text NOT NULL DEFAULT 'tls/edge' CHECK (leaf_name = 'tls/edge'),
    leaf_version integer NOT NULL,
    challenge_name text NOT NULL DEFAULT 'acme/challenge' CHECK (challenge_name = 'acme/challenge'),
    challenge_version integer NOT NULL,
    csr bytea NOT NULL CHECK (octet_length(csr) BETWEEN 1 AND 8192),
    csr_sha256 bytea NOT NULL CHECK (octet_length(csr_sha256) = 32),
    challenges jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(challenges) = 'array' AND jsonb_array_length(challenges) <= 10 AND octet_length(challenges::text) <= 65536),
    deadline timestamptz NOT NULL,
    lease_until timestamptz,
    retry_at timestamptz,
    attempts integer NOT NULL CHECK (attempts BETWEEN 1 AND 2147483647),
    FOREIGN KEY (leaf_name, leaf_version) REFERENCES control_secrets(name, version),
    FOREIGN KEY (challenge_name, challenge_version) REFERENCES control_secrets(name, version)
);
CREATE TABLE public_tls_status (
    server_id bigint PRIMARY KEY REFERENCES public_tls_edge(server_id) ON DELETE CASCADE,
    tls_sequence bigint NOT NULL CHECK (tls_sequence > 0),
    response_sha256 text NOT NULL CHECK (response_sha256 ~ '^[0-9a-f]{64}$'),
    order_epoch bigint CHECK (order_epoch > 0),
    challenge_sha256 text CHECK (challenge_sha256 ~ '^[0-9a-f]{64}$'),
    mail_sha256 text CHECK (mail_sha256 ~ '^[0-9a-f]{64}$'),
    outcome text NOT NULL CHECK (outcome IN ('pending','active','apply_failed','expired','control_rollback')),
    observed_at timestamptz NOT NULL
);
-- +goose StatementBegin
CREATE FUNCTION public_tls_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'public TLS versions are immutable' USING ERRCODE = '23514';
END $$;
-- +goose StatementEnd
CREATE TRIGGER public_tls_certificate_immutable BEFORE UPDATE OR DELETE ON public_tls_certificate
FOR EACH ROW EXECUTE FUNCTION public_tls_immutable();
CREATE TRIGGER public_tls_secret_immutable BEFORE UPDATE OR DELETE ON control_secrets
FOR EACH ROW WHEN (OLD.name IN ('tls/edge','acme/account','acme/challenge')) EXECUTE FUNCTION public_tls_immutable();
ALTER TABLE control_secrets ADD CONSTRAINT public_tls_secret_bounds CHECK (
    name NOT IN ('tls/edge','acme/account','acme/challenge') OR
    (public IS NOT NULL AND octet_length(public) BETWEEN 1 AND 1024 AND octet_length(sealed) BETWEEN 29 AND 8220)
);

-- +goose Down
-- Refuse rollback rather than discard installed/imported material or its config.
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM public_tls_profile) OR EXISTS (SELECT 1 FROM public_tls_certificate)
 OR EXISTS (SELECT 1 FROM acme_account) OR EXISTS (SELECT 1 FROM control_secrets WHERE name IN ('tls/edge','acme/account','acme/challenge')) THEN
  RAISE EXCEPTION 'public TLS state exists; migration rollback refused';
 END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE control_secrets DROP CONSTRAINT public_tls_secret_bounds;
DROP TRIGGER public_tls_secret_immutable ON control_secrets;
DROP TABLE public_tls_status, acme_order, acme_account, public_tls_edge, public_tls_profile, public_tls_certificate;
DROP FUNCTION public_tls_immutable();
DROP FUNCTION public_tls_names_valid(text[]);
