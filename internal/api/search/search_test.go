package search

import "testing"

func TestMatch(t *testing.T) {
	texts := []string{"minosd-stand13", "env=prod", "Rechenzentrum Köln", "ΣΟΦΊΑ", "K8s"}
	for _, c := range []struct {
		q    string
		want bool
	}{
		{"13", true},
		{"STAND", true},
		{"stand 13", true},
		{"stand   13 ", true},
		{"ENV=PROD", true},
		{"köln", true},
		{"KÖLN", true},
		{"σοφία", true},
		{"σοφίας", false},
		{"k8s", true}, // the Kelvin sign folds to k
		{"K8S", true},
		{"stand zz", false},
		{"13\nprod", true}, // a line break separates words too
		{"d-stand13env", false},
		{"13env", false}, // a word never spans two texts
		{"", true},
		{"   ", true},
	} {
		q := c.q
		if got := Parse(&q).Match(texts...); got != c.want {
			t.Errorf("q %q: %v, want %v", c.q, got, c.want)
		}
	}
	if !Parse(nil).Match() || !Parse(nil).Empty() {
		t.Error("no q matches everything")
	}
	if q := "x"; Parse(&q).Match() {
		t.Error("a word is found in no text at all")
	}
}

func TestFoldAgreesWithEqualFold(t *testing.T) {
	for _, pair := range [][2]string{{"K", "K"}, {"k", "K"}, {"ς", "Σ"}, {"σ", "ς"}, {"Å", "Å"}, {"ÿ", "Ÿ"}, {"ǅ", "ǆ"}} {
		if Fold(pair[0]) != Fold(pair[1]) {
			t.Errorf("Fold(%q) = %q, Fold(%q) = %q", pair[0], Fold(pair[0]), pair[1], Fold(pair[1]))
		}
	}
	if Fold("ß") == Fold("ss") {
		t.Error("ß folds to ss: a folding that changes the length, which the package says it does not make")
	}
}
