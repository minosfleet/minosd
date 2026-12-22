package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/minosfleet/minosd/internal/attach"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// The log lines that give the link CA's fingerprint: a start writes one of
// them, the first when it made the CA. The pages and minosctl link-ca send
// the owner to both by these words.
const (
	linkCACreated = "a new link CA was created"
	linkCALoaded  = "the link CA was loaded"
)

// recordedLinkCA returns the hub's link CA, held against the store: the
// store records the fingerprint of the certificate of the CA it was first
// started with, and from then on the hub runs with that CA or does not
// start.
//
//   - A store with a record: both files must exist and be that CA. When they
//     are missing, or are another CA, nothing is created and nothing
//     changed; the refusal says what to restore and how to start over on
//     purpose.
//   - A store without a record: the files decide, by openLinkCA's rule (a
//     CA is created only when neither exists), and the fingerprint of what
//     was created or loaded is recorded before the CA is used.
//
// Without the record a hub that found its store and no CA files could not
// tell a lost CA from a first start, and would make a new CA that every
// attached agent refuses.
//
// A CA that is found on a store without a record may be what an earlier
// first start left when it failed after writing the files. Its directory is
// synced before the record is written, as CreateCA does for one it makes,
// and the log says that the CA is now recorded.
func recordedLinkCA(ctx context.Context, log *slog.Logger, st store.Store, certPath, keyPath string) (ca *pki.CA, created bool, err error) {
	record, err := readLinkCARecord(ctx, st)
	if err != nil {
		return nil, false, err
	}
	recorded := record.Fingerprint
	if recorded != "" {
		certThere, err := recordedFileThere(certPath)
		if err != nil {
			return nil, false, err
		}
		keyThere, err := recordedFileThere(keyPath)
		if err != nil {
			return nil, false, err
		}
		switch {
		case !certThere && !keyThere:
			return nil, false, notTheRecorded(recorded, "neither file exists", nothingChanged, certPath, keyPath)
		case !certThere:
			return nil, false, notTheRecorded(recorded, "the certificate file does not exist", nothingChanged, certPath, keyPath)
		case !keyThere:
			return nil, false, notTheRecorded(recorded, "the key file does not exist", nothingChanged, certPath, keyPath)
		}
	}
	ca, created, err = openLinkCA(certPath, keyPath)
	if err != nil {
		return nil, false, err
	}
	if recorded != "" {
		// created is true here only when both files went away between the
		// look above and the load: then a CA was written that is not the
		// recorded one. It is refused, and the refusal says that it is
		// there.
		if created {
			return nil, false, notTheRecorded(recorded, "both files vanished while the hub was starting",
				"A new CA, with the fingerprint "+ca.Fingerprint()+", was written to the two paths before that was seen; it is not used and not recorded. Remove those two files, then restore",
				certPath, keyPath)
		}
		if got := ca.Fingerprint(); got != recorded {
			return nil, false, notTheRecorded(recorded, "the files there are another CA's, with the fingerprint "+got, nothingChanged, certPath, keyPath)
		}
		if err := keepLinkCACertificate(ctx, log, st, record, ca); err != nil {
			return nil, false, err
		}
		return ca, false, nil
	}
	fingerprint := ca.Fingerprint()
	if !created {
		synced := ""
		for _, dir := range []string{filepath.Dir(keyPath), filepath.Dir(certPath)} {
			if dir == synced {
				continue
			}
			if err := syncLinkCADir(dir); err != nil {
				return nil, false, fmt.Errorf("link CA: the directory of %s and %s could not be synced, so the CA there is not recorded and not used: %w", certPath, keyPath, err)
			}
			synced = dir
		}
	}
	err = st.Write(ctx, func(q store.Queries) error {
		return q.InsertLinkCA(ctx, store.LinkCA{Fingerprint: fingerprint, Certificate: string(ca.CertificatePEM())}, store.Micros(time.Now()))
	})
	if err != nil {
		return nil, false, fmt.Errorf("link CA: its fingerprint could not be recorded in the store, so it is not used; the files %s and %s are left as they are: %w", certPath, keyPath, err)
	}
	if !created {
		log.WarnContext(ctx, "the link CA found in its two files is now recorded in the store, which recorded none: the hub will not start without these two files; back them up as carefully as the key is kept",
			"certificate", certPath, "key", keyPath, "fingerprint", fingerprint)
	}
	return ca, created, nil
}

