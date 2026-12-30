-- name: InsertLinkBinding :exec
INSERT INTO link_bindings (binding, cluster_id, state, created_at, revoked_at)
VALUES ($1, $2, 'pending', $3, NULL);

-- name: GetLinkBinding :one
SELECT * FROM link_bindings WHERE binding = $1;

-- name: GetCurrentLinkBinding :one
SELECT * FROM link_bindings WHERE cluster_id = $1 AND state <> 'revoked';

-- name: ActivateLinkBinding :execrows
UPDATE link_bindings SET state = 'active' WHERE binding = $1 AND state = 'pending';

-- name: RevokeLinkBindings :execrows
UPDATE link_bindings SET state = 'revoked', revoked_at = $1 WHERE cluster_id = $2 AND state <> 'revoked';

-- The agents of a cluster whose agents Talos runs: one binding for each.

-- name: InsertAgentBinding :exec
INSERT INTO link_bindings (binding, cluster_id, state, created_at, revoked_at, form, bound_by, machine_id)
VALUES ($1, $2, 'pending', $3, NULL, 'talosContainer', $4, $5);

-- name: ListLinkBindings :many
SELECT * FROM link_bindings WHERE cluster_id = $1 ORDER BY created_at, binding;

-- name: ActivateLinkBindingWithKey :execrows
-- The first key is the key of the first certificate, and is never changed
-- after: no other query changes it.
UPDATE link_bindings SET state = 'active', key_fingerprint = sqlc.arg(key_fingerprint), first_key_fingerprint = sqlc.arg(key_fingerprint),
    last_cert = sqlc.arg(last_cert), cert_not_before = sqlc.arg(cert_not_before), cert_not_after = sqlc.arg(cert_not_after)
WHERE binding = sqlc.arg(binding) AND state = 'pending';

-- name: RenewLinkBindingKey :execrows
UPDATE link_bindings SET prev_key_fingerprint = key_fingerprint, key_fingerprint = sqlc.arg(key_fingerprint),
    last_cert = sqlc.arg(last_cert), cert_not_before = sqlc.arg(cert_not_before), cert_not_after = sqlc.arg(cert_not_after)
WHERE binding = sqlc.arg(binding) AND state = 'active' AND key_fingerprint = sqlc.arg(presented)
    AND cert_not_before <= sqlc.arg(cert_not_before)
    AND (prev_key_fingerprint IS NULL OR prev_key_fingerprint <> sqlc.arg(key_fingerprint));

-- name: RestoreLinkBindingKey :execrows
UPDATE link_bindings SET prev_key_fingerprint = sqlc.arg(restored), key_fingerprint = sqlc.arg(key_fingerprint),
    last_cert = sqlc.arg(last_cert), cert_not_before = sqlc.arg(cert_not_before), cert_not_after = sqlc.arg(cert_not_after)
WHERE binding = sqlc.arg(binding) AND state = 'active' AND key_fingerprint = sqlc.arg(current)
    AND cert_not_before <= sqlc.arg(cert_not_before);

-- name: SetLinkBindingMachine :execrows
UPDATE link_bindings SET machine_id = $1 WHERE binding = $2 AND state <> 'revoked' AND machine_id IS NULL;

-- name: RevokeLinkBinding :execrows
UPDATE link_bindings SET state = 'revoked', revoked_at = $1 WHERE binding = $2 AND cluster_id = $3 AND state <> 'revoked';

-- name: PutLinkAgentStatus :execrows
INSERT INTO link_agent_status (binding, heard_at, mode, agent_version, agent_image, ready)
SELECT b.binding, sqlc.arg(heard_at)::BIGINT, sqlc.arg(mode)::TEXT, sqlc.arg(agent_version)::TEXT,
    sqlc.arg(agent_image)::TEXT, sqlc.arg(ready)::BOOLEAN
FROM link_bindings b WHERE b.binding = sqlc.arg(binding) AND b.state = 'active'
FOR SHARE OF b
ON CONFLICT (binding) DO UPDATE SET heard_at = excluded.heard_at, mode = excluded.mode, agent_version = excluded.agent_version,
    agent_image = excluded.agent_image, ready = excluded.ready
WHERE excluded.heard_at >= link_agent_status.heard_at;

-- name: ListLinkAgentStatus :many
SELECT s.* FROM link_agent_status s JOIN link_bindings b ON b.binding = s.binding
WHERE b.cluster_id = $1 ORDER BY s.binding;

-- name: RaiseLinkStreamMark :exec
INSERT INTO link_stream_marks (binding, stream, mark) VALUES ($1, $2, $3)
ON CONFLICT (binding, stream) DO UPDATE SET mark = GREATEST(link_stream_marks.mark, excluded.mark);

-- name: GetLinkStreamMark :one
SELECT mark FROM link_stream_marks WHERE binding = $1 AND stream = $2;

-- name: GetLinkCA :one
SELECT fingerprint, certificate FROM link_ca WHERE id = 1;

-- name: InsertLinkCA :exec
INSERT INTO link_ca (id, fingerprint, certificate, recorded_at) VALUES (1, $1, $2, $3);

-- name: FillLinkCACertificate :execrows
UPDATE link_ca SET certificate = $1 WHERE id = 1 AND fingerprint = $2 AND certificate = '';

-- name: GetLinkSession :one
SELECT * FROM link_sessions WHERE cluster_id = $1;

-- name: OpenLinkSession :one
INSERT INTO link_sessions (cluster_id, epoch, binding, stream) VALUES ($1, 1, $2, $3)
ON CONFLICT (cluster_id) DO UPDATE SET epoch = link_sessions.epoch + 1, binding = excluded.binding, stream = excluded.stream
RETURNING epoch;

-- name: GetLinkView :one
SELECT * FROM link_views WHERE cluster_id = $1;

-- name: PutLinkView :exec
INSERT INTO link_views (cluster_id, binding, stream, position, key_generation, snapshot, snapshot_as_of, snapshot_chunks, published_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (cluster_id) DO UPDATE SET binding = excluded.binding, stream = excluded.stream, position = excluded.position,
    key_generation = excluded.key_generation, snapshot = excluded.snapshot, snapshot_as_of = excluded.snapshot_as_of,
    snapshot_chunks = excluded.snapshot_chunks, published_at = excluded.published_at;

-- name: ListLinkViewObjects :many
SELECT * FROM link_view_objects WHERE cluster_id = $1 ORDER BY machine;

-- name: DeleteLinkViewObjects :exec
DELETE FROM link_view_objects WHERE cluster_id = $1;

-- name: InsertLinkViewObjects :exec
INSERT INTO link_view_objects (cluster_id, machine, objects) VALUES ($1, $2, $3);

-- name: InsertLinkGap :exec
INSERT INTO link_gaps (cluster_id, binding, from_stream, from_position, stream, position, reason, at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: DeleteLinkGapsBeyond :exec
DELETE FROM link_gaps
WHERE link_gaps.cluster_id = sqlc.arg(cluster_id) AND link_gaps.id NOT IN (
    SELECT kept.id FROM link_gaps AS kept WHERE kept.cluster_id = sqlc.arg(cluster_id)
    ORDER BY kept.id DESC LIMIT sqlc.arg(keep)::bigint);

-- name: ListLinkGaps :many
SELECT * FROM link_gaps WHERE cluster_id = $1 ORDER BY id;
