ALTER TABLE campaigns ADD COLUMN gateway text NOT NULL DEFAULT 'devijoe'
    CHECK (gateway IN ('devijoe', 'kotz1k'));
