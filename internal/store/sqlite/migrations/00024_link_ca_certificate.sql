-- +goose Up

-- The certificate of the link CA beside its fingerprint, so that a process
-- that does not run the agent link (the API alone, on a store several
-- processes share) can serve the certificate in attach links and in the
-- read of the link CA without a file of the gateway's volume. It is public;
-- the key is never in the store, and a text that holds the words of a
-- private key is refused here too. Empty: not recorded yet (a record made
-- by an earlier version); the gateway fills it at its next start, once.
-- Whoever reads it checks that it is the certificate the fingerprint
-- names: the database cannot hash it.
ALTER TABLE link_ca ADD COLUMN certificate TEXT NOT NULL DEFAULT '' CHECK (typeof(certificate) = 'text'
    AND length(CAST(certificate AS BLOB)) <= 16384 AND instr(CAST(certificate AS BLOB), x'00') = 0
    AND (certificate = '' OR substr(certificate, 1, 27) = '-----BEGIN CERTIFICATE-----')
    AND instr(certificate, 'PRIVATE KEY') = 0);

UPDATE table_classes SET note = 'the SHA-256 fingerprint and the certificate of the link CA this hub runs with; public, never the key'
WHERE name = 'link_ca';

-- The record is still never changed, with one exception: an empty
-- certificate is filled once, with the rest of the row as it was.
DROP TRIGGER link_ca_no_update;
-- +goose StatementBegin
CREATE TRIGGER link_ca_no_update BEFORE UPDATE ON link_ca
WHEN NOT (OLD.certificate = '' AND NEW.certificate <> '' AND NEW.id = OLD.id
          AND NEW.fingerprint = OLD.fingerprint AND NEW.recorded_at = OLD.recorded_at)
BEGIN
    SELECT RAISE(ABORT, 'the recorded link CA is not updated');
END;
-- +goose StatementEnd
