package observe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"k8s.io/client-go/rest"
)

// A Table as the API server answers "kubectl get deployments -n kube-system"
// with includeObject=None: printed columns, no objects.
const deploymentsTable = `{"kind":"Table","apiVersion":"meta.k8s.io/v1","metadata":{"resourceVersion":"1"},
"columnDefinitions":[{"name":"Name","type":"string"},{"name":"Ready","type":"string"},{"name":"Up-to-date","type":"integer"},
{"name":"Available","type":"integer"},{"name":"Age","type":"string"},{"name":"Containers","type":"string","priority":1},
{"name":"Images","type":"string","priority":1},{"name":"Selector","type":"string","priority":1}],
"rows":[{"cells":["coredns","2/2",2,2,"5d","coredns","registry.k8s.io/coredns/coredns:v1.12.4","k8s-app=kube-dns"],"object":null},
{"cells":["LEAK Not A Name","0/1",0,0,"1m","LEAK-container","LEAK not an image,registry.k8s.io/x:v1","LEAK=selector"]}]}`

const daemonSetsTable = `{"kind":"Table","apiVersion":"meta.k8s.io/v1","metadata":{},
"columnDefinitions":[{"name":"Name"},{"name":"Desired"},{"name":"Current"},{"name":"Ready"},{"name":"Up-to-date"},
{"name":"Available"},{"name":"Node Selector"},{"name":"Age"},{"name":"Containers"},{"name":"Images"},{"name":"Selector"}],
"rows":[{"cells":["kube-flannel",3,3,2,3,2,"<none>","5d","kube-flannel","ghcr.io/flannel-io/flannel:v0.27.4","app=flannel"]}]}`

// recordingServer answers the two lists and records every request.
type recordingServer struct {
	mu       sync.Mutex
	requests []*http.Request
	answer   map[string]string
	status   int
}

