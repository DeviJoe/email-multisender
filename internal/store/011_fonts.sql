CREATE TABLE editor_fonts (
    id uuid PRIMARY KEY,
    owner_id bigint NOT NULL REFERENCES accounts ON DELETE CASCADE,
    name text NOT NULL,
    media_type text NOT NULL CHECK (media_type IN ('font/woff2', 'font/woff', 'font/ttf', 'font/otf')),
    bytes bytea NOT NULL CHECK (octet_length(bytes) BETWEEN 1 AND 2097152),
    digest bytea NOT NULL CHECK (octet_length(digest) = 32),
    published boolean NOT NULL DEFAULT false,
    UNIQUE (owner_id, digest)
);
