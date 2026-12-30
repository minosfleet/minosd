package observe

// The no-write test: the code of the observe mode calls nothing that could
// change a machine or the cluster.
//
// It is an allow-list, like everything here. The test type-checks this
// package and every package of this module it reaches, and holds their
// non-test code to five lists:
//
//   - imports: every package they import. A package that is not on the list
//     has not been read, and nothing of it is trusted.
//   - reads: every use of a function or method of a watched package, the
//     ones through which Talos, Kubernetes, a network, a file or a process
//     is reached. Read calls only.
//   - ownInterfaces: every interface with methods that this module declares,
//     with its exact methods. A method called through an interface belongs
//     to the interface, not to the client behind it, so an interface is the
//     way a write could hide from the list of reads. An interface without a
//     name is refused.
//   - ownCalls and inertInterfaces: every call of an interface method, of
//     this module's interfaces by name, of others by the interface; and
//     every type assertion to an interface with methods.
//   - one write: the update of the agent's own digest key Secret, allowed
//     once, in keystore.go.
//
// Anything that is not on its list fails the test, whether it writes or
// not: someone has to read it first. A method found by name through
// reflection is refused outright.
//
// What it does not see: a value handed to a function of a listed, unwatched
// package that calls the value's methods itself (io.Copy calls Write), and
// code reached through "unsafe" or a linker directive. The package does
// none of these, and neither "io" nor "unsafe" is on the list of imports.

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

const modulePath = "github.com/minosfleet/minosd"

// watched are the packages whose functions and methods need a place on the
// list. A prefix ending in "/" covers the packages below it.
var watched = []string{
	"github.com/siderolabs/talos/pkg/machinery/client",
	"github.com/siderolabs/talos/pkg/machinery/client/",
	"github.com/siderolabs/talos/pkg/machinery/api/",
	"github.com/cosi-project/runtime/pkg/state",
	"github.com/cosi-project/runtime/pkg/state/",
	"github.com/cosi-project/runtime/pkg/safe",
	"github.com/cosi-project/runtime/api/",
	"google.golang.org/grpc",
	"k8s.io/client-go/",
	"net",
	"net/http",
	"net/http/",
	"net/rpc",
	"crypto/tls",
	"golang.org/x/net/",
	"os",
	"os/exec",
	"syscall",
	"golang.org/x/sys/unix",
}

// forbidden are the ways to call a method by its name at run time. No use
// of them is allowed, in any package of this module that the agent reaches.
var forbidden = map[string]bool{
	"(reflect.Value).Call":         true,
	"(reflect.Value).CallSlice":    true,
	"(reflect.Value).Method":       true,
	"(reflect.Value).MethodByName": true,
	"(reflect.Type).Method":        true,
	"(reflect.Type).MethodByName":  true,
	"reflect.MakeFunc":             true,
}

