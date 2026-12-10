package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// NativeRunner does what attach, detach and the switch of the mode ask of
// kubectl and talosctl without starting either: it talks to the Kubernetes
// API through client-go and to the Talos API through the Talos client
// library, with the owner's kubeconfig and talosconfig and the contexts the
// command names.
//
// The commands of this package stay its words: each call names the command
// kubectl or talosctl would run, and NativeRunner does what that command
// does. It knows exactly the commands this package gives and refuses any
// other, with nothing done: a new command must be taught here on purpose.
// The model of a cluster the tests of this package run against answers the
// same commands, and every command it is given is checked to be one that
// NativeRunner knows (nativeKnows, called on every command the model gets).
type NativeRunner struct {
	// Timeout bounds one command; five minutes when zero.
	Timeout time.Duration

	// openKube and openTalos make the clients; tests replace them.
	openKube  func(kubeconfig, context string) (kubeAPI, error)
	openTalos func(ctx context.Context, talosconfig, context string) (talosAPI, error)

	mu    sync.Mutex
	kubes map[[2]string]kubeAPI
	taloi map[[2]string]talosAPI
}

// Close closes the Talos connections the runner opened.
func (r *NativeRunner) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var first error
	for k, t := range r.taloi {
		if err := t.close(); err != nil && first == nil {
			first = err
		}
		delete(r.taloi, k)
	}
	return first
}

func (r *NativeRunner) timeout() time.Duration {
	if r.Timeout > 0 {
		return r.Timeout
	}
	return 5 * time.Minute
}

// errUnknownCommand is the refusal of a command NativeRunner does not know.
var errUnknownCommand = errors.New("this command is not one minosctl knows how to do itself; nothing was done")

// nativeError is a failed command of NativeRunner, in the form of a
// ToolError: what the command names (paths and names only), the error, and
// what the API answered, made fit to print. tool says which API.
func nativeError(tool string, args []string, err error, answer string) error {
	return &ToolError{Bin: tool, Args: args, Err: err, Stderr: answer, Native: true}
}

// Run implements Runner.
func (r *NativeRunner) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout())
	defer cancel()
	switch {
	case len(args) > 0 && args[0] == "--kubeconfig":
		k, err := parseKubectl(args)
		if err != nil {
			return nil, nativeError("kubectl", args, err, "")
		}
		api, err := r.kube(k.kubeconfig, k.context)
		if err != nil {
			return nil, nativeError("kubectl", args, err, "")
		}
		out, err := k.run(ctx, api, stdin)
		if err != nil {
			if ctx.Err() != nil {
				err = fmt.Errorf("no answer within %s", r.timeout())
			}
			return nil, kubeError(args, err)
		}
		return out, nil
	case len(args) > 0 && args[0] == "--talosconfig":
		t, err := parseTalosctl(args)
		if err != nil {
			return nil, nativeError("talosctl", args, err, "")
		}
		api, err := r.talos(ctx, t.talosconfig, t.context)
		if err != nil {
			return nil, nativeError("talosctl", args, err, "")
		}
		out, err := t.run(ctx, api)
		if err != nil {
			if ctx.Err() != nil {
				err = fmt.Errorf("no answer within %s", r.timeout())
			}
			return nil, nativeError("talosctl", args, err, "")
		}
		return out, nil
	case strings.Join(args, " ") == "version --client --short":
		v, err := talosLibraryVersion()
		if err != nil {
			return nil, nativeError("talosctl", args, err, "")
		}
		return []byte("Client:\n\tTag: " + v + "\n"), nil
	}
	return nil, nativeError(bin, args, errUnknownCommand, "")
}

// Pipe implements Runner: a join token Secret made from the token's file,
// applied server-side. Attach itself no longer pipes (it feeds the checked
// value, Feed); Pipe stays for the Runner interface and its tests. The file is read
// here; its content goes into the request and nowhere else, and no error
// carries anything the API answered.
func (r *NativeRunner) Pipe(ctx context.Context, bin string, from, to []string) error {
	ctx, cancel := context.WithTimeout(ctx, r.timeout())
	defer cancel()
	src, err := parseKubectl(from)
	if err != nil || src.verb != "create-secret" {
		return nativeError("kubectl", from, errUnknownCommand, "")
	}
	dst, err := parseKubectl(to)
	if err != nil || dst.verb != "apply" || dst.file != "-" || dst.kubeconfig != src.kubeconfig || dst.context != src.context {
		return nativeError("kubectl", to, errUnknownCommand, "")
	}
	api, err := r.kube(src.kubeconfig, src.context)
	if err != nil {
		return nativeError("kubectl", from, err, "")
	}
	secret, err := src.secretFromFile()
	if err != nil {
		return nativeError("kubectl", from, err, hiddenAnswer)
	}
	defer clear(secret)
	if err := dst.applyDocs(ctx, api, secret, true); err != nil {
		return nativeError("kubectl", to, errors.New("the API server refused the Secret or could not be asked"), hiddenAnswer)
	}
	return nil
}

