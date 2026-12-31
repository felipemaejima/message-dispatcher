-- One query per report type: the column comes from the enum, never from text
-- (docs/specs/delivery-reports.md#gravação). The first report wins by IS NULL.

-- name: RecordDelivered :execrows
UPDATE deliveries SET delivered_at = @reported_at
WHERE project = @project AND channel = @channel AND id = @id AND occurred_at = @occurred_at AND delivered_at IS NULL;

-- name: RecordBounced :execrows
UPDATE deliveries SET bounced_at = @reported_at
WHERE project = @project AND channel = @channel AND id = @id AND occurred_at = @occurred_at AND bounced_at IS NULL;

-- name: RecordComplained :execrows
UPDATE deliveries SET complained_at = @reported_at
WHERE project = @project AND channel = @channel AND id = @id AND occurred_at = @occurred_at AND complained_at IS NULL;

-- name: RecordRejected :execrows
UPDATE deliveries SET rejected_at = @reported_at
WHERE project = @project AND channel = @channel AND id = @id AND occurred_at = @occurred_at AND rejected_at IS NULL;
