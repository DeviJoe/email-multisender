CREATE TABLE delivery_activity (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    delivery_id bigint NOT NULL REFERENCES deliveries ON DELETE CASCADE,
    campaign_id bigint NOT NULL,
    kind text NOT NULL CHECK (kind IN ('accepted', 'delivered', 'delayed', 'bounced', 'failed', 'open', 'click', 'unsubscribe', 'complaint')),
    event_key text NOT NULL,
    occurred_at timestamptz NOT NULL,
    detail text NOT NULL DEFAULT '',
    link text NOT NULL DEFAULT '',
    device text NOT NULL DEFAULT '',
    UNIQUE (delivery_id, kind, event_key)
);

CREATE INDEX delivery_activity_campaign_idx ON delivery_activity (campaign_id, id DESC);
CREATE INDEX delivery_activity_time_idx ON delivery_activity (campaign_id, occurred_at);
CREATE INDEX delivery_activity_reactions_idx ON delivery_activity (campaign_id, delivery_id)
    WHERE kind IN ('open', 'click', 'unsubscribe', 'complaint');

CREATE INDEX campaigns_statistics_idx ON campaigns (owner_id, created_at)
    WHERE mode = 'postbox' AND NOT test_message;
