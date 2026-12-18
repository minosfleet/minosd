-- name: GetClusterDescription :one
SELECT * FROM cluster_descriptions WHERE cluster_id = ?;

-- name: PutClusterDescription :exec
INSERT INTO cluster_descriptions (cluster_id, id, file, files, version, saved_by_kind, saved_by_id, saved_at, created_at, etag)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (cluster_id) DO UPDATE SET
    id = excluded.id, file = excluded.file, files = excluded.files, version = excluded.version,
    saved_by_kind = excluded.saved_by_kind, saved_by_id = excluded.saved_by_id, saved_at = excluded.saved_at,
    created_at = excluded.created_at, etag = excluded.etag;

-- name: DeleteClusterDescription :execrows
DELETE FROM cluster_descriptions WHERE cluster_id = ?;

-- name: NextClusterDescriptionVersion :one
INSERT INTO cluster_description_versions (cluster_id, last_version) VALUES (?, 1)
ON CONFLICT (cluster_id) DO UPDATE SET last_version = cluster_description_versions.last_version + 1
RETURNING last_version;