// imports are the packages the observe code may import, each with what it
// is. "watched" means that every use of it is on the list of reads below;
// every other package was read and reaches nothing outside this process.
// The packages of this module need no entry: they are checked themselves.
var imports = map[string]string{
	"bufio":              "reads lines from memory",
	"bytes":              "bytes in memory",
	"context":            "deadlines and cancellation",
	"crypto/hmac":        "the keyed digest",
	"crypto/rand":        "random bytes of the system, for a new digest key",
	"crypto/sha256":      "the hash of the keyed digest",
	"embed":              "the committed lists, inside the binary",
	"encoding":           "the interface of a value that writes itself as text",
	"encoding/hex":       "text of a digest",
	"encoding/json":      "the JSON form of a snapshot, in memory",
	"errors":             "errors",
	"fmt":                "formats text in memory; nothing is printed",
	"log/slog":           "the learner's log lines: counts and a status code, never Talos's text",
	"math/rand/v2":       "the jitter of the learner's timer",
	"net/netip":          "parses addresses; no network",
	"reflect":            "walks the configuration types; calling a method by name is forbidden above",
	"regexp":             "the forms of clear values",
	"slices":             "slices",
	"sort":               "sorting",
	"strconv":            "numbers as text",
	"strings":            "text",
	"sync":               "reads the committed lists once",
	"time":               "durations and deadlines",
	"go.yaml.in/yaml/v4": "writes a self-writing configuration value to memory",
	"go.yaml.in/yaml/v3": "reads the encoding of a document back as YAML, in memory, to compare two (agentdocs)",
	"unicode":            "the case folding of a reserved name's prefix (agentdocs)",
	"unicode/utf8":       "decodes a name rune by rune (agentdocs)",

	"github.com/siderolabs/talos/pkg/machinery/config":              "the machine configuration as typed documents, in memory",
	"github.com/siderolabs/talos/pkg/machinery/constants":           "Talos's constants: the API's port",
	"github.com/siderolabs/talos/pkg/machinery/config/configloader": "decodes a machine configuration from bytes",
	"github.com/siderolabs/talos/pkg/machinery/config/config":       "the interfaces of a decoded document: its kind and name (agentdocs)",
	"github.com/siderolabs/talos/pkg/machinery/config/container":    "joins decoded documents into one configuration, in memory (agentdocs)",
	"github.com/siderolabs/talos/pkg/machinery/config/encoder":      "the options of Talos's encoder: comments left out (agentdocs)",
	"github.com/siderolabs/talos/pkg/machinery/resources/cluster":   "the type of the Member resource",
	"github.com/siderolabs/talos/pkg/machinery/resources/config":    "the type of the MachineConfig resource",
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s":       "the types of the StaticPodStatus, KubeletStatus and Endpoint resources",
	"github.com/siderolabs/talos/pkg/machinery/resources/runtime":   "the type of the MachineStatus resource",
	"github.com/siderolabs/talos/pkg/machinery/resources/hardware":  "the type of the SystemInformation resource, whose serial a layer by keys matches",
	"github.com/siderolabs/talos/pkg/machinery/resources/network":   "the types of the HostnameStatus and LinkStatus resources, whose names and addresses a layer by keys matches",
	"github.com/cosi-project/runtime/pkg/state":                     "watched",
	"google.golang.org/grpc/codes":                                  "the names of status codes",
	"google.golang.org/protobuf/types/known/emptypb":                "the empty request of SystemStat",
	"k8s.io/api/core/v1":                   "the type of a Secret",
	"k8s.io/apimachinery/pkg/api/errors":   "the class of an API error",
	"k8s.io/apimachinery/pkg/apis/meta/v1": "the types of request options",

	"github.com/cosi-project/runtime/pkg/safe":                "watched",
	"github.com/siderolabs/talos/pkg/machinery/api/machine":   "watched",
	"github.com/siderolabs/talos/pkg/machinery/client":        "watched",
	"github.com/siderolabs/talos/pkg/machinery/client/config": "watched",
	"google.golang.org/grpc/status":                           "watched",
	"k8s.io/client-go/kubernetes":                             "watched",
	"k8s.io/client-go/rest":                                   "watched",
	"net":                                                     "watched",
	"os":                                                      "watched",
}

