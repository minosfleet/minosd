// Package store is what the hub keeps, behind one interface for every
// database it can run on: SQLite by default, PostgreSQL for high
// availability. A dialect lives in its own package (store/sqlite,
// store/postgres) and must pass the suite in store/storetest.
//
// The hub keeps only three kinds of data: a delivery copy of configuration
// handed to it, a cache that can be read again from the clusters, and what
// belongs to the hub itself. Every table is named with its class in the table
// table_classes, and a table that is not fails CheckTableClasses.
//
// Secrets are kept as SHA-256 hashes only (SecretHash): a session, a token
// and a join token are random values of 256 bits, shown once.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"
)

var (
	// ErrNotFound: the row asked for does not exist.
	ErrNotFound = errors.New("store: not found")
	// ErrConflict: the write would break a uniqueness rule.
	ErrConflict = errors.New("store: conflict")
)

// NewerSchema is the error of a start on a database that a newer version
// migrated: it has the schema has, and this version knows none past knows.
func NewerSchema(has, knows int64) error {
	return fmt.Errorf("the database belongs to a newer version of minosd (its schema is %d, this version knows %d): start that version or a newer one, or restore the backup made before the upgrade. Nothing was changed", has, knows)
}

// Store is one database of the hub.
type Store interface {
	// Read runs fn on one consistent view of the database. fn must not
	// write: a dialect refuses a write made here.
	Read(ctx context.Context, fn func(Queries) error) error

	// Write runs fn in one transaction, committed when fn returns nil and
	// rolled back otherwise. Writes do not overlap: a second Write waits for
	// the first.
	Write(ctx context.Context, fn func(Queries) error) error

	// Ping reports whether the database answers. It must not wait for a
	// write in progress: the hub's readiness probe calls it.
	Ping(ctx context.Context) error

	// TableClasses returns the class of every table, as the database
	// records it.
	TableClasses(ctx context.Context) ([]TableClass, error)

	// Tables returns the names of all tables that exist.
	Tables(ctx context.Context) ([]string, error)

	Close() error
}

// WriteObserver is told the times of every write: how long it waited for
// the one writer, and how long its transaction held the writer until the
// commit returned. It is called on the writing goroutine and must be quick.
type WriteObserver interface {
	WriterWaited(time.Duration)
	Committed(time.Duration)
}

// The classes a table may have.
const (
	ClassDeliveryCopy = "delivery copy"
	ClassCache        = "cache"
	ClassOwned        = "minosd-owned"
)

// CheckTableClasses fails when a table exists that is not marked with one of
// the three classes, or when a mark names a table that does not exist. The
// hub runs it at start, and the schema test of each dialect runs it too.
func CheckTableClasses(ctx context.Context, s Store) error {
	tables, err := s.Tables(ctx)
	if err != nil {
		return err
	}
	classes, err := s.TableClasses(ctx)
	if err != nil {
		return err
	}
	marked := map[string]string{}
	for _, c := range classes {
		marked[c.Name] = c.Class
	}
	var problems []string
	for _, t := range tables {
		class, ok := marked[t]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("table %q has no class", t))
		case class != ClassDeliveryCopy && class != ClassCache && class != ClassOwned:
			problems = append(problems, fmt.Sprintf("table %q has the unknown class %q", t, class))
		}
		delete(marked, t)
	}
	for name := range marked {
		problems = append(problems, fmt.Sprintf("a class is recorded for %q, which is no table", name))
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return fmt.Errorf("store: every table must be marked %q, %q or %q: %v", ClassDeliveryCopy, ClassCache, ClassOwned, problems)
	}
	return nil
}

// Micros renders a time as the store keeps it: whole microseconds since
// 1970-01-01 UTC.
func Micros(t time.Time) int64 { return t.UnixMicro() }

// Time is the reverse of Micros.
func Time(us int64) time.Time { return time.UnixMicro(us).UTC() }

// NullMicros renders an optional time.
func NullMicros(t *time.Time) sql.NullInt64 {
	if t == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: Micros(*t), Valid: true}
}

// NullTime is the reverse of NullMicros.
func NullTime(us sql.NullInt64) *time.Time {
	if !us.Valid {
		return nil
	}
	t := Time(us.Int64)
	return &t
}

// NullString renders an optional string.
func NullString(s *string) sql.NullString {
	if s == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: *s, Valid: true}
}

// StringPtr is the reverse of NullString.
func StringPtr(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	return &s.String
}

// ---------------------------------------------------------------------------
// Rows. A row has the shape of its table in every dialect.

type TableClass struct {
	Name  string
	Class string
	Note  string
}

type Cluster struct {
	ID              string
	Name            string
	Description     sql.NullString
	Labels          sql.NullString // a JSON object
	Etag            string
	CreatedAt       int64
	AttachmentState string
	AttachedAt      sql.NullInt64
	// ApplySetting is the owner's setting through the API: ApplyReport or
	// ApplyOnRequest. InsertCluster leaves it at its default, report;
	// SetClusterApply writes it.
	ApplySetting string
	// AgentMode is the agent's mode as its last Hello said it: AgentObserve
	// or AgentManage. Written by the link only (SetClusterAgentMode).
	AgentMode string
	// AgentChooses says that the agent's last Hello said it takes an apply
	// request limited to chosen machines. Written with AgentMode.
	AgentChooses bool
	// AgentLayersEpoch is the session epoch in whose Hello the agent said
	// it compares and applies an intent's targeted layers, in either mode;
	// 0 when its last Hello did not. The agent takes layers only while it
	// is the epoch of the cluster's active session. Written with AgentMode.
	AgentLayersEpoch int64
	// AgentRemovalsEpoch, AgentIntentWholeEpoch and AgentApplyReadsEpoch are
	// of the old forms of an intent: nothing writes or reads them since
	// 0.2.0-alpha.23.
	AgentRemovalsEpoch int64
	// AgentBatchesEpoch is the same for an apply request's workers in
	// batches. Written with AgentMode.
	AgentBatchesEpoch int64
	// AgentUpgrades says that a Hello said, in the manage mode, that the
	// agent runs upgrade requests; AgentUpgradesEpoch (below) is the
	// session it said it in, which is what the hub reads. Written by the
	// link at every Hello (SetClusterAgentUpgrades).
	AgentUpgrades bool
	// AgentUpgradesEpoch is the session epoch in whose Hello the agent
	// said, in the manage mode, that it runs upgrade requests; 0 when its
	// last Hello through a hub that records it did not. The agent runs them
	// only while it is the epoch of the cluster's active session.
	AgentUpgradesEpoch int64
	// AgentUpgradeSchematicEpoch is the session epoch in whose Hello the
	// agent said, with that it runs upgrade requests, that it takes a
	// request's named schematic; 0 when its last Hello did not. Written
	// with AgentUpgradesEpoch; the hub takes the word only while it is the
	// epoch of the cluster's session.
	AgentUpgradeSchematicEpoch int64
	// AgentUpgradeKubernetesEpoch is the session epoch in whose Hello the
	// agent said, with that it runs upgrade requests, that it runs those of
	// kind kubernetes; 0 when its last Hello did not. Written with
	// AgentUpgradesEpoch; the hub takes and offers a request of kind
	// kubernetes only while it is the epoch of the cluster's session.
	AgentUpgradeKubernetesEpoch int64
	// AgentUpgradeStepsEpoch is the session epoch in whose Hello the agent
	// said, with that it runs upgrade requests, that it runs them in steps
	// (a pause after each step, a pause asked while running, a run of the
	// rest without pauses); 0 when its last Hello did not. Written with
	// AgentUpgradesEpoch; the hub takes and offers a request in steps, and
	// takes a pause or a run without pauses, only while it is the epoch of
	// the cluster's session.
	AgentUpgradeStepsEpoch int64
	// AgentUpgradeDrainHoldsEpoch is the session epoch in whose Hello the
	// agent said, with that it runs upgrades in steps, that a held drain
	// pauses its run with the pods named and that it deletes the pods a
	// resume picks; 0 when its last Hello did not. The hub takes picks
	// only while it is the epoch of the cluster's session.
	AgentUpgradeDrainHoldsEpoch int64
	// AgentConfigImportEpoch is the session epoch in whose Hello the agent
	// said it reads config imports; 0 when its last Hello did not. The hub
	// offers an import only while it is the epoch of the cluster's session.
	// Written by the link at every Hello (SetClusterAgentConfigImport).
	AgentConfigImportEpoch int64
	// AgentConfigImport is the owner's setting for config imports as that
	// Hello said it: ConfigImportAllowed or ConfigImportForbidden; "" when
	// it said none. Written with AgentConfigImportEpoch.
	AgentConfigImport     string
	AgentIntentWholeEpoch int64
	AgentApplyReadsEpoch  int64
	// AgentIntentMatchEpoch is the session epoch in whose Hello the agent
	// said it matches a layer that names its machine by keys; 0 when its
	// last Hello did not (SetClusterAgentIntentMatch).
	AgentIntentMatchEpoch int64
	// AgentIntentSettingsEpoch is the session epoch in whose Hello the
	// agent said it builds an intent of the settings form; 0 when its last
	// Hello did not (SetClusterAgentIntentSettings).
	AgentIntentSettingsEpoch int64
	// AgentIntentMembersEpoch is the session epoch in whose Hello the
	// agent said it matches the members of an intent; 0 when its last
	// Hello did not (SetClusterAgentIntentMembers).
	AgentIntentMembersEpoch int64
	// AgentKubeCa names the Kubernetes cluster the record's agent is in, as
	// clusterca.Join writes it; "" when no agent said it
	// (SetClusterAgentKubeCA).
	AgentKubeCa string
	// AgentUpgradeChecksEpoch is the session epoch in whose Hello the
	// agent said, with its upgrade requests, that it answers checks of
	// upgrades and takes accepted findings; 0 for none. Written with
	// AgentUpgradesEpoch.
	AgentUpgradeChecksEpoch int64
}

// The values of Cluster.ApplySetting and Cluster.AgentMode.
const (
	ApplyReport    = "report"
	ApplyOnRequest = "onRequest"
	AgentObserve   = "observe"
	AgentManage    = "manage"
)

