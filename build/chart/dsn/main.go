//go:build devtool

// Command dsn reads the connection string the chart renders for
// store.postgres the way the hub reads it, with pgx, and prints what pgx
// took from it, one setting per line, so that build/chart/render-test.sh can
// hold the chart's quoting to what the hub sees:
//
//	go run -tags devtool ./build/chart/dsn [-rootcert PATH] < dsn
//
// pgx reads the file of sslrootcert while it parses: -rootcert names the
// path the chart mounts the server's CA at, and that path in the string is
// read as a throwaway CA certificate this command makes. The line
// "sslrootcert=" says whether the string named it.
//
// The lines are host, port, database, user, sslmode, sslrootcert and every
// runtime parameter (name=value), each value as Go quotes it, so that a
// space, a quote or a backslash is visible. The string holds no password:
// the chart never puts one there, and this command fails when pgx found one,
// which is how render-test.sh proves it.
//
// It is a development command: it builds only under the tag devtool.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func main() {
	rootcert := flag.String("rootcert", "", "the path of the server's CA in the pod; read as a throwaway CA")
	flag.Parse()
	if err := run(os.Stdin, os.Stdout, *rootcert); err != nil {
		fmt.Fprintln(os.Stderr, "dsn:", err)
		os.Exit(1)
	}
}

func run(in io.Reader, out io.Writer, rootcert string) error {
	b, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	dsn := strings.TrimSpace(string(b))
	named := rootcert != "" && strings.Contains(dsn, "sslrootcert='"+rootcert+"'")
	if named {
		dir, err := os.MkdirTemp("", "dsn")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		ca := filepath.Join(dir, "ca.crt")
		if err := writeCA(ca); err != nil {
			return err
		}
		dsn = strings.Replace(dsn, "sslrootcert='"+rootcert+"'", "sslrootcert='"+ca+"'", 1)
	}
	// Nothing of the environment or the home directory may fill what the
	// string leaves out: what is printed is the string's own.
	for _, v := range os.Environ() {
		if strings.HasPrefix(v, "PG") {
			return fmt.Errorf("run without PG* variables in the environment (%s is set)", strings.SplitN(v, "=", 2)[0])
		}
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		// pgx's message may quote the string: it holds no secret here.
		return err
	}
	if cfg.Password != "" {
		return fmt.Errorf("the connection string gives a password")
	}
	fmt.Fprintf(out, "host=%q\nport=%d\ndatabase=%q\nuser=%q\nsslrootcert=%v\n", cfg.Host, cfg.Port, cfg.Database, cfg.User, named)
	names := make([]string, 0, len(cfg.RuntimeParams))
	for k := range cfg.RuntimeParams {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		fmt.Fprintf(out, "param %s=%q\n", k, cfg.RuntimeParams[k])
	}
	if cfg.TLSConfig == nil {
		fmt.Fprintln(out, "tls=off")
	} else {
		fmt.Fprintf(out, "tls=on servername=%q verify=%v\n", cfg.TLSConfig.ServerName, !cfg.TLSConfig.InsecureSkipVerify)
	}
	return nil
}

// writeCA writes a throwaway self-signed CA certificate to path.
func writeCA(path string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "dsn"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return err
	}
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
}
