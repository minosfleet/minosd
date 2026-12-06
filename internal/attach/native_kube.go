package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
)

// kres is one kind of object as the API serves it.
type kres struct {
	gvr        schema.GroupVersionResource
	kind       string
	namespaced bool
}

// kubeAPI is what NativeRunner asks of the Kubernetes API. Tests give a
// model of it; openKube gives the real one.
type kubeAPI interface {
	// resolve turns kubectl's name of a kind (plural, plural.group, or
	// plural.version.group) into the kind the API serves, as kubectl does.
	resolve(arg string) (kres, error)
	// forKind is the kind of an object of a manifest.
	forKind(apiVersion, kind string) (kres, error)
	get(ctx context.Context, r kres, ns, name string) (map[string]any, error)
	list(ctx context.Context, r kres, ns string, opts metav1.ListOptions) ([]map[string]any, error)
	// metaGet and metaList read only the metadata of objects: what a Secret
	// holds is not asked for.
	metaGet(ctx context.Context, r kres, ns, name string) (map[string]any, error)
	metaList(ctx context.Context, r kres, ns string) ([]map[string]any, error)
	// secretShape is the number of keys of a Secret and whether it is
	// marked immutable. Nothing else of it is kept.
	secretShape(ctx context.Context, ns, name string) (keys int, immutable bool, err error)
	create(ctx context.Context, r kres, ns string, obj map[string]any) (map[string]any, error)
	apply(ctx context.Context, r kres, ns, name string, body []byte, manager string, force bool) error
	mergePatch(ctx context.Context, r kres, ns, name string, patch []byte, manager string) error
	delete(ctx context.Context, r kres, ns, name string, foreground bool) error
	// listable names the kinds of a namespace that can be listed, as
	// "kubectl api-resources --verbs=list --namespaced=true -o name" does.
	listable(ctx context.Context) ([]string, error)
}

// errNoType is the refusal of a kind the cluster does not serve, in the words
// of kubectl, which this package reads.
type errNoType struct{ arg string }

func (e errNoType) Error() string {
	return fmt.Sprintf("the server doesn't have a resource type %q", e.arg)
}

// kubeError makes the error of a kubectl command of NativeRunner: the
// answer of the API server, made fit to print, as kubectl's own message
// would have carried it.
func kubeError(args []string, err error) error {
	var nt errNoType
	if errors.As(err, &nt) {
		return nativeError("kubectl", args, errors.New("refused"), "error: "+nt.Error())
	}
	var st apierrors.APIStatus
	if errors.As(err, &st) {
		return nativeError("kubectl", args, errors.New("the API server refused it"), "Error from server: "+st.Status().Message)
	}
	return nativeError("kubectl", args, err, "")
}

// run does what the command says. stdin is what kubectl would read from its
// standard input.
func (k *kubectlCmd) run(ctx context.Context, api kubeAPI, stdin []byte) ([]byte, error) {
	switch k.verb {
	case "get":
		return k.get(ctx, api)
	case "api-resources":
		names, err := api.listable(ctx)
		if err != nil {
			return nil, err
		}
		return []byte(strings.Join(names, "\n") + "\n"), nil
	case "create":
		var obj map[string]any
		if err := json.Unmarshal(stdin, &obj); err != nil {
			return nil, errors.New("the object to create cannot be read")
		}
		apiVersion, _ := obj["apiVersion"].(string)
		kind, _ := obj["kind"].(string)
		// The one object this package creates: a question to the
		// authorizer, which the API server answers and does not store.
		if apiVersion != "authorization.k8s.io/v1" || kind != "SubjectAccessReview" {
			return nil, errUnknownCommand
		}
		r, err := api.forKind(apiVersion, kind)
		if err != nil {
			return nil, err
		}
		out, err := api.create(ctx, r, "", obj)
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	case "apply":
		data := stdin
		if k.file != "-" {
			b, err := os.ReadFile(k.file)
			if err != nil {
				return nil, fmt.Errorf("%s cannot be read", k.file)
			}
			data = b
		}
		return nil, k.applyDocs(ctx, api, data, false)
	case "wait":
		r, err := api.resolve(k.resources[0])
		if err != nil {
			return nil, err
		}
		end := time.Now().Add(k.waitFor)
		for {
			obj, err := api.get(ctx, r, "", k.name)
			if err != nil {
				return nil, err
			}
			if hasCondition(obj, k.condition) {
				return nil, nil
			}
			if time.Now().After(end) {
				return nil, fmt.Errorf("timed out waiting for the condition %s on %s", k.condition, k.name)
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Second):
			}
		}
	case "label":
		r, err := k.namespaced(api)
		if err != nil {
			return nil, err
		}
		patch, _ := json.Marshal(map[string]any{"metadata": map[string]any{"labels": k.labels}})
		return nil, api.mergePatch(ctx, r, k.namespace, k.name, patch, FieldManager)
	case "patch":
		r, err := k.namespaced(api)
		if err != nil {
			return nil, err
		}
		return nil, api.mergePatch(ctx, r, k.namespace, k.name, k.patch, FieldManager)
	case "delete":
		r, err := k.namespaced(api)
		if err != nil {
			return nil, err
		}
		err = api.delete(ctx, r, k.namespace, k.name, k.foreground)
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return nil, errUnknownCommand
}

