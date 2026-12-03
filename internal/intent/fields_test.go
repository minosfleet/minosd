package intent

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
)

// freeFormNames are the field names (Go name or YAML name) of typed places
// where a secret is usually put: environments, file contents, manifests,
// pods, request headers and credential provider settings.
var freeFormNames = []string{
	"env", "environment", "variables", "content", "contents", "files", "configfiles",
	"manifest", "inlinemanifests", "pod", "pods", "headers", "extramanifestheaders", "credentialproviderconfig", "configuration",
}

// notSecretFields are untyped or free-form fields that are not refused,
// each with the reason: they hold a policy or a quantity, never a
// credential, by what Kubernetes and Talos put there. A PEM block in any of
// them is refused by the scan of the whole text anyway. A field found by
// TestEveryFreeFormFieldIsRefused that is neither refused nor here fails the
// test, and so does an entry here that matches no field.
var notSecretFields = map[string]string{
	"v1alpha1 cluster.apiServer.admissionControl.configuration": "admission plugin settings: a policy",
	"KubeAdmissionControlConfig configuration":                  "admission plugin settings: a policy",
	"v1alpha1 cluster.apiServer.auditPolicy":                    "the audit policy's rules",
	"KubeAuditPolicyConfig configuration":                       "the audit policy's rules",
	"KubeAuthenticationConfig configuration":                    "issuers, audiences and claim mappings of structured authentication",
	"v1alpha1 machine.seccompProfiles.value":                    "a seccomp profile: system calls and actions",
	"CRICustomizationConfig content":                            "judged by its TOML keys against criKeys (crifragment.go, ADR 0099), never as free text",
	// A component's resource requests and limits: CPU and memory quantities.
	"KubeAPIServerConfig resources.requests":                quantities,
	"KubeAPIServerConfig resources.limits":                  quantities,
	"KubeControllerManagerConfig resources.requests":        quantities,
	"KubeControllerManagerConfig resources.limits":          quantities,
	"KubeFlannelCNIConfig resources.requests":               quantities,
	"KubeFlannelCNIConfig resources.limits":                 quantities,
	"KubeProxyConfig resources.requests":                    quantities,
	"KubeProxyConfig resources.limits":                      quantities,
	"KubeSchedulerConfig resources.requests":                quantities,
	"KubeSchedulerConfig resources.limits":                  quantities,
	"v1alpha1 cluster.apiServer.resources.requests":         quantities,
	"v1alpha1 cluster.apiServer.resources.limits":           quantities,
	"v1alpha1 cluster.controllerManager.resources.requests": quantities,
	"v1alpha1 cluster.controllerManager.resources.limits":   quantities,
	"v1alpha1 cluster.scheduler.resources.requests":         quantities,
	"v1alpha1 cluster.scheduler.resources.limits":           quantities,
}

const quantities = "resource requests and limits: CPU and memory quantities"

