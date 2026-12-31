-- +goose Up
-- The Flow runs of each Event (docs/specs/flows.md#flow-runs), partitioned by
-- day like the rest of the history: the partitions come from the job of work.
-- name is the Event's, NULL in a Direct message.
ALTER TABLE publications ADD COLUMN name text;

CREATE TABLE flow_runs (
    id               uuid NOT NULL,
    occurred_at      timestamptz NOT NULL, -- the Publication's
    project          text COLLATE "C" NOT NULL,
    publication_id   uuid NOT NULL,
    flow_id          bigint NOT NULL,
    flow_key         text COLLATE "C" NOT NULL,
    template_key     text NOT NULL,
    template_version integer NOT NULL,
    status           text NOT NULL CHECK (status IN ('expanded', 'blocked')),
    reason           text,
    missing          text[],
    recipient_count  integer,
    created_at       timestamptz NOT NULL,
    updated_at       timestamptz NOT NULL,
    PRIMARY KEY (id, occurred_at)
) PARTITION BY RANGE (occurred_at);
CREATE INDEX flow_runs_publication ON flow_runs (project, publication_id);