// namespaced resolves the kind of a command that names one object, and
// refuses an object of a namespaced kind without its namespace: none is
// taken from a default.
func (k *kubectlCmd) namespaced(api kubeAPI) (kres, error) {
	r, err := api.resolve(k.resources[0])
	if err != nil {
		return kres{}, err
	}
	if r.namespaced && k.namespace == "" {
		return kres{}, errors.New("an object of a namespaced kind is named without its namespace: none is taken from a default")
	}
	if !r.namespaced && k.namespace != "" {
		return kres{}, errUnknownCommand
	}
	return r, nil
}

// hasCondition reports whether an object's status holds the condition with
// the status True.
func hasCondition(obj map[string]any, cond string) bool {
	status, _ := obj["status"].(map[string]any)
	conds, _ := status["conditions"].([]any)
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if t, _ := m["type"].(string); t == cond {
			s, _ := m["status"].(string)
			return s == "True"
		}
	}
	return false
}

// get answers a get in the form asked for.
func (k *kubectlCmd) get(ctx context.Context, api kubeAPI) ([]byte, error) {
	var rs []kres
	for _, arg := range k.resources {
		r, err := api.resolve(arg)
		if err != nil {
			return nil, err
		}
		rs = append(rs, r)
	}
	ns := k.namespace
	if k.all {
		ns = ""
	}
	if k.name != "" {
		r := rs[0]
		if r.namespaced && ns == "" {
			return nil, errUnknownCommand
		}
		var obj map[string]any
		var err error
		switch k.output {
		case oneMetaPath:
			obj, err = api.metaGet(ctx, r, ns, k.name)
		case secretShape:
			keys, immutable, serr := api.secretShape(ctx, ns, k.name)
			if serr == nil {
				shape := strings.Repeat("x", keys)
				if immutable {
					shape += "i"
				}
				return []byte(shape), nil
			}
			err = serr
		default:
			obj, err = api.get(ctx, r, ns, k.name)
		}
		if apierrors.IsNotFound(err) && k.ignore {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		switch k.output {
		case "json":
			setKind(obj, r)
			stripManaged(obj)
			return json.MarshalIndent(obj, "", "    ")
		case "name":
			return []byte(nameOf(r, k.name) + "\n"), nil
		case oneMetaPath:
			return json.Marshal(obj)
		}
		return nil, errUnknownCommand
	}

	if k.output == metaPath {
		metas, err := api.metaList(ctx, rs[0], ns)
		if err != nil {
			return nil, err
		}
		var vs []any
		for _, m := range metas {
			vs = append(vs, m)
		}
		return joinJSON(vs)
	}
	opts := metav1.ListOptions{FieldSelector: k.field, LabelSelector: k.selector}
	items := []any{}
	var names []string
	for _, r := range rs {
		if r.namespaced && ns == "" && !k.all {
			return nil, errUnknownCommand
		}
		got, err := api.list(ctx, r, ns, opts)
		if err != nil {
			return nil, err
		}
		for _, obj := range got {
			setKind(obj, r)
			stripManaged(obj)
			items = append(items, obj)
			m, _ := obj["metadata"].(map[string]any)
			n, _ := m["name"].(string)
			names = append(names, nameOf(r, n))
		}
	}
	switch k.output {
	case "json":
		return json.MarshalIndent(map[string]any{"apiVersion": "v1", "kind": "List", "items": items, "metadata": map[string]any{"resourceVersion": ""}}, "", "    ")
	case "name":
		if len(names) == 0 {
			return nil, nil
		}
		return []byte(strings.Join(names, "\n") + "\n"), nil
	}
	return nil, errUnknownCommand
}

// nameOf is an object as "kubectl get -o name" names it.
func nameOf(r kres, name string) string {
	k := strings.ToLower(r.kind)
	if r.gvr.Group != "" {
		k += "." + r.gvr.Group
	}
	return k + "/" + name
}

// setKind gives an item of a list its kind, as kubectl prints it.
func setKind(obj map[string]any, r kres) {
	obj["apiVersion"] = r.gvr.GroupVersion().String()
	obj["kind"] = r.kind
}

// stripManaged takes out the record of field managers, which kubectl does not
// print.
func stripManaged(obj map[string]any) {
	if m, ok := obj["metadata"].(map[string]any); ok {
		delete(m, "managedFields")
	}
}

// applyDocs applies every document of a YAML stream server-side. Like
// kubectl, it goes on to the next object when one is refused, and fails at
// the end, naming each refusal. secret says that the stream carries a
// secret: then no refusal carries what the API answered.
func (k *kubectlCmd) applyDocs(ctx context.Context, api kubeAPI, data []byte, secret bool) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var failed []string
	n := 0
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); err == io.EOF {
			break
		} else if err != nil {
			return errors.New("the manifest cannot be read")
		}
		if doc == nil {
			continue
		}
		body, err := json.Marshal(doc)
		if err != nil {
			return errors.New("the manifest cannot be read")
		}
		apiVersion, _ := doc["apiVersion"].(string)
		kind, _ := doc["kind"].(string)
		md, _ := doc["metadata"].(map[string]any)
		name, _ := md["name"].(string)
		ns, _ := md["namespace"].(string)
		if kind == "" || name == "" {
			return errors.New("the manifest holds a document that is not one object")
		}
		r, err := api.forKind(apiVersion, kind)
		if err != nil {
			return err
		}
		// No namespace is taken from a default: every namespaced object of
		// this package names its own.
		if r.namespaced != (ns != "") {
			return fmt.Errorf("%s %s: the manifest's namespace does not fit its kind", kind, show(name))
		}
		n++
		if err := api.apply(ctx, r, ns, name, body, k.manager, k.force); err != nil {
			what := kind + " " + show(name)
			if ns != "" {
				what = kind + " " + ns + "/" + show(name)
			}
			if secret {
				failed = append(failed, what+": refused")
				continue
			}
			msg := err.Error()
			var st apierrors.APIStatus
			if errors.As(err, &st) {
				msg = st.Status().Message
			}
			failed = append(failed, what+": "+clean(msg))
		}
		clear(body)
	}
	if n == 0 {
		return errors.New("the manifest holds no object")
	}
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, "; "))
	}
	return nil
}

