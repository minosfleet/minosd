-- name: InsertNotification :one
INSERT INTO notifications (natural_key, at, cluster_id, kind, outcome, apply_request_id, upgrade_request_id, intent_version, upgrade_kind, from_version, to_version)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (natural_key) DO NOTHING
RETURNING seq;

-- name: DeleteNotificationsBeyond :exec
DELETE FROM notifications
WHERE notifications.seq NOT IN (
    SELECT kept.seq FROM notifications AS kept ORDER BY kept.seq DESC LIMIT sqlc.arg(keep));

-- name: DeleteClusterNotificationsBeyond :exec
DELETE FROM notifications
WHERE notifications.cluster_id = sqlc.arg(cluster_id) AND notifications.seq NOT IN (
    SELECT kept.seq FROM notifications AS kept WHERE kept.cluster_id = sqlc.arg(cluster_id)
    ORDER BY kept.seq DESC LIMIT sqlc.arg(keep));

-- name: ListNotifications :many
SELECT seq, natural_key, at, cluster_id, kind, outcome, apply_request_id, upgrade_request_id, intent_version, upgrade_kind, from_version, to_version
FROM notifications ORDER BY seq DESC;

-- name: GetUserNotificationReadMark :one
SELECT read_through FROM notification_read_marks WHERE user_id = ?;

-- name: GetTokenNotificationReadMark :one
SELECT read_through FROM notification_read_marks WHERE token_id = ?;

-- name: InsertNotificationReadMark :exec
INSERT INTO notification_read_marks (user_id, token_id, read_through) VALUES (?, ?, ?);

-- name: RaiseUserNotificationReadMark :exec
UPDATE notification_read_marks SET read_through = sqlc.arg(read_through)
WHERE user_id = sqlc.arg(user_id) AND read_through < sqlc.arg(read_through);

-- name: RaiseTokenNotificationReadMark :exec
UPDATE notification_read_marks SET read_through = sqlc.arg(read_through)
WHERE token_id = sqlc.arg(token_id) AND read_through < sqlc.arg(read_through);