// Feed implements Feeder: the manifest given (the join token Secret) is
// applied server-side as the command says. Nothing the API answers is kept
// or shown.
func (r *NativeRunner) Feed(ctx context.Context, bin string, args []string, secret []byte) error {
	ctx, cancel := context.WithTimeout(ctx, r.timeout())
	defer cancel()
	k, err := parseKubectl(args)
	if err != nil || k.verb != "apply" || k.file != "-" {
		return nativeError("kubectl", args, errUnknownCommand, "")
	}
	api, err := r.kube(k.kubeconfig, k.context)
	if err != nil {
		return nativeError("kubectl", args, err, "")
	}
	if err := k.applyDocs(ctx, api, secret, true); err != nil {
		return nativeError("kubectl", args, errors.New("the API server refused the Secret or could not be asked"), hiddenAnswer)
	}
	return nil
}

// hiddenAnswer stands for what the API answered to a request that carried a
// secret: an admission webhook's message can quote the object.
const hiddenAnswer = "(not shown: this request carries the join token)"

func (r *NativeRunner) kube(kubeconfig, context string) (kubeAPI, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := [2]string{kubeconfig, context}
	if k, ok := r.kubes[key]; ok {
		return k, nil
	}
	open := r.openKube
	if open == nil {
		open = openKube
	}
	k, err := open(kubeconfig, context)
	if err != nil {
		return nil, err
	}
	if r.kubes == nil {
		r.kubes = map[[2]string]kubeAPI{}
	}
	r.kubes[key] = k
	return k, nil
}

func (r *NativeRunner) talos(ctx context.Context, talosconfig, context string) (talosAPI, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := [2]string{talosconfig, context}
	if t, ok := r.taloi[key]; ok {
		return t, nil
	}
	open := r.openTalos
	if open == nil {
		open = openTalos
	}
	// The connection outlives this one command: it is not bound to its
	// time limit, only to the runner's Close.
	t, err := open(context2(ctx), talosconfig, context)
	if err != nil {
		return nil, err
	}
	if r.taloi == nil {
		r.taloi = map[[2]string]talosAPI{}
	}
	r.taloi[key] = t
	return t, nil
}

// context2 keeps the values of ctx and drops its deadline and cancellation.
func context2(ctx context.Context) context.Context { return context.WithoutCancel(ctx) }

// ---- kubectl's words ----

// kubectlCmd is one kubectl command of this package, parsed.
type kubectlCmd struct {
	kubeconfig, context string

	// verb is get, api-resources, create, apply, wait, label, patch,
	// delete, or create-secret (the first half of the join token's pipe).
	verb string

	resources []string // get: the kinds, as kubectl is told them
	name      string   // the object's name, when one is named
	namespace string
	all       bool   // --all-namespaces
	field     string // --field-selector
	selector  string // --selector
	ignore    bool   // --ignore-not-found
	output    string // -o

	file    string // -f: a path, or "-" for standard input
	manager string // --field-manager
	force   bool   // --force-conflicts

	foreground bool // delete --cascade=foreground

	condition string        // wait --for=condition=...
	waitFor   time.Duration // wait --timeout

	labels map[string]string // label k=v ...
	patch  []byte            // patch -p, with --type=merge

	fromFile string // create secret generic --from-file=token=PATH
}

// valueFlags are the flags of kubectl this package gives with a value in
// the next word.
var valueFlags = map[string]bool{"-o": true, "--namespace": true, "--field-selector": true, "--selector": true, "-f": true, "-p": true}

