-- +goose Up
-- slug and the columns referencing it are COLLATE "C": byte order, the order of
-- the GET /v1/projects cursor whatever the database's collation, by the index.
CREATE TABLE projects (
    slug       text COLLATE "C" PRIMARY KEY CHECK (slug ~ '^[a-z0-9-]{1,64}$'),
    created_at timestamptz NOT NULL DEFAULT now()
);

-- A row with neither project nor scope is an Instance key; with both, a Project key.
CREATE TABLE keys (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project    text COLLATE "C" REFERENCES projects (slug),
    scope      text CHECK (scope IN ('publish', 'manage', 'admin')),
    prefix     text NOT NULL,
    hash       bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz,
    CHECK ((project IS NULL) = (scope IS NULL))
);

CREATE TABLE audit_log (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project       text COLLATE "C" NOT NULL REFERENCES projects (slug),
    occurred_at   timestamptz NOT NULL DEFAULT now(),
    actor_type    text NOT NULL CHECK (actor_type IN ('instance_key', 'project_key')),
    actor_id      uuid NOT NULL,
    action        text NOT NULL,
    resource_type text NOT NULL,
    resource_id   text NOT NULL,
    before        jsonb,
    after         jsonb
);

CREATE INDEX audit_log_project_occurred_at_id ON audit_log (project, occurred_at, id);
