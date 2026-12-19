// Package talosbase is the one configuration model's core: Talos's
// generated configuration for a cluster (the base), the settings that turn
// the base into what a machine runs (the difference), and the base with
// settings patched in (the render).
//
// Talos's own generator and patcher do the work; this package only chooses
// their inputs and writes the difference in Talos's own patch language: a
// strategic merge patch of deletions (`$patch: delete`), then one of
// values. A list or a value that differs is deleted and stated again,
// because Talos's merge appends to a list.
//
// The base needs the cluster's secrets bundle, which only a control
// plane's configuration holds whole. Whatever this package returns can hold
// those secrets: nothing of it may leave the agent unredacted.
package talosbase

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"go.yaml.in/yaml/v3"
)

// Errors. None of them quotes a value of a configuration.
var (
	// ErrNoBundle: the configuration does not hold the cluster's whole
	// secrets bundle; a worker's never does.
	ErrNoBundle = errors.New("talosbase: the configuration does not hold the cluster's secrets bundle (a control plane's does)")
	// ErrNoIdentity: the cluster's name, endpoint or Kubernetes version
	// cannot be read from the configuration.
	ErrNoIdentity = errors.New("talosbase: the cluster's name, endpoint or Kubernetes version cannot be read")
	// ErrRole: the role is neither a control plane nor a worker.
	ErrRole = errors.New("talosbase: a base is made for a control plane or a worker only")
	// ErrNotGenerated: Talos's generator refused the inputs.
	ErrNotGenerated = errors.New("talosbase: Talos's generator refused the inputs")
	// ErrNotRendered: Talos's patcher refused the settings.
	ErrNotRendered = errors.New("talosbase: Talos's patcher refused the settings")
	// ErrUnreadable: a configuration cannot be read or encoded.
	ErrUnreadable = errors.New("talosbase: a configuration cannot be read")
)

// Contracts are the version contracts a base is made for, oldest first:
// the lines the hub supports and the one before them, which a cluster
// created earlier and upgraded may still be closest to.
func Contracts() []*config.VersionContract {
	return []*config.VersionContract{config.TalosVersion1_12, config.TalosVersion1_13, config.TalosVersion1_14}
}

// Inputs are what Talos's generator takes besides the bundle and the role.
type Inputs struct {
	ClusterName string
	Endpoint    string
	// Kubernetes is the version without its "v", as generate takes it.
	Kubernetes string
	Contract   *config.VersionContract
}

// kubeTag finds the version in a Kubernetes component's image reference.
var kubeTag = regexp.MustCompile(`:v([0-9]+\.[0-9]+\.[0-9]+[0-9A-Za-z.+-]*)$`)

// InputsOf reads the generator's inputs from a machine's live configuration:
// the cluster's name and endpoint, and the Kubernetes version its kubelet
// runs. The contract is the caller's: no configuration records it.
func InputsOf(live config.Provider, contract *config.VersionContract) (in Inputs, err error) {
	defer func() {
		if recover() != nil {
			in, err = Inputs{}, ErrNoIdentity
		}
	}()
	cc := live.K8sClusterConfig()
	if cc == nil || cc.ClusterName() == "" || cc.ClusterEndpoint() == nil {
		return Inputs{}, ErrNoIdentity
	}
	k := live.K8sKubeletConfig()
	if k == nil {
		return Inputs{}, ErrNoIdentity
	}
	m := kubeTag.FindStringSubmatch(k.Image())
	if m == nil {
		return Inputs{}, ErrNoIdentity
	}
	return Inputs{
		ClusterName: cc.ClusterName(),
		Endpoint:    cc.ClusterEndpoint().String(),
		Kubernetes:  m[1],
		Contract:    contract,
	}, nil
}

// BundleOf is the cluster's secrets bundle as a control plane's
// configuration holds it. A configuration without the CA keys (a worker's)
// gives ErrNoBundle.
func BundleOf(controlPlane config.Provider) (b *secrets.Bundle, err error) {
	defer func() {
		if recover() != nil {
			b, err = nil, ErrNoBundle
		}
	}()
	b, err = secrets.NewBundleFromConfig(secrets.NewClock(), controlPlane)
	if err != nil {
		return nil, ErrNoBundle
	}
	c := b.Certs
	if c == nil || c.OS == nil || len(c.OS.Key) == 0 || c.K8s == nil || len(c.K8s.Key) == 0 ||
		c.Etcd == nil || len(c.Etcd.Key) == 0 || c.K8sAggregator == nil || len(c.K8sAggregator.Key) == 0 ||
		c.K8sServiceAccount == nil || len(c.K8sServiceAccount.Key) == 0 {
		return nil, ErrNoBundle
	}
	return b, nil
}

