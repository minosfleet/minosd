//go:build stand

package attach

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// e2eSettings reads the cluster's settings through the API: every machine
// read, values only of the kinds shown, at least one shown value and one
// counted only by its digest, no secret of the run in the answer, and the
// hub's files clean of them after.
func e2eSettings(t *testing.T, hub *e2eHub, clusterID string, machines int, within time.Duration) {
	t.Helper()
	shownKinds := map[client.SettingKind]bool{client.SettingKindBool: true, client.SettingKindNumber: true, client.SettingKindEnum: true, client.SettingKindDuration: true,
		client.SettingKindAddress: true, client.SettingKindPrefix: true, client.SettingKindLabel: true, client.SettingKindTaint: true}
	var got client.ClusterSettings
	for deadline := time.Now().Add(within); ; time.Sleep(5 * time.Second) {
		if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+clusterID+"/settings", nil, nil, &got); code != http.StatusOK {
			t.Fatalf("reading the settings: %d", code)
		}
		if got.Read == client.SettingsReadReported && int(got.Machines) == machines {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after %s the settings are %s for %d of %d machines", within, got.Read, got.Machines, machines)
		}
	}
	shown, _ := json.Marshal(got)
	clear, hidden := 0, 0
	for _, sec := range got.Sections {
		for _, s := range sec.Settings {
			for _, v := range s.Variants {
				switch {
				case v.Value != nil && !shownKinds[s.Kind]:
					t.Errorf("%s %s: a %s with a value shown", s.Document, s.Path, s.Kind)
				case v.Value != nil:
					clear++
				default:
					hidden++
				}
			}
		}
	}
	t.Logf("the settings: %d sections, %d values shown, %d counted by digest, not read on %d", len(got.Sections), clear, hidden, len(got.NotRead))
	if clear == 0 || hidden == 0 || len(got.NotRead) != 0 {
		t.Errorf("the settings show %d values and count %d by digest, %d machines not read: %s", clear, hidden, len(got.NotRead), shown)
	}
	for _, s := range hub.secrets {
		if s != "" && strings.Contains(string(shown), s) {
			t.Error("THE API'S ANSWER OF THE SETTINGS HOLDS A SECRET OF THE RUN")
		}
	}
	hub.scanFiles("after the settings were read")
}
