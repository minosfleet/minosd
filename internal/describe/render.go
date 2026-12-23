package describe

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/config/validation"
	"go.yaml.in/yaml/v3"
	yaml4 "go.yaml.in/yaml/v4"
)

// Inputs are what a render reads besides the description.
type Inputs struct {
	// Bundle is the owner's secrets bundle: needed for a generated base.
	Bundle *secrets.Bundle
	// BaseDir holds each machine's current configuration as
	// <name>.yaml: needed for an imported base, and over a generated one
	// for the values its layers keep on the machine (!kept).
	BaseDir string
}

// Step is one patch of a machine's render, in order: a layer, or the
// deletions of a layer's `replace` before it; over a generated base, what
// the merged layers remove, then what they set.
type Step struct {
	// Name is the step's file name: its place, then where it comes from.
	Name  string
	Patch []byte
}

// Rendered is one machine's render.
type Rendered struct {
	Machine string
	// Base is the configuration the steps apply to.
	Base   []byte
	Steps  []Step
	Config []byte
	// Digest is the SHA-256 of Config, in hex.
	Digest string
}

// ReadOnce reads a file the owner names (a secrets bundle, variables)
// once and bounded: a pipe or the FIFO of `sops exec-file` gives its
// bytes a single time.
func ReadOnce(path string) ([]byte, error) { return readBounded(path) }

// ParseBundle decodes a secrets bundle as `talosctl gen secrets` writes
// it, and checks that it holds every secret the contract needs. Its text
// is never in an error.
func ParseBundle(data []byte, contractVersion string) (*secrets.Bundle, error) {
	contract, err := config.ParseContractFromVersion(contractVersion)
	if err != nil {
		return nil, err
	}
	b := &secrets.Bundle{Clock: secrets.NewClock()}
	if err := yaml4.Unmarshal(data, b); err != nil {
		return nil, errors.New("it is not a secrets bundle as talosctl gen secrets writes it")
	}
	if err := b.Validate(contract); err != nil {
		return nil, fmt.Errorf("it lacks what the %s contract needs: %s", contractVersion, oneLine(err))
	}
	return b, nil
}

// errNoEndpoint is why a description without an endpoint is not rendered
// over a generated base: the machines' configurations name it.
var errNoEndpoint = errors.New("a generated base needs the cluster's endpoint: set spec.endpoint, as cluster.controlPlane.endpoint in a machine's configuration")

// Render renders every machine of a checked description. Over a generated
// base the layers are settings, merged as the hub and the agent merge them
// (settingsSteps). Over an imported base: the base, then
// the layers that reach it by rank (all, role, group, machine; within a
// rank in the file's order), each applied once with Talos's patcher. A
// layer's `replace` deletes its paths from what came before it, as a
// patch of its own. Each result must load and validate as Talos validates
// a machine's configuration. Problems name the machines whose render
// failed; nothing is rendered then.
func Render(d *Description, in Inputs) ([]Rendered, error) {
	contract, err := config.ParseContractFromVersion(d.Versions.Contract)
	if err != nil {
		return nil, Problems{{Where: "spec.versions.contract", What: oneLine(err)}}
	}
	own := func(m Machine) ([]byte, error) {
		b, err := readBounded(filepath.Join(in.BaseDir, m.Name+".yaml"))
		if err != nil {
			return nil, err
		}
		if err := sameMachine(d, m, b); err != nil {
			return nil, fmt.Errorf("%s.yaml: %w", m.Name, err)
		}
		return b, nil
	}
	bases := map[string][]byte{}
	base := func(m Machine) ([]byte, error) {
		switch d.Base {
		case BaseImported:
			if in.BaseDir == "" {
				return nil, errors.New("an imported base is read from each machine's configuration: give --base DIR")
			}
			return own(m)
		default:
			if b := bases[m.Role]; b != nil {
				return b, nil
			}
			if d.Endpoint == "" {
				return nil, errNoEndpoint
			}
			if in.Bundle == nil {
				return nil, errors.New("a generated base needs the owner's secrets bundle: give --secrets FILE")
			}
			gin, err := generate.NewInput(d.Name, d.Endpoint, strings.TrimPrefix(d.Versions.Kubernetes, "v"),
				generate.WithVersionContract(contract), generate.WithSecretsBundle(in.Bundle))
			if err != nil {
				return nil, err
			}
			role := machine.TypeWorker
			if m.Role == RoleControlPlane {
				role = machine.TypeControlPlane
			}
			p, err := gin.Config(role)
			if err != nil {
				return nil, err
			}
			b, err := p.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
			if err != nil {
				return nil, err
			}
			bases[m.Role] = b
			return b, nil
		}
	}
	var out []Rendered
	var ps Problems
	for _, m := range d.Machines {
		where := "machine " + m.Name
		b, err := base(m)
		if err != nil {
			ps = append(ps, Problem{Where: where, What: oneLine(err)})
			continue
		}
		r := Rendered{Machine: m.Name, Base: b}
		if d.Base == BaseGenerated {
			live := func() ([]byte, error) { return nil, nil }
			if in.BaseDir != "" {
				live = func() ([]byte, error) { return own(m) }
			}
			if r.Steps, err = d.settingsSteps(m, b, live); err != nil {
				ps = append(ps, Problem{Where: where, What: oneLine(err)})
				continue
			}
		} else {
			r.Steps = d.Steps(m)
		}
		if len(r.Steps) > maxSteps {
			ps = append(ps, Problem{Where: where, What: fmt.Sprintf("%d patches, more than %d", len(r.Steps), maxSteps)})
			continue
		}
		cur := b
		for _, s := range r.Steps {
			if cur, err = applyPatch(cur, s.Patch); err != nil {
				ps = append(ps, Problem{Where: where + ", " + s.Name, What: oneLine(err)})
				break
			}
		}
		if err != nil {
			continue
		}
		if err := validConfig(cur); err != nil {
			ps = append(ps, Problem{Where: where, What: oneLine(err)})
			continue
		}
		sum := sha256.Sum256(cur)
		r.Config, r.Digest = cur, hex.EncodeToString(sum[:])
		out = append(out, r)
	}
	if len(ps) > 0 {
		return nil, ps
	}
	return out, nil
}