// parseKubectl reads one kubectl command in the form this package writes
// it, and refuses anything else.
func parseKubectl(args []string) (*kubectlCmd, error) {
	// The head is always the same four flags, then an optional cache.
	if len(args) < 7 || args[0] != "--kubeconfig" || args[2] != "--context" || args[4] != "--request-timeout" {
		return nil, errUnknownCommand
	}
	k := &kubectlCmd{kubeconfig: args[1], context: args[3]}
	if k.kubeconfig == "" || k.context == "" {
		return nil, errors.New("the kubeconfig and its context are both required: the cluster is always named, never taken from a default")
	}
	rest := args[6:]
	if rest[0] == "--cache-dir" {
		if len(rest) < 3 {
			return nil, errUnknownCommand
		}
		rest = rest[2:]
	}
	var words []string
	flags := map[string]string{}
	var order []string
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if !strings.HasPrefix(a, "-") {
			words = append(words, a)
			continue
		}
		name, value, has := strings.Cut(a, "=")
		if !has && valueFlags[name] {
			if i+1 >= len(rest) {
				return nil, errUnknownCommand
			}
			i++
			value, has = rest[i], true
		}
		if _, twice := flags[name]; twice {
			return nil, errUnknownCommand
		}
		if !has {
			value = "true"
		}
		flags[name] = value
		order = append(order, name)
	}
	if len(words) == 0 {
		return nil, errUnknownCommand
	}
	take := func(allowed ...string) error {
		for _, f := range order {
			ok := false
			for _, a := range allowed {
				ok = ok || f == a
			}
			if !ok {
				return errUnknownCommand
			}
		}
		return nil
	}
	k.namespace = flags["--namespace"]
	switch words[0] {
	case "get":
		if err := take("--namespace", "--all-namespaces", "--field-selector", "--selector", "--ignore-not-found", "-o"); err != nil {
			return nil, err
		}
		if len(words) < 2 || len(words) > 3 || flags["-o"] == "" {
			return nil, errUnknownCommand
		}
		k.verb = "get"
		k.resources = strings.Split(words[1], ",")
		if len(words) == 3 {
			k.name = words[2]
			if len(k.resources) != 1 {
				return nil, errUnknownCommand
			}
		}
		k.all = flags["--all-namespaces"] == "true"
		k.field, k.selector = flags["--field-selector"], flags["--selector"]
		k.ignore = flags["--ignore-not-found"] == "true"
		k.output = flags["-o"]
		if k.all && k.namespace != "" {
			return nil, errUnknownCommand
		}
		switch {
		case k.output == "json", k.output == "name", k.output == metaPath, k.output == oneMetaPath, k.output == secretShape:
		default:
			return nil, errUnknownCommand
		}
		if (k.output == oneMetaPath || k.output == secretShape) && k.name == "" {
			return nil, errUnknownCommand
		}
		if k.output == secretShape && (k.resources[0] != secretsResource || k.namespace == "") {
			return nil, errUnknownCommand
		}
		if k.output == metaPath && (k.resources[0] != secretsResource || len(k.resources) != 1 || k.name != "") {
			return nil, errUnknownCommand
		}
		// What a Secret holds is never asked for: of Secrets only names,
		// metadata and their shape.
		for _, res := range k.resources {
			if kind, _, _ := strings.Cut(res, "."); (kind == "secrets" || kind == "secret") && k.output == "json" {
				return nil, errUnknownCommand
			}
		}
		if k.field != "" && !strings.HasPrefix(k.field, "metadata.name=") {
			return nil, errUnknownCommand
		}
	case "api-resources":
		if err := take("--verbs", "--namespaced", "-o"); err != nil {
			return nil, err
		}
		if len(words) != 1 || flags["--verbs"] != "list" || flags["--namespaced"] != "true" || flags["-o"] != "name" {
			return nil, errUnknownCommand
		}
		k.verb = "api-resources"
	case "create":
		if len(words) == 4 && words[1] == "secret" && words[2] == "generic" {
			if err := take("--namespace", "--from-file", "--dry-run", "-o"); err != nil {
				return nil, err
			}
			path, ok := strings.CutPrefix(flags["--from-file"], "token=")
			if !ok || path == "" || flags["--dry-run"] != "client" || flags["-o"] != "yaml" || k.namespace == "" {
				return nil, errUnknownCommand
			}
			k.verb, k.name, k.fromFile = "create-secret", words[3], path
			break
		}
		if err := take("-f", "-o"); err != nil {
			return nil, err
		}
		if len(words) != 1 || flags["-f"] != "-" || flags["-o"] != "json" {
			return nil, errUnknownCommand
		}
		k.verb, k.file, k.output = "create", "-", "json"
	case "apply":
		if err := take("--server-side", "--field-manager", "--force-conflicts", "-f"); err != nil {
			return nil, err
		}
		if len(words) != 1 || flags["--server-side"] != "true" || flags["--field-manager"] == "" || flags["-f"] == "" {
			return nil, errUnknownCommand
		}
		k.verb, k.manager, k.file = "apply", flags["--field-manager"], flags["-f"]
		k.force = flags["--force-conflicts"] == "true"
	case "wait":
		if err := take("--for", "--timeout"); err != nil {
			return nil, err
		}
		cond, ok := strings.CutPrefix(flags["--for"], "condition=")
		d, err := time.ParseDuration(flags["--timeout"])
		if len(words) != 2 || !ok || cond == "" || err != nil || d <= 0 {
			return nil, errUnknownCommand
		}
		res, name, ok := strings.Cut(words[1], "/")
		if !ok || name == "" {
			return nil, errUnknownCommand
		}
		k.verb, k.resources, k.name, k.condition, k.waitFor = "wait", []string{res}, name, cond, d
	case "label":
		if err := take("--namespace", "--overwrite"); err != nil {
			return nil, err
		}
		if len(words) < 4 || flags["--overwrite"] != "true" {
			return nil, errUnknownCommand
		}
		k.verb, k.resources, k.name = "label", []string{words[1]}, words[2]
		k.labels = map[string]string{}
		for _, kv := range words[3:] {
			key, v, ok := strings.Cut(kv, "=")
			if !ok || key == "" {
				return nil, errUnknownCommand
			}
			k.labels[key] = v
		}
	case "patch":
		if err := take("--namespace", "--type", "-p"); err != nil {
			return nil, err
		}
		if len(words) != 3 || flags["--type"] != "merge" || !json.Valid([]byte(flags["-p"])) {
			return nil, errUnknownCommand
		}
		k.verb, k.resources, k.name, k.patch = "patch", []string{words[1]}, words[2], []byte(flags["-p"])
	case "delete":
		if err := take("--namespace", "--ignore-not-found", "--wait", "--cascade"); err != nil {
			return nil, err
		}
		if len(words) != 3 || flags["--ignore-not-found"] != "true" || flags["--wait"] != "false" {
			return nil, errUnknownCommand
		}
		switch flags["--cascade"] {
		case "":
		case "foreground":
			k.foreground = true
		default:
			return nil, errUnknownCommand
		}
		k.verb, k.resources, k.name = "delete", []string{words[1]}, words[2]
	default:
		return nil, errUnknownCommand
	}
	return k, nil
}

