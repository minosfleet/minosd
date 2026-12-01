package attach

// The faults a stand run can be asked to plant (MINOSD_STAND_PLANT, see
// stand_test.go), and the forms a stand's configuration holds the feature in
// before attach. A planted run is red whatever made it fail; what tells a
// plant that was caught from a run that broke elsewhere is the check that
// failed. So each plant names the checks that must catch it, the stand test
// notes every failure of those checks, and a plant none of them caught fails
// the run once more, by name. None of this needs a cluster: it lives outside
// the "stand" tag, and its own tests run in "make check".

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The forms the configuration of a stand holds the feature in before attach.
// All but the first are the field, switched off in its several ways: these
// are the forms attach replaces and detach has to write back.
const (
	priorAbsent    = "absent"
	priorDisabled  = "disabled"
	priorEmpty     = "empty"      // kubernetesTalosAPIAccess: {}
	priorLists     = "lists"      // enabled: false, with lists of the owner's
	priorListsOnly = "lists-only" // lists of the owner's and no "enabled"
)

var priorList = []string{priorAbsent, priorDisabled, priorEmpty, priorLists, priorListsOnly}

const priorNames = `"absent", "disabled", "empty", "lists", "lists-only"`

func priorFeature(prior string) (Feature, bool) {
	off := false
	switch prior {
	case priorAbsent:
		return absent(), true
	case priorDisabled:
		return Feature{Form: FormField, Enabled: &off}, true
	case priorEmpty:
		return Feature{Form: FormField}, true
	case priorLists:
		return Feature{Form: FormField, Enabled: &off, Roles: []string{"os:reader"}, Namespaces: []string{"monitoring"}}, true
	case priorListsOnly:
		return Feature{Form: FormField, Roles: []string{"os:reader"}, Namespaces: []string{"monitoring"}}, true
	}
	return Feature{}, false
}

// forgedPrior is what the "config" plant makes the record of attach say the
// configuration held before attach: a form it did not hold, so that detach
// writes back something other than what was there. A configuration without
// the feature is said to have held the field switched off; every form of
// the field is said to have been absent. The lie never switches the feature
// on: detach would then leave it on.
func forgedPrior(prior Feature) Feature {
	if prior.Form == FormAbsent {
		f, _ := priorFeature(priorDisabled)
		return f
	}
	return absent()
}

// The plants.
const (
	plantLabel       = "1"            // a label on an object of the owner's while attached
	plantConfig      = "config"       // a record of attach that lies about the prior form
	plantHealth      = "health"       // a machine that does not exist, in the last talosctl health
	plantSameVersion = "same-version" // the upgrade after detach installs the version that runs
)

// The checks that catch plants.
const (
	checkCompare  = "the comparison with the snapshot before attach"
	checkMarks    = "the search for marks of minosd"
	checkForm     = "the form of the feature after detach"
	checkRefusal  = "detach's refusal of a record the owner's file does not confirm"
	checkHealth   = "the last talosctl health of the run"
	checkVersions = "the versions after the upgrade"
)

// plantCatchers names, for each plant, the checks that must catch it: any
// one of them is enough. A label of minosd's name on an object of the
// owner's is a difference from the snapshot and a mark; after an upgrade
// only the search for marks runs.
var plantCatchers = map[string][]string{
	plantLabel:       {checkCompare, checkMarks},
	plantConfig:      {checkRefusal, checkForm},
	plantHealth:      {checkHealth},
	plantSameVersion: {checkVersions},
}

// plantedNode is the machine the "health" plant adds to the nodes talosctl
// health is told of: 192.0.2.1 is reserved for documentation (RFC 5737) and
// is no machine of any stand.
const plantedNode = "192.0.2.1"

// plants are the faults of one run, and the check that caught each.
type plants struct {
	names  []string
	caught map[string]string
}

// parsePlants reads MINOSD_STAND_PLANT: none, or plants separated by
// commas. upgradeAfterDetach says whether the run upgrades after detach,
// the only run that "same-version" plants in. A plant this test does not
// know would make a run pass that was meant to fail, so it is refused.
func parsePlants(value string, upgradeAfterDetach bool) (*plants, error) {
	p := &plants{caught: map[string]string{}}
	if strings.TrimSpace(value) == "" {
		return p, nil
	}
	for _, name := range strings.Split(value, ",") {
		name = strings.TrimSpace(name)
		switch _, known := plantCatchers[name]; {
		case !known:
			return nil, fmt.Errorf("%q is not a plant of this test", name)
		case name == plantSameVersion && !upgradeAfterDetach:
			return nil, fmt.Errorf("%q plants only in the upgrade after detach", name)
		case p.has(name):
			return nil, fmt.Errorf("%q is named twice", name)
		}
		p.names = append(p.names, name)
	}
	return p, nil
}

