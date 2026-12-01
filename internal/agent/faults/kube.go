package faults

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	k8stesting "k8s.io/client-go/testing"
)

// Class is a way a request to the API server fails.
type Class int

// The classes.
const (
	// TooManyRequests is 429 with a Retry-After of one second: the API
	// server's priority and fairness, or a webhook's limit.
	TooManyRequests Class = iota + 1
	// Internal is 500.
	Internal
	// Unavailable is 503: the API server is starting or going away.
	Unavailable
	// ServerTimeout is 504 from the API server: it took the request and
	// could not finish it in time.
	ServerTimeout
	// ClientTimeout is the request not answered before the client's own
	// deadline, as client-go reports it.
	ClientTimeout
	// Conflict is 409 on an update: the object changed since it was read.
	Conflict
	// NotFound is 404.
	NotFound
	// Forbidden is 403: the Role does not allow the request.
	Forbidden
)

var classNames = map[Class]string{
	TooManyRequests: "429", Internal: "500", Unavailable: "503", ServerTimeout: "504",
	ClientTimeout: "client timeout", Conflict: "409", NotFound: "404", Forbidden: "403",
}

func (c Class) String() string {
	if n, ok := classNames[c]; ok {
		return n
	}
	return "class " + strconv.Itoa(int(c))
}

// Classes lists every class.
var Classes = []Class{TooManyRequests, Internal, Unavailable, ServerTimeout, ClientTimeout, Conflict, NotFound, Forbidden}

// Transient lists the classes after which the same request may succeed
// by itself, with nothing changed in the cluster.
var Transient = []Class{TooManyRequests, Internal, Unavailable, ServerTimeout, ClientTimeout}

// Err returns the error the API server, or client-go, gives for the class.
// Its message carries Canary.
func (c Class) Err(gr schema.GroupResource, name string) error {
	why := errors.New(Canary)
	switch c {
	case TooManyRequests:
		return apierrors.NewTooManyRequests(Canary, 1)
	case Internal:
		return apierrors.NewInternalError(why)
	case Unavailable:
		return apierrors.NewServiceUnavailable(Canary)
	case ServerTimeout:
		return apierrors.NewServerTimeout(gr, Canary, 1)
	case ClientTimeout:
		return &url.Error{Op: "Get", URL: "https://10.96.0.1/" + Canary, Err: context.DeadlineExceeded}
	case Conflict:
		return apierrors.NewConflict(gr, name, why)
	case NotFound:
		return apierrors.NewNotFound(gr, name+Canary)
	case Forbidden:
		return apierrors.NewForbidden(gr, name, why)
	}
	panic("faults: unknown class " + c.String())
}

// Rule makes requests fail. An empty Verb, Resource or Name matches any.
type Rule struct {
	Verb     string // get, update, ...
	Resource string // secrets, leases, ...
	Name     string
	// DryRun, when set, matches only updates asked as a dry run; Real
	// only those that are not.
	DryRun, Real bool
	// Class is how the request fails; zero lets it through after Then.
	Class Class
	// Then, when set, is called as a matching request arrives, before it
	// is answered: another pod writes just now.
	Then func()
	// Times is how many matching requests fail; zero for all of them.
	Times int

	hits int
}

func (r *Rule) matches(a k8stesting.Action, name string) bool {
	if r.Verb != "" && r.Verb != a.GetVerb() || r.Resource != "" && r.Resource != a.GetResource().Resource || r.Name != "" && r.Name != name {
		return false
	}
	if r.DryRun || r.Real {
		u, ok := a.(k8stesting.UpdateActionImpl)
		dry := ok && len(u.UpdateOptions.DryRun) > 0
		if r.DryRun && !dry || r.Real && dry {
			return false
		}
	}
	return r.Times == 0 || r.hits < r.Times
}

// Cluster is the objects of one cluster as an API server holds them,
// shared by the clients made from it: the same Lease or Secret seen by
// two pods.
type Cluster struct {
	tracker k8stesting.ObjectTracker
	// The tracker is not one store: an update is a get and a put.
	mu sync.Mutex
}

// NewCluster returns a cluster that holds objs. An object without a
// resource version is given one, as every object the API server returns
// has one.
func NewCluster(objs ...runtime.Object) *Cluster {
	c := &Cluster{tracker: k8stesting.NewObjectTracker(scheme.Scheme, scheme.Codecs.UniversalDecoder())}
	for _, o := range objs {
		o = o.DeepCopyObject()
		if m, err := meta.Accessor(o); err == nil && m.GetResourceVersion() == "" {
			m.SetResourceVersion("1")
		}
		if err := c.tracker.Add(o); err != nil {
			panic("faults: " + err.Error())
		}
	}
	return c
}

// Client is one pod's client of the cluster: a client-go fake clientset
// with its own rules and its own record of what it asked.
type Client struct {
	*fake.Clientset
	cluster *Cluster

	mu    sync.Mutex
	rules []*Rule
	// calls counts requests by verb, resource and name, failed or not.
	calls map[string]int
}

// Client returns a new client of the cluster. Every request goes through
// its rules first. An update names the version it read and fails with
// Conflict when the object changed meanwhile, as the API server's does
// (the fake's own tracker would write over it); a dry run is answered and
// not stored. A watch is answered with a stream that is closed at once.
func (c *Cluster) Client() *Client {
	cl := &Client{Clientset: &fake.Clientset{}, cluster: c, calls: map[string]int{}}
	cl.AddReactor("*", "*", cl.fault)
	cl.AddReactor("update", "*", cl.update)
	cl.AddReactor("*", "*", k8stesting.ObjectReaction(c.tracker))
	cl.AddWatchReactor("*", func(a k8stesting.Action) (bool, watch.Interface, error) {
		cl.count(a.GetVerb(), a.GetResource().Resource, "")
		w := watch.NewRaceFreeFake()
		w.Stop()
		return true, w, nil
	})
	return cl
}

