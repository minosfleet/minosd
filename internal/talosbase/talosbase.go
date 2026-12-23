// Package talosbase is the one configuration model's core: Talos's
// generated configuration for a cluster (the base), the settings that turn
// the base into what a machine runs (the difference), and the base with
// settings patched in (the render).
//
// Talos's own generator and patcher do the work; this package only chooses
// their inputs and writes the difference in Talos's own patch language: a
// strategic merge patch of deletions (`$patch: delete`), then one of
// values. A list, or a map replaced by something else, is deleted and
// stated again, because Talos's merge appends to a list; a value is
// overwritten by the merge alone.
//
// The base needs the cluster's secrets bundle, which only a control
// plane's configuration holds whole. Whatever this package returns can hold
// a secret: a base and a render always do, and settings can hold the
// owner's own secret text (a file, an environment value, a manifest), which
// HoldsSecret does not see. Nothing of it may leave the agent without
// Talos's redaction and the hub's refusal scan.
package talosbase

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config"
	cfgdoc "github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"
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
	// ErrNotFixpoint: the base patched with the settings found is not the
	// configuration they were found for; the settings are not given.
	ErrNotFixpoint = errors.New("talosbase: the base with the settings found is not the configuration")
	// ErrNoCleanContract: every contract's settings would hold a secret,
	// so no contract makes these the cluster's settings: a machine whose
	// secret the base holds (from the bundle) has another one. A value no
	// base holds is kept instead (Keep).
	ErrNoCleanContract = errors.New("talosbase: every contract's settings would hold a cluster secret")
	// ErrInternal: the machinery failed on its input (a panic, recovered).
	// It is not a refusal of the input: it says nothing about it.
	ErrInternal = errors.New("talosbase: the machinery failed")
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
// A reference pinned by digest keeps its tag before the digest.
var kubeTag = regexp.MustCompile(`:v([0-9]+\.[0-9]+\.[0-9]+[0-9A-Za-z.+-]*)(@sha256:[0-9a-f]{64})?$`)

// InputsOf reads the generator's inputs from a machine's live configuration:
// the cluster's name and endpoint, and the Kubernetes version its kubelet
// runs. The contract is the caller's: no configuration records it.
func InputsOf(live config.Provider, contract *config.VersionContract) (in Inputs, err error) {
	return InputsIn(live, contract, "")
}

