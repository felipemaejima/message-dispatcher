-- +goose Up
-- external_id is COLLATE "C": byte order, the order of the GET /v1/recipients
-- cursor. Its check mirrors the domain rule: 1 to 255 characters, none of them
-- a control character (unicode.IsControl: U+0000-001F, U+007F-009F).
CREATE TABLE recipients (
    project     text COLLATE "C" NOT NULL REFERENCES projects (slug),
    external_id text COLLATE "C" NOT NULL
        CHECK (char_length(external_id) BETWEEN 1 AND 255 AND external_id !~ '[\x01-\x1f\x7f-\x9f]'),
    addresses   jsonb NOT NULL DEFAULT '{}',
    attributes  jsonb NOT NULL DEFAULT '{}',
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL,
    PRIMARY KEY (project, external_id)
);
