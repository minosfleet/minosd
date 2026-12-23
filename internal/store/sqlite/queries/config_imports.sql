-- name: InsertConfigImport :exec
INSERT INTO config_imports (id, cluster_id, state, failure, machine_ids, machines, requested_by_kind, requested_by_id,
    created_at, read_at, expires_at, reading, sent_epoch, contract)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetConfigImport :one
SELECT * FROM config_imports WHERE cluster_id = ? AND id = ?;

-- name: ListConfigImports :many
SELECT id, cluster_id, state, failure, machine_ids, machines, requested_by_kind, requested_by_id,
    created_at, read_at, expires_at, sent_epoch, contract
FROM config_imports WHERE cluster_id = ? ORDER BY created_at, id;

-- name: ListOpenConfigImports :many
SELECT id, cluster_id, state, failure, machine_ids, machines, requested_by_kind, requested_by_id,
    created_at, read_at, expires_at, sent_epoch, contract
FROM config_imports WHERE state IN ('pending', 'reading') ORDER BY created_at, id;

-- name: UpdateConfigImport :execrows
UPDATE config_imports SET state = ?, failure = ?, machines = ?, read_at = ?, expires_at = ?, reading = ?, sent_epoch = ?
WHERE cluster_id = ? AND id = ?;

-- name: DeleteConfigImport :execrows
DELETE FROM config_imports WHERE cluster_id = ? AND id = ?;

-- name: ExpireConfigImports :execrows
UPDATE config_imports SET state = 'expired', reading = NULL
WHERE state = 'ready' AND expires_at <= ?;

-- name: DeleteConfigImportsBeyond :execrows
DELETE FROM config_imports
WHERE config_imports.cluster_id = sqlc.arg(cluster_id) AND config_imports.id NOT IN (
    SELECT kept.id FROM config_imports AS kept WHERE kept.cluster_id = sqlc.arg(cluster_id)
    ORDER BY kept.created_at DESC, kept.id DESC LIMIT sqlc.arg(keep));

-- name: SetClusterAgentConfigImport :execrows
UPDATE clusters SET agent_config_import_epoch = ?, agent_config_import = ? WHERE id = ?;

-- name: SetClusterAgentApplyReads :execrows
UPDATE clusters SET agent_apply_reads_epoch = ? WHERE id = ?;

-- name: SetClusterAgentIntentWhole :execrows
UPDATE clusters SET agent_intent_whole_epoch = ? WHERE id = ?;

-- name: SetClusterAgentIntentSettings :execrows
UPDATE clusters SET agent_intent_settings_epoch = ? WHERE id = ?;

-- name: SetClusterAgentIntentMatch :execrows
UPDATE clusters SET agent_intent_match_epoch = ? WHERE id = ?;

-- name: SetClusterAgentKubeCA :execrows
UPDATE clusters SET agent_kube_ca = sqlc.arg(ca) WHERE id = sqlc.arg(id) AND agent_kube_ca <> sqlc.arg(ca);

-- name: SetClusterAgentIntentMembers :execrows
UPDATE clusters SET agent_intent_members_epoch = ? WHERE id = ?;
