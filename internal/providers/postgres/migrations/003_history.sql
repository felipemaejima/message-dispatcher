-- +goose Up
-- The history (ADR 0005): outcomes, never content. Each table is partitioned by
-- day (UTC); the partitions come from the job of work, never from a migration,
-- and there is no DEFAULT partition: an occurred_at without one fails the write.
-- No FK between them, nor to projects: the retention drops partitions.
CREATE TABLE publications (
    project         text COLLATE "C" NOT NULL,
    id              uuid NOT NULL,
    occurred_at     timestamptz NOT NULL,
    type            text NOT NULL,
    recipient_count integer NOT NULL,
    received_at     timestamptz NOT NULL,
    PRIMARY KEY (project, id, occurred_at)
) PARTITION BY RANGE (occurred_at);

-- No index on status, so the UPDATE in place stays HOT.
CREATE TABLE deliveries (
    id                    uuid NOT NULL,
    occurred_at           timestamptz NOT NULL, -- the Publication's
    project               text COLLATE "C" NOT NULL,
    publication_id        uuid NOT NULL,
    channel               text NOT NULL,
    recipient_external_id text,
    address               text,
    status                text NOT NULL CHECK (status IN ('sending', 'retrying', 'sent', 'failed', 'skipped')),
    reason                text,
    attempt_count         integer NOT NULL,
    created_at            timestamptz NOT NULL,
    updated_at            timestamptz NOT NULL,
    PRIMARY KEY (id, occurred_at)
) PARTITION BY RANGE (occurred_at);
CREATE INDEX deliveries_publication ON deliveries (project, publication_id);
CREATE INDEX deliveries_recipient ON deliveries (project, recipient_external_id, occurred_at);
CREATE INDEX deliveries_period ON deliveries (project, occurred_at);

CREATE TABLE attempts (
    delivery_id         uuid NOT NULL,
    occurred_at         timestamptz NOT NULL, -- the Publication's
    number              integer NOT NULL,
    started_at          timestamptz NOT NULL,
    duration_ms         bigint,
    result              text NOT NULL,
    provider            text NOT NULL,
    provider_message_id text,
    http_status         integer,
    provider_code       text,
    error               text, -- the Provider's message, at most 1 KiB
    PRIMARY KEY (delivery_id, number, occurred_at)
) PARTITION BY RANGE (occurred_at);

-- By received_at: a missing or out-of-window occurred_at is a reason to reject.
CREATE TABLE rejected_publications (
    id             bigint GENERATED ALWAYS AS IDENTITY,
    project        text COLLATE "C" NOT NULL,
    received_at    timestamptz NOT NULL,
    publication_id uuid,
    reason         text NOT NULL,
    detail         jsonb,
    PRIMARY KEY (id, received_at)
) PARTITION BY RANGE (received_at);
CREATE INDEX rejected_publications_period ON rejected_publications (project, received_at);