// reads are the calls into watched packages that the observe mode makes.
// Every one of them was read: none changes anything outside this process.
var reads = map[string]string{
	// The Talos client: build it from a credential in memory, close it.
	"github.com/siderolabs/talos/pkg/machinery/client/config.FromBytes":                       "parses a talosconfig from bytes; opens and writes no file",
	"github.com/siderolabs/talos/pkg/machinery/client.WithConfig":                             "an option: use this parsed credential",
	"github.com/siderolabs/talos/pkg/machinery/client.WithContextName":                        "an option: which context of the credential",
	"github.com/siderolabs/talos/pkg/machinery/client.New":                                    "makes the client; connects lazily",
	"github.com/siderolabs/talos/pkg/machinery/client.WithEndpoints":                          "an option: the addresses to dial, the context's own and the API servers' learned ones, calls spread over those that answer",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).Close":                        "closes the connection",
	"github.com/siderolabs/talos/pkg/machinery/client.WithNode":                               "puts the target machine into the call's metadata",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).Version":                      "MachineService/Version: reads the version",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).ServiceList":                  "MachineService/ServiceList: reads the services",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).EtcdMemberList":               "MachineService/EtcdMemberList: reads the etcd members",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).EtcdStatus":                   "MachineService/EtcdStatus: reads the status of etcd",
	"(github.com/siderolabs/talos/pkg/machinery/api/machine.MachineServiceClient).Read":       "MachineService/Read: reads a file; the agent passes only the kernel release's path (TestTheAgentReadsTheReviewedTalosTypes)",
	"(google.golang.org/grpc.ServerStreamingClient[Res any]).Recv":                            "the next message of a read's stream",
	"(*github.com/siderolabs/talos/pkg/machinery/api/common.Data).GetMetadata":                "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/common.Data).GetBytes":                   "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/common.Metadata).GetError":               "getter",
	"(github.com/siderolabs/talos/pkg/machinery/api/machine.MachineServiceClient).SystemStat": "MachineService/SystemStat: reads the system's counters and boot time",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.SystemStatResponse).GetMessages": "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.SystemStat).GetBootTime":         "getter",
	// Resources, through the read half of the state API only.
	"github.com/cosi-project/runtime/pkg/safe.StateGetByID":     "state Get: reads one resource",
	"github.com/cosi-project/runtime/pkg/safe.StateListAll":     "state List: reads the resources of a type",
	"github.com/cosi-project/runtime/pkg/state.IsNotFoundError": "says whether a read's error is a resource that is not there",
	"(*github.com/cosi-project/runtime/pkg/safe.List[T]).Len":   "the length of a list already read",
	"(*github.com/cosi-project/runtime/pkg/safe.List[T]).All":   "iterates a list already read",
	// Getters of answers already received.
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.VersionResponse).GetMessages":         "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.Version).GetVersion":                  "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.VersionInfo).GetTag":                  "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.VersionInfo).GetOs":                   "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.Version).GetPlatform":                 "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.PlatformInfo).GetMode":                "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.VersionInfo).GetArch":                 "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.ServiceListResponse).GetMessages":     "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.ServiceList).GetServices":             "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.ServiceInfo).GetHealth":               "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.ServiceInfo).GetId":                   "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.ServiceInfo).GetState":                "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.ServiceHealth).GetUnknown":            "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.ServiceHealth).GetHealthy":            "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.ServiceHealth).GetLastMessage":        "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdMemberListResponse).GetMessages":  "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdMembers).GetMembers":              "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdMember).GetId":                    "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdMember).GetHostname":              "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdMember).GetIsLearner":             "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdStatusResponse).GetMessages":      "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdStatus).GetMemberStatus":          "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdMemberStatus).GetProtocolVersion": "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdMemberStatus).GetMemberId":        "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdMemberStatus).GetErrors":          "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdMemberStatus).GetLeader":          "getter",
	// The credential file the cluster mounts into the pod.
	"os.ReadFile": "reads a file; opens nothing for writing",
	// Parsing a hardware address from text: no network.
	"net.ParseMAC":              "parses text",
	"net.JoinHostPort":          "writes an address and a port as text",
	"(net.HardwareAddr).String": "prints a parsed address",
	// The class of a failed call.
	"google.golang.org/grpc/status.Code": "reads the status code of an error",
	// Kubernetes: the client for the Secrets of one namespace.
	"k8s.io/client-go/rest.InClusterConfig":                             "reads the pod's service account files",
	"k8s.io/client-go/kubernetes.NewForConfig":                          "makes the client; no request",
	"(*k8s.io/client-go/kubernetes.Clientset).CoreV1":                   "selects the core API group; no request",
	"(k8s.io/client-go/kubernetes/typed/core/v1.SecretsGetter).Secrets": "selects the Secrets of one namespace; no request",
	// Kubernetes: the Tables of kube-system's workloads.
	"k8s.io/client-go/rest.CopyConfig":                                       "copies a configuration in memory",
	"(*k8s.io/client-go/kubernetes.Clientset).AppsV1":                        "selects the apps API group; no request",
	"(k8s.io/client-go/kubernetes/typed/apps/v1.AppsV1Interface).RESTClient": "the REST client of the apps group; no request",
	"(k8s.io/client-go/rest.Interface).Get":                                  "begins a GET request; the only verb this code asks for",
	"(*k8s.io/client-go/rest.Request).Namespace":                             "the namespace of the request: kube-system",
	"(*k8s.io/client-go/rest.Request).Resource":                              "the resource of the request: deployments or daemonsets",
	"(*k8s.io/client-go/rest.Request).Param":                                 "a query parameter: includeObject=None and limit",
	"(*k8s.io/client-go/rest.Request).SetHeader":                             "the Accept header: the Table form",
	"(*k8s.io/client-go/rest.Request).Do":                                    "sends the GET request",
	"(k8s.io/client-go/rest.Result).Raw":                                     "the bytes of the answer",
	// Kubernetes: the Nodes, listed only without Talos discovery (sight.go).
	"(k8s.io/client-go/kubernetes.Interface).CoreV1":                 "selects the core API group; no request",
	"(k8s.io/client-go/kubernetes/typed/core/v1.NodesGetter).Nodes":  "selects the Nodes; no request",
	"(k8s.io/client-go/kubernetes/typed/core/v1.NodeInterface).List": "lists the Nodes: a read",
}

