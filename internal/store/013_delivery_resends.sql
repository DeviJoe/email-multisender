LOCK TABLE campaigns, deliveries IN SHARE ROW EXCLUSIVE MODE NOWAIT;

CREATE TABLE campaign_resends (
    campaign_id bigint PRIMARY KEY REFERENCES campaigns(id) ON DELETE CASCADE,
    source_campaign_id bigint REFERENCES campaigns(id) ON DELETE SET NULL
);

CREATE INDEX campaign_resends_source_idx ON campaign_resends (source_campaign_id);

CREATE TABLE delivery_resends (
    delivery_id bigint PRIMARY KEY REFERENCES deliveries(id) ON DELETE CASCADE,
    campaign_id bigint REFERENCES campaign_resends(campaign_id) ON DELETE SET NULL
);

CREATE INDEX delivery_resends_campaign_idx ON delivery_resends (campaign_id);