// ApplyRequest is an owner's request that a cluster's agent apply a
// version of the cluster's intent. Machines is JSON of the per-machine
// progress the agent reported, states and reasons from closed lists only.
type ApplyRequest struct {
	ID              string
	ClusterID       string
	IntentVersion   int64
	IntentDigest    string
	State           string
	Reason          sql.NullString
	CancelRequested bool
	RequestedByKind string
	RequestedByID   sql.NullString
	CanceledByKind  sql.NullString
	CanceledByID    sql.NullString
	CreatedAt       int64
	UpdatedAt       int64
	SentAt          sql.NullInt64
	StartedAt       sql.NullInt64
	EndedAt         sql.NullInt64
	HeardAt         sql.NullInt64
	// SentEpoch is the session the request was offered in; AgentEnded
	// says that the agent reported the run's end.
	SentEpoch  sql.NullInt64
	AgentEnded bool
	Machines   string
	// ChosenMachines is JSON of the addresses the request is limited to, in
	// the order the caller named them; NULL for every machine.
	ChosenMachines sql.NullString
	// PathsBefore is of requests before 0.2.0-alpha.23 (what the machines
	// had at the intent's paths, JSON); nothing reads it.
	PathsBefore sql.NullString
	// WorkersAtOnce is how many workers go at once after the first, as the
	// caller wrote it ("5", "10%"); NULL for one at a time.
	WorkersAtOnce sql.NullString
	// AcknowledgedWarnings is JSON of the warnings the request
	// acknowledged, words of livelist's closed list; NULL for none.
	AcknowledgedWarnings sql.NullString
	// Shown is JSON of what the request was judged on: each
	// machine's address to the digest of the differences its comparison
	// named (intent.ShownDigest); NULL for a request of patches, which
	// 0.2.0-alpha.22 was the last to make.
	Shown sql.NullString
	// ConfigImportID and BoundReads are of requests before 0.2.0-alpha.23:
	// the config import the request was asked with, and the read of each
	// machine it was bound to (JSON). NULL for every other.
	ConfigImportID sql.NullString
	BoundReads     sql.NullString
	// ShownValues is JSON of each machine's address to the digest of the
	// values it was compared with when the request was made
	// (IntentReport.ValuesDigest); NULL for none.
	ShownValues sql.NullString
}

// ApplyRequestHead is what a list of requests is filtered, sorted and cut
// by. It is a few bytes, where the machines of a request with their logs are
// hundreds of kilobytes for a large cluster: a list reads those of its page
// only.
type ApplyRequestHead struct {
	ID        string
	ClusterID string
	State     string
	CreatedAt int64
	SentAt    sql.NullInt64
	HeardAt   sql.NullInt64
}

// ApplyRequestsKept is how many requests of a cluster the store keeps: a
// new one deletes the oldest ended ones beyond it.
const ApplyRequestsKept = 100

// AgentImage is what the agent of a cluster said of itself in its last
// Hello: the image of its own container (only in the manage mode; NULL for
// none) and the session epoch in whose Hello it said that it takes an
// agent update (0 for none). A cache: said again at every Hello.
type AgentImage struct {
	ClusterID    string
	Image        sql.NullString
	UpdatesEpoch int64
	SaidAt       int64
}

// ConfigImport is a config import of a cluster (cache): the machines'
// configurations its agent read on an operator's request, after Talos's
// own redaction. Reading holds the values (JSON) only while the import is
// ready, and at most ConfigImportValuesFor after ReadAt; a list reads none.
type ConfigImport struct {
	ID              string
	ClusterID       string
	State           string
	Failure         sql.NullString
	MachineIds      sql.NullString // JSON list of the machines asked for; NULL for every machine
	Machines        string         // JSON: each machine asked for and whether it was read
	RequestedByKind string
	RequestedByID   sql.NullString
	CreatedAt       int64
	ReadAt          sql.NullInt64
	ExpiresAt       sql.NullInt64
	Reading         sql.NullString
	SentEpoch       int64
	Contract        string // the Talos line the settings are read against; "" for the agent's choice
}

// ConfigImportValuesFor is how long, in seconds, the hub keeps the values
// of a config import after the read; ConfigImportsKept how many imports a
// cluster keeps.
const (
	ConfigImportValuesFor = 3600
	ConfigImportsKept     = 20
)

// The values of Cluster.AgentConfigImport besides "".
const (
	ConfigImportAllowed   = "allowed"
	ConfigImportForbidden = "forbidden"
)

// AgentUpdate is an owner's request that a cluster's agent change the
// image of its own container to the hub's manage image. States and reasons
// are words of closed lists; the images are public.
type AgentUpdate struct {
	ID              string
	ClusterID       string
	FromImage       string
	ToImage         string
	State           string
	Reason          sql.NullString
	RequestedByKind string
	RequestedByID   sql.NullString
	CreatedAt       int64
	UpdatedAt       int64
	SentAt          sql.NullInt64
	// SentEpoch is the session the update was offered in.
	SentEpoch sql.NullInt64
	// PatchedAt is when the agent said it changed its Deployment.
	PatchedAt sql.NullInt64
	EndedAt   sql.NullInt64
}

// AgentUpdatesKept is how many agent updates of a cluster the store keeps:
// a new one deletes the oldest ended ones beyond it.
const AgentUpdatesKept = 100

// UpgradeRequest is an owner's request that a cluster's agent upgrade Talos
// or Kubernetes (Kind) on its machines to a version (minosd-owned job
// history). States and
// reasons are words of closed lists; versions are public. Machines is the
// progress the agent reported, as JSON; "[]" until it reports.
type UpgradeRequest struct {
	ID        string
	ClusterID string
	Kind      string
	ToVersion string
	// AllowPreRelease says the request allowed a pre-release ToVersion.
	AllowPreRelease bool
	// ChosenMachines is JSON of the addresses the request is limited to, in
	// the order the caller named them; NULL for every machine.
	ChosenMachines sql.NullString
	// WorkersAtOnce is as an apply request's; NULL for one at a time.
	WorkersAtOnce         sql.NullString
	Drain                 bool
	DrainTimeoutSeconds   int64
	PauseAfterFirstWorker bool
	AllowTwoControlPlanes bool
	State                 string
	Reason                sql.NullString
	CancelRequested       bool
	RequestedByKind       string
	RequestedByID         sql.NullString
	CanceledByKind        sql.NullString
	CanceledByID          sql.NullString
	CreatedAt             int64
	UpdatedAt             int64
	SentAt                sql.NullInt64
	SentEpoch             sql.NullInt64
	StartedAt             sql.NullInt64
	HeardAt               sql.NullInt64
	EndedAt               sql.NullInt64
	Machines              string
	// ResumeAsked says that a caller resumed the paused request and the
	// agent has not yet said that it went on: the reply of its poll
	// carries the resume while it is true.
	ResumeAsked bool
	// AgentEnded says that the agent reported the end of the run.
	AgentEnded bool
	// CancelAt is when a caller asked to cancel the request.
	CancelAt sql.NullInt64
	// FrozenMachines, for a request of every machine, is the JSON list of
	// the addresses of the machines of the cluster's view when the request
	// was first given to an agent: the request is offered and judged as a
	// request of those machines. NULL for a request of chosen machines and
	// for one not given yet.
	FrozenMachines sql.NullString
	// Resumed says that a caller resumed the request's pause after its
	// first worker: a session that takes the request over is told so.
	Resumed bool
	// TakeoverSent says that the request was given again to the session
	// SentEpoch names (a takeover), which has not reported it yet: its
	// polls are given it again until it does.
	TakeoverSent bool
	// PauseHeld says that the request was taken over while paused and no
	// caller resumed it since: it stays paused, and a report that shows a
	// machine moved is refused.
	PauseHeld bool
	// Schematic is the image factory schematic the request named for every
	// chosen machine's installer, 64 lowercase hex digits; NULL for each
	// machine's own.
	Schematic sql.NullString
	// SchematicOverride says that the caller acknowledged that Schematic
	// may change the extensions of machines whose own schematic differs.
	SchematicOverride bool
	// Revision is the highest report number the hub took of the request
	// from the session SentEpoch names: a report whose number is not
	// higher changes nothing. 0 for none, and for an agent that does not
	// number its reports; a takeover sets it back to 0.
	Revision int64
	// RefusedBecause is the agent's word for a request it refused before
	// any machine changed; NULL for none.
	RefusedBecause sql.NullString
	// PauseAfterEachStep says that the request runs in steps: the agent
	// pauses after each step, and a resume lets exactly one more run. Set
	// when the request was made so, or since a caller paused it; a run
	// without pauses clears it.
	PauseAfterEachStep bool
	// WithoutPauses says that a caller ran the rest of the request without
	// pauses: the agent pauses no more, after its first worker included.
	WithoutPauses bool
	// NextMachine and NextPart name the step a paused request waits before,
	// as the agent said in its paused report: the address of one of the
	// request's machines, and machine, controlPlaneImages or kubelet. NULL
	// when the agent named none. The resume names it back.
	NextMachine sql.NullString
	NextPart    sql.NullString
	// Manifests is the step of a request of kind kubernetes that syncs the
	// cluster's bootstrap manifests, as its agent last reported it: JSON
	// {state, reason?, machine?, startedAt?, endedAt?} of closed-list
	// words, a control plane's address and times. NULL for a request of
	// kind talos, or before the agent reported the step. Nothing of a
	// manifest is kept.
	Manifests sql.NullString
	// HandedOverEpoch is the session number of the agent that handed the
	// request over at a step's boundary (a standby pod takes it over
	// before a step on the machine the agent ran on); while it equals
	// SentEpoch the next session is given the request at once. NULL for
	// none.
	HandedOverEpoch sql.NullInt64
	// PausedFor is why a paused request paused, as its agent said:
	// firstWorker, step or drainHeld; NULL when not said.
	PausedFor sql.NullString
	// PodDeletions is JSON of every pod a caller picked to delete past its
	// disruption budgets: machine, namespace, pod, its UID, who and when;
	// NULL for none.
	PodDeletions sql.NullString
	// ResumePicks is JSON of the picks of the resume the agent has not yet
	// said it took: namespace, pod and UID; NULL for none.
	ResumePicks sql.NullString
	// PausedAt is when the hub first took the report of the pause the
	// request is in; NULL while it is not paused.
	PausedAt sql.NullInt64
	// AcceptedFindings is JSON of the names of what the version removes and
	// the cluster uses that the caller accepted; "[]" for none.
	AcceptedFindings string
	// LeaveManifests says that the request ends without the sync of the
	// bootstrap manifests.
	LeaveManifests bool
}