// ownInterfaces are the interfaces with methods that this module declares
// in the code the agent reaches, each with its exact methods. TalosReader has
// read methods only; SecretClient has the one write, counted below.
var ownInterfaces = map[string]string{
	modulePath + "/internal/agent/observe.TalosReader {BootTime Close EtcdMembers EtcdStatus KernelRelease KubeletImage MachineConfig MachineStatus Members NodeIP Services StaticPodStatuses Version}": "everything the agent asks of the Talos API: reads",
	modulePath + "/internal/agent/observe.SystemWorkloads {DaemonSets Deployments}":                                                                                                                     "lists of kube-system as Tables: reads",
	modulePath + "/internal/agent/observe.SecretClient {Get Update}":                                                                                                                                    "the digest key Secret: read it, and fill it once",
	modulePath + "/internal/agent/observe.LabelReader {NodeLabels}":                                                                                                                                     "reads the labels of a machine's node, as Talos holds them",
	modulePath + "/internal/agent/observe.NodeMetaReader {NodeMeta}":                                                                                                                                    "reads the labels and annotations of a machine's node, as Talos holds them",
	modulePath + "/internal/agent/observe.APIServerAddressReader {APIServerAddresses}":                                                                                                                  "reads the API servers' addresses, as Talos holds them",
	modulePath + "/internal/agent/observe.KeyStore {Key}":                                                                                                                                               "gives the digest key",
	modulePath + "/internal/agent/observe.KeyReader {MachineKeys}":                                                                                                                                      "reads a machine's hostname, physical links' addresses and serial, for a layer by keys: reads",
	modulePath + "/internal/agent/observe.NodeLister {ListNodes}":                                                                                                                                       "lists the Nodes' names and internal addresses: reads",
	modulePath + "/internal/agent/observe.sightSource {APIServerAddresses EtcdMembers NodeIP discoveryMembers machineType}":                                                                             "what listing the machines reads of Talos: reads",
	modulePath + "/internal/agent/observe.apiServerAddrsReader {apiServerAddrs}":                                                                                                                        "says what the last member list found of the API servers' addresses: reads nothing",
	modulePath + "/internal/agentdocs.selector {ApplyTo}":                                                                                                                                               "a patch's deletion as Talos's loader gives one: a type Split refuses, never called",
	modulePath + "/internal/agent/observe.Sink {Report}":                                                                                                                                                "takes a snapshot; implemented by the link, not called here",
}

// ownCalls are the calls of methods of this module's interfaces.
var ownCalls = map[string]string{
	"(" + modulePath + "/internal/agent/observe.TalosReader).Close":                         "ends a pass",
	"(" + modulePath + "/internal/agent/observe.TalosReader).Members":                       "read",
	"(" + modulePath + "/internal/agent/observe.NodeLister).ListNodes":                      "read",
	"(" + modulePath + "/internal/agent/observe.sightSource).discoveryMembers":              "read",
	"(" + modulePath + "/internal/agent/observe.apiServerAddrsReader).apiServerAddrs":       "a value kept by the reader",
	"(" + modulePath + "/internal/agent/observe.sightSource).APIServerAddresses":            "read",
	"(" + modulePath + "/internal/agent/observe.sightSource).EtcdMembers":                   "read",
	"(" + modulePath + "/internal/agent/observe.sightSource).machineType":                   "read",
	"(" + modulePath + "/internal/agent/observe.sightSource).NodeIP":                        "read",
	"(" + modulePath + "/internal/agent/observe.TalosReader).Version":                       "read",
	"(" + modulePath + "/internal/agent/observe.TalosReader).MachineStatus":                 "read",
	"(" + modulePath + "/internal/agent/observe.TalosReader).Services":                      "read",
	"(" + modulePath + "/internal/agent/observe.TalosReader).EtcdMembers":                   "read",
	"(" + modulePath + "/internal/agent/observe.TalosReader).MachineConfig":                 "read",
	"(" + modulePath + "/internal/agent/observe.TalosReader).NodeIP":                        "read",
	"(" + modulePath + "/internal/agent/observe.TalosReader).KernelRelease":                 "read",
	"(" + modulePath + "/internal/agent/observe.TalosReader).BootTime":                      "read",
	"(" + modulePath + "/internal/agent/observe.TalosReader).StaticPodStatuses":             "read",
	"(" + modulePath + "/internal/agent/observe.TalosReader).KubeletImage":                  "read",
	"(" + modulePath + "/internal/agent/observe.TalosReader).EtcdStatus":                    "read",
	"(" + modulePath + "/internal/agent/observe.APIServerAddressReader).APIServerAddresses": "read",
	"(" + modulePath + "/internal/agent/observe.SystemWorkloads).Deployments":               "read",
	"(" + modulePath + "/internal/agent/observe.SystemWorkloads).DaemonSets":                "read",
	"(" + modulePath + "/internal/agent/observe.KeyStore).Key":                              "the digest key; SecretKeyStore reads the Secret and fills it once",
	"(" + modulePath + "/internal/agent/observe.SecretClient).Get":                          "reads the digest key Secret",
}

