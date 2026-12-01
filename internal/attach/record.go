package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The record: what "Talos API access from Kubernetes" was on every control
// plane machine before attach, and what attach did to it. Attach writes it
// into the cluster before it changes a machine, as the ConfigMap
// minosd-system/minosd-attach-record; detach puts every machine back to
// what the record says and then removes the record. It holds the feature
// and nothing else of a configuration: no key, no certificate, no token.
// It never leaves the cluster and the owner's machine.

// FileRecord is the file attach --apply writes next to the material: the
// ConfigMap with the record, as it was applied.
const FileRecord = "attach-record.yaml"

const (
	recordKey     = "record.json"
	recordVersion = 1
	// More control plane machines than this is not a cluster attach knows.
	maxRecordMachines = 64
	maxRecordBytes    = 256 << 10
)

// What attach did to the configuration of a machine.
const (
	WroteNothing  = "nothing"
	WroteField    = "field"
	WroteDocument = "document"
)

// MachineRecord is the record of one control plane machine.
type MachineRecord struct {
	// Name is the machine's name as a node: what detach finds it by.
	Name string `json:"name"`
	// Address and Talos are what they were at attach, for the reader.
	Address string `json:"address"`
	Talos   string `json:"talos"`
	// Prior is the feature as the configuration held it before attach.
	Prior Feature `json:"prior"`
	// Wrote is the form attach wrote, or "nothing" when the feature was on
	// already and let the agent in.
	Wrote string `json:"wrote"`
}

// Record is the record of one cluster.
type Record struct {
	Version  int             `json:"version"`
	Machines []MachineRecord `json:"machines"`
}

// machine returns the record of the machine with a node name.
func (r *Record) machine(name string) *MachineRecord {
	if r == nil {
		return nil
	}
	for i := range r.Machines {
		if r.Machines[i].Name == name {
			return &r.Machines[i]
		}
	}
	return nil
}

var (
	nodeNameRE    = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
	errRecordForm = errors.New("the record of attach in the cluster is not in a form this version can use")
)

// check refuses a record that this version cannot rely on.
func (r *Record) check() error {
	if r.Version != recordVersion || len(r.Machines) == 0 || len(r.Machines) > maxRecordMachines {
		return errRecordForm
	}
	seen := map[string]bool{}
	for _, m := range r.Machines {
		if !nodeNameRE.MatchString(m.Name) || seen[m.Name] || !addressRE.MatchString(m.Address) || minorOf(m.Talos) == "" {
			return errRecordForm
		}
		seen[m.Name] = true
		if m.Prior.check() != nil {
			return errRecordForm
		}
		switch m.Wrote {
		case WroteNothing:
			// Attach writes nothing only where the feature was on and let
			// the agent in. A record that says anything else was not
			// written by attach.
			if !m.Prior.allowsUs() {
				return errRecordForm
			}
		case WroteField, WroteDocument:
			// Attach writes only where the feature was off.
			if m.Prior.on() {
				return errRecordForm
			}
		default:
			return errRecordForm
		}
	}
	return nil
}

// marshal writes the record down, the same bytes for the same record.
func (r *Record) marshal() ([]byte, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	c := *r
	c.Machines = append([]MachineRecord(nil), r.Machines...)
	sort.Slice(c.Machines, func(i, j int) bool { return c.Machines[i].Name < c.Machines[j].Name })
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return nil, errRecordForm
	}
	return append(b, '\n'), nil
}

