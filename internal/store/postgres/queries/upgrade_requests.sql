-- name: SetClusterAgentUpgrades :execrows
UPDATE clusters SET agent_upgrades = $1, agent_upgrades_epoch = $2, agent_upgrade_schematic_epoch = $3, agent_upgrade_kubernetes_epoch = $4, agent_upgrade_steps_epoch = $5, agent_upgrade_drain_holds_epoch = $6, agent_upgrade_checks_epoch = $7 WHERE id = $8;

-- name: InsertUpgradeRequest :exec
INSERT INTO upgrade_requests (id, cluster_id, kind, to_version, allow_pre_release, chosen_machines, workers_at_once, drain, drain_timeout_seconds, pause_after_first_worker, allow_two_control_planes, state, reason,
    cancel_requested, requested_by_kind, requested_by_id, canceled_by_kind, canceled_by_id, created_at, updated_at, sent_at, sent_epoch, started_at, heard_at, ended_at, machines, resume_asked, agent_ended, cancel_at,
    frozen_machines, resumed, takeover_sent, pause_held, schematic, schematic_override, revision, refused_because,
    pause_after_each_step, without_pauses, next_machine, next_part, manifests, handed_over_epoch, paused_for, pod_deletions, resume_picks, paused_at, accepted_findings, leave_manifests)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, $32, $33, $34, $35, $36, $37, $38, $39, $40, $41, $42, $43, $44, $45, $46, $47, $48, $49);

-- name: GetUpgradeRequest :one
SELECT * FROM upgrade_requests WHERE id = $1;

-- name: ListUpgradeRequests :many
SELECT * FROM upgrade_requests WHERE cluster_id = $1 ORDER BY created_at, id;

-- name: ListUpgradeRequestHeads :many
SELECT id, cluster_id, state, created_at, updated_at, sent_at, heard_at, resume_asked, cancel_requested, cancel_at, drain_timeout_seconds FROM upgrade_requests WHERE cluster_id = $1 ORDER BY created_at, id;

-- name: ListOpenUpgradeRequestsOfCluster :many
SELECT * FROM upgrade_requests WHERE cluster_id = $1 AND state IN ('pending', 'sent', 'running', 'paused') ORDER BY created_at, id;

-- name: LastTalosUpgradeEnd :one
SELECT ended_at FROM upgrade_requests
WHERE cluster_id = $1 AND kind = 'talos' AND started_at IS NOT NULL AND ended_at IS NOT NULL
ORDER BY ended_at DESC LIMIT 1;

-- name: ListOpenUpgradeRequests :many
SELECT * FROM upgrade_requests WHERE state IN ('pending', 'sent', 'running', 'paused') ORDER BY created_at, id;

-- name: ListHeldUpgradeRequestsOfCluster :many
SELECT * FROM upgrade_requests
WHERE cluster_id = sqlc.arg(cluster_id) AND state IN ('done', 'failed', 'canceled') AND agent_ended = FALSE AND started_at IS NOT NULL
    AND ended_at >= sqlc.arg(ended_since)
ORDER BY created_at, id;

-- name: UpdateUpgradeRequest :execrows
UPDATE upgrade_requests SET state = $1, reason = $2, cancel_requested = $3, canceled_by_kind = $4, canceled_by_id = $5, updated_at = $6, sent_at = $7, sent_epoch = $8, started_at = $9, heard_at = $10, ended_at = $11, machines = $12, resume_asked = $13, agent_ended = $14, cancel_at = $15,
    frozen_machines = $16, resumed = $17, takeover_sent = $18, pause_held = $19, revision = $20, refused_because = $21,
    pause_after_each_step = $22, without_pauses = $23, next_machine = $24, next_part = $25, manifests = $26, handed_over_epoch = $27, paused_for = $28, pod_deletions = $29, resume_picks = $30, paused_at = $31
WHERE id = $32;

-- name: DeleteUpgradeRequestsBeyond :many
DELETE FROM upgrade_requests AS d
WHERE d.cluster_id = sqlc.arg(cluster_id) AND d.state IN ('done', 'failed', 'canceled')
    AND (d.agent_ended OR d.started_at IS NULL OR d.ended_at IS NULL OR d.ended_at < sqlc.arg(held_since)) AND d.id NOT IN (
    SELECT k.id FROM upgrade_requests AS k WHERE k.cluster_id = sqlc.arg(cluster_id) ORDER BY k.created_at DESC, k.id DESC LIMIT sqlc.arg(keep))
RETURNING id;
