-- +goose Up
-- key and external_id are COLLATE "C": byte order, the order of the cursors of
-- GET /v1/groups and GET /v1/groups/{key}/members. The primary key of
-- group_members serves the read of a Group's members by keyset; the index on
-- (project, external_id), the cascade of a Recipient's deletion.
CREATE TABLE groups (
    project    text COLLATE "C" NOT NULL REFERENCES projects (slug),
    key        text COLLATE "C" NOT NULL CHECK (key ~ '^[a-z0-9-]{1,64}$'),
    created_at timestamptz NOT NULL,
    PRIMARY KEY (project, key)
);

CREATE TABLE group_members (
    project     text COLLATE "C" NOT NULL,
    group_key   text COLLATE "C" NOT NULL,
    external_id text COLLATE "C" NOT NULL,
    PRIMARY KEY (project, group_key, external_id),
    FOREIGN KEY (project, group_key) REFERENCES groups (project, key) ON DELETE CASCADE,
    FOREIGN KEY (project, external_id) REFERENCES recipients (project, external_id) ON DELETE CASCADE
);

CREATE INDEX group_members_project_external_id ON group_members (project, external_id);
