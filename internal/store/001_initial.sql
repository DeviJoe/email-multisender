CREATE TABLE accounts (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    username text NOT NULL UNIQUE,
    password_hash text NOT NULL
);

CREATE TABLE mailing_groups (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner_id bigint NOT NULL REFERENCES accounts,
    name text NOT NULL,
    addresses text[] NOT NULL,
    UNIQUE (owner_id, name)
);

CREATE TABLE images (
    id uuid PRIMARY KEY,
    owner_id bigint NOT NULL REFERENCES accounts,
    media_type text NOT NULL,
    bytes bytea NOT NULL,
    CHECK (octet_length(bytes) BETWEEN 1 AND 3145728)
);

CREATE TABLE campaigns (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner_id bigint NOT NULL REFERENCES accounts,
    request_id uuid NOT NULL,
    sender_address text NOT NULL,
    sender_name text NOT NULL,
    mode text NOT NULL CHECK (mode IN ('postbox', 'test')),
    subject text NOT NULL,
    html_body text NOT NULL,
    text_body text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (owner_id, request_id)
);

CREATE INDEX campaigns_owner_idx ON campaigns (owner_id, id DESC);

CREATE TABLE campaign_images (
    campaign_id bigint NOT NULL REFERENCES campaigns ON DELETE CASCADE,
    image_id uuid NOT NULL REFERENCES images,
    PRIMARY KEY (campaign_id, image_id)
);

CREATE TABLE deliveries (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    campaign_id bigint NOT NULL REFERENCES campaigns ON DELETE CASCADE,
    address text NOT NULL,
    blind_copy boolean NOT NULL,
    status text NOT NULL DEFAULT 'queued'
        CHECK (status IN ('queued', 'sending', 'retry', 'accepted', 'delayed',
                          'delivered', 'bounced', 'failed', 'unknown')),
    attempts integer NOT NULL DEFAULT 0,
    ready_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    correlation_id uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    provider_id text UNIQUE,
    provider_event_at timestamptz,
    detail text NOT NULL DEFAULT '',
    UNIQUE (campaign_id, address)
);

CREATE INDEX deliveries_campaign_idx ON deliveries (campaign_id, id);
CREATE INDEX deliveries_ready_idx ON deliveries (ready_at, id) WHERE status IN ('queued', 'retry');
CREATE INDEX deliveries_sending_idx ON deliveries (updated_at) WHERE status = 'sending';

CREATE TABLE send_schedule (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    next_send_at timestamptz NOT NULL DEFAULT now(),
    batch_count integer NOT NULL DEFAULT 0
);
INSERT INTO send_schedule DEFAULT VALUES;

CREATE TABLE stream_checkpoints (
    stream text NOT NULL,
    shard text NOT NULL,
    sequence text NOT NULL,
    finished boolean NOT NULL,
    PRIMARY KEY (stream, shard)
);
