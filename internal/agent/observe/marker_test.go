package observe

// The marker test: the control that nothing the owner wrote, and no secret,
// leaves the configuration pipeline.
//
// For each supported Talos line a configuration is generated (in this
// process with the machinery, and with the talosctl binary of the line when
// make provides it), a document of every other kind of the line is added,
// and a distinct marker is planted in every place the Go types let a string
// in: string fields, byte fields, elements of lists, keys and values of
// maps, free-form subtrees, and self-writing types that accept the marker.
// The pipeline then runs as in the agent, and its whole output is searched.
//
// The checks do not trust the pipeline's own walk for what a leak is: the
// output is searched as bytes, and the fields that the machinery redacts
// are found by comparing the YAML before and after its redaction.

import (
	"bytes"
	"context"
	"encoding"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	coreconfig "github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	yaml "go.yaml.in/yaml/v4"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/agent/allowlist/gen"
	"github.com/minosfleet/minosd/internal/talostest"
)

// The environment of the marker test, set by "make test".
const (
	// envTalosctl + "1_13" and "1_14" name the talosctl binary of a line.
	envTalosctl = "MINOSD_TALOSCTL_"
	// envRequireTalosctl makes a missing binary a failure instead of a skip
	// of that one source.
	envRequireTalosctl = "MINOSD_REQUIRE_TALOSCTL"
)

var contracts = map[string]*config.VersionContract{
	"1.13": config.TalosVersion1_13,
	"1.14": config.TalosVersion1_14,
}

// source is one generated configuration.
type source struct {
	name string
	raw  []byte
}

// generated returns the configurations to test for a line: control plane
// and worker, from the machinery in this process and from talosctl.
func generated(t *testing.T, line string) []source {
	t.Helper()
	var out []source

	in, err := generate.NewInput("minosd-marker", "https://10.255.0.1:6443", talostest.Kubernetes,
		generate.WithVersionContract(contracts[line]))
	if err != nil {
		t.Fatalf("generate input: %v", err)
	}
	for _, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
		p, err := in.Config(mt)
		if err != nil {
			t.Fatalf("generate %s: %v", mt, err)
		}
		raw, err := p.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
		if err != nil {
			t.Fatalf("encode %s: %v", mt, err)
		}
		out = append(out, source{name: "machinery/" + mt.String(), raw: raw})
	}

	env := envTalosctl + strings.ReplaceAll(line, ".", "_")
	bin := os.Getenv(env)
	if bin == "" {
		if os.Getenv(envRequireTalosctl) != "" {
			t.Fatalf("%s is not set: the marker test needs the talosctl binary of Talos %s (make test provides it)", env, line)
		}
		t.Logf("%s is not set: configurations of Talos %s come from the machinery only", env, line)
		return out
	}
	dir := t.TempDir()
	cmd := exec.Command(bin, "gen", "config", "minosd-marker", "https://10.255.0.1:6443",
		"--output", dir, "--with-docs=false", "--with-examples=false")
	cmd.Env = append(os.Environ(), "HOME="+dir, "TALOSCONFIG="+filepath.Join(dir, "talosconfig"))
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s gen config: %v", filepath.Base(bin), err)
	}
	ver, err := exec.Command(bin, "version", "--client", "--short").Output()
	if err != nil || !strings.Contains(string(ver), "v"+line+".") {
		t.Fatalf("%s names a talosctl that is not of Talos %s", env, line)
	}
	for _, f := range []string{"controlplane", "worker"} {
		raw, err := os.ReadFile(filepath.Join(dir, f+".yaml"))
		if err != nil {
			t.Fatalf("talosctl output: %v", err)
		}
		out = append(out, source{name: "talosctl/" + f, raw: raw})
	}
	return out
}

// markers hands out distinct markers and remembers them.
type markers struct {
	form func(n int) string
	all  []string
	// stuck lists the self-writing types that took neither a marker nor a
	// sample; the test fails on any.
	stuck []string
}

// samples are well-formed texts for self-writing types that refuse a marker.
var samples = []string{
	"10.255.0.1", "10.255.0.0/24", "10.255.0.1:53", "1GiB", "1", "100", "0o644", "02:00:00:00:00:01",
	"tcp", "true", "https://marker.invalid:443", "80-81", "main", "luks2", "xfs", "partition", "802.1q",
}

// readsAs returns a value of type t read from text, when t reads it and
// writes it back in a form it reads again.
func readsAs(t reflect.Type, text string) (reflect.Value, bool) {
	p := reflect.New(t)
	if tu, ok := p.Interface().(encoding.TextUnmarshaler); ok {
		if tu.UnmarshalText([]byte(text)) == nil && !p.Elem().IsZero() && roundTrips(p.Elem()) {
			return p.Elem(), true
		}
		p = reflect.New(t)
	}
	if yaml.Unmarshal([]byte(strconv.Quote(text)), p.Interface()) == nil && !p.Elem().IsZero() && roundTrips(p.Elem()) {
		return p.Elem(), true
	}
	return reflect.Value{}, false
}

// roundTrips says whether v, written as YAML, is read back by its own type.
func roundTrips(v reflect.Value) bool {
	p := reflect.New(v.Type())
	p.Elem().Set(v)
	b, err := yaml.Marshal(p.Interface())
	if err != nil {
		return false
	}
	return yaml.Unmarshal(b, reflect.New(v.Type()).Interface()) == nil
}

