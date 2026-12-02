-- +goose Up

-- The certificate of the link CA beside its fingerprint, so that a process
-- that does not run the agent link (the API alone, on a store several
-- processes share) can serve the certificate in attach links and in the
-- read of the link CA without a file of the gateway's volume. It is public;
-- the key is never in the store, and a text that holds the words of a
-- private key is refused here too. Empty: not recorded yet (a record made
-- by an earlier version); the gateway fills it at its next start, once.
-- Whoever reads it checks that it is the certificate the fingerprint
-- names: the database does not hash it.
ALTER TABLE link_ca ADD COLUMN certificate TEXT NOT NULL DEFAULT '' CHECK (octet_length(certificate) <= 16384
    AND (certificate = '' OR starts_with(certificate, '-----BEGIN CERTIFICATE-----'))
    AND strpos(certificate, 'PRIVATE KEY') = 0);

UPDATE table_classes SET note = 'the SHA-256 fingerprint and the certificate of the link CA this hub runs with; public, never the key'
WHERE name = 'link_ca';

-- The record is still never changed, with one exception: an empty
-- certificate is filled once, with the rest of the row as it was.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION link_ca_no_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.certificate = '' AND NEW.certificate <> '' AND NEW.id = OLD.id
       AND NEW.fingerprint = OLD.fingerprint AND NEW.recorded_at = OLD.recorded_at THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'the recorded link CA is not updated';
END;
$$;
-- +goose StatementEnd