// UpgradeCheck is a check of an upgrade before a request for it (cache).
// Answer is JSON of what the agent said, names of closed lists and of
// objects; NULL before it, and at most UpgradeCheckValuesFor after
// CheckedAt.
type UpgradeCheck struct {
	ID              string
	ClusterID       string
	Kind            string
	ToVersion       string
	AllowPreRelease bool
	ChosenMachines  sql.NullString // JSON list of the addresses of the machines checked; NULL for every machine
	State           string
	Failure         sql.NullString
	RequestedByKind string
	RequestedByID   sql.NullString
	CreatedAt       int64
	CheckedAt       sql.NullInt64
	ExpiresAt       sql.NullInt64
	Answer          sql.NullString
	SentEpoch       int64
}

// UpgradeCheckValuesFor is how long, in seconds, the hub keeps the answer
// of a check; UpgradeChecksKept how many checks a cluster keeps.
const (
	UpgradeCheckValuesFor = 3600
	UpgradeChecksKept     = 20
)

// UpgradeRequestHead is what a list of upgrade requests is filtered, sorted
// and cut by, as ApplyRequestHead: the columns its state at a moment follows
// from, without the machines and their logs.
type UpgradeRequestHead struct {
	ID                  string
	ClusterID           string
	State               string
	CreatedAt           int64
	UpdatedAt           int64
	SentAt              sql.NullInt64
	HeardAt             sql.NullInt64
	ResumeAsked         bool
	CancelRequested     bool
	CancelAt            sql.NullInt64
	DrainTimeoutSeconds int64
}

// Head is the head of a request read whole.
func (r UpgradeRequest) Head() UpgradeRequestHead {
	return UpgradeRequestHead{
		ID: r.ID, ClusterID: r.ClusterID, State: r.State, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, SentAt: r.SentAt, HeardAt: r.HeardAt,
		ResumeAsked: r.ResumeAsked, CancelRequested: r.CancelRequested, CancelAt: r.CancelAt, DrainTimeoutSeconds: r.DrainTimeoutSeconds,
	}
}

// UpgradeRequestsKept is how many upgrade requests of a cluster the store
// keeps: a new one deletes the oldest ended ones beyond it.
const UpgradeRequestsKept = 100

type JoinToken struct {
	ID         string
	ClusterID  string
	SecretHash string
	State      string
	ExpiresAt  int64
	CreatedAt  int64
	UsedAt     sql.NullInt64
}

// AttachLink is a one-time link that serves the agent's manifest of a
// cluster once (minosd-owned). The hub keeps the hash of its value only.
type AttachLink struct {
	ID            string
	ClusterID     string
	SecretHash    string
	State         string
	ExpiresAt     int64
	CreatedAt     int64
	CreatedByKind string
	CreatedByID   sql.NullString
	UsedAt        sql.NullInt64
	// JoinTokenID is the join token the one fetch issued.
	JoinTokenID sql.NullString
	// DeniedFetches counts the refused fetches recorded in the audit log.
	DeniedFetches int64
	// ClaimKey is the ed25519 public key (base64) of the run of the
	// attach line that claimed the link; ClaimedAt, ClaimHost and
	// ClaimSource when, the host name it gave and the address it came
	// from. Null until a run claims it.
	ClaimKey    sql.NullString
	ClaimedAt   sql.NullInt64
	ClaimHost   sql.NullString
	ClaimSource sql.NullString
	// Progress is the JSON list of the steps the run reported.
	Progress sql.NullString
}

// AttachClaim is a run's claim of an attach link.
type AttachClaim struct {
	Key       string
	ClaimedAt int64
	Host      string
	Source    string
}

// ClusterObserved is the cached part of a cluster: what its agent reported.
type ClusterObserved struct {
	ClusterID    string
	LastSeenAt   sql.NullInt64
	AgentVersion sql.NullString
	Observed     sql.NullString // JSON
}

// ClusterReadFailure is an agent's word that it cannot read its cluster
// (cache): the reason, a word of the link's closed list, when the hub first
// heard it after the last snapshot and when it last heard it, in
// microseconds. The agent's next snapshot deletes it.
type ClusterReadFailure struct {
	ClusterID string
	Reason    string
	Since     int64
	HeardAt   int64
}

// IntentMatch is which machine a layer that names its machine by keys
// matches, as the agent last said it (cache): for the keys whose digest is
// KeysDigest, a state (IntentMatchMatched and the others), Machines as a
// JSON array of the addresses of the machines that have every key (one
// when matched or of another role, each when several, none otherwise), and when the hub took
// it, in microseconds. Never a key.
type IntentMatch struct {
	LayerID    string
	ClusterID  string
	KeysDigest string
	State      string
	Machines   string
	HeardAt    int64
}

// IntentMemberMatch is what the agent last said of a member of the
// cluster's intent (a cache): as IntentMatch, by the member's id.
type IntentMemberMatch struct {
	ClusterID  string
	MemberID   string
	KeysDigest string
	State      string
	Machines   string
	HeardAt    int64
}

// The values of IntentMatch.State.
const (
	IntentMatchMatched = "matched"
	IntentMatchNone    = "none"
	IntentMatchSeveral = "several"
	IntentMatchUnread  = "unread"
	// IntentMatchOtherRole: the one machine that has the keys is not of
	// the role the layer says; Machines holds it.
	IntentMatchOtherRole = "otherRole"
	// IntentMatchAgentOutdated: the layer says a role and the agent
	// matches keys only; the hub keeps it, no agent says it. Machines is
	// empty.
	IntentMatchAgentOutdated = "agentOutdated"
)

// ClusterIntent is the intent an owner declared for a cluster through the
// API (minosd-owned): Talos patches, refused before they are kept when they
// carry a form of a secret the hub recognises (package intent). The hub
// cannot prove that free text holds no secret; only operators and admins of
// the cluster read the text.
type ClusterIntent struct {
	ClusterID   string
	ID          string
	Patches     string
	Version     int64
	Digest      string
	SavedByKind string
	SavedByID   sql.NullString
	SavedAt     int64
	CreatedAt   int64
	Etag        string
	// Removals are the fields the text removes, as JSON
	// (intent.RemovalsJSON); "" for none. Only the revert of an apply
	// writes them; a write of the text drops them.
	Removals string
	// Form is how the text and layers are read: "settings", or an old
	// form an earlier release wrote ("patches", "whole"), which this one
	// only shows and deletes.
	Form string
	// MachineIds are the machines the intent covers, as a JSON list of
	// ids; NULL for one that covers none, and for the patches form.
	MachineIds sql.NullString
	// Contract is the version contract of the base an intent of the
	// settings form is a difference from, as "1.14"; "" for the other
	// forms.
	Contract string
	// Members are the machines an intent of the settings form is of, named
	// by keys, as JSON (IntentMembersJSON): "[]" for none.
	Members string
	// CoversBy says how the machines a version covers are read: CoversImport
	// (MachineIds) or CoversMatch (the machines its members are matched to,
	// read when asked); any other value covers none.
	CoversBy string
}

// The values of ClusterIntent.CoversBy.
const (
	CoversImport = "import"
	CoversMatch  = "match"
)

// ClusterLead is who changes a cluster's configuration (minosd-owned): the
// hub, or an external writer named by the owner's label and its one token.
type ClusterLead struct {
	ClusterID string
	// LeadBy is LeadHub or LeadExternal.
	LeadBy string
	// State is LeadActive, or LeadPending while a move to an external
	// writer waits for its first version equal to the hub's.
	State string
	// Source is the owner's label of where the writer keeps the
	// configuration; "" for the hub.
	Source string
	// TokenID is the writer's token; "" for the hub. The token may be gone.
	TokenID       string
	ChangedByKind string
	ChangedByID   sql.NullString
	ChangedAt     int64
	Etag          string
	// OfferAt is when a pending lead's writer last sent a version that
	// differed from the hub's; 0 for no offer.
	OfferAt int64
	// OfferDifferences is how it differed: a JSON array of sentences.
	OfferDifferences string
	// OfferFingerprint is describe.Fingerprint of that version; "" for no
	// offer.
	OfferFingerprint string
	// TakenFingerprint is the offer a person took: the writer's next
	// version with this fingerprint moves the lead; "" for none.
	TakenFingerprint string
	// OfferReference is describe.Fingerprint of the hub's reference the
	// offer was compared with: a take holds only while it is the same.
	OfferReference string
}

// Who leads, and where a lead stands.
const (
	LeadHub      = "hub"
	LeadExternal = "external"
	LeadActive   = "active"
	LeadPending  = "pending"
)

// ClusterDescription is the description an owner saved for a cluster
// through the API (minosd-owned): the description file and the layer files
// it names, as written, refused before they are kept when one carries a
// form of a secret the hub recognises (package describe). Only operators
// and admins of the cluster read the files' text.
type ClusterDescription struct {
	ClusterID string
	ID        string
	// File is the path of the description file among Files.
	File string
	// Files is a JSON array of {"path", "text"}, in the order sent.
	Files       string
	Version     int64
	SavedByKind string
	SavedByID   sql.NullString
	SavedAt     int64
	CreatedAt   int64
	Etag        string
}

// IntentVersionsKept is how many versions of a cluster's intent the store
// keeps: the newest, the current one among them.
const IntentVersionsKept = 100

// IntentVersionsHeldKept is how many versions the store keeps beside those:
// the last ones an apply left a machine holding, and as many of the last an
// import read from the machines, whatever their age. A revert of the latest
// apply reads them, however many saves came between.
const IntentVersionsHeldKept = 2

// IntentVersion is one saved version of a cluster's intent (minosd-owned):
// a record of what the owner asked the hub for, written when the version is
// saved and never changed. It is not the cluster's configuration. A list
// reads it without Patches.
type IntentVersion struct {
	ClusterID   string
	Version     int64
	Patches     string
	Digest      string
	SavedByKind string
	SavedByID   sql.NullString
	SavedAt     int64
	// Layers are the targeted layers the intent had at this version, as
	// PutClusterIntent found them; a list reads none.
	Layers []IntentLayer
	// Removals are the text's removals at this version (JSON, "" for none);
	// a list reads none.
	Removals string
	// Form is the intent's form at this version: "patches", "whole" or
	// "settings".
	Form string
	// MachineIds are the machines the version covers (as on the intent);
	// a list reads none.
	MachineIds sql.NullString
	// Contract is the version's contract (as on the intent).
	Contract string
	// Members and CoversBy are the version's (as on the intent).
	Members  string
	CoversBy string
}