func (s *recordingServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r.Clone(context.Background()))
	s.mu.Unlock()
	if s.status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"LEAK in a message"}`))
		return
	}
	body, ok := s.answer[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

func readerFor(t *testing.T, s *recordingServer) SystemWorkloads {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	r, err := NewSystemWorkloads(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The request form: GET, the Table form in Accept and nothing else, the two
// lists of kube-system, includeObject=None, the limit and the timeout, no
// other parameter, no body. The agent never asks for the objects themselves.
func TestTheWorkloadsAreAskedForAsTablesWithoutObjects(t *testing.T) {
	s := &recordingServer{answer: map[string]string{
		"/apis/apps/v1/namespaces/kube-system/deployments": deploymentsTable,
		"/apis/apps/v1/namespaces/kube-system/daemonsets":  daemonSetsTable,
	}}
	r := readerFor(t, s)
	ds, err := r.Deployments(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dss, err := r.DaemonSets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.requests) != 2 {
		t.Fatalf("%d requests were made, want 2", len(s.requests))
	}
	paths := []string{}
	for _, q := range s.requests {
		paths = append(paths, q.URL.Path)
		if q.Method != http.MethodGet {
			t.Errorf("%s %s: only GET is asked", q.Method, q.URL.Path)
		}
		if got := q.Header.Values("Accept"); len(got) != 1 || got[0] != TableAccept {
			t.Errorf("%s: Accept is %q, want exactly %q", q.URL.Path, got, TableAccept)
		}
		// client-go adds the request's timeout (KubeTimeout) as a parameter
		// of its own.
		want := url.Values{"includeObject": {"None"}, "limit": {"256"}, "timeout": {"30s"}}
		if q.URL.Query().Encode() != want.Encode() {
			t.Errorf("%s: the query is %q, want %q", q.URL.Path, q.URL.RawQuery, want.Encode())
		}
		if q.ContentLength > 0 {
			t.Errorf("%s: a request with a body", q.URL.Path)
		}
	}
	slices.Sort(paths)
	if strings.Join(paths, " ") != "/apis/apps/v1/namespaces/kube-system/daemonsets /apis/apps/v1/namespaces/kube-system/deployments" {
		t.Errorf("the paths asked are %v", paths)
	}
	if d := ds.Items; len(d) != 2 || ds.More || d[0].Name != "coredns" || d[0].Ready != 2 || d[0].Desired != 2 || d[0].Images[0] != "registry.k8s.io/coredns/coredns:v1.12.4" {
		t.Errorf("deployments: %+v", ds)
	}
	if d := dss.Items; len(d) != 1 || dss.More || d[0].Name != "kube-flannel" || d[0].Desired != 3 || d[0].Ready != 2 {
		t.Errorf("daemonsets: %+v", dss)
	}
}

// An answer that carries the objects (a server that ignored
// includeObject=None), or is not a Table of the columns read, is refused
// whole: nothing of it is used.
func TestAnAnswerWithObjectsIsRefused(t *testing.T) {
	withObject := strings.Replace(deploymentsTable, `"object":null`, `"object":{"kind":"PartialObjectMetadata"}`, 1)
	noImages := strings.Replace(deploymentsTable, `{"name":"Images","type":"string","priority":1}`, `{"name":"Imgs","type":"string","priority":1}`, 1)
	for name, body := range map[string]string{
		"object":    withObject,
		"not table": `{"kind":"DeploymentList","apiVersion":"apps/v1","items":[]}`,
		"columns":   noImages,
	} {
		s := &recordingServer{answer: map[string]string{"/apis/apps/v1/namespaces/kube-system/deployments": body}}
		if ws, err := readerFor(t, s).Deployments(context.Background()); err == nil {
			t.Errorf("%s: taken: %+v", name, ws)
		}
	}
}

// A list the API server would go on with keeps its first rows and says that
// there are more: it is not refused.
func TestALongListKeepsItsFirstRows(t *testing.T) {
	body := strings.Replace(deploymentsTable, `"resourceVersion":"1"`, `"continue":"abc"`, 1)
	s := &recordingServer{answer: map[string]string{"/apis/apps/v1/namespaces/kube-system/deployments": body}}
	ws, err := readerFor(t, s).Deployments(context.Background())
	if err != nil || !ws.More || len(ws.Items) != 2 {
		t.Errorf("a list with more: %+v, %v", ws, err)
	}
}

type fakeWorkloads struct {
	deployments, daemonSets []Workload
	more                    bool
	err                     error
}

func (f fakeWorkloads) Deployments(context.Context) (Workloads, error) {
	return Workloads{Items: f.deployments, More: f.more}, f.err
}
func (f fakeWorkloads) DaemonSets(context.Context) (Workloads, error) {
	return Workloads{Items: f.daemonSets}, f.err
}

// The snapshot carries the components: names, images in clear only in the
// form of an image, counts, and nothing of what failed the forms; the
// owner's own static pod and the node name in a static pod's id never.
func TestCollectComponents(t *testing.T) {
	cp := "10.0.0.2"
	f := clusterOfOne(t, cp)
	c := collector(f, testKey(t))
	c.Workloads = fakeWorkloads{deployments: []Workload{
		{Name: "coredns", Images: []string{"registry.k8s.io/coredns/coredns:v1.12.4"}, Desired: 2, Ready: 2},
		{Name: "LEAK Not A Name", Images: []string{"LEAK not an image"}, Desired: 1},
	}, daemonSets: []Workload{{Name: "kube-flannel", Images: []string{"ghcr.io/flannel-io/flannel:v0.27.4"}, Desired: 3, Ready: 2}}}
	snap, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "LEAK") {
		t.Fatalf("a marker left: %s", raw)
	}
	got := map[string]Object{}
	for _, o := range snap.Objects {
		if IsComponentKind(o.Kind) {
			got[o.Kind+" "+o.Machine+" "+o.Name.Clear] = o
		}
	}
	for _, want := range []string{
		KindStaticPod + " " + cp + " kube-apiserver",
		KindStaticPod + " " + cp + " kube-scheduler",
		KindEtcdStatus + " " + cp + " ",
		KindKubeletStatus + " " + cp + " ",
		KindDeployment + "  coredns",
		KindDaemonSet + "  kube-flannel",
	} {
		if _, ok := got[want]; !ok {
			t.Errorf("no %q in %v", want, keysOf(got))
		}
	}
	if len(got) != 7 { // the six above and the deployment whose name is a digest
		t.Errorf("%d component objects: %v", len(got), keysOf(got))
	}
	api := got[KindStaticPod+" "+cp+" kube-apiserver"]
	if v := fieldValue(api, "images[0]"); v.Clear != "registry.k8s.io/kube-apiserver:v1.35.0" {
		t.Errorf("the image of the API server: %+v", v)
	}
	for path, want := range map[string]string{"version": "3.6.5", "memberId": "abc", "errors": "2", "hasLeader": "true"} {
		if v := fieldValue(got[KindEtcdStatus+" "+cp+" "], path); v.Kind != KindClear || v.Clear != want {
			t.Errorf("etcd's %s: %+v, want %q in clear", path, v, want)
		}
	}
	if v := fieldValue(got[KindStaticPod+" "+cp+" kube-scheduler"], "images[0]"); v.Kind != KindDigest {
		t.Errorf("an image that is not in the form of one: %+v", v)
	}

	// Without the hub's word, none of it is sent.
	without := WithoutComponents(snap)
	for _, o := range without.Objects {
		if IsComponentKind(o.Kind) {
			t.Errorf("%s is left in a snapshot without components", o.Kind)
		}
	}
	if len(without.Objects) == len(snap.Objects) {
		t.Error("nothing was taken out")
	}
}

// A list that is refused (no Role in kube-system: an agent attached by an
// older minosctl) is a problem of the cluster, and the rest is read.
func TestAWorkloadListRefusedIsAProblem(t *testing.T) {
	s := &recordingServer{status: http.StatusForbidden}
	c := collector(clusterOfOne(t, "10.0.0.2"), testKey(t))
	c.Workloads = readerFor(t, s)
	snap, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	denied := 0
	for _, p := range snap.Problems {
		if (p.What == KindDeployment || p.What == KindDaemonSet) && p.Machine == "" && p.Code == ProblemDenied {
			denied++
		}
	}
	if denied != 2 {
		t.Errorf("problems: %+v", snap.Problems)
	}
	raw, _ := json.Marshal(snap)
	if strings.Contains(string(raw), "LEAK") {
		t.Fatalf("a marker left: %s", raw)
	}
}

func clusterOfOne(t *testing.T, cp string) *fakeTalos {
	t.Helper()
	return &fakeTalos{
		members:  []Member{{ID: "LEAK-node-1", Hostname: "cp-1", MachineType: "controlplane", ControlPlane: true, Addresses: []netip.Addr{netip.MustParseAddr(cp)}}},
		versions: map[string]Version{cp: {Tag: "v1.14.5", OS: "linux", Arch: "arm64"}},
		configs:  map[string][]byte{cp: generatedConfig(t, machine.TypeControlPlane)},
	}
}

func keysOf(m map[string]Object) []string { return sortedKeys(m) }

func fieldValue(o Object, path string) Value {
	for _, f := range o.Fields {
		if f.Path == path {
			return f.Value
		}
	}
	return Value{}
}

// Sixteen images of one object are sent; a seventeenth is not, and the flag
// imagesCut says that there were more. Sixteen alone carry no flag.
func TestImagesAreCutAtSixteen(t *testing.T) {
	images := func(n int) []string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("registry.k8s.io/x%d:v1", i))
		}
		return out
	}
	c := collector(clusterOfOne(t, "10.0.0.2"), testKey(t))
	c.Workloads = fakeWorkloads{deployments: []Workload{{Name: "sixteen", Images: images(16)}, {Name: "seventeen", Images: images(17)}}}
	snap, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range snap.Objects {
		if o.Kind != KindDeployment {
			continue
		}
		n, cut := 0, fieldValue(o, "imagesCut")
		for _, f := range o.Fields {
			if strings.HasPrefix(f.Path, "images[") {
				n++
			}
		}
		switch o.Name.Clear {
		case "sixteen":
			if n != 16 || !cut.IsZero() {
				t.Errorf("sixteen images: %d sent, cut %+v", n, cut)
			}
		case "seventeen":
			if n != 16 || cut.Clear != "true" {
				t.Errorf("seventeen images: %d sent, cut %+v", n, cut)
			}
		}
	}
	for _, p := range snap.Problems {
		if p.What == KindDeployment {
			t.Errorf("many images of one workload made a problem of the list: %+v", p)
		}
	}
}

// A Table of more rows than the agent reads keeps the first 256 and says
// that there are more, also without a continue token.
func TestAListOfMoreThan256KeepsTheFirst256(t *testing.T) {
	var rows []string
	for i := range MaxWorkloads + 1 {
		rows = append(rows, fmt.Sprintf(`{"cells":["d%d","1/1",1,1,"1d","c","registry.k8s.io/x:v1","s"]}`, i))
	}
	body := `{"kind":"Table","apiVersion":"meta.k8s.io/v1","metadata":{},"columnDefinitions":[{"name":"Name"},{"name":"Ready"},{"name":"Up-to-date"},{"name":"Available"},{"name":"Age"},{"name":"Containers"},{"name":"Images"},{"name":"Selector"}],"rows":[` + strings.Join(rows, ",") + `]}`
	ws, err := parseTable([]byte(body), deploymentColumns)
	if err != nil || !ws.More || len(ws.Items) != MaxWorkloads || ws.Items[MaxWorkloads-1].Name != fmt.Sprintf("d%d", MaxWorkloads-1) {
		t.Errorf("257 rows: %d kept, more %v, %v", len(ws.Items), ws.More, err)
	}
	exact := `{"kind":"Table","apiVersion":"meta.k8s.io/v1","metadata":{},"columnDefinitions":[{"name":"Name"},{"name":"Ready"},{"name":"Up-to-date"},{"name":"Available"},{"name":"Age"},{"name":"Containers"},{"name":"Images"},{"name":"Selector"}],"rows":[` + strings.Join(rows[:MaxWorkloads], ",") + `]}`
	if ws, err := parseTable([]byte(exact), deploymentColumns); err != nil || ws.More || len(ws.Items) != MaxWorkloads {
		t.Errorf("256 rows: %d kept, more %v, %v", len(ws.Items), ws.More, err)
	}
}

// A member id of zero names no member: it is left out, since the hub refuses
// a chunk that holds it. Every other id is sent in hexadecimal.
func TestAnEtcdMemberIDOfZeroIsLeftOut(t *testing.T) {
	for id, want := range map[uint64]string{0: "", 0xabc: "abc", 1<<64 - 1: "ffffffffffffffff"} {
		var b builder
		b.etcdStatus("10.0.0.1", EtcdStatus{Version: "3.6.5", MemberID: id, HasLeader: true})
		got := fieldValue(b.snap.Objects[0], "memberId")
		if got.Clear != want || (want == "" && got != (Value{})) {
			t.Errorf("member id %d: sent %+v, want %q", id, got, want)
		}
	}
	without := WithoutEtcdMemberStatus(Snapshot{Objects: []Object{{Kind: KindEtcdStatus, Fields: []Field{
		{Path: "errors"}, {Path: "hasLeader"}, {Path: "memberId"}, {Path: "version", Value: Value{Kind: KindClear, Clear: "3.6.5"}}}}}})
	if f := without.Objects[0].Fields; len(f) != 1 || f[0].Path != "version" {
		t.Errorf("without etcd's member status: %+v, want the version alone", f)
	}
}
