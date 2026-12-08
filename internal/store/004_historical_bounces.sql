SELECT id FROM send_schedule FOR UPDATE;

-- Earlier campaigns stored the provider diagnostic without the bounce classification.
-- Use only diagnostics that explicitly identify a permanent failure.
INSERT INTO recipient_suppressions (owner_id, address, reason, created_at)
SELECT c.owner_id, d.address, 'hard_bounce', min(d.updated_at)
FROM deliveries d JOIN campaigns c ON c.id = d.campaign_id
WHERE c.mode = 'postbox' AND d.status = 'bounced'
  AND (d.detail ~ '^5\.[0-9]+\.[0-9]+([[:space:]]|$)' OR d.detail LIKE 'Host or MX not found%')
GROUP BY c.owner_id, d.address
ON CONFLICT (owner_id, address) DO NOTHING;

UPDATE deliveries d SET status = 'excluded', exclusion_reason = block.reason, detail = '', updated_at = now()
FROM campaigns c
JOIN recipient_suppressions block ON block.owner_id = c.owner_id
WHERE c.id = d.campaign_id AND d.address = block.address AND d.status IN ('queued', 'retry');