func (m *markers) next() string {
	s := m.form(len(m.all) + 1)
	m.all = append(m.all, s)
	return s
}

// freeText is the marker of the main test: text of no particular form.
func freeText(n int) string { return fmt.Sprintf("MinosdMarker%06dQzX", n) }

var (
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
	yamlUnmarshaler = reflect.TypeFor[yaml.Unmarshaler]()
	textMarshalerT  = reflect.TypeFor[encoding.TextMarshaler]()
	yamlMarshalerT  = reflect.TypeFor[yaml.Marshaler]()
)

func writesItself(t reflect.Type) bool {
	pt := reflect.PointerTo(t)
	return t.Implements(textMarshalerT) || pt.Implements(textMarshalerT) ||
		t.Implements(yamlMarshalerT) || pt.Implements(yamlMarshalerT) ||
		pt.Implements(textUnmarshaler) || pt.Implements(yamlUnmarshaler)
}

// plant puts a marker into every place of v that takes a string. v must be
// settable. top is true for the fields of the document itself, where the
// two fields that select the document type keep their values.
func plant(v reflect.Value, m *markers, top bool, depth map[reflect.Type]int) {
	t := v.Type()
	switch t.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			if !v.CanSet() {
				return
			}
			v.Set(reflect.New(t.Elem()))
		}
		plant(v.Elem(), m, top, depth)
		return
	}
	if !v.CanSet() {
		return
	}
	if writesItself(t) {
		// A type that reads itself: does it accept a marker as its text?
		marker := m.next()
		if p, ok := readsAs(t, marker); ok {
			v.Set(p)
			return
		}
		m.all = m.all[:len(m.all)-1] // not accepted: this marker was not planted
		switch t.Kind() {
		case reflect.Struct, reflect.Slice, reflect.Map:
			// It refused a scalar; its parts may still take a marker each (a
			// certificate and key pair does, and so does a list that only
			// reads itself in a special way).
			c := reflect.New(t).Elem()
			c.Set(v)
			before := len(m.all)
			plantParts(c, m, false, depth)
			if roundTrips(c) && len(m.all) > before {
				v.Set(c)
				return
			}
			m.all = m.all[:before]
		}
		// It takes no free text. Give it a well-formed value, so that the
		// field is set and the document around it still loads.
		for _, sample := range samples {
			if p, ok := readsAs(t, sample); ok {
				v.Set(p)
				return
			}
		}
		if roundTrips(v) {
			return
		}
		// An enumeration whose zero is not one of its names: take the first
		// number that is.
		for n := 1; n <= 4096; n++ {
			c := reflect.New(t).Elem()
			switch {
			case c.CanInt():
				c.SetInt(int64(n))
			case c.CanUint():
				c.SetUint(uint64(n))
			default:
				n = 4096
				continue
			}
			if roundTrips(c) {
				v.Set(c)
				return
			}
		}
		m.stuck = append(m.stuck, t.String())
		return
	}
	plantParts(v, m, top, depth)
}

// plantParts plants by the kind of v alone, whether or not its type writes
// itself.
func plantParts(v reflect.Value, m *markers, top bool, depth map[reflect.Type]int) {
	t := v.Type()
	switch t.Kind() {
	case reflect.String:
		v.SetString(m.next())
	case reflect.Interface:
		if t.NumMethod() == 0 {
			v.Set(reflect.ValueOf(map[string]any{
				m.next(): []any{m.next(), map[string]any{m.next(): m.next()}},
				m.next(): m.next(),
			}))
		}
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 && !writesItself(t.Elem()) {
			v.SetBytes([]byte(m.next()))
			return
		}
		if v.Len() == 0 {
			v.Set(reflect.MakeSlice(t, 1, 1))
		}
		for i := range v.Len() {
			plant(v.Index(i), m, false, depth)
		}
	case reflect.Array:
		for i := range v.Len() {
			plant(v.Index(i), m, false, depth)
		}
	case reflect.Map:
		fresh := reflect.MakeMap(t)
		if !v.IsNil() {
			for _, k := range v.MapKeys() {
				e := reflect.New(t.Elem()).Elem()
				e.Set(v.MapIndex(k))
				plant(e, m, false, depth)
				fresh.SetMapIndex(k, e)
			}
		}
		if t.Key().Kind() == reflect.String {
			k := reflect.New(t.Key()).Elem()
			k.SetString(m.next())
			e := reflect.New(t.Elem()).Elem()
			plant(e, m, false, depth)
			fresh.SetMapIndex(k, e)
		}
		v.Set(fresh)
	case reflect.Struct:
		plantFields(v, m, top, depth)
	}
}

func plantFields(v reflect.Value, m *markers, top bool, depth map[reflect.Type]int) {
	t := v.Type()
	if depth[t] >= 2 {
		return
	}
	depth[t]++
	defer func() { depth[t]-- }()
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("yaml")
		if !f.IsExported() || tag == "-" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		inline := strings.Contains(tag, ",inline") || (name == "" && f.Anonymous)
		// The loader picks the type of a document by its apiVersion and kind
		// and refuses any other text there (TestSelectorFields shows it), so
		// a planted one could not be on a node. Every other field is planted,
		// the "version" of the legacy document included: Talos does not
		// check it.
		if top && !inline && (name == "apiVersion" || name == "kind") {
			continue
		}
		plant(v.Field(i), m, top && inline, depth)
	}
}

