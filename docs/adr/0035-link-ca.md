# 0035. The hub's link CA: what it signs, for how long, and where its key lives

Date: 2026-11-22

Status: accepted.

## Context

[ADR-0017](0017-agent-link.md) gives the agent link a certificate
authority of the hub: the attach material pins it, the agent sends a
certificate request at first contact, and the hub answers with a
short-lived client certificate that it renews over the link. That record
leaves open what exactly the CA signs, how long a certificate lives, what
ends a certificate, and where the CA key is kept.

Facts that bear on it (November 2026):

- **Nothing can take a certificate back.** The link has no revocation
  list and no status service, and adding one would make the hub's answer
  depend on a second thing that can be stale. A TLS handshake also checks a
  certificate once, while an HTTP/2 connection can stay open for days.
- **CVE-2026-4740** (Open Cluster Management): an admin of a managed
  cluster forged a renewal request that the hub approved for another
  identity.
- **The CA key is a secret of the whole fleet.** Whoever holds it can
  stand for the hub towards every agent. It is not a secret of any
  cluster, and it gives no access to one.
- **The standard library of Go 1.27** (`crypto/x509`, `crypto/ecdsa`)
  does everything needed. Since Go 1.26 `ecdsa.GenerateKey` always uses the
  system's random source. `Certificate.Verify` accepts a certificate at the
  last instant of its dates.
- **The request parser shows less than a request holds.**
  `x509.ParseCertificateRequest` puts the requested extensions into
  `Extensions`, but only those of the first value of the extension-request
  attribute. It skips every other attribute, reports the version without
  judging it, and reads four kinds of name out of a subject alternative
  name, leaving the other kinds unmentioned. Two spellings of one URI
  (`MINOSD://…`, a trailing `#`) come back as the same text. A check built
  on the parsed fields alone therefore signs requests that carry more than
  it saw; the certificate is unaffected, because nothing is copied from
  the request, but "nothing else" would not be true.
