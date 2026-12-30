package observe

// The no-write test of the form talos: the agent's form in a container that
// Talos runs, and the package that holds its access (talosaccess), call
// nothing that could change a machine or the cluster.
//
// It is the forms' check (nowrite_form_test.go) from the roots form/talos
// and talosaccess, with the same lists and a few of its own (talosImports,
// talosReads, talosOwnInterfaces, talosOwnCalls, talosInert), which hold
// only for what this walk reaches. Besides kube and linkclient it does not
// go into observe: observe's one write, the pod's digest key Secret, is
// held by observe's own test, and the form talos uses of observe only the
// names on talosStopped. So from these roots there is no write at all: to
// Talos, to Kubernetes, or to a file, but for the one store of the link
// client named on formStopped, the agent's own files in its own directory.
//
// The mint and the signing are reads here by name, with their reasons:
// the mint asks machined for a key and changes no machine, the signing
// makes a certificate in memory. What talosaccess may mint and sign, by
// role, life and group, is held by its own tests.

import (
	"path/filepath"
	"strings"
	"testing"
)

const accessPkg = modulePath + "/internal/agent/talosaccess"

// talosStops are the packages the walk of the form talos does not go into.
var talosStops = map[string]bool{
	modulePath + "/internal/agent/kube":      true,
	modulePath + "/internal/link/linkclient": true,
	modulePath + "/internal/agent/observe":   true,
}

var (
	talosImports = map[string]string{
		"crypto":                 "the interface of a private key held in memory",
		"crypto/ecdsa":           "makes the key of the Kubernetes certificate, in memory",
		"crypto/elliptic":        "its curve",
		"crypto/tls":             "watched",
		"crypto/x509":            "parses and signs certificates in memory: the minted key's, the Kubernetes one the agent signs itself",
		"crypto/x509/pkix":       "the subject of the certificate it signs",
		"math/big":               "the serial number of that certificate",
		"google.golang.org/grpc": "watched",
		"google.golang.org/grpc/credentials/insecure":       "watched",
		"google.golang.org/grpc/metadata":                   "watched",
		"google.golang.org/protobuf/types/known/durationpb": "the minted key's life in the request",
	}
	talosReads = map[string]string{
		"github.com/siderolabs/talos/pkg/machinery/client.WithUnixSocket":                                          "an option: the client dials machined's socket, the only way to the mint and to the machine's own configuration for the signing",
		"github.com/siderolabs/talos/pkg/machinery/client.WithGRPCDialOptions":                                     "an option: how the client dials",
		"github.com/siderolabs/talos/pkg/machinery/client.WithTLSConfig":                                           "an option: the agent's own TLS client, its key in memory",
		"google.golang.org/grpc.WithTransportCredentials":                                                          "an option of the dial: the socket's connection carries no TLS of its own",
		"google.golang.org/grpc/credentials/insecure.NewCredentials":                                               "those credentials: none, on the local socket",
		"google.golang.org/grpc/metadata.AppendToOutgoingContext":                                                  "puts the one role of every socket call (talosaccess's socketRole) into the call's metadata",
		"(*github.com/siderolabs/talos/pkg/machinery/client.Client).GenerateClientConfiguration":                   "MachineService/GenerateClientConfiguration: mints the agent's own key of the one role and life of talosaccess's constants (held by its own tests); it changes no machine, and the key stays in memory",
		"(*github.com/siderolabs/talos/pkg/machinery/api/machine.GenerateClientConfigurationResponse).GetMessages": "getter",
		"(*github.com/siderolabs/talos/pkg/machinery/api/machine.GenerateClientConfiguration).GetCa":               "getter",
		"(*github.com/siderolabs/talos/pkg/machinery/api/machine.GenerateClientConfiguration).GetCrt":              "getter",
		"(*github.com/siderolabs/talos/pkg/machinery/api/machine.GenerateClientConfiguration).GetKey":              "getter: the key, parsed into memory and its bytes cleared",
		"(*github.com/siderolabs/talos/pkg/machinery/api/machine.GenerateClientConfiguration).GetTalosconfig":      "getter: the same key again, whose bytes are cleared unused",
		"crypto/tls.X509KeyPair":                        "parses the minted certificate and key into the agent's TLS client of apid, in memory; it dials nothing",
		"set the field net/http.Proxy":                  "the transport to the API server: no proxy, set as nil",
		"set the field net/http.DialContext":            "the transport to the API server dials with a net.Dialer of its own timeouts",
		"set the field crypto/tls.GetClientCertificate": "the TLS clients of apid and of the API server show the key held in memory",
		"net.SplitHostPort":                             "splits an address into host and port: text",
		"(*net.Dialer).DialContext":                     "dials the API server for the agent's Kubernetes client: reads go over it; what is sent is held by the calls on these lists",
		"(*net/http.Transport).CloseIdleConnections":    "closes the connections of a client a renewal replaced",
	}
	talosOwnInterfaces = map[string]string{
		"an interface without a name {Equal}": "whether a private key's public half is the CA certificate's own: a comparison in memory (talosaccess's issuer)",
	}
	talosOwnCalls = map[string]string{
		"(interface).Equal": "that comparison",
	}
	talosInert = map[string]string{
		"github.com/siderolabs/talos/pkg/machinery/config/config.K8sKubePrismConfig": "where the machine's own load balancer of the API servers listens, of a decoded configuration",
		"github.com/siderolabs/talos/pkg/machinery/config/config.K8sClusterConfig":   "the cluster's endpoint, of a decoded configuration",
		"crypto.Signer": "a private key in memory: its public half, and the signing of the certificate the agent signs itself",
		"interface{Equal(crypto.PublicKey) bool}": "the comparison of a public key, above",
		"fmt.State": "where a holder of a key prints its fixed word instead",
	}
	// talosStopped are the names of observe the form talos and the form
	// package use.
	talosStopped = map[string]string{
		talosPkg + " uses " + modulePath + "/internal/agent/observe.Key":                "a type: the digest key, which the form derives",
		talosPkg + " uses " + modulePath + "/internal/agent/observe.KeyStore":           "a type: the interface the digest key is given through",
		talosPkg + " uses " + modulePath + "/internal/agent/observe.KeySize":            "a constant: the size of the digest key",
		talosPkg + " uses " + modulePath + "/internal/agent/observe.DerivedKey":         "makes the digest key of derived bytes, in memory",
		talosPkg + " uses " + modulePath + "/internal/agent/observe.ReadConfig":         "the agent's common reader of a machine's configuration already read: its text bounded, then split by agentdocs, in memory; observe's own tests hold it",
		talosPkg + " uses " + modulePath + "/internal/agent/observe.ErrConfigTooLarge":  "a value: that reader's answer for a configuration over the bound",
		accessPkg + " uses " + modulePath + "/internal/agent/observe.WithinBound":       "that reader's bound alone, on the configuration the signing has read: the length of its text, in memory; the signing refuses on any answer but nil",
		accessPkg + " uses " + modulePath + "/internal/agent/observe.ErrConfigTooLarge": "a value: the bound's answer for a configuration over it",
		formPkg + " uses " + modulePath + "/internal/agent/observe.KeyStore":            "a type of the form's interfaces",
		formPkg + " uses " + modulePath + "/internal/agent/observe.SystemWorkloads":     "a type of the form's interfaces",
		formPkg + " uses " + modulePath + "/internal/agent/observe.NodeLister":          "a type of the form's interfaces",
	}
)

