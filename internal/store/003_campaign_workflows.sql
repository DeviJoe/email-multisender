ALTER TABLE campaigns
    ADD COLUMN scheduled_at timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN queue_state text NOT NULL DEFAULT 'active' CHECK (queue_state IN ('active', 'paused', 'cancelled')),
    ADD COLUMN newsletter boolean NOT NULL DEFAULT false,
    ADD COLUMN test_message boolean NOT NULL DEFAULT false,
    ADD COLUMN source_format text NOT NULL DEFAULT 'html' CHECK (source_format IN ('html', 'markdown')),
    ADD COLUMN source_body text;

UPDATE campaigns SET scheduled_at = created_at;

ALTER TABLE deliveries DROP CONSTRAINT deliveries_status_check;
ALTER TABLE deliveries
    ADD CONSTRAINT deliveries_status_check
        CHECK (status IN ('queued', 'sending', 'retry', 'accepted', 'delayed', 'delivered',
                          'bounced', 'failed', 'unknown', 'excluded', 'cancelled')),
    ADD COLUMN exclusion_reason text NOT NULL DEFAULT ''
        CHECK (exclusion_reason IN ('', 'unsubscribed', 'complaint', 'hard_bounce'));

CREATE INDEX deliveries_waiting_address_idx ON deliveries (address, campaign_id)
    WHERE status IN ('queued', 'retry');

CREATE TABLE recipient_suppressions (
    owner_id bigint NOT NULL REFERENCES accounts ON DELETE CASCADE,
    address text NOT NULL,
    reason text NOT NULL CHECK (reason IN ('unsubscribed', 'complaint', 'hard_bounce')),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, address)
);

CREATE TABLE saved_messages (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner_id bigint NOT NULL REFERENCES accounts ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('draft', 'template')),
    title text NOT NULL,
    content jsonb NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX saved_messages_owner_idx ON saved_messages (owner_id, kind, updated_at DESC, id DESC);
