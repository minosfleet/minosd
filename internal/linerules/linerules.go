// Package linerules holds a configuration of an older Talos line to that
// line's rules where the linked Talos library has newer ones. The hub's
// intent check and minosctl's render use it; the agent does not validate.
package linerules

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// The Talos machinery minosd links validates by the rules of its own line,
// and has no way to be asked for an older line's rules. A configuration of
// an older line is held to that line's rules by leaving out what only the
// newer rules say of it: the findings below.
//
// The list is the reading of every error and warning text the
// configuration packages of the machinery (config/... and kubelet/) add or
// change from v1.14.7 to v1.15.0. Each was put in one of four groups:
//
//   - on a document kind only 1.15 knows: such a kind is refused for the
//     older lines before Talos is asked;
//   - on a field only 1.15 knows: such a field is refused the same way;
//   - a rule both lines keep, in new words: the finding stays;
//   - a new rule on a kind and field the older line knows: listed here, with
//     a text v1.14.7 accepts and v1.15.0 refuses in the test of this file.
//
// One new rule is kept on purpose: an ExternalVolumeConfig of the name of a
// UserVolumeConfig or an ExistingVolumeConfig. Each of them is mounted at
// /var/mnt/<name>, and the 1.14 documentation of both kinds says that their
// names must not conflict; 1.15 refuses it as it loads the documents.
//
// Opening a line after 1.15 is a new reading of the same kind.

// newerMajor and newerMinor are the first line whose rules the findings
// below are: 1.15.
const newerMajor, newerMinor = 1, 15

// newerErrors are the errors of the rules 1.15 brings on what the older
// lines know. Each matches the whole message after the document's prefix.
var newerErrors = compile(
	`authorizer name is invalid: .*`,
	`authorizer kubeconfig is required for Webhook authorizer type`,
	`authorizer webhook connectionInfo type KubeConfigFile is not supported, as kube-apiserver can't access host files: use kubeconfig instead`,
	`neighbor\[[0-9]+\]: holdTime must be whole seconds between 3 and 65535 seconds`,
	`dependsOn\.containers lists ".*" more than once`,
	`container ".*": mounts\[[0-9]+\]: volume ".*" is configured read-only, so it must be mounted with the ro option`,
	`container ".*": mounts\[[0-9]+\]: no UserVolumeConfig, ExistingVolumeConfig, ExternalVolumeConfig or InlineDataVolumeConfig declares volume ".*"`,
	`ExtensionServiceConfig/[^:]*: name ".*" is invalid`,
	`extension mount path ".*" is duplicated for extension ".*"`,
	`extension mount path ".*" is under ".*" for extension ".*"`,
	`extension mount path ".*" is invalid for extension ".*"`,
	`kubelet enforces the ".*" reservation on the Talos-managed cgroup ".*" through "enforceNodeAllocatable" ".*": use ".*" or a cgroup outside the Talos-managed workload roots`,
)

// newerWarnings are the warnings of the same reading.
var newerWarnings = compile(
	`(route [0-9]+ )?destination .* has host bits set, the route is installed to .*`,
	`primaryReselect has no effect unless primary is specified`,
	`\.machine\.seccompProfiles is deprecated; use SeccompProfileConfig documents instead`,
	`container ".*": dependsOn is deprecated, use lifecycle\.dependsOn instead`,
	`.* both configure the .* route to .* with metric [0-9]+ in table .*, only one of them is going to be installed`,
)

// etcPath is the error 1.15 gives of an /etc file's path. Both lines give
// it of a path that is not local or starts with a dot; only 1.15 of a path
// that is not in its clean form ("a//b", "a/").
var etcPath = regexp.MustCompile(`(?:^|: )user etc file "(.*)" must be a local path$`)

func compile(forms ...string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(forms))
	for _, f := range forms {
		out = append(out, regexp.MustCompile(`(?:^|: )`+f+`$`))
	}
	return out
}

var lineText = regexp.MustCompile(`^([0-9]{1,4})\.([0-9]{1,4})$`)

// older says whether a line ("1.14") is older than 1.15; a text that is not
// of that form is not.
func older(line string) bool {
	m := lineText.FindStringSubmatch(line)
	if m == nil {
		return false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return major < newerMajor || major == newerMajor && minor < newerMinor
}

// OfANewerRule says whether a finding of the linked Talos library on a
// configuration of a line ("1.14") is one only a newer line's rules give:
// one that Talos of that line does not say. A line that is not of the form
// "1.14" keeps every finding.
func OfANewerRule(line, msg string, warning bool) bool {
	if !older(line) {
		return false
	}
	rules := newerErrors
	if warning {
		rules = newerWarnings
	}
	for _, r := range rules {
		if r.MatchString(msg) {
			return true
		}
	}
	if !warning {
		if m := etcPath.FindStringSubmatch(msg); m != nil {
			p := m[1]
			return filepath.IsLocal(p) && !strings.HasPrefix(p, ".") && p != filepath.Clean(p)
		}
	}
	return false
}
