package attach

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/template"
	"time"
)

//go:embed templates
var templates embed.FS

// Names of the files attach writes.
const (
	FileSteps       = "STEPS.md"
	FileAttachPatch = "talos-attach-patch.yaml"
	FileDetachPatch = "talos-detach-patch.yaml"
	FileNamespace   = "namespace.yaml"
	FileAgent       = "agent.yaml"
	// FileManage is the switch to the manage mode, written when a manage
	// image is given; attach never applies it.
	FileManage = "manage.yaml"
	// FileManageOff is the way back from the manage mode in one kubectl
	// apply: the manage mode's six objects emptied, then the observe
	// Deployment. Written with manage.yaml; attach never applies it.
	FileManageOff = "manage-off.yaml"
)

// File is one file of the attach material.
type File struct {
	Name    string
	Content []byte
}

// Material is what attach writes for one cluster. Its files hold no
// secret: the join token is named by its path only, or, when it was given
// by value, not at all.
type Material struct {
	Line          Line
	JoinTokenFile string
	Files         []File
	// token is the join token given by value; only Apply uses it.
	token *JoinToken
	// configImport is the setting of config imports the owner gave
	// (Params.ConfigImport), empty when none was; Apply writes it over
	// the running agent's.
	configImport string
}

var funcs = template.FuncMap{
	"indent": func(n int, s string) string {
		pad := strings.Repeat(" ", n)
		var b strings.Builder
		for _, line := range strings.SplitAfter(s, "\n") {
			if line != "" {
				b.WriteString(pad + line)
			}
		}
		return b.String()
	},
	"shellquote": func(s string) string {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	},
}

// Render checks p and returns the attach material for it.
func Render(p Params) (*Material, error) {
	return render(p, time.Now())
}

func render(p Params, now time.Time) (*Material, error) {
	m, err := p.validate(now)
	if err != nil {
		return nil, err
	}
	out := &Material{Line: m.Line, JoinTokenFile: m.JoinTokenFile, token: p.JoinToken, configImport: p.ConfigImport}
	files := []struct{ name, source string }{
		{FileSteps, "STEPS.md.tmpl"},
		{FileAttachPatch, "talos-attach-patch-" + string(m.Line) + ".yaml"},
		{FileDetachPatch, "talos-detach-patch-" + string(m.Line) + ".yaml"},
		{FileNamespace, "namespace.yaml.tmpl"},
		{FileAgent, "agent.yaml.tmpl"},
	}
	if m.AgentManageImage != "" {
		files = append(files, struct{ name, source string }{FileManage, "manage.yaml.tmpl"},
			struct{ name, source string }{FileManageOff, "manage-off.yaml.tmpl"})
	}
	for _, f := range files {
		src, err := templates.ReadFile("templates/" + f.source)
		if err != nil {
			return nil, fmt.Errorf("attach: no template for %s on Talos %s", f.name, m.Line)
		}
		content := src
		if strings.HasSuffix(f.source, ".tmpl") {
			t, err := newTemplate(f.source, src)
			if err != nil {
				return nil, err
			}
			data := m
			if f.name == FileManage {
				data = m.manage()
			}
			var b bytes.Buffer
			if err := t.Execute(&b, data); err != nil {
				return nil, fmt.Errorf("attach: template %s: %w", f.source, err)
			}
			content = b.Bytes()
		}
		out.Files = append(out.Files, File{Name: f.name, Content: content})
	}
	return out, nil
}

// Write puts the material into dir, which must not exist yet or be empty.
// The directory is created for its owner only; nothing existing is
// overwritten.
func (m *Material) Write(dir string) error {
	if dir == "" {
		return errors.New("an output directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("the output directory %s cannot be created", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("the output directory %s cannot be read", dir)
	}
	if len(entries) != 0 {
		return fmt.Errorf("the output directory %s is not empty, and nothing is overwritten: name a directory that does not exist yet or is empty, or leave out --out and minosctl makes a new one", dir)
	}
	for _, f := range m.Files {
		path := filepath.Join(dir, f.Name)
		fd, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return fmt.Errorf("%s cannot be created", path)
		}
		_, werr := fd.Write(f.Content)
		cerr := fd.Close()
		if werr != nil || cerr != nil {
			return fmt.Errorf("%s cannot be written", path)
		}
	}
	return nil
}

// file returns the content of one file of the material.
func (m *Material) file(name string) []byte {
	for _, f := range m.Files {
		if f.Name == name {
			return f.Content
		}
	}
	return nil
}