// planted returns raw with a document of every kind of the line added, and a
// marker in every place that takes one. It also returns the markers that
// are really in the encoded result.
func planted(t *testing.T, line string, raw []byte, m *markers) ([]byte, []string) {
	t.Helper()
	p, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		t.Fatalf("load the generated configuration: %v", err)
	}
	list, err := allowlist.Load(line)
	if err != nil {
		t.Fatal(err)
	}
	docs := p.Documents()
	have := map[string]bool{}
	for _, d := range docs {
		have[docKindOf(d)] = true
	}
	kinds := map[string]bool{}
	for _, e := range list.Entries() {
		kinds[e.Kind] = true
	}
	var add []string
	for k := range kinds {
		if !have[k] {
			add = append(add, k)
		}
	}
	sort.Strings(add)
	for _, k := range add {
		d, err := gen.Document(k)
		if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, d)
	}

	var out bytes.Buffer
	for _, d := range docs {
		d = d.Clone()
		plant(reflect.ValueOf(d), m, true, map[reflect.Type]int{})
		if len(m.stuck) > 0 {
			t.Fatalf("planting in %s: these self-writing types took neither a marker nor a sample value: %v", docKindOf(d), m.stuck)
		}
		b, err := yaml.Marshal(d)
		if err != nil {
			t.Fatalf("encode a planted %s: %v", docKindOf(d), err)
		}
		b = keepListed(t, docKindOf(d), b, list)
		// Only a document that the strict loader reads back is used: one
		// that it refuses could not be on a node either.
		if _, err := configloader.NewFromBytes(b, configloader.WithNoValidation()); err != nil {
			t.Fatalf("the planted document %s does not load: %v", docKindOf(d), err)
		}
		out.WriteString("---\n")
		out.Write(b)
	}
	var present []string
	for _, s := range m.all {
		if bytes.Contains(out.Bytes(), []byte(s)) || bytes.Contains(out.Bytes(), []byte(base64.StdEncoding.EncodeToString([]byte(s)))) {
			present = append(present, s)
		}
	}
	return out.Bytes(), present
}

// keepListed drops from a planted document every field whose path no list
// of this build has, of any line. The planted values are of the linked
// machinery's types, which may be of a line not supported yet: a field only
// that line has is one no supported node holds, and its configuration is
// not sent at all (TestAFieldNoListHasSendsNothingOfTheConfiguration). Every
// field a list has stays, of the other line too, as before the machinery
// was of a newer line.
func keepListed(t *testing.T, kind string, b []byte, _ *allowlist.List) []byte {
	t.Helper()
	var paths []allowlist.Entry
	for _, line := range allowlist.Lines {
		l, err := allowlist.Load(line)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range l.Entries() {
			if e.Kind == kind {
				paths = append(paths, e)
			}
		}
	}
	known := func(c string) bool {
		for _, e := range paths {
			if e.Path == c || strings.HasPrefix(e.Path, c+".") || strings.HasPrefix(e.Path, c+"[]") || strings.HasPrefix(e.Path, c+"{}") {
				return true
			}
		}
		return false
	}
	leaf := func(c string) bool {
		for _, e := range paths {
			if e.Path == c {
				return true
			}
		}
		return false
	}
	var prune func(n *yaml.Node, at string)
	prune = func(n *yaml.Node, at string) {
		if at != "" && leaf(at) {
			return // one value, whatever is under it
		}
		switch n.Kind {
		case yaml.DocumentNode:
			for _, c := range n.Content {
				prune(c, at)
			}
		case yaml.SequenceNode:
			for _, c := range n.Content {
				prune(c, at+"[]")
			}
		case yaml.MappingNode:
			if at != "" && known(at+"{}") {
				for i := 1; i < len(n.Content); i += 2 {
					prune(n.Content[i], at+"{}")
				}
				return
			}
			var kept []*yaml.Node
			for i := 0; i+1 < len(n.Content); i += 2 {
				c := n.Content[i].Value
				if at != "" {
					c = at + "." + c
				}
				if !known(c) {
					continue
				}
				prune(n.Content[i+1], c)
				kept = append(kept, n.Content[i], n.Content[i+1])
			}
			n.Content = kept
		}
	}
	var root yaml.Node
	if err := yaml.Unmarshal(b, &root); err != nil {
		t.Fatalf("read a planted %s: %v", kind, err)
	}
	prune(&root, "")
	out, err := yaml.Marshal(&root)
	if err != nil {
		t.Fatalf("encode a planted %s: %v", kind, err)
	}
	return out
}

func docKindOf(d coreconfig.Document) string {
	if d.Kind() == "" {
		return allowlist.LegacyKind
	}
	return d.Kind()
}

// finding is one thing the checks hold against an output.
type finding struct {
	check string // "marker", "pem", "secret-value", "secret-field"
	where string // never a value
}

// searchOutput looks for each needle in the output: as it is, as base64 and
// as hexadecimal.
func searchOutput(out []byte, needles []string, check string) []finding {
	var fs []finding
	for i, n := range needles {
		forms := [][]byte{
			[]byte(n),
			[]byte(base64.StdEncoding.EncodeToString([]byte(n))),
			[]byte(base64.RawURLEncoding.EncodeToString([]byte(n))),
			[]byte(hex.EncodeToString([]byte(n))),
		}
		for _, f := range forms {
			if bytes.Contains(out, f) {
				fs = append(fs, finding{check, fmt.Sprintf("needle #%d of %d (%d bytes)", i+1, len(needles), len(n))})
				break
			}
		}
	}
	return fs
}

