-- +goose Up

-- A role binding of scope fleet or clusters has no labels. The hub writes
-- them so; an older hub process that shares the database and does not know
-- the column would, on a replace of a binding of scope labels by one of
-- scope fleet or clusters, leave the labels on the row, which then cannot
-- be read. Such a write is refused here instead. Other scopes are left
-- alone, so that a newer hub may add a scope that selects by labels. Rows
-- already in the store are not checked: one that breaks the rule grants
-- nothing and can be deleted.
-- +goose StatementBegin
CREATE TRIGGER role_bindings_labels_only_on_labels_insert BEFORE INSERT ON role_bindings
WHEN NEW.cluster_labels <> '' AND NEW.scope IN ('fleet', 'clusters')
BEGIN
    SELECT RAISE(ABORT, 'a role binding of scope fleet or clusters has no labels');
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER role_bindings_labels_only_on_labels_update BEFORE UPDATE ON role_bindings
WHEN NEW.cluster_labels <> '' AND NEW.scope IN ('fleet', 'clusters')
BEGIN
    SELECT RAISE(ABORT, 'a role binding of scope fleet or clusters has no labels');
END;
-- +goose StatementEnd
