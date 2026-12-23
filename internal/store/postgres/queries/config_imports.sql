-- name: InsertConfigImport :exec
INSERT INTO config_imports (id, cluster_id, state, failure, machine_ids, machines, requested_by_kind, requested_by_id,
    created_at, read_at, expires_at, reading, sent_epoch, contract)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14);

-- name: GetConfigImport :one
SELECT * FROM config_imports WHERE cluster_id = $1 AND id = $2;

-- name: ListConfigImports :many
SELECT id, cluster_id, state, failure, machine_ids, machines, requested_by_kind, requested_by_id,
    created_at, read_at, expires_at, sent_epoch, contract
FROM config_imports WHERE cluster_id = $1 ORDER BY created_at, id;

-- name: ListOpenConfigImports :many
SELECT id, cluster_id, state, failure, machine_ids, machines, requested_by_kind, requested_by_id,
    created_at, read_at, expires_at, sent_epoch, contract
FROM config_imports WHERE state IN ('pending', 'reading') ORDER BY created_at, id;

-- name: UpdateConfigImport :execrows
UPDATE config_imports SET state = $1, failure = $2, machines = $3, read_at = $4, expires_at = $5, reading = $6, sent_epoch = $7
WHERE cluster_id = $8 AND id = $9;

-- name: DeleteConfigImport :execrows
DELETE FROM config_imports WHERE cluster_id = $1 AND id = $2;

-- name: ExpireConfigImports :execrows
UPDATE config_imports SET state = 'expired', reading = NULL
WHERE state = 'ready' AND expires_at <= $1;

-- name: DeleteConfigImportsBeyond :execrows
DELETE FROM config_imports
WHERE config_imports.cluster_id = sqlc.arg(cluster_id) AND config_imports.id NOT IN (
    SELECT kept.id FROM config_imports AS kept WHERE kept.cluster_id = sqlc.arg(cluster_id)
    ORDER BY kept.created_at DESC, kept.id DESC LIMIT sqlc.arg(keep));

-- name: SetClusterAgentConfigImport :execrows
UPDATE clusters SET agent_config_import_epoch = $1, agent_config_import = $2 WHERE id = $3;

-- name: SetClusterAgentApplyReads :execrows
UPDATE clusters SET agent_apply_reads_epoch = $1 WHERE id = $2;

-- name: SetClusterAgentIntentWhole :execrows
UPDATE clusters SET agent_intent_whole_epoch = $1 WHERE id = $2;

-- name: SetClusterAgentIntentSettings :execrows
UPDATE clusters SET agent_intent_settings_epoch = $1 WHERE id = $2;

-- name: SetClusterAgentIntentMatch :execrows
UPDATE clusters SET agent_intent_match_epoch = $1 WHERE id = $2;

-- name: SetClusterAgentKubeCA :execrows
UPDATE clusters SET agent_kube_ca = sqlc.arg(ca) WHERE id = sqlc.arg(id) AND agent_kube_ca <> sqlc.arg(ca);

-- name: SetClusterAgentIntentMembers :execrows
UPDATE clusters SET agent_intent_members_epoch = $1 WHERE id = $2;