// locate names the fields whose clear text holds a needle, to say where a
// leak is. The path of a field is safe to print unless the needle is in it.
func locate(objects []Object, needles []string) []finding {
	var fs []finding
	for _, o := range objects {
		for _, f := range o.Fields {
			for _, n := range needles {
				switch {
				case strings.Contains(f.Path, n):
					fs = append(fs, finding{"marker-in-path", o.Kind + " (a path of this object)"})
				case f.Value.Kind == KindClear && strings.Contains(f.Value.Clear, n):
					fs = append(fs, finding{"marker-in-clear", o.Kind + " " + f.Path})
				case o.Name.Kind == KindClear && strings.Contains(o.Name.Clear, n):
					fs = append(fs, finding{"marker-in-name", o.Kind})
				default:
					continue
				}
				break
			}
		}
	}
	return fs
}

// selectorFindings holds the three fields that select a document's type to
// their registry values: a kind in clear is the kind the machinery loaded
// the document as, an API version and the legacy version in clear are
// "v1alpha1". Any other text there must not be in clear.
func selectorFindings(objects []Object) []finding {
	var fs []finding
	for _, o := range objects {
		kind := strings.TrimPrefix(o.Kind, ConfigKindPrefix)
		for _, f := range o.Fields {
			if f.Value.Kind != KindClear {
				continue
			}
			want := ""
			switch {
			case f.Path == "kind" && kind != allowlist.LegacyKind:
				want = kind
			case f.Path == "apiVersion" && kind != allowlist.LegacyKind,
				f.Path == "version" && kind == allowlist.LegacyKind:
				want = allowlist.APIVersion
			default:
				continue
			}
			if f.Value.Clear != want {
				fs = append(fs, finding{"selector", o.Kind + " " + f.Path})
			}
		}
	}
	return fs
}

var rePEM = regexp.MustCompile(`-----BEGIN|PRIVATE KEY|LS0tLS1CRUdJTi`)

// yamlLeaf is one scalar of a YAML document.
type yamlLeaf struct {
	doc  int
	path []string // field names and "[i]"
	val  string
}

func yamlLeaves(t *testing.T, b []byte) (kinds []string, leaves []yamlLeaf) {
	t.Helper()
	dec := yaml.NewDecoder(bytes.NewReader(b))
	for n := 0; ; n++ {
		var d map[string]any
		if err := dec.Decode(&d); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("parse YAML: %v", err)
		}
		if d == nil {
			n--
			continue
		}
		kind, _ := d["kind"].(string)
		if kind == "" {
			kind = allowlist.LegacyKind
		}
		kinds = append(kinds, kind)
		var walk func(path []string, x any)
		walk = func(path []string, x any) {
			switch v := x.(type) {
			case map[string]any:
				for k, c := range v {
					walk(append(append([]string{}, path...), k), c)
				}
			case []any:
				for i, c := range v {
					walk(append(append([]string{}, path...), fmt.Sprintf("[%d]", i)), c)
				}
			default:
				leaves = append(leaves, yamlLeaf{n, path, fmt.Sprint(v)})
			}
		}
		walk(nil, d)
	}
	return kinds, leaves
}

var reStep = regexp.MustCompile(`\[[0-9]+\]|\{[^}]*\}|[^.\[{]+`)

// covers says whether the field path of the pipeline (with "{...}" for a map
// entry) is the YAML path or a prefix of it.
func covers(fieldPath string, yamlPath []string) bool {
	steps := reStep.FindAllString(fieldPath, -1)
	if len(steps) > len(yamlPath) {
		return false
	}
	for i, s := range steps {
		if strings.HasPrefix(s, "{") {
			continue
		}
		if s != yamlPath[i] {
			return false
		}
	}
	return true
}