// inertInterfaces are the interfaces of unwatched packages whose methods are
// called, or to which a value is asserted. Each was read: no client of
// Talos, Kubernetes or a network that this code can hold fits one of them
// with a method that changes anything.
var inertInterfaces = map[string]string{
	"reflect.Type":                 "describes a Go type; its Method and MethodByName are forbidden above",
	"context.Context":              "whether a pass was called off",
	"hash.Hash":                    "the keyed digest: Sum",
	"io.Writer":                    "the input of the keyed digest; a connection or a file to write to could only come from a watched call",
	"fmt.Stringer":                 "the text of a configuration value that writes itself",
	"encoding.TextMarshaler":       "the text of a configuration value that writes itself",
	"go.yaml.in/yaml/v4.Marshaler": "the YAML form of a configuration value that writes itself",
	"go.yaml.in/yaml/v4/internal/libyaml.Marshaler":                         "the same interface, where the YAML library declares it",
	"github.com/siderolabs/talos/pkg/machinery/config.Provider":             "a decoded machine configuration: RedactSecrets returns a copy in memory",
	"github.com/siderolabs/talos/pkg/machinery/config.Container":            "a decoded machine configuration: its documents",
	"github.com/siderolabs/talos/pkg/machinery/config/config.Document":      "one document of a decoded configuration: its kind",
	"github.com/siderolabs/talos/pkg/machinery/config/config.NamedDocument": "one document of a decoded configuration: its name",
	"github.com/siderolabs/talos/pkg/machinery/config/config.Encoder":       "the bytes of the machine configuration a machine returned",
}

// The one write. SecretClient is this package's own interface; its Update is
// called in keystore.go to fill the agent's empty digest key Secret.
const (
	theWrite     = "(github.com/minosfleet/minosd/internal/agent/observe.SecretClient).Update"
	theWriteFile = "keystore.go"
	theWriteUses = 1
)

func isWatched(pkgPath string) bool {
	for _, w := range watched {
		if pkgPath == w || (strings.HasSuffix(w, "/") && strings.HasPrefix(pkgPath, w)) {
			return true
		}
	}
	// grpc's subpackages, except the one that only names status codes.
	if strings.HasPrefix(pkgPath, "google.golang.org/grpc/") && pkgPath != "google.golang.org/grpc/codes" {
		return true
	}
	return false
}

func inModule(pkgPath string) bool {
	return pkgPath == modulePath || strings.HasPrefix(pkgPath, modulePath+"/")
}

// The kinds of things the check looks at.
const (
	useImport    = "import"    // a package is imported
	useCall      = "call"      // a function or method of a watched package is used
	useForbidden = "forbidden" // a method is called by name at run time
	useOwn       = "own"       // a method of an interface of this module is used
	useIface     = "iface"     // a method of an interface of an unwatched package is used
	useDecl      = "decl"      // this module declares an interface with methods
	useAssert    = "assert"    // a value is asserted to an interface with methods
)

// use is one thing found in the code.
type use struct {
	kind string
	name string
	pos  token.Position
}

// methodNames returns the sorted names of the whole method set of an
// interface type, or nil when t is not an interface with methods.
func methodNames(t types.Type) []string {
	if t == nil {
		return nil
	}
	iface, ok := t.Underlying().(*types.Interface)
	if !ok || iface.NumMethods() == 0 {
		return nil
	}
	var names []string
	for i := range iface.NumMethods() {
		names = append(names, iface.Method(i).Name())
	}
	sort.Strings(names)
	return names
}