// readLinkCARecord returns the store's record of the link CA, or an empty
// one when there is none.
func readLinkCARecord(ctx context.Context, st store.Store) (store.LinkCA, error) {
	var record store.LinkCA
	err := st.Read(ctx, func(q store.Queries) error {
		var err error
		record, err = q.GetLinkCA(ctx)
		if errors.Is(err, store.ErrNotFound) {
			record = store.LinkCA{}
			return nil
		}
		return err
	})
	if err != nil {
		return store.LinkCA{}, fmt.Errorf("link CA: the store's record of it could not be read: %w", err)
	}
	return record, nil
}

// keepLinkCACertificate makes the store's record of the link CA, which
// names ca by its fingerprint, hold ca's certificate too: a record made by
// an earlier version has none, and it is filled once. A certificate the
// record holds already must be ca's; any other stops the start, since the
// processes that read it from there would serve it.
func keepLinkCACertificate(ctx context.Context, log *slog.Logger, st store.Store, record store.LinkCA, ca *pki.CA) error {
	if record.Certificate != "" {
		got, err := recordedCertificate(record)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, ca.CertificatePEM()) {
			return fmt.Errorf("link CA: the store's record holds a certificate other than the one in the CA's files, though both have the fingerprint %s; the store was changed outside the hub", record.Fingerprint)
		}
		return nil
	}
	var filled bool
	err := st.Write(ctx, func(q store.Queries) error {
		var err error
		filled, err = q.FillLinkCACertificate(ctx, record.Fingerprint, string(ca.CertificatePEM()))
		return err
	})
	if err != nil {
		return fmt.Errorf("link CA: its certificate could not be recorded in the store beside its fingerprint, so processes without the agent link could not serve it: %w", err)
	}
	if !filled {
		// Another process filled it, or the record went: read it again.
		again, err := readLinkCARecord(ctx, st)
		if err != nil {
			return err
		}
		if again.Fingerprint != record.Fingerprint || again.Certificate == "" {
			return errors.New("link CA: the store's record of it changed while the hub was starting; start the hub again")
		}
		return keepLinkCACertificate(ctx, log, st, again, ca)
	}
	log.InfoContext(ctx, "the link CA certificate is now recorded in the store beside its fingerprint, for processes that do not run the agent link", "fingerprint", record.Fingerprint)
	return nil
}

// recordedCertificate returns the certificate of a record of the link CA,
// in PEM, after checking it: exactly one plain CA certificate, valid now,
// whose SHA-256 is the recorded fingerprint. A record without one gives
// nil.
func recordedCertificate(record store.LinkCA) ([]byte, error) {
	if record.Certificate == "" {
		return nil, nil
	}
	cert, err := apiserver.OneCACertificate([]byte(record.Certificate))
	if err != nil {
		return nil, fmt.Errorf("link CA: the certificate in the store's record of it is not exactly one plain CA certificate; the store was changed outside the hub")
	}
	sum := sha256.Sum256(cert.Raw)
	if got := hex.EncodeToString(sum[:]); got != record.Fingerprint {
		return nil, fmt.Errorf("link CA: the certificate in the store's record of it has the fingerprint %s, and the record names %s; the store was changed outside the hub", got, record.Fingerprint)
	}
	out := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	if err := attach.CheckHubCA(out); err != nil {
		return nil, fmt.Errorf("link CA: the certificate in the store's record of it: %w", err)
	}
	return out, nil
}

