-- name: InsertUser :exec
INSERT INTO users (id, issuer, subject, display_name, email, disabled, etag, created_at, last_sign_in_at, groups_claim, groups_dropped, groups_read_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12);

-- name: GetUser :one
SELECT * FROM users WHERE id = $1;

-- name: GetUserByIdentity :one
SELECT * FROM users WHERE issuer = $1 AND subject = $2;

-- name: ListUsers :many
SELECT * FROM users ORDER BY id;

-- name: UpdateUser :execrows
UPDATE users SET display_name = $1, disabled = $2, etag = $3 WHERE id = $4;

-- name: UpdateUserSignIn :execrows
UPDATE users SET email = $1, last_sign_in_at = $2, groups_claim = $3, groups_dropped = $4, groups_read_at = $5 WHERE id = $6;

-- name: UpdateUserGroupsRead :execrows
UPDATE users SET groups_read_at = $1, groups_claim = $2, groups_dropped = $3 WHERE id = $4;

-- name: DeleteUser :execrows
DELETE FROM users WHERE id = $1;

-- name: DeleteUserGroups :exec
DELETE FROM user_groups WHERE user_id = $1;

-- name: InsertUserGroup :exec
INSERT INTO user_groups (user_id, group_name) VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: ListUserGroups :many
SELECT group_name FROM user_groups WHERE user_id = $1 ORDER BY group_name;

-- name: ListAllUserGroups :many
SELECT user_id, group_name FROM user_groups ORDER BY group_name, user_id;

-- name: InsertRoleBinding :exec
INSERT INTO role_bindings (id, subject_kind, subject_id, role, scope, cluster_ids, etag, created_at, cluster_labels)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: GetRoleBinding :one
SELECT * FROM role_bindings WHERE id = $1;

-- name: ListRoleBindings :many
SELECT * FROM role_bindings ORDER BY id;

-- name: ListRoleBindingsOfSubject :many
SELECT * FROM role_bindings WHERE subject_kind = $1 AND subject_id = $2 ORDER BY id;

-- name: UpdateRoleBinding :execrows
UPDATE role_bindings SET role = $1, scope = $2, cluster_ids = $3, cluster_labels = $4, etag = $5 WHERE id = $6;

-- name: DeleteRoleBinding :execrows
DELETE FROM role_bindings WHERE id = $1;

-- name: InsertToken :exec
INSERT INTO tokens (id, secret_hash, description, role, scope, cluster_ids, expires_at, created_at, created_by, last_used_at, kind, limited_to)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12);

-- name: GetToken :one
SELECT * FROM tokens WHERE id = $1;

-- name: GetTokenByHash :one
SELECT * FROM tokens WHERE secret_hash = $1;

-- name: ListTokens :many
SELECT * FROM tokens ORDER BY id;

-- name: ListTokensOfUser :many
SELECT * FROM tokens WHERE created_by = $1 ORDER BY id;

-- name: TouchToken :execrows
UPDATE tokens SET last_used_at = $1 WHERE id = $2;

-- name: DeleteToken :execrows
DELETE FROM tokens WHERE id = $1;

-- name: DeleteExpiredLoginTokens :many
DELETE FROM tokens WHERE kind = 'login' AND expires_at <= sqlc.arg(now) RETURNING id;

-- name: InsertSession :exec
INSERT INTO sessions (id, secret_hash, user_id, created_at, expires_at, last_seen_at)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: GetSessionByHash :one
SELECT * FROM sessions WHERE secret_hash = $1;

-- name: ListSessionsOfUser :many
SELECT * FROM sessions WHERE user_id = $1 ORDER BY id;

-- name: TouchSession :execrows
UPDATE sessions SET last_seen_at = $1 WHERE id = $2;

-- name: DeleteSession :execrows
DELETE FROM sessions WHERE id = $1;

-- name: DeleteSessionsOfUser :execrows
DELETE FROM sessions WHERE user_id = $1;

-- name: DeleteExpiredSessions :execrows
DELETE FROM sessions WHERE expires_at <= sqlc.arg(now) OR last_seen_at <= sqlc.arg(idle_before);