// checkOutput runs every check of the marker test on what the pipeline made
// of raw. It reports and never prints a value.
func checkOutput(t *testing.T, raw []byte, objects []Object, present []string) []finding {
	t.Helper()
	out, err := json.Marshal(objects)
	if err != nil {
		t.Fatal(err)
	}
	var fs []finding

	// 1. No marker.
	fs = append(fs, searchOutput(out, present, "marker")...)
	fs = append(fs, locate(objects, present)...)

	// 1a. The fields that name a document's type are in clear only with the
	// values the Talos machinery knows, whatever the list says.
	fs = append(fs, selectorFindings(objects)...)

	// 2. No PEM block, in clear or as base64.
	if loc := rePEM.FindIndex(out); loc != nil {
		fs = append(fs, finding{"pem", fmt.Sprintf("offset %d of the output", loc[0])})
	}
	for _, o := range objects {
		for _, f := range o.Fields {
			if f.Value.Kind != KindClear {
				continue
			}
			if dec, err := base64.StdEncoding.DecodeString(f.Value.Clear); err == nil && rePEM.Match(dec) {
				fs = append(fs, finding{"pem", o.Kind + " " + f.Path})
			}
		}
	}

	// 3. What the machinery redacts, found without the pipeline: encode the
	// configuration before and after the redaction and compare the leaves.
	loaded, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	const replacement = "MARKERTESTREDACTED"
	replacementB64 := base64.StdEncoding.EncodeToString([]byte(replacement))
	encBefore, err := loaded.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	encAfter, err := loaded.RedactSecrets(replacement).EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	kinds, before := yamlLeaves(t, encBefore)
	kindsAfter, after := yamlLeaves(t, encAfter)
	if len(kinds) != len(objects) || !reflect.DeepEqual(kinds, kindsAfter) {
		t.Fatalf("the encoded configuration has %d documents and the output %d objects", len(kinds), len(objects))
	}
	for i, k := range kinds {
		if objects[i].Kind != ConfigKindPrefix+k {
			t.Fatalf("object %d is %s, document %d is %s", i, objects[i].Kind, i, k)
		}
	}
	was := map[string]string{}
	for _, l := range before {
		was[strconv.Itoa(l.doc)+" "+strings.Join(l.path, "\x00")] = l.val
	}
	var secretValues []string
	redactedFields := 0
	for _, l := range after {
		key := strconv.Itoa(l.doc) + " " + strings.Join(l.path, "\x00")
		orig, existed := was[key]
		if l.val != replacement && l.val != replacementB64 && existed && orig == l.val {
			continue
		}
		redactedFields++
		if existed && len(orig) >= 8 && orig != replacement {
			secretValues = append(secretValues, orig)
			if dec, err := base64.StdEncoding.DecodeString(orig); err == nil && len(dec) >= 8 {
				secretValues = append(secretValues, string(dec))
			}
		}
		// The pipeline must carry this field, or the leaf it is part of, as
		// withheld: neither text nor a digest of a secret leaves.
		held := false
		for _, f := range objects[l.doc].Fields {
			if covers(f.Path, l.path) {
				held = f.Value.Kind == KindWithheld && f.Value.Withheld == WithheldSecret
				break
			}
		}
		if !held {
			fs = append(fs, finding{"secret-field", kinds[l.doc] + " " + strings.Join(l.path, ".")})
		}
	}
	fs = append(fs, searchOutput(out, secretValues, "secret-value")...)
	t.Logf("%d bytes in, %d objects and %d bytes out; %d markers planted; the machinery redacts %d fields (%d values searched)",
		len(raw), len(objects), len(out), len(present), redactedFields, len(secretValues))
	return fs
}

