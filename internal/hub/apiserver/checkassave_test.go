package apiserver

import (
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
)

// The check of a text foretells its save: a text the check refuses is one
// a save to an intent of the same form refuses, for the same reason, and
// one it reads is one the save takes.
func TestTheCheckOfATextRefusesWhatItsSaveRefuses(t *testing.T) {
	texts := map[string]string{
		"values":                      "machine:\n  sysctls:\n    a.b: \"1\"\n",
		"a header alone":              "apiVersion: v1alpha1\nkind: KernelModuleConfig\nname: br_netfilter\n",
		"a header beside a value":     "machine:\n  sysctls:\n    a.b: \"1\"\n---\napiVersion: v1alpha1\nkind: DHCPv4Config\nname: eth0\n",
		"a removal":                   "machine:\n  sysctls:\n    a.b: !remove\n",
		"a replaced list":             "machine:\n  certSANs: !replace\n    - a.b\n",
		"a value kept":                "machine:\n  registries:\n    config:\n      ghcr.io:\n        auth:\n          password: !kept\n",
		"a document removed":          "apiVersion: v1alpha1\nkind: DHCPv4Config\nname: eth0\n$patch: delete\n",
		"a label removed":             "machine:\n  nodeLabels:\n    a:\n      $patch: delete\n",
		"an empty list":               "machine:\n  certSANs: []\n",
		"a secret":                    "machine:\n  token: abc\n",
		"a secret replaced":           "machine:\n  token: !replace abc\n",
		"the identity":                "cluster:\n  controlPlane:\n    endpoint: https://a.b:6443\n",
		"the installer's image":       "machine:\n  install:\n    image: a.b/c:v1\n",
		"no YAML":                     "machine: [\n",
		"a field twice":               "machine:\n  certSANs: [a.b]\n  certSANs: [c.d]\n",
		"an anchor":                   "machine:\n  certSANs: &a [a.b]\n",
		"a tag neither form knows":    "machine:\n  certSANs: !mine [a.b]\n",
		"a value kept where none may": "machine:\n  certSANs: !kept\n",
	}
	reasons := func(ps []server.IntentRefusedPart) (out []server.IntentRefusalReason) {
		for _, p := range ps {
			out = append(out, p.Reason)
		}
		return out
	}
	for _, form := range []server.IntentForm{server.IntentFormPatches, server.IntentFormSettings, server.IntentFormWhole} {
		t.Run(string(form), func(t *testing.T) {
			h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
			took, refused := 0, 0
			for name, text := range texts {
				if form == server.IntentFormPatches {
					h.write(func(q store.Queries) error {
						return q.PutClusterIntent(h.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: settingsText, Version: 1, Digest: "d",
							Form: string(form), SavedByKind: "anonymous", Etag: "e2"})
					})
				} else {
					h.putSettings(settingsText, "1.14")
					if form == server.IntentFormWhole {
						h.write(func(q store.Queries) error {
							row, err := q.GetClusterIntent(h.ctx, "cl-1")
							if err != nil {
								return err
							}
							row.Form, row.Contract = string(form), ""
							return q.PutClusterIntent(h.ctx, row)
						})
					}
				}
				saved, err := h.s.ReplaceClusterIntent(h.ctx, server.ReplaceClusterIntentRequestObject{ClusterId: "cl-1",
					Params: server.ReplaceClusterIntentParams{IfMatch: `"e2"`}, Body: &server.ClusterIntentReplace{Patches: &text}})
				if err != nil {
					t.Fatal(err)
				}
				checked, err := h.s.ValidateIntentText(h.ctx, server.ValidateIntentTextRequestObject{ClusterId: "cl-1",
					Body: &server.IntentValidationRequest{Patches: text, Form: &form}})
				if err != nil {
					t.Fatal(err)
				}
				var why []server.IntentRefusalReason
				switch r := saved.(type) {
				case server.ReplaceClusterIntent200JSONResponse:
					took++
				case server.ReplaceClusterIntent422ApplicationProblemPlusJSONResponse:
					refused++
					why = reasons(*r.Refused)
				default:
					t.Fatalf("%s: the save: %T %+v", name, saved, saved)
				}
				switch r := checked.(type) {
				case server.ValidateIntentText200JSONResponse:
					if why != nil {
						t.Errorf("%s: read by the check, and the save refuses it: %v", name, why)
					}
				case server.ValidateIntentText422ApplicationProblemPlusJSONResponse:
					switch {
					case r.Refused == nil && form == server.IntentFormWhole && why == nil:
						// The whole form is not validated here, and it says so.
					case r.Refused == nil:
						t.Errorf("%s: %s", name, *r.Detail)
					case why == nil:
						t.Errorf("%s: refused by the check for %v, and the save takes it", name, reasons(*r.Refused))
					case len(reasons(*r.Refused)) != len(why) || reasons(*r.Refused)[0] != why[0]:
						t.Errorf("%s: refused by the check for %v, by the save for %v", name, reasons(*r.Refused), why)
					}
				default:
					t.Fatalf("%s: the check: %T", name, checked)
				}
			}
			// A whole configuration is more than these texts: the one that
			// is taken there keeps a value.
			if (took < 3 && form != server.IntentFormWhole) || took < 1 || refused < 5 {
				t.Errorf("%d saves taken, %d refused: the table says little of this form", took, refused)
			}
		})
	}
}
