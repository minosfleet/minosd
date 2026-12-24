// Package describe reads a cluster description (minosd.io/v1alpha1,
// kind Cluster), checks it and renders each machine's configuration from
// it, on the owner's side: nothing here talks to a hub or a cluster.
//
// A description names the cluster's versions, its machines by a stable
// key, and layers of Talos documents as the owner writes them, applied by
// rank. It never re-models a Talos field: a layer is plain Talos YAML.
package describe

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/machinekeys"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// APIVersion and Kind name the format.
const (
	APIVersion = "minosd.io/v1alpha1"
	Kind       = "Cluster"
)

// BaseGenerated is the base a description names: Talos's generator for the
// contract, with the owner's secrets bundle.
const BaseGenerated = "generated"

// baseImported is the base earlier releases also took, each machine's
// current configuration: refused, with the way on.
const baseImported = "imported"

// The roles of a machine.
const (
	RoleControlPlane = "controlplane"
	RoleWorker       = "worker"
)

// MatchKeys are the keys a machine is matched by, one per machine.
var MatchKeys = []string{"uuid", "hostname", "address", "mac", "serial"}

// keyProblem says why a key's value is refused, in the words a hub gives:
// out of its form, or a placeholder that many machines carry; "" when it
// is taken.
func keyProblem(key, value string) string {
	var k machinekeys.Keys
	switch key {
	case "uuid":
		if machinekeys.UUIDPlaceholder(value) {
			return "a placeholder that firmware leaves on many machines; name the machine by another key"
		}
		return ""
	case "hostname":
		k.Hostname = value
	case "address":
		k.Address = value
	case "mac":
		k.MAC = value
	case "serial":
		k.Serial = value
	default:
		return ""
	}
	_, problem := machinekeys.Check(k)
	return problem
}

// VarTag marks a scalar whose value is a variable's: `!var region`.
const VarTag = "!var"

// Description is a parsed cluster description, its variables set.
type Description struct {
	Name     string
	Endpoint string
	Versions Versions
	// SecretsBundle is the path of the owner's secrets bundle as the file
	// names it, relative to the file's directory; empty when not named.
	SecretsBundle string
	Base          string
	Machines      []Machine
	Layers        []Layer
	// Dir is the directory of the file: layer files and the bundle are
	// read relative to it.
	Dir string
}

// Versions are the cluster's targets.
type Versions struct {
	Talos      string `yaml:"talos"`
	Kubernetes string `yaml:"kubernetes"`
	// Contract is Talos's configuration contract, "v1.14": the line every
	// layer is validated for and the generator writes for.
	Contract string `yaml:"contract"`
	// AllowDowngrade says a version older than the cluster runs is meant:
	// without it `describe plan` refuses one, so a stale file is caught
	// before it is applied.
	AllowDowngrade bool `yaml:"allowDowngrade,omitempty"`
}

// Machine is one machine of the description.
type Machine struct {
	Name   string
	Match  Match
	Role   string
	Groups []string
}

// Match is the key a machine is found by.
type Match struct {
	Key   string
	Value string
}

// Target is where a layer goes: every machine, a role, a group or one
// machine.
type Target struct {
	All     bool
	Role    string
	Group   string
	Machine string
}

// String writes a target as the file writes it.
func (t Target) String() string {
	switch {
	case t.All:
		return "all"
	case t.Role != "":
		return "role " + t.Role
	case t.Group != "":
		return "group " + t.Group
	default:
		return "machine " + t.Machine
	}
}

// rank orders targets: narrower goes later and wins.
func (t Target) rank() int {
	switch {
	case t.All:
		return 0
	case t.Role != "":
		return 1
	case t.Group != "":
		return 2
	default:
		return 3
	}
}

// Layer is one layer: Talos documents for a target.
type Layer struct {
	To   Target
	File string
	// Replace are paths of the machine configuration the layer replaces
	// whole, as !replace on the value does.
	Replace []string
	// Text is the layer file's text, its variables set.
	Text string
}

// Problem is one thing wrong with a description.
type Problem struct {
	// Where names the place: a field of the file, or a layer's file.
	Where string
	What  string
}

func (p Problem) String() string {
	if p.Where == "" {
		return p.What
	}
	return p.Where + ": " + p.What
}

// Problems are every problem found; as an error, all of them.
type Problems []Problem

