ALTER TABLE campaigns ADD COLUMN archived_at timestamptz;
ALTER TABLE campaigns ADD COLUMN source_template jsonb;
CREATE INDEX campaigns_owner_archive_idx ON campaigns (owner_id, (archived_at IS NOT NULL), id DESC);

CREATE INDEX mailing_groups_owner_id_idx ON mailing_groups (owner_id, id DESC);
CREATE INDEX sender_profiles_owner_id_idx ON sender_profiles (owner_id, id DESC);
CREATE INDEX saved_messages_owner_id_idx ON saved_messages (owner_id, id DESC);
CREATE INDEX deliveries_campaign_status_id_idx ON deliveries (campaign_id, status, id);
CREATE INDEX deliveries_queue_idx ON deliveries (ready_at, id) WHERE status IN ('queued', 'retry', 'sending');

ALTER TABLE images
    ADD COLUMN library_id bigint GENERATED ALWAYS AS IDENTITY,
    ADD COLUMN name text NOT NULL DEFAULT '',
    ADD COLUMN created_at timestamptz NOT NULL DEFAULT now();
CREATE INDEX images_owner_library_idx ON images (owner_id, library_id DESC);
CREATE INDEX campaign_images_image_idx ON campaign_images (image_id);

CREATE TABLE saved_message_images (
    message_id bigint NOT NULL REFERENCES saved_messages ON DELETE CASCADE,
    image_id uuid NOT NULL REFERENCES images,
    PRIMARY KEY (message_id, image_id)
);
CREATE INDEX saved_message_images_image_idx ON saved_message_images (image_id);

INSERT INTO saved_message_images (message_id, image_id)
SELECT DISTINCT m.id, i.id FROM saved_messages m
CROSS JOIN LATERAL regexp_matches(m.content->>'Body',
    '/images/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})', 'g') AS ref(parts)
JOIN images i ON i.id = ref.parts[1]::uuid AND i.owner_id = m.owner_id;

-- Retain the minimum routing metadata for late suppression events and links in sent mail.
CREATE TABLE deleted_delivery_refs (
    correlation_id uuid PRIMARY KEY,
    owner_id bigint NOT NULL REFERENCES accounts ON DELETE CASCADE,
    address text NOT NULL,
    newsletter boolean NOT NULL,
    provider_id text UNIQUE
);

CREATE TABLE campaign_delivery_counts (
    campaign_id bigint NOT NULL REFERENCES campaigns ON DELETE CASCADE,
    status text NOT NULL,
    exclusion_reason text NOT NULL,
    amount bigint NOT NULL,
    PRIMARY KEY (campaign_id, status, exclusion_reason)
);

-- Prevent writes between the initial aggregate and installation of the triggers.
LOCK deliveries IN SHARE ROW EXCLUSIVE MODE;
INSERT INTO campaign_delivery_counts
SELECT campaign_id, status, exclusion_reason, count(*)
FROM deliveries GROUP BY campaign_id, status, exclusion_reason;

CREATE FUNCTION update_campaign_delivery_counts() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    changes text;
BEGIN
    IF TG_OP = 'INSERT' THEN
        changes := 'SELECT campaign_id, status, exclusion_reason, count(*) AS amount
                    FROM new_deliveries GROUP BY 1, 2, 3';
    ELSIF TG_OP = 'DELETE' THEN
        -- A cascading campaign deletion also cascades the counts.
        changes := 'SELECT d.campaign_id, d.status, d.exclusion_reason, -count(*) AS amount
                    FROM old_deliveries d JOIN campaigns c ON c.id = d.campaign_id GROUP BY 1, 2, 3';
    ELSE
        changes := 'SELECT campaign_id, status, exclusion_reason, count(*) AS amount
                    FROM new_deliveries GROUP BY 1, 2, 3
                    UNION ALL
                    SELECT campaign_id, status, exclusion_reason, -count(*) AS amount
                    FROM old_deliveries GROUP BY 1, 2, 3';
    END IF;
    EXECUTE 'INSERT INTO campaign_delivery_counts (campaign_id, status, exclusion_reason, amount)
             SELECT campaign_id, status, exclusion_reason, sum(amount)
             FROM (' || changes || ') changes
             GROUP BY 1, 2, 3 HAVING sum(amount) <> 0 ORDER BY 1, 2, 3
             ON CONFLICT (campaign_id, status, exclusion_reason)
             DO UPDATE SET amount = campaign_delivery_counts.amount + excluded.amount';
    RETURN NULL;
END;
$$;

CREATE TRIGGER delivery_counts_insert AFTER INSERT ON deliveries
    REFERENCING NEW TABLE AS new_deliveries FOR EACH STATEMENT EXECUTE FUNCTION update_campaign_delivery_counts();
CREATE TRIGGER delivery_counts_update AFTER UPDATE ON deliveries
    REFERENCING OLD TABLE AS old_deliveries NEW TABLE AS new_deliveries
    FOR EACH STATEMENT EXECUTE FUNCTION update_campaign_delivery_counts();
CREATE TRIGGER delivery_counts_delete AFTER DELETE ON deliveries
    REFERENCING OLD TABLE AS old_deliveries FOR EACH STATEMENT EXECUTE FUNCTION update_campaign_delivery_counts();