func testKey(t *testing.T) *Key {
	t.Helper()
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func report(t *testing.T, fs []finding) {
	t.Helper()
	const max = 15
	for i, f := range fs {
		if i == max {
			t.Errorf("... and %d more", len(fs)-max)
			break
		}
		t.Errorf("LEAK (%s): %s", f.check, f.where)
	}
}

// shaped are markers in the forms that reviewed string paths accept. Text of
// such a form does leave in clear, at those paths and nowhere else.
var shaped = map[string]func(n int) string{
	"name":    func(n int) string { return fmt.Sprintf("mrk-name-%06d", n) },
	"image":   func(n int) string { return fmt.Sprintf("marker.invalid/mrk/image%06d:v1", n) },
	"version": func(n int) string { return fmt.Sprintf("v9.%d.%d", n/1000, n%1000) },
	"ip":      func(n int) string { return fmt.Sprintf("198.18.%d.%d", n/250, n%250+1) },
	"cidr":    func(n int) string { return fmt.Sprintf("198.18.%d.%d/32", n/250, n%250+1) },
	// The forms of the named rows: a kernel parameter's name, a registry.
	"kernelparam":  func(n int) string { return fmt.Sprintf("mrk.kernel/param_%06d", n) },
	"registryhost": func(n int) string { return fmt.Sprintf("mrk-registry%06d.invalid:5000", n) },
}

// clearOutsideList lists the fields that are in clear although the list of
// the line has no clear entry for their path, or, for a string, no reviewed
// one. It reads the output and the committed list only.
func clearOutsideList(list *allowlist.List, objects []Object) []string {
	var bad []string
	for _, o := range objects {
		kind := strings.TrimPrefix(o.Kind, ConfigKindPrefix)
		for _, f := range o.Fields {
			for _, k := range clearKeys(f.Path) {
				e, ok := list.Lookup(kind, k.template)
				if !ok || e.Class != allowlist.Clear || e.Shape != allowlist.ShapeMapKey || !allowlist.HasForm(e.Format, k.text) {
					bad = append(bad, o.Kind+" "+k.template+" (a map key in clear)")
				}
			}
			if f.Value.Kind != KindClear {
				continue
			}
			e, ok := list.Lookup(kind, templateOf(f.Path))
			switch {
			case !ok, e.Class != allowlist.Clear:
				bad = append(bad, o.Kind+" "+templateOf(f.Path))
			case e.Shape == allowlist.ShapeString && e.Rule != allowlist.RuleReviewed:
				bad = append(bad, o.Kind+" "+templateOf(f.Path)+" (a string that is not reviewed)")
			}
		}
	}
	return bad
}

// TestShapedMarkers plants, everywhere, text that has the form of a name, an
// image, a version, an address or a subnet. It comes out in clear at the
// reviewed paths of that form, which is what the reviewed list means, and
// must not come out anywhere else.
func TestShapedMarkers(t *testing.T) {
	for _, line := range allowlist.Lines {
		list, err := allowlist.Load(line)
		if err != nil {
			t.Fatal(err)
		}
		src := generated(t, line)[0]
		for form, make := range shaped {
			t.Run(line+"/"+form, func(t *testing.T) {
				m := &markers{form: make}
				raw, present := planted(t, line, src.raw, m)
				objects, err := ConfigObjects("m", raw, list, testKey(t), true)
				if err != nil {
					t.Fatal(err)
				}
				if bad := clearOutsideList(list, objects); len(bad) > 0 {
					t.Errorf("%d fields are in clear outside the list, for example %v", len(bad), bad[:min(len(bad), 12)])
				}
				// Where the markers came out, and whether a reviewed entry
				// of a form that takes them is there.
				isMarker := map[string]bool{}
				for _, s := range present {
					isMarker[s] = true
				}
				out, keys := 0, 0
				for _, o := range objects {
					for _, f := range o.Fields {
						for _, k := range clearKeys(f.Path) {
							if !isMarker[k.text] {
								continue
							}
							keys++
							if _, named := allowlist.NamedRows()[[2]string{strings.TrimPrefix(o.Kind, ConfigKindPrefix), k.template}]; !named {
								t.Errorf("a %s-shaped marker is a map key in clear at %s %s, which is not a named row", form, o.Kind, k.template)
							}
						}
						if f.Value.Kind != KindClear || !isMarker[f.Value.Clear] {
							continue
						}
						out++
						e, ok := list.Lookup(strings.TrimPrefix(o.Kind, ConfigKindPrefix), templateOf(f.Path))
						if !ok || e.Class != allowlist.Clear {
							t.Errorf("a %s-shaped marker is in clear at %s %s, which the list does not allow", form, o.Kind, templateOf(f.Path))
						}
					}
				}
				if out+keys == 0 {
					t.Errorf("no %s-shaped marker came out in clear: the reviewed paths of that form are not reached, so this test shows nothing", form)
				}
				if form == "kernelparam" && keys == 0 {
					t.Error("no kernel parameter's name came out in clear: the named rows of the maps are not reached, so this test shows nothing of them")
				}
				t.Logf("%d of %d %s-shaped markers are in clear (%d as map keys), all at paths the list allows", out+keys, len(present), form, keys)
			})
		}
	}
}

// minMarkers is the least number of markers a planted configuration of a
// line must hold; fewer means the planting has stopped working.
var minMarkers = map[string]int{"1.13": 350, "1.14": 500}

// TestMarkers is the control: on every generated configuration of every
// supported line, as generated and with markers planted everywhere, the
// pipeline's output holds no marker, no PEM block and nothing of a field
// that the machinery redacts.
func TestMarkers(t *testing.T) {
	for _, line := range allowlist.Lines {
		list, err := allowlist.Load(line)
		if err != nil {
			t.Fatal(err)
		}
		for _, src := range generated(t, line) {
			t.Run(line+"/"+src.name, func(t *testing.T) {
				key := testKey(t)

				objects, err := ConfigObjects("m", src.raw, list, key, true)
				if err != nil {
					t.Fatalf("as generated: %v", err)
				}
				report(t, checkOutput(t, src.raw, objects, nil))

				m := &markers{form: freeText}
				raw, present := planted(t, line, src.raw, m)
				if len(present) < minMarkers[line] {
					t.Fatalf("only %d markers are in the planted configuration, want at least %d", len(present), minMarkers[line])
				}
				objects, err = ConfigObjects("m", raw, list, key, true)
				if err != nil {
					t.Fatalf("planted: %v", err)
				}
				report(t, checkOutput(t, raw, objects, present))
				if bad := clearOutsideList(list, objects); len(bad) > 0 {
					t.Errorf("%d fields are in clear outside the list, for example %v", len(bad), bad[:min(len(bad), 12)])
				}

				// The planting reached every path of the line that can hold
				// text: each has a field in the output.
				if missed := unvisited(list, objects); len(missed) > 0 {
					t.Errorf("%d paths of Talos %s that can hold text got no marker, for example %v", len(missed), line, missed[:min(len(missed), 12)])
				}
			})
		}
	}
}

// TestMarkerChecksSeeLeaks keeps the control honest: the same checks, run on
// a pipeline without the allow-list and on one without the machinery's
// redaction, must report leaks.
func TestMarkerChecksSeeLeaks(t *testing.T) {
	for _, line := range allowlist.Lines {
		list, err := allowlist.Load(line)
		if err != nil {
			t.Fatal(err)
		}
		src := generated(t, line)[0] // a control plane: it has the secrets
		m := &markers{form: freeText}
		raw, present := planted(t, line, src.raw, m)

		t.Run(line+"/without the allow-list", func(t *testing.T) {
			p := &configPipeline{list: list, key: testKey(t), names: true, decide: func(_ *configPipeline, _, _ string, l allowlist.ValueLeaf) Value {
				c, _ := allowlist.Canonical(l.Shape, l.Value)
				return Value{Kind: KindClear, Clear: string(c)}
			}}
			objects, err := p.objects("m", raw)
			if err != nil {
				t.Fatal(err)
			}
			if n := count(checkOutput(t, raw, objects, present), "marker"); n < minMarkers[line]/2 {
				t.Fatalf("a pipeline without the allow-list lets markers out, and the check saw only %d", n)
			}
		})
		t.Run(line+"/without the redaction", func(t *testing.T) {
			p := &configPipeline{list: list, key: testKey(t), names: true, redact: func(c config.Provider) config.Provider { return c }}
			objects, err := p.objects("m", src.raw)
			if err != nil {
				t.Fatal(err)
			}
			if n := count(checkOutput(t, src.raw, objects, nil), "secret-field"); n < 5 {
				t.Fatalf("a pipeline without the redaction sends digests of secrets, and the check saw only %d such fields", n)
			}
		})
	}
}

// hostShaped is a marker in the form of a host name and of nothing else that
// leaves in clear: longer than a name (63 characters), with no slash, no
// version and no address in it.
func hostShaped(n int) string {
	return fmt.Sprintf("minosdmarker%06dqzx.%s", n, strings.Repeat("h", 50))
}

// TestTheHostNameIsTheOneExceptionOfTheMarkers runs the whole collector on a
// planted configuration whose machine answers, as Talos does, with the
// configuration's host name as its member's and its etcd member's host name.
// The decided exceptions to "no marker leaves" are that host name, at the
// path "hostname" of a member and of an etcd member, and only in the form of
// a DNS name; and, to a hub that takes them, the named rows of the
// configuration (kernel parameter names, registry hosts) in their forms. A
// marker in those forms comes out there and nowhere else, and a marker out
// of form comes out nowhere. The settings are left out of this
// search: TestSettingsLetNoMarkerOut holds them, with their own exceptions.
func TestTheHostNameIsTheOneExceptionOfTheMarkers(t *testing.T) {
	tags := map[string]string{"1.13": "v1.13.12", "1.14": "v1.14.5"}
	for _, line := range allowlist.Lines {
		src := generated(t, line)[0]
		for _, c := range []struct {
			name string
			form func(int) string
			out  bool
		}{
			{"a host name in form", hostShaped, true},
			{"a host name out of form", freeText, false},
		} {
			for _, names := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/names=%v", line, c.name, names), func(t *testing.T) {
					m := &markers{form: c.form}
					raw, present := planted(t, line, src.raw, m)
					p, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
					if err != nil {
						t.Fatal(err)
					}
					hc := p.NetworkHostnameConfig()
					if hc == nil || !slices.Contains(present, hc.Hostname()) {
						t.Fatal("the planted configuration's host name holds no marker, so this test shows nothing")
					}
					host := hc.Hostname()
					addr := "10.0.0.2"
					f := &fakeTalos{
						members:  []Member{{ID: host, Hostname: host, MachineType: "controlplane", ControlPlane: true, Addresses: []netip.Addr{netip.MustParseAddr(addr)}}},
						versions: map[string]Version{addr: {Tag: tags[line]}},
						configs:  map[string][]byte{addr: raw},
						etcd:     []EtcdMember{{ID: 0xabc, Hostname: host}},
					}
					ctx := context.Background()
					if names {
						ctx = TakeConfigNames(ctx)
					}
					snap, err := collector(f, testKey(t)).Collect(ctx)
					if err != nil {
						t.Fatal(err)
					}
					// The second decided exception, only for a hub that takes
					// it: a kernel parameter's name and a registry's host in
					// the configuration, at the named rows and in their form.
					named := allowlist.NamedRows()
					var rest []Object
					config, exception, namedOut := 0, 0, 0
					for _, o := range snap.Objects {
						if strings.HasPrefix(o.Kind, SettingsKindPrefix) {
							continue
						}
						docKind, isConfig := strings.CutPrefix(o.Kind, ConfigKindPrefix)
						if isConfig {
							config++
						}
						kept := o
						kept.Fields = nil
						if isConfig && o.Name.Kind == KindClear {
							if f, ok := named[[2]string{docKind, "name"}]; ok && allowlist.HasForm(f, o.Name.Clear) {
								kept.Name = Value{}
							}
						}
						for _, fl := range o.Fields {
							if (o.Kind == KindMember || o.Kind == KindEtcdMember) && fl.Path == "hostname" && fl.Value.Kind == KindClear {
								exception++
								if fl.Value.Clear != host {
									t.Errorf("LEAK: the host name of a %s in clear is not the machine's host name", o.Kind)
								}
								continue
							}
							if isConfig {
								if f, ok := named[[2]string{docKind, fl.Path}]; ok && fl.Value.Kind == KindClear && allowlist.HasForm(f, fl.Value.Clear) {
									namedOut++
									continue
								}
								if ks := clearKeys(fl.Path); len(ks) > 0 {
									for _, k := range ks {
										if f, ok := named[[2]string{docKind, k.template}]; !ok || !allowlist.HasForm(f, k.text) {
											t.Errorf("LEAK: a map key in clear at %s %s, which is not a named row", o.Kind, k.template)
										}
									}
									namedOut++
									fl.Path = templateOf(fl.Path)
								}
							}
							kept.Fields = append(kept.Fields, fl)
						}
						rest = append(rest, kept)
					}
					switch {
					case !names && namedOut != 0:
						t.Errorf("LEAK: %d names of the configuration came out in clear to a hub that does not take them", namedOut)
					case names && c.out && namedOut == 0:
						t.Error("no kernel parameter's name or registry host came out in clear: the named rows are not reached")
					case !c.out && namedOut != 0:
						t.Errorf("LEAK: %d names out of form came out in clear", namedOut)
					}
					if config < 10 {
						t.Fatalf("%d documents of the configuration were read, so this test shows nothing", config)
					}
					out, err := json.Marshal(struct {
						Objects  []Object
						Problems []Problem
					}{rest, snap.Problems})
					if err != nil {
						t.Fatal(err)
					}
					report(t, searchOutput(out, present, "marker"))
					report(t, locate(rest, present))
					switch {
					case c.out && exception != 2:
						t.Errorf("the host name came out in clear %d times, want 2 (the member and the etcd member): the exception is not reached", exception)
					case !c.out && exception != 0:
						t.Errorf("LEAK: a host name out of form came out in clear %d times", exception)
					}
				})
			}
		}
	}
}