// talosPlaced are calls the walk takes in one place only: the file that
// holds them and how many uses it holds, with the reason. A use in any
// other file is refused, and TestTheTalosFormMakesNoWrite holds the count
// in that file, so a second use beside the first is refused too.
//
// They are talosaccess's probe: one TLS handshake of its own to the own
// apid, with the entry's settings, to learn whether apid's certificate is
// refused; the connection it gives is closed at once below TLS. Nothing is
// written on it: neither (*crypto/tls.Conn).Write nor (net.Conn).Write is
// on any list.
var talosPlaced = map[string]struct {
	file   string
	n      int
	reason string
}{
	"(*crypto/tls.Config).Clone":       {accessFile, 1, "the probe's copy of the entry's TLS settings, in memory"},
	"(*crypto/tls.Dialer).DialContext": {accessFile, 1, "the probe's handshake with the own apid; its error's type says whether the certificate is refused"},
	"(*crypto/tls.Conn).NetConn":       {accessFile, 1, "the connection below TLS of the probe's handshake, to close it"},
	"(net.Conn).Close":                 {accessFile, 2, "closes the probe's connection at once, below TLS or as given"},
}

// accessFile is the file of talosaccess that holds its probe.
const accessFile = "internal/agent/talosaccess/talos.go"

// placedAt says whether a use is in the file its placed entry names.
func placedAt(u use) bool {
	p, ok := talosPlaced[u.name]
	return ok && strings.HasSuffix(filepath.ToSlash(u.pos.Filename), "/"+p.file)
}

// judgeTalosForm is judgeForm with the lists of the form talos.
func judgeTalosForm(uses []use) (bad []string, writes int) {
	var rest []use
	for _, u := range uses {
		if _, ok := talosPlaced[u.name]; ok && u.kind == useCall {
			if !placedAt(u) {
				bad = append(bad, u.pos.String()+": "+u.name+" is used outside its one place, "+talosPlaced[u.name].file)
			}
			continue
		}
		switch {
		case u.kind == useStopped && talosStopped[u.name] != "",
			u.kind == useImport && talosImports[u.name] != "",
			u.kind == useCall && talosReads[u.name] != "",
			u.kind == useDecl && talosOwnInterfaces[u.name] != "",
			u.kind == useOwn && talosOwnCalls[u.name] != "",
			u.kind == useIface && talosInert[u.name] != "",
			u.kind == useAssert && talosInert[u.name] != "":
		default:
			rest = append(rest, u)
		}
	}
	more, writes := judgeForm(rest)
	return append(bad, more...), writes
}