// secretFromFile makes the Secret "kubectl create secret generic NAME
// --from-file=token=PATH" makes, as JSON. The file is read with the checks of
// attach's own: a regular file of at most the size the agent reads.
func (k *kubectlCmd) secretFromFile() ([]byte, error) {
	fi, err := os.Lstat(k.fromFile)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 || fi.Size() > maxTokenFileBytes {
		return nil, errors.New("the join token file cannot be used")
	}
	value, err := os.ReadFile(k.fromFile)
	if err != nil || len(value) == 0 || len(value) > maxTokenFileBytes {
		clear(value)
		return nil, errors.New("the join token file cannot be read")
	}
	// The encoder writes the value in base64, as a Secret's data holds it.
	body, err := json.Marshal(tokenSecret{APIVersion: "v1", Kind: "Secret",
		Metadata: tokenSecretMeta{Name: k.name, Namespace: k.namespace}, Data: map[string][]byte{"token": value}})
	clear(value)
	if err != nil {
		return nil, errors.New("the join token Secret cannot be written")
	}
	return body, nil
}

// tokenSecret is the Secret of secretFromFile, its fields in the order the
// former literal wrote them (applyDocs parses and writes it again).
type tokenSecret struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   tokenSecretMeta   `json:"metadata"`
	Data       map[string][]byte `json:"data"`
}

type tokenSecretMeta struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

// ---- the real API ----

// liveKube is kubeAPI on client-go.
type liveKube struct {
	cfg    *rest.Config
	dyn    dynamic.Interface
	meta   metadata.Interface
	disc   discovery.CachedDiscoveryInterface
	mapper *restmapper.DeferredDiscoveryRESTMapper
	core   rest.Interface
}