func (ps Problems) Error() string {
	lines := make([]string, len(ps))
	for i, p := range ps {
		lines[i] = p.String()
	}
	return strings.Join(lines, "\n")
}

// The file as YAML holds it; unknown fields are refused.
type file struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Metadata   struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		Endpoint string   `yaml:"endpoint"`
		Versions Versions `yaml:"versions"`
		Secrets  struct {
			Bundle string `yaml:"bundle"`
		} `yaml:"secrets"`
		Base     string            `yaml:"base"`
		Machines []rawMachine      `yaml:"machines"`
		Layers   []rawLayer        `yaml:"layers"`
		Values   map[string]string `yaml:"values"`
	} `yaml:"spec"`
}

type rawMachine struct {
	Name   string            `yaml:"name"`
	Match  map[string]string `yaml:"match"`
	Role   string            `yaml:"role"`
	Groups []string          `yaml:"groups"`
}

type rawLayer struct {
	To      yaml.Node `yaml:"to"`
	File    string    `yaml:"file"`
	Replace []string  `yaml:"replace"`
}

// The bounds of what is read.
const (
	maxFile     = 1 << 20 // a description or a layer file
	maxMachines = 1000
	maxLayers   = 1000
)

var (
	nameForm    = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,61}[a-z0-9])?$`)
	varForm     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	versionForm = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	lineForm    = regexp.MustCompile(`^v([0-9]+\.[0-9]+)$`)
)

// Load reads a description file and the layer files it names. values set
// variables over the file's own `values`. The description it returns is
// whole only when the error is nil; every problem found is in the error
// (Problems) when it is one of the description's.
func Load(path string, values map[string]string) (*Description, error) {
	data, err := readBounded(path)
	if err != nil {
		return nil, err
	}
	return Parse(data, filepath.Dir(path), values)
}

// Parse reads a description from its text; dir is where its layer files
// are.
func Parse(data []byte, dir string, values map[string]string) (*Description, error) {
	d, err := ParseWith(data, func(name string) ([]byte, error) { return ReadInside(dir, name) }, values)
	if d != nil {
		d.Dir = dir
	}
	return d, err
}

// FileReader reads a layer file the description names, by its path inside
// the description's directory (already checked to be one).
type FileReader func(name string) ([]byte, error)

// ErrNoFile is a layer file a set of files does not hold.
var ErrNoFile = errors.New("no such file")

// Files reads layer files from a set held in memory, by clean path
// (path.Clean: "./a.yaml" is "a.yaml").
func Files(set map[string][]byte) FileReader {
	return func(name string) ([]byte, error) {
		b, ok := set[path.Clean(name)]
		if !ok {
			return nil, ErrNoFile
		}
		if len(b) > maxFile {
			return nil, fmt.Errorf("%s is larger than %d bytes", name, maxFile)
		}
		return b, nil
	}
}

// ParseWith reads a description from its text, its layer files through
// read. The description's Dir is empty.
func ParseWith(data []byte, read FileReader, values map[string]string) (*Description, error) {
	var root yaml.Node
	dec0 := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec0.Decode(&root); err != nil {
		return nil, Problems{{What: "not YAML: " + oneLine(err)}}
	}
	var second yaml.Node
	if err := dec0.Decode(&second); !errors.Is(err, io.EOF) {
		return nil, Problems{{What: "a description is one YAML document"}}
	}
	if root.Kind != yaml.DocumentNode || len(root.Content) != 1 || root.Content[0].Kind != yaml.MappingNode {
		return nil, Problems{{What: "a description is one YAML mapping"}}
	}
	if err := refuseAliases(root.Content[0], ""); err != nil {
		return nil, err
	}
	vars, ps := variables(root.Content[0], values)
	if len(ps) > 0 {
		return nil, ps
	}
	if ps := setVars(root.Content[0], vars, "the file"); len(ps) > 0 {
		return nil, ps
	}
	resolved, err := yaml.Marshal(&root)
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(resolved))
	dec.KnownFields(true)
	var f file
	if err := dec.Decode(&f); err != nil {
		return nil, Problems{{What: oneLine(err)}}
	}
	d := &Description{
		Name: f.Metadata.Name, Endpoint: f.Spec.Endpoint, Versions: f.Spec.Versions,
		SecretsBundle: f.Spec.Secrets.Bundle, Base: f.Spec.Base,
	}
	var out Problems
	add := func(where, what string, args ...any) {
		out = append(out, Problem{Where: where, What: fmt.Sprintf(what, args...)})
	}
	if f.APIVersion != APIVersion {
		add("apiVersion", "is %q; this minosctl reads %s", f.APIVersion, APIVersion)
	}
	if f.Kind != Kind {
		add("kind", "is %q, not %s", f.Kind, Kind)
	}
	if !nameForm.MatchString(d.Name) {
		add("metadata.name", "%q is not a name: lower-case letters, digits, '-' and '.', at most 63", d.Name)
	}
	switch d.Base {
	case BaseGenerated:
		// Only a render of a generated base needs the endpoint
		// (errNoEndpoint): a hub does not know it, so its export names
		// none, and settings leave it to the machines.
		if d.Endpoint != "" {
			if u, err := url.Parse(d.Endpoint); err != nil || u.Scheme != "https" || u.Host == "" {
				add("spec.endpoint", "%q is not an https:// endpoint", d.Endpoint)
			}
		}
	case baseImported:
		add("spec.base", "imported is no more: minosctl describe convert writes the cluster's description over base: generated, to review and push")
	default:
		add("spec.base", "is %q, not %s", d.Base, BaseGenerated)
	}
	if !versionForm.MatchString(d.Versions.Talos) {
		add("spec.versions.talos", "%q is not a version like v1.14.7", d.Versions.Talos)
	}
	if !versionForm.MatchString(d.Versions.Kubernetes) {
		add("spec.versions.kubernetes", "%q is not a version like v1.37.3", d.Versions.Kubernetes)
	}
	if m := lineForm.FindStringSubmatch(d.Versions.Contract); m == nil {
		add("spec.versions.contract", "%q is not a contract like v1.14", d.Versions.Contract)
	} else if versionForm.MatchString(d.Versions.Talos) && lineNewer(m[1], lineOfVersion(d.Versions.Talos)) {
		add("spec.versions.contract", "%s is newer than Talos %s", d.Versions.Contract, d.Versions.Talos)
	}
	if b := d.SecretsBundle; b != "" && !localPath(b) {
		add("spec.secrets.bundle", "%q is not a path inside the description's directory", b)
	}

	names := map[string]bool{}
	keys := map[string]string{}
	groups := map[string]bool{}
	if len(f.Spec.Machines) == 0 {
		add("spec.machines", "no machine")
	}
	if len(f.Spec.Machines) > maxMachines {
		add("spec.machines", "more than %d", maxMachines)
		return nil, out
	}
	for i, rm := range f.Spec.Machines {
		where := fmt.Sprintf("spec.machines[%d]", i)
		m := Machine{Name: rm.Name, Role: rm.Role, Groups: rm.Groups}
		switch {
		case !nameForm.MatchString(m.Name):
			add(where+".name", "%q is not a name: lower-case letters, digits, '-' and '.', at most 63", m.Name)
		case names[m.Name]:
			add(where+".name", "%q is named twice", m.Name)
		}
		names[m.Name] = true
		if len(rm.Match) != 1 {
			add(where+".match", "needs exactly one of %s", strings.Join(MatchKeys, ", "))
		}
		for k, v := range rm.Match {
			m.Match = Match{Key: k, Value: v}
			switch {
			case !slices.Contains(MatchKeys, k):
				add(where+".match", "%q is not a key: %s", k, strings.Join(MatchKeys, ", "))
			case strings.TrimSpace(v) == "":
				add(where+".match."+k, "is empty")
			case keyProblem(k, v) != "":
				add(where+".match."+k, "%s", keyProblem(k, v))
			case keys[k+"\x00"+strings.ToLower(v)] != "":
				add(where+".match."+k, "%q also matches %s", v, keys[k+"\x00"+strings.ToLower(v)])
			default:
				keys[k+"\x00"+strings.ToLower(v)] = m.Name
			}
		}
		if m.Role != RoleControlPlane && m.Role != RoleWorker {
			add(where+".role", "is %q: %s or %s", m.Role, RoleControlPlane, RoleWorker)
		}
		seen := map[string]bool{}
		for j, g := range m.Groups {
			switch {
			case !nameForm.MatchString(g):
				add(fmt.Sprintf("%s.groups[%d]", where, j), "%q is not a name", g)
			case seen[g]:
				add(fmt.Sprintf("%s.groups[%d]", where, j), "%q is listed twice", g)
			}
			seen[g], groups[g] = true, true
		}
		d.Machines = append(d.Machines, m)
	}

	if len(f.Spec.Layers) > maxLayers {
		add("spec.layers", "more than %d", maxLayers)
		return nil, out
	}
	texts := map[string]string{}
	for i, rl := range f.Spec.Layers {
		where := fmt.Sprintf("spec.layers[%d]", i)
		l := Layer{File: rl.File, Replace: rl.Replace}
		to, err := target(&rl.To)
		if err != nil {
			add(where+".to", "%v", err)
		}
		l.To = to
		switch {
		case to.Role != "" && to.Role != RoleControlPlane && to.Role != RoleWorker:
			add(where+".to.role", "is %q: %s or %s", to.Role, RoleControlPlane, RoleWorker)
		case to.Group != "" && !groups[to.Group]:
			add(where+".to.group", "%q: no machine is in it", to.Group)
		case to.Machine != "" && !names[to.Machine]:
			add(where+".to.machine", "%q is not a machine of the description", to.Machine)
		}
		if !localPath(l.File) {
			add(where+".file", "%q is not a path inside the description's directory", l.File)
			d.Layers = append(d.Layers, l)
			continue
		}
		// A file named by many layers is read and set once: its text is
		// shared, not copied per layer.
		if t, ok := texts[l.File]; ok {
			l.Text = t
			d.Layers = append(d.Layers, l)
			continue
		}
		text, err := read(l.File)
		if err == nil && !utf8.Valid(text) {
			err = errors.New("not UTF-8 text: save it as UTF-8 first")
		}
		if err != nil {
			add(where+".file", "%s: %v", l.File, oneLine(err))
			d.Layers = append(d.Layers, l)
			continue
		}
		set, ps := setVarsIn(text, vars, l.File)
		out = append(out, ps...)
		texts[l.File] = set
		l.Text = set
		d.Layers = append(d.Layers, l)
	}
	if len(out) > 0 {
		return nil, out
	}
	return d, nil
}

// target reads a layer's `to`: "all", or a mapping of exactly one of
// role, group and machine.
func target(n *yaml.Node) (Target, error) {
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Value == "all" {
			return Target{All: true}, nil
		}
		return Target{}, fmt.Errorf("%q: all, or one of role, group and machine", n.Value)
	case yaml.MappingNode:
		if len(n.Content) != 2 {
			return Target{}, errors.New("exactly one of role, group and machine")
		}
		k, v := n.Content[0], n.Content[1]
		if v.Kind != yaml.ScalarNode || v.Value == "" {
			return Target{}, fmt.Errorf("%s needs a name", k.Value)
		}
		switch k.Value {
		case "role":
			return Target{Role: v.Value}, nil
		case "group":
			return Target{Group: v.Value}, nil
		case "machine":
			return Target{Machine: v.Value}, nil
		}
		return Target{}, fmt.Errorf("%q: one of role, group and machine", k.Value)
	}
	return Target{}, errors.New("missing: all, or one of role, group and machine")
}

// variables are the file's `spec.values` with values over them.
func variables(root *yaml.Node, values map[string]string) (map[string]string, Problems) {
	out := map[string]string{}
	var ps Problems
	if spec := child(root, "spec"); spec != nil {
		if vs := child(spec, "values"); vs != nil {
			if vs.Kind != yaml.MappingNode {
				return nil, Problems{{Where: "spec.values", What: "is a mapping of names to values"}}
			}
			for i := 0; i+1 < len(vs.Content); i += 2 {
				k, v := vs.Content[i], vs.Content[i+1]
				switch {
				case !varForm.MatchString(k.Value):
					ps = append(ps, Problem{Where: "spec.values", What: fmt.Sprintf("%q is not a variable's name", k.Value)})
				case v.Kind != yaml.ScalarNode || v.Tag == VarTag:
					ps = append(ps, Problem{Where: "spec.values." + k.Value, What: "is a plain value"})
				default:
					out[k.Value] = v.Value
				}
			}
		}
	}
	for k, v := range values {
		if !varForm.MatchString(k) {
			ps = append(ps, Problem{Where: "--values", What: fmt.Sprintf("%q is not a variable's name", k)})
			continue
		}
		out[k] = v
	}
	return out, ps
}

// setVars replaces every `!var name` scalar under n by the variable's
// value, a plain string.
func setVars(n *yaml.Node, vars map[string]string, where string) Problems {
	var ps Problems
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode && n.Tag == VarTag {
			if !varForm.MatchString(n.Value) {
				// Not quoted: what is not a name may be anything.
				ps = append(ps, Problem{Where: fmt.Sprintf("%s, line %d", where, n.Line), What: "!var names no variable: a name is letters, digits and _"})
				return
			}
			v, ok := vars[n.Value]
			if !ok {
				ps = append(ps, Problem{Where: fmt.Sprintf("%s, line %d", where, n.Line), What: fmt.Sprintf("the variable %q is not set", n.Value)})
				return
			}
			n.Tag, n.Value, n.Style = "!!str", v, yaml.DoubleQuotedStyle
			return
		}
		if n.Tag == VarTag {
			ps = append(ps, Problem{Where: fmt.Sprintf("%s, line %d", where, n.Line), What: "!var names a variable on a plain value"})
		}
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				if k := n.Content[i]; k.Tag == VarTag {
					ps = append(ps, Problem{Where: fmt.Sprintf("%s, line %d", where, k.Line), What: "!var is read on values, never on keys"})
				} else {
					walk(k)
				}
				walk(n.Content[i+1])
			}
			return
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(n)
	return ps
}

// setVarsIn sets the variables of a layer's text. A text without `!var`
// is kept as written, comments and all.
func setVarsIn(text []byte, vars map[string]string, where string) (string, Problems) {
	if !bytes.Contains(text, []byte(VarTag)) {
		return string(text), nil
	}
	var out []string
	dec := yaml.NewDecoder(bytes.NewReader(text))
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", Problems{{Where: where, What: "not YAML: " + oneLine(err)}}
		}
		if ps := setVars(&doc, vars, where); len(ps) > 0 {
			return "", ps
		}
		b, err := talosbase.MarshalKeepingText(&doc)
		if err != nil {
			return "", Problems{{Where: where, What: oneLine(err)}}
		}
		out = append(out, string(b))
	}
	return strings.Join(out, "---\n"), nil
}

func refuseAliases(n *yaml.Node, where string) error {
	if n.Kind == yaml.AliasNode || n.Anchor != "" || n.ShortTag() == "!!merge" {
		return Problems{{Where: fmt.Sprintf("line %d", n.Line), What: "anchors, aliases and merge keys are not read in a description"}}
	}
	for _, c := range n.Content {
		if err := refuseAliases(c, where); err != nil {
			return err
		}
	}
	return nil
}

func child(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// localPath says whether a path the file names stays inside its
// directory: relative, slash-separated, no "..".
func localPath(p string) bool {
	if p == "" || strings.Contains(p, "\\") {
		return false
	}
	return filepath.IsLocal(filepath.FromSlash(p))
}

// ReadInside reads a file the description names, relative to its
// directory, through the directory itself: a symbolic link that leads
// out of it is refused.
func ReadInside(dir, name string) ([]byte, error) {
	if !localPath(name) {
		return nil, fmt.Errorf("%q is not a path inside the description's directory", name)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readAll(f, name)
}

func readBounded(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readAll(f, path)
}

func readAll(f io.Reader, path string) ([]byte, error) {
	var b bytes.Buffer
	n, err := b.ReadFrom(io.LimitReader(f, maxFile+1))
	if err != nil {
		return nil, err
	}
	if n > maxFile {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxFile)
	}
	return b.Bytes(), nil
}

// lineOfVersion is "1.14" of "v1.14.7".
func lineOfVersion(v string) string {
	parts := strings.SplitN(strings.TrimPrefix(v, "v"), ".", 3)
	if len(parts) < 2 {
		return ""
	}
	return parts[0] + "." + parts[1]
}

// lineNewer says whether line a is newer than line b ("1.15" > "1.14").
func lineNewer(a, b string) bool {
	var am, an, bm, bn int
	if _, err := fmt.Sscanf(a, "%d.%d", &am, &an); err != nil {
		return false
	}
	if _, err := fmt.Sscanf(b, "%d.%d", &bm, &bn); err != nil {
		return false
	}
	return am > bm || (am == bm && an > bn)
}

func oneLine(err error) string { return strings.Join(strings.Fields(err.Error()), " ") }
