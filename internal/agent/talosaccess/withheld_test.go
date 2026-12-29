package talosaccess

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// canaries are the forms in which a held key or its certificate could
// appear in text: the private scalar in hex and decimal, the key's and the
// certificate's DER in base64 and hex, and the PEM machined handed out.
func canaries(t *testing.T, h *held) []string {
	t.Helper()
	k, ok := h.cert.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		t.Fatalf("the held key is %T", h.cert.PrivateKey)
	}
	raw, err := k.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	der := h.cert.Certificate[0]
	return []string{
		hex.EncodeToString(raw), strings.ToUpper(hex.EncodeToString(raw)), k.D.Text(10),
		base64.StdEncoding.EncodeToString(raw), base64.StdEncoding.EncodeToString(der)[:40], hex.EncodeToString(der)[:40],
	}
}

func pemBodies(keys [][]byte) []string {
	var out []string
	for _, k := range keys {
		if b, _ := pem.Decode(k); b != nil {
			out = append(out, base64.StdEncoding.EncodeToString(b.Bytes)[:40])
		}
	}
	return out
}

// Every way Go prints or marshals a value, for one value.
func renderings(t *testing.T, v any) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d"} {
		out["fmt "+verb] = fmt.Sprintf(verb, v)
	}
	out["fmt Sprint"] = fmt.Sprint(v)
	out["fmt Sprintln"] = strings.TrimSuffix(fmt.Sprintln(v), "\n")
	for name, h := range map[string]func(*bytes.Buffer) slog.Handler{
		"slog text": func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
		"slog json": func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
	} {
		var b bytes.Buffer
		slog.New(h(&b)).Info("m", "k", v)
		out[name] = b.String()
	}
	if b, err := json.Marshal(v); err == nil {
		out["json"] = string(b)
	} else {
		out["json"] = "error: " + err.Error()
	}
	if b, err := json.Marshal(struct{ K any }{v}); err == nil {
		out["json field"] = string(b)
	}
	if b, err := xml.Marshal(struct{ K any }{v}); err == nil {
		out["xml field"] = string(b)
	}
	var g bytes.Buffer
	if err := gob.NewEncoder(&g).Encode(v); err == nil {
		out["gob"] = g.String()
	} else {
		out["gob"] = "error: " + err.Error()
	}
	return out
}

// The requirement: a holder of a key prints one fixed word in every way,
// and no rendering of anything this package hands out carries a key or a
// certificate's body.
func TestEveryHolderOfAKeyPrintsAFixedWord(t *testing.T) {
	s := newKubeStand(t, "cp-1")
	ctx := ctxT(t)
	if err := s.a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	if err := s.a.Kubernetes(ctx, listNodes); err != nil {
		t.Fatal(err)
	}
	te, ke := s.a.heldTalos(), s.a.heldKube()
	tk, kk := te.key, ke.key
	look := append(append(canaries(t, tk), canaries(t, kk)...), pemBodies(s.f.keysHandedOut)...)

	// held carries a mutex and is never copied: only pointers are holders.
	holders := map[string]any{
		"*Access": s.a, "*held talos": tk, "*held kube": kk, "*entry talos": te, "*entry kube": ke,
	}
	for name, h := range holders {
		for how, got := range renderings(t, h) {
			for _, c := range look {
				if strings.Contains(got, c) {
					t.Errorf("%s by %s carries key material", name, how)
				}
			}
			// The word is the requirement's, not the package's constant.
			if strings.HasPrefix(how, "fmt") && got != "[withheld]" {
				t.Errorf("%s by %s = %q; want %q", name, how, got, "[withheld]")
			}
		}
	}
	for _, h := range []any{s.a, tk, kk} {
		r := renderings(t, h)
		if r["json"] != `"[withheld]"` {
			t.Errorf("%T as JSON = %s", h, r["json"])
		}
		if !strings.Contains(r["slog text"], "k=[withheld]") || !strings.Contains(r["slog json"], `"k":"[withheld]"`) {
			t.Errorf("%T in slog: %q, %q", h, r["slog text"], r["slog json"])
		}
	}
	// What a caller gets in hand: the client's TLS settings hold no key,
	// only the function through which TLS reaches it, so a careless print
	// of a client cannot show one. (The clients themselves are not printed
	// here: a print by reflection races with their own goroutines.)
	cfg := ke.tr.TLSClientConfig
	if len(cfg.Certificates) != 0 || cfg.GetClientCertificate == nil {
		t.Errorf("the Kubernetes transport holds %d certificates in its TLS settings; want 0 and a function", len(cfg.Certificates))
	}
}

// The canaries are seen where they are: without the fixed word the check
// finds the key.
func TestTheCanariesAreFoundInAPlainCertificate(t *testing.T) {
	s := newKubeStand(t, "cp-1")
	if err := s.a.Kubernetes(ctxT(t), listNodes); err != nil {
		t.Fatal(err)
	}
	k := s.a.heldKube().key
	plain := fmt.Sprintf("%+v %x", k.cert.PrivateKey, k.cert.Certificate)
	found := 0
	for _, c := range canaries(t, k) {
		if strings.Contains(plain, c) {
			found++
		}
	}
	if found == 0 {
		t.Error("no canary is found in a printed key: the check is not looking")
	}
}

// A key dropped while a handshake reads it: the two meet under the lock
// (the race detector holds that), and after the drop no key is given.
func TestADropDuringAHandshakeGivesNoKey(t *testing.T) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	h := newHeld(tls.Certificate{PrivateKey: k})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 1000 {
			_, _ = h.get(nil)
		}
	}()
	h.drop()
	wg.Wait()
	if c, err := h.get(nil); c != nil || !errors.Is(err, errDropped) {
		t.Errorf("after the drop: a certificate %v, err %v; want none and errDropped", c != nil, err)
	}
}
