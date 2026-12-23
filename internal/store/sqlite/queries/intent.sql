-- name: GetClusterIntent :one
SELECT * FROM cluster_intents WHERE cluster_id = ?;

-- name: PutClusterIntent :exec
INSERT INTO cluster_intents (cluster_id, id, patches, version, digest, saved_by_kind, saved_by_id, saved_at, created_at, etag, removals, form, machine_ids, contract, members, covers_by)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, coalesce(nullif(CAST(sqlc.arg(form) AS TEXT), ''), 'patches'), sqlc.narg(machine_ids), sqlc.arg(contract), coalesce(nullif(CAST(sqlc.arg(members) AS TEXT), ''), '[]'), coalesce(nullif(CAST(sqlc.arg(covers_by) AS TEXT), ''), 'import'))
ON CONFLICT (cluster_id) DO UPDATE SET
    id = excluded.id, patches = excluded.patches, version = excluded.version, digest = excluded.digest,
    saved_by_kind = excluded.saved_by_kind, saved_by_id = excluded.saved_by_id, saved_at = excluded.saved_at,
    created_at = excluded.created_at, etag = excluded.etag, removals = excluded.removals, form = excluded.form,
    machine_ids = excluded.machine_ids, contract = excluded.contract, members = excluded.members, covers_by = excluded.covers_by;

-- name: DeleteClusterIntent :execrows
DELETE FROM cluster_intents WHERE cluster_id = ?;

-- name: NextClusterIntentVersion :one
INSERT INTO cluster_intent_versions (cluster_id, last_version) VALUES (?, 1)
ON CONFLICT (cluster_id) DO UPDATE SET last_version = cluster_intent_versions.last_version + 1
RETURNING last_version;

-- name: InsertClusterIntentHistory :exec
INSERT INTO cluster_intent_history (cluster_id, version, patches, digest, saved_by_kind, saved_by_id, saved_at, layers, removals, form, machine_ids, contract, members, covers_by)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, coalesce(nullif(CAST(sqlc.arg(form) AS TEXT), ''), 'patches'), sqlc.narg(machine_ids), sqlc.arg(contract), coalesce(nullif(CAST(sqlc.arg(members) AS TEXT), ''), '[]'), coalesce(nullif(CAST(sqlc.arg(covers_by) AS TEXT), ''), 'import'))
ON CONFLICT (cluster_id, version) DO NOTHING;

-- name: DeleteClusterIntentHistoryBeyond :execrows
DELETE FROM cluster_intent_history
WHERE cluster_intent_history.cluster_id = sqlc.arg(cluster_id) AND cluster_intent_history.version NOT IN (
    SELECT kept.version FROM cluster_intent_history AS kept WHERE kept.cluster_id = sqlc.arg(cluster_id)
    ORDER BY kept.version DESC LIMIT sqlc.arg(keep))
AND cluster_intent_history.version NOT IN (
    SELECT held.intent_version FROM apply_requests AS held
    WHERE held.cluster_id = sqlc.arg(cluster_id) AND (held.state = 'done' OR held.machines LIKE '%"state":"confirmed"%')
    GROUP BY held.intent_version ORDER BY MAX(held.created_at) DESC, held.intent_version DESC LIMIT sqlc.arg(keep_held))
AND cluster_intent_history.version NOT IN (
    SELECT imported.version FROM cluster_intent_history AS imported
    WHERE imported.cluster_id = sqlc.arg(cluster_id) AND imported.machines_held = 1
    ORDER BY imported.version DESC LIMIT sqlc.arg(keep_held));

-- name: MarkClusterIntentVersionHeld :execrows
UPDATE cluster_intent_history SET machines_held = 1 WHERE cluster_id = ? AND version = ?;

-- name: HeldClusterIntentVersionBefore :one
SELECT CAST(coalesce(MAX(version), 0) AS INTEGER) AS version FROM cluster_intent_history
WHERE cluster_id = sqlc.arg(cluster_id) AND machines_held = 1 AND version < sqlc.arg(before);

-- name: GetClusterIntentHistory :one
SELECT * FROM cluster_intent_history WHERE cluster_id = ? AND version = ?;

-- name: ListClusterIntentHistory :many
SELECT cluster_id, version, digest, saved_by_kind, saved_by_id, saved_at, form, contract
FROM cluster_intent_history WHERE cluster_id = ? ORDER BY version;

-- name: PutClusterIntentLayer :exec
INSERT INTO cluster_intent_layers (id, cluster_id, target, patches, position, saved_by_kind, saved_by_id, saved_at, etag, removals)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    target = excluded.target, patches = excluded.patches, position = excluded.position,
    saved_by_kind = excluded.saved_by_kind, saved_by_id = excluded.saved_by_id, saved_at = excluded.saved_at,
    etag = excluded.etag, removals = excluded.removals
WHERE cluster_intent_layers.cluster_id = excluded.cluster_id;

-- name: GetClusterIntentLayer :one
SELECT * FROM cluster_intent_layers WHERE cluster_id = ? AND id = ?;

-- name: ListClusterIntentLayers :many
SELECT * FROM cluster_intent_layers WHERE cluster_id = ? ORDER BY id;

-- name: DeleteClusterIntentLayer :execrows
DELETE FROM cluster_intent_layers WHERE cluster_id = ? AND id = ?;

-- name: DeleteClusterIntentLayers :execrows
DELETE FROM cluster_intent_layers WHERE cluster_id = ?;