// openKube opens the cluster of one context of a kubeconfig file. Only that
// file is read, never KUBECONFIG or ~/.kube/config, and the context must be
// in it: none is taken from the file's own current one.
func openKube(kubeconfig, context string) (kubeAPI, error) {
	if kubeconfig == "" || context == "" {
		return nil, errors.New("the kubeconfig and its context are both required")
	}
	rules := &clientcmd.ClientConfigLoadingRules{ExplicitPath: kubeconfig}
	loaded, err := rules.Load()
	if err != nil {
		return nil, fmt.Errorf("the kubeconfig %s cannot be read", kubeconfig)
	}
	if _, ok := loaded.Contexts[context]; !ok {
		return nil, fmt.Errorf("the kubeconfig %s has no context %s", kubeconfig, show(context))
	}
	cfg, err := clientcmd.NewDefaultClientConfig(*loaded, &clientcmd.ConfigOverrides{CurrentContext: context}).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("the context %s of %s cannot be used", show(context), kubeconfig)
	}
	cfg.Timeout = 30 * time.Second
	cfg.UserAgent = "minosctl"
	// The API server's warnings are not printed by the library: what
	// reaches the terminal is what minosctl writes.
	cfg.WarningHandler = rest.NoWarnings{}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, errors.New("no Kubernetes client can be made from the kubeconfig")
	}
	md, err := metadata.NewForConfig(cfg)
	if err != nil {
		return nil, errors.New("no Kubernetes client can be made from the kubeconfig")
	}
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, errors.New("no Kubernetes client can be made from the kubeconfig")
	}
	cached := memory.NewMemCacheClient(dc)
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, errors.New("no Kubernetes client can be made from the kubeconfig")
	}
	return &liveKube{cfg: cfg, dyn: dyn, meta: md, disc: cached, mapper: restmapper.NewDeferredDiscoveryRESTMapper(cached), core: cs.CoreV1().RESTClient()}, nil
}

func (l *liveKube) mapping(gvk schema.GroupVersionKind) (kres, error) {
	m, err := l.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if meta.IsNoMatchError(err) {
		// A kind that appeared after the first discovery (Talos creates
		// its own once the feature is on) is looked for again once.
		l.mapper.Reset()
		m, err = l.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	}
	if err != nil {
		if meta.IsNoMatchError(err) {
			return kres{}, errNoType{arg: gvk.Kind}
		}
		return kres{}, err
	}
	return kres{gvr: m.Resource, kind: m.GroupVersionKind.Kind, namespaced: m.Scope.Name() == meta.RESTScopeNameNamespace}, nil
}

func (l *liveKube) resolve(arg string) (kres, error) {
	full, gr := schema.ParseResourceArg(arg)
	try := func() (schema.GroupVersionKind, error) {
		if full != nil {
			if gvk, err := l.mapper.KindFor(*full); err == nil {
				return gvk, nil
			}
		}
		return l.mapper.KindFor(gr.WithVersion(""))
	}
	gvk, err := try()
	if meta.IsNoMatchError(err) {
		l.mapper.Reset()
		gvk, err = try()
	}
	if err != nil {
		if meta.IsNoMatchError(err) {
			return kres{}, errNoType{arg: gr.Resource}
		}
		return kres{}, err
	}
	return l.mapping(gvk)
}

func (l *liveKube) forKind(apiVersion, kind string) (kres, error) {
	gv, err := schema.ParseGroupVersion(apiVersion)
	if err != nil || kind == "" {
		return kres{}, errors.New("the manifest names a kind that cannot be read")
	}
	return l.mapping(gv.WithKind(kind))
}

func (l *liveKube) ri(r kres, ns string) dynamic.ResourceInterface {
	if r.namespaced && ns != "" {
		return l.dyn.Resource(r.gvr).Namespace(ns)
	}
	return l.dyn.Resource(r.gvr)
}

