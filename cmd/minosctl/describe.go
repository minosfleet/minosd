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

const describeAbout = `The file commands of minosctl config work on a cluster's configuration
files: cluster.yaml (minosd.io/v1alpha1, kind Cluster) and the files of
patches it names. validate and render run on this machine only: they talk to
no hub and no cluster. plan reads the cluster from minosd and sends it the
files to check; nothing is saved. push saves the files in minosd, and they
become the cluster's configuration: what the agent compares, and what is
applied when a person applies it.

  minosctl config validate -f FILE [--values FILE]
        check cluster.yaml and every patch: no secrets, and Talos's own
        validation for the contract's version
  minosctl config render -f FILE --out DIR [--secrets FILE] [--base DIR]
        [--values FILE] [--patches DIR]
        write each machine's configuration to DIR/<machine>.yaml and their
        SHA-256 to DIR/sha256sums; with --patches also each machine's
        patches, in order, for talosctl to apply over the same base
  minosctl config plan -f FILE --cluster-id ID [--values FILE]
        [--detailed-exitcode]
        show what a push would change, by field, with the machines. Then
        compare spec.versions with what the cluster runs and with its last
        finished upgrade: same, an upgrade, or older; an older version is
        refused (exit 1) unless versions.allowDowngrade is true, so a stale
        file fails in CI before it is applied. Then check that every
        machine can take its settings; exit 1 when one cannot. With
        --detailed-exitcode it exits 2 when there is a change to make, as
        Terraform's plan
  minosctl config push -f FILE --cluster-id ID [--force]
        [--allow-errors]
        save cluster.yaml and the files it names in minosd, as written:
        checked here first, then by minosd, which keeps nothing it refuses,
        nor what a machine cannot take unless --allow-errors is given. A
        push replaces the version this directory last pulled or pushed,
        named in .minosd-description.json; when the one in minosd changed
        since, it is refused (exit 1): pull again, or --force replaces it.
        The first push over a configuration not made from files is refused
        unless --replace-config: from then on only pushes change it
  minosctl config pull --cluster-id ID --out DIR [--force]
        write the files from minosd to DIR, as they were pushed, and
        .minosd-description.json with each file's SHA-256. A file edited
        since the last pull, or a DIR with files and no record (hidden
        entries aside), is refused unless --force; a file the last pull
        wrote that is no longer named is removed, unless edited. For a
        cluster with no files in minosd, write an export of its
        configuration instead, to review and push with --replace-config;
        the record then names the configuration's version, and the push is
        refused when it is another by then (pull again, or push --force
        replaces it). --force of pull replaces files here; --force of push,
        the version in minosd
  minosctl config convert --cluster-id ID --out DIR [--contract LINE]
        write new files with base: generated to a new directory: the
        cluster's agent reads the machines (config imports must be allowed
        there), and the values that differ from Talos's defaults become
        patches. It says what applying them would change, which machines
        were not read, and which run something else than they should.
        Nothing is saved in minosd: review the files, then push them; the
        push replaces the version read here and no later one
  minosctl config delete --cluster-id ID --version N
        delete the files in minosd, the version N you read and no later
        one. Nothing in the cluster changes; its configuration stays as it
        was and can be edited in the console again

--secrets is the cluster's secrets bundle, as talosctl gen secrets writes
it (default: spec.secrets.bundle); the base is generated with it, for the
contract, the Kubernetes version and the endpoint (the Talos version is
checked, not rendered: the generated base names no installer image). A
bundle kept under sops is given with: sops exec-file secrets.sops.yaml
'minosctl config render ... --secrets {}'. --base holds each machine's
current configuration as <machine>.yaml (talosctl get machineconfig -o
jsonpath='{.spec}'), for the values the patches keep on the machine (!kept).
--values is a YAML mapping of variables, over the file's spec.values.

The files render writes hold the cluster's keys: DIR and every file in it
are made readable by you alone, and a file there that this render did not
write is named. --out, --base, --patches and the directory of cluster.yaml
are different directories.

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
		fmt.Fprintf(stderr, "minosctl config: --values: %v\n", err)
		return nil
	}
	d, err := describe.Load(file, values)
	if err != nil {
		fmt.Fprintf(stderr, "minosctl config: %s is refused:\n%s\n", file, indent(err))
		return nil
	}
	problems, warnings, err := describe.Check(ctx, d)
	if err != nil {
		fmt.Fprintf(stderr, "minosctl config: %v\n", err)
		return nil
	}
	for _, w := range warnings {
		fmt.Fprintf(stderr, "warning: %s\n", w)
	}
	if len(problems) > 0 {
		fmt.Fprintf(stderr, "minosctl config: %s is refused:\n%s\n", file, indent(problems))
		return nil
	}
	return d
}

func runDescribeValidate(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("minosctl config validate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("f", "", "the cluster.yaml file")
	values := fs.String("values", "", "a YAML mapping of variables")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || *file == "" {
		fmt.Fprintln(stderr, "usage: minosctl config validate -f FILE [--values FILE]")
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	d := describeLoad(ctx, *file, *values, stderr)
	if d == nil {
		return 1
	}
	fmt.Fprintf(stdout, "%s: valid, %d machines, %d patches, contract %s\n", d.Name, len(d.Machines), len(d.Layers), d.Versions.Contract)
	return 0
}

func runDescribeRender(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("minosctl config render", flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("f", "", "the cluster.yaml file")
	out := fs.String("out", "", "where each machine's configuration is written")
	secretsFile := fs.String("secrets", "", "the cluster's secrets bundle (default: spec.secrets.bundle)")
	baseDir := fs.String("base", "", "each machine's current configuration, for the values the patches keep on it (!kept)")
	values := fs.String("values", "", "a YAML mapping of variables")
	patches := fs.String("patches", "", "also write each machine's patches here")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || *file == "" || *out == "" {
		fmt.Fprintln(stderr, "usage: minosctl config render -f FILE --out DIR [--secrets FILE] [--base DIR] [--values FILE] [--patches DIR]")
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if same := sameDirs(*out, *baseDir, *patches, filepath.Dir(*file)); same != "" {
		fmt.Fprintf(stderr, "minosctl config: %s: --out, --base, --patches and the directory of cluster.yaml are different directories\n", same)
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
		fmt.Fprintln(stderr, "minosctl config: the base needs the cluster's secrets bundle: --secrets FILE, or spec.secrets.bundle")
		return 1
	}
	if err == nil {
		in.Bundle, err = describe.ParseBundle(data, d.Versions.Contract)
	}
	if err != nil {
		fmt.Fprintf(stderr, "minosctl config: the secrets bundle %s: %v\n", name, err)
		return 1
	}
	rs, err := describe.Render(d, in)
	if err != nil {
		var ps describe.Problems
		if errors.As(err, &ps) {
			fmt.Fprintf(stderr, "minosctl config: nothing is written; the render failed:\n%s\n", indent(ps))
		} else {
			fmt.Fprintf(stderr, "minosctl config: %v\n", err)
		}
		return 1
	}
	others, err := describe.WriteConfigs(*out, rs)
	if err != nil {
		fmt.Fprintf(stderr, "minosctl config: %v\n", err)
		return 1
	}
	for _, o := range others {
		fmt.Fprintf(stderr, "minosctl config: %s in %s is not a machine of this render\n", o, *out)
	}
	if *patches != "" {
		if err := describe.WriteSteps(*patches, rs); err != nil {
			fmt.Fprintf(stderr, "minosctl config: %v\n", err)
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
