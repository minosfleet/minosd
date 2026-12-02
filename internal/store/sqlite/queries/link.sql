-- name: InsertLinkBinding :exec
INSERT INTO link_bindings (binding, cluster_id, state, created_at, revoked_at)
VALUES (?, ?, 'pending', ?, NULL);

-- name: GetLinkBinding :one
SELECT * FROM link_bindings WHERE binding = ?;

-- name: GetCurrentLinkBinding :one
SELECT * FROM link_bindings WHERE cluster_id = ? AND state <> 'revoked';

-- name: ActivateLinkBinding :execrows
UPDATE link_bindings SET state = 'active' WHERE binding = ? AND state = 'pending';

-- name: RevokeLinkBindings :execrows
UPDATE link_bindings SET state = 'revoked', revoked_at = ? WHERE cluster_id = ? AND state <> 'revoked';

-- name: RaiseLinkStreamMark :exec
INSERT INTO link_stream_marks (binding, stream, mark) VALUES (?, ?, ?)
ON CONFLICT (binding, stream) DO UPDATE SET mark = MAX(link_stream_marks.mark, excluded.mark);

-- name: GetLinkStreamMark :one
SELECT mark FROM link_stream_marks WHERE binding = ? AND stream = ?;

-- name: GetLinkCA :one
SELECT fingerprint, certificate FROM link_ca WHERE id = 1;

-- name: InsertLinkCA :exec
INSERT INTO link_ca (id, fingerprint, certificate, recorded_at) VALUES (1, ?, ?, ?);

-- name: FillLinkCACertificate :execrows
UPDATE link_ca SET certificate = ? WHERE id = 1 AND fingerprint = ? AND certificate = '';

-- name: GetLinkSession :one
SELECT * FROM link_sessions WHERE cluster_id = ?;

-- name: OpenLinkSession :one
INSERT INTO link_sessions (cluster_id, epoch, binding, stream) VALUES (?, 1, ?, ?)
ON CONFLICT (cluster_id) DO UPDATE SET epoch = link_sessions.epoch + 1, binding = excluded.binding, stream = excluded.stream
RETURNING epoch;

-- name: GetLinkView :one
SELECT * FROM link_views WHERE cluster_id = ?;

-- name: PutLinkView :exec
INSERT INTO link_views (cluster_id, binding, stream, position, key_generation, snapshot, snapshot_as_of, snapshot_chunks, published_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (cluster_id) DO UPDATE SET binding = excluded.binding, stream = excluded.stream, position = excluded.position,
    key_generation = excluded.key_generation, snapshot = excluded.snapshot, snapshot_as_of = excluded.snapshot_as_of,
    snapshot_chunks = excluded.snapshot_chunks, published_at = excluded.published_at;

-- name: ListLinkViewObjects :many
SELECT * FROM link_view_objects WHERE cluster_id = ? ORDER BY machine;

-- name: DeleteLinkViewObjects :exec
DELETE FROM link_view_objects WHERE cluster_id = ?;

-- name: InsertLinkViewObjects :exec
INSERT INTO link_view_objects (cluster_id, machine, objects) VALUES (?, ?, ?);

-- name: InsertLinkGap :exec
INSERT INTO link_gaps (cluster_id, binding, from_stream, from_position, stream, position, reason, at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: DeleteLinkGapsBeyond :exec
DELETE FROM link_gaps
WHERE link_gaps.cluster_id = sqlc.arg(cluster_id) AND link_gaps.id NOT IN (
    SELECT kept.id FROM link_gaps AS kept WHERE kept.cluster_id = sqlc.arg(cluster_id)
    ORDER BY kept.id DESC LIMIT sqlc.arg(keep));

-- name: ListLinkGaps :many
SELECT * FROM link_gaps WHERE cluster_id = ? ORDER BY id;
