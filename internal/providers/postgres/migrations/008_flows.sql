-- +goose Up
-- A Flow keeps its Template by the id of the live incarnation, which a cited
-- Template keeps: its DELETE waits on the key share a Flow's write takes, then
-- finds the Flow. key is COLLATE "C": byte order, the order of the GET /v1/flows
-- cursor. The (project, event) index serves the Flows an Event triggers.
CREATE TABLE flows (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project     text COLLATE "C" NOT NULL REFERENCES projects (slug),
    key         text COLLATE "C" NOT NULL CHECK (key ~ '^[a-z0-9-]{1,64}$'),
    event       text NOT NULL CHECK (event ~ '^[a-z0-9][a-z0-9._-]{0,127}$'),
    template_id bigint NOT NULL REFERENCES templates (id),
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL,
    CONSTRAINT flows_project_key UNIQUE (project, key)
);
CREATE INDEX flows_project_event ON flows (project, event);

-- The RESTRICT keeps a cited Group: a DELETE that loses the race to a Flow's
-- write fails here. The (project, group_key) index serves that check and the
-- refusal's read of the citing Flows.
CREATE TABLE flow_groups (
    flow_id   bigint NOT NULL REFERENCES flows (id) ON DELETE CASCADE,
    project   text COLLATE "C" NOT NULL,
    group_key text COLLATE "C" NOT NULL,
    PRIMARY KEY (flow_id, group_key),
    CONSTRAINT flow_groups_group FOREIGN KEY (project, group_key) REFERENCES groups (project, key) ON DELETE RESTRICT
);
CREATE INDEX flow_groups_project_group_key ON flow_groups (project, group_key);
