-- name: InsertUpgradeCheck :exec
INSERT INTO upgrade_checks (id, cluster_id, kind, to_version, allow_pre_release, chosen_machines, state, failure, requested_by_kind, requested_by_id, created_at, checked_at, expires_at, answer, sent_epoch)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListUpgradeChecks :many
SELECT * FROM upgrade_checks WHERE cluster_id = ? ORDER BY created_at, id;

-- name: ListOpenUpgradeChecks :many
SELECT * FROM upgrade_checks WHERE state IN ('pending', 'checking') ORDER BY created_at, id;

-- name: UpdateUpgradeCheck :execrows
UPDATE upgrade_checks SET state = ?, failure = ?, checked_at = ?, expires_at = ?, answer = ?, sent_epoch = ?
WHERE cluster_id = ? AND id = ?;

-- name: DeleteUpgradeCheck :execrows
DELETE FROM upgrade_checks WHERE cluster_id = ? AND id = ?;

-- name: ExpireUpgradeChecks :execrows
UPDATE upgrade_checks SET state = 'expired', answer = NULL
WHERE state = 'ready' AND expires_at <= ?;

-- name: DeleteUpgradeChecksBeyond :execrows
DELETE FROM upgrade_checks
WHERE upgrade_checks.cluster_id = sqlc.arg(cluster_id) AND upgrade_checks.id NOT IN (
    SELECT kept.id FROM upgrade_checks AS kept WHERE kept.cluster_id = sqlc.arg(cluster_id)
    ORDER BY kept.created_at DESC, kept.id DESC LIMIT sqlc.arg(keep));