// observed type-checks the package in dir, with every package of this
// module it imports, and returns everything the check judges in their
// non-test files.
func observed(t *testing.T, dir, mustSee string) []use {
	t.Helper()
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes |
			packages.NeedTypesInfo | packages.NeedImports | packages.NeedDeps | packages.NeedModule,
		Dir:   dir,
		Tests: false,
	}
	roots, err := packages.Load(cfg, ".")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(roots) == 0 {
		t.Fatal("no package was loaded")
	}
	var (
		uses []use
		seen = map[string]bool{}
		walk func(p *packages.Package)
	)
	walk = func(p *packages.Package) {
		if seen[p.PkgPath] || !inModule(p.PkgPath) {
			return
		}
		seen[p.PkgPath] = true
		for _, e := range p.Errors {
			t.Fatalf("package %s does not type-check: %v", p.PkgPath, e)
		}
		if p.TypesInfo == nil || len(p.Syntax) == 0 {
			t.Fatalf("package %s was loaded without its syntax and types", p.PkgPath)
		}
		add := func(kind, name string, pos token.Pos) {
			uses = append(uses, use{kind, name, p.Fset.Position(pos)})
		}

		// Functions and methods, by what they belong to.
		uses = append(uses, funcValueUses(p)...)
		for _, f := range p.OtherFiles {
			uses = append(uses, use{useCall, "a file that is not Go, " + filepath.Base(f), token.Position{Filename: f}})
		}
		for id, obj := range p.TypesInfo.Uses {
			fn, ok := obj.(*types.Func)
			if !ok || fn.Pkg() == nil {
				continue // not a function, or error.Error
			}
			fn = fn.Origin()
			name := fn.FullName()
			recv := fn.Signature().Recv()
			onInterface := recv != nil && types.IsInterface(recv.Type())
			switch {
			case forbidden[name]:
				add(useForbidden, name, id.Pos())
			case isWatched(fn.Pkg().Path()):
				add(useCall, name, id.Pos())
			case onInterface && inModule(fn.Pkg().Path()):
				add(useOwn, name, id.Pos())
			case onInterface:
				add(useIface, types.TypeString(recv.Type(), nil), id.Pos())
			}
		}

		for _, file := range p.Syntax {
			for _, imp := range file.Imports {
				path, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					t.Fatalf("an import of %s cannot be read", p.PkgPath)
				}
				if !inModule(path) {
					add(useImport, path, imp.Pos())
				}
			}
			named := map[*ast.InterfaceType]string{}
			assert := func(e ast.Expr) {
				if e == nil {
					return
				}
				if typ := p.TypesInfo.TypeOf(e); methodNames(typ) != nil {
					add(useAssert, types.TypeString(typ, nil), e.Pos())
				}
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.TypeSpec:
					if it, ok := n.Type.(*ast.InterfaceType); ok {
						named[it] = n.Name.Name
					}
				case *ast.InterfaceType:
					names := methodNames(p.TypesInfo.TypeOf(n))
					if names == nil {
						break
					}
					who := "an interface without a name"
					if name, ok := named[n]; ok {
						who = p.PkgPath + "." + name
					}
					add(useDecl, who+" {"+strings.Join(names, " ")+"}", n.Pos())
				case *ast.TypeAssertExpr:
					assert(n.Type)
				case *ast.TypeSwitchStmt:
					for _, c := range n.Body.List {
						for _, e := range c.(*ast.CaseClause).List {
							assert(e)
						}
					}
				}
				return true
			})
		}
		for _, imp := range p.Imports {
			walk(imp)
		}
	}
	for _, r := range roots {
		walk(r)
	}
	if !seen[mustSee] {
		t.Fatalf("the package %s was not checked", mustSee)
	}
	sort.Slice(uses, func(i, j int) bool { return uses[i].pos.String() < uses[j].pos.String() })
	return uses
}

// funcValueUses returns the uses of the variables and fields of a function
// type that a watched package declares (the DialContext of a transport, a
// hook of a TLS configuration): a call through one runs that package's
// code, or code it was given, by a name no list of functions holds. Each
// is named by what is done with it: set in a literal, called, or taken as
// a value, and must be on a list of reads like a call.
func funcValueUses(p *packages.Package) []use {
	keys := map[*ast.Ident]bool{}
	callees := map[*ast.Ident]bool{}
	for _, f := range p.Syntax {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CompositeLit:
				for _, e := range n.Elts {
					if kv, ok := e.(*ast.KeyValueExpr); ok {
						if id, ok := kv.Key.(*ast.Ident); ok {
							keys[id] = true
						}
					}
				}
			case *ast.CallExpr:
				switch fn := ast.Unparen(n.Fun).(type) {
				case *ast.Ident:
					callees[fn] = true
				case *ast.SelectorExpr:
					callees[fn.Sel] = true
				}
			}
			return true
		})
	}
	var out []use
	for id, obj := range p.TypesInfo.Uses {
		v, ok := obj.(*types.Var)
		if !ok || v.Pkg() == nil || !isWatched(v.Pkg().Path()) {
			continue
		}
		if _, ok := v.Type().Underlying().(*types.Signature); !ok {
			continue
		}
		what := "the variable "
		if v.IsField() {
			what = "the field "
		}
		name := what + v.Pkg().Path() + "." + v.Name()
		switch {
		case keys[id]:
			name = "set " + name
		case callees[id]:
			name = "call of " + name
		default:
			name = "value of " + name
		}
		out = append(out, use{useCall, name, p.Fset.Position(id.Pos())})
	}
	return out
}

func usesFile(uses []use, file string) bool {
	for _, u := range uses {
		if u.kind == useCall && filepath.Base(u.pos.Filename) == file {
			return true
		}
	}
	return false
}

// ownInterfaceName says whether a type is one of this module's listed
// interfaces.
func ownInterfaceName(typ string) bool {
	for decl := range ownInterfaces {
		if strings.HasPrefix(decl, typ+" {") {
			return true
		}
	}
	return false
}

