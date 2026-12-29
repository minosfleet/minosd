package form

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
)

// The form is checked against what is here: a pod has its service account
// token mounted, a container Talos runs has none, and when it cannot be
// told the agent does not start.
func TestTheFormIsCheckedAgainstWhatIsHere(t *testing.T) {
	defer func() { lstat = os.Lstat }()
	mounted := func(string) (fs.FileInfo, error) { return nil, nil }
	absent := func(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist }
	unknown := func(string) (fs.FileInfo, error) { return nil, fs.ErrPermission }
	for _, c := range []struct {
		name  string
		lstat func(string) (fs.FileInfo, error)
		form  string
		ok    bool
	}{
		{"a pod", mounted, Pod, true},
		{"a pod without its token", absent, Pod, false},
		{"Talos's container", absent, Talos, true},
		{"Talos's form where a token is mounted", mounted, Talos, false},
		{"a pod, the token not to be told", unknown, Pod, false},
		{"Talos's form, the token not to be told", unknown, Talos, false},
		{"another form", absent, "vm", false},
	} {
		var asked []string
		lstat = func(p string) (fs.FileInfo, error) { asked = append(asked, p); return c.lstat(p) }
		err := Check(c.form)
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
		if len(asked) != 1 || asked[0] != "/var/run/secrets/kubernetes.io/serviceaccount/token" {
			t.Errorf("%s: asked %v", c.name, asked)
		}
		if err != nil && !strings.HasPrefix(err.Error(), "form: ") {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// The real call, where this test runs: no pod.
	lstat = os.Lstat
	if _, err := os.Lstat(ServiceAccountToken); errors.Is(err, fs.ErrNotExist) {
		if Check(Talos) != nil || Check(Pod) == nil {
			t.Error("outside a pod the real check does not say so")
		}
	}
}
