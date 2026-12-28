-- +goose Up
-- name is COLLATE "C": byte order, the order of the GET /v1/channels cursor.
-- credentials is the AES-256-GCM blob (nonce, ciphertext, tag), never the JSON.
CREATE TABLE channels (
    project                text COLLATE "C" NOT NULL REFERENCES projects (slug),
    name                   text COLLATE "C" NOT NULL CHECK (name ~ '^[a-z0-9-]{1,64}$'),
    provider               text NOT NULL,
    address_label          text NOT NULL CHECK (address_label ~ '^[a-z][a-z0-9_]{0,63}$'),
    settings               jsonb NOT NULL,
    credentials            bytea NOT NULL,
    rate_limit             double precision CHECK (rate_limit > 0),
    credentials_updated_at timestamptz NOT NULL,
    created_at             timestamptz NOT NULL,
    updated_at             timestamptz NOT NULL,
    PRIMARY KEY (project, name)
);