// judge returns what is wrong with what was found: anything not on its
// list, and the one write anywhere but where it belongs.
func judge(uses []use) (bad []string, writes int) {
	for _, u := range uses {
		at := u.pos.String() + ": "
		switch u.kind {
		case useImport:
			if imports[u.name] == "" {
				bad = append(bad, at+u.name+" is not on the list of imports")
			}
		case useForbidden:
			bad = append(bad, at+u.name+" calls a method by its name at run time")
		case useCall:
			if reads[u.name] == "" {
				bad = append(bad, at+u.name+" is not on the list of read calls")
			}
		case useOwn:
			switch {
			case u.name == theWrite:
				writes++
				if filepath.Base(u.pos.Filename) != theWriteFile {
					bad = append(bad, at+"the Secret is written outside "+theWriteFile)
				}
			case ownCalls[u.name] == "":
				bad = append(bad, at+u.name+" is not on the list of calls through this module's interfaces")
			}
		case useIface:
			if inertInterfaces[u.name] == "" {
				bad = append(bad, at+"a method of "+u.name+" is called, and it is not on the list of interfaces")
			}
		case useDecl:
			if ownInterfaces[u.name] == "" {
				bad = append(bad, at+u.name+" is not on the list of this module's interfaces")
			}
		case useAssert:
			if inertInterfaces[u.name] == "" && !ownInterfaceName(u.name) {
				bad = append(bad, at+"a value is asserted to "+u.name+", which is not on the list of interfaces")
			}
		default:
			bad = append(bad, at+"the check found something it has no rule for")
		}
	}
	return bad, writes
}

func TestObserveMakesNoWriteCall(t *testing.T) {
	uses := observed(t, ".", modulePath+"/internal/agent/observe")
	if !usesFile(uses, "talos.go") || !usesFile(uses, "kube.go") || !usesFile(uses, "collect.go") {
		t.Fatal("the check did not look into talos.go, kube.go and collect.go")
	}
	bad, writes := judge(uses)
	for _, b := range bad {
		t.Error(b)
	}
	if writes != theWriteUses {
		t.Errorf("the digest key Secret is written at %d places, want exactly %d (in %s)", writes, theWriteUses, theWriteFile)
	}
	// No list holds anything that is not used: a stale entry would allow
	// something nobody has looked at in its new place.
	used := map[string]map[string]bool{}
	for _, u := range uses {
		if used[u.kind] == nil {
			used[u.kind] = map[string]bool{}
		}
		used[u.kind][u.name] = true
	}
	for _, l := range []struct {
		what  string
		list  map[string]string
		kinds []string
	}{
		{"imports", imports, []string{useImport}},
		{"read calls", reads, []string{useCall}},
		{"this module's interfaces", ownInterfaces, []string{useDecl}},
		{"calls through this module's interfaces", ownCalls, []string{useOwn}},
		{"interfaces", inertInterfaces, []string{useIface, useAssert}},
	} {
		for name := range l.list {
			found := false
			for _, k := range l.kinds {
				found = found || used[k][name]
			}
			if !found {
				t.Errorf("%s is on the list of %s and is not used", name, l.what)
			}
		}
	}
	for path, what := range imports {
		if (what == "watched") != isWatched(path) {
			t.Errorf("the list of imports says %q for %s, and the list of watched packages disagrees", what, path)
		}
	}
	if len(used[useCall]) < 20 || len(used[useImport]) < 20 {
		t.Errorf("only %d watched calls and %d imports were found: the check is not looking", len(used[useCall]), len(used[useImport]))
	}
}

// TalosReader, the only way the collector reaches Talos, has read methods
// only, and they are the reviewed ones.
func TestTalosReaderIsReadOnly(t *testing.T) {
	want := []string{"BootTime", "Close", "EtcdMembers", "EtcdStatus", "KernelRelease", "KubeletImage", "MachineConfig", "MachineStatus", "Members", "NodeIP", "Services", "StaticPodStatuses", "Version"}
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedTypes | packages.NeedName, Dir: "."}, ".")
	if err != nil || len(pkgs) != 1 {
		t.Fatalf("load: %v", err)
	}
	obj := pkgs[0].Types.Scope().Lookup("TalosReader")
	if obj == nil {
		t.Fatal("no TalosReader")
	}
	got := methodNames(obj.Type())
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("TalosReader has the methods %v; the reviewed read methods are %v", got, want)
	}
}

// requireBad fails for each wanted report that is not among bad. A want
// matches a report that ends with it.
func requireBad(t *testing.T, bad []string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		found := false
		for _, b := range bad {
			found = found || strings.HasSuffix(b, want)
		}
		if !found {
			t.Errorf("the check did not report %q; it reported %v", want, bad)
		}
	}
}

