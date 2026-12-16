-- name: InsertCluster :exec
INSERT INTO clusters (id, name, description, labels, etag, created_at, attachment_state, attached_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: GetCluster :one
SELECT * FROM clusters WHERE id = $1;

-- name: GetClusterByName :one
SELECT * FROM clusters WHERE name = $1;

-- name: ListClusters :many
SELECT * FROM clusters ORDER BY id;

-- name: UpdateCluster :execrows
UPDATE clusters SET name = $1, description = $2, labels = $3, etag = $4 WHERE id = $5;

-- name: UpdateClusterAttachment :execrows
UPDATE clusters SET attachment_state = $1, attached_at = $2 WHERE id = $3;

-- name: DeleteCluster :execrows
DELETE FROM clusters WHERE id = $1;

-- name: InsertJoinToken :exec
INSERT INTO join_tokens (id, cluster_id, secret_hash, state, expires_at, created_at, used_at)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: GetJoinToken :one
SELECT * FROM join_tokens WHERE id = $1;

-- name: GetJoinTokenByHash :one
SELECT * FROM join_tokens WHERE secret_hash = $1;

-- name: ListJoinTokens :many
SELECT * FROM join_tokens WHERE cluster_id = $1 ORDER BY id;

-- name: UseJoinToken :execrows
UPDATE join_tokens SET state = 'used', used_at = $1 WHERE id = $2 AND state = 'active';

-- name: DeleteJoinToken :execrows
DELETE FROM join_tokens WHERE id = $1;

-- name: InsertAttachLink :exec
INSERT INTO attach_links (id, cluster_id, secret_hash, state, expires_at, created_at, created_by_kind, created_by_id, used_at, join_token_id, denied_fetches,
    claim_key, claimed_at, claim_host, claim_source, progress)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16);

-- name: GetAttachLink :one
SELECT * FROM attach_links WHERE id = $1;

-- name: GetAttachLinkByHash :one
SELECT * FROM attach_links WHERE secret_hash = $1;

-- name: ListAttachLinks :many
SELECT * FROM attach_links WHERE cluster_id = $1 ORDER BY id;

-- name: UseAttachLink :execrows
UPDATE attach_links SET state = 'used', used_at = $1, join_token_id = $2 WHERE id = $3 AND state = 'active';

-- name: DeleteAttachLink :execrows
DELETE FROM attach_links WHERE id = $1;

-- name: NoteDeniedAttachLinkFetch :execrows
UPDATE attach_links SET denied_fetches = denied_fetches + 1 WHERE id = $1 AND denied_fetches < $2;

-- name: ClaimAttachLink :execrows
UPDATE attach_links SET claim_key = $1, claimed_at = $2, claim_host = $3, claim_source = $4
WHERE id = $5 AND state = 'active' AND claim_key IS NULL;

-- name: SetAttachLinkProgress :execrows
UPDATE attach_links SET progress = $1 WHERE id = $2 AND claim_key IS NOT NULL;
