package docwords

// Caps are the word caps of the documentation: about a fifth over each
// page's size when the documentation was cut. A new page gets one here.
// A page that grows past its cap is shortened, or its cap raised in a
// reviewed change that says why.
var Caps = map[string]int{
	".github/pull_request_template.md":                120,  // 105 words; raised for two sections: the tests a change weakened, and what it leaves untested
	"CONTRIBUTING.md":                                 1500, // 1249 words
	"README.md":                                       1000, // 491 words; raised for the status of each part and how it is checked
	"SECURITY.md":                                     1400, // 1129 words
	"api/README.md":                                   400,  // 297 words
	"api/baseline/accepted-breaks.md":                 700,  // 635 words; raised for a target kind added to every response that lists targets (one line per response, as oasdiff matches)
	"deploy/helm/minosd/README.md":                    1650, // 1361 words
	"docs/adr/0036-detach-needs-the-owners-record.md": 400,  // 376 words, at the ADR cap; raised by its Later line for Talos 1.15
	"docs/adr/0120-two-agent-pods.md":                 405,  // 378 words, at the ADR cap; raised by its Later line for Talos 1.15
	"docs/adr/0254-on-talos-1-15-the-agent-is-a-container-talos-runs.md":                480, // 379 words; raised for the stand trials on 1.15.0: a privileged pod with and without SELinux enforcing, the proxy; raised for the Later line on an agent in a Deployment not taken to 1.15
	"docs/adr/0255-the-manage-mode-is-a-second-container.md":                            385, // 380 words; raised for the stand trials on 1.15.0: a status gone before its process
	"docs/adr/0256-the-manage-mode-writes-only-where-every-control-plane-carries-it.md": 405, // 380 words; raised for the stand trials on 1.15.0: an equal-text apply moves the version, any apply ends a try
	"docs/adr/0258-each-agent-has-its-own-identity-towards-the-hub.md":                  430, // 379 words, at the ADR cap; raised by its Later line on the keys every call is held to
	"docs/adr/0261-the-agent-signs-its-own-short-certificate-for-kubernetes.md":         405, // 380 words; raised for a root pod reading the memory with SELinux permissive (stand trials) and the TLS 1.3 refusal not recognised
	"docs/adr/0262-attach-and-detach-write-the-agents-documents.md":                     435, // 380 words; raised for the stand trials on 1.15.0: the wipe read by its state, the duplicate patch, the image of the by-hand way
	"docs/adr/0263-the-agents-update-on-talos-1-15.md":                                  395, // 379 words; raised for the stand trials on 1.15.0: an unpullable image leaves the old container healthy
	"docs/adr/README.md":                         6100,  // 4619 words at ADR 0212, 5615 at ADR 0263; an index, one row per record, about 22 words a row: it grows with the records, raised by rows, not by trimming them
	"docs/agent.md":                              50,    // 8 words
	"docs/attach.md":                             2510,  // 2480 words; raised for the Nodes right and its detach command, then for attaching to the same record again, and that the sync marks your own manifests
	"docs/brand/README.md":                       300,   // 246 words
	"docs/dependencies.md":                       2730,  // 2181 words; raised for the exception of the Talos 1.15 library and for the containers Talos runs
	"build/chart/schemas/README.md":              100,   // 70 words
	"docs/description.md":                        1740,  // configuration files, push, pull and plan, how a push becomes the configuration, the export, the console, managing from Git, accepting its version, what a pull does to files edited here, and the former command names
	"docs/design/README-link-protocol.md":        21300, // 17733 words
	"docs/design/README-request-run.md":          880,   // 733 words
	"docs/design/agent-observe.md":               5100,  // 4215 words
	"docs/design/agent-writers.md":               2900,  // 2460 words, 2747 after its second review added the hand-over for a step on its own machine and the closed list of refusals
	"docs/faq.md":                                1100,  // 911 words
	"docs/hub.md":                                2760,  // 2288 words
	"docs/install.md":                            2500,  // 2054 words
	"docs/limits.md":                             2120,  // 1149 words; raised for the table of kinds and reasons, then for the owner's manifests no configuration is taken with, then for the Talos 1.15 library's limits, then for the rules of the older lines, then for the names kept for the agent, then for an agent in a Deployment that minosd does not take to 1.15, and the upgrade its description still lists
	"docs/quickstart.md":                         1700,  // 1408 words
	"docs/manage.md":                             3110,  // 2324 words; raised for "Went back", then for the check before an upgrade, and what the sync overwrites
	"docs/release.md":                            600,   // 468 words
	"internal/intent/validate/schemas/README.md": 200,   // 153 words
	"web/README.md":                              400,   // 316 words
}