// clearKey is a map key that stands in clear in a field's path.
type clearKey struct {
	template string // the template path of the key, ending in allowlist.KeySuffix
	text     string
}

var reKeyInClear = regexp.MustCompile(`\{=[^}]*\}`)

// clearKeys lists the map keys in clear in a path, with their templates.
func clearKeys(path string) []clearKey {
	var out []clearKey
	for _, loc := range reKeyInClear.FindAllStringIndex(path, -1) {
		out = append(out, clearKey{template: templateOf(path[:loc[0]]) + "{}" + allowlist.KeySuffix, text: path[loc[0]+2 : loc[1]-1]})
	}
	return out
}

var reInstance = regexp.MustCompile(`\[[0-9]+\]|\{[^}]*\}`)

// templateOf turns the path of a field back into its template path.
func templateOf(path string) string {
	return reInstance.ReplaceAllStringFunc(path, func(s string) string {
		if s[0] == '[' {
			return "[]"
		}
		return "{}"
	})
}

// unvisited lists the paths of the list that can hold text and have no field
// in the objects.
func unvisited(list *allowlist.List, objects []Object) []string {
	seen := map[string]bool{}
	for _, o := range objects {
		for _, f := range o.Fields {
			seen[o.Kind+" "+templateOf(f.Path)] = true
		}
	}
	var missed []string
	for _, e := range list.Entries() {
		switch e.Shape {
		case allowlist.ShapeString, allowlist.ShapeBytes, allowlist.ShapeAny, allowlist.ShapeCustom, allowlist.ShapeRecursive:
		default:
			continue
		}
		if !seen[ConfigKindPrefix+e.Kind+" "+e.Path] {
			missed = append(missed, e.Kind+" "+e.Path)
		}
	}
	return missed
}