func (l *liveKube) get(ctx context.Context, r kres, ns, name string) (map[string]any, error) {
	u, err := l.ri(r, ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return u.Object, nil
}

func (l *liveKube) list(ctx context.Context, r kres, ns string, opts metav1.ListOptions) ([]map[string]any, error) {
	var out []map[string]any
	for {
		ul, err := l.ri(r, ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for i := range ul.Items {
			out = append(out, ul.Items[i].Object)
		}
		if ul.GetContinue() == "" {
			return out, nil
		}
		opts.Continue = ul.GetContinue()
	}
}

func metaMap(m metav1.ObjectMeta) (map[string]any, error) {
	m.ManagedFields = nil
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	return out, json.Unmarshal(b, &out)
}

func (l *liveKube) metaGet(ctx context.Context, r kres, ns, name string) (map[string]any, error) {
	var p *metav1.PartialObjectMetadata
	var err error
	if r.namespaced {
		p, err = l.meta.Resource(r.gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	} else {
		p, err = l.meta.Resource(r.gvr).Get(ctx, name, metav1.GetOptions{})
	}
	if err != nil {
		return nil, err
	}
	return metaMap(p.ObjectMeta)
}

func (l *liveKube) metaList(ctx context.Context, r kres, ns string) ([]map[string]any, error) {
	var out []map[string]any
	opts := metav1.ListOptions{}
	for {
		var pl *metav1.PartialObjectMetadataList
		var err error
		if r.namespaced {
			pl, err = l.meta.Resource(r.gvr).Namespace(ns).List(ctx, opts)
		} else {
			pl, err = l.meta.Resource(r.gvr).List(ctx, opts)
		}
		if err != nil {
			return nil, err
		}
		for _, p := range pl.Items {
			m, err := metaMap(p.ObjectMeta)
			if err != nil {
				return nil, err
			}
			out = append(out, m)
		}
		if pl.Continue == "" {
			return out, nil
		}
		opts.Continue = pl.Continue
	}
}

// discard takes a JSON value and keeps nothing of it.
type discard struct{}

func (*discard) UnmarshalJSON([]byte) error { return nil }

// secretShape reads the Secret as the API returns it, counts its keys, reads
// its mark, and clears the answer. Its values are decoded into nothing.
func (l *liveKube) secretShape(ctx context.Context, ns, name string) (int, bool, error) {
	raw, err := l.core.Get().Namespace(ns).Resource("secrets").Name(name).Do(ctx).Raw()
	defer clear(raw)
	if err != nil {
		return 0, false, err
	}
	var s struct {
		Kind      string              `json:"kind"`
		Data      map[string]*discard `json:"data"`
		Immutable *bool               `json:"immutable"`
	}
	if err := json.Unmarshal(raw, &s); err != nil || s.Kind != "Secret" {
		return 0, false, errors.New("the Secret cannot be read")
	}
	return len(s.Data), s.Immutable != nil && *s.Immutable, nil
}

func (l *liveKube) create(ctx context.Context, r kres, ns string, obj map[string]any) (map[string]any, error) {
	u, err := l.ri(r, ns).Create(ctx, &unstructured.Unstructured{Object: obj}, metav1.CreateOptions{FieldManager: FieldManager})
	if err != nil {
		return nil, err
	}
	return u.Object, nil
}

func (l *liveKube) apply(ctx context.Context, r kres, ns, name string, body []byte, manager string, force bool) error {
	_, err := l.ri(r, ns).Patch(ctx, name, types.ApplyPatchType, body, metav1.PatchOptions{FieldManager: manager, Force: &force})
	return err
}

func (l *liveKube) mergePatch(ctx context.Context, r kres, ns, name string, patch []byte, manager string) error {
	_, err := l.ri(r, ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: manager})
	return err
}

func (l *liveKube) delete(ctx context.Context, r kres, ns, name string, foreground bool) error {
	opts := metav1.DeleteOptions{}
	if foreground {
		p := metav1.DeletePropagationForeground
		opts.PropagationPolicy = &p
	}
	return l.ri(r, ns).Delete(ctx, name, opts)
}

func (l *liveKube) listable(ctx context.Context) ([]string, error) {
	l.disc.Invalidate()
	lists, err := l.disc.ServerPreferredNamespacedResources()
	if err != nil {
		// As kubectl: a group that cannot be discovered fails the command.
		return nil, err
	}
	var out []string
	for _, list := range lists {
		gv, err := schema.ParseGroupVersion(list.GroupVersion)
		if err != nil {
			continue
		}
		for _, res := range list.APIResources {
			if strings.Contains(res.Name, "/") || !res.Namespaced {
				continue
			}
			can := false
			for _, v := range res.Verbs {
				can = can || v == "list"
			}
			if !can {
				continue
			}
			name := res.Name
			if gv.Group != "" {
				name += "." + gv.Group
			}
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}
