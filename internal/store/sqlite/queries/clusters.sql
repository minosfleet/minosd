-- name: InsertCluster :exec
INSERT INTO clusters (id, name, description, labels, etag, created_at, attachment_state, attached_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetCluster :one
SELECT * FROM clusters WHERE id = ?;

-- name: GetClusterByName :one
SELECT * FROM clusters WHERE name = ?;

-- name: ListClusters :many
SELECT * FROM clusters ORDER BY id;

-- name: UpdateCluster :execrows
UPDATE clusters SET name = ?, description = ?, labels = ?, etag = ? WHERE id = ?;

-- name: UpdateClusterAttachment :execrows
UPDATE clusters SET attachment_state = ?, attached_at = ? WHERE id = ?;

-- name: DeleteCluster :execrows
DELETE FROM clusters WHERE id = ?;

-- name: InsertJoinToken :exec
INSERT INTO join_tokens (id, cluster_id, secret_hash, state, expires_at, created_at, used_at)
VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: GetJoinToken :one
SELECT * FROM join_tokens WHERE id = ?;

-- name: GetJoinTokenByHash :one
SELECT * FROM join_tokens WHERE secret_hash = ?;

-- name: ListJoinTokens :many
SELECT * FROM join_tokens WHERE cluster_id = ? ORDER BY id;

-- name: UseJoinToken :execrows
UPDATE join_tokens SET state = 'used', used_at = ? WHERE id = ? AND state = 'active';

-- name: DeleteJoinToken :execrows
DELETE FROM join_tokens WHERE id = ?;

-- name: InsertAttachLink :exec
INSERT INTO attach_links (id, cluster_id, secret_hash, state, expires_at, created_at, created_by_kind, created_by_id, used_at, join_token_id, denied_fetches,
    claim_key, claimed_at, claim_host, claim_source, progress)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetAttachLink :one
SELECT * FROM attach_links WHERE id = ?;

-- name: GetAttachLinkByHash :one
SELECT * FROM attach_links WHERE secret_hash = ?;

-- name: ListAttachLinks :many
SELECT * FROM attach_links WHERE cluster_id = ? ORDER BY id;

-- name: UseAttachLink :execrows
UPDATE attach_links SET state = 'used', used_at = ?, join_token_id = ? WHERE id = ? AND state = 'active';

-- name: DeleteAttachLink :execrows
DELETE FROM attach_links WHERE id = ?;

-- name: NoteDeniedAttachLinkFetch :execrows
UPDATE attach_links SET denied_fetches = denied_fetches + 1 WHERE id = ? AND denied_fetches < ?;

-- name: ClaimAttachLink :execrows
UPDATE attach_links SET claim_key = ?, claimed_at = ?, claim_host = ?, claim_source = ?
WHERE id = ? AND state = 'active' AND claim_key IS NULL;

-- name: SetAttachLinkProgress :execrows
UPDATE attach_links SET progress = ? WHERE id = ? AND claim_key IS NOT NULL;