// reaching are the layers that reach a machine, by their index: by rank,
// within a rank in the file's order.
func (d *Description) reaching(m Machine) []int {
	idx := make([]int, 0, len(d.Layers))
	for i, l := range d.Layers {
		if reaches(l.To, m) {
			idx = append(idx, i)
		}
	}
	slices.SortStableFunc(idx, func(a, b int) int { return d.Layers[a].To.rank() - d.Layers[b].To.rank() })
	return idx
}

// Steps are a machine's patches over an imported base, in order: the
// layers that reach it, each after the deletions of its `replace`.
func (d *Description) Steps(m Machine) []Step {
	var out []Step
	for _, i := range d.reaching(m) {
		l := d.Layers[i]
		label := fileLabel(l.To)
		if len(l.Replace) > 0 {
			out = append(out, Step{Name: fmt.Sprintf("%03d-%s-replace.yaml", len(out)+1, label), Patch: deletions(l.Replace)})
		}
		out = append(out, Step{Name: fmt.Sprintf("%03d-%s.yaml", len(out)+1, label), Patch: []byte(l.Text)})
	}
	return out
}

func fileLabel(t Target) string {
	switch {
	case t.All:
		return "all"
	case t.Role != "":
		return "role-" + t.Role
	case t.Group != "":
		return "group-" + t.Group
	default:
		return "machine-" + t.Machine
	}
}

// deletions is the patch that deletes each path from its document:
// `$patch: delete` at its end, the form Talos's patcher reads; one
// document of the patch per document named, in the order first named.
func deletions(paths []string) []byte {
	var order []string
	roots := map[string]*yaml.Node{}
	for _, p := range paths {
		doc, names, ok := replacePath(p)
		if !ok {
			continue
		}
		root := roots[doc]
		if root == nil {
			root = &yaml.Node{Kind: yaml.MappingNode}
			if doc != "v1alpha1" {
				kind, name, named := strings.Cut(doc, "/")
				root.Content = append(root.Content, scalar("apiVersion"), scalar("v1alpha1"), scalar("kind"), scalar(kind))
				if named {
					root.Content = append(root.Content, scalar("name"), scalar(name))
				}
			}
			roots[doc] = root
			order = append(order, doc)
		}
		n := root
		for i, name := range names {
			next := child(n, name)
			if next == nil {
				next = &yaml.Node{Kind: yaml.MappingNode}
				n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: name}, next)
			}
			if i == len(names)-1 {
				next.Content = []*yaml.Node{{Kind: yaml.ScalarNode, Value: "$patch"}, {Kind: yaml.ScalarNode, Value: "delete"}}
			}
			n = next
		}
	}
	var docs []string
	for _, doc := range order {
		b, err := yaml.Marshal(roots[doc])
		if err != nil {
			// A tree of plain mappings and strings always encodes.
			panic(err)
		}
		docs = append(docs, string(b))
	}
	return []byte(strings.Join(docs, "---\n"))
}

func scalar(v string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Value: v} }

func applyPatch(cur, patch []byte) ([]byte, error) {
	p, err := configpatcher.LoadPatch(patch)
	if err != nil {
		return nil, err
	}
	o, err := configpatcher.Apply(configpatcher.WithBytes(cur), []configpatcher.Patch{p})
	if err != nil {
		return nil, err
	}
	return o.Bytes()
}

