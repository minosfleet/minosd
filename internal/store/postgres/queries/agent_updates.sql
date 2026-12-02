-- name: SetAgentImage :exec
INSERT INTO agent_images (cluster_id, image, updates_epoch, said_at) VALUES ($1, $2, $3, $4)
ON CONFLICT (cluster_id) DO UPDATE SET image = excluded.image, updates_epoch = excluded.updates_epoch, said_at = excluded.said_at;

-- name: GetAgentImage :one
SELECT * FROM agent_images WHERE cluster_id = $1;

-- name: ListAgentImages :many
SELECT * FROM agent_images ORDER BY cluster_id;

-- name: InsertAgentUpdate :exec
INSERT INTO agent_updates (id, cluster_id, from_image, to_image, state, reason, requested_by_kind, requested_by_id,
    created_at, updated_at, sent_at, sent_epoch, patched_at, ended_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14);

-- name: GetAgentUpdate :one
SELECT * FROM agent_updates WHERE id = $1;

-- name: ListAgentUpdates :many
SELECT * FROM agent_updates WHERE cluster_id = $1 ORDER BY created_at, id;

-- name: ListOpenAgentUpdates :many
SELECT * FROM agent_updates WHERE state IN ('requested', 'sent') ORDER BY created_at, id;

-- name: ListOpenAgentUpdatesOfCluster :many
SELECT * FROM agent_updates WHERE cluster_id = $1 AND state IN ('requested', 'sent') ORDER BY created_at, id;

-- name: UpdateAgentUpdate :execrows
UPDATE agent_updates SET state = $1, reason = $2, updated_at = $3, sent_at = $4, sent_epoch = $5, patched_at = $6, ended_at = $7
WHERE id = $8;

-- name: DeleteAgentUpdatesBeyond :many
DELETE FROM agent_updates AS d
WHERE d.cluster_id = sqlc.arg(cluster_id) AND d.state IN ('done', 'refused', 'failed') AND d.id NOT IN (
    SELECT k.id FROM agent_updates AS k WHERE k.cluster_id = sqlc.arg(cluster_id) ORDER BY k.created_at DESC, k.id DESC LIMIT sqlc.arg(keep))
RETURNING id;