// Base is Talos's generated configuration for a machine of the role.
func Base(in Inputs, bundle *secrets.Bundle, role machine.Type) (p config.Provider, err error) {
	if role != machine.TypeControlPlane && role != machine.TypeWorker {
		return nil, ErrRole
	}
	defer func() {
		if recover() != nil {
			p, err = nil, ErrNotGenerated
		}
	}()
	gi, err := generate.NewInput(in.ClusterName, in.Endpoint, in.Kubernetes,
		generate.WithVersionContract(in.Contract), generate.WithSecretsBundle(bundle))
	if err != nil {
		return nil, ErrNotGenerated
	}
	p, err = gi.Config(role)
	if err != nil {
		return nil, ErrNotGenerated
	}
	return p, nil
}

// Settings are what turns a base into a configuration, as two texts of
// Talos's strategic merge patches, applied in this order. Either may be
// empty.
type Settings struct {
	// Deletions removes from the base what the configuration lacks, and
	// every list or value that the Sets state again.
	Deletions []byte
	// Sets states every value the configuration holds otherwise than the
	// base, and every document the base lacks.
	Sets []byte
}

// Lines counts the lines of both texts: the size of the settings, which
// tells contracts apart.
func (s Settings) Lines() int {
	return bytes.Count(s.Deletions, []byte("\n")) + bytes.Count(s.Sets, []byte("\n"))
}

// Empty says that the configuration is the base.
func (s Settings) Empty() bool { return len(s.Deletions) == 0 && len(s.Sets) == 0 }

// Patches are the settings as Talos's patcher takes them, in order.
func (s Settings) Patches() ([]configpatcher.Patch, error) {
	var out []configpatcher.Patch
	for _, t := range [][]byte{s.Deletions, s.Sets} {
		if len(t) == 0 {
			continue
		}
		p, err := configpatcher.LoadPatch(t)
		if err != nil {
			return nil, ErrNotRendered
		}
		out = append(out, p)
	}
	return out, nil
}

// doc is one document of a configuration, parsed after Talos's encoding:
// head holds apiVersion, kind and name (empty for v1alpha1), body the rest.
type doc struct {
	head map[string]any
	body map[string]any
}

const v1alpha1ID = "v1alpha1"

// documents parses a configuration into its documents by id: "v1alpha1",
// or "apiVersion/kind/name".
func documents(c config.Provider) (map[string]doc, []string, error) {
	b, err := c.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return nil, nil, ErrUnreadable
	}
	out := map[string]doc{}
	var order []string
	dec := yaml.NewDecoder(bytes.NewReader(b))
	for {
		var m map[string]any
		err := dec.Decode(&m)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, ErrUnreadable
		}
		if m == nil {
			continue
		}
		head := map[string]any{}
		id := v1alpha1ID
		if _, legacy := m["version"]; !legacy || m["kind"] != nil {
			for _, k := range []string{"apiVersion", "kind", "name"} {
				if v, ok := m[k]; ok {
					head[k] = v
					delete(m, k)
				}
			}
			id = fmt.Sprintf("%v/%v/%v", head["apiVersion"], head["kind"], head["name"])
		}
		if _, dup := out[id]; dup {
			return nil, nil, ErrUnreadable
		}
		out[id] = doc{head: head, body: m}
		order = append(order, id)
	}
	return out, order, nil
}

// Difference is the settings that turn base into live: base patched with
// them gives live, every document equal after parsing (Equal).
func Difference(base, live config.Provider) (Settings, error) {
	bd, _, err := documents(base)
	if err != nil {
		return Settings{}, err
	}
	ld, _, err := documents(live)
	if err != nil {
		return Settings{}, err
	}
	var dels, sets []map[string]any
	for _, id := range ids(bd, ld) {
		b, inBase := bd[id]
		l, inLive := ld[id]
		switch {
		case inLive && !inBase:
			sets = append(sets, with(clone(l.head), l.body))
		case inBase && !inLive:
			d := clone(b.head)
			d["$patch"] = "delete"
			dels = append(dels, d)
		default:
			del, set := map[string]any{}, map[string]any{}
			diff(b.body, l.body, del, set)
			if len(del) > 0 {
				dels = append(dels, with(clone(b.head), del))
			}
			if len(set) > 0 {
				sets = append(sets, with(clone(l.head), set))
			}
		}
	}
	d, err := stream(dels)
	if err != nil {
		return Settings{}, err
	}
	s, err := stream(sets)
	if err != nil {
		return Settings{}, err
	}
	return Settings{Deletions: d, Sets: s}, nil
}