// IntentLayer is a targeted layer of a cluster's intent (minosd-owned):
// Talos patches that reach the machines of its target, held to the same
// rules as the intent's text. Target is the API's target as JSON. A kept
// version holds its layers in this form, as JSON with these names.
type IntentLayer struct {
	ID          string         `json:"id"`
	ClusterID   string         `json:"clusterId"`
	Target      string         `json:"target"`
	Patches     string         `json:"patches"`
	Position    int64          `json:"position"`
	SavedByKind string         `json:"savedByKind"`
	SavedByID   sql.NullString `json:"savedById"`
	SavedAt     int64          `json:"savedAt"`
	Etag        string         `json:"etag"`
	// Removals are the fields the layer removes (JSON, "" for none); its
	// Patches may then be empty. Only the revert of an apply writes them.
	Removals string `json:"removals,omitempty"`
}

// IntentLayersKept is how many targeted layers a cluster's intent holds at
// most; IntentLayerTextsMax how many bytes its layers' texts hold together
// (the intent's own text has its bound in the contract). With
// IntentVersionsKept they bound what a cluster's kept versions take.
const (
	IntentLayersKept    = 100
	IntentLayerTextsMax = 1 << 20
)

// IntentNotCompared is why the agent could not compare a machine with a
// version of its cluster's intent, and since when it says so. Reason is
// one of the API's, never a path or a value.
type IntentNotCompared struct {
	MachineID     string
	ClusterID     string
	IntentVersion int64
	Reason        string
	Since         int64
}

// IntentReport is how one machine stood against a version of its cluster's
// intent, as the agent last reported it (a cache, rebuilt by the agent's
// next comparison). Paths is JSON: the field paths of the intent with a
// state each, in the order of the intent; never a value of the machine.
type IntentReport struct {
	MachineID     string
	ClusterID     string
	IntentVersion int64
	IntentDigest  string
	TalosVersion  string
	ReportedAt    int64
	Paths         string
	// UnnamedExtra counts the paths a comparison of the whole form found
	// on the machine and not in the intent, and did not name.
	UnnamedExtra int64
	// Reached are the ids of the role and label layers a comparison of the
	// whole form said reached the machine, as a JSON list; "" otherwise.
	Reached string
	// ValuesDigest is the agent's keyed digest of what the machine held at
	// the paths that did not match; "" without one.
	ValuesDigest string
}

// Machine, ClusterDoc and Change are what an agent reported, kept as the
// JSON the API returns. Machines and cluster documents are a cache, read
// again from the cluster; changes are the hub's own history and are not.
type Machine struct {
	ID        string
	ClusterID string
	Doc       string
}

type ClusterDoc struct {
	ClusterID string
	Doc       string
}

// Lease says which process does a job that one of them does at a time, and
// until when by that process's own clock.
type Lease struct {
	Name      string
	Holder    string
	ExpiresAt int64
}

type Change struct {
	ID         string
	ClusterID  string
	ObservedAt int64
	Doc        string
}

// ChangeQuery asks for a part of a cluster's changes: ordered by the time
// they were observed (the newest first when NewestFirst) and then by id
// ascending, starting after the change at (AfterTime, AfterID) in that
// order, and at most Limit of them.
type ChangeQuery struct {
	NewestFirst bool
	AfterTime   int64
	AfterID     string
	Limit       int
}

// ChangesFromStart returns a query for the first max changes of a cluster in
// the given order.
func ChangesFromStart(newestFirst bool, max int) ChangeQuery {
	q := ChangeQuery{NewestFirst: newestFirst, AfterTime: math.MinInt64, Limit: max}
	if newestFirst {
		q.AfterTime = math.MaxInt64
	}
	return q
}

type User struct {
	ID           string
	Issuer       string
	Subject      string
	DisplayName  sql.NullString
	Email        sql.NullString
	Disabled     bool
	Etag         string
	CreatedAt    int64
	LastSignInAt sql.NullInt64
	// GroupsClaim is the state of the groups claim at the last sign-in
	// (present, absent, distributed, malformed); not valid before one.
	GroupsClaim sql.NullString
	// GroupsDropped counts the values of that claim that were left out.
	GroupsDropped int64
	// GroupsReadAt is when the groups were last read from the identity
	// provider: at a sign-in or through its refresh token. Not valid when
	// the hub believes no groups of the user.
	GroupsReadAt sql.NullInt64
}

// UserGroup is one group of a user's last sign-in.
type UserGroup struct {
	UserID    string
	GroupName string
}

type RoleBinding struct {
	ID          string
	SubjectKind string
	SubjectID   string
	Role        string
	Scope       string
	ClusterIds  string // a JSON array
	Etag        string
	CreatedAt   int64
	// ClusterLabels is a JSON object of labels, every one of which a
	// cluster must have, for scope labels; empty otherwise.
	ClusterLabels string
}

type Token struct {
	ID          string
	SecretHash  string
	Description string
	Role        string
	Scope       string
	ClusterIds  string // a JSON array
	ExpiresAt   int64
	CreatedAt   int64
	CreatedBy   string
	LastUsedAt  sql.NullInt64
	Kind        string // TokenKindAPI or TokenKindLogin
	// LimitedTo is what the token may do beyond its role and scope: ""
	// all its role allows, TokenLimitDescription only the description of
	// its one cluster.
	LimitedTo string
}

// TokenLimitDescription limits a token to the description of its one
// cluster: the writer of an external lead.
const TokenLimitDescription = "description"

// What issued a token.
const (
	// TokenKindAPI: a person, through the Tokens API.
	TokenKindAPI = "api"
	// TokenKindLogin: the hub, at the end of `minosctl login`; it stands for
	// the person who signed in, as a browser session does.
	TokenKindLogin = "login"
)

type Session struct {
	ID         string
	SecretHash string
	UserID     string
	CreatedAt  int64
	ExpiresAt  int64
	LastSeenAt int64
}

type AuditEvent struct {
	ID            string
	Time          int64
	ActorKind     string
	ActorID       sql.NullString
	SourceAddress sql.NullString
	UserAgent     sql.NullString
	Action        string
	ResourceType  sql.NullString
	ResourceID    sql.NullString
	RequestID     sql.NullString
	Outcome       string
	Status        int64
	Reason        sql.NullString
}

// AuditQuery asks for a part of the audit log: the entries with
// Since <= time < Until, ordered by time (the newest first when NewestFirst)
// and then by id ascending, starting after the entry at (AfterTime, AfterID)
// in that order, and at most Limit of them.
type AuditQuery struct {
	Since, Until int64
	NewestFirst  bool
	AfterTime    int64
	AfterID      string
	Limit        int
}

// AuditFromStart returns a query for the first max entries of the whole log
// in the given order.
func AuditFromStart(newestFirst bool, max int) AuditQuery {
	q := AuditQuery{Since: math.MinInt64, Until: math.MaxInt64, NewestFirst: newestFirst, AfterTime: math.MinInt64, Limit: max}
	if newestFirst {
		q.AfterTime = math.MaxInt64
	}
	return q
}

type Operation struct {
	ID         string
	Kind       string
	TargetType string
	TargetID   string
	State      string
	CreatedAt  int64
	UpdatedAt  int64
	Error      sql.NullString // JSON problem details
}

// The states of a binding of the agent link.
const (
	// LinkBindingPending: made by an attach; no certificate of it exists.
	LinkBindingPending = "pending"
	// LinkBindingActive: the join issued a certificate. The only state in
	// which the link serves a binding.
	LinkBindingActive = "active"
	// LinkBindingRevoked: detached, or replaced by a new attach. Final.
	LinkBindingRevoked = "revoked"
)

// The forms of a cluster's agent, which each binding records.
const (
	// LinkFormDeployment: one agent in a Kubernetes Deployment, with one
	// binding that is not revoked. Every binding made before the forms were
	// recorded is of this form.
	LinkFormDeployment = "deployment"
	// LinkFormTalosContainer: an agent in a container Talos runs, on every
	// control plane, each with a binding of its own.
	LinkFormTalosContainer = "talosContainer"
)

// Who made a binding.
const (
	// LinkBoundByAttach: the owner's attach, through its link or a join
	// token. Every binding of the form deployment.
	LinkBoundByAttach = "attach"
	// LinkBoundByOwner: the owner's call that binds one agent.
	LinkBoundByOwner = "owner"
	// LinkBoundBySibling: the agent that holds the cluster's term sent the
	// request of a new control plane's agent.
	LinkBoundBySibling = "sibling"
)

// LinkBinding is one agent of one cluster, as the agent link knows it: in
// the form deployment, one attach. The binding is the 128 random bits the
// agent's certificate carries; it is not a secret, and nothing here is.
type LinkBinding struct {
	Binding   string
	ClusterID string
	State     string
	CreatedAt int64
	RevokedAt sql.NullInt64
	// Form is LinkFormDeployment or LinkFormTalosContainer; it never
	// changes.
	Form string
	// BoundBy is one of the LinkBoundBy words; it never changes.
	BoundBy string
	// MachineID is the hub's id of the agent's machine (the id the
	// machines cache is keyed by); never set in the form deployment, not
	// set while the machine is not known, and never changed once set.
	MachineID sql.NullString
	// The agent's certificate, all public. KeyFingerprint is the current
	// key: the SHA-256 in lower-case hexadecimal of the public key of the
	// last certificate the hub issued for the binding. PrevKeyFingerprint
	// is the key before it, from the first renewal on. LastCert is that
	// certificate in PEM, and CertNotBefore and CertNotAfter its times in
	// Unix seconds. Only a binding of the form talosContainer has them, from
	// when it is made active; one of the form deployment never does. The
	// current key, the certificate and its times are all there or none is,
	// and a key recorded is never set back to none.
	KeyFingerprint     sql.NullString
	PrevKeyFingerprint sql.NullString
	LastCert           sql.NullString
	CertNotBefore      sql.NullInt64
	CertNotAfter       sql.NullInt64
	// FirstKeyFingerprint is the key of the first certificate the hub
	// issued for the binding, in the same form: set when the binding is
	// made active, the current key then, and never changed or set back to
	// none after, also when the binding is revoked. A binding has it when
	// it has a current key. For a binding made active before the store
	// kept it, it is the previous key the binding had then, or else its
	// current key.
	FirstKeyFingerprint sql.NullString
}

