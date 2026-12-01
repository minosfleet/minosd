# The link's certificates

The agent link is the connection an agent in a cluster opens to the hub
([ADR-0017](../adr/0017-agent-link.md)). Both ends prove who they are with
certificates of one certificate authority that the hub runs for this
purpose alone: the link CA ([ADR-0035](../adr/0035-link-ca.md)). This page
says what that CA signs, where its key lives, and what follows when the
key is lost or copied.

**Status.** *Built*: the package `internal/pki` and its tests, and the
hub's use of it: the link's listener, the enrolment that issues an agent's
first certificate and the renewal
([ADR-0038](../adr/0038-enrolment-and-sessions.md)), and the agent,
`minosd-agent`, which holds one ([ADR-0040](../adr/0040-agent-process.md)).

## What the CA signs

One CA, an ECDSA P-256 key with a self-signed certificate valid for ten
years. It signs end certificates only (path length 0), of two kinds:

| Certificate | For | Valid | Names | Key |
|---|---|---|---|---|
| the hub's link certificate | server authentication only | 30 days | the hub's DNS names and addresses | made by the hub, kept in memory, never written |
| an agent's certificate | client authentication only | 7 days | one URI, `minosd://cluster/<cluster>/binding/<binding>` | made by the agent in its cluster, never sent |

- **The binding** is 128 random bits that the hub makes each time a
  cluster is attached. It names that one attach. The hub's record of the
  cluster holds the current binding; attaching again replaces it, and
  detaching ends it.
- **A certificate request decides nothing.** The hub takes the public key
  from it. The cluster and the binding come from the hub's own records, or,
  at renewal, from the certificate that authenticated the call.
- **The hub knows the request it expects, to the byte.** From the
  cluster's identifier and the request's key it writes the signed part of
  the request itself: version 0, the subject `CN=<cluster>`, the key (ECDSA
  P-256), and one attribute that asks for one extension, a subject
  alternative name holding the URI `minosd://cluster/<cluster>`. A request
  is signed only when its signed part is exactly those bytes, the
  algorithm identifier beside it is the one encoding of ECDSA with
  SHA-256 (no parameters), and its signature is good. The key and the signature are
  all an agent chooses. A request with a second name of any kind, a second
  attribute, another version, or the same URI or subject spelled another
  way is refused, without a reason given. The fields the standard
  library's parser reads are checked as well, as a second layer; alone
  they would not be enough, because the parser does not show everything a
  request holds.
