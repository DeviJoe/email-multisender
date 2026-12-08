ALTER TABLE images
    ADD COLUMN storage_backend text NOT NULL DEFAULT 'postgres',
    ADD COLUMN byte_size integer,
    ALTER COLUMN bytes DROP NOT NULL,
    ADD CONSTRAINT image_storage_payload CHECK (
        (storage_backend = 'postgres' AND bytes IS NOT NULL AND byte_size IS NULL)
        OR (storage_backend IN ('filesystem', 's3') AND bytes IS NULL
            AND byte_size IS NOT NULL AND byte_size BETWEEN 1 AND 3145728)
    );

CREATE TABLE image_blob_cleanup (
    image_id uuid PRIMARY KEY,
    storage_backend text NOT NULL CHECK (storage_backend IN ('filesystem', 's3')),
    ready_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX image_blob_cleanup_ready_idx ON image_blob_cleanup (ready_at, image_id);
