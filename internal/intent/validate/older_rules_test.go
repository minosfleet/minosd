package validate

import (
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"
)

// olderLineTexts are texts Talos 1.14 (machinery v1.14.7) accepts and the
// linked 1.15 library refuses or warns of, each with the words 1.15 says:
// rules 1.15 brings on kinds and fields 1.14 knows. Each was run through
// both libraries by hand; the words are Talos's.
var olderLineTexts = []struct{ name, text string }{
	{"authz-name", `apiVersion: v1alpha1
kind: KubeAuthorizerConfig
name: Bad_Name
type: Webhook
webhook:
  timeout: 3s
  connectionInfo:
    type: InClusterConfig
  subjectAccessReviewVersion: v1
  matchConditionSubjectAccessReviewVersion: v1
  failurePolicy: NoOpinion
`},
	{"authz-noconn", `apiVersion: v1alpha1
kind: KubeAuthorizerConfig
name: webhook
type: Webhook
webhook:
  timeout: 3s
  subjectAccessReviewVersion: v1
  matchConditionSubjectAccessReviewVersion: v1
  failurePolicy: NoOpinion
`},
	{"authz-kcfile", `apiVersion: v1alpha1
kind: KubeAuthorizerConfig
name: webhook
type: Webhook
webhook:
  timeout: 3s
  connectionInfo:
    type: KubeConfigFile
    kubeConfigFile: /etc/kubernetes/authz.yaml
  subjectAccessReviewVersion: v1
  matchConditionSubjectAccessReviewVersion: v1
  failurePolicy: NoOpinion
`},
	{"ext-name", `apiVersion: v1alpha1
kind: ExtensionServiceConfig
name: Nut_Client
configFiles:
  - content: x
    mountPath: /etc/nut/a.conf
`},
	{"ext-rel", `apiVersion: v1alpha1
kind: ExtensionServiceConfig
name: nut-client
configFiles:
  - content: x
    mountPath: etc/nut/a.conf
`},
	{"ext-dup", `apiVersion: v1alpha1
kind: ExtensionServiceConfig
name: nut-client
configFiles:
  - content: x
    mountPath: /etc/nut/a.conf
  - content: y
    mountPath: /etc/nut/a.conf
`},
	{"ext-nest", `apiVersion: v1alpha1
kind: ExtensionServiceConfig
name: nut-client
configFiles:
  - content: x
    mountPath: /etc/nut
  - content: y
    mountPath: /etc/nut/a.conf
`},
	{"ext-unclean", `apiVersion: v1alpha1
kind: ExtensionServiceConfig
name: nut-client
configFiles:
  - content: x
    mountPath: /etc//nut/a.conf
`},
	{"ctr-undeclared", `apiVersion: v1alpha1
kind: ContainerConfig
name: web
image: docker.io/library/nginx:1.27
mounts:
  - userVolume:
      name: nothere
      destination: /data
`},
	{"ctr-ro", `apiVersion: v1alpha1
kind: ExternalVolumeConfig
name: share
filesystemType: virtiofs
mount:
  readOnly: true
  virtiofs:
    tag: share
---
apiVersion: v1alpha1
kind: ContainerConfig
name: web
image: docker.io/library/nginx:1.27
mounts:
  - userVolume:
      name: share
      destination: /data
`},
	{"ctr-dupdep", `apiVersion: v1alpha1
kind: ContainerConfig
name: a
image: docker.io/library/nginx:1.27
---
apiVersion: v1alpha1
kind: ContainerConfig
name: b
image: docker.io/library/nginx:1.27
dependsOn:
  containers: [a, a]
`},
	{"ctr-dep", `apiVersion: v1alpha1
kind: ContainerConfig
name: b
image: docker.io/library/nginx:1.27
dependsOn:
  time: true
`},
	{"kubelet-doc-mem", `apiVersion: v1alpha1
kind: KubeletConfig
config:
  enforceNodeAllocatable: [pods, kube-reserved]
  kubeReservedCgroup: taloscontainers
  kubeReserved:
    memory: 1Gi
`},
	{"etc-unclean", `apiVersion: v1alpha1
kind: EtcFileConfig
name: foo//bar
contents: x
mode: 0644
`},
	{"bgp-hold", `apiVersion: v1alpha1
kind: BGPInstanceConfig
name: main
localASN: 65001
routerID: 10.0.0.2
neighbors:
  - address: 10.0.0.1
    peerASN: 65000
    holdTime: 1s
`},
	{"link-hostbits", `apiVersion: v1alpha1
kind: LinkConfig
name: eth0
up: true
routes:
  - destination: 10.1.2.3/16
    gateway: 10.0.0.1
`},
	{"blackhole-hostbits", `apiVersion: v1alpha1
kind: BlackholeRouteConfig
name: 10.1.2.3/16
`},
	{"bond-reselect", `apiVersion: v1alpha1
kind: BondConfig
name: bond0
links: [eth0, eth1]
bondMode: active-backup
primaryReselect: always
`},
	{"seccomp", `machine:
  seccompProfiles:
    - name: audit.json
      value:
        defaultAction: SCMP_ACT_LOG
`},
	{"route-dup", `apiVersion: v1alpha1
kind: LinkConfig
name: eth0
up: true
routes:
  - gateway: 10.0.0.1
---
apiVersion: v1alpha1
kind: LinkConfig
name: eth1
up: true
routes:
  - gateway: 10.0.1.1
`},
}

