-- +goose Up
-- A Template is live until deleted_at; id tells the Templates a key named apart,
-- and the partial index frees the key at the soft delete. key is COLLATE "C":
-- byte order, the order of the GET /v1/templates cursor.
CREATE TABLE templates (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project         text COLLATE "C" NOT NULL REFERENCES projects (slug),
    key             text COLLATE "C" NOT NULL CHECK (key ~ '^[a-z0-9-]{1,64}$'),
    current_version int NOT NULL,
    created_at      timestamptz NOT NULL,
    deleted_at      timestamptz
);
CREATE UNIQUE INDEX templates_project_key ON templates (project, key) WHERE deleted_at IS NULL;

-- Versions are never deleted, and their numbering by (project, key) never restarts.
-- ponytail: filtro sem índice em content; índice GIN se um Project tiver milhares de Templates.
CREATE TABLE template_versions (
    project     text COLLATE "C" NOT NULL,
    key         text COLLATE "C" NOT NULL,
    version     int NOT NULL,
    template_id bigint NOT NULL REFERENCES templates (id),
    required    text[] NOT NULL DEFAULT '{}',
    content     jsonb NOT NULL,
    created_at  timestamptz NOT NULL,
    PRIMARY KEY (project, key, version)
);
CREATE INDEX template_versions_template_id_version ON template_versions (template_id, version);
