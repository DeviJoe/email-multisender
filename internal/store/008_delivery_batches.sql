ALTER TABLE campaigns
    ADD COLUMN dispatch_batch integer NOT NULL DEFAULT 1,
    ADD COLUMN last_dispatch_at timestamptz;

ALTER TABLE deliveries ADD COLUMN batch_number integer NOT NULL DEFAULT 0;
