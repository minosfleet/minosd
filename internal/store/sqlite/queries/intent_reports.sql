-- name: PutIntentReport :exec
INSERT INTO intent_reports (machine_id, cluster_id, intent_version, intent_digest, talos_version, reported_at, paths, unnamed_extra, reached, values_digest)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (machine_id) DO UPDATE SET
    cluster_id = excluded.cluster_id, intent_version = excluded.intent_version, intent_digest = excluded.intent_digest,
    talos_version = excluded.talos_version, reported_at = excluded.reported_at, paths = excluded.paths,
    unnamed_extra = excluded.unnamed_extra, reached = excluded.reached,
    values_digest = excluded.values_digest;

-- name: GetIntentReport :one
SELECT * FROM intent_reports WHERE machine_id = ?;

-- name: ListIntentReports :many
SELECT * FROM intent_reports WHERE cluster_id = ? ORDER BY machine_id;

-- name: DeleteIntentReports :execrows
DELETE FROM intent_reports WHERE cluster_id = ?;

-- name: DeleteIntentReport :execrows
DELETE FROM intent_reports WHERE machine_id = ?;

-- name: PutIntentReportAside :exec
INSERT INTO intent_reports_aside (machine_id, cluster_id, intent_version, intent_digest, talos_version, reported_at, paths, unnamed_extra, reached, values_digest)
SELECT machine_id, cluster_id, intent_version, intent_digest, talos_version, reported_at, paths, unnamed_extra, reached, values_digest
FROM intent_reports WHERE intent_reports.machine_id = ?
ON CONFLICT (machine_id) DO UPDATE SET
    cluster_id = excluded.cluster_id, intent_version = excluded.intent_version, intent_digest = excluded.intent_digest,
    talos_version = excluded.talos_version, reported_at = excluded.reported_at, paths = excluded.paths,
    unnamed_extra = excluded.unnamed_extra, reached = excluded.reached,
    values_digest = excluded.values_digest;

-- name: GetIntentReportAside :one
SELECT * FROM intent_reports_aside WHERE machine_id = ?;

-- name: ListIntentReportsAside :many
SELECT * FROM intent_reports_aside WHERE cluster_id = ? ORDER BY machine_id;

-- name: DeleteIntentReportAside :execrows
DELETE FROM intent_reports_aside WHERE machine_id = ?;

-- name: DeleteIntentReportsAside :execrows
DELETE FROM intent_reports_aside WHERE cluster_id = ?;

-- name: PutIntentNotCompared :exec
INSERT INTO intent_not_compared (machine_id, cluster_id, intent_version, reason, since)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (machine_id) DO UPDATE SET
    cluster_id = excluded.cluster_id, intent_version = excluded.intent_version, reason = excluded.reason, since = excluded.since;

-- name: GetIntentNotCompared :one
SELECT * FROM intent_not_compared WHERE machine_id = ?;

-- name: ListIntentNotCompared :many
SELECT * FROM intent_not_compared WHERE cluster_id = ? ORDER BY machine_id;

-- name: DeleteIntentNotCompared :execrows
DELETE FROM intent_not_compared WHERE machine_id = ?;

-- name: DeleteIntentNotComparedOf :execrows
DELETE FROM intent_not_compared WHERE cluster_id = ?;
