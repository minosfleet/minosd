-- name: UpsertClusterObserved :exec
INSERT INTO cluster_observed (cluster_id, last_seen_at, agent_version, observed)
VALUES ($1, $2, $3, $4)
ON CONFLICT (cluster_id) DO UPDATE SET
    last_seen_at = excluded.last_seen_at,
    agent_version = excluded.agent_version,
    observed = excluded.observed;

-- name: GetClusterObserved :one
SELECT * FROM cluster_observed WHERE cluster_id = $1;

-- name: ListClusterObserved :many
SELECT * FROM cluster_observed ORDER BY cluster_id;

-- name: UpsertMachine :exec
INSERT INTO machines (id, cluster_id, doc) VALUES ($1, $2, $3)
ON CONFLICT (id) DO UPDATE SET cluster_id = excluded.cluster_id, doc = excluded.doc;

-- name: GetMachine :one
SELECT * FROM machines WHERE id = $1;

-- name: ListMachines :many
SELECT * FROM machines ORDER BY id;

-- name: ListClusterMachines :many
SELECT * FROM machines WHERE cluster_id = $1 ORDER BY id;

-- name: DeleteMachine :execrows
DELETE FROM machines WHERE id = $1;

-- name: UpsertClusterHealth :exec
INSERT INTO cluster_health (cluster_id, doc) VALUES ($1, $2)
ON CONFLICT (cluster_id) DO UPDATE SET doc = excluded.doc;

-- name: GetClusterHealth :one
SELECT * FROM cluster_health WHERE cluster_id = $1;

-- name: UpsertClusterComponents :exec
INSERT INTO cluster_components (cluster_id, doc) VALUES ($1, $2)
ON CONFLICT (cluster_id) DO UPDATE SET doc = excluded.doc;

-- name: GetClusterComponents :one
SELECT * FROM cluster_components WHERE cluster_id = $1;

-- name: UpsertClusterSettings :exec
INSERT INTO cluster_settings (cluster_id, doc) VALUES ($1, $2)
ON CONFLICT (cluster_id) DO UPDATE SET doc = excluded.doc;

-- name: GetClusterSettings :one
SELECT * FROM cluster_settings WHERE cluster_id = $1;

-- name: InsertChange :exec
INSERT INTO changes (id, cluster_id, observed_at, doc) VALUES ($1, $2, $3, $4);

-- name: DeleteChangesBeyond :many
DELETE FROM changes
WHERE changes.cluster_id = sqlc.arg(cluster_id) AND changes.id NOT IN (
    SELECT kept.id FROM changes AS kept WHERE kept.cluster_id = sqlc.arg(cluster_id)
    ORDER BY kept.observed_at DESC, kept.id DESC LIMIT sqlc.arg(keep)::bigint)
RETURNING id;

-- name: GetChange :one
SELECT * FROM changes WHERE id = $1;

-- The changes of a cluster are read a bounded number at a time, in the order
-- of the time they were observed and then of id, from the change after
-- (after_time, after_id). The first bound on the time is what the index on
-- (cluster_id, observed_at) starts at.

-- name: ListClusterChangesOldestFirst :many
SELECT * FROM changes
WHERE cluster_id = sqlc.arg(cluster_id) AND observed_at >= sqlc.arg(after_time)
  AND (observed_at > sqlc.arg(after_time) OR id > sqlc.arg(after_id))
ORDER BY observed_at, id
LIMIT sqlc.arg(max_rows)::bigint;

-- name: ListClusterChangesNewestFirst :many
SELECT * FROM changes
WHERE cluster_id = sqlc.arg(cluster_id) AND observed_at <= sqlc.arg(after_time)
  AND (observed_at < sqlc.arg(after_time) OR id > sqlc.arg(after_id))
ORDER BY observed_at DESC, id
LIMIT sqlc.arg(max_rows)::bigint;

-- name: UpsertClusterReadFailure :exec
-- A word heard again keeps when the failure began.
INSERT INTO cluster_read_failures (cluster_id, reason, since, heard_at) VALUES ($1, $2, $3, $4)
ON CONFLICT (cluster_id) DO UPDATE SET reason = excluded.reason, heard_at = excluded.heard_at;

-- name: GetClusterReadFailure :one
SELECT * FROM cluster_read_failures WHERE cluster_id = $1;

-- name: ListClusterReadFailures :many
SELECT * FROM cluster_read_failures ORDER BY cluster_id;

-- name: DeleteClusterReadFailure :exec
DELETE FROM cluster_read_failures WHERE cluster_id = $1;

-- name: UpsertIntentMatch :exec
INSERT INTO cluster_intent_matches (layer_id, cluster_id, keys_digest, state, machines, heard_at) VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (layer_id) DO UPDATE SET keys_digest = excluded.keys_digest, state = excluded.state,
    machines = excluded.machines, heard_at = excluded.heard_at;

-- name: ListIntentMatches :many
SELECT * FROM cluster_intent_matches WHERE cluster_id = $1 ORDER BY layer_id;

-- name: UpsertIntentMemberMatch :exec
INSERT INTO cluster_intent_member_matches (cluster_id, member_id, keys_digest, state, machines, heard_at) VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (cluster_id, member_id) DO UPDATE SET keys_digest = excluded.keys_digest, state = excluded.state,
    machines = excluded.machines, heard_at = excluded.heard_at;

-- name: ListIntentMemberMatches :many
SELECT * FROM cluster_intent_member_matches WHERE cluster_id = $1 ORDER BY member_id;

-- name: DeleteIntentMemberMatch :execrows
DELETE FROM cluster_intent_member_matches WHERE cluster_id = $1 AND member_id = $2;
