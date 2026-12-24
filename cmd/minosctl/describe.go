package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/describe"
)

const describeAbout = `minosctl describe works on a cluster description (minosd.io/v1alpha1,
kind Cluster) and the layer files it names. validate and render work on
this machine only: they talk to no hub and to no cluster, and send
nothing. plan reads the cluster and its description from the hub, and
sends it the files to check; the hub saves nothing of them. push sends the description's files to the hub, which
keeps them and makes their rendering the cluster's intent: what the
agent compares and an apply request applies.

  minosctl describe validate -f FILE [--values FILE]
        check the description and every layer: the hub's refusal of
        secrets, and Talos's validation for the contract's line
  minosctl describe render -f FILE --out DIR [--secrets FILE] [--base DIR]
        [--values FILE] [--patches DIR]
        write each machine's configuration to DIR/<machine>.yaml and their
        SHA-256 to DIR/sha256sums; with --patches also each machine's
        patches, in order, for talosctl to apply over the same base
  minosctl describe plan -f FILE --cluster-id ID [--values FILE]
        [--detailed-exitcode]
        print what a push would change against the description the hub
        keeps, by field, with the machines. Then compare spec.versions
        with what the hub reads of the cluster and with its last finished
        upgrade: same, an upgrade, or older; an older version is refused
        (exit 1) unless versions.allowDowngrade is true, so a stale file
        fails in CI before it is applied. Then the hub checks that every
        machine can take its settings; exit 1 when one cannot. With
        --detailed-exitcode it exits 2 when there is a change to make, as
        Terraform's plan
  minosctl describe push -f FILE --cluster-id ID [--force]
        [--allow-errors]
        save the description file and the layer files it names on the
        hub, as written: checked here first, then by the hub, which
        keeps nothing it refuses, nor what a machine cannot take unless
        --allow-errors is given. A push replaces the version this
        directory last pulled or pushed, named in
        .minosd-description.json; when the hub's changed since, it is
        refused (exit 1): pull again, or --force replaces it. The first
        push over an intent written apart is refused unless
        --replace-intent: from then on only pushes change the intent
  minosctl describe pull --cluster-id ID --out DIR [--force]
        write the hub's description to DIR, the files as they were
        pushed, and .minosd-description.json with each file's SHA-256.
        A file edited since the last pull, or a DIR with files and no
        record (hidden entries aside), is refused unless --force; a
        file the last pull wrote that is no longer named is removed,
        unless edited. With no description on the hub, write the
        export of the cluster's intent instead, to review and push
        with --replace-intent; the record then names the intent's
        version, and the push is refused when the intent is another
        version by then (pull again, or push --force replaces it).
        --force of pull replaces files here; --force of push, the
        hub's version
  minosctl describe convert --cluster-id ID --out DIR [--contract LINE]
        write the cluster's description over base: generated to a new
        directory: the cluster's agent reads the machines (config
        imports must be allowed there), and the settings that differ
        from Talos's defaults become the layers. It says what applying
        it would change, which machines were not read, and which run
        something else than was asked of them. Nothing is saved on the
        hub: review the files, then push them; the push replaces the
        version of the description read here and no later one
  minosctl describe delete --cluster-id ID --version N
        delete the description on the hub, the version N you read and
        no later one. Nothing in the cluster changes; the intent stays
        as last rendered and can be edited again

--secrets is the cluster's secrets bundle, as talosctl gen secrets writes
it (default: spec.secrets.bundle); the base is generated with it, for the
contract, the Kubernetes version and the endpoint (the Talos
version is checked, not rendered: the generated base names no
installer image). A bundle
kept under sops is given with: sops exec-file secrets.sops.yaml 'minosctl
describe render ... --secrets {}'. --base holds each machine's current
configuration as <machine>.yaml (talosctl get machineconfig -o
jsonpath='{.spec}'), for
the values the layers keep on the machine (!kept). --values is a YAML mapping of
variables, over the file's spec.values.

The configurations hold the cluster's keys: DIR and every file written
are made readable by you alone, and a file there that this render did not
write is named. --out, --base, --patches and the description's directory are different
directories.

Exit codes: 0 done; 1 refused or failed; 2 wrong usage.`

func runDescribe(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, describeAbout)
		return 2
	}
	switch args[0] {
	case "validate":
		return runDescribeValidate(ctx, args[1:], stdout, stderr)
	case "render":
		return runDescribeRender(ctx, args[1:], stdout, stderr)
	case "plan":
		return runDescribePlan(ctx, args[1:], stdout, stderr)
	case "pull":
		return runDescribePull(ctx, args[1:], stdout, stderr)
	case "convert":
		return runDescribeConvert(ctx, args[1:], stdout, stderr)
	case "push":
		return runDescribePush(ctx, args[1:], stdout, stderr)
	case "delete":
		return runDescribeDelete(ctx, args[1:], stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, describeAbout)
		return 0
	}
	fmt.Fprintf(stderr, "minosctl describe: unknown command %q\n\n%s\n", args[0], describeAbout)
	return 2
}