func (p *plants) has(name string) bool { return slices.Contains(p.names, name) }

// failed notes that a check failed: it catches every plant it is meant for
// that no check caught before.
func (p *plants) failed(check string) {
	for _, name := range p.names {
		if _, done := p.caught[name]; !done && slices.Contains(plantCatchers[name], check) {
			p.caught[name] = check
		}
	}
}

// missed returns the plants that no check meant for them caught.
func (p *plants) missed() []string {
	var out []string
	for _, name := range p.names {
		if _, done := p.caught[name]; !done {
			out = append(out, name)
		}
	}
	return out
}

// fail reports a failure of a check and notes it for the plants.
func (p *plants) fail(t *testing.T, check, format string, args ...any) {
	t.Helper()
	t.Errorf(format, args...)
	p.failed(check)
}

// report, run when the test ends, says which check caught each plant, and
// fails the test for each plant that none of its checks caught.
func (p *plants) report(t *testing.T) {
	t.Helper()
	for _, name := range p.names {
		if check, done := p.caught[name]; done {
			t.Logf("PLANT %q CAUGHT by %s, as it must be", name, check)
		}
	}
	for _, name := range p.missed() {
		t.Errorf("PLANT %q NOT CAUGHT by %s: whatever else failed in this run, the check meant for it did not", name, strings.Join(plantCatchers[name], " or "))
	}
}

func TestForgedPrior(t *testing.T) {
	for _, name := range priorList {
		prior, ok := priorFeature(name)
		if !ok {
			t.Fatalf("%q is not a prior form", name)
		}
		forged := forgedPrior(prior)
		if forged.equal(prior) {
			t.Errorf("the forged record of %q says what was there: %s; the plant would plant nothing", name, forged)
		}
		if forged.on() {
			t.Errorf("the forged record of %q switches the feature on: %s", name, forged)
		}
	}
}

func TestParsePlants(t *testing.T) {
	for _, c := range []struct {
		value   string
		after   bool
		want    []string
		refused bool
	}{
		{value: "", want: nil},
		{value: " ", want: nil},
		{value: "1", want: []string{plantLabel}},
		{value: "config", want: []string{plantConfig}},
		{value: "health", want: []string{plantHealth}},
		{value: "same-version", after: true, want: []string{plantSameVersion}},
		{value: "same-version, health", after: true, want: []string{plantSameVersion, plantHealth}},
		{value: "same-version", refused: true},
		{value: "2", refused: true},
		{value: "config,", refused: true},
		{value: "health,health", refused: true},
		{value: "CONFIG", refused: true},
	} {
		p, err := parsePlants(c.value, c.after)
		if c.refused {
			if err == nil {
				t.Errorf("parsePlants(%q, %v) = %v, want a refusal", c.value, c.after, p.names)
			}
			continue
		}
		if err != nil || !slices.Equal(p.names, c.want) {
			t.Errorf("parsePlants(%q, %v) = %v, %v; want %v", c.value, c.after, p, err, c.want)
		}
	}
}

func TestPlantsCaught(t *testing.T) {
	p, err := parsePlants("1,same-version,health", true)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.missed(); !slices.Equal(got, []string{plantLabel, plantSameVersion, plantHealth}) {
		t.Fatalf("before any check failed, missed = %v", got)
	}
	// A check that is meant for no plant catches none.
	p.failed("talosctl upgrade")
	p.failed(checkForm)
	if got := p.missed(); len(got) != 3 {
		t.Errorf("checks meant for no plant here caught %v", p.caught)
	}
	p.failed(checkMarks)
	p.failed(checkVersions)
	if got := p.missed(); !slices.Equal(got, []string{plantHealth}) {
		t.Errorf("after the marks and the versions failed, missed = %v", got)
	}
	if p.caught[plantLabel] != checkMarks || p.caught[plantSameVersion] != checkVersions {
		t.Errorf("caught = %v", p.caught)
	}
	// The first check that caught a plant stays the one named.
	p.failed(checkCompare)
	if p.caught[plantLabel] != checkMarks {
		t.Errorf("caught = %v", p.caught)
	}
	none, _ := parsePlants("", false)
	none.failed(checkCompare)
	if len(none.missed()) != 0 || len(none.caught) != 0 {
		t.Errorf("a run without plants: missed %v, caught %v", none.missed(), none.caught)
	}
}
