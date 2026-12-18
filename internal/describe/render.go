package describe

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
)

// Inputs are what a render reads besides the description.
type Inputs struct {
	// Bundle is the owner's secrets bundle: needed for a generated base.
	Bundle *secrets.Bundle
	// BaseDir holds each machine's current configuration as
	// <name>.yaml: needed for an imported base.
	BaseDir string
}

// Step is one patch of a machine's render, in order: a layer, or the
// deletions of a layer's `replace` before it.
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

// LoadBundle reads a secrets bundle as `talosctl gen secrets` writes it.
func LoadBundle(path string) (*secrets.Bundle, error) {
	if _, err := readBounded(path); err != nil {
		return nil, err
	}
	return secrets.LoadBundle(path)
}

// Render renders every machine of a checked description: its base, then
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
	bases := map[string][]byte{}
	base := func(m Machine) ([]byte, error) {
		switch d.Base {
		case BaseImported:
			if in.BaseDir == "" {
				return nil, errors.New("an imported base is read from each machine's configuration: give --base DIR")
			}
			b, err := readBounded(filepath.Join(in.BaseDir, m.Name+".yaml"))
			if err != nil {
				return nil, err
			}
			return b, nil
		default:
			if b := bases[m.Role]; b != nil {
				return b, nil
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
		r := Rendered{Machine: m.Name, Base: b, Steps: d.Steps(m)}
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

// Steps are a machine's patches in order: the layers that reach it by
// rank, within a rank in the file's order, each after the deletions of
// its `replace`.
func (d *Description) Steps(m Machine) []Step {
	idx := make([]int, 0, len(d.Layers))
	for i, l := range d.Layers {
		if reaches(l.To, m) {
			idx = append(idx, i)
		}
	}
	slices.SortStableFunc(idx, func(a, b int) int { return d.Layers[a].To.rank() - d.Layers[b].To.rank() })
	var out []Step
	for _, i := range idx {
		l := d.Layers[i]
		label := fileLabel(l.To)
		if len(l.Replace) > 0 {
			out = append(out, Step{Name: fmt.Sprintf("%02d-%s-replace.yaml", len(out)+1, label), Patch: deletions(l.Replace)})
		}
		out = append(out, Step{Name: fmt.Sprintf("%02d-%s.yaml", len(out)+1, label), Patch: []byte(l.Text)})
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

// WriteConfigs writes each machine's configuration to dir/<name>.yaml and
// their digests to dir/sha256sums, as sha256sum writes them.
func WriteConfigs(dir string, rs []Rendered) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var sums strings.Builder
	for _, r := range rs {
		if err := os.WriteFile(filepath.Join(dir, r.Machine+".yaml"), r.Config, 0o600); err != nil {
			return err
		}
		fmt.Fprintf(&sums, "%s  %s.yaml\n", r.Digest, r.Machine)
	}
	return os.WriteFile(filepath.Join(dir, "sha256sums"), []byte(sums.String()), 0o600)
}

// WriteSteps writes each machine's patches to dir/<name>/, named in their
// order, for `talosctl` to apply over the machine's base.
func WriteSteps(dir string, rs []Rendered) error {
	for _, r := range rs {
		md := filepath.Join(dir, r.Machine)
		if err := os.MkdirAll(md, 0o700); err != nil {
			return err
		}
		for _, s := range r.Steps {
			if err := os.WriteFile(filepath.Join(md, s.Name), s.Patch, 0o600); err != nil {
				return err
			}
		}
	}
	return nil
}