// metal is the runtime mode `talosctl validate --mode metal` checks for.
type metal struct{}

func (metal) String() string        { return "metal" }
func (metal) RequiresInstall() bool { return true }
func (metal) InContainer() bool     { return false }

func validConfig(b []byte) error {
	cfg, err := configloader.NewFromBytes(b)
	if err != nil {
		return err
	}
	_, err = cfg.Validate(metal{}, validation.WithLocal())
	return err
}

// ApplySteps applies a machine's steps over its base: what `talosctl`
// does with the files WriteSteps writes.
func ApplySteps(base []byte, steps []Step) ([]byte, error) {
	cur := base
	for _, s := range steps {
		var err error
		if cur, err = applyPatch(cur, s.Patch); err != nil {
			return nil, fmt.Errorf("%s: %w", s.Name, err)
		}
	}
	return cur, nil
}

// maxSteps bounds a machine's patches: their names sort as written.
const maxSteps = 999

// stepName is the form of a step's file name.
var stepName = regexp.MustCompile(`^[0-9]{3}-[a-z0-9.-]+\.yaml$`)

// sameMachine refuses an imported base that is not of the machine the
// description says: another role, another cluster, another endpoint.
// Talos's own text is not said: a base holds the cluster's keys.
func sameMachine(d *Description, m Machine, b []byte) error {
	cfg, err := configloader.NewFromBytes(b)
	if err != nil {
		return errors.New("it does not load as a Talos configuration this minosctl reads")
	}
	if cfg.Machine() == nil || cfg.K8sClusterConfig() == nil {
		return errors.New("it holds no machine configuration")
	}
	if got := cfg.Machine().Type().String(); got != m.Role {
		return fmt.Errorf("it is a %s's configuration, and the description says %s", got, m.Role)
	}
	k := cfg.K8sClusterConfig()
	if got := k.ClusterName(); got != d.Name {
		return fmt.Errorf("it is of the cluster %q, and the description is of %q", got, d.Name)
	}
	if e := k.ClusterEndpoint(); d.Endpoint != "" && e != nil && e.String() != d.Endpoint {
		return fmt.Errorf("its endpoint is %s, and the description says %s", e, d.Endpoint)
	}
	return nil
}

// ownDir makes dir a directory only its owner reads: made when missing,
// refused when it is a symbolic link or not a directory, its mode set to
// 0700 when it is one.
func ownDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	return os.Chmod(dir, 0o700)
}

// writeIn writes a file inside root as a new file of mode 0600, then
// renames it over the name: an existing file's mode and a symbolic link
// at the name are not followed.
func writeIn(root *os.Root, name string, data []byte) error {
	tmp := "." + name + ".new"
	_ = root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		_ = root.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return root.Rename(tmp, name)
}

// WriteConfigs writes each machine's configuration to dir/<name>.yaml and
// their digests to dir/sha256sums, as sha256sum writes them, in a
// directory only its owner reads. It returns the other .yaml files it
// found there, which this render did not write.
func WriteConfigs(dir string, rs []Rendered) (others []string, err error) {
	if err := ownDir(dir); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	written := map[string]bool{}
	var sums strings.Builder
	for _, r := range rs {
		if err := writeIn(root, r.Machine+".yaml", r.Config); err != nil {
			return nil, err
		}
		written[r.Machine+".yaml"] = true
		fmt.Fprintf(&sums, "%s  %s.yaml\n", r.Digest, r.Machine)
	}
	if err := writeIn(root, "sha256sums", []byte(sums.String())); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".yaml") && !written[e.Name()] {
			others = append(others, e.Name())
		}
	}
	return others, nil
}

// WriteSteps writes each machine's patches to dir/<name>/, named in their
// order, for `talosctl` to apply over the machine's base. Patch files of
// an earlier run there (named as steps are) are removed first, so that
// the directory holds this render's steps alone.
func WriteSteps(dir string, rs []Rendered) error {
	if err := ownDir(dir); err != nil {
		return err
	}
	for _, r := range rs {
		md := filepath.Join(dir, r.Machine)
		if err := ownDir(md); err != nil {
			return err
		}
		if err := writeSteps(md, r.Steps); err != nil {
			return err
		}
	}
	return nil
}

func writeSteps(md string, steps []Step) error {
	root, err := os.OpenRoot(md)
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := os.ReadDir(md)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if stepName.MatchString(e.Name()) {
			if err := root.Remove(e.Name()); err != nil {
				return err
			}
		}
	}
	for _, s := range steps {
		if err := writeIn(root, s.Name, s.Patch); err != nil {
			return err
		}
	}
	return nil
}
