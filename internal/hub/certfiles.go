package hub

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"
)

// certCheckEvery is how often the files of the public listener's
// certificate are looked at.
const certCheckEvery = 10 * time.Second

// certFiles is the certificate of the public listener as its files hold it
// now: a certificate renewed in place is served without a restart. While
// the files cannot be read, or the certificate and the key do not belong
// together yet, the last good pair stays.
type certFiles struct {
	cert, key string
	log       *slog.Logger
	now       func() time.Time

	mu      sync.Mutex
	pair    *tls.Certificate
	loaded  [2]fileMark
	checked time.Time
	said    string // the failure that was logged last
}

// fileMark tells one content of a file from the next.
type fileMark struct {
	modified time.Time
	size     int64
}

// openCertFiles reads the pair; it fails when it cannot be used now.
func openCertFiles(certFile, keyFile string, log *slog.Logger, now func() time.Time) (*certFiles, error) {
	c := &certFiles{cert: certFile, key: keyFile, log: log, now: now, checked: now()}
	marks, err := c.marks()
	if err != nil {
		return nil, err
	}
	if c.pair, err = loadPair(certFile, keyFile); err != nil {
		return nil, err
	}
	c.loaded = marks
	return c, nil
}

func loadPair(certFile, keyFile string) (*tls.Certificate, error) {
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	if len(pair.Certificate) == 0 {
		return nil, errors.New("the certificate file holds no certificate")
	}
	if pair.Leaf == nil {
		if pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0]); err != nil {
			return nil, err
		}
	}
	return &pair, nil
}

// marks are read before the files are: a write between the two is seen at
// the next look.
func (c *certFiles) marks() (m [2]fileMark, err error) {
	for i, name := range []string{c.cert, c.key} {
		st, err := os.Stat(name)
		if err != nil {
			return m, err
		}
		m[i] = fileMark{st.ModTime(), st.Size()}
	}
	return m, nil
}

// current is the pair to serve now.
func (c *certFiles) current() *tls.Certificate {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if now.Sub(c.checked) < certCheckEvery && !now.Before(c.checked) {
		return c.pair
	}
	c.checked = now
	marks, err := c.marks()
	if err == nil && marks == c.loaded {
		return c.pair
	}
	var pair *tls.Certificate
	if err == nil {
		pair, err = loadPair(c.cert, c.key)
	}
	if err != nil {
		if c.said != err.Error() {
			c.said = err.Error()
			c.log.WarnContext(context.Background(), "the public listener's certificate files changed and cannot be used; the hub serves the one it has", "until", c.pair.Leaf.NotAfter.UTC().Format(time.RFC3339), "error", c.said)
		}
		return c.pair
	}
	c.pair, c.loaded, c.said = pair, marks, ""
	c.log.InfoContext(context.Background(), "the public listener serves the renewed certificate", "until", pair.Leaf.NotAfter.UTC().Format(time.RFC3339))
	return c.pair
}

// get is tls.Config.GetCertificate.
func (c *certFiles) get(*tls.ClientHelloInfo) (*tls.Certificate, error) { return c.current(), nil }

// pin is the pin of the certificate served now, as curl's --pinnedpubkey
// takes it.
func (c *certFiles) pin() string { return spkiPin(c.current().Leaf) }