// machineryDir is the source of the pinned machinery.
func machineryDir(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/siderolabs/talos/pkg/machinery").Output()
	if err != nil {
		t.Fatalf("go list the machinery: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// registeredKinds are the document kinds the pinned machinery registers:
// the first argument of every registry.Register call in its config types,
// a string or a constant of the same package.
func registeredKinds(t *testing.T) []string {
	t.Helper()
	root := filepath.Join(machineryDir(t), "config", "types")
	fset := token.NewFileSet()
	consts := map[string]map[string]string{} // package dir -> name -> value
	type call struct {
		dir string
		arg ast.Expr
	}
	var calls []call
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		dir := filepath.Dir(path)
		if consts[dir] == nil {
			consts[dir] = map[string]string{}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.ValueSpec:
				for i, name := range v.Names {
					if i < len(v.Values) {
						if lit, ok := v.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							consts[dir][name.Name], _ = strconv.Unquote(lit.Value)
						}
					}
				}
			case *ast.CallExpr:
				if sel, ok := v.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Register" {
					if x, ok := sel.X.(*ast.Ident); ok && x.Name == "registry" && len(v.Args) > 0 {
						calls = append(calls, call{dir, v.Args[0]})
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, c := range calls {
		switch a := c.arg.(type) {
		case *ast.BasicLit:
			s, _ := strconv.Unquote(a.Value)
			kinds = append(kinds, s)
		case *ast.Ident:
			s, ok := consts[c.dir][a.Name]
			if !ok {
				t.Fatalf("registry.Register(%s) in %s: the constant is not a string of its package", a.Name, c.dir)
			}
			kinds = append(kinds, s)
		default:
			t.Fatalf("registry.Register in %s with an argument this test cannot read", c.dir)
		}
	}
	sort.Strings(kinds)
	if len(kinds) < 50 {
		t.Fatalf("only %d registrations found in %s", len(kinds), root)
	}
	return kinds
}

// documentType is the Go type the machinery decodes a kind into, or nil.
func documentType(kind string) reflect.Type {
	if kind == "v1alpha1" {
		return reflect.TypeOf(v1alpha1.Config{})
	}
	for _, text := range []string{"apiVersion: v1alpha1\nkind: " + kind + "\nname: probe\n", "apiVersion: v1alpha1\nkind: " + kind + "\n"} {
		cfg, err := configloader.NewFromBytes([]byte(text), configloader.WithNoValidation())
		if err == nil && len(cfg.Documents()) == 1 {
			return reflect.TypeOf(cfg.Documents()[0])
		}
	}
	return nil
}

const machineryPkg = "github.com/siderolabs/talos/pkg/machinery"

// untyped reports whether a type holds whatever its author puts in it: the
// machinery's Unstructured and Env, an interface, or a map or list of one.
func untyped(typ reflect.Type) bool {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if strings.HasPrefix(typ.PkgPath(), machineryPkg) && (typ.Name() == "Unstructured" || typ.Name() == "Env") {
		return true
	}
	switch typ.Kind() {
	case reflect.Interface:
		return true
	case reflect.Map, reflect.Slice, reflect.Array:
		return untyped(typ.Elem())
	}
	return false
}

// freeFormFields walks a type and returns the YAML paths of its untyped
// fields and of its typed free-form ones; a list element is not a step, a
// map value is "*".
func freeFormFields(typ reflect.Type) [][]string {
	var out [][]string
	var walk func(reflect.Type, []string, []reflect.Type)
	walk = func(typ reflect.Type, path []string, seen []reflect.Type) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array {
			typ = typ.Elem()
		}
		if typ.Kind() == reflect.Map {
			walk(typ.Elem(), append(slices.Clone(path), "*"), seen)
			return
		}
		if typ.Kind() != reflect.Struct || slices.Contains(seen, typ) {
			return
		}
		seen = append(seen, typ)
		for i := range typ.NumField() {
			f := typ.Field(i)
			if !f.IsExported() {
				continue
			}
			tag := strings.Split(f.Tag.Get("yaml"), ",")
			name := tag[0]
			if name == "-" {
				continue
			}
			if slices.Contains(tag[1:], "inline") {
				walk(f.Type, path, seen)
				continue
			}
			if name == "" {
				name = f.Name
			}
			p := append(slices.Clone(path), name)
			if untyped(f.Type) || slices.Contains(freeFormNames, strings.ToLower(name)) || slices.Contains(freeFormNames, strings.ToLower(f.Name)) {
				out = append(out, p)
				continue
			}
			walk(f.Type, p, seen)
		}
	}
	walk(typ, nil, nil)
	return out
}

// refusedAt reports whether a path is refused by a secretFields entry of its
// kind that is the path or an ancestor of it.
func refusedAt(fields map[string][][]string, kind string, path []string) bool {
	if secretDocuments[kind] {
		return true
	}
	for _, want := range fields[kind] {
		if len(want) > len(path) {
			continue
		}
		match := true
		for i := range want {
			if want[i] != "*" && want[i] != path[i] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// freeFormProblems is the check of TestEveryFreeFormFieldIsRefused on given
// kinds, refused fields and allow-list; it returns what is wrong, sorted.
func freeFormProblems(kinds []string, fields map[string][][]string, allowed map[string]string) []string {
	var out []string
	used := map[string]bool{}
	for _, kind := range kinds {
		typ := documentType(kind)
		if typ == nil {
			out = append(out, "kind "+kind+" is registered and the machinery does not load it, so it is not walked")
			continue
		}
		for _, path := range freeFormFields(typ) {
			key := kind + " " + strings.Join(path, ".")
			if _, ok := allowed[key]; ok {
				used[key] = true
				continue
			}
			if !refusedAt(fields, kind, path) {
				out = append(out, key+": an untyped or free-form field is not refused; add it to secretFields, or to notSecretFields with the reason")
			}
		}
	}
	for key := range allowed {
		if !used[key] {
			out = append(out, "notSecretFields names "+key+", which no document has")
		}
	}
	for kind := range fields {
		if !slices.Contains(kinds, kind) {
			out = append(out, "secretFields names kind "+kind+", which the machinery does not register")
		}
	}
	sort.Strings(out)
	return out
}

// TestEveryFreeFormFieldIsRefused walks every document kind the pinned
// machinery registers and fails for a field that holds anything (untyped,
// or the machinery's Env) or a typed free-form one (an environment, a
// file's content, a manifest) that is neither refused nor allowed with a
// reason. A new Talos that adds one turns it red.
func TestEveryFreeFormFieldIsRefused(t *testing.T) {
	for _, p := range freeFormProblems(registeredKinds(t), secretFields, notSecretFields) {
		t.Error(p)
	}
}

// TestTheTypeWalkGoesRed: the walk reports a refused entry taken away, an
// allow-list entry that matches nothing, and a kind it cannot load.
func TestTheTypeWalkGoesRed(t *testing.T) {
	kinds := append(registeredKinds(t), "NoSuchConfig")
	fields := map[string][][]string{}
	for k, v := range secretFields {
		fields[k] = v
	}
	delete(fields, "KubeletConfig")
	allowed := map[string]string{"v1alpha1 machine.noSuchField": "stale"}
	for k, v := range notSecretFields {
		allowed[k] = v
	}
	want := []string{
		"KubeletConfig config: an untyped or free-form field is not refused; add it to secretFields, or to notSecretFields with the reason",
		"kind NoSuchConfig is registered and the machinery does not load it, so it is not walked",
		"notSecretFields names v1alpha1 machine.noSuchField, which no document has",
	}
	if got := freeFormProblems(kinds, fields, allowed); !slices.Equal(got, want) {
		t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// machineryNamed walks a type and returns the YAML paths of its fields
// whose names hold a secret word (secretName) and that hold a structure or
// a number, never text: the fields machineryNames must list. A []byte is
// text.
func machineryNamed(typ reflect.Type) [][]string {
	var out [][]string
	var walk func(reflect.Type, []string, []reflect.Type)
	walk = func(typ reflect.Type, path []string, seen []reflect.Type) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array {
			typ = typ.Elem()
		}
		if typ.Kind() == reflect.Map {
			walk(typ.Elem(), append(slices.Clone(path), "*"), seen)
			return
		}
		if typ.Kind() != reflect.Struct || slices.Contains(seen, typ) {
			return
		}
		seen = append(seen, typ)
		for i := range typ.NumField() {
			f := typ.Field(i)
			if !f.IsExported() {
				continue
			}
			tag := strings.Split(f.Tag.Get("yaml"), ",")
			name := tag[0]
			if name == "-" {
				continue
			}
			if slices.Contains(tag[1:], "inline") {
				walk(f.Type, path, seen)
				continue
			}
			if name == "" {
				name = f.Name
			}
			p := append(slices.Clone(path), name)
			if secretName(name) {
				ft := f.Type
				for ft.Kind() == reflect.Pointer {
					ft = ft.Elem()
				}
				bytes := ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.Uint8
				for ft.Kind() == reflect.Slice || ft.Kind() == reflect.Array || ft.Kind() == reflect.Pointer {
					ft = ft.Elem()
				}
				switch {
				case bytes:
				case ft.Kind() == reflect.Struct,
					ft.Kind() >= reflect.Int && ft.Kind() <= reflect.Float64:
					out = append(out, p)
				}
			}
			walk(f.Type, p, seen)
		}
	}
	walk(typ, nil, nil)
	return out
}

// machineryNameProblems is the check of TestMachineryNamesAreTheMachinerys
// on given kinds and list; it returns what is wrong, sorted.
func machineryNameProblems(kinds []string, names map[string][][]string) []string {
	var out []string
	listed := map[string]bool{}
	for kind, paths := range names {
		for _, p := range paths {
			listed[kind+" "+strings.Join(p, ".")] = true
		}
	}
	found := map[string]bool{}
	for _, kind := range kinds {
		typ := documentType(kind)
		if typ == nil {
			continue // TestEveryFreeFormFieldIsRefused names it
		}
		for _, p := range machineryNamed(typ) {
			if refusedAt(secretFields, kind, p) {
				continue
			}
			key := kind + " " + strings.Join(p, ".")
			found[key] = true
			if !listed[key] {
				out = append(out, key+": a field of the machinery named like a secret holds a structure or a number and is not in machineryNames")
			}
		}
	}
	for key := range listed {
		if !found[key] {
			out = append(out, "machineryNames names "+key+", which is no structure or number of the machinery named like a secret")
		}
	}
	sort.Strings(out)
	return out
}

// TestMachineryNamesAreTheMachinerys: machineryNames lists exactly the
// fields of the pinned machinery that are named like a secret and hold a
// structure or a number (a field refused whole is left out). A new Talos
// that adds one turns it red, and so does an entry that matches none.
func TestMachineryNamesAreTheMachinerys(t *testing.T) {
	for _, p := range machineryNameProblems(registeredKinds(t), machineryNames) {
		t.Error(p)
	}
}

// TestTheMachineryNameWalkGoesRed: the check reports an entry taken away
// and an entry that matches no field.
func TestTheMachineryNameWalkGoesRed(t *testing.T) {
	names := map[string][][]string{}
	for k, v := range machineryNames {
		names[k] = v
	}
	delete(names, "BondConfig")
	names["v1alpha1"] = append(slices.Clone(names["v1alpha1"]), []string{"machine", "token"})
	want := []string{
		"BondConfig adUserPortKey: a field of the machinery named like a secret holds a structure or a number and is not in machineryNames",
		"machineryNames names v1alpha1 machine.token, which is no structure or number of the machinery named like a secret",
	}
	if got := machineryNameProblems(registeredKinds(t), names); !slices.Equal(got, want) {
		t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
