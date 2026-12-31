-- +goose Up
-- What the Provider reports after accepting a Delivery
-- (docs/specs/delivery-reports.md#migration-011_delivery_reportssql), each
-- the first report of its type. Nullable without default: on the partitioned
-- parent only the catalog changes. No index, so the UPDATE stays HOT.
ALTER TABLE deliveries
    ADD COLUMN delivered_at timestamptz,
    ADD COLUMN bounced_at timestamptz,
    ADD COLUMN complained_at timestamptz,
    ADD COLUMN rejected_at timestamptz;
