// Package clusterca names a Kubernetes cluster by its CA certificates, so
// that the hub knows an agent of another cluster from one of the cluster
// it had before. The certificates are public and in every pod; what is
// sent and kept is the SHA-256 of each.
package clusterca

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"os"
	"slices"
	"strings"
)

// PodFile is where Kubernetes puts the cluster's CA certificates into a
// pod.
const PodFile = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"

// Max is how many certificates name a cluster: one, or a few while its
// owner rotates the CA.
const Max = 8

// Digests returns the digest of each certificate of a PEM bundle, sorted,
// each once; none when it holds no certificate or more than Max.
func Digests(bundle []byte) []string {
	var out []string
	for {
		var b *pem.Block
		if b, bundle = pem.Decode(bundle); b == nil {
			break
		}
		if b.Type == "CERTIFICATE" {
			sum := sha256.Sum256(b.Bytes)
			out = append(out, hex.EncodeToString(sum[:]))
		}
	}
	return Said(out)
}

// OfPod returns the digests of the cluster this pod runs in; none when
// they cannot be read.
func OfPod() []string {
	b, err := os.ReadFile(PodFile)
	if err != nil {
		return nil
	}
	return Digests(b)
}

// OfMachine returns the digests of the cluster's CA certificates as a
// control plane's machine configuration lists them: the certificates the
// API servers accept, each given as PEM. A pod of the same cluster reads
// the same certificates, joined into one file, and gets the same digests
// from OfPod. None when a part holds no certificate, or more than Max are
// given.
func OfMachine(pems ...[]byte) []string {
	var out []string
	for _, p := range pems {
		ds := Digests(p)
		if ds == nil {
			return nil
		}
		out = append(out, ds...)
	}
	return Said(out)
}

// Said is what an agent said, sorted, each once; none when a part of it is
// not a digest, or it is more than Max.
func Said(ds []string) []string {
	if len(ds) == 0 || len(ds) > Max {
		return nil
	}
	for _, d := range ds {
		if len(d) != sha256.Size*2 || strings.Trim(d, "0123456789abcdef") != "" {
			return nil
		}
	}
	out := slices.Clone(ds)
	slices.Sort(out)
	return slices.Compact(out)
}

// Join and Split are the form the hub keeps them in.
func Join(ds []string) string { return strings.Join(ds, ",") }

// Split is Join undone; none for what Join does not write.
func Split(s string) []string {
	if s == "" {
		return nil
	}
	return Said(strings.Split(s, ","))
}

// Other reports whether two clusters are known to be different: both are
// named, and no certificate is in both.
func Other(a, b []string) bool {
	return len(a) > 0 && len(b) > 0 && !slices.ContainsFunc(a, func(d string) bool { return slices.Contains(b, d) })
}