// diff fills del with the keys of b that l lacks, and with every list or
// value l holds otherwise (so that set states it again whole); and set
// with every value of l that b lacks or holds otherwise. Maps are compared
// key by key.
func diff(b, l, del, set map[string]any) {
	for k, lv := range l {
		bv, ok := b[k]
		if !ok {
			set[k] = lv
			continue
		}
		if reflect.DeepEqual(bv, lv) {
			continue
		}
		bm, bMap := bv.(map[string]any)
		lm, lMap := lv.(map[string]any)
		if bMap && lMap {
			d, s := map[string]any{}, map[string]any{}
			diff(bm, lm, d, s)
			if len(d) > 0 {
				del[k] = d
			}
			if len(s) > 0 {
				set[k] = s
			}
			continue
		}
		// A list, a value or a change of type: Talos's merge would append
		// to a list and keep a map's keys, so the old one goes first.
		del[k] = map[string]any{"$patch": "delete"}
		set[k] = lv
	}
	for k := range b {
		if _, ok := l[k]; !ok {
			del[k] = map[string]any{"$patch": "delete"}
		}
	}
}

// Render is the base with the settings patched in by Talos's patcher.
func Render(base config.Provider, s Settings) (p config.Provider, err error) {
	defer func() {
		if recover() != nil {
			p, err = nil, ErrNotRendered
		}
	}()
	patches, err := s.Patches()
	if err != nil {
		return nil, err
	}
	out, err := configpatcher.Apply(configpatcher.WithConfig(base), patches)
	if err != nil {
		return nil, ErrNotRendered
	}
	p, err = out.Config()
	if err != nil {
		return nil, ErrNotRendered
	}
	return p, nil
}

// Equal compares two configurations document by document after parsing,
// and names what differs: a document one of them lacks ("+id" in b only,
// "-id" in a only), or a path inside a document ("id .a.b"). The order of
// documents and of keys is not compared: Talos reads neither.
func Equal(a, b config.Provider) ([]string, error) {
	ad, _, err := documents(a)
	if err != nil {
		return nil, err
	}
	bd, _, err := documents(b)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, id := range ids(ad, bd) {
		x, inA := ad[id]
		y, inB := bd[id]
		switch {
		case !inB:
			out = append(out, "-"+id)
		case !inA:
			out = append(out, "+"+id)
		default:
			for _, p := range paths(x.body, y.body, "") {
				out = append(out, id+" "+p)
			}
		}
	}
	return out, nil
}

// Choice is the contract whose base needs the fewest settings for a
// configuration, and the size of the settings for every contract tried.
type Choice struct {
	Contract *config.VersionContract
	Lines    map[string]int
}

// InferContract tries every contract of Contracts and takes the one whose
// base needs the fewest settings to become live; on a tie, the newer. A
// wrong choice changes no machine: the render of any base with its
// difference is live. It only writes more of Talos's defaults down as
// settings.
func InferContract(live config.Provider, bundle *secrets.Bundle, role machine.Type) (Choice, error) {
	ch := Choice{Lines: map[string]int{}}
	best := -1
	for _, c := range Contracts() {
		in, err := InputsOf(live, c)
		if err != nil {
			return Choice{}, err
		}
		base, err := Base(in, bundle, role)
		if err != nil {
			return Choice{}, err
		}
		s, err := Difference(base, live)
		if err != nil {
			return Choice{}, err
		}
		n := s.Lines()
		ch.Lines[c.String()] = n
		if best < 0 || n <= best {
			best, ch.Contract = n, c
		}
	}
	return ch, nil
}

// Load reads a configuration as a machine returns it, without Talos's
// validation (a running configuration is not judged here).
func Load(raw []byte) (config.Provider, error) {
	p, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		return nil, ErrUnreadable
	}
	return p, nil
}

func with(dst, src map[string]any) map[string]any {
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func clone(m map[string]any) map[string]any { return with(map[string]any{}, m) }

// stream writes documents as one YAML stream, each with its keys sorted
// (yaml.v3 sorts map keys), so that the same settings give the same text.
func stream(ds []map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	for i, d := range ds {
		if i > 0 {
			buf.WriteString("---\n")
		}
		b, err := yaml.Marshal(d)
		if err != nil {
			return nil, ErrUnreadable
		}
		buf.Write(b)
	}
	return buf.Bytes(), nil
}

func ids(a, b map[string]doc) []string {
	var out []string
	for k := range a {
		out = append(out, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func paths(a, b any, at string) []string {
	if reflect.DeepEqual(a, b) {
		return nil
	}
	am, aMap := a.(map[string]any)
	bm, bMap := b.(map[string]any)
	if !aMap || !bMap {
		return []string{at}
	}
	keys := map[string]bool{}
	for k := range am {
		keys[k] = true
	}
	for k := range bm {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	slices.Sort(sorted)
	var out []string
	for _, k := range sorted {
		out = append(out, paths(am[k], bm[k], at+"."+strings.ReplaceAll(k, ".", `\.`))...)
	}
	return out
}
