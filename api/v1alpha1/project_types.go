package v1alpha1

import (
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Isolation modes.
// +kubebuilder:validation:Enum=Strict;Shared
type Isolation string

const (
	// IsolationStrict gives the project its own caches and layers at every
	// tier. Nothing is shared with another project, even identical bytes.
	IsolationStrict Isolation = "Strict"
	// IsolationShared shares node caches and layers with the other Shared
	// projects of the same sharing group. A shared object is served only
	// after the project's own store confirms it holds the ID (proof of
	// possession). Cache timing still reveals that someone in the group
	// used the object.
	IsolationShared Isolation = "Shared"
)

// StoreAccess says which tier reads the project's store.
// +kubebuilder:validation:Enum=Tiered;Direct
type StoreAccess string

const (
	// AccessTiered: node daemons read through peers and the regional tier
	// and hold no store credentials. Only the regional tier and the
	// manager read or write the store.
	AccessTiered StoreAccess = "Tiered"
	// AccessDirect: node daemons read and write the store themselves, with
	// the project's credentials. For small installations, and the
	// baseline the herd test measures against.
	AccessDirect StoreAccess = "Direct"
)

// ProjectStore is where a project's content lives.
type ProjectStore struct {
	// Shards hold the project's objects. An object lives on the shard
	// whose name has the highest rendezvous score for its ID, so no one
	// endpoint carries every read, adding a shard moves about 1/(n+1) of
	// the objects, and moving a shard to a new URL moves none.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	Shards []StoreShard `json:"shards"`

	// CredentialsSecretRef names a Secret in the operator's namespace with
	// AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY. Users of the project's
	// namespaces can neither read nor choose it.
	// +optional
	CredentialsSecretRef *corev1.LocalObjectReference `json:"credentialsSecretRef,omitempty"`

	// Access selects tiered or direct reads.
	// +kubebuilder:default=Tiered
	// +optional
	Access StoreAccess `json:"access,omitempty"`

	// VerifyFill checks every object against its C4 ID as a cache fills
	// from another machine: a tier, a peer or the store. On by default.
	// False says this project trusts whatever its sources send under an
	// ID, and takes the bytes unchecked.
	// +kubebuilder:default=true
	// +optional
	VerifyFill *bool `json:"verifyFill,omitempty"`
}

// VerifiesFills reports whether fills check bytes against their C4 ID:
// true unless the project says false. A project stored before the field
// had a default has none, and verifies.
func (s *ProjectStore) VerifiesFills() bool { return s.VerifyFill == nil || *s.VerifyFill }

// StoreShard is one shard of a project's store.
type StoreShard struct {
	// Name is the shard's stable identity; placement depends on it, not on
	// the URL.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// URL in C4_STORE form: s3://bucket/prefix/?region=..&endpoint=..,
	// c4d://host:port, or http(s)://host:port. An S3 prefix ends in "/":
	// objects are stored as prefix+ID, as the c4 CLI stores them, so
	// s3://bucket/runs would store them beside the folder (runs<id>). The
	// c4 CLI's instance-role parameter is refused: a Project never borrows
	// a component's machine role. A local path (file://, or an absolute
	// path) is for tests only, one process: two processes writing one can
	// miss objects it holds. A farm's node daemons and regional tier refuse
	// one, and the Project reports it.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:XValidation:rule="!self.startsWith('s3://') || self.matches('^s3://[^/?]+(/([^?]*/)?)?([?].*)?$')",message="an S3 prefix must end in \"/\" (s3://bucket/prefix/): objects are stored as prefix+ID, so without it they would land beside the folder"
	// +kubebuilder:validation:XValidation:rule="!self.contains('instance-role')",message="instance-role is not allowed in a Project's store URL: a Project's store uses its Secret's keys, never a component's machine role"
	URL string `json:"url"`
}

// Scope says which trees a project may materialize.
// +kubebuilder:validation:Enum=Store;Grants
type Scope string

const (
	// ScopeStore allows any description that resolves from the project's
	// own store.
	ScopeStore Scope = "Store"
	// ScopeGrants allows only the trees, and the paths of them, listed in
	// Grants. With no grants it allows nothing, so revoking the last grant
	// never opens the whole store.
	ScopeGrants Scope = "Grants"
)

// Grant allows a project to use part of a tree in its store.
type Grant struct {
	// Tree is the ID of a view, root record, source c4m, or changeset base
	// the project may materialize.
	// +kubebuilder:validation:Pattern=`^c4[1-9A-HJ-NP-Za-km-z]{88}$`
	Tree string `json:"tree"`
	// Paths limits the grant to these path patterns (Materialization
	// include syntax). Empty means the whole tree.
	// +optional
	Paths []string `json:"paths,omitempty"`
}

// ProjectSpec defines a project.
// +kubebuilder:validation:XValidation:rule="!has(self.importers) || self.importers.all(i, i.namespace in self.namespaces)",message="an importer is a service account in one of the project's namespaces"
// +kubebuilder:validation:XValidation:rule="!has(self.work) || !has(self.work.escalation)",message="spec.work.escalation is refused: set spec.work.policy.values instead (escalation.pressAfter, escalation.pressMargin, escalation.recheck.max, escalation.recheck.minInterval); the field is removed on or after 2027-01-12"
// +kubebuilder:validation:XValidation:rule="!has(self.isolation) || self.isolation != 'Shared' || (has(self.sharingGroup) && size(self.sharingGroup) > 0)",message="Shared isolation needs a sharingGroup: the group whose caches the project shares (without one it would be Strict)"
type ProjectSpec struct {
	// Namespaces whose Materializations belong to this project. A
	// namespace belongs to at most one project.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=63
	Namespaces []string `json:"namespaces"`

	// +kubebuilder:default=Strict
	// +optional
	Isolation Isolation `json:"isolation,omitempty"`

	// SharingGroup names the group a Shared project shares caches with.
	// +optional
	SharingGroup string `json:"sharingGroup,omitempty"`

	Store ProjectStore `json:"store"`

	// Scope is Store (anything in the project's own store) or Grants
	// (only what Grants lists). Listing grants requires scope Grants.
	// +kubebuilder:default=Store
	// +optional
	Scope Scope `json:"scope,omitempty"`

	// Grants are the trees a Grants-scoped project may materialize, and
	// which paths of them.
	// +optional
	Grants []Grant `json:"grants,omitempty"`

	// Work configures the project's share of the farm (P5).
	// +optional
	Work *ProjectWork `json:"work,omitempty"`

	// Root is where the project's trees mount in its units: the tree a
	// submission names, and the outputs of the jobs it follows. A clean
	// absolute path; unset, /show (DefaultProjectRoot).
	// +kubebuilder:validation:Pattern=`^/([A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*)?$`
	// +kubebuilder:validation:XValidation:rule="!(self + '/').contains('/./') && !(self + '/').contains('/../')",message="a project root is a clean path, without . or .."
	// +optional
	Root string `json:"root,omitempty"`

	// Importers are the service accounts that sign the project's import
	// and ingest records (c4-operator import-git, ingest): the farm's
	// certificate issuer certifies a workload only if a project names it
	// here, in one of the project's namespaces. Any other workload's
	// token is refused a certificate.
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Importers []Importer `json:"importers,omitempty"`
}

// Importer names a service account that signs a project's import and
// ingest records.
type Importer struct {
	// Namespace is one of the project's namespaces.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace"`
	// ServiceAccount is the account's name.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ServiceAccount string `json:"serviceAccount"`
}

// Imports reports whether the project names namespace/account among its
// importers.
func (s *ProjectSpec) Imports(namespace, account string) bool {
	for _, i := range s.Importers {
		if i.Namespace == namespace && i.ServiceAccount == account {
			return true
		}
	}
	return false
}

// DefaultProjectRoot is where a project's trees mount when it sets no Root.
const DefaultProjectRoot = "/show"

// TreeRoot is where the project's trees mount (Root, else
// DefaultProjectRoot).
func (s *ProjectSpec) TreeRoot() string {
	if s.Root != "" {
		return s.Root
	}
	return DefaultProjectRoot
}

// ProjectWork is the project's entitlement and budgets in the work queue.
type ProjectWork struct {
	// Quotas per pool, with Kueue's semantics: nominal slots are
	// guaranteed when the pool is contended; unused nominal slots are lent
	// to others; up to BorrowingLimit slots may be borrowed.
	// +optional
	Quotas []Quota `json:"quotas,omitempty"`
	// BurstBudgetPerDay caps automatic burst spending, in the pools'
	// currency.
	// +optional
	BurstBudgetPerDay string `json:"burstBudgetPerDay,omitempty"`
	// LateCostPerHour prices an hour of lateness, so the scheduler can
	// weigh a burst against the lateness it prevents.
	// +optional
	LateCostPerHour string `json:"lateCostPerHour,omitempty"`
	// FairShareWeight scales the project's share of free capacity.
	// +optional
	FairShareWeight string `json:"fairShareWeight,omitempty"`
	// ShareHistory says whether the project's finished jobs may inform
	// other projects' estimates. "none" (the default) keeps the project's
	// history to itself. "aggregate" adds its calibration scores to a
	// farm-wide pool per class, which every opted-in project consults
	// behind its own, and only once at least three projects contribute.
	// Scores carry no names, inputs or C4 IDs.
	// +kubebuilder:validation:Enum=none;aggregate
	// +optional
	ShareHistory string `json:"shareHistory,omitempty"`
	// DeadlinePolicies override the class's deadline policy for this
	// project's jobs, one per class.
	// +optional
	DeadlinePolicies []DeadlinePolicy `json:"deadlinePolicies,omitempty"`
	// Policy sets the project's values of the farm's policy keys (such
	// as decide.standIn), within the limits the farm sets.
	// +optional
	Policy *ProjectPolicy `json:"policy,omitempty"`
	// DueTime is the time of day a date-only due date means (most
	// trackers keep dates): 18:00 UTC when unset.
	// +optional
	DueTime *DueTime `json:"dueTime,omitempty"`
	// Escalation is refused on write and is removed on or after
	// 2027-01-12: the same four values are set in Policy.Values
	// (escalation.pressAfter, escalation.pressMargin, escalation.recheck.max,
	// escalation.recheck.minInterval). A stored one is honoured until then,
	// where Policy.Values does not set the key, and the queue says so on
	// the Project once per generation.
	// +optional
	Escalation *ProjectEscalation `json:"escalation,omitempty"`
}

// ProjectEscalation is a project's escalation thresholds.
type ProjectEscalation struct {
	// PressAfter: an escalation open this long is pressing (2h).
	// +optional
	PressAfter *metav1.Duration `json:"pressAfter,omitempty"`
	// PressMargin: an escalation is pressing this long before the time an
	// answer can come with the job still on time (15m).
	// +optional
	PressMargin *metav1.Duration `json:"pressMargin,omitempty"`
	// +optional
	Recheck *ProjectRecheck `json:"recheck,omitempty"`
}

// ProjectRecheck is how often a block may re-check its question.
type ProjectRecheck struct {
	// Max re-checks of one question (5).
	// +kubebuilder:validation:Minimum=0
	// +optional
	Max *int32 `json:"max,omitempty"`
	// MinInterval between two re-checks (10m).
	// +optional
	MinInterval *metav1.Duration `json:"minInterval,omitempty"`
}

// PolicyValue is one policy value as a Project states it. Its bound keeps
// the rules that check each key's form within the API server's budget.
// +kubebuilder:validation:MaxLength=1024
type PolicyValue string

// ProjectPolicy is a project's own values of the farm's policy keys.
type ProjectPolicy struct {
	// Values by key: each a policy key with a value of its form (policy.Forms
	// is the statement of both; a test ties these rules to it). A value the
	// farm's limit does not allow is held to the limit.
	// +kubebuilder:validation:MaxProperties=64
	// +kubebuilder:validation:XValidation:rule="self.all(k, k in ['agents.submit', 'answers', 'asks.max', 'decide.standIn', 'decide.standInBy', 'escalation.pressAfter', 'escalation.pressMargin', 'escalation.recheck.max', 'escalation.recheck.minInterval', 'escalation.recheck.seconds', 'submission.keyFor', 'submission.pendingFor', 'submission.sweepEvery', 'usage.limitProbe', 'yield.backgroundWait'])",messageExpression="self.filter(k, !(k in ['agents.submit', 'answers', 'asks.max', 'decide.standIn', 'decide.standInBy', 'escalation.pressAfter', 'escalation.pressMargin', 'escalation.recheck.max', 'escalation.recheck.minInterval', 'escalation.recheck.seconds', 'submission.keyFor', 'submission.pendingFor', 'submission.sweepEvery', 'usage.limitProbe', 'yield.backgroundWait']))[0] + ' is not a policy key'"
	// +kubebuilder:validation:XValidation:rule="self.all(k, !(k in ['escalation.pressAfter', 'escalation.pressMargin', 'escalation.recheck.minInterval']) || (self[k].trim() == '0' || (self[k].trim().matches('^(([0-9]+([.][0-9]*)?|[.][0-9]+)(ns|us|ms|s|m|h))+$') && duration(self[k].trim()) >= duration('0s'))))",messageExpression="self.filter(k, k in ['escalation.pressAfter', 'escalation.pressMargin', 'escalation.recheck.minInterval'] && !(self[k].trim() == '0' || (self[k].trim().matches('^(([0-9]+([.][0-9]*)?|[.][0-9]+)(ns|us|ms|s|m|h))+$') && duration(self[k].trim()) >= duration('0s'))))[0] + ' must be a duration of at least 0s'"
	// +kubebuilder:validation:XValidation:rule="self.all(k, !(k in ['submission.sweepEvery', 'submission.keyFor', 'usage.limitProbe', 'yield.backgroundWait']) || (self[k].trim().matches('^(([0-9]+([.][0-9]*)?|[.][0-9]+)(ns|us|ms|s|m|h))+$') && duration(self[k].trim()) >= duration('1ns')))",messageExpression="self.filter(k, k in ['submission.sweepEvery', 'submission.keyFor', 'usage.limitProbe', 'yield.backgroundWait'] && !(self[k].trim().matches('^(([0-9]+([.][0-9]*)?|[.][0-9]+)(ns|us|ms|s|m|h))+$') && duration(self[k].trim()) >= duration('1ns')))[0] + ' must be a duration of at least 1ns'"
	// +kubebuilder:validation:XValidation:rule="self.all(k, !(k in ['submission.pendingFor']) || (self[k].trim().matches('^(([0-9]+([.][0-9]*)?|[.][0-9]+)(ns|us|ms|s|m|h))+$') && duration(self[k].trim()) >= duration('3m0s')))",messageExpression="self.filter(k, k in ['submission.pendingFor'] && !(self[k].trim().matches('^(([0-9]+([.][0-9]*)?|[.][0-9]+)(ns|us|ms|s|m|h))+$') && duration(self[k].trim()) >= duration('3m0s')))[0] + ' must be a duration of at least 3m0s'"
	// +kubebuilder:validation:XValidation:rule="self.all(k, !(k in ['escalation.recheck.max']) || (self[k].trim().matches('^[0-9]+$') && int(self[k].trim()) >= 0))",messageExpression="self.filter(k, k in ['escalation.recheck.max'] && !(self[k].trim().matches('^[0-9]+$') && int(self[k].trim()) >= 0))[0] + ' must be an integer of at least 0'"
	// +kubebuilder:validation:XValidation:rule="self.all(k, !(k in ['asks.max', 'escalation.recheck.seconds']) || (self[k].trim().matches('^[0-9]+$') && int(self[k].trim()) >= 1))",messageExpression="self.filter(k, k in ['asks.max', 'escalation.recheck.seconds'] && !(self[k].trim().matches('^[0-9]+$') && int(self[k].trim()) >= 1))[0] + ' must be an integer of at least 1'"
	// +kubebuilder:validation:XValidation:rule="self.all(k, !(k in ['agents.submit']) || (self[k].trim() in ['lead', 'anyone']))",messageExpression="self.filter(k, k in ['agents.submit'] && !(self[k].trim() in ['lead', 'anyone']))[0] + ' must be one of lead, anyone'"
	// +kubebuilder:validation:XValidation:rule="self.all(k, !(k in ['decide.standIn']) || (self[k].trim() in ['allow', 'deny']))",messageExpression="self.filter(k, k in ['decide.standIn'] && !(self[k].trim() in ['allow', 'deny']))[0] + ' must be one of allow, deny'"
	// +optional
	Values map[string]PolicyValue `json:"values,omitempty"`
}

// DueTime is the project's convention for date-only due dates.
type DueTime struct {
	// At is a time of day, "HH:MM".
	// +kubebuilder:validation:Pattern=`^([01][0-9]|2[0-3]):[0-5][0-9]$`
	At string `json:"at"`
	// TimeZone is an IANA zone name (default UTC).
	// +optional
	TimeZone string `json:"timeZone,omitempty"`
}

// DueOn is when a date-only due date ("2026-10-23") falls under the
// convention d (nil: 18:00 UTC).
func (d *DueTime) DueOn(date string) (time.Time, error) {
	at, tz := "18:00", "UTC"
	if d != nil {
		at = d.At
		if d.TimeZone != "" {
			tz = d.TimeZone
		}
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.Time{}, err
	}
	return time.ParseInLocation("2006-01-02 15:04", date+" "+at, loc)
}

// DeadlinePolicy chooses the deadlines the farm suggests for a class's
// jobs that have none of their own.
type DeadlinePolicy struct {
	// Class is the work class the policy applies to.
	Class string `json:"class"`
	// Kind: achievable (the earliest time the job can finish at Quantile
	// without making another job late, rounded up), sessions (the next of
	// a calendar of review sessions; a job not expected to make it keeps
	// it and is offered the following one), or turnaround (submission
	// plus Turnaround).
	// +kubebuilder:validation:Enum=achievable;sessions;turnaround
	Kind string `json:"kind"`
	// Sessions are times of day, "HH:MM", in TimeZone, on Weekdays
	// ("Mon".."Sun"; every day when empty).
	// +optional
	Sessions []string `json:"sessions,omitempty"`
	// +optional
	Weekdays []string `json:"weekdays,omitempty"`
	// TimeZone is an IANA zone name (default UTC).
	// +optional
	TimeZone string `json:"timeZone,omitempty"`
	// Turnaround is a duration ("24h") for kind turnaround.
	// +optional
	Turnaround string `json:"turnaround,omitempty"`
	// Quantile is the finish percentile a suggestion must meet, "0.95" by
	// default (forecast.DefaultQuantile); a lower one, such as "0.8",
	// suggests earlier deadlines that are missed more often.
	// +optional
	Quantile string `json:"quantile,omitempty"`
	// Round ("15m") and MinLead ("15m") shape achievable deadlines.
	// +optional
	Round string `json:"round,omitempty"`
	// +optional
	MinLead string `json:"minLead,omitempty"`
	// MaxRevisions caps how often a suggestion moves before it settles
	// (default 2).
	// +optional
	MaxRevisions *int32 `json:"maxRevisions,omitempty"`
}

// Quota is a project's entitlement in one pool.
type Quota struct {
	Pool string `json:"pool"`
	// +kubebuilder:validation:Minimum=0
	Nominal int32 `json:"nominal"`
	// +kubebuilder:validation:Minimum=0
	// +optional
	BorrowingLimit *int32 `json:"borrowingLimit,omitempty"`
}

// ProjectStatus is what the pin move recorded for the project's store.
// A Project's problems are refused where they are written (admission) or
// met (the Materialization or job that needs the store or the grant), so
// the Project carries no condition of its own.
type ProjectStatus struct {
	// Renames is the C4 ID of the project store's renames table: one line
	// per view a c4 library change gave a new ID, "<old> <new>" (DESIGN
	// section 2.1). A reader given a view's ID from outside what it wrote
	// resolves it through the table (view.ResolveOld). Written by
	// `c4-operator migrate-pin`, after every record the table names is
	// stored.
	// +optional
	// +kubebuilder:validation:Pattern=`^c4[1-9A-HJ-NP-Za-km-z]{88}$`
	Renames string `json:"renames,omitempty"`
}

// Project is a unit of data isolation: its namespaces, its store and
// credentials, the trees it may use, and its share of the farm.
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Isolation",type=string,JSONPath=`.spec.isolation`
// +kubebuilder:printcolumn:name="Access",type=string,JSONPath=`.spec.store.access`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type Project struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ProjectSpec   `json:"spec,omitempty"`
	Status ProjectStatus `json:"status,omitempty"`
}

// ProjectList is a list of Projects.
// +kubebuilder:object:root=true
type ProjectList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Project `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Project{}, &ProjectList{})
}

// Partition is the cache partition a project's objects live in on every
// tier: the project itself in Strict isolation, its sharing group in
// Shared.
func (p *Project) Partition() string {
	if p.Spec.Isolation == IsolationShared && p.Spec.SharingGroup != "" {
		return "g-" + p.Spec.SharingGroup
	}
	return "p-" + p.Name
}

// Restricted reports whether the project may materialize only granted
// trees. Grants listed under scope Store (which validation reports) are
// still enforced: the stricter reading wins.
func (p *Project) Restricted() bool {
	return p.Spec.Scope == ScopeGrants || len(p.Spec.Grants) > 0
}

// AccessMode returns the store access mode with its default.
func (p *Project) AccessMode() StoreAccess {
	if p.Spec.Store.Access == "" {
		return AccessTiered
	}
	return p.Spec.Store.Access
}