// IssuedCertificate is a certificate the hub issued for a binding, as the
// store keeps it: public. The store writes one only when Check passes.
type IssuedCertificate struct {
	// KeyFingerprint is the SHA-256, in lower-case hexadecimal, of its
	// public key (SubjectPublicKeyInfo).
	KeyFingerprint string
	// PEM is the certificate; never a private key.
	PEM string
	// NotBefore and NotAfter are its times, Unix seconds.
	NotBefore, NotAfter int64
}

// NewAgentBinding is a binding of the form talosContainer, as it is made.
type NewAgentBinding struct {
	Binding   string
	ClusterID string
	CreatedAt int64
	// BoundBy is one of the LinkBoundBy words.
	BoundBy   string
	MachineID sql.NullString
}

// LinkAgentStatus is what one agent said of itself when it was last heard.
// It is a cache: the agents say it again every 30 seconds.
type LinkAgentStatus struct {
	Binding string
	// HeardAt is when the hub last heard the agent, in Unix seconds.
	HeardAt int64
	// Mode is observe or manage, as the agent said it.
	Mode string
	// AgentVersion (1 to 64 bytes) and AgentImage (1 to 512 bytes) are as
	// the agent said them.
	AgentVersion string
	AgentImage   string
	// Ready is whether the agent said it is ready to take the term.
	Ready bool
}

// LinkSession is the epoch of the agent link of one cluster and whom the
// session of that epoch was granted to. Binding and Stream are both null
// when the epoch was ended by a revoked binding and no session was granted
// since. Whether the session is still live is not in the store: the session
// timer is in the memory of the hub process.
type LinkSession struct {
	ClusterID string
	Epoch     int64
	Binding   sql.NullString
	Stream    sql.NullString
}

// LinkView is where the view of a cluster stands on the agent link: its
// committed position, the generation of the digest key of its digests, and
// the snapshot that was published last.
type LinkView struct {
	ClusterID string
	// Binding is the binding whose agent published the view.
	Binding        string
	Stream         string
	Position       int64
	KeyGeneration  string
	Snapshot       string
	SnapshotAsOf   int64
	SnapshotChunks int64
	PublishedAt    int64
}

// LinkViewObjects is what the published snapshot holds of one machine, as
// the encoded message StoredObjects of the link's protocol. Machine is the
// address the machine was read at, or empty for what is of the cluster as a
// whole.
type LinkViewObjects struct {
	ClusterID string
	Machine   string
	Objects   []byte
}

// The reasons of a gap marker.
const (
	LinkGapNoPreviousView = "NoPreviousView"
	LinkGapViolation      = "Violation"
	LinkGapNewStream      = "NewStream"
	LinkGapKeyChanged     = "KeyChanged"
	LinkGapOverflow       = "Overflow"
	LinkGapOutOfOrder     = "OutOfOrder"
)

// LinkCA is the store's record of the hub's link CA: public, never the key.
type LinkCA struct {
	// Fingerprint is the SHA-256 of the certificate's DER, in lower-case
	// hexadecimal.
	Fingerprint string
	// Certificate is the certificate in PEM, or empty when the record was
	// made before the store kept it.
	Certificate string
}

// LinkGapsKept is how many gap markers the store keeps of one cluster: the
// write of a marker deletes the older ones in the same transaction. The
// store's trigger refuses any other delete of a marker of a cluster that
// exists, with the same number.
const LinkGapsKept = 1000

// LinkGap is a gap marker: the view of a cluster went from one position to
// another by a snapshot, and why. FromStream and FromPosition are null when
// there was no view before, and only then is the reason NoPreviousView.
type LinkGap struct {
	ID           int64 // set by the store
	ClusterID    string
	Binding      string
	FromStream   sql.NullString
	FromPosition sql.NullInt64
	Stream       string
	Position     int64
	Reason       string
	At           int64
}

// NotificationsKept is how many notifications the store keeps of the whole
// hub: the write of one deletes the older ones in the same transaction.
const NotificationsKept = 1000

// NotificationsKeptPerCluster is how many notifications the store keeps of
// one cluster, so that one busy or flapping cluster cannot push every other
// cluster's notifications out of the hub's newest NotificationsKept.
const NotificationsKeptPerCluster = 100

// The kinds of a notification: a closed list, as the API names them.
const (
	NotificationApplyEnded   = "applyEnded"
	NotificationDisconnected = "disconnected"
	NotificationReconnected  = "reconnected"
	NotificationGoodbye      = "goodbye"
	NotificationUpgradeHeld  = "upgradeHeld"
	// A control plane joined or left; a machine joined on an older Talos;
	// the cluster went back from the hub's last upgrade; a saved description
	// names a version newer than a machine runs (an upgrade waits).
	NotificationControlPlaneJoined = "controlPlaneJoined"
	NotificationControlPlaneLeft   = "controlPlaneLeft"
	NotificationJoinedOnOlderTalos = "joinedOnOlderTalos"
	NotificationWentBack           = "wentBack"
	NotificationUpgradeWaits       = "upgradeWaits"
	NotificationOutOfSync          = "outOfSync"
	NotificationVersionWaits       = "versionWaits"
)

// Notification is one notification of the bell (minosd-owned): an event the
// hub saw, by its cluster and kind, never a text or a value of a cluster.
// Key is made from stored data so that every hub process that notices the
// same event writes the same key, and one row results.
type Notification struct {
	Seq       int64 // set by the store
	Key       string
	At        int64
	ClusterID string
	Kind      string
	// Outcome and ApplyRequestID are of NotificationApplyEnded only.
	Outcome        sql.NullString
	ApplyRequestID sql.NullString
	// UpgradeRequestID is of NotificationUpgradeHeld and NotificationWentBack only.
	UpgradeRequestID sql.NullString
	// IntentVersion is of NotificationVersionWaits only.
	IntentVersion sql.NullInt64
	// UpgradeKind, FromVersion and ToVersion are of NotificationUpgradeWaits
	// only, all or none: one an older release wrote has none.
	UpgradeKind, FromVersion, ToVersion sql.NullString
}

// The kinds of principal a read mark belongs to.
const (
	MarkOfUser  = "user"
	MarkOfToken = "token"
)

type IdempotencyKey struct {
	Scope       string
	Key         string
	RequestHash string
	CreatedAt   int64
	CreatedID   string
	Response    string
}

// ---------------------------------------------------------------------------

