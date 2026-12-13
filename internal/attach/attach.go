// Package attach writes what an owner needs to attach a cluster to a hub, and
// removes it again.
//
// Attach adds a fixed set of things to a cluster: one change of the Talos
// configuration of the control plane machines, and a namespace with the
// agent in it. The set is the inventory in inventory.go, published as
// docs/attach.md. Nothing outside it is created, and detach removes nothing
// outside it.
//
// Before attach changes a machine it records, in the cluster, what the
// Talos feature was on that machine; detach puts exactly that back
// (feature.go, record.go).
//
// The package reaches a cluster only with the kubeconfig and talosconfig
// the owner names, through a Runner that does what a kubectl or talosctl
// command says: NativeRunner does it through the Kubernetes and Talos APIs,
// with no program started. It keeps no credential of a cluster: it passes
// paths. The join token file is opened only by an attach that changes the
// cluster or plans to: CheckTokenFile refuses a mistaken file before the
// cluster is read (also in a dry run), and the value applied is read and
// checked in one open of its own, then handed to the runner's Feed. To
// learn the form of the feature it reads the machine configuration, takes
// the feature out of it and keeps nothing else.
package attach

import (
	"fmt"
	"regexp"
	"strconv"
	"time"
)

// Names of everything attach creates. They are fixed: detach finds its
// objects by these names and by the label below, and by nothing else.
const (
	Namespace           = "minosd-system"
	AgentName           = "minosd-agent"
	TalosServiceAccount = "minosd-agent-talos-secrets"
	HubConfigMap        = "minosd-agent-hub"
	JoinTokenSecret     = "minosd-agent-join-token"
	LinkSecret          = "minosd-agent-link"
	DigestKeySecret     = "minosd-agent-digest-key"
	// DigestKeyRole is the Role, and its RoleBinding, that lets the agent
	// read and fill the digest key Secret and nothing else.
	DigestKeyRole = "minosd-agent-digest-key"
	// ManageRBAC is the name of the manage mode's rights: the Role and
	// RoleBinding in the agent's namespace (Events, and get and patch of
	// the agent's own Deployment), and the objects of ClusterWide. Only
	// manage.yaml holds them; "minosctl manage on" applies that file.
	ManageRBAC = "minosd-agent-manage"
	// RecordConfigMap holds what the Talos feature was before attach.
	RecordConfigMap = "minosd-attach-record"

	// TalosRole is the one Talos role the agent is given. Only os:admin can
	// read the machine configuration.
	TalosRole = "os:admin"

	// Every object attach creates carries these two labels.
	LabelPartOf    = "app.kubernetes.io/part-of"
	PartOf         = "minosd"
	LabelManagedBy = "app.kubernetes.io/managed-by"
	// LabelPodSecurity is the third label attach puts on its namespace.
	LabelPodSecurity = "pod-security.kubernetes.io/enforce"
	ManagedBy        = "minosctl"

	// FieldManager is the name under which the objects are applied.
	FieldManager = "minosctl"
)

// AgentReportPeriod is how often the agent attach starts sends what it
// read of the cluster: agent.yaml leaves the agent's own default, which a
// test holds to this figure.
const AgentReportPeriod = 60 * time.Second

// Line is a Talos minor line. The form of the configuration change differs
// between lines.
type Line string

const (
	// Line113 switches the feature on with the field
	// machine.features.kubernetesTalosAPIAccess.
	Line113 Line = "1.13"
	// Line114 switches it on with a KubeTalosAPIAccessConfig document.
	Line114 Line = "1.14"
)

// Lines are the supported Talos lines, oldest first.
var Lines = []Line{Line113, Line114}

// ParseLine returns the supported line named by s.
func ParseLine(s string) (Line, error) {
	for _, l := range Lines {
		if string(l) == s {
			return l, nil
		}
	}
	return "", fmt.Errorf("Talos line %q is not supported; supported: 1.13, 1.14", s)
}

// minPatch is the lowest patch release of a line on which the feature is
// safe. Below 1.13.10 a certificate without roles could grant itself
// os:admin (advisory GHSA-rjwj-368c-f82r); every 1.14 release has the fix.
var minPatch = map[Line]int{Line113: 10, Line114: 0}

var talosVersionRE = regexp.MustCompile(`^v([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})$`)

// LineOf returns the line of a Talos version as a node reports it
// ("v1.14.5"). It refuses a version it cannot read, a pre-release, a line
// that is not supported and a patch release below the safe one.
func LineOf(version string) (Line, error) {
	m := talosVersionRE.FindStringSubmatch(version)
	if m == nil {
		return "", fmt.Errorf("Talos version %q is not a release version of the form v1.14.5", version)
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	patch, _ := strconv.Atoi(m[3])
	line, err := ParseLine(fmt.Sprintf("%d.%d", major, minor))
	if err != nil {
		return "", fmt.Errorf("Talos %s: %w", version, err)
	}
	if patch < minPatch[line] {
		return "", fmt.Errorf("Talos %s is below %s.%d: before that release the feature attach relies on lets a certificate without roles become os:admin (GHSA-rjwj-368c-f82r); upgrade the node first", version, line, minPatch[line])
	}
	return line, nil
}

// lineForDetach returns the supported line of a version, or nothing when
// the version is not a release of a supported line. Unlike LineOf it
// accepts a patch release below the safe one: taking the feature away from
// such a machine is the safe direction.
func lineForDetach(version string) Line {
	m := talosVersionRE.FindStringSubmatch(version)
	if m == nil {
		return ""
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	line, err := ParseLine(fmt.Sprintf("%d.%d", major, minor))
	if err != nil {
		return ""
	}
	return line
}

var anyTalosVersionRE = regexp.MustCompile(`^v([0-9]{1,4})\.([0-9]{1,4})\.[0-9]{1,4}([0-9A-Za-z.+-]{0,64})$`)

// minorOf returns the minor line of any Talos version, "1.15" for
// "v1.15.0-beta.0", supported or not, and nothing for what is not a
// version. Detach works on every line: it uses this to tell whether the
// talosctl at hand is of the machine's line.
func minorOf(version string) string {
	m := anyTalosVersionRE.FindStringSubmatch(version)
	if m == nil {
		return ""
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return fmt.Sprintf("%d.%d", major, minor)
}

// minorAtLeast reports whether the minor line a ("1.14") is b or newer.
// Either empty is never.
func minorAtLeast(a, b string) bool {
	var am, an, bm, bn int
	if _, err := fmt.Sscanf(a, "%d.%d", &am, &an); err != nil {
		return false
	}
	if _, err := fmt.Sscanf(b, "%d.%d", &bm, &bn); err != nil {
		return false
	}
	return am > bm || (am == bm && an >= bn)
}