func TestTheTalosFormMakesNoWrite(t *testing.T) {
	uses := formObserved(t, ".", []string{talosPkg, accessPkg}, 2, talosStops, talosPkg, accessPkg)
	bad, writes := judgeTalosForm(uses)
	for _, b := range bad {
		t.Error(b)
	}
	if writes != 0 {
		t.Errorf("the digest key Secret is written at %d places from the form talos, want none", writes)
	}
	used := map[string]bool{}
	placed := map[string]int{}
	for _, u := range uses {
		used[u.kind+" "+u.name] = true
		if u.kind == useCall && placedAt(u) {
			placed[u.name]++
		}
	}
	for name, p := range talosPlaced {
		if placed[name] != p.n {
			t.Errorf("%s is used %d times in %s, want %d", name, placed[name], p.file, p.n)
		}
	}
	for _, l := range []struct {
		kinds []string
		list  map[string]string
	}{{[]string{useImport}, talosImports}, {[]string{useCall}, talosReads}, {[]string{useDecl}, talosOwnInterfaces},
		{[]string{useOwn}, talosOwnCalls}, {[]string{useIface, useAssert}, talosInert}, {[]string{useStopped}, talosStopped}} {
		for name := range l.list {
			found := false
			for _, k := range l.kinds {
				found = found || used[k+" "+name]
			}
			if !found {
				t.Errorf("%s is on a list of the form talos and is not used", name)
			}
		}
	}
	if n := len(used); n < 60 {
		t.Errorf("only %d things were found: the check is not looking", n)
	}
}

// The check is shown what the form talos must not do, from a root of its
// own, and must see each: the kubeconfig, an apply, a file written, the
// pod's digest key store, a store of the link not on the list, a raw
// write over TLS, a write through a transport's dialler, and a file that
// is not Go.
func TestTheTalosFormsCheckSeesWrites(t *testing.T) {
	const pkg = modulePath + "/internal/agent/observe/testdata/talosformwrites"
	bad, _ := judgeTalosForm(formObserved(t, "testdata/talosformwrites", []string{"."}, 1, talosStops, pkg))
	const notRead = " is not on the list of read calls"
	const off = ", of a package this check does not walk, and it is not on the list"
	requireBad(t, bad,
		"(*github.com/siderolabs/talos/pkg/machinery/client.Client).Kubeconfig"+notRead,
		"(*github.com/siderolabs/talos/pkg/machinery/client.Client).ApplyConfiguration"+notRead,
		"os.WriteFile"+notRead,
		pkg+" uses "+modulePath+"/internal/agent/observe.SecretKeyStore"+off,
		pkg+" uses "+modulePath+"/internal/link/linkclient.MemoryStore"+off,
		"crypto/tls.Dial"+notRead,
		"(*crypto/tls.Conn).Write"+notRead,
		"call of the field net/http.DialContext"+notRead,
		"a file that is not Go, raw.s"+notRead,
		"(*crypto/tls.Dialer).DialContext is used outside its one place, "+accessFile,
	)
}

// waysOut are the packages through which code of this module could send
// bytes out of the process or start another: each is watched, so every
// function and method of it that the form talos or talosaccess uses must
// be on a list of reads by name. A package of this kind that is not
// watched could be used only by importing it, and an import is refused
// unless it is on a list of imports; such an entry must say "watched" (the
// check of the lists below), so no list can name one as inert. A raw
// write over crypto/tls, a request of net/http or of x/net's HTTP/2, a
// gRPC Invoke or NewStream, a command, a system call: each is a use of a
// watched package, and is seen.
var waysOut = []string{
	"crypto/tls",
	"net",
	"net/http",
	"net/http/httputil",
	"net/http/httptrace",
	"golang.org/x/net/http2",
	"google.golang.org/grpc",
	"google.golang.org/grpc/credentials/insecure",
	"os",
	"os/exec",
	"syscall",
	"golang.org/x/sys/unix",
	"k8s.io/client-go/kubernetes",
	"k8s.io/client-go/rest",
}

func TestEveryWayOutIsWatched(t *testing.T) {
	for _, p := range waysOut {
		if !isWatched(p) {
			t.Errorf("%s is a way out of the process and is not watched", p)
		}
	}
	for name, list := range map[string]map[string]string{"imports": imports, "formImports": formImports, "talosImports": talosImports} {
		for path, what := range list {
			if (what == "watched") != isWatched(path) {
				t.Errorf("%s says %q for %s, and the list of watched packages disagrees", name, what, path)
			}
		}
	}
}