// describeLoad reads and checks a description: problems and Talos's
// warnings go to stderr. It returns nil when the description is refused.
func describeLoad(ctx context.Context, file, valuesFile string, stderr io.Writer) *describe.Description {
	values, err := readValues(valuesFile)
	if err != nil {
		fmt.Fprintf(stderr, "minosctl describe: --values: %v\n", err)
		return nil
	}
	d, err := describe.Load(file, values)
	if err != nil {
		fmt.Fprintf(stderr, "minosctl describe: %s is refused:\n%s\n", file, indent(err))
		return nil
	}
	problems, warnings, err := describe.Check(ctx, d)
	if err != nil {
		fmt.Fprintf(stderr, "minosctl describe: %v\n", err)
		return nil
	}
	for _, w := range warnings {
		fmt.Fprintf(stderr, "warning: %s\n", w)
	}
	if len(problems) > 0 {
		fmt.Fprintf(stderr, "minosctl describe: %s is refused:\n%s\n", file, indent(problems))
		return nil
	}
	return d
}

func runDescribeValidate(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("minosctl describe validate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("f", "", "the description file")
	values := fs.String("values", "", "a YAML mapping of variables")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || *file == "" {
		fmt.Fprintln(stderr, "usage: minosctl describe validate -f FILE [--values FILE]")
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	d := describeLoad(ctx, *file, *values, stderr)
	if d == nil {
		return 1
	}
	fmt.Fprintf(stdout, "%s: valid, %d machines, %d layers, contract %s\n", d.Name, len(d.Machines), len(d.Layers), d.Versions.Contract)
	return 0
}

func runDescribeRender(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("minosctl describe render", flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("f", "", "the description file")
	out := fs.String("out", "", "where each machine's configuration is written")
	secretsFile := fs.String("secrets", "", "the cluster's secrets bundle (default: spec.secrets.bundle)")
	baseDir := fs.String("base", "", "each machine's current configuration, for the values the layers keep on it")
	values := fs.String("values", "", "a YAML mapping of variables")
	patches := fs.String("patches", "", "also write each machine's patches here")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || *file == "" || *out == "" {
		fmt.Fprintln(stderr, "usage: minosctl describe render -f FILE --out DIR [--secrets FILE] [--base DIR] [--values FILE] [--patches DIR]")
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if same := sameDirs(*out, *baseDir, *patches, filepath.Dir(*file)); same != "" {
		fmt.Fprintf(stderr, "minosctl describe: %s: --out, --base, --patches and the description's directory are different directories\n", same)
		return 2
	}
	d := describeLoad(ctx, *file, *values, stderr)
	if d == nil {
		return 1
	}
	in := describe.Inputs{BaseDir: *baseDir}
	var data []byte
	var err error
	name := *secretsFile
	switch {
	case name != "":
		data, err = describe.ReadOnce(name)
	case d.SecretsBundle != "":
		name = d.SecretsBundle
		data, err = describe.ReadInside(d.Dir, d.SecretsBundle)
	default:
		fmt.Fprintln(stderr, "minosctl describe: the base needs the cluster's secrets bundle: --secrets FILE, or spec.secrets.bundle")
		return 1
	}
	if err == nil {
		in.Bundle, err = describe.ParseBundle(data, d.Versions.Contract)
	}
	if err != nil {
		fmt.Fprintf(stderr, "minosctl describe: the secrets bundle %s: %v\n", name, err)
		return 1
	}
	rs, err := describe.Render(d, in)
	if err != nil {
		var ps describe.Problems
		if errors.As(err, &ps) {
			fmt.Fprintf(stderr, "minosctl describe: nothing is written; the render failed:\n%s\n", indent(ps))
		} else {
			fmt.Fprintf(stderr, "minosctl describe: %v\n", err)
		}
		return 1
	}
	others, err := describe.WriteConfigs(*out, rs)
	if err != nil {
		fmt.Fprintf(stderr, "minosctl describe: %v\n", err)
		return 1
	}
	for _, o := range others {
		fmt.Fprintf(stderr, "minosctl describe: %s in %s is not a machine of this render\n", o, *out)
	}
	if *patches != "" {
		if err := describe.WriteSteps(*patches, rs); err != nil {
			fmt.Fprintf(stderr, "minosctl describe: %v\n", err)
			return 1
		}
	}
	for _, r := range rs {
		fmt.Fprintf(stdout, "%s  %s.yaml  %d patches\n", r.Digest, r.Machine, len(r.Steps))
	}
	return 0
}

// sameDirs names a directory given twice among the non-empty ones, or is
// empty. Two names are the same directory when their absolute forms are
// equal, after links are followed, or when both exist and are one file
// (another letter case on macOS).
func sameDirs(dirs ...string) string {
	type seenDir struct {
		path string
		info os.FileInfo
	}
	var seen []seenDir
	for _, d := range dirs {
		if d == "" {
			continue
		}
		abs, err := filepath.Abs(d)
		if err != nil {
			return d
		}
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			abs = real
		}
		info, _ := os.Stat(abs)
		for _, s := range seen {
			if s.path == abs || (info != nil && s.info != nil && os.SameFile(info, s.info)) {
				return d
			}
		}
		seen = append(seen, seenDir{abs, info})
	}
	return ""
}

// readValues reads a YAML mapping of variable names to values; none for
// an empty path.
func readValues(path string) (map[string]string, error) {
	if path == "" {
		return nil, nil
	}
	b, err := describe.ReadOnce(path)
	if err != nil {
		return nil, err
	}
	var out map[string]string
	if err := yaml.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%s is not a mapping of names to values: %w", path, err)
	}
	return out, nil
}

func indent(err error) string {
	var ps describe.Problems
	if !errors.As(err, &ps) {
		return "  " + err.Error()
	}
	s := ""
	for i, p := range ps {
		if i > 0 {
			s += "\n"
		}
		s += "  " + p.String()
	}
	return s
}