// apiLinkCA returns how a process that does not run the agent link reads
// the link CA certificate, for attach links and the read of the link CA,
// and whether the store records one now. What it checks at the start
// refuses the start; afterwards load reads the store's record again at each
// use and serves only what is recorded then, so that a CA started over on
// purpose (the record removed, a new CA made by the gateway) is never served
// in its old form by a process that started before.
//
//   - A file at certPath (link-ca-cert-file): it must be exactly one plain CA
//     certificate, valid now, and the one the store records by its
//     fingerprint; otherwise the start is refused. load serves it while the
//     record still names it, and refuses with an error once the record names
//     another CA or none: the file is then not this hub's link CA.
//   - No file: the store's record. Its certificate is checked against its
//     fingerprint at the start, and a mismatch stops the start; load does the
//     same check at each use. While the record holds no certificate (the
//     gateway has not started, or is of an earlier version, or the CA is
//     being started over) load gives nil and no error.
func apiLinkCA(ctx context.Context, st store.Store, certPath string) (load func(context.Context) ([]byte, error), recorded bool, err error) {
	record, err := readLinkCARecord(ctx, st)
	if err != nil {
		return nil, false, err
	}
	fromStore, err := recordedCertificate(record)
	if err != nil {
		return nil, false, err
	}
	fileThere := false
	if certPath != "" {
		if fileThere, err = there(certPath); err != nil {
			return nil, false, err
		}
	}
	if !fileThere {
		load = func(ctx context.Context) ([]byte, error) {
			record, err := readLinkCARecord(ctx, st)
			if err != nil {
				return nil, err
			}
			return recordedCertificate(record)
		}
		return load, fromStore != nil, nil
	}
	b, err := os.ReadFile(certPath)
	if err != nil {
		return nil, false, fmt.Errorf("link-ca-cert-file %s: %w", certPath, err)
	}
	cert, err := apiserver.OneCACertificate(b)
	if err != nil {
		return nil, false, fmt.Errorf("link-ca-cert-file %s is not exactly one plain CA certificate in PEM (no key, no other block, no text around it); give the certificate of the hub's link CA, or no file, and the hub reads it from the store", certPath)
	}
	pemOut := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	if err := attach.CheckHubCA(pemOut); err != nil {
		return nil, false, fmt.Errorf("link-ca-cert-file %s: %w", certPath, err)
	}
	sum := sha256.Sum256(cert.Raw)
	fileFingerprint := hex.EncodeToString(sum[:])
	switch {
	case record.Fingerprint == "":
		return nil, false, fmt.Errorf("link-ca-cert-file %s is given, and the store records no link CA to compare it with: start the process that runs the agent link first, which records it", certPath)
	case fileFingerprint != record.Fingerprint:
		return nil, false, fmt.Errorf("link-ca-cert-file %s is the certificate with the fingerprint %s, and the store records the link CA %s: it is not this hub's link CA; give that one's certificate, or no file, and the hub reads it from the store", certPath, fileFingerprint, record.Fingerprint)
	}
	load = func(ctx context.Context) ([]byte, error) {
		record, err := readLinkCARecord(ctx, st)
		if err != nil {
			return nil, err
		}
		// A record that holds a certificate other than its fingerprint's
		// is refused here as at the start.
		if _, err := recordedCertificate(record); err != nil {
			return nil, err
		}
		if record.Fingerprint != fileFingerprint {
			now := "no link CA"
			if record.Fingerprint != "" {
				now = "the link CA " + record.Fingerprint
			}
			return nil, fmt.Errorf("link-ca-cert-file %s is the certificate with the fingerprint %s, and the store now records %s: the link CA was started over after this process started, so the file is not served; restart this process with the new CA's certificate, or with no file, and it reads it from the store", certPath, fileFingerprint, now)
		}
		return pemOut, nil
	}
	return load, true, nil
}

