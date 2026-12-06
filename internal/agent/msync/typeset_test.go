package msync

import (
	"sort"
	"strings"
	"testing"

	"go/types"

	"golang.org/x/tools/go/packages"
)

// The Talos resources the sync and its checks read, as the generic
// functions of the COSI state are instantiated with them in this package
// and in the go-kubernetes packages it calls: the bootstrap manifests
// (which hold the kubelet bootstrap token), and for the pre-checks the
// control plane's static pods and the kubelet's spec (which hold the
// owner's arguments). The observe build reads none of them
// (internal/agent/observe, TestTheAgentReadsTheReviewedTalosTypes, and
// TestTheObserveBinaryLinksNoWriteCall for this package's absence).
var syncResources = map[string]string{
	"StateList[*k8s.Manifest]":   "the bootstrap manifests a control plane renders: applied, never sent",
	"StateGet[*k8s.StaticPod]":   "the pre-checks: the flags of the control plane's static pods",
	"StateGet[*k8s.KubeletSpec]": "the pre-checks: the kubelet's flags",
}

// syncCalls are the methods of the Talos client the sync calls: none but
// Close; it reads through the client's COSI state only.
var syncCalls = map[string]bool{"Close": true}

const (
	safePkg   = "github.com/cosi-project/runtime/pkg/safe"
	clientPkg = "github.com/siderolabs/talos/pkg/machinery/client"
	module    = "github.com/minosfleet/minosd"
	library   = "github.com/siderolabs/go-kubernetes"
)

func TestTheSyncReadsTheReviewedTalosTypes(t *testing.T) {
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports | packages.NeedDeps | packages.NeedSyntax, Dir: "."}
	roots, err := packages.Load(cfg, ".")
	if err != nil || len(roots) == 0 || packages.PrintErrors(roots) > 0 {
		t.Fatalf("load: %v", err)
	}
	resources, calls := map[string]bool{}, map[string]bool{}
	qualifier := func(p *types.Package) string { return p.Name() }
	walked := 0
	packages.Visit(roots, nil, func(p *packages.Package) {
		if !strings.HasPrefix(p.PkgPath, module+"/internal/agent/msync") && !strings.HasPrefix(p.PkgPath, library) {
			return
		}
		walked++
		for id, inst := range p.TypesInfo.Instances {
			fn, ok := p.TypesInfo.Uses[id].(*types.Func)
			if !ok || fn.Pkg() == nil || fn.Pkg().Path() != safePkg {
				continue
			}
			var args []string
			for i := range inst.TypeArgs.Len() {
				args = append(args, types.TypeString(inst.TypeArgs.At(i), qualifier))
			}
			resources[fn.Name()+"["+strings.Join(args, ",")+"]"] = true
		}
		for _, obj := range p.TypesInfo.Uses {
			fn, ok := obj.(*types.Func)
			if !ok || fn.Pkg() == nil || fn.Pkg().Path() != clientPkg || fn.Signature().Recv() == nil {
				continue
			}
			calls[fn.Name()] = true
		}
	})
	if walked < 3 {
		t.Fatalf("only %d packages walked: the check is not looking", walked)
	}
	var bad []string
	for r := range resources {
		if syncResources[r] == "" {
			bad = append(bad, r+" is not a resource the sync reads")
		}
	}
	for r := range syncResources {
		if !resources[r] {
			bad = append(bad, r+" is on the list and not read: the check is not looking")
		}
	}
	for c := range calls {
		if !syncCalls[c] {
			bad = append(bad, c+" is a call of the Talos client the sync does not make")
		}
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Error(b)
	}
}
