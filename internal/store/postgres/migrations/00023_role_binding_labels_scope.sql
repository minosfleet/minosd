-- +goose Up

-- A role binding of scope fleet or clusters has no labels. The hub writes
-- them so; an older hub process that shares the database and does not know
-- the column would, on a replace of a binding of scope labels by one of
-- scope fleet or clusters, leave the labels on the row, which then cannot
-- be read. Such a write is refused here instead. Other scopes are left
-- alone, so that a newer hub may add a scope that selects by labels. Rows
-- already in the store are not checked: one that breaks the rule grants
-- nothing and can be deleted. A
-- trigger, not a CHECK, so that both dialects hold the same rule the same
-- way (SQLite cannot add a CHECK to a table in place).
-- +goose StatementBegin
CREATE FUNCTION role_bindings_labels_only_on_labels() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.cluster_labels <> '' AND NEW.scope IN ('fleet', 'clusters') THEN
        RAISE EXCEPTION 'a role binding of scope fleet or clusters has no labels';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER role_bindings_labels_only_on_labels_insert BEFORE INSERT ON role_bindings
    FOR EACH ROW EXECUTE FUNCTION role_bindings_labels_only_on_labels();
CREATE TRIGGER role_bindings_labels_only_on_labels_update BEFORE UPDATE ON role_bindings
    FOR EACH ROW EXECUTE FUNCTION role_bindings_labels_only_on_labels();
