-- name: SetClusterAgentUpgrades :execrows
UPDATE clusters SET agent_upgrades = ?, agent_upgrades_epoch = ?, agent_upgrade_schematic_epoch = ?, agent_upgrade_kubernetes_epoch = ?, agent_upgrade_steps_epoch = ?, agent_upgrade_drain_holds_epoch = ?, agent_upgrade_checks_epoch = ? WHERE id = ?;

-- name: InsertUpgradeRequest :exec
INSERT INTO upgrade_requests (id, cluster_id, kind, to_version, allow_pre_release, chosen_machines, workers_at_once, drain, drain_timeout_seconds, pause_after_first_worker, allow_two_control_planes, state, reason,
    cancel_requested, requested_by_kind, requested_by_id, canceled_by_kind, canceled_by_id, created_at, updated_at, sent_at, sent_epoch, started_at, heard_at, ended_at, machines, resume_asked, agent_ended, cancel_at,
    frozen_machines, resumed, takeover_sent, pause_held, schematic, schematic_override, revision, refused_because,
    pause_after_each_step, without_pauses, next_machine, next_part, manifests, handed_over_epoch, paused_for, pod_deletions, resume_picks, paused_at, accepted_findings, leave_manifests)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetUpgradeRequest :one
SELECT * FROM upgrade_requests WHERE id = ?;

-- name: ListUpgradeRequests :many
SELECT * FROM upgrade_requests WHERE cluster_id = ? ORDER BY created_at, id;

-- name: ListUpgradeRequestHeads :many
SELECT id, cluster_id, state, created_at, updated_at, sent_at, heard_at, resume_asked, cancel_requested, cancel_at, drain_timeout_seconds FROM upgrade_requests WHERE cluster_id = ? ORDER BY created_at, id;

-- name: ListOpenUpgradeRequestsOfCluster :many
SELECT * FROM upgrade_requests WHERE cluster_id = ? AND state IN ('pending', 'sent', 'running', 'paused') ORDER BY created_at, id;

-- name: LastTalosUpgradeEnd :one
SELECT ended_at FROM upgrade_requests
WHERE cluster_id = ? AND kind = 'talos' AND started_at IS NOT NULL AND ended_at IS NOT NULL
ORDER BY ended_at DESC LIMIT 1;

-- name: ListOpenUpgradeRequests :many
SELECT * FROM upgrade_requests WHERE state IN ('pending', 'sent', 'running', 'paused') ORDER BY created_at, id;

-- name: ListHeldUpgradeRequestsOfCluster :many
SELECT * FROM upgrade_requests
WHERE cluster_id = sqlc.arg(cluster_id) AND state IN ('done', 'failed', 'canceled') AND agent_ended = FALSE AND started_at IS NOT NULL
    AND ended_at >= sqlc.arg(ended_since)
ORDER BY created_at, id;

-- name: UpdateUpgradeRequest :execrows
UPDATE upgrade_requests SET state = ?, reason = ?, cancel_requested = ?, canceled_by_kind = ?, canceled_by_id = ?, updated_at = ?, sent_at = ?, sent_epoch = ?, started_at = ?, heard_at = ?, ended_at = ?, machines = ?, resume_asked = ?, agent_ended = ?, cancel_at = ?,
    frozen_machines = ?, resumed = ?, takeover_sent = ?, pause_held = ?, revision = ?, refused_because = ?,
    pause_after_each_step = ?, without_pauses = ?, next_machine = ?, next_part = ?, manifests = ?, handed_over_epoch = ?, paused_for = ?, pod_deletions = ?, resume_picks = ?, paused_at = ?
WHERE id = ?;

-- name: DeleteUpgradeRequestsBeyond :many
DELETE FROM upgrade_requests AS d
WHERE d.cluster_id = sqlc.arg(cluster_id) AND d.state IN ('done', 'failed', 'canceled')
    AND (d.agent_ended OR d.started_at IS NULL OR d.ended_at IS NULL OR d.ended_at < sqlc.arg(held_since)) AND d.id NOT IN (
    SELECT k.id FROM upgrade_requests AS k WHERE k.cluster_id = sqlc.arg(cluster_id) ORDER BY k.created_at DESC, k.id DESC LIMIT sqlc.arg(keep))
RETURNING id;
