ALTER TABLE accounts ADD COLUMN default_gateway text NOT NULL DEFAULT 'devijoe'
    CHECK (default_gateway IN ('devijoe', 'kotz1k'));
