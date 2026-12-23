package compare

import (
	"go/types"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// The no-write test of the comparison: its code reaches a machine only
// through observe.TalosReader, whose methods the no-write test of observe
// holds to reads, and calls only these. Every package it imports was read
// and reaches nothing outside this process; the link client gives it
// types only, never a call.
var compareImports = map[string]string{
	"bytes":              "bytes in memory",
	"context":            "deadlines",
	"errors":             "errors",
	"fmt":                "formats text in memory",
	"log/slog":           "the agent's log, which gets fixed reasons and addresses",
	"reflect":            "compares decoded values and reads types and struct tags; never a Value (below)",
	"slices":             "slices",
	"cmp":                "cmp",
	"strings":            "text",
	"sync":               "a lock over what the log last said, in memory",
	"encoding/hex":       "a digest written in hex",
	"time":               "durations",
	"go.yaml.in/yaml/v3": "YAML in memory",
	"io":                 "io.EOF, the end of a YAML stream read in memory",

	"github.com/siderolabs/talos/pkg/machinery/config":                  "the configuration as typed documents, in memory",
	"github.com/siderolabs/talos/pkg/machinery/config/config":           "the document interfaces",
	"github.com/siderolabs/talos/pkg/machinery/config/configloader":     "decodes a configuration from bytes",
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher":    "applies a patch to a configuration in memory",
	"github.com/siderolabs/talos/pkg/machinery/config/container":        "a configuration of documents, in memory",
	"github.com/siderolabs/talos/pkg/machinery/config/encoder":          "encodes a document to bytes in memory",
	"github.com/siderolabs/talos/pkg/machinery/config/machine":          "the machine's type, which a role layer selects by",
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets": "the type of the cluster's secrets bundle, held in memory for a base",
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1":   "the type of an empty machine configuration",
	"github.com/siderolabs/talos/pkg/machinery/config/validation":       "the options of a validation in memory",

	"github.com/minosfleet/minosd/internal/agent/allowlist":      "the form of a Talos version, a value of a map",
	"github.com/minosfleet/minosd/internal/agent/observe":        "TalosReader, its reads only (below), a key's digest in memory, and constants",
	"github.com/minosfleet/minosd/internal/intent":               "the intent's paths, the table of kinds and the fixed messages: in memory",
	"github.com/minosfleet/minosd/internal/intent/wholeimport":   "renders and compares texts of the whole form: in memory",
	"github.com/minosfleet/minosd/internal/intent/settingsmerge": "merges settings texts in memory, as the hub holds them",
	"github.com/minosfleet/minosd/internal/link/linkclient":      "the types of a report, and the size the hub's link counts of one (below)",
	"github.com/minosfleet/minosd/internal/machinekeys":          "matches a layer's keys against machines' keys, in memory",
	"github.com/minosfleet/minosd/internal/talosbase":            "Talos's generated base and a configuration's difference from it, in memory (Talos's generator, patcher and loader)",
}

// compareCalls are the functions of the module's other packages that the
// comparison calls.
var compareCalls = map[string]string{
	"(github.com/minosfleet/minosd/internal/agent/observe.TalosReader).Version":       "read",
	"(github.com/minosfleet/minosd/internal/agent/observe.TalosReader).MachineConfig": "read",
	"(github.com/minosfleet/minosd/internal/agent/observe.LabelReader).NodeLabels":    "read: the node labels a label layer selects by",
	"(github.com/minosfleet/minosd/internal/agent/observe.TalosReader).Close":         "ends a pass",
	"github.com/minosfleet/minosd/internal/link/linkclient.ConfigImportMachineSize":   "counts a machine of an import read in memory",
	"(github.com/minosfleet/minosd/internal/agent/observe.KeyReader).MachineKeys":     "read: the keys a match layer names its machine by",
	"github.com/minosfleet/minosd/internal/machinekeys.Match":                         "matches keys in memory",
	"(*github.com/minosfleet/minosd/internal/agent/observe.Key).Digest":               "an HMAC of a read in memory, under the cluster's key",
	"github.com/minosfleet/minosd/internal/intent.Digest":                             "a hash",
	"github.com/minosfleet/minosd/internal/intent.PartLeaves":                         "reads the text",
	"github.com/minosfleet/minosd/internal/intent.Line":                               "reads a version tag",
	"github.com/minosfleet/minosd/internal/intent.KnownTo":                            "the table of kinds",
	"github.com/minosfleet/minosd/internal/intent.MsgUnknownKind":                     "a fixed message",
	"github.com/minosfleet/minosd/internal/intent.MsgInvalidAt":                       "a fixed message",
	"github.com/minosfleet/minosd/internal/intent.RenderNames":                        "names a path",
	"github.com/minosfleet/minosd/internal/intent.ReadRendered":                       "redacts a rendered configuration in memory",
	"github.com/minosfleet/minosd/internal/intent.ReadWhole":                          "redacts a configuration's text for a config import",
	"github.com/minosfleet/minosd/internal/intent.CheckWholeDetailedWith":             "checks a text of the whole form",
	"github.com/minosfleet/minosd/internal/intent.CheckWholeLayerDetailedWith":        "checks a layer of the whole form",
	"github.com/minosfleet/minosd/internal/intent.TalosRedaction":                     "the machinery's own redaction, for the checks",
	"github.com/minosfleet/minosd/internal/intent/wholeimport.Render":                 "renders texts in memory",
	"github.com/minosfleet/minosd/internal/intent.SettingsOwned":                      "the fields settings never carry, a table",
	"github.com/minosfleet/minosd/internal/talosbase.Compile":                         "reads a settings text in memory",
	"github.com/minosfleet/minosd/internal/talosbase.Render":                          "patches a configuration in memory",
	"github.com/minosfleet/minosd/internal/talosbase.RenderInTurn":                    "patches a configuration in memory",
	"github.com/minosfleet/minosd/internal/talosbase.Equal":                           "compares two configurations in memory",
	"github.com/minosfleet/minosd/internal/talosbase.Diffs":                           "compares two configurations in memory",
	"github.com/minosfleet/minosd/internal/intent.CheckSettings":                      "checks a settings text in memory",
	"github.com/minosfleet/minosd/internal/talosbase.Load":                            "decodes a configuration in memory",
	"github.com/minosfleet/minosd/internal/talosbase.BundleOf":                        "reads the secrets bundle out of a configuration in memory",
	"github.com/minosfleet/minosd/internal/talosbase.Contracts":                       "the contracts a base is made for, a table",
	"github.com/minosfleet/minosd/internal/talosbase.ContractName":                    "a contract's name, text",
	"github.com/minosfleet/minosd/internal/talosbase.ContractNamed":                   "the contract of a name, a table",
	"github.com/minosfleet/minosd/internal/talosbase.InferContract":                   "generates bases and measures differences in memory",
	"github.com/minosfleet/minosd/internal/talosbase.Keep":                            "a configuration with what stays on the machine marked, in memory",
	"github.com/minosfleet/minosd/internal/talosbase.InputsIn":                        "reads a configuration's identity in memory",
	"github.com/minosfleet/minosd/internal/intent.WithoutIdentityNulls":               "takes nulls out of a text in memory",
	"github.com/minosfleet/minosd/internal/talosbase.Base":                            "generates a configuration in memory",
	"github.com/minosfleet/minosd/internal/talosbase.Strip":                           "takes fields away in memory",
	"github.com/minosfleet/minosd/internal/talosbase.Own":                             "takes the fields upgrades own from the machine's configuration, in memory",
	"github.com/minosfleet/minosd/internal/talosbase.Difference":                      "computes a difference in memory",
	"github.com/minosfleet/minosd/internal/talosbase.MarshalKeepingText":              "writes YAML in memory",
	"github.com/minosfleet/minosd/internal/talosbase.Text":                            "writes settings as text in memory",
	"github.com/minosfleet/minosd/internal/intent/wholeimport.CompareHeld":            "compares two texts in memory",
	"github.com/minosfleet/minosd/internal/intent/settingsmerge.Merge":                "merges settings texts in memory",
	"github.com/minosfleet/minosd/internal/intent/settingsmerge.ValueAt":              "reads a YAML mapping in memory",
	"github.com/minosfleet/minosd/internal/intent/settingsmerge.ListKey":              "names a path, text",
	"github.com/minosfleet/minosd/internal/intent/settingsmerge.SourceOf":             "the part that set a path, in memory",
	"github.com/minosfleet/minosd/internal/intent/settingsmerge.DocID":                "a document's id, in memory",
	"(github.com/minosfleet/minosd/internal/intent/settingsmerge.Leaf).Node":          "a merged value, in memory",
	"(github.com/minosfleet/minosd/internal/intent/settingsmerge.Leaf).Made":          "says a merged value is a map a removal emptied",
	"github.com/minosfleet/minosd/internal/intent/settingsmerge.ExtraAt":              "the part that takes a path away, in memory",
}

// reflectReads are what the comparison may use of package reflect: an
// equality of decoded values, and reads of a type and of its fields' tags
// (which of them Talos's merge replaces). No reflect.Value is ever made, so
// nothing can be set through it.
var reflectReads = []string{
	"reflect.DeepEqual",
	"reflect.TypeFor",
	"reflect.TypeOf",
	"reflect.PointerTo",
	"(reflect.Type).Implements",
	"(reflect.Type).Kind",
	"(reflect.Type).Elem",
	"(reflect.Type).NumField",
	"(reflect.Type).Field",
	"(reflect.StructTag).Get",
	"(reflect.StructField).IsExported",
}

func TestTheComparisonWritesNothing(t *testing.T) {
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes |
		packages.NeedTypesInfo | packages.NeedImports, Dir: ".", Tests: false}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil || len(pkgs) != 1 {
		t.Fatalf("load: %v", err)
	}
	p := pkgs[0]
	if len(p.Errors) > 0 || p.TypesInfo == nil {
		t.Fatalf("the package does not type-check: %v", p.Errors)
	}
	for path := range p.Imports {
		if _, ok := compareImports[path]; !ok {
			t.Errorf("the comparison imports %s, which is not on the list of what it may import", path)
		}
	}
	const module = "github.com/minosfleet/minosd/"
	var seen []string
	for id, obj := range p.TypesInfo.Uses {
		fn, ok := obj.(*types.Func)
		if !ok || fn.Pkg() == nil || fn.Pkg() == p.Types {
			continue
		}
		name := fn.Origin().FullName()
		if strings.HasPrefix(fn.Pkg().Path(), module) {
			if _, ok := compareCalls[name]; !ok {
				t.Errorf("%s: the comparison calls %s, which is not on its list", p.Fset.Position(id.Pos()), name)
			}
			seen = append(seen, name)
			continue
		}
		if fn.Pkg().Path() == "reflect" && !slices.Contains(reflectReads, name) {
			t.Errorf("%s: the comparison uses %s; only %v are used", p.Fset.Position(id.Pos()), name, reflectReads)
		}
	}
	for name := range compareCalls {
		if !slices.Contains(seen, name) {
			t.Errorf("%s is on the list and not called: the list is out of date", name)
		}
	}
}