- **An agent certificate has exactly one form**, and the hub accepts no
  other, even when its own CA signed it:
  - the subject is `CN=<cluster>` and the subject alternative name is the
    one URI, both as the bytes the hub writes for that identity;
  - a signature is the only key usage and client authentication the only
    purpose;
  - basic constraints are present and say "not a CA";
  - there is no extension besides those four and the authority key
    identifier;
  - the key is ECDSA P-256;
  - the dates are at most 7 days and one minute apart (the minute covers
    a clock slightly behind the hub's).

  What the hub signed is read back against this form, the identity asked
  for and the request's key before it is handed out: a fault in issuing
  gives an error, not a certificate.
- **The hub's own certificate names hosts and addresses only.** A DNS name
  must be a host name of letters, digits and hyphens: no wildcard, no
  empty name, no final dot, no address written as a name. One bad name
  refuses the whole certificate.
- **The two kinds cannot stand in for each other.** An agent's certificate
  has no DNS name and is not valid for server authentication; the hub's is
  not valid for client authentication and carries no agent identity.
- **No certificate outlives the CA**, and the CA signs nothing once its
  own dates have ended.

## There is no revocation

An issued certificate cannot be taken back. Two things end it:

- **Its dates.** The hub checks them against its own clock every time it
  verifies a certificate, not only when a connection opens, because a
  connection can stay open for days.
- **The binding.** On every call the hub compares the binding in the
  certificate with the current binding in its record of that cluster. A
  certificate of a detached cluster, or of an attach that a later attach
  replaced, is refused at once, whatever its dates say. A record without a
  binding matches no certificate, and a record that cannot be read refuses
  the call.

The package gives the link one call for both, `VerifyAgent`: it takes the
certificate and a function that reads the cluster's current binding from
the hub's records, and returns an identity only when the certificate is
valid now and its binding is the current one. There is no exported way to
read an identity out of a certificate without that.

So a copy of an agent's key and certificate works for the hub only while
that attach is current and, if the copy cannot renew, for at most seven
days.

## Where the CA key is

- **In one file on the hub's machine**, as PKCS #8 in PEM, beside a second
  file with the CA certificate. The key file is created with mode 0600 and
  is never overwritten: creating a CA where either file exists is refused.
- **The hub refuses to start the CA from a key file that is not a regular
  file, that belongs to another user than the one the hub runs as, or
  that has any mode bit for the group or for others** (also a symbolic
  link; a directory). What this does not test is under "Stated limits".
  It also refuses a key that does not belong to the certificate, a
  certificate that is not a self-signed CA, and a CA outside its dates.
- **Not in the hub's database.** No table holds the key, any part of it,
  or the CA certificate. A backup of the database contains nothing of the
  CA. What the database holds of the link is the hub's records, with each
  cluster's current binding among them once the link is built.
- **Nowhere else.** No function returns the key. The package writes no
  log line, and no error of loading quotes the key file's content; a test
  holds the errors to that.
- **The hub's own link key** is made in memory at every start and is never
  written. Agents trust the CA, not that certificate, so a new one changes
  nothing for them.

The CA certificate is public. It is the pin that goes into the attach
material: an agent trusts the hub through it and through nothing else.

### What to back up, and what a restore brings back

Back the two CA files up separately from the database, to a place as
guarded as the key itself. A hub needs both the database and the CA files
to go on with the agents it had:

| Restored | Result |
|---|---|
| the database and the CA files | agents go on as before, apart from what the database is too old to know (below) |
| the CA files without the database | the hub knows no cluster and no binding: every agent is refused, and every cluster is attached again. The pin in the clusters stays right |
| the database without the CA files | see "When the key is lost" |

A database restored from an older backup brings back the bindings of that
time. A cluster that was detached after the backup is attached again in
the restored records, and a certificate issued under that binding works
again, with renewal, until someone detaches the cluster once more. After
such a restore, detach again what was detached since the backup.

### When the key is lost

**Every agent must be attached again.** A hub without the CA key cannot
issue or renew any certificate, and it cannot make its own link
certificate at its next start. A new CA has a new certificate, so the pin
in every cluster is wrong: each agent refuses the hub until its cluster is
attached again with new attach material and a new join token.

The clusters lose nothing. An agent that cannot reach its hub changes
nothing in its cluster; what the hub showed of the cluster is read again
after the new attach.

### When the key is copied

Whoever holds the key can:

- stand for the hub towards any agent that can be made to connect to
  them, and so receive what agents report (already reduced in the cluster
  to allowed values and digests) and the join token of a first contact;
- issue an agent certificate for any cluster whose identifier and current
  binding they know, and report false observations as that cluster.

The key gives no access to any cluster: the link carries no cluster
credential and has no call that commands an agent. The hub cannot notice
that a copy exists. The remedy is the same as for a lost key: a new CA,
and every cluster attached again.

## What is guarded, and by which test

The tests are in `internal/pki`. Each row was seen failing once with the
guard named in it removed and nothing else changed, except the two rows
marked "two guards": there each of the two refuses the input by itself,
and the test was seen failing with both removed.

| Someone tries to | What stops it | Test |
|---|---|---|
| use an agent certificate past its dates, or before them | the dates are checked against the hub's clock on every verification; the last instant is already outside | `TestVerifyAgentHoldsTheDates` |
| use a certificate of an earlier attach after the cluster was attached again or detached, or while the record cannot be read | `VerifyAgent` compares the binding with the record's and returns no identity otherwise; an empty or damaged record matches nothing | `TestVerifyAgentAsksTheRecord`, `TestACertificateOfOneBindingIsNotCurrentForAnother` |
| get a request signed that carries more than the parser shows: an `otherName`, a `registeredID` or a `directoryName` beside the URI, a second attribute, a second value in the attribute, the URI as `MINOSD://…` or with a final `#`, the subject in another string type, the name marked critical | the signed part of the request must be the bytes the hub expects | `TestRequestWithMoreThanTheParserShowsIsRefused`, `TestExpectedRequestIsWhatAnAgentSends` |
| get a certificate for cluster B with a request written for cluster A | two guards: the expected bytes are built for the cluster the hub signs for, and the parsed subject and URI are compared with it | `TestCSRForAnotherClusterRefused` |
| have the hub check a request for an identifier that is not one | the identifier's form is checked before the request is read | `TestCheckAgentRequestRefusesABadIdentifier` |
| receive a certificate that is not what was asked for, through a fault in issuing: a longer life, another subject, another name, another key | what was signed is read back and refused | `TestSignAgentHandsOutNothingButWhatItWasAskedFor` |
| present a certificate of the link CA that is not in the agent form: the URI spelled another way or with a second name beside it, another subject, an unknown extension, no basic constraints, a longer life, a key that is not P-256 | each is its own check of the form | `TestCertificateOutsideTheAgentFormIsRefused` |
| present a certificate of another authority, or one changed after signing | two guards: the library's verification against a pool that holds the link CA alone, and the check that the chain is the certificate and the link CA | `TestVerifyAgentRefusesWhatThisCADidNotSign` |
| use the hub's certificate as an agent's, or an agent's as the hub's | the purposes are separate, and an identity is read only from a certificate in the agent form | `TestIssueServer`, `TestSignAgentHappyPath`, `TestAgentIdentityRefusesWhatIsNotAnAgentCertificate` |
| get a certificate for the hub with a wildcard, an empty name or something that is no host name or address | names and addresses are checked before signing | `TestIssueServerRefusesWhatIsNotAName` |
| read the CA key through a file mode that lets others in | the hub refuses the file | `TestCreateAndLoadCA` |
| have the hub use a key file that another user owns | the owner must be the user the hub runs as | `TestLoadCARefusesAKeyFileOfAnotherUser` |
| put another file in the key's place between the check and the reading | the file that was opened must be the file that was looked at | `TestLoadCARefusesAKeyFileSwappedBeforeItIsOpened` |
| start the hub on a CA outside its dates, or on a CA certificate that another key signed | both are refused, each with its own answer | `TestLoadCARefusesACertificateItCannotStandOn` |
| learn the key from an error message, or feed the hub a file too large to be a key | errors of loading are fixed sentences that wrap no other error; a key file above 16 KiB is refused | `TestLoadCARefusesAKeyFileItCannotRead`, `TestCreateAndLoadCA` |
| make the hub fail by using a CA that was never made (a nil or empty value) | every method refuses; the pool of such a CA is empty, never the system's | `TestACAThatWasNotMadeRefuses` |

### Guards that stand behind another

These were removed one at a time as well, and no test failed, because
another guard refuses the same input. They are kept as a second
statement of the rule; no test proves each of them alone.

| Guard | What covers it |
|---|---|
| the checks of a request's parsed fields (version 0, one common name, one URI, no other name, one extension) | the comparison of the signed part's bytes: a request that passes it has exactly those fields. The reverse does not hold, which is why the bytes are compared. A request of version 2 was seen signed with both removed |
| the size limit of a request (4096 bytes) | a request in the expected form has about 250 to 380 bytes (247 to 379 were measured; the signature's length varies), so a larger one is refused by the comparison too. The limit bounds what the parser is given |
| the comparison of a request with its parser's own copy | the parser refuses trailing bytes itself |
| the check that a verified chain is the certificate and the CA, with nothing between, and the library's verification | each other (the row "two guards" above). For a certificate under an intermediate there is a third: the verification is given no intermediate certificates, and the CA has path length 0 |
| the refusal of a key path that is not a regular file before it is opened | for a symbolic link, the comparison of the opened file with the path (a symbolic link was seen accepted with both removed); for a directory, the type check after opening |
| "the CA signs end certificates only" | `TestCAHasNoIntermediates` reads the path length of the CA certificate; that a certificate under an intermediate is refused is the row above |

## Stated limits

- **A client without a certificate completes the handshake.** It reaches
  the enrolment and nothing else; a certificate that is shown must still
  be an agent certificate of this CA
  ([ADR-0038](../adr/0038-enrolment-and-sessions.md)).
- **Renewal is not counted or recorded.** The hub signs a renewal for
  whoever holds a certificate of the active binding, as often as asked.
- **The key is a file.** There is no hardware module and no key service
  behind it; whoever can read the hub's files as the hub's user has the
  key.
- **Of the key file's protection, only the nine mode bits and the owner
  are tested.** Not tested:
  - access control lists: a file with mode 0600 and an entry that lets
    another user read it is accepted;
  - extended attributes;
  - other hard links to the same file;
  - the directories above it: who may write them, and symbolic links in
    them. A symbolic link is refused only as the last component of the
    path.

  Keep the directory to the hub's user (mode 0700).
- **The owner is compared with the user the hub runs as**, root included:
  a hub that runs as root refuses a key file of any other user. On a
  system that is not Unix the package has no way to read an owner and
  accepts no key file; the hub is not released for such a system.
- **A Kubernetes Secret volume does not pass as it is.** Its files are
  symbolic links, a volume readable through a pod's group has group
  bits set, and its files belong to root while the chart runs the hub as
  another user. Each of the three is refused. How the chart gives the hub its CA files is
  *not decided*.
- **Replacing the CA** means a new pin in every cluster, so every cluster
  is attached again. There is no procedure yet that moves a fleet from one
  CA to the next without that.
- **An agent that is away for longer than its certificate lives** (seven
  days) cannot renew and is attached again with a new join token.
- **A copy of an agent's key that renews beside the agent** is not ended
  by the certificate's dates: each renewal gives it seven more days. The
  binding ends it, when the owner detaches the cluster or attaches it
  again. How the hub notices two holders belongs to the link.
- **Several hub processes** each make their own link key from the same CA
  files. That is the only form in which the key is shared.