// nothingChanged is how the refusal goes on when the hub wrote nothing.
const nothingChanged = "Nothing was created or changed. Restore"

// recordedFileThere is there; a test replaces it to stand for files that go
// away between the look and the load.
var recordedFileThere = there

// syncLinkCADir makes the entries of a directory durable; a test replaces it.
var syncLinkCADir = func(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// notTheRecorded is the refusal of a start without the CA the store
// records. state says what the hub did to the files, and begins the
// sentence that says what to restore.
func notTheRecorded(recorded, found, state, certPath, keyPath string) error {
	return fmt.Errorf("link CA: this store was started with the link CA whose certificate has the SHA-256 fingerprint %s, and %s (%s, %s). %s the two files of that CA from their backup. To start over with a new CA on purpose: stop the hub, remove both files and the store's record of the old CA (the one row of the table link_ca: DELETE FROM link_ca), and start the hub; when the hub runs as several processes (roles apart), restart every one of them after that, and every cluster must then be attached again",
		recorded, found, certPath, keyPath, state)
}

// openLinkCA returns the hub's link CA from its two files, and whether it
// was created by this call. It knows nothing of the store: recordedLinkCA
// is what the hub calls.
//
// The CA is created in one state only: neither file exists. That is the
// hub's first start. In every other state the files are loaded as they are,
// or the hub does not start: one file without the other, a file that cannot
// be looked at, a key file with the wrong mode or owner, a certificate that
// is not a CA, a key that is not the certificate's. A CA that fails to load
// is never replaced by a new one: a new CA is a new pin for every attached
// cluster, and a hub that made one whenever it could not read the old would
// turn a wrong file mode into the loss of every agent.
//
// A CA that was just created is loaded back from its files before it is
// used, so that a place that does not keep a file's mode or owner is found
// at the first start and not at the second.
func openLinkCA(certPath, keyPath string) (ca *pki.CA, created bool, err error) {
	certThere, err := there(certPath)
	if err != nil {
		return nil, false, err
	}
	keyThere, err := there(keyPath)
	if err != nil {
		return nil, false, err
	}
	switch {
	case certThere && !keyThere:
		return nil, false, onlyOne("certificate", certPath, "key", keyPath)
	case keyThere && !certThere:
		return nil, false, onlyOne("key", keyPath, "certificate", certPath)
	case certThere && keyThere:
		ca, err := pki.LoadCA(certPath, keyPath)
		if err != nil {
			return nil, false, fmt.Errorf("link CA: %s and %s were not accepted, and nothing was changed: %w", certPath, keyPath, err)
		}
		return ca, false, nil
	}
	if _, err := createLinkCA(certPath, keyPath); err != nil {
		return nil, false, fmt.Errorf("link CA: none existed, and creating one failed: %w", err)
	}
	ca, err = pki.LoadCA(certPath, keyPath)
	if err != nil {
		return nil, false, fmt.Errorf("link CA: it was created at %s and %s and does not load back; the files are left as they are, and their directory must keep a file's owner and mode: %w", certPath, keyPath, err)
	}
	return ca, true, nil
}

// createLinkCA is pki.CreateCA; a test replaces it to stand for a place
// that does not keep what was written.
var createLinkCA = pki.CreateCA

// there reports whether something is at the path, whatever it is: a link
// that leads nowhere is something. An answer other than yes or no is an
// error.
func there(path string) (bool, error) {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, fmt.Errorf("link CA: cannot tell whether %s exists, so it is neither loaded nor created: %w", path, err)
}

func onlyOne(have, havePath, lack, lackPath string) error {
	return fmt.Errorf("link CA: the %s file %s exists and the %s file %s does not; a CA is created only when both are absent. Restore the %s file, or, to start a new CA, remove the %s file too and attach every cluster again",
		have, havePath, lack, lackPath, lack, have)
}