// InputsIn is InputsOf for a machine of the cluster of that name: before
// Talos 1.8 a worker's configuration was generated without the cluster's
// name, and the generator does not go without one. A name the
// configuration holds wins.
func InputsIn(live config.Provider, contract *config.VersionContract, clusterName string) (in Inputs, err error) {
	defer func() {
		if recover() != nil {
			in, err = Inputs{}, ErrInternal
		}
	}()
	cc := live.K8sClusterConfig()
	if cc == nil || cc.ClusterEndpoint() == nil {
		return Inputs{}, ErrNoIdentity
	}
	if name := cc.ClusterName(); name != "" {
		clusterName = name
	}
	if clusterName == "" {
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
		ClusterName: clusterName,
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
			b, err = nil, ErrInternal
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
	// The values besides the keys: a missing one would leave the base
	// without it, and the live value would land in the settings.
	if b.Cluster == nil || b.Cluster.ID == "" || b.Cluster.Secret == "" ||
		b.TrustdInfo == nil || b.TrustdInfo.Token == "" ||
		b.Secrets == nil || b.Secrets.BootstrapToken == "" || b.Secrets.BootstrapToken == "." ||
		(b.Secrets.SecretboxEncryptionSecret == "" && b.Secrets.AESCBCEncryptionSecret == "") {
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
			p, err = nil, ErrInternal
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
	// HoldsSecret says that the texts set or change a value Talos's
	// redaction hides: the base was made with another layout of documents
	// than the configuration's (another contract), or with a bundle that
	// lacks or differs from the configuration's secrets. It sees only what
	// Talos redacts, and not a secret the settings merely delete (no value
	// of it is in the text). Such settings are never a cluster's settings.
	HoldsSecret bool
	// Deletions removes from the base what the configuration lacks, and
	// every list or replaced map that the Sets state again.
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

// Difference is the settings that turn base into live. It renders them
// and compares the render with live document by document, on Talos's own
// encoding of each, and gives ErrNotFixpoint rather than settings that do
// not give back live.
func Difference(base, live config.Provider) (s Settings, err error) {
	defer func() {
		if recover() != nil {
			s, err = Settings{}, ErrInternal
		}
	}()
	s, err = difference(base, live)
	if err != nil {
		return Settings{}, err
	}
	r, err := Render(base, s)
	if err != nil {
		return Settings{}, err
	}
	same, err := sameEncoding(r, live)
	if err != nil {
		return Settings{}, err
	}
	if !same {
		return Settings{}, ErrNotFixpoint
	}
	// The same difference with every secret redacted on both sides: a
	// secret the settings would set, change or remove makes it another
	// text. Equal secrets are in neither.
	red, err := difference(base.RedactSecrets(constants.Redacted), live.RedactSecrets(constants.Redacted))
	if err != nil {
		return Settings{}, err
	}
	s.HoldsSecret = !bytes.Equal(red.Deletions, s.Deletions) || !bytes.Equal(red.Sets, s.Sets)
	return s, nil
}

// difference writes the settings that turn base into live, unchecked.
func difference(base, live config.Provider) (Settings, error) {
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

// diff fills del with the keys of b that l lacks, and with every list, or
// map replaced by something else, that l holds otherwise (so that set
// states it again whole); and set with every value of l that b lacks or
// holds otherwise. Maps are compared key by key. A value that set gives
// and Talos's merge does not take (an empty string, a type it refuses in a
// free-form map) makes the render differ, and Difference refuses it.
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
		// A list, or a change between a map and anything else: Talos's
		// merge would append to the list and keep the map's keys, so the old
		// one goes first. A value is overwritten by the merge alone (and
		// Talos cannot delete a field inside some of its types, such as a
		// certificate's).
		_, bList := bv.([]any)
		if bList || bMap || lMap {
			del[k] = map[string]any{"$patch": "delete"}
		}
		set[k] = lv
	}
	for k := range b {
		if _, ok := l[k]; !ok {
			del[k] = map[string]any{"$patch": "delete"}
		}
	}
}

// Render is the base with the settings patched in by Talos's patcher. A
// deletion of a path the base does not hold is dropped first (a !replace
// of something absent only states it; a !remove of it does nothing): Talos
// refuses a delete it cannot find. Settings that say nothing give base
// itself; base is never changed.
func Render(base config.Provider, s Settings) (config.Provider, error) {
	return RenderInTurn(base, s)
}

// RenderInTurn is Render with each settings over the ones before. What
// they give is not encoded in between: a free field's number would lose its
// form (1.0 is written 1), and the next would merge into another type than
// Talos's patcher does with all of them at once.
func RenderInTurn(base config.Provider, all ...Settings) (p config.Provider, err error) {
	defer func() {
		if recover() != nil {
			p, err = nil, ErrInternal
		}
	}()
	p = base
	for _, s := range all {
		if s.Deletions, err = prune(s.Deletions, p); err != nil {
			return nil, err
		}
		patches, err := s.Patches()
		if err != nil {
			return nil, err
		}
		if len(patches) == 0 {
			continue
		}
		// The patcher's copy of a loaded configuration shares fields with
		// its source, so the patch would change base too: it gets one of
		// its own. What a patch before gave is ours already.
		if p == base {
			if p, err = unshared(base); err != nil {
				return nil, ErrNotRendered
			}
		}
		out, err := configpatcher.Apply(configpatcher.WithConfig(p), patches)
		if err != nil {
			return nil, ErrNotRendered
		}
		if p, err = out.Config(); err != nil {
			return nil, ErrNotRendered
		}
	}
	return p, nil
}

// Present is s without the deletions of paths c does not hold, which Talos's
// patcher refuses: what a file of patches for talosctl says.
func Present(c config.Provider, s Settings) (_ Settings, err error) {
	defer func() {
		if recover() != nil {
			err = ErrInternal
		}
	}()
	s.Deletions, err = prune(s.Deletions, c)
	return s, err
}

// unshared is a configuration read again from its bytes, so that it shares
// nothing with c. Clone does not give that: the machinery's generated
// DeepCopy leaves out nodeAnnotations, install.grubUseUKICmdline and others.
func unshared(c config.Provider) (config.Provider, error) {
	b, err := c.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return nil, err
	}
	return configloader.NewFromBytes(b, configloader.WithNoValidation())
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

// A Diff is a place where two configurations differ: a document
// one of them lacks (Only "+" in the second only, "-" in the first
// only), or the field names of a path inside a document (a list is one
// value: nothing under it is named).
type Diff struct {
	// ID is the document's id: "v1alpha1", or "apiVersion/kind/name".
	ID string
	// Kind is "v1alpha1" for the machine configuration, else the
	// document's kind.
	Kind  string
	Only  string
	Names []string
}

// String is the difference in Equal's form.
func (d Diff) String() string {
	if d.Only != "" {
		return d.Only + d.ID
	}
	var b strings.Builder
	b.WriteString(d.ID + " ")
	for _, n := range d.Names {
		b.WriteString("." + strings.ReplaceAll(n, ".", `\.`))
	}
	return b.String()
}

// Diffs are the places where a and b differ, document by document after
// parsing: Equal's differences, with the field names of each path. An
// empty map is a value: it differs from a missing one. A list is one
// value.
func Diffs(a, b config.Provider) ([]Diff, error) {
	ad, _, err := documents(a)
	if err != nil {
		return nil, err
	}
	bd, _, err := documents(b)
	if err != nil {
		return nil, err
	}
	var out []Diff
	for _, id := range ids(ad, bd) {
		x, inA := ad[id]
		y, inB := bd[id]
		kind := v1alpha1ID
		if id != v1alpha1ID {
			h := x.head
			if !inA {
				h = y.head
			}
			kind = fmt.Sprint(h["kind"])
		}
		switch {
		case !inB:
			out = append(out, Diff{ID: id, Kind: kind, Only: "-"})
		case !inA:
			out = append(out, Diff{ID: id, Kind: kind, Only: "+"})
		default:
			for _, names := range diffNames(x.body, y.body, nil) {
				out = append(out, Diff{ID: id, Kind: kind, Names: names})
			}
		}
	}
	return out, nil
}

// diffNames are the paths, as field names, where a and b differ; a value
// that is not a map on both sides is one path, a map one side lacks
// included.
func diffNames(a, b any, at []string) [][]string {
	if reflect.DeepEqual(a, b) {
		return nil
	}
	am, aMap := a.(map[string]any)
	bm, bMap := b.(map[string]any)
	if !aMap || !bMap {
		return [][]string{at}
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
	var out [][]string
	for _, k := range sorted {
		out = append(out, diffNames(am[k], bm[k], append(slices.Clone(at), k))...)
	}
	return out
}

// Choice is the contract whose base needs the fewest settings for a
// configuration, and the size of the settings for every contract tried.
type Choice struct {
	Contract *config.VersionContract
	Lines    map[string]int
	// Secret names the contracts whose settings would hold a secret (their
	// base lays the secrets out in other documents). None is chosen while
	// another is not so.
	Secret map[string]bool
}

// InferContract tries every contract of Contracts and takes the one whose
// base needs the fewest settings to become live, among those whose
// settings hold no secret; on a tie, the newer. When every contract's
// settings hold a secret it gives ErrNoCleanContract and no contract. A contract other than the cluster's own changes no machine (the
// render of a base with its difference is live, Difference checks it), but
// its settings write more of Talos's defaults down, and a contract of
// another layout puts the cluster's secrets in them. The choice is the
// cluster's once made: 1.12 and 1.13 bases differ by a few lines only, and
// an owner's edit could tip a second inference.
func InferContract(live config.Provider, bundle *secrets.Bundle, role machine.Type, owned Owned) (Choice, error) {
	ch := Choice{Lines: map[string]int{}, Secret: map[string]bool{}}
	// The inputs are read from live itself: the Kubernetes version is in
	// an image field owned may name.
	stripped, err := Strip(live, owned)
	if err != nil {
		return Choice{}, err
	}
	for _, c := range Contracts() {
		in, err := InputsOf(live, c)
		if err != nil {
			return Choice{}, err
		}
		base, err := Base(in, bundle, role)
		if err != nil {
			return Choice{}, err
		}
		if base, err = Strip(base, owned); err != nil {
			return Choice{}, err
		}
		// What the owner wrote where Talos redacts stays on the machine:
		// it is no secret of the settings, under any contract.
		kept, err := Keep(base, stripped)
		if errors.Is(err, ErrNotFixpoint) {
			// What this contract's base marks does not come back whole:
			// not a choice, as below.
			continue
		}
		if err != nil {
			return Choice{}, err
		}
		s, err := Difference(base, kept)
		if errors.Is(err, ErrNotFixpoint) {
			// This contract's base cannot be turned into live by settings
			// (Talos's patcher leaves a value of it alone): it is not a
			// choice, and the others still are.
			continue
		}
		if err != nil {
			return Choice{}, err
		}
		ch.Lines[c.String()] = s.Lines()
		ch.Secret[c.String()] = s.HoldsSecret
	}
	var usable []*config.VersionContract
	for _, c := range Contracts() {
		if _, ok := ch.Lines[c.String()]; ok {
			usable = append(usable, c)
		}
	}
	if len(usable) == 0 {
		return ch, ErrNotFixpoint
	}
	ch.Contract = choose(usable, ch.Lines, ch.Secret)
	if ch.Secret[ch.Contract.String()] {
		ch.Contract = nil
		return ch, ErrNoCleanContract
	}
	return ch, nil
}

// choose is InferContract's rule on sizes already computed: among the
// contracts (oldest first) whose settings hold no secret, the fewest lines,
// the newer on a tie; when every one holds a secret, the fewest lines.
func choose(cs []*config.VersionContract, lines map[string]int, secret map[string]bool) *config.VersionContract {
	var best *config.VersionContract
	for _, c := range cs {
		k := c.String()
		if best == nil {
			best = c
			continue
		}
		b := best.String()
		switch {
		case secret[b] && !secret[k]:
			best = c
		case secret[b] == secret[k] && lines[k] <= lines[b]:
			best = c
		}
	}
	return best
}

// ContractName is a contract as minosd names one: "1.14", without the
// machinery's "v".
func ContractName(c *config.VersionContract) string { return strings.TrimPrefix(c.String(), "v") }

// ContractNamed is the contract of Contracts with that name, or nil.
func ContractNamed(name string) *config.VersionContract {
	for _, c := range Contracts() {
		if ContractName(c) == name {
			return c
		}
	}
	return nil
}

// Owned names fields of a document kind ("" for the machine configuration)
// as field names from the document's top: the fields Strip takes away.
type Owned func(kind string) [][]string

// Strip is the configuration without the fields owned names, where it
// holds them: the image fields upgrades own, which settings never carry
// (an apply takes them from the machine). Base and live are stripped
// alike before their difference is computed.
func Strip(c config.Provider, owned Owned) (p config.Provider, err error) {
	defer func() {
		if recover() != nil {
			p, err = nil, ErrInternal
		}
	}()
	if owned == nil {
		return c, nil
	}
	docs, order, err := documents(c)
	if err != nil {
		return nil, err
	}
	var dels []map[string]any
	for _, id := range order {
		d := docs[id]
		kind, _ := d.head["kind"].(string)
		del := map[string]any{}
		for _, f := range owned(kind) {
			if !holds(d.body, f) {
				continue
			}
			at := del
			for _, name := range f[:len(f)-1] {
				next, ok := at[name].(map[string]any)
				if !ok {
					next = map[string]any{}
					at[name] = next
				}
				at = next
			}
			at[f[len(f)-1]] = map[string]any{"$patch": "delete"}
		}
		if len(del) == 0 {
			continue
		}
		dels = append(dels, with(clone(d.head), del))
	}
	if len(dels) == 0 {
		return c, nil
	}
	b, err := stream(dels)
	if err != nil {
		return nil, err
	}
	return Render(c, Settings{Deletions: b})
}

// Own is c with each field owned names set as live holds it, in every
// document both hold: the fields settings never carry (the images upgrades
// own, a part of the cluster's identity), taken from the machine when a
// configuration is rendered for it. A field live does not hold stays as c
// holds it (a stripped base holds none). A text or a list is taken: no
// owned field is of another kind.
func Own(c, live config.Provider, owned Owned) (p config.Provider, err error) {
	defer func() {
		if recover() != nil {
			p, err = nil, ErrInternal
		}
	}()
	if owned == nil {
		return c, nil
	}
	docs, order, err := documents(c)
	if err != nil {
		return nil, err
	}
	have, _, err := documents(live)
	if err != nil {
		return nil, err
	}
	var sets []map[string]any
	for _, id := range order {
		l, ok := have[id]
		if !ok {
			continue
		}
		kind, _ := docs[id].head["kind"].(string)
		set := map[string]any{}
		for _, f := range owned(kind) {
			v, ok := valueAt(l.body, f)
			if !ok {
				continue
			}
			switch v.(type) {
			case string, []any:
			case nil:
				continue
			default:
				return nil, ErrUnreadable
			}
			at := set
			for _, name := range f[:len(f)-1] {
				next, ok := at[name].(map[string]any)
				if !ok {
					next = map[string]any{}
					at[name] = next
				}
				at = next
			}
			at[f[len(f)-1]] = v
		}
		if len(set) == 0 {
			continue
		}
		sets = append(sets, with(clone(docs[id].head), set))
	}
	if len(sets) == 0 {
		return c, nil
	}
	b, err := stream(sets)
	if err != nil {
		return nil, err
	}
	return Render(c, Settings{Sets: b})
}

// valueAt is body's value at the path of field names.
func valueAt(body map[string]any, f []string) (any, bool) {
	var at any = body
	for _, name := range f {
		m, ok := at.(map[string]any)
		if !ok {
			return nil, false
		}
		if at, ok = m[name]; !ok {
			return nil, false
		}
	}
	return at, true
}

// Keep is live with each value Talos redacts that base does not hold at
// the same place replaced by Marker: what the owner wrote (a registry
// password, a WireGuard key, a disk passphrase, the SideroLink token),
// which settings carry as KeptTag and an apply takes from the machine. A
// value redacted where base holds one, or equal to any value base redacts
// (the cluster's own secrets, from the bundle, wherever another contract
// lays them out), stays as it is: Difference says when it differs.
func Keep(base, live config.Provider) (p config.Provider, err error) {
	defer func() {
		if recover() != nil {
			p, err = nil, ErrInternal
		}
	}()
	ld, order, err := documents(live)
	if err != nil {
		return nil, err
	}
	rd, _, err := documents(live.RedactSecrets(constants.Redacted))
	if err != nil {
		return nil, err
	}
	bd, _, err := documents(base)
	if err != nil {
		return nil, err
	}
	brd, _, err := documents(base.RedactSecrets(constants.Redacted))
	if err != nil {
		return nil, err
	}
	own := map[string]bool{}
	for id, d := range bd {
		secretsOf(d.body, brd[id].body, own)
	}
	changed := false
	var marked []string
	var out []map[string]any
	for _, id := range order {
		d := ld[id]
		r, ok := rd[id]
		if !ok {
			return nil, ErrUnreadable
		}
		var b any
		if bdoc, ok := bd[id]; ok {
			b = bdoc.body
		}
		body, c := keep(d.body, r.body, b, own)
		changed = changed || c
		if c {
			for _, at := range paths(d.body, body, "") {
				marked = append(marked, id+" "+at)
			}
		}
		out = append(out, with(clone(d.head), body.(map[string]any)))
	}
	if !changed {
		return live, nil
	}
	text, err := stream(out)
	if err != nil {
		return nil, err
	}
	p, err = reload(text)
	if err != nil {
		return nil, err
	}
	// The configuration Keep gives differs from live exactly where it
	// marked, and nowhere else: its round trip through YAML lost nothing.
	got, err := Equal(live, p)
	if err != nil {
		return nil, err
	}
	slices.Sort(got)
	slices.Sort(marked)
	if !slices.Equal(got, marked) {
		return nil, ErrNotFixpoint
	}
	return p, nil
}

// reload is Load, a variable for the test that Keep's own check is made.
var reload = Load

// keep is l with Marker wherever its redaction r differs and b has no
// value; b is nil where base has nothing.
func keep(l, r, b any, own map[string]bool) (any, bool) {
	if reflect.DeepEqual(l, r) {
		return l, false
	}
	switch lv := l.(type) {
	case map[string]any:
		rv, ok := r.(map[string]any)
		if !ok {
			break
		}
		bv, _ := b.(map[string]any)
		out, changed := map[string]any{}, false
		for k, v := range lv {
			var bk any
			if bv != nil {
				bk = bv[k]
			}
			nv, c := keep(v, rv[k], bk, own)
			out[k], changed = nv, changed || c
		}
		return out, changed
	case []any:
		rv, ok := r.([]any)
		if !ok || len(rv) != len(lv) {
			break
		}
		bv, _ := b.([]any)
		out, changed := make([]any, len(lv)), false
		for i, v := range lv {
			var bi any
			if i < len(bv) {
				bi = bv[i]
			}
			nv, c := keep(v, rv[i], bi, own)
			out[i], changed = nv, changed || c
		}
		return out, changed
	}
	if b != nil {
		return l, false
	}
	if str, ok := l.(string); ok && own[str] {
		return l, false
	}
	return Marker, true
}

// secretsOf adds to out every string of b that its redaction r changes.
func secretsOf(b, r any, out map[string]bool) {
	switch bv := b.(type) {
	case map[string]any:
		rv, _ := r.(map[string]any)
		for k, v := range bv {
			secretsOf(v, rv[k], out)
		}
	case []any:
		rv, _ := r.([]any)
		for i, v := range bv {
			var ri any
			if i < len(rv) {
				ri = rv[i]
			}
			secretsOf(v, ri, out)
		}
	case string:
		if !reflect.DeepEqual(b, r) && bv != "" {
			// One contract writes a key as PEM, another as its base64:
			// both forms are the cluster's own.
			out[bv] = true
			out[base64.StdEncoding.EncodeToString([]byte(bv))] = true
			if d, err := base64.StdEncoding.DecodeString(bv); err == nil && len(d) > 0 {
				out[string(d)] = true
			}
		}
	}
}

// holds says whether body has a value at the path of field names.
func holds(body map[string]any, f []string) bool {
	var at any = body
	for _, name := range f {
		m, ok := at.(map[string]any)
		if !ok {
			return false
		}
		if at, ok = m[name]; !ok {
			return false
		}
	}
	return true
}

// Load reads a configuration as a machine returns it, with Talos's own
// loader. (Its unvalidated form is for patches: the machine's and the
// cluster's accessors do not work on what it gives.)
func Load(raw []byte) (config.Provider, error) {
	p, err := configloader.NewFromBytes(raw)
	if err != nil {
		return nil, ErrUnreadable
	}
	return p, nil
}

// sameEncoding compares two configurations document by document, each as
// Talos's encoder writes it alone, keyed by kind and name: the bytes a
// machine would get. It does not go through documents' YAML parsing, so a
// value both sides misread alike there is still seen.
func sameEncoding(a, b config.Provider) (bool, error) {
	ea, err := encodings(a)
	if err != nil {
		return false, err
	}
	eb, err := encodings(b)
	if err != nil {
		return false, err
	}
	if len(ea) != len(eb) {
		return false, nil
	}
	for k, v := range ea {
		if w, ok := eb[k]; !ok || !bytes.Equal(v, w) {
			return false, nil
		}
	}
	return true, nil
}

func encodings(c config.Provider) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, d := range c.Documents() {
		key := d.Kind()
		if n, ok := d.(cfgdoc.NamedDocument); ok {
			key += "/" + n.Name()
		}
		b, err := encoder.NewEncoder(d, encoder.WithComments(encoder.CommentsDisabled)).Encode()
		if err != nil {
			return nil, ErrUnreadable
		}
		if _, dup := out[key]; dup {
			return nil, ErrUnreadable
		}
		out[key] = b
	}
	return out, nil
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
		b, err := MarshalKeepingText(d)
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
