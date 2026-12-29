-- +goose Up
-- The Idempotency-Key of POST /v1/direct-messages (spec delivery-guarantees):
-- the stamp a key published, for 24 h, never the body. locked_until is the lock
-- of the request publishing it, NULL when free; the partition job deletes the
-- rows older than 24 h.
CREATE TABLE idempotency_keys (
    project        text COLLATE "C" NOT NULL REFERENCES projects (slug),
    key            text NOT NULL,
    fingerprint    bytea NOT NULL, -- SHA-256 of the route's type, a NUL and the raw body
    publication_id uuid NOT NULL,
    occurred_at    timestamptz NOT NULL,
    locked_until   timestamptz,
    created_at     timestamptz NOT NULL,
    PRIMARY KEY (project, key)
);
CREATE INDEX idempotency_keys_created_at ON idempotency_keys (created_at);