func nameOf(a k8stesting.Action) string {
	switch a := a.(type) {
	case k8stesting.GetAction:
		return a.GetName()
	case k8stesting.UpdateAction:
		if m, err := meta.Accessor(a.GetObject()); err == nil {
			return m.GetName()
		}
	case k8stesting.DeleteAction:
		return a.GetName()
	case k8stesting.PatchAction:
		return a.GetName()
	case k8stesting.CreateAction:
		if m, err := meta.Accessor(a.GetObject()); err == nil {
			return m.GetName()
		}
	}
	return ""
}

func key(verb, resource, name string) string { return verb + " " + resource + "/" + name }

func (cl *Client) count(verb, resource, name string) {
	cl.mu.Lock()
	cl.calls[key(verb, resource, name)]++
	cl.mu.Unlock()
}

func (cl *Client) fault(a k8stesting.Action) (bool, runtime.Object, error) {
	name := nameOf(a)
	cl.count(a.GetVerb(), a.GetResource().Resource, name)
	cl.mu.Lock()
	var hit *Rule
	for _, r := range cl.rules {
		if r.matches(a, name) {
			r.hits++
			hit = r
			break
		}
	}
	cl.mu.Unlock()
	if hit == nil {
		return false, nil, nil
	}
	if hit.Then != nil {
		hit.Then()
	}
	if hit.Class == 0 {
		return false, nil, nil
	}
	return true, nil, hit.Class.Err(a.GetResource().GroupResource(), name)
}

// update is the API server's optimistic concurrency and dry run.
func (cl *Client) update(a k8stesting.Action) (bool, runtime.Object, error) {
	u := a.(k8stesting.UpdateActionImpl)
	obj, err := meta.Accessor(u.Object)
	if err != nil {
		return true, nil, err
	}
	gvr, ns, name := a.GetResource(), a.GetNamespace(), obj.GetName()
	c := cl.cluster
	c.mu.Lock()
	defer c.mu.Unlock()
	stored, err := c.tracker.Get(gvr, ns, name)
	if err != nil {
		return true, nil, err
	}
	have, err := meta.Accessor(stored)
	if err != nil {
		return true, nil, err
	}
	// An update without a version is taken whatever the object holds, as
	// the API server takes it for Secrets and Leases; one with a version
	// only while the object still has it.
	if v := obj.GetResourceVersion(); v != "" && v != have.GetResourceVersion() {
		return true, nil, apierrors.NewConflict(gvr.GroupResource(), name, errors.New("the object has been modified"))
	}
	next := u.Object.DeepCopyObject()
	rv, _ := strconv.Atoi(have.GetResourceVersion())
	m, _ := meta.Accessor(next)
	m.SetResourceVersion(strconv.Itoa(rv + 1))
	if len(u.UpdateOptions.DryRun) > 0 {
		return true, next, nil
	}
	if err := c.tracker.Update(gvr, next, ns, metav1.UpdateOptions{}); err != nil {
		return true, nil, err
	}
	return true, next.DeepCopyObject(), nil
}

// Inject adds a rule ahead of those there; it returns the rule, whose
// Hits say how many requests it failed.
func (cl *Client) Inject(r Rule) *Rule {
	cl.mu.Lock()
	defer cl.mu.Unlock()
	p := &r
	cl.rules = append([]*Rule{p}, cl.rules...)
	return p
}

// Clear ends every fault: the API server answers again.
func (cl *Client) Clear() {
	cl.mu.Lock()
	cl.rules = nil
	cl.mu.Unlock()
}

// Hits returns how many requests the rule failed.
func (cl *Client) Hits(r *Rule) int {
	cl.mu.Lock()
	defer cl.mu.Unlock()
	return r.hits
}

// Calls returns how many requests of the verb on the resource's object
// of that name were made, failed or not.
func (cl *Client) Calls(verb, resource, name string) int {
	cl.mu.Lock()
	defer cl.mu.Unlock()
	return cl.calls[key(verb, resource, name)]
}

// Own names the objects a client may read and write: their namespace, and
// their names by resource.
type Own struct {
	Namespace string
	Names     map[string][]string
}

// Foreign returns every request of the client that is not a get or an
// update of an object it owns: a create, a delete, a patch, a list, a
// watch, a get or an update of another object or in another namespace.
// Requests that failed count: the agent asked.
func (cl *Client) Foreign(own Own) []string {
	var out []string
	for _, a := range cl.Actions() {
		verb, res, name := a.GetVerb(), a.GetResource().Resource, nameOf(a)
		if (verb == "get" || verb == "update") && a.GetNamespace() == own.Namespace {
			ok := false
			for _, n := range own.Names[res] {
				ok = ok || n == name
			}
			if ok {
				continue
			}
		}
		out = append(out, fmt.Sprintf("%s %s/%s in %q", verb, res, name, a.GetNamespace()))
	}
	return out
}

// Tracker returns the objects of the cluster, read past every fault.
func (cl *Client) Tracker() k8stesting.ObjectTracker { return cl.cluster.tracker }
