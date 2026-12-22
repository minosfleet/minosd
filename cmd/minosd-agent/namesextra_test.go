package main

import (
	"os"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The agent names the paths only a machine holds only where config imports
// are allowed, and its comparison and its apply engine both take that from
// namesExtraOf.
func TestNamesExtraFollowsConfigImport(t *testing.T) {
	if !namesExtraOf(linkclient.ConfigImportAllowed) || namesExtraOf(linkclient.ConfigImportForbidden) || namesExtraOf("") {
		t.Error("namesExtraOf does not follow the config-import setting")
	}
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, use := range []string{"NamesExtra: namesExtraOf(o.configImport)", "newEngine(log, namesExtraOf(o.configImport), memory)"} {
		if strings.Count(src, use) != 1 {
			t.Errorf("main.go does not take %q from namesExtraOf once", use)
		}
	}
}
