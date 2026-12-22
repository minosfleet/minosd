-- +goose Up

-- The PostgreSQL form of internal/store/sqlite/migrations/00061_config_import_refused.sql;
-- how the dialects differ is said at the top of 00002_link_bindings.sql.
-- The name is the one PostgreSQL gives the check of one column.
ALTER TABLE config_imports DROP CONSTRAINT config_imports_failure_check;
ALTER TABLE config_imports ADD CONSTRAINT config_imports_failure_check
    CHECK (failure IS NULL OR failure IN ('importForbidden', 'agentTooOld', 'agentLost', 'noMachineRead', 'tooLarge', 'readRefused'));
