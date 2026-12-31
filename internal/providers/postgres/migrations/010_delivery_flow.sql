-- +goose Up
-- The Flow and the Template version of a flow_batch's Delivery
-- (docs/specs/flows.md#migrations), NULL in a Direct message. The key comes
-- from the lot, so a Delivery skipped by flow_deleted has it too. No index:
-- the filter flow narrows within (project, period), as the others.
ALTER TABLE deliveries
    ADD COLUMN flow_id bigint,
    ADD COLUMN flow_key text COLLATE "C",
    ADD COLUMN template_key text,
    ADD COLUMN template_version integer;
