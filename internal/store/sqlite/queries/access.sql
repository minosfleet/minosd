-- name: InsertUser :exec
INSERT INTO users (id, issuer, subject, display_name, email, disabled, etag, created_at, last_sign_in_at, groups_claim, groups_dropped, groups_read_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetUser :one
SELECT * FROM users WHERE id = ?;

-- name: GetUserByIdentity :one
SELECT * FROM users WHERE issuer = ? AND subject = ?;

-- name: ListUsers :many
SELECT * FROM users ORDER BY id;

-- name: UpdateUser :execrows
UPDATE users SET display_name = ?, disabled = ?, etag = ? WHERE id = ?;

-- name: UpdateUserSignIn :execrows
UPDATE users SET email = ?, last_sign_in_at = ?, groups_claim = ?, groups_dropped = ?, groups_read_at = ? WHERE id = ?;

-- name: UpdateUserGroupsRead :execrows
UPDATE users SET groups_read_at = ?, groups_claim = ?, groups_dropped = ? WHERE id = ?;

-- name: DeleteUser :execrows
DELETE FROM users WHERE id = ?;

-- name: DeleteUserGroups :exec
DELETE FROM user_groups WHERE user_id = ?;

-- name: InsertUserGroup :exec
INSERT INTO user_groups (user_id, group_name) VALUES (?, ?) ON CONFLICT DO NOTHING;

-- name: ListUserGroups :many
SELECT group_name FROM user_groups WHERE user_id = ? ORDER BY group_name;

-- name: ListAllUserGroups :many
SELECT user_id, group_name FROM user_groups ORDER BY group_name, user_id;

-- name: InsertRoleBinding :exec
INSERT INTO role_bindings (id, subject_kind, subject_id, role, scope, cluster_ids, etag, created_at, cluster_labels)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetRoleBinding :one
SELECT * FROM role_bindings WHERE id = ?;

-- name: ListRoleBindings :many
SELECT * FROM role_bindings ORDER BY id;

-- name: ListRoleBindingsOfSubject :many
SELECT * FROM role_bindings WHERE subject_kind = ? AND subject_id = ? ORDER BY id;

-- name: UpdateRoleBinding :execrows
UPDATE role_bindings SET role = ?, scope = ?, cluster_ids = ?, cluster_labels = ?, etag = ? WHERE id = ?;

-- name: DeleteRoleBinding :execrows
DELETE FROM role_bindings WHERE id = ?;

-- name: InsertToken :exec
INSERT INTO tokens (id, secret_hash, description, role, scope, cluster_ids, expires_at, created_at, created_by, last_used_at, kind, limited_to)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetToken :one
SELECT * FROM tokens WHERE id = ?;

-- name: GetTokenByHash :one
SELECT * FROM tokens WHERE secret_hash = ?;

-- name: ListTokens :many
SELECT * FROM tokens ORDER BY id;

-- name: ListTokensOfUser :many
SELECT * FROM tokens WHERE created_by = ? ORDER BY id;

-- name: TouchToken :execrows
UPDATE tokens SET last_used_at = ? WHERE id = ?;

-- name: DeleteToken :execrows
DELETE FROM tokens WHERE id = ?;

-- name: DeleteExpiredLoginTokens :many
DELETE FROM tokens WHERE kind = 'login' AND expires_at <= sqlc.arg(now) RETURNING id;

-- name: InsertSession :exec
INSERT INTO sessions (id, secret_hash, user_id, created_at, expires_at, last_seen_at)
VALUES (?, ?, ?, ?, ?, ?);

-- name: GetSessionByHash :one
SELECT * FROM sessions WHERE secret_hash = ?;

-- name: ListSessionsOfUser :many
SELECT * FROM sessions WHERE user_id = ? ORDER BY id;

-- name: TouchSession :execrows
UPDATE sessions SET last_seen_at = ? WHERE id = ?;

-- name: DeleteSession :execrows
DELETE FROM sessions WHERE id = ?;

-- name: DeleteSessionsOfUser :execrows
DELETE FROM sessions WHERE user_id = ?;

-- name: DeleteExpiredSessions :execrows
DELETE FROM sessions WHERE expires_at <= sqlc.arg(now) OR last_seen_at <= sqlc.arg(idle_before);