// The check is shown a write and must see it: a package like this one, with
// one mutating Talos call, one mutating Kubernetes call and one raw request.
func TestNoWriteCheckSeesWrites(t *testing.T) {
	bad, _ := judge(observed(t, "testdata/writes", modulePath+"/internal/agent/observe/testdata/writes"))
	const notRead = " is not on the list of read calls"
	requireBad(t, bad,
		"(*github.com/siderolabs/talos/pkg/machinery/client.Client).Reboot"+notRead,
		"(*github.com/siderolabs/talos/pkg/machinery/client.Client).ApplyConfiguration"+notRead,
		"(github.com/cosi-project/runtime/pkg/state.CoreStateWriter).Destroy"+notRead,
		"(k8s.io/client-go/kubernetes/typed/core/v1.SecretInterface).Delete"+notRead,
		"(*net/http.Client).Post"+notRead,
		"(*github.com/siderolabs/talos/pkg/machinery/client.Client).Upgrade"+notRead, // taken as a value, never called
		"(*os.File).Write"+notRead,
		"os.Remove"+notRead,
		"net/http is not on the list of imports",
	)
}

// The check is shown writes that are no calls of a watched function: through
// an interface of this module, with and without a name, through a type
// assertion, through an interface of another package, through reflection,
// and a package nobody listed. It must see each.
func TestNoWriteCheckSeesIndirectWrites(t *testing.T) {
	const pkg = modulePath + "/internal/agent/observe/testdata/sneaks"
	bad, _ := judge(observed(t, "testdata/sneaks", pkg))
	requireBad(t, bad,
		// the named interface: its declaration, and the call through it
		pkg+".restarter {Reboot} is not on the list of this module's interfaces",
		"("+pkg+".restarter).Reboot is not on the list of calls through this module's interfaces",
		// the interfaces without a name: declaration, call, assertion
		"an interface without a name {Reset} is not on the list of this module's interfaces",
		"an interface without a name {Delete} is not on the list of this module's interfaces",
		"(interface).Reset is not on the list of calls through this module's interfaces",
		"(interface).Delete is not on the list of calls through this module's interfaces",
		"a value is asserted to interface{Delete(context.Context, string, k8s.io/apimachinery/pkg/apis/meta/v1.DeleteOptions) error}, which is not on the list of interfaces",
		// the type switch to a client's interface, and the call it allows
		"a value is asserted to k8s.io/client-go/kubernetes/typed/core/v1.SecretInterface, which is not on the list of interfaces",
		"(k8s.io/client-go/kubernetes/typed/core/v1.SecretInterface).DeleteCollection is not on the list of read calls",
		// an interface of a package nobody watched
		"a method of io.Closer is called, and it is not on the list of interfaces",
		// a method by name
		"(reflect.Value).MethodByName calls a method by its name at run time",
		"(reflect.Value).Call calls a method by its name at run time",
		// packages that are not on the list
		"net/smtp is not on the list of imports",
		"io is not on the list of imports",
	)
}

// The agent now holds code that writes to a machine: the manage mode's
// engine, package apply. The observe mode's code cannot reach it: no
// package the observe mode runs (the reads here, the comparison with the
// intent, the loop, the agent's Kubernetes objects, the link) imports it,
// directly or through another. The command builds the engine only with
// --mode=manage (TestTheObserveModeBuildsNoEngine in cmd/minosd-agent),
// and the engine's one write is held to its place by
// TestOnlyTheEngineWritesToAMachine.
func TestObserveDoesNotReachTheEngine(t *testing.T) {
	const engine = modulePath + "/internal/agent/apply"
	observeMode := []string{
		modulePath + "/internal/agent/observe",
		modulePath + "/internal/agent/compare",
		modulePath + "/internal/agent/run",
		modulePath + "/internal/agent/kube",
		modulePath + "/internal/agent/report",
		modulePath + "/internal/link/linkclient",
	}
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps, Dir: "."}
	roots, err := packages.Load(cfg, observeMode...)
	if err != nil || len(roots) != len(observeMode) {
		t.Fatalf("load: %v (%d packages)", err, len(roots))
	}
	seen := map[string]bool{}
	var walk func(p *packages.Package, from string)
	walk = func(p *packages.Package, from string) {
		if seen[p.PkgPath] {
			return
		}
		seen[p.PkgPath] = true
		if p.PkgPath == engine {
			t.Errorf("the observe mode reaches the engine through %s", from)
		}
		for _, imp := range p.Imports {
			walk(imp, p.PkgPath)
		}
	}
	for _, r := range roots {
		walk(r, r.PkgPath)
	}
	if len(seen) < 50 {
		t.Errorf("only %d packages were walked: the check is not looking", len(seen))
	}
}