- **Go 1.27.3** (2026-10-19) "includes security fixes to the `crypto/x509`
  package" ([release history](https://go.dev/doc/devel/release)):
  `Verify` now filters out chains through certain intermediates of one
  public certificate authority (CVE-2026-111943,
  [go.dev/issue/82345](https://go.dev/issue/82345)). It does not affect a
  private root such as this one. The fix is in the pinned 1.27.4.

Weighed:

- **Our own issuing code on the standard library, or an existing block.**
  Looked at on 2026-11-22; versions are the latest at that date.
  - *The library Talos signs with*
    ([siderolabs/crypto](https://github.com/siderolabs/crypto), MPL-2.0,
    v0.6.6 of 2026-11-02; this repository already compiles v0.6.5 through
    the Talos machinery). Its `NewCertificateFromCSR` verifies the
    request's signature and builds the certificate, but it copies the
    subject, the DNS names and the addresses from the request, takes the
    signature algorithm from the request, has no rule for the key type and
    does not stop at the CA's own end. v0.6.5 cannot put a URI into a
    certificate signed from a request; v0.6.6 can. It would replace the one
    signing call, about 30 to 50 lines, and every check below would stay
    ours. One vendor, one author in the last 90 days. That copying is what
    [CVE-2022-36103](https://github.com/advisories/GHSA-7hgc-php5-77qq)
    was: Talos's signer passed on the organization of a request, which
    carries roles, until the signer stripped it itself.
  - *An embedded step-ca*
    ([smallstep/certificates](https://github.com/smallstep/certificates),
    Apache-2.0, v0.30.2). A whole CA server with provisioners and a
    database of its own: 30 new modules in this repository's module graph,
    and four advisories since 2025, all in provisioner authorisation
    (CVE-2025-44005, CVE-2025-66406, CVE-2026-30836, CVE-2026-40097). Its
    builder alone (`go.step.sm/crypto/x509util`, 9 new modules) leaves the
    policy to a template we would write.
  - *cfssl* ([cloudflare/cfssl](https://github.com/cloudflare/cfssl),
    BSD-2-Clause, v1.7.2; 7 new modules). Its local signer copies the
    names from the request unless a profile and a whitelist say otherwise.
  - *SPIRE* ([spiffe/spire](https://github.com/spiffe/spire), Apache-2.0,
    v1.16.0). A server and an agent of its own beside ours, for one CA and
    two kinds of certificate. Its library `go-spiffe` reads and verifies
    identities and does not issue.
  - *What comparable projects do.* Each writes the issuing code itself on
    `crypto/x509`: the Kubernetes certificate signer
    (`pkg/controller/certificates/authority`), which Open Cluster
    Management relies on; k3s, through
    [rancher/dynamiclistener](https://github.com/rancher/dynamiclistener);
    Consul's built-in CA; Nomad; Teleport; SPIRE. Where it went wrong for
    them, it was in the rule above the signing call, never in the call:
    [CVE-2026-4740](https://github.com/advisories/GHSA-q4gv-pjmh-c735)
    (a renewal approved on a prefix of the name), CVE-2022-36103 above,
    and CVE-2021-27098 in SPIRE (a URI the caller was not entitled to).

  No block takes the rule from us: which request is accepted, for which
  identity, with which names. That rule is the part that failed elsewhere,
  and the signing call it sits on is short. So the code is our own, on the
  standard library, with no new module.
- **The key algorithm.** ECDSA P-256 against Ed25519 and RSA. All three
  work in TLS 1.3 with the standard library. P-256 is the one that every
  hardware module, cloud key service and inspecting proxy handles, which
  keeps the way open to a CA key that is not a file. RSA keys are large
  and slow to make.
- **One CA or two** (one for the hub's certificate, one for agents). Two
  would let an agent's trust in the hub survive a leak of the key that
  signs agents. They would also double what an operator guards, backs up
  and loses. One CA, with the two kinds of certificate told apart by
  purpose and name, and a test for each direction.
- **Where the key lives.** In the hub's database, in a file, or in a
  hardware module or key service.
  - In the database it would be in every backup and every copy of the
    store, readable by whoever reads those, and a restored old backup
    would bring an old key back.
  - A module or key service needs a module per platform or a dependency
    per vendor; nothing proven covers them all, and the first users run
    one binary on one machine.
  - A file is what the hub's other secrets already are: no setting takes
    a secret, only the path of a file that holds it. Unlike those, this
    file's mode is checked, because it is the one secret of the whole
    fleet.
- **The lifetime of an agent certificate.** Hours against days. Hours
  bound an unused copy tightly, but every hub outage longer than that
  costs each cluster a new join token, by hand. The binding below, not the
  lifetime, is what ends a certificate when the owner wants it ended.
- **What ties a certificate to an attach.** The cluster's identifier
  alone, against an added random value per attach. With the identifier
  alone a certificate from before a detach works again after the cluster
  is attached anew.

## Decision

- **One link CA**: an ECDSA P-256 key and a self-signed certificate valid
  for ten years, path length 0. It signs two kinds of end certificate and
  nothing else, with the standard library only.
- **The hub's link certificate**: server authentication only, the hub's
  names and addresses, valid 30 days. Its key is made in the hub's memory
  and never written; a hub makes a new one at every start.
- **An agent's certificate**: client authentication only, valid 7 days,
  an ECDSA P-256 key that the agent made. Its one name is the URI
  `minosd://cluster/<cluster>/binding/<binding>`.
- **The binding** is 128 random bits that the hub makes on each attach of
  a cluster and keeps in its record of the cluster. Renewal keeps it; a new
  attach replaces it; detach ends it.
- **The hub's records end a certificate, since nothing revokes one.** The
  hub checks a certificate's dates against its own clock on every call and
  compares its binding with the record's current one. A record without a
  binding matches no certificate.
- **The request decides nothing.** The hub takes the public key from it.
  The cluster and the binding come from the hub's records or from the
  certificate that authenticated a renewal. The hub knows the request it
  expects: it writes the signed part itself, from the cluster's identifier
  and the request's key, and signs only when the request is those bytes.
  The key and the signature are all an agent chooses.
- **An agent certificate has one form**, and the hub accepts no other,
  also from its own CA: the subject `CN=<cluster>` and the one URI as the
  bytes the hub writes, a signature as the only key usage, client
  authentication as the only purpose, basic constraints that say "not a
  CA", no extension beyond those and the authority key identifier, an
  ECDSA P-256 key, and dates at most 7 days and one minute apart. What the
  hub signs is read back against this before it is handed out.
- **The CA key is one file**, PKCS #8 in PEM, mode 0600, outside the
  database, with the CA certificate in a file beside it. Creating a CA
  never overwrites a file. The hub refuses a key file that is not a regular
  file, that belongs to another user than the hub's, or that has any mode
  bit for the group or for others. No function returns the key, and no
  error quotes the file.
- **The pin** in the attach material is the CA certificate.

## Consequences

- **A backup of the database holds nothing of the CA.** The CA files are
  backed up on their own, as carefully as the key is kept.
- **Losing the CA key means attaching every cluster again**: a new CA is a
  new pin. The clusters lose nothing. A copied key has the same remedy.
- **Replacing the CA** for any other reason costs the same until there is
  a procedure for carrying two pins.
- An agent that cannot reach the hub for more than seven days is attached
  again with a new join token. An agent is to renew after about a third of
  its certificate's life.
- A copy of an agent's key that renews beside the agent is ended by the
  binding, not by the dates.
- A database restored from an older backup brings back bindings that were
  ended since; the operator detaches those clusters again.
- A Kubernetes Secret volume does not pass the key file's check as it is
  (symbolic links, group mode bits). How the chart delivers the CA files is
  decided with the link's wiring.
- A hardware module or a key service can replace the file later without a
  new certificate format: the CA needs only a signer.
- Built: the package `internal/pki` and its tests. Not used by the hub
  yet: the link, the hub's settings for the CA files and the records that
  hold a binding come with the link. The details and the tests that hold
  each rule were in a design note, `docs/design/link-certificates.md`,
  removed on 2026-12-07 and kept in the git history.

Later (2026-11-23): the hub's link listener uses the CA. When the hub
creates it, which settings name its files and how the chart keeps them are
decided in [ADR-0037](0037-link-ca-on-the-data-volume.md). The package
gained `Identify`, which names the identity of a valid agent certificate
without asking whether its binding is current and lets nobody in: the
handshake uses it, and the answer to an agent whose binding has ended.

Later (2026-11-23): the handshake no longer demands a client certificate,
so that an agent can enrol; a certificate that is shown must still be an
agent certificate of this CA, and a connection without one reaches the
enrolment alone ([ADR-0038](0038-enrolment-and-sessions.md)). The hub now
signs agent certificates, at enrolment and at renewal.

Later (2026-11-23): a name of the server certificate is a DNS name whose
last label is not a number, decimal (all digits) or hexadecimal (`0x` and
hexadecimal digits), so that a numeric form such as `1.2.3`, `192.0.2.07`
or `0x7f.0x1`, which resolvers may read as an address, is never issued as
a name; an address goes in as an address. The hub's `link-public-address`
is held to the same rule when its settings are read
([the hub](../hub.md), "The agent link").
