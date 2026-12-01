-- Durable desired-state publication (#98 part 1). No routing repair.
-- +goose Up
ALTER TABLE stores ADD CONSTRAINT stores_egress_block
    CHECK (egress_port IS NULL OR (egress_port % 4 = 0 AND egress_port <= 65532));

CREATE TABLE desired_state_head (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    data_revision bigint NOT NULL DEFAULT 0 CHECK (data_revision >= 0),
    published_revision bigint NOT NULL DEFAULT 0 CHECK (published_revision >= 0 AND published_revision <= data_revision),
    generation bigint NOT NULL DEFAULT 0 CHECK (generation >= 0),
    published_at timestamptz,
    CHECK ((generation = 0) = (published_at IS NULL))
);
INSERT INTO desired_state_head DEFAULT VALUES;
CREATE TABLE desired_state_publication (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    generation bigint NOT NULL UNIQUE CHECK (generation > 0),
    source_revision bigint NOT NULL CHECK (source_revision >= 0),
    deployment_id text NOT NULL CHECK (deployment_id ~ '^[0-9a-f]{32}$'),
    created_at timestamptz NOT NULL,
    schema_version integer NOT NULL CHECK (schema_version = 1),
    source bytea NOT NULL CHECK (octet_length(source) BETWEEN 1 AND 12582912),
    public_material bytea NOT NULL CHECK (octet_length(public_material) BETWEEN 1 AND 262144)
);
CREATE TABLE desired_master_hash (
    name text PRIMARY KEY DEFAULT 'store-master' CHECK (name = 'store-master'),
    version integer NOT NULL,
    password_hash text NOT NULL CHECK (password_hash ~ '^\{ARGON2ID\}\$argon2id\$v=19\$m=65536,t=3,p=1\$[A-Za-z0-9+/]{22}\$[A-Za-z0-9+/]{43}$'),
    FOREIGN KEY (name, version) REFERENCES control_secrets(name, version)
);
CREATE TABLE server_desired_config (
    server_id bigint PRIMARY KEY REFERENCES servers(id) ON DELETE CASCADE,
    edge_gate_ipv4 inet UNIQUE CHECK (family(edge_gate_ipv4) = 4 AND masklen(edge_gate_ipv4) = 32),
    edge_identity_published boolean NOT NULL DEFAULT false
);
CREATE TABLE agent_status (
    server_id bigint NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    role text NOT NULL CHECK (role IN ('agent','edge','edge-dovecot','store')),
    received_at timestamptz NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    successful_generation bigint CHECK (successful_generation > 0 AND successful_generation <= generation),
    healthy boolean NOT NULL,
    error_code text NOT NULL CHECK (error_code IN ('','configuration_incomplete','publication_invalid','apply_failed','not_ready','control_rollback')),
    digest bytea NOT NULL CHECK (octet_length(digest) = 32),
    PRIMARY KEY (server_id, role)
);
CREATE TABLE agent_component_status (
    server_id bigint NOT NULL,
    role text NOT NULL,
    component text NOT NULL CHECK (component IN ('agent','edge','store-gate','edge-gate','dovecot','postfix','unbound','tls')),
    written_generation bigint NOT NULL CHECK (written_generation > 0),
    applied_generation bigint CHECK (applied_generation > 0 AND applied_generation <= written_generation),
    local_counter numeric(19,0) NOT NULL CHECK (local_counter BETWEEN 1 AND 9999999999999999999),
    digest bytea NOT NULL CHECK (octet_length(digest) = 32),
    healthy boolean NOT NULL,
    PRIMARY KEY (server_id, role, component),
    FOREIGN KEY (server_id, role) REFERENCES agent_status ON DELETE CASCADE
);
-- +goose Down
DROP TABLE agent_component_status;
DROP TABLE agent_status;
DROP TABLE server_desired_config;
DROP TABLE desired_master_hash;
DROP TABLE desired_state_publication;
DROP TABLE desired_state_head;
ALTER TABLE stores DROP CONSTRAINT stores_egress_block;
