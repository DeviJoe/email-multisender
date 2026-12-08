CREATE TABLE account_roles (
    name text PRIMARY KEY CHECK (name ~ '^[a-z][a-z0-9-]{1,39}$'),
    label text NOT NULL,
    can_write boolean NOT NULL DEFAULT false,
    system_role boolean NOT NULL DEFAULT false
);

INSERT INTO account_roles (name, label, can_write, system_role) VALUES
    ('admin', 'Администратор', true, true),
    ('operator', 'Оператор рассылок', true, true),
    ('viewer', 'Просмотр', false, true);

CREATE TABLE auth_providers (
    provider text PRIMARY KEY CHECK (provider IN ('oidc', 'ldap')),
    enabled boolean NOT NULL DEFAULT false,
    config jsonb NOT NULL,
    secret bytea,
    revision bigint NOT NULL DEFAULT 1
);

ALTER TABLE accounts
    ADD COLUMN role_name text NOT NULL DEFAULT 'operator' REFERENCES account_roles(name),
    ADD COLUMN disabled boolean NOT NULL DEFAULT false,
    ADD COLUMN session_epoch bigint NOT NULL DEFAULT 0,
    ADD COLUMN auth_provider text NOT NULL DEFAULT 'local' CHECK (auth_provider IN ('local', 'oidc', 'ldap')),
    ADD COLUMN external_subject text,
    ADD COLUMN external_revision bigint,
    ADD COLUMN external_verified_at timestamptz;

CREATE UNIQUE INDEX accounts_external_identity_idx ON accounts (auth_provider, external_subject) WHERE external_subject IS NOT NULL;
CREATE INDEX accounts_role_idx ON accounts (role_name);

UPDATE accounts SET role_name = 'admin'
WHERE id = (SELECT id FROM accounts ORDER BY (username = 'admin') DESC, id LIMIT 1);

CREATE TABLE api_tokens (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner_id bigint NOT NULL REFERENCES accounts ON DELETE CASCADE,
    name text NOT NULL,
    prefix text NOT NULL,
    token_hash bytea NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz
);

CREATE INDEX api_tokens_owner_idx ON api_tokens (owner_id, id DESC);

CREATE TABLE app_settings (
    name text PRIMARY KEY,
    enabled boolean NOT NULL
);