// newerWords are the words of the 1.15 rules above, as Talos 1.15 says them.
var newerWords = []string{
	"authorizer name is invalid",
	"authorizer kubeconfig is required for Webhook authorizer type",
	"connectionInfo type KubeConfigFile is not supported",
	`name "Nut_Client" is invalid`,
	"is invalid for extension",
	"is duplicated for extension",
	`is under "/etc/nut" for extension`,
	"declares volume",
	"so it must be mounted with the ro option",
	"more than once",
	"dependsOn is deprecated",
	"Talos-managed cgroup",
	"must be a local path",
	"holdTime must be whole seconds",
	"has host bits set",
	"primaryReselect has no effect",
	"seccompProfiles is deprecated",
	"only one of them is going to be installed",
}

func TestATextOfLine114IsHeldToTheRulesOf114(t *testing.T) {
	for _, c := range olderLineTexts {
		t.Run(c.name, func(t *testing.T) {
			ps := problems(t, c.text, "1.14", machine.TypeControlPlane)
			if es := errorsOf(ps); len(es) > 0 {
				t.Errorf("Talos 1.14 takes the text; the hub refuses it:%s", show(es))
			}
			for _, p := range ps {
				for _, w := range newerWords {
					if strings.Contains(p.Message, w) {
						t.Errorf("a finding only Talos 1.15 gives:%s", show([]Problem{p}))
					}
				}
			}
		})
	}
}

// A rule both lines keep stays: 1.14 refuses an /etc path that is not
// local, in the same words as 1.15.
func TestARuleBothLinesKeepStays(t *testing.T) {
	const text = "apiVersion: v1alpha1\nkind: EtcFileConfig\nname: ../passwd\ncontents: x\nmode: 0644\n"
	ps := problems(t, text, "1.14", machine.TypeControlPlane)
	if !find(errorsOf(ps), func(p Problem) bool {
		return strings.Contains(p.Message, `user etc file "../passwd" must be a local path`)
	}) {
		t.Fatalf("the path is refused by 1.14 too; the hub took it:%s", show(ps))
	}
}

// An ExternalVolumeConfig of a UserVolumeConfig's name stays refused on
// 1.14: both are mounted at /var/mnt/<name>, and the 1.14 documentation of
// the external volume says its name must not conflict with a user volume's.
func TestAVolumeOfTheNameOfAnotherStaysRefused(t *testing.T) {
	const text = "apiVersion: v1alpha1\nkind: UserVolumeConfig\nname: data\nprovisioning:\n  diskSelector:\n    match: \"!system_disk\"\n  minSize: 1GiB\n" +
		"---\napiVersion: v1alpha1\nkind: ExternalVolumeConfig\nname: data\nfilesystemType: virtiofs\nmount:\n  virtiofs:\n    tag: data\n"
	ps := problems(t, text, "1.14", machine.TypeControlPlane)
	if !find(errorsOf(ps), func(p Problem) bool { return strings.Contains(p.Message, "conflicting documents") }) {
		t.Fatalf("two volumes of one name were taken:%s", show(ps))
	}
}