// parseRecord reads a record. Anything it does not know makes the whole
// record unusable: half a record is not relied on.
func parseRecord(b []byte) (*Record, error) {
	if len(b) > maxRecordBytes {
		return nil, errRecordForm
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var r Record
	if err := dec.Decode(&r); err != nil || dec.More() {
		return nil, errRecordForm
	}
	if err := r.check(); err != nil {
		return nil, err
	}
	return &r, nil
}

// manifest returns the ConfigMap that carries the record.
func (r *Record) manifest() ([]byte, error) {
	body, err := r.marshal()
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString("# Written by minosctl attach --apply, before it changed a machine: what\n")
	b.WriteString("# \"Talos API access from Kubernetes\" was on every control plane machine\n")
	b.WriteString("# before attach. minosctl detach puts each machine back to this and then\n")
	b.WriteString("# removes this object. It holds no key, certificate or token.\n")
	b.WriteString("apiVersion: v1\nkind: ConfigMap\nmetadata:\n")
	fmt.Fprintf(&b, "  name: %s\n  namespace: %s\n  labels:\n", RecordConfigMap, Namespace)
	fmt.Fprintf(&b, "    app.kubernetes.io/name: %s\n    %s: %s\n    %s: %s\n", AgentName, LabelPartOf, PartOf, LabelManagedBy, ManagedBy)
	fmt.Fprintf(&b, "data:\n  %s: |\n", recordKey)
	for _, line := range strings.SplitAfter(string(body), "\n") {
		if line != "" {
			b.WriteString("    " + line)
		}
	}
	return []byte(b.String()), nil
}

// recordState is what was found of the record in a cluster.
type recordState struct {
	// Exists says that the ConfigMap is there.
	Exists bool
	// Record is the record, when it is there and usable.
	Record *Record
	// Problem says why a record that is there cannot be used.
	Problem string
}

// readRecord reads the record from the cluster. A record that is there and
// cannot be used is not an error: detach then treats the cluster as one
// without a record, and says so.
func (a *Access) readRecord(ctx context.Context) (*recordState, error) {
	out, err := a.kubectl(ctx, nil, "get", "configmaps.v1.", RecordConfigMap, "--namespace", Namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, err
	}
	st := &recordState{}
	if len(bytes.TrimSpace(out)) == 0 {
		return st, nil
	}
	var cm struct {
		Kind     string            `json:"kind"`
		Metadata objectMeta        `json:"metadata"`
		Data     map[string]string `json:"data"`
	}
	if err := decodeOne(out, &cm); err != nil || cm.Kind != "ConfigMap" || cm.Metadata.Name != RecordConfigMap || cm.Metadata.Namespace != Namespace {
		return nil, errors.New("what kubectl printed about the record of attach cannot be read")
	}
	st.Exists = true
	r, err := parseRecord([]byte(cm.Data[recordKey]))
	if err != nil {
		st.Problem = err.Error()
		return st, nil
	}
	st.Record = r
	return st, nil
}

// The owner's own copy of the record.
//
// The record in the cluster is an object of the cluster: whoever may update
// ConfigMaps in the agent's namespace can make it say anything attach could
// have written. "attach --apply" also writes it as a file on the owner's
// machine, which nothing in the cluster can edit. Detach changes the
// configuration of a machine, and takes "attach wrote nothing here" for an
// answer, only where that file says of the machine what the record in the
// cluster says.

// errRecordFile is all that is said of a record file that cannot be used.
// Nothing of its content is repeated: a wrong file given by mistake may
// hold anything.
var errRecordFile = errors.New("it is not the " + FileRecord + " that \"minosctl attach --apply\" wrote, or this version cannot use it")

// LoadRecordFile reads the owner's own copy of the record: the file
// attach-record.yaml that "attach --apply" wrote next to the material. An
// error names the path and never anything the file holds.
func LoadRecordFile(path string) (*Record, error) {
	fail := func(why error) (*Record, error) {
		return nil, fmt.Errorf("the record file %s cannot be used: %w", path, why)
	}
	// Looked at before it is opened: opening a named pipe would wait for a
	// writer for good. A symbolic link to a regular file is a regular file
	// here.
	if fi, err := os.Stat(path); err != nil {
		return fail(errors.New("it cannot be opened"))
	} else if !fi.Mode().IsRegular() {
		return fail(errors.New("it is not a regular file"))
	}
	fd, err := os.Open(path)
	if err != nil {
		return fail(errors.New("it cannot be opened"))
	}
	defer fd.Close()
	if fi, err := fd.Stat(); err != nil || !fi.Mode().IsRegular() {
		return fail(errors.New("it is not a regular file"))
	}
	// The manifest around the record is a few hundred bytes.
	b, err := io.ReadAll(io.LimitReader(fd, 2*maxRecordBytes+1))
	if err != nil {
		return fail(errors.New("it cannot be read"))
	}
	if len(b) > 2*maxRecordBytes {
		return fail(errRecordFile)
	}
	var cm struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string `yaml:"kind"`
		Metadata   struct {
			Name      string            `yaml:"name"`
			Namespace string            `yaml:"namespace"`
			Labels    map[string]string `yaml:"labels"`
		} `yaml:"metadata"`
		Data map[string]string `yaml:"data"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&cm); err != nil {
		return fail(errRecordFile)
	}
	var more yaml.Node
	if err := dec.Decode(&more); err != io.EOF {
		return fail(errRecordFile)
	}
	body, ok := cm.Data[recordKey]
	if cm.APIVersion != "v1" || cm.Kind != "ConfigMap" || cm.Metadata.Name != RecordConfigMap || cm.Metadata.Namespace != Namespace || !ok || len(cm.Data) != 1 {
		return fail(errRecordFile)
	}
	r, err := parseRecord([]byte(body))
	if err != nil {
		return fail(errRecordFile)
	}
	return r, nil
}

// LoadRecordFiles reads every record file the owner gave and puts them
// together, machine by machine: each run of "attach --apply" writes a file
// of the machines it decided about itself, so one cluster may have several.
// Two files that say different things of one machine are refused: nothing
// here can tell which of them is right. The error names the two paths and
// the machine, and nothing else the files hold.
func LoadRecordFiles(paths []string) (*Record, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	all := &Record{Version: recordVersion}
	from := map[string]string{}
	for _, path := range paths {
		r, err := LoadRecordFile(path)
		if err != nil {
			return nil, err
		}
		if err := all.add(r, from, path); err != nil {
			return nil, err
		}
	}
	return all, nil
}

// add puts the machines of another record file into r. from says which
// file each machine of r came from.
func (r *Record) add(other *Record, from map[string]string, path string) error {
	for _, m := range other.Machines {
		have := r.machine(m.Name)
		if have == nil {
			r.Machines = append(r.Machines, m)
			from[m.Name] = path
			continue
		}
		if have.Wrote != m.Wrote || !have.Prior.equal(m.Prior) {
			return fmt.Errorf("the record files %s and %s say different things of the machine %q, and detach cannot tell which of them is right. Look at both, and give the one that is right about that machine", from[m.Name], path, m.Name)
		}
	}
	return nil
}

// ownersWord reports whether the owner's own copy of the record says of a
// machine what the record in the cluster says of it: what the feature was
// before attach, and what attach wrote. The address and the Talos version
// are for the reader and are not compared. When it does not, the second
// result says why, for the reader.
func ownersWord(own *Record, rec *MachineRecord) (bool, string) {
	if own == nil {
		return false, "no record file was given"
	}
	mine := own.machine(rec.Name)
	if mine == nil {
		return false, "no record file given with --record-file names this machine"
	}
	if mine.Wrote != rec.Wrote || !mine.Prior.equal(rec.Prior) {
		return false, fmt.Sprintf("the record file given with --record-file says something else of this machine than the record in the cluster (the file: before attach %s, attach wrote %q; the cluster: before attach %s, attach wrote %q)",
			mine.Prior, mine.Wrote, rec.Prior, rec.Wrote)
	}
	return true, ""
}

// needsOwnersWord is said of a machine that detach leaves because the
// record in the cluster stands alone.
const needsOwnersWord = "The record in the cluster can be edited by whoever may update ConfigMaps in the namespace " + Namespace +
	", so detach acts on it for a machine only where your own copy says the same: the file " + FileRecord +
	" that \"minosctl attach --apply\" wrote into its --out directory, given with --record-file (every such file, if attach ran more than once)"

// withoutOwnersWord is the way out named for such a machine.
const withoutOwnersWord = "Nothing was done to this machine, and the record stays. Run detach again with --record-file naming that file. If the file is lost, look at the machine yourself, take the change back by hand if it is attach's, and run detach again"