// Queries is every read and write the hub makes. A Get returns ErrNotFound
// for a row that is not there; an Insert returns ErrConflict when the row
// would break a uniqueness rule; an Update, Delete or Touch reports whether a
// row was there.
type Queries interface {
	InsertCluster(ctx context.Context, c Cluster) error
	GetCluster(ctx context.Context, id string) (Cluster, error)
	GetClusterByName(ctx context.Context, name string) (Cluster, error)
	ListClusters(ctx context.Context) ([]Cluster, error)
	// UpdateCluster writes name, description, labels and etag.
	UpdateCluster(ctx context.Context, c Cluster) (bool, error)
	// UpdateClusterAttachment writes the attachment state and time.
	UpdateClusterAttachment(ctx context.Context, c Cluster) (bool, error)
	// DeleteCluster deletes a cluster with every row that belongs to it:
	// its join tokens, attach links, intent, requests, notifications and
	// everything cached of it.
	DeleteCluster(ctx context.Context, id string) (bool, error)
	// SetClusterApply writes whether the hub takes apply requests for the
	// cluster: ApplyReport or ApplyOnRequest.
	SetClusterApply(ctx context.Context, id, apply string) (bool, error)
	// SetClusterAgentMode writes the agent's mode as its Hello said it:
	// AgentObserve or AgentManage, whether it takes a request limited to
	// chosen machines, and the epochs of the Hello that said it takes an
	// intent's targeted layers and workers in batches (0 for none).
	SetClusterAgentMode(ctx context.Context, id, mode string, chooses bool, layersEpoch, batchesEpoch int64) (bool, error)

	InsertApplyRequest(ctx context.Context, r ApplyRequest) error
	GetApplyRequest(ctx context.Context, id string) (ApplyRequest, error)
	// ListApplyRequests lists a cluster's requests, the oldest first.
	ListApplyRequests(ctx context.Context, clusterID string) ([]ApplyRequest, error)
	// ListApplyRequestHeads lists the heads of a cluster's requests, the
	// oldest first.
	ListApplyRequestHeads(ctx context.Context, clusterID string) ([]ApplyRequestHead, error)
	// ListOpenApplyRequests lists the requests of every cluster that are
	// pending, sent or running, the oldest first.
	ListOpenApplyRequests(ctx context.Context) ([]ApplyRequest, error)
	// ListOpenApplyRequestsOfCluster lists a cluster's requests that are
	// pending, sent or running, the oldest first.
	ListOpenApplyRequestsOfCluster(ctx context.Context, clusterID string) ([]ApplyRequest, error)
	// UpdateApplyRequest writes what changes of a request after it is made:
	// its state, reason, cancel, times, session and machines. What the
	// request was asked with is never written again.
	UpdateApplyRequest(ctx context.Context, r ApplyRequest) (bool, error)
	// DeleteApplyRequestsBeyond deletes the ended requests of a cluster
	// that are not among its keep newest, and returns their ids.
	DeleteApplyRequestsBeyond(ctx context.Context, clusterID string, keep int) ([]string, error)

	// SetAgentImage writes what the agent of a cluster said of itself in
	// its Hello.
	SetAgentImage(ctx context.Context, a AgentImage) error
	// GetAgentImage reads it; ErrNotFound when the agent said nothing yet.
	GetAgentImage(ctx context.Context, clusterID string) (AgentImage, error)
	// ListAgentImages reads it for every cluster.
	ListAgentImages(ctx context.Context) ([]AgentImage, error)
	// InsertConfigImport adds a config import and deletes the cluster's
	// imports beyond the newest ConfigImportsKept.
	InsertConfigImport(ctx context.Context, i ConfigImport) error
	GetConfigImport(ctx context.Context, clusterID, id string) (ConfigImport, error)
	// ListConfigImports lists a cluster's imports, the oldest first,
	// without their values.
	ListConfigImports(ctx context.Context, clusterID string) ([]ConfigImport, error)
	// ListOpenConfigImports lists the pending and reading imports of every
	// cluster, the oldest first, without their values.
	ListOpenConfigImports(ctx context.Context) ([]ConfigImport, error)
	// UpdateConfigImport writes an import's state, machines, times, values
	// and session; false when there is no such import.
	UpdateConfigImport(ctx context.Context, i ConfigImport) (bool, error)
	DeleteConfigImport(ctx context.Context, clusterID, id string) (bool, error)
	// ExpireConfigImports drops the values of the ready imports whose
	// ExpiresAt is at or before now, and marks them expired.
	ExpireConfigImports(ctx context.Context, now int64) (int64, error)
	// SetClusterAgentConfigImport writes what a Hello said of config
	// imports: the session's epoch when it said the agent reads them (0
	// otherwise) and the owner's setting it said ("" for none).
	SetClusterAgentConfigImport(ctx context.Context, id string, epoch int64, setting string) (bool, error)
	// SetClusterAgentIntentSettings writes the session's epoch when a
	// Hello says the agent builds an intent of the settings form, 0 when
	// it does not.
	SetClusterAgentIntentSettings(ctx context.Context, id string, epoch int64) (bool, error)
	// SetClusterAgentIntentMatch writes the session's epoch when a Hello
	// said the agent matches layers by keys, 0 when it did not.
	SetClusterAgentIntentMatch(ctx context.Context, id string, epoch int64) (bool, error)
	// SetClusterAgentKubeCA writes which Kubernetes cluster the record's
	// agent is in; false when it is that already, or there is no record.
	SetClusterAgentKubeCA(ctx context.Context, id, ca string) (bool, error)
	// SetClusterAgentIntentMembers writes the session's epoch when a Hello
	// said the agent matches members, 0 when it did not.
	SetClusterAgentIntentMembers(ctx context.Context, id string, epoch int64) (bool, error)

	InsertAgentUpdate(ctx context.Context, u AgentUpdate) error
	GetAgentUpdate(ctx context.Context, id string) (AgentUpdate, error)
	// ListAgentUpdates lists a cluster's agent updates, the oldest first.
	ListAgentUpdates(ctx context.Context, clusterID string) ([]AgentUpdate, error)
	// ListOpenAgentUpdates lists the agent updates of every cluster that
	// are requested or sent, the oldest first.
	ListOpenAgentUpdates(ctx context.Context) ([]AgentUpdate, error)
	// ListOpenAgentUpdatesOfCluster lists a cluster's open agent updates.
	ListOpenAgentUpdatesOfCluster(ctx context.Context, clusterID string) ([]AgentUpdate, error)
	// UpdateAgentUpdate writes its state, reason and times.
	UpdateAgentUpdate(ctx context.Context, u AgentUpdate) (bool, error)
	// DeleteAgentUpdatesBeyond deletes the ended agent updates of a
	// cluster that are not among its keep newest, and returns their ids.
	DeleteAgentUpdatesBeyond(ctx context.Context, clusterID string, keep int) ([]string, error)

	// SetClusterAgentUpgrades writes the epoch of the session whose Hello
	// said that the agent runs upgrade requests (0 for none), and
	// Cluster.AgentUpgrades with it; schematic, whether that Hello said
	// that the agent takes a named schematic: AgentUpgradeSchematicEpoch is
	// then epoch, else 0; kubernetes, whether it said that it runs requests
	// of kind kubernetes: AgentUpgradeKubernetesEpoch likewise.
	// steps and drainHolds likewise (AgentUpgradeStepsEpoch,
	// AgentUpgradeDrainHoldsEpoch), and checks (AgentUpgradeChecksEpoch).
	SetClusterAgentUpgrades(ctx context.Context, id string, epoch int64, schematic, kubernetes, steps, drainHolds, checks bool) (bool, error)
	// InsertUpgradeCheck adds a check of an upgrade and deletes the
	// cluster's checks beyond the newest UpgradeChecksKept.
	InsertUpgradeCheck(ctx context.Context, c UpgradeCheck) error
	// ListUpgradeChecks lists a cluster's checks, the oldest first.
	ListUpgradeChecks(ctx context.Context, clusterID string) ([]UpgradeCheck, error)
	// ListOpenUpgradeChecks lists the pending and checking checks of every
	// cluster.
	ListOpenUpgradeChecks(ctx context.Context) ([]UpgradeCheck, error)
	// UpdateUpgradeCheck writes a check's state, failure, times, answer and
	// session.
	UpdateUpgradeCheck(ctx context.Context, c UpgradeCheck) (bool, error)
	DeleteUpgradeCheck(ctx context.Context, clusterID, id string) (bool, error)
	// ExpireUpgradeChecks drops the answers of the ready checks whose
	// expiry is not after now.
	ExpireUpgradeChecks(ctx context.Context, now int64) (int64, error)
	InsertUpgradeRequest(ctx context.Context, r UpgradeRequest) error
	GetUpgradeRequest(ctx context.Context, id string) (UpgradeRequest, error)
	// ListUpgradeRequests lists a cluster's upgrade requests, the oldest
	// first.
	ListUpgradeRequests(ctx context.Context, clusterID string) ([]UpgradeRequest, error)
	// ListUpgradeRequestHeads lists the heads of a cluster's upgrade
	// requests, the oldest first.
	ListUpgradeRequestHeads(ctx context.Context, clusterID string) ([]UpgradeRequestHead, error)
	// LastTalosUpgradeEnd is when the last Talos upgrade of a cluster that
	// began ended (microseconds), ErrNotFound when none did.
	LastTalosUpgradeEnd(ctx context.Context, clusterID string) (int64, error)
	// ListOpenUpgradeRequests lists the upgrade requests of every cluster
	// that are pending, sent, running or paused, the oldest first.
	ListOpenUpgradeRequests(ctx context.Context) ([]UpgradeRequest, error)
	// ListOpenUpgradeRequestsOfCluster lists a cluster's upgrade requests
	// that have not ended, the oldest first.
	ListOpenUpgradeRequestsOfCluster(ctx context.Context, clusterID string) ([]UpgradeRequest, error)
	// ListHeldUpgradeRequestsOfCluster lists a cluster's upgrade requests
	// that ended at or after endedSince (microseconds) without the agent's
	// own end, after the agent began them (started_at set).
	ListHeldUpgradeRequestsOfCluster(ctx context.Context, clusterID string, endedSince int64) ([]UpgradeRequest, error)
	// UpdateUpgradeRequest writes everything of a request that changes
	// after it is made: its state, reason, cancel, times, machines and the
	// agent's progress and pauses.
	UpdateUpgradeRequest(ctx context.Context, r UpgradeRequest) (bool, error)
	// DeleteUpgradeRequestsBeyond deletes the ended upgrade requests of a
	// cluster that are not among its keep newest, and returns their ids.
	// A request that ended at or after heldSince (microseconds) without
	// the agent's own end, after the agent began it, is kept: it holds the
	// cluster's other requests until its bound.
	DeleteUpgradeRequestsBeyond(ctx context.Context, clusterID string, keep int, heldSince int64) ([]string, error)

	InsertJoinToken(ctx context.Context, t JoinToken) error
	GetJoinToken(ctx context.Context, id string) (JoinToken, error)
	GetJoinTokenByHash(ctx context.Context, secretHash string) (JoinToken, error)
	ListJoinTokens(ctx context.Context, clusterID string) ([]JoinToken, error)
	// UseJoinToken marks an active join token used; false when it was not
	// active.
	UseJoinToken(ctx context.Context, id string, usedAt int64) (bool, error)
	DeleteJoinToken(ctx context.Context, id string) (bool, error)

	InsertAttachLink(ctx context.Context, l AttachLink) error
	GetAttachLink(ctx context.Context, id string) (AttachLink, error)
	GetAttachLinkByHash(ctx context.Context, secretHash string) (AttachLink, error)
	ListAttachLinks(ctx context.Context, clusterID string) ([]AttachLink, error)
	// UseAttachLink marks an active attach link used, with the join token
	// its fetch issued; false when it was not active.
	UseAttachLink(ctx context.Context, id string, usedAt int64, joinTokenID string) (bool, error)
	DeleteAttachLink(ctx context.Context, id string) (bool, error)
	// NoteDeniedAttachLinkFetch counts a refused fetch of the link; false
	// when it already counts max of them.
	NoteDeniedAttachLinkFetch(ctx context.Context, id string, max int64) (bool, error)
	// ClaimAttachLink binds an active link that no run claimed to a run's
	// key; false when it is not active or already claimed.
	ClaimAttachLink(ctx context.Context, id string, c AttachClaim) (bool, error)
	// SetAttachLinkProgress replaces the progress of a claimed link; false
	// when the link is gone or not claimed.
	SetAttachLinkProgress(ctx context.Context, id string, progress string) (bool, error)

	GetClusterIntent(ctx context.Context, clusterID string) (ClusterIntent, error)
	// PutClusterIntent creates or replaces the intent of a cluster. In the
	// same transaction it keeps the text, with the cluster's layers as they
	// are now, as the cluster's version i.Version, unless that version is
	// kept already (a kept version is never changed), and deletes the
	// cluster's versions beyond the newest IntentVersionsKept, except the
	// last IntentVersionsHeldKept an apply left a machine holding and the
	// last as many marked held (MarkIntentVersionHeld). An intent
	// without a text of its own has empty Patches and Digest.
	PutClusterIntent(ctx context.Context, i ClusterIntent) error
	// GetIntentVersion reads one kept version of a cluster's intent, with
	// its text.
	GetIntentVersion(ctx context.Context, clusterID string, version int64) (IntentVersion, error)
	// MarkIntentVersionHeld says of a kept version that the machines held it
	// as it was saved: it was read from them. false when it is not kept.
	MarkIntentVersionHeld(ctx context.Context, clusterID string, version int64) (bool, error)
	// HeldIntentVersionBefore is the newest kept version below before that
	// is marked held; 0 when none is.
	HeldIntentVersionBefore(ctx context.Context, clusterID string, before int64) (int64, error)
	// ListIntentVersions lists the kept versions of a cluster's intent, the
	// oldest first, without their text.
	ListIntentVersions(ctx context.Context, clusterID string) ([]IntentVersion, error)
	// DeleteClusterIntent deletes the intent of a cluster with its layers.
	DeleteClusterIntent(ctx context.Context, clusterID string) (bool, error)
	// PutIntentLayer creates or replaces a layer of a cluster's intent; a
	// layer of another cluster with the same id is left as it is. The
	// caller then saves the intent's next version (PutClusterIntent), so
	// that the version keeps the layer.
	PutIntentLayer(ctx context.Context, l IntentLayer) error
	GetIntentLayer(ctx context.Context, clusterID, id string) (IntentLayer, error)
	// ListIntentLayers lists the layers of a cluster's intent by id.
	ListIntentLayers(ctx context.Context, clusterID string) ([]IntentLayer, error)
	DeleteIntentLayer(ctx context.Context, clusterID, id string) (bool, error)
	// NextClusterIntentVersion gives the next version number of the
	// cluster's intent: one more than the last one given, also when that
	// intent was deleted, so that no number is given twice.
	NextClusterIntentVersion(ctx context.Context, clusterID string) (int64, error)

	// GetClusterLead is ErrNotFound for a cluster the hub leads and never
	// moved.
	GetClusterLead(ctx context.Context, clusterID string) (ClusterLead, error)
	PutClusterLead(ctx context.Context, l ClusterLead) error
	GetClusterDescription(ctx context.Context, clusterID string) (ClusterDescription, error)
	// PutClusterDescription creates or replaces the description of a
	// cluster.
	PutClusterDescription(ctx context.Context, d ClusterDescription) error
	DeleteClusterDescription(ctx context.Context, clusterID string) (bool, error)
	// NextClusterDescriptionVersion gives the next version number of the
	// cluster's description: one more than the last one given, also when
	// that description was deleted, so that no number is given twice.
	NextClusterDescriptionVersion(ctx context.Context, clusterID string) (int64, error)

	// PutIntentReport keeps a machine's newest report; the machine's row
	// must exist, and the report goes with it.
	PutIntentReport(ctx context.Context, r IntentReport) error
	GetIntentReport(ctx context.Context, machineID string) (IntentReport, error)
	ListIntentReports(ctx context.Context, clusterID string) ([]IntentReport, error)
	// DeleteIntentReports removes every report of a cluster: its intent
	// was deleted.
	DeleteIntentReports(ctx context.Context, clusterID string) (int64, error)
	// SetIntentReportAside moves a machine's report aside, over one set
	// aside before: the machine could not be compared. The report is not
	// read or listed any more; GetIntentReportAside gives it, until PutIntentReport of the machine
	// or DeleteIntentReports of its cluster removes it. Without a report it
	// does nothing, and one set aside before stays.
	SetIntentReportAside(ctx context.Context, machineID string) (bool, error)
	GetIntentReportAside(ctx context.Context, machineID string) (IntentReport, error)
	// PutIntentNotCompared keeps why a machine was not compared, over what
	// was kept of it before; PutIntentReport of the machine and
	// DeleteIntentReports of its cluster remove it.
	PutIntentNotCompared(ctx context.Context, n IntentNotCompared) error
	GetIntentNotCompared(ctx context.Context, machineID string) (IntentNotCompared, error)
	ListIntentNotCompared(ctx context.Context, clusterID string) ([]IntentNotCompared, error)
	// DeleteIntentReport removes a machine's report.
	DeleteIntentReport(ctx context.Context, machineID string) (bool, error)

	UpsertClusterObserved(ctx context.Context, o ClusterObserved) error
	GetClusterObserved(ctx context.Context, clusterID string) (ClusterObserved, error)
	ListClusterObserved(ctx context.Context) ([]ClusterObserved, error)
	// UpsertClusterReadFailure keeps the word; heard again, it keeps
	// Since and takes the reason and HeardAt.
	UpsertClusterReadFailure(ctx context.Context, f ClusterReadFailure) error
	GetClusterReadFailure(ctx context.Context, clusterID string) (ClusterReadFailure, error)
	ListClusterReadFailures(ctx context.Context) ([]ClusterReadFailure, error)
	// DeleteClusterReadFailure ends the word: a snapshot was published.
	DeleteClusterReadFailure(ctx context.Context, clusterID string) error
	// UpsertIntentMatch keeps what the agent said of a layer, in place of
	// what it said before.
	UpsertIntentMatch(ctx context.Context, m IntentMatch) error
	// ListIntentMatches lists what the agent said of the cluster's layers.
	ListIntentMatches(ctx context.Context, clusterID string) ([]IntentMatch, error)
	// UpsertIntentMemberMatch keeps what the agent said of a member, in
	// place of what it said before.
	UpsertIntentMemberMatch(ctx context.Context, m IntentMemberMatch) error
	// ListIntentMemberMatches lists what the agent said of the cluster's
	// members.
	ListIntentMemberMatches(ctx context.Context, clusterID string) ([]IntentMemberMatch, error)
	// DeleteIntentMemberMatch drops what the agent said of a member the
	// intent no longer has.
	DeleteIntentMemberMatch(ctx context.Context, clusterID, memberID string) (bool, error)
	UpsertMachine(ctx context.Context, m Machine) error
	GetMachine(ctx context.Context, id string) (Machine, error)
	ListMachines(ctx context.Context) ([]Machine, error)
	ListClusterMachines(ctx context.Context, clusterID string) ([]Machine, error)
	DeleteMachine(ctx context.Context, id string) (bool, error)
	UpsertClusterHealth(ctx context.Context, d ClusterDoc) error
	GetClusterHealth(ctx context.Context, clusterID string) (ClusterDoc, error)
	// UpsertClusterComponents and GetClusterComponents keep the system
	// components of a cluster as its agent last reported them: a cache.
	UpsertClusterComponents(ctx context.Context, d ClusterDoc) error
	GetClusterComponents(ctx context.Context, clusterID string) (ClusterDoc, error)
	// UpsertClusterSettings and GetClusterSettings keep the settings of a
	// cluster as its agent last reported them: a cache.
	UpsertClusterSettings(ctx context.Context, d ClusterDoc) error
	GetClusterSettings(ctx context.Context, clusterID string) (ClusterDoc, error)
	InsertChange(ctx context.Context, c Change) error
	// DeleteChangesBeyond deletes the changes of a cluster except the
	// keep newest by the time they were observed, and returns the ids of
	// those it deleted.
	DeleteChangesBeyond(ctx context.Context, clusterID string, keep int) ([]string, error)
	GetChange(ctx context.Context, id string) (Change, error)
	// ListClusterChanges returns at most q.Limit changes of a cluster, in
	// the order q asks for. There is no way to read the changes of every
	// cluster at once: each cluster keeps thousands.
	ListClusterChanges(ctx context.Context, clusterID string, q ChangeQuery) ([]Change, error)

	InsertUser(ctx context.Context, u User) error
	GetUser(ctx context.Context, id string) (User, error)
	GetUserByIdentity(ctx context.Context, issuer, subject string) (User, error)
	ListUsers(ctx context.Context) ([]User, error)
	// UpdateUser writes the display name, disabled and etag.
	UpdateUser(ctx context.Context, u User) (bool, error)
	// UpdateUserSignIn writes the e-mail address, the time of the last
	// sign-in, the state of its groups claim and when the groups were read.
	UpdateUserSignIn(ctx context.Context, u User) (bool, error)
	// UpdateUserGroupsRead writes when the groups were read, the state of
	// the groups claim and how many of its values were left out.
	UpdateUserGroupsRead(ctx context.Context, u User) (bool, error)
	// DeleteUser deletes a user with their groups, sessions, tokens and the
	// role bindings that name them.
	DeleteUser(ctx context.Context, id string) (bool, error)
	// ReplaceUserGroups sets the groups of a user.
	ReplaceUserGroups(ctx context.Context, userID string, groups []string) error
	ListUserGroups(ctx context.Context, userID string) ([]string, error)
	// ListAllUserGroups lists the groups of every user, ordered by group
	// name and then user id.
	ListAllUserGroups(ctx context.Context) ([]UserGroup, error)

	InsertRoleBinding(ctx context.Context, b RoleBinding) error
	GetRoleBinding(ctx context.Context, id string) (RoleBinding, error)
	ListRoleBindings(ctx context.Context) ([]RoleBinding, error)
	ListRoleBindingsOfSubject(ctx context.Context, kind, id string) ([]RoleBinding, error)
	// UpdateRoleBinding writes role, scope, cluster ids, cluster labels and
	// etag.
	UpdateRoleBinding(ctx context.Context, b RoleBinding) (bool, error)
	DeleteRoleBinding(ctx context.Context, id string) (bool, error)

	InsertToken(ctx context.Context, t Token) error
	GetToken(ctx context.Context, id string) (Token, error)
	GetTokenByHash(ctx context.Context, secretHash string) (Token, error)
	ListTokens(ctx context.Context) ([]Token, error)
	ListTokensOfUser(ctx context.Context, userID string) ([]Token, error)
	TouchToken(ctx context.Context, id string, at int64) (bool, error)
	DeleteToken(ctx context.Context, id string) (bool, error)
	// DeleteExpiredLoginTokens deletes the tokens of the kind login that
	// ended at or before now, and returns their ids. A token its owner
	// made stays, expired, until the owner deletes it.
	DeleteExpiredLoginTokens(ctx context.Context, now int64) ([]string, error)

	InsertSession(ctx context.Context, s Session) error
	GetSessionByHash(ctx context.Context, secretHash string) (Session, error)
	// ListSessionsOfUser lists a user's sessions, ended ones included.
	ListSessionsOfUser(ctx context.Context, userID string) ([]Session, error)
	TouchSession(ctx context.Context, id string, at int64) (bool, error)
	DeleteSession(ctx context.Context, id string) (bool, error)
	DeleteSessionsOfUser(ctx context.Context, userID string) (int64, error)
	// DeleteExpiredSessions deletes the sessions that ended at or before
	// now, or were last used at or before idleBefore.
	DeleteExpiredSessions(ctx context.Context, now, idleBefore int64) (int64, error)

	// The audit log has an insert and reads, and nothing else.
	InsertAuditEvent(ctx context.Context, e AuditEvent) error
	GetAuditEvent(ctx context.Context, id string) (AuditEvent, error)
	// ListAuditEvents returns at most q.Limit entries of the log, in the
	// order q asks for. There is no way to read the whole log at once: it
	// only grows.
	ListAuditEvents(ctx context.Context, q AuditQuery) ([]AuditEvent, error)

	InsertOperation(ctx context.Context, o Operation) error
	GetOperation(ctx context.Context, id string) (Operation, error)
	ListOperations(ctx context.Context) ([]Operation, error)
	ListOperationsInState(ctx context.Context, state string) ([]Operation, error)
	// UpdateOperation writes state, the time of the update and the error.
	UpdateOperation(ctx context.Context, o Operation) (bool, error)
	// DeleteFinishedOperationsBefore deletes the operations that succeeded
	// or failed and were last written before the time; one that waits or
	// runs stays, however old.
	DeleteFinishedOperationsBefore(ctx context.Context, before int64) (int64, error)

	// PutIdempotencyKey records the answer to a create, replacing an older
	// record of the same scope and key.
	PutIdempotencyKey(ctx context.Context, k IdempotencyKey) error
	GetIdempotencyKey(ctx context.Context, scope, key string) (IdempotencyKey, error)
	DeleteIdempotencyKeysBefore(ctx context.Context, before int64) (int64, error)

	// The bindings of the agent link. A cluster of the form deployment has
	// at most one that is not revoked; one of the form talosContainer has
	// one for each agent; the live bindings of a cluster are of one form.
	// No method here makes a revoked one anything else again. The database
	// refuses a second current binding of the form deployment, a binding
	// beside live ones of the other form and any UPDATE of a revoked one
	// also to a statement that goes around this interface; it does not
	// stop raw SQL that deletes a row and inserts it again (the migrations
	// list exactly what is refused).
	//
	// InsertLinkBinding records a new binding of the cluster, pending, of
	// the form deployment, made by an attach. It returns ErrConflict while
	// the cluster has a binding of that form that is not revoked: an
	// attach revokes that one first, in the same Write. It is an error
	// while the cluster has live bindings of the other form.
	InsertLinkBinding(ctx context.Context, binding, clusterID string, createdAt int64) error
	GetLinkBinding(ctx context.Context, binding string) (LinkBinding, error)
	// GetCurrentLinkBinding returns a binding of the cluster that is not
	// revoked, pending or active: in the form deployment, the one. In the
	// form talosContainer it says only that there is one; ListLinkBindings
	// gives them all.
	GetCurrentLinkBinding(ctx context.Context, clusterID string) (LinkBinding, error)
	// ActivateLinkBinding makes a pending binding active; false when it was
	// not pending. It is an error for a binding of the form talosContainer,
	// which is made active with its key (ActivateLinkBindingWithKey).
	ActivateLinkBinding(ctx context.Context, binding string) (bool, error)
	// RevokeLinkBindings revokes every binding of the cluster that is not
	// revoked yet; false when there was none.
	RevokeLinkBindings(ctx context.Context, clusterID string, revokedAt int64) (bool, error)
	// InsertAgentBinding records a new binding of the form talosContainer,
	// pending. It revokes nothing, and is an error while the cluster has a
	// live binding of the form deployment.
	InsertAgentBinding(ctx context.Context, b NewAgentBinding) error
	// ListLinkBindings returns every binding of the cluster, the revoked
	// ones too, by when they were made.
	ListLinkBindings(ctx context.Context, clusterID string) ([]LinkBinding, error)
	// ActivateLinkBindingWithKey makes a pending binding of the form
	// talosContainer active with its first certificate, whose key is the
	// current key; false when it was not pending. It is an error for a
	// certificate that fails Check, and for a binding of the form
	// deployment, which records no key.
	ActivateLinkBindingWithKey(ctx context.Context, binding string, c IssuedCertificate) (bool, error)
	// RenewLinkBindingKey records the certificate of a renewal presented
	// under the current key: the current key becomes the previous one, and
	// the certificate's key the current. False, and nothing changed, when
	// the binding is not active, presented is not its current key, the
	// certificate's key is the previous one, or its NotBefore is before the
	// one recorded (an equal one is let in: two renewals may fall in one
	// second). It is an error for a certificate that fails Check.
	RenewLinkBindingKey(ctx context.Context, binding, presented string, c IssuedCertificate) (bool, error)
	// RestoreLinkBindingKey records the certificate of a renewal presented
	// under a key the record does not hold, by an agent whose certificate
	// of the hub's own CA is newer than the record's (a hub restored from
	// an older copy of its store): restored, the presented key, becomes the
	// previous key, and the certificate's key the current. False, and
	// nothing changed, when the binding is not active or current is not
	// its current key. Whether the presented certificate is newer is the
	// caller's question, asked in the same Write.
	RestoreLinkBindingKey(ctx context.Context, binding, current, restored string, c IssuedCertificate) (bool, error)
	// SetLinkBindingMachine records the hub's id of the machine of a
	// binding of the form talosContainer that is not revoked and names no
	// machine yet; false, and nothing changed, when it is revoked, not
	// there or names a machine already: a machine is never moved or
	// cleared. It is an error in the form deployment.
	SetLinkBindingMachine(ctx context.Context, binding, machineID string) (bool, error)
	// RevokeLinkBinding revokes one binding of the cluster; false when it
	// was revoked already or is not the cluster's. The cluster's epoch ends
	// when the binding is of the form deployment or holds the session; in
	// the form talosContainer the others' bindings and the session of
	// another agent go on.
	RevokeLinkBinding(ctx context.Context, clusterID, binding string, revokedAt int64) (bool, error)
	// PutLinkAgentStatus records what an agent said of itself, in place of
	// what it said before; false, and nothing written, when the binding is
	// not active or the cache holds a later time for it.
	PutLinkAgentStatus(ctx context.Context, s LinkAgentStatus) (bool, error)
	// ListLinkAgentStatus returns what each agent of the cluster said of
	// itself last, by binding.
	ListLinkAgentStatus(ctx context.Context, clusterID string) ([]LinkAgentStatus, error)
	// RaiseLinkStreamMark records that the position mark was committed for
	// the stream of the binding. A mark never goes down: a lower one than
	// the recorded changes nothing. It is an error for a binding that is
	// not active, and for a stream name that is empty, longer than 64
	// bytes or holds a NUL byte.
	RaiseLinkStreamMark(ctx context.Context, binding, stream string, mark int64) error
	// GetLinkStreamMark returns the highest position ever committed for the
	// stream of the binding.
	GetLinkStreamMark(ctx context.Context, binding, stream string) (int64, error)

	// The epoch of the agent link of a cluster. It only goes up, and it is
	// the cluster's, not a binding's: RevokeLinkBindings ends it (the
	// database does, in the statement that revokes), and the next session
	// goes on from there, under whichever binding.
	//
	// GetLinkSession returns the epoch of the cluster and whom its session
	// was granted to; ErrNotFound when the cluster never had one.
	GetLinkSession(ctx context.Context, clusterID string) (LinkSession, error)
	// OpenLinkSession raises the epoch of the cluster by one, records that
	// the session of the new epoch belongs to the stream of the binding,
	// and returns the new epoch. It is an error for a binding that is not
	// the active binding of that cluster, and for a stream name that is
	// empty, longer than 64 bytes or holds a NUL byte.
	OpenLinkSession(ctx context.Context, clusterID, binding, stream string) (int64, error)

	// The view of a cluster on the agent link.
	//
	// GetLinkView returns where the view of the cluster stands; ErrNotFound
	// when no snapshot of the cluster was ever published.
	GetLinkView(ctx context.Context, clusterID string) (LinkView, error)
	// PutLinkView records where the view stands now. It is an error unless
	// the view names the active binding of the cluster and stands exactly
	// at the mark of its stream under that binding: the mark is raised
	// first, in the same Write.
	PutLinkView(ctx context.Context, v LinkView) error
	// ReplaceLinkViewObjects makes rows everything the view holds of the
	// machines of the cluster.
	ReplaceLinkViewObjects(ctx context.Context, clusterID string, rows []LinkViewObjects) error
	// ListLinkViewObjects returns what the view holds, ordered by machine.
	ListLinkViewObjects(ctx context.Context, clusterID string) ([]LinkViewObjects, error)
	// InsertLinkGap records a gap marker and deletes the markers of its
	// cluster beyond the newest LinkGapsKept. No method changes one.
	InsertLinkGap(ctx context.Context, g LinkGap) error
	// ListLinkGaps returns the gap markers of a cluster, the oldest first.
	ListLinkGaps(ctx context.Context, clusterID string) ([]LinkGap, error)

	// GetLinkCA returns the record of the link CA this store was first
	// started with: the SHA-256 fingerprint of its certificate, and the
	// certificate in PEM when it was recorded (empty in a record of an
	// earlier version). The reader checks that the certificate is the one
	// the fingerprint names.
	GetLinkCA(ctx context.Context) (LinkCA, error)
	// InsertLinkCA records it; ErrConflict when one is recorded. There is
	// no method that changes or removes it; raw SQL can.
	InsertLinkCA(ctx context.Context, ca LinkCA, recordedAt int64) error
	// FillLinkCACertificate records the certificate of a record that has
	// the fingerprint and no certificate yet. It reports false, and changes
	// nothing, when there is no such record.
	FillLinkCACertificate(ctx context.Context, fingerprint, certificate string) (bool, error)

	// InsertNotification records a notification unless one with its key is
	// kept already, and deletes the notifications of its cluster beyond the
	// newest NotificationsKeptPerCluster and those of the hub beyond the
	// newest NotificationsKept. It returns the sequence number the new one was
	// given (1 or more), or 0 when the key was there and nothing was
	// written. A sequence number is never given twice. No method changes a
	// notification.
	InsertNotification(ctx context.Context, n Notification) (int64, error)
	// ListNotifications lists every kept notification, the newest first.
	ListNotifications(ctx context.Context) ([]Notification, error)
	// GetNotificationReadMark returns the read mark of a person (MarkOfUser
	// and the user's id) or of a token (MarkOfToken and its id); 0 when it
	// has none.
	GetNotificationReadMark(ctx context.Context, kind, id string) (int64, error)
	// RaiseNotificationReadMark sets the read mark to the larger of the one
	// kept and through, and returns it: a mark never goes down. The person
	// or the token must exist; the mark goes with it.
	RaiseNotificationReadMark(ctx context.Context, kind, id string, through int64) (int64, error)

	// AcquireLease takes or renews the lease name for holder until
	// expiresAt. It reports false while another holder has it and it has
	// not expired at now.
	AcquireLease(ctx context.Context, name, holder string, now, expiresAt int64) (bool, error)
	ReleaseLease(ctx context.Context, name, holder string) (bool, error)
	// GetLease reads a lease; ErrNotFound when nobody has it.
	GetLease(ctx context.Context, name string) (Lease, error)
}
