-- If a sender transaction is using deliveries, let the migration be retried
-- instead of queuing an exclusive request ahead of the worker.
LOCK TABLE deliveries IN SHARE ROW EXCLUSIVE MODE NOWAIT;

CREATE TABLE delivery_corrections (
    original_id bigint PRIMARY KEY REFERENCES deliveries(id) ON DELETE CASCADE,
    replacement_id bigint NOT NULL UNIQUE REFERENCES deliveries(id) ON DELETE CASCADE,
    CHECK (original_id <> replacement_id)
);
