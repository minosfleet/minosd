-- The audit log has an insert and reads, and nothing else.

-- name: InsertAuditEvent :exec
INSERT INTO audit_events (id, time, actor_kind, actor_id, source_address, user_agent, action, resource_type, resource_id, request_id, outcome, status, reason)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetAuditEvent :one
SELECT * FROM audit_events WHERE id = ?;

-- The log is read a bounded number of entries at a time, in the order of
-- time and then of id, from the entry after (after_time, after_id).

-- name: ListAuditEventsOldestFirst :many
SELECT * FROM audit_events
WHERE time >= sqlc.arg(since) AND time < sqlc.arg(until)
  AND (time > sqlc.arg(after_time) OR (time = sqlc.arg(after_time) AND id > sqlc.arg(after_id)))
ORDER BY time, id
LIMIT sqlc.arg(max_rows);

-- name: ListAuditEventsNewestFirst :many
SELECT * FROM audit_events
WHERE time >= sqlc.arg(since) AND time < sqlc.arg(until)
  AND (time < sqlc.arg(after_time) OR (time = sqlc.arg(after_time) AND id > sqlc.arg(after_id)))
ORDER BY time DESC, id
LIMIT sqlc.arg(max_rows);

-- name: InsertOperation :exec
INSERT INTO operations (id, kind, target_type, target_id, state, created_at, updated_at, error)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetOperation :one
SELECT * FROM operations WHERE id = ?;

-- name: ListOperations :many
SELECT * FROM operations ORDER BY id;

-- name: ListOperationsInState :many
SELECT * FROM operations WHERE state = ? ORDER BY created_at, id;

-- name: UpdateOperation :execrows
UPDATE operations SET state = ?, updated_at = ?, error = ? WHERE id = ?;

-- name: DeleteFinishedOperationsBefore :execrows
DELETE FROM operations WHERE state IN ('succeeded', 'failed') AND updated_at < ?;

-- name: InsertIdempotencyKey :exec
INSERT INTO idempotency_keys (scope, key, request_hash, created_at, created_id, response)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (scope, key) DO UPDATE SET
    request_hash = excluded.request_hash,
    created_at = excluded.created_at,
    created_id = excluded.created_id,
    response = excluded.response;

-- name: GetIdempotencyKey :one
SELECT * FROM idempotency_keys WHERE scope = ? AND key = ?;

-- name: DeleteIdempotencyKeysBefore :execrows
DELETE FROM idempotency_keys WHERE created_at <= ?;

-- name: GetLease :one
SELECT * FROM leases WHERE name = ?;

-- name: PutLease :exec
INSERT INTO leases (name, holder, expires_at) VALUES (?, ?, ?)
ON CONFLICT (name) DO UPDATE SET holder = excluded.holder, expires_at = excluded.expires_at;

-- name: ReleaseLease :execrows
DELETE FROM leases WHERE name = ? AND holder = ?;

-- name: ListTableClasses :many
SELECT * FROM table_classes ORDER BY name;
