-- name: GetClusterDescription :one
SELECT * FROM cluster_descriptions WHERE cluster_id = $1;

-- name: PutClusterDescription :exec
INSERT INTO cluster_descriptions (cluster_id, id, file, files, version, saved_by_kind, saved_by_id, saved_at, created_at, etag)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (cluster_id) DO UPDATE SET
    id = excluded.id, file = excluded.file, files = excluded.files, version = excluded.version,
    saved_by_kind = excluded.saved_by_kind, saved_by_id = excluded.saved_by_id, saved_at = excluded.saved_at,
    created_at = excluded.created_at, etag = excluded.etag;

-- name: DeleteClusterDescription :execrows
DELETE FROM cluster_descriptions WHERE cluster_id = $1;

-- name: NextClusterDescriptionVersion :one
INSERT INTO cluster_description_versions (cluster_id, last_version) VALUES ($1, 1)
ON CONFLICT (cluster_id) DO UPDATE SET last_version = cluster_description_versions.last_version + 1
RETURNING last_version;

-- name: GetClusterLead :one
SELECT * FROM cluster_leads WHERE cluster_id = $1;

-- name: PutClusterLead :exec
INSERT INTO cluster_leads (cluster_id, lead_by, state, source, token_id, changed_by_kind, changed_by_id, changed_at, etag,
    offer_at, offer_differences, offer_fingerprint, taken_fingerprint, offer_reference)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
ON CONFLICT (cluster_id) DO UPDATE SET
    lead_by = excluded.lead_by, state = excluded.state, source = excluded.source, token_id = excluded.token_id,
    changed_by_kind = excluded.changed_by_kind, changed_by_id = excluded.changed_by_id,
    changed_at = excluded.changed_at, etag = excluded.etag,
    offer_at = excluded.offer_at, offer_differences = excluded.offer_differences,
    offer_fingerprint = excluded.offer_fingerprint, taken_fingerprint = excluded.taken_fingerprint,
    offer_reference = excluded.offer_reference;
