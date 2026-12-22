-- name: PutIntentReport :exec
INSERT INTO intent_reports (machine_id, cluster_id, intent_version, intent_digest, talos_version, reported_at, paths, unnamed_extra, reached, values_digest)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (machine_id) DO UPDATE SET
    cluster_id = excluded.cluster_id, intent_version = excluded.intent_version, intent_digest = excluded.intent_digest,
    talos_version = excluded.talos_version, reported_at = excluded.reported_at, paths = excluded.paths,
    unnamed_extra = excluded.unnamed_extra, reached = excluded.reached,
    values_digest = excluded.values_digest;

-- name: GetIntentReport :one
SELECT * FROM intent_reports WHERE machine_id = $1;

-- name: ListIntentReports :many
SELECT * FROM intent_reports WHERE cluster_id = $1 ORDER BY machine_id;

-- name: DeleteIntentReports :execrows
DELETE FROM intent_reports WHERE cluster_id = $1;

-- name: DeleteIntentReport :execrows
DELETE FROM intent_reports WHERE machine_id = $1;