// ---- talosctl's words ----

// talosctlCmd is one talosctl command of this package, parsed.
type talosctlCmd struct {
	talosconfig, context string
	nodes                []string

	verb    string // get or patch
	kind    string // get: machineconfig, version, nodename, kubernetesaccessconfig
	patches []string
}

// parseTalosctl reads one talosctl command in the form this package writes
// it, and refuses anything else. The context of the talosconfig is required:
// none is taken from the file's own choice.
func parseTalosctl(args []string) (*talosctlCmd, error) {
	if len(args) < 2 || args[0] != "--talosconfig" || args[1] == "" {
		return nil, errUnknownCommand
	}
	t := &talosctlCmd{talosconfig: args[1]}
	rest := args[2:]
	if len(rest) >= 2 && rest[0] == "--context" {
		t.context, rest = rest[1], rest[2:]
	}
	if t.context == "" {
		return nil, errors.New("--talos-context is required: the context of the talosconfig is always named, never taken from the file's own choice")
	}
	if len(rest) < 2 || rest[0] != "--nodes" || rest[1] == "" {
		return nil, errors.New("no machine named: every Talos request names its machines")
	}
	t.nodes = strings.Split(rest[1], ",")
	for _, n := range t.nodes {
		if !addressRE.MatchString(n) {
			return nil, errUnknownCommand
		}
	}
	rest = rest[2:]
	switch {
	case len(rest) == 5 && rest[0] == "get" && rest[1] == "machineconfig" && rest[2] == "v1alpha1" && rest[3] == "-o" && rest[4] == "json":
		if len(t.nodes) != 1 {
			return nil, errUnknownCommand
		}
		t.verb, t.kind = "get", "machineconfig"
	case len(rest) == 4 && rest[0] == "get" && rest[2] == "-o" && rest[3] == "json":
		switch rest[1] {
		case "version", "nodename", "kubernetesaccessconfig":
		default:
			return nil, errUnknownCommand
		}
		t.verb, t.kind = "get", rest[1]
	case len(rest) >= 4 && rest[0] == "patch" && rest[1] == "machineconfig" && rest[len(rest)-1] == "--mode=no-reboot":
		if len(t.nodes) != 1 {
			return nil, errUnknownCommand
		}
		mid := rest[2 : len(rest)-1]
		if len(mid) == 0 || len(mid)%2 != 0 {
			return nil, errUnknownCommand
		}
		for i := 0; i < len(mid); i += 2 {
			p, ok := strings.CutPrefix(mid[i+1], "@")
			if mid[i] != "--patch" || !ok || p == "" {
				return nil, errUnknownCommand
			}
			t.patches = append(t.patches, p)
		}
		t.verb = "patch"
	default:
		return nil, errUnknownCommand
	}
	return t, nil
}

// joinJSON writes values one after another, as talosctl and kubectl's
// jsonpath print them.
func joinJSON(values []any) ([]byte, error) {
	var b bytes.Buffer
	for _, v := range values {
		j, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		b.Write(j)
		b.WriteByte('\n')
	}
	return b.Bytes(), nil
}
