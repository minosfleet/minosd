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

-- name: PutIntentReportAside :exec
INSERT INTO intent_reports_aside (machine_id, cluster_id, intent_version, intent_digest, talos_version, reported_at, paths, unnamed_extra, reached, values_digest)
SELECT machine_id, cluster_id, intent_version, intent_digest, talos_version, reported_at, paths, unnamed_extra, reached, values_digest
FROM intent_reports WHERE intent_reports.machine_id = $1
ON CONFLICT (machine_id) DO UPDATE SET
    cluster_id = excluded.cluster_id, intent_version = excluded.intent_version, intent_digest = excluded.intent_digest,
    talos_version = excluded.talos_version, reported_at = excluded.reported_at, paths = excluded.paths,
    unnamed_extra = excluded.unnamed_extra, reached = excluded.reached,
    values_digest = excluded.values_digest;

-- name: GetIntentReportAside :one
SELECT * FROM intent_reports_aside WHERE machine_id = $1;

-- name: ListIntentReportsAside :many
SELECT * FROM intent_reports_aside WHERE cluster_id = $1 ORDER BY machine_id;

-- name: DeleteIntentReportAside :execrows
DELETE FROM intent_reports_aside WHERE machine_id = $1;

-- name: DeleteIntentReportsAside :execrows
DELETE FROM intent_reports_aside WHERE cluster_id = $1;

-- name: PutIntentNotCompared :exec
INSERT INTO intent_not_compared (machine_id, cluster_id, intent_version, reason, since)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (machine_id) DO UPDATE SET
    cluster_id = excluded.cluster_id, intent_version = excluded.intent_version, reason = excluded.reason, since = excluded.since;

-- name: GetIntentNotCompared :one
SELECT * FROM intent_not_compared WHERE machine_id = $1;

-- name: ListIntentNotCompared :many
SELECT * FROM intent_not_compared WHERE cluster_id = $1 ORDER BY machine_id;

-- name: DeleteIntentNotCompared :execrows
DELETE FROM intent_not_compared WHERE machine_id = $1;

-- name: DeleteIntentNotComparedOf :execrows
DELETE FROM intent_not_compared WHERE cluster_id = $1;
