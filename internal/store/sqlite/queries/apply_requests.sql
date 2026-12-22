-- name: SetClusterApply :execrows
UPDATE clusters SET apply_setting = ? WHERE id = ?;

-- name: SetClusterAgentMode :execrows
UPDATE clusters SET agent_mode = ?, agent_chooses = ?, agent_layers_epoch = ?, agent_removals_epoch = ?, agent_batches_epoch = ? WHERE id = ?;

-- name: InsertApplyRequest :exec
INSERT INTO apply_requests (id, cluster_id, intent_version, intent_digest, state, reason, cancel_requested,
    requested_by_kind, requested_by_id, canceled_by_kind, canceled_by_id, created_at, updated_at,
    sent_at, started_at, ended_at, heard_at, sent_epoch, agent_ended, machines, chosen_machines, paths_before, workers_at_once, acknowledged_warnings, shown,
    config_import_id, bound_reads, shown_values)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetApplyRequest :one
SELECT * FROM apply_requests WHERE id = ?;

-- name: ListApplyRequests :many
SELECT * FROM apply_requests WHERE cluster_id = ? ORDER BY created_at, id;

-- name: ListApplyRequestHeads :many
SELECT id, cluster_id, state, created_at, sent_at, heard_at FROM apply_requests WHERE cluster_id = ? ORDER BY created_at, id;

-- name: ListOpenApplyRequests :many
SELECT * FROM apply_requests WHERE state IN ('pending', 'sent', 'running') ORDER BY created_at, id;

-- name: UpdateApplyRequest :execrows
UPDATE apply_requests SET state = ?, reason = ?, cancel_requested = ?, canceled_by_kind = ?, canceled_by_id = ?,
    updated_at = ?, sent_at = ?, started_at = ?, ended_at = ?, heard_at = ?, sent_epoch = ?, agent_ended = ?, machines = ?
WHERE id = ?;

-- name: ListOpenApplyRequestsOfCluster :many
SELECT * FROM apply_requests WHERE cluster_id = ? AND state IN ('pending', 'sent', 'running') ORDER BY created_at, id;

-- name: DeleteApplyRequestsBeyond :many
DELETE FROM apply_requests AS d
WHERE d.cluster_id = sqlc.arg(cluster_id) AND d.state IN ('done', 'failed', 'canceled') AND d.id NOT IN (
    SELECT k.id FROM apply_requests AS k WHERE k.cluster_id = sqlc.arg(cluster_id) ORDER BY k.created_at DESC, k.id DESC LIMIT sqlc.arg(keep))
RETURNING id;
