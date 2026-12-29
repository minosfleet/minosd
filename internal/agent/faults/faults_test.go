package faults

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agentdocs"
)

const kitPath = "github.com/minosfleet/minosd/internal/agent/faults"

// imports returns the imports of every Go file of the module that is not a
// test, by the file's path, whatever its build tags and platform: a file
// behind a tag of the release build counts as much as any.
func imports(t *testing.T) map[string][]string {
	t.Helper()
	const root = "../../.."
	out := map[string][]string{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", "testdata", "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		for _, imp := range f.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			out[filepath.ToSlash(rel)] = append(out[filepath.ToSlash(rel)], p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The kit is for tests: no file of the product imports it outside its
// tests, so nothing of it can reach a binary.
func TestNoProductCodeImportsTheKit(t *testing.T) {
	files := imports(t)
	// The walk sees the module, files behind build tags included.
	for _, must := range []string{"web/embed_built.go", "internal/agent/allowlist/gen/load_114.go", "internal/agent/run/run.go"} {
		if _, ok := files[must]; !ok {
			t.Fatalf("the walk does not see %s", must)
		}
	}
	for path, imps := range files {
		if strings.HasPrefix(path, "internal/agent/faults/") {
			continue
		}
		for _, p := range imps {
			if p == kitPath || strings.HasPrefix(p, kitPath+"/") {
				t.Errorf("%s imports the test kit", path)
			}
		}
	}
}

func TestEveryClassIsWhatClientGoSees(t *testing.T) {
	gr := schema.GroupResource{Resource: "secrets"}
	is := map[Class]func(error) bool{
		TooManyRequests: apierrors.IsTooManyRequests,
		Internal:        apierrors.IsInternalError,
		Unavailable:     apierrors.IsServiceUnavailable,
		ServerTimeout:   apierrors.IsServerTimeout,
		ClientTimeout:   func(err error) bool { return errors.Is(err, context.DeadlineExceeded) },
		Conflict:        apierrors.IsConflict,
		NotFound:        apierrors.IsNotFound,
		Forbidden:       apierrors.IsForbidden,
	}
	for _, c := range Classes {
		err := c.Err(gr, "s")
		if !is[c](err) {
			t.Errorf("%v: %v is not of its class", c, err)
		}
		if !strings.Contains(err.Error(), Canary) {
			t.Errorf("%v: the message does not carry the canary: %v", c, err)
		}
	}
	if d, ok := apierrors.SuggestsClientDelay(TooManyRequests.Err(gr, "s")); !ok || d != 1 {
		t.Errorf("429 carries no Retry-After of one second: %d %v", d, ok)
	}
}

func secret(name string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"}}
}

func TestClientFailsAsTold(t *testing.T) {
	ctx := context.Background()
	c := NewCluster(secret("a"), secret("b"))
	cl := c.Client()
	s := cl.CoreV1().Secrets("ns")
	r := cl.Inject(Rule{Verb: "get", Resource: "secrets", Name: "a", Class: Internal, Times: 2})
	for i := range 2 {
		if _, err := s.Get(ctx, "a", metav1.GetOptions{}); !apierrors.IsInternalError(err) {
			t.Fatalf("get %d: %v", i, err)
		}
	}
	if _, err := s.Get(ctx, "a", metav1.GetOptions{}); err != nil {
		t.Fatalf("after two failures: %v", err)
	}
	if _, err := s.Get(ctx, "b", metav1.GetOptions{}); err != nil {
		t.Fatalf("another object failed: %v", err)
	}
	if cl.Hits(r) != 2 || cl.Calls("get", "secrets", "a") != 3 {
		t.Fatalf("hits %d, calls %d", cl.Hits(r), cl.Calls("get", "secrets", "a"))
	}
	cl.Inject(Rule{Verb: "get", Class: Forbidden})
	if _, err := s.Get(ctx, "b", metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("an open rule: %v", err)
	}
	cl.Clear()
	if _, err := s.Get(ctx, "b", metav1.GetOptions{}); err != nil {
		t.Fatalf("after Clear: %v", err)
	}
}

// Updates name the version read; a dry run stores nothing; a second
// client sees what the first wrote.
func TestClientIsOptimistic(t *testing.T) {
	ctx := context.Background()
	c := NewCluster(secret("a"))
	one, two := c.Client().CoreV1().Secrets("ns"), c.Client().CoreV1().Secrets("ns")
	read1, _ := one.Get(ctx, "a", metav1.GetOptions{})
	read2, _ := two.Get(ctx, "a", metav1.GetOptions{})
	dry := read1.DeepCopy()
	dry.StringData = nil
	dry.Data = map[string][]byte{"k": []byte("dry")}
	if _, err := one.Update(ctx, dry, metav1.UpdateOptions{DryRun: []string{metav1.DryRunAll}}); err != nil {
		t.Fatal(err)
	}
	read1.Data = map[string][]byte{"k": []byte("one")}
	if _, err := one.Update(ctx, read1, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	read2.Data = map[string][]byte{"k": []byte("two")}
	if _, err := two.Update(ctx, read2, metav1.UpdateOptions{}); !apierrors.IsConflict(err) {
		t.Fatalf("a stale update was taken: %v", err)
	}
	got, _ := two.Get(ctx, "a", metav1.GetOptions{})
	if string(got.Data["k"]) != "one" || got.ResourceVersion == "" {
		t.Fatalf("the Secret holds %q at version %q", got.Data["k"], got.ResourceVersion)
	}
	// Without a version an update is taken whatever the Secret holds, as
	// the API server takes it.
	read2.ResourceVersion = ""
	if _, err := two.Update(ctx, read2, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("an update without a version was refused: %v", err)
	}
}

func TestForeignListsWhatIsNotOwn(t *testing.T) {
	ctx := context.Background()
	cl := NewCluster(secret("a"), secret("b")).Client()
	s := cl.CoreV1().Secrets("ns")
	a, _ := s.Get(ctx, "a", metav1.GetOptions{})
	_, _ = s.Update(ctx, a, metav1.UpdateOptions{})
	own := Own{Namespace: "ns", Names: map[string][]string{"secrets": {"a"}}}
	if f := cl.Foreign(own); len(f) != 0 {
		t.Fatalf("own requests listed: %v", f)
	}
	b, _ := s.Get(ctx, "b", metav1.GetOptions{})
	_, _ = s.Update(ctx, b, metav1.UpdateOptions{})
	_, _ = s.Create(ctx, secret("c"), metav1.CreateOptions{})
	_ = s.Delete(ctx, "a", metav1.DeleteOptions{})
	_, _ = s.List(ctx, metav1.ListOptions{})
	w, err := s.Watch(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, open := <-w.ResultChan(); open {
		t.Fatal("the watch stream is not closed")
	}
	_, _ = cl.CoreV1().Secrets("other").Get(ctx, "a", metav1.GetOptions{})
	f := cl.Foreign(own)
	// get b, update b, create, delete, list, watch, get in another namespace.
	if len(f) != 7 {
		t.Fatalf("foreign requests: %v", f)
	}
}

type oneNode struct{}

func (oneNode) Close() error { return nil }
func (oneNode) Members(context.Context) ([]observe.Member, error) {
	return []observe.Member{{ID: "n"}}, nil
}
func (oneNode) Version(context.Context, string) (observe.Version, error) {
	return observe.Version{Tag: "v1.14.5"}, nil
}
func (oneNode) MachineStatus(context.Context, string) (observe.MachineStatus, error) {
	return observe.MachineStatus{}, nil
}
func (oneNode) Services(context.Context, string) ([]observe.Service, error)       { return nil, nil }
func (oneNode) EtcdMembers(context.Context, string) ([]observe.EtcdMember, error) { return nil, nil }

func (oneNode) StaticPodStatuses(context.Context, string) ([]observe.StaticPodStatus, error) {
	return nil, nil
}
func (oneNode) KubeletImage(context.Context, string) (string, error) { return "", nil }
func (oneNode) NodeIP(context.Context, string) ([]netip.Addr, error) { return nil, nil }
func (oneNode) EtcdStatus(context.Context, string) (observe.EtcdStatus, error) {
	return observe.EtcdStatus{}, nil
}

func (oneNode) rawConfig(context.Context, string) ([]byte, error) { return []byte(oneConfig), nil }

// oneConfig is the one node's configuration: Talos's loader reads it,
// and without its last byte.
const oneConfig = "version: v1alpha1\nmachine:\n  type: worker\n"

// MachineConfig is the fake's configuration, split as the agent's reader splits it.
func (oneNode) MachineConfig(ctx context.Context, node string) (agentdocs.Machine, error) {
	return splitRead(oneNode{}.rawConfig(ctx, node))
}

func TestTalosFailsAsTold(t *testing.T) {
	ctx := context.Background()
	tl := &Talos{Inner: oneNode{}}
	tl.Fail(Version, "1", TalosFault{Err: Unreachable})
	if _, err := tl.Version(ctx, "1"); !errors.Is(err, Unreachable) {
		t.Fatalf("node 1: %v", err)
	}
	if v, err := tl.Version(ctx, "2"); err != nil || v.Tag != "v1.14.5" {
		t.Fatalf("node 2: %v %v", v, err)
	}
	tl.Fail(Services, "", TalosFault{Hang: true})
	hctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := tl.Services(hctx, "2"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a hung call: %v", err)
	}
	text := func(m agentdocs.Machine, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("a damaged configuration Talos's loader reads: %v", err)
		}
		raw, err := m.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	tl.Fail(MachineConfig, "1", TalosFault{Garble: Truncate(len(oneConfig) - 1)})
	if raw := text(tl.MachineConfig(ctx, "1")); raw != oneConfig[:len(oneConfig)-1] {
		t.Fatalf("truncated: %q", raw)
	}
	// A text Talos's loader does not read is unreadable, as the agent's
	// readers say of one.
	tl.Fail(MachineConfig, "1", TalosFault{Garble: Truncate(3)})
	if _, err := tl.MachineConfig(ctx, "1"); !errors.Is(err, agentdocs.ErrUnreadable) {
		t.Fatal("truncated to no configuration: read")
	}
	tl.Fail(MachineConfig, "1", TalosFault{Garble: Flip(len(oneConfig) - 6)})
	if raw := text(tl.MachineConfig(ctx, "1")); raw == oneConfig || len(raw) != len(oneConfig) {
		t.Fatalf("flipped: %q", raw)
	}
	tl.Clear()
	if _, err := tl.Version(ctx, "1"); err != nil || tl.Calls(Version, "1") != 2 {
		t.Fatalf("after Clear: %v, %d calls", err, tl.Calls(Version, "1"))
	}
}

func TestClockJumps(t *testing.T) {
	var c Clock
	c.Set(-3 * time.Hour)
	if d := time.Until(c.Now()); d > -3*time.Hour+time.Minute || d < -3*time.Hour-time.Minute {
		t.Fatalf("behind by %v", d)
	}
}

func (oneNode) KernelRelease(context.Context, string) (string, error) {
	return "", errors.New("not read in this test")
}

func (oneNode) BootTime(context.Context, string) (time.Time, error) {
	return time.Time{}, errors.New("not read in this test")
}