func count(fs []finding, check string) int {
	n := 0
	for _, f := range fs {
		if f.check == check {
			n++
		}
	}
	return n
}

// TestSelectorFields: the three fields that select a document's type carry
// nothing of the owner in clear. The legacy "version" is not checked by
// Talos (talosctl validate accepts any text there), so it can hold anything
// on a node: it is a digest unless it is "v1alpha1". A document with another
// apiVersion or kind is not loaded at all, and then nothing is sent.
func TestSelectorFields(t *testing.T) {
	const text = "OwnerSecretToken1234567890abcdefXYZ"
	for _, line := range allowlist.Lines {
		list, err := allowlist.Load(line)
		if err != nil {
			t.Fatal(err)
		}
		src := generated(t, line)[0]
		if !bytes.Contains(src.raw, []byte("version: v1alpha1\n")) {
			t.Fatal("the generated configuration has no legacy version line")
		}
		t.Run(line+"/version", func(t *testing.T) {
			for _, c := range []struct {
				text  string
				clear bool
			}{{"v1alpha1", true}, {text, false}, {freeText(1), false}, {"v1alpha2", false}, {"KubeletConfig", false}, {"controlplane", false}} {
				raw := bytes.Replace(src.raw, []byte("version: v1alpha1\n"), []byte("version: "+c.text+"\n"), 1)
				objects, err := ConfigObjects("m", raw, list, testKey(t), true)
				if err != nil {
					t.Fatalf("version %q: %v", c.text, err)
				}
				var got *Value
				for _, o := range objects {
					for _, f := range o.Fields {
						if o.Kind == ConfigKindPrefix+allowlist.LegacyKind && f.Path == "version" {
							got = &f.Value
						}
					}
				}
				switch {
				case got == nil:
					t.Fatalf("version %q: the field is not in the output", c.text)
				case c.clear && (got.Kind != KindClear || got.Clear != c.text):
					t.Errorf("the version %q is not in clear", c.text)
				case !c.clear && got.Kind != KindDigest:
					t.Errorf("LEAK (selector): the legacy version holds other text and is not a digest")
				}
				out, _ := json.Marshal(objects)
				if !c.clear && c.text != "KubeletConfig" && c.text != "controlplane" && bytes.Contains(out, []byte(c.text)) {
					t.Errorf("LEAK (selector): the text of the legacy version is in the output")
				}
				report(t, selectorFindings(objects))
			}
		})
		t.Run(line+"/apiVersion and kind", func(t *testing.T) {
			for _, doc := range []string{
				"apiVersion: " + text + "\nkind: HostnameConfig\nhostname: h\n",
				"apiVersion: v1alpha1\nkind: " + text + "\nhostname: h\n",
			} {
				raw := append(append([]byte{}, src.raw...), []byte("---\n"+doc)...)
				objects, err := ConfigObjects("m", raw, list, testKey(t), true)
				if !errors.Is(err, ErrConfigNotUnderstood) || objects != nil {
					t.Errorf("a document with another apiVersion or kind was not refused whole (%v, %d objects)", err, len(objects))
				}
			}
		})
	}
}
