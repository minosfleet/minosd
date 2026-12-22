-- name: SetClusterApply :execrows
UPDATE clusters SET apply_setting = $1 WHERE id = $2;

-- name: SetClusterAgentMode :execrows
UPDATE clusters SET agent_mode = $1, agent_chooses = $2, agent_layers_epoch = $3, agent_removals_epoch = $4, agent_batches_epoch = $5 WHERE id = $6;

-- name: InsertApplyRequest :exec
INSERT INTO apply_requests (id, cluster_id, intent_version, intent_digest, state, reason, cancel_requested,
    requested_by_kind, requested_by_id, canceled_by_kind, canceled_by_id, created_at, updated_at,
    sent_at, started_at, ended_at, heard_at, sent_epoch, agent_ended, machines, chosen_machines, paths_before, workers_at_once, acknowledged_warnings, shown,
    config_import_id, bound_reads, shown_values)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28);

-- name: GetApplyRequest :one
SELECT * FROM apply_requests WHERE id = $1;

-- name: ListApplyRequests :many
SELECT * FROM apply_requests WHERE cluster_id = $1 ORDER BY created_at, id;

-- name: ListApplyRequestHeads :many
SELECT id, cluster_id, state, created_at, sent_at, heard_at FROM apply_requests WHERE cluster_id = $1 ORDER BY created_at, id;

-- name: ListOpenApplyRequests :many
SELECT * FROM apply_requests WHERE state IN ('pending', 'sent', 'running') ORDER BY created_at, id;

-- name: UpdateApplyRequest :execrows
UPDATE apply_requests SET state = $1, reason = $2, cancel_requested = $3, canceled_by_kind = $4, canceled_by_id = $5,
    updated_at = $6, sent_at = $7, started_at = $8, ended_at = $9, heard_at = $10, sent_epoch = $11, agent_ended = $12, machines = $13
WHERE id = $14;

-- name: ListOpenApplyRequestsOfCluster :many
SELECT * FROM apply_requests WHERE cluster_id = $1 AND state IN ('pending', 'sent', 'running') ORDER BY created_at, id;

-- name: DeleteApplyRequestsBeyond :many
DELETE FROM apply_requests AS d
WHERE d.cluster_id = sqlc.arg(cluster_id) AND d.state IN ('done', 'failed', 'canceled') AND d.id NOT IN (
    SELECT k.id FROM apply_requests AS k WHERE k.cluster_id = sqlc.arg(cluster_id) ORDER BY k.created_at DESC, k.id DESC LIMIT sqlc.arg(keep))
RETURNING id;
