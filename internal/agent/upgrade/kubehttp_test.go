package upgrade

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/signature"
)

// The recorded registry answers of the Kubernetes images (internal/ocisig
// keeps them), served over HTTP for registry.k8s.io and ghcr.io alike.
const ociKube = "../../ocisig/testdata/kube/"

type kubeHTTP struct {
	mu     sync.Mutex
	files  map[string][]byte
	types  map[string]string
	lie    map[string][]byte // what a GET of the path sends instead
	served int64             // body bytes the client read
}

func digestHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func newKubeHTTP(t *testing.T) (*kubeHTTP, http.RoundTripper) {
	t.Helper()
	read := func(f string) []byte {
		b, err := os.ReadFile(ociKube + f)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	k := &kubeHTTP{files: map[string][]byte{}, types: map[string]string{}, lie: map[string][]byte{}}
	put := func(path, typ string, b []byte) { k.files[path], k.types[path] = b, typ }
	manifest := func(repo, tag, typ string, b []byte) {
		put("/v2/"+repo+"/manifests/sha256:"+digestHex(b), typ, b)
		if tag != "" {
			put("/v2/"+repo+"/manifests/"+tag, typ, b)
		}
	}
	list := read("kube-apiserver-v1.37.3.list.json")
	manifest("kube-apiserver", "v1.37.3", "application/vnd.docker.distribution.manifest.list.v2+json", list)
	sig := read("kube-apiserver.sig.json")
	manifest("kube-apiserver", "sha256-"+digestHex(list)+".sig", "application/vnd.oci.image.manifest.v1+json", sig)
	var m struct {
		Layers []struct{ Digest string } `json:"layers"`
	}
	if err := json.Unmarshal(sig, &m); err != nil {
		t.Fatal(err)
	}
	for _, l := range m.Layers {
		put("/v2/kube-apiserver/blobs/"+l.Digest, "application/octet-stream", read("kube-apiserver."+strings.TrimPrefix(l.Digest, "sha256:")+".payload"))
	}
	idx := read("kubelet-v1.37.3.index.json")
	manifest("siderolabs/kubelet", "v1.37.3", "application/vnd.oci.image.index.v1+json", idx)
	manifest("siderolabs/kubelet", "sha256-"+digestHex(idx), "application/vnd.oci.image.index.v1+json", read("kubelet-v1.37.3.tag-index.json"))
	manifest("siderolabs/kubelet", "", "application/vnd.oci.image.manifest.v1+json", read("kubelet-v1.37.3.signature.manifest.json"))
	b := read("kubelet-v1.37.3.sigstore.json")
	put("/v2/siderolabs/kubelet/blobs/sha256:"+digestHex(b), "application/octet-stream", b)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k.mu.Lock()
		body, ok := k.files[r.URL.Path]
		typ := k.types[r.URL.Path]
		lie, lying := k.lie[r.URL.Path]
		k.mu.Unlock()
		if r.URL.Path == "/v2/" {
			return
		}
		if !ok {
			http.Error(w, `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", typ)
		w.Header().Set("Docker-Content-Digest", "sha256:"+digestHex(body))
		if r.Method == http.MethodHead {
			// The registry's word of the size: the true one, also when
			// its GET then lies.
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			return
		}
		if lying {
			body = lie // sent chunked: no length said
		} else {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	return k, rewrite{k: k, host: host}
}

// rewrite sends every request to the test server and counts the body
// bytes the client reads.
type rewrite struct {
	k    *kubeHTTP
	host string
}

func (rw rewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.URL.Scheme, r.URL.Host, r.Host = "http", rw.host, rw.host
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	resp.Body = &counted{rc: resp.Body, k: rw.k}
	return resp, nil
}

type counted struct {
	rc io.ReadCloser
	k  *kubeHTTP
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.rc.Read(p)
	c.k.mu.Lock()
	c.k.served += int64(n)
	c.k.mu.Unlock()
	return n, err
}

func (c *counted) Close() error { return c.rc.Close() }

// The agent's checker over HTTP, through its own registry reader: the
// recorded images pass, and a registry that sends more than it said, or
// more than any answer may hold, is refused on both paths with no more
// than the bound read of the answer.
func TestTheImageCheckOverHTTP(t *testing.T) {
	v, err := signature.NewKube()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, image := range []string{"registry.k8s.io/kube-apiserver:v1.37.3", "ghcr.io/siderolabs/kubelet:v1.37.3"} {
		_, rt := newKubeHTTP(t)
		if d, why := NewKubeImages(rt, v).Check(ctx, image); why != "" || d == "" {
			t.Errorf("%s: %q, %q", image, d, why)
		}
	}
	huge := bytes.Repeat([]byte(" "), 8<<20)
	for _, tc := range []struct {
		name, image string
		path        func(k *kubeHTTP) string
	}{
		{"a .sig manifest longer than its HEAD said", "registry.k8s.io/kube-apiserver:v1.37.3", func(k *kubeHTTP) string {
			for p := range k.files {
				if strings.HasPrefix(p, "/v2/kube-apiserver/manifests/sha256:") && strings.Contains(string(k.files[p]), "simplesigning") {
					return p
				}
			}
			return ""
		}},
		{"a referrers list of 8 MiB", "ghcr.io/siderolabs/kubelet:v1.37.3", func(k *kubeHTTP) string {
			for p := range k.files {
				if strings.HasPrefix(p, "/v2/siderolabs/kubelet/manifests/sha256-") {
					return p
				}
			}
			return ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k, rt := newKubeHTTP(t)
			p := tc.path(k)
			if p == "" {
				t.Fatal("no such answer recorded")
			}
			k.lie[p] = huge
			_, why := NewKubeImages(rt, v).Check(ctx, tc.image)
			if why != ReasonImageSigInvalid {
				t.Errorf("refused %q", why)
			}
			if k.served > 2*MaxKubeResponse {
				t.Errorf("%d bytes read of the answers", k.served)
			}
		})
	}
}

// stutter gives its data, then one empty read, then more data.
type stutter struct {
	data  []byte
	at    int
	empty bool
}

func (s *stutter) Read(p []byte) (int, error) {
	if s.at == 8 && !s.empty {
		s.empty = true
		return 0, nil
	}
	if s.at >= len(s.data) {
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), 8-s.at%8)], s.data[s.at:])
	s.at += n
	return n, nil
}

func (s *stutter) Close() error { return nil }

// The body's bound gives nothing past it, also when the read of the probe
// byte comes back empty: an answer exactly at the bound ends, a longer one
// is refused.
func TestABoundedBodyGivesNothingPastItsBound(t *testing.T) {
	for _, tc := range []struct {
		size int
		err  error
	}{{8, nil}, {200, ErrResponseTooLarge}} {
		b := &boundedBody{rc: &stutter{data: bytes.Repeat([]byte("x"), tc.size)}, left: 8}
		got, err := io.ReadAll(b)
		if len(got) > 8 || !errors.Is(err, tc.err) {
			t.Errorf("a body of %d: read %d bytes, %v", tc.size, len(got), err)
		}
	}
}
