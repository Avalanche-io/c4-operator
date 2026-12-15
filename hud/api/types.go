// Package api is the HUD's wire contract (internal/hud/API.md) as Go
// types, shared by the real backend (internal/hud/server) and the mock
// (cmd/hudmock in the c4-hud repository), so the two cannot drift apart.
package api

import (
	"encoding/json"
	"time"
)

// Viewer is who the response is filtered for.
type Viewer struct {
	User     string   `json:"user"`
	Projects []string `json:"projects"`
	All      bool     `json:"allProjects"`
	// Role picks the viewer's starting mode and level: artist, supervisor,
	// producer, wrangler, farm-admin, facilities or pipeline-td. Empty:
	// the HUD guesses from All (wrangler) or not (artist).
	Role string `json:"role,omitempty"`
	// Parties are the outside parties the viewer speaks for (groups
	// c4:party:<name> or c4-party-<name>): a party's wait takes a member.
	Parties []string `json:"parties,omitempty"`
	// Unit is set when the viewer is a unit holding its pod's HUD token:
	// what its tool lets it do.
	Unit *UnitViewer `json:"unit,omitempty"`
	// Solo: the farm is this one person's (a local farm's installer), so
	// the HUD opens on what needs them.
	Solo bool `json:"solo,omitempty"`
	// DevBy is set, on the server only, when the viewer is a development
	// viewer (?as=): how the request was let use one, "token" or
	// "cookie" (the installer's secret) or "open" (open development
	// viewers). Never on the wire.
	DevBy string `json:"-"`
	// Groups are the groups the viewer signed in with, kept so the jobs
	// the HUD makes for them record them. Never sent.
	Groups []string `json:"-"`
	// MakeParties: the viewer may make a party (POST /parties), by the
	// same guard and farm admin's right the route takes. BindingOwner:
	// the viewer is the farm binding's owner. MakeOwnParty: that owner,
	// while no Party of their name exists, may make their own person
	// Party without the farm admin's right. Set on the snapshot's,
	// events' and needs-me's viewer.
	// Party is the viewer's own person Party, by a sign-in it lists, or
	// "" for none.
	Party        string `json:"party,omitempty"`
	MakeParties  bool   `json:"makeParties,omitempty"`
	BindingOwner bool   `json:"bindingOwner,omitempty"`
	MakeOwnParty bool   `json:"makeOwnParty,omitempty"`
}

// Hold is one reason a job's units are held back. Kind is grant, tools or
// child; Child names the held child job (kind child); Message says why,
// in the farm's words.
type Hold struct {
	Kind    string    `json:"kind"`
	Message string    `json:"message"`
	Child   string    `json:"child,omitempty"`
	Since   time.Time `json:"since"`
}

// UnitViewer is a unit acting on c4 through the HUD: its job, and its
// grant (read, job or project).
type UnitViewer struct {
	Namespace string `json:"namespace"`
	Job       string `json:"job"`
	// JobUID is the job's UID, from the unit pod's controller reference:
	// a job made again under the same name is another.
	JobUID string `json:"jobUID,omitempty"`
	Unit   string `json:"unit"`
	Grant  string `json:"grant"`
	// Agent is the agent the unit runs, from its pod's agent label (the
	// queue's), "" for none.
	Agent string `json:"agent,omitempty"`
	// Attempt is the attempt the unit's pod runs, from the queue's
	// annotation on it: a unit signs as that attempt.
	Attempt int `json:"attempt,omitempty"`
}

// Roles a viewer can have (Viewer.Role).
var Roles = []string{"artist", "supervisor", "producer", "wrangler", "farm-admin", "facilities", "pipeline-td"}

// Sees reports whether the viewer may see a project's jobs and objects.
func (v *Viewer) Sees(project string) bool {
	if v == nil {
		return false
	}
	for _, p := range v.Projects {
		if p == project {
			return true
		}
	}
	return false
}

// BurstOffer is the smallest burst that restores a job's deadline.
type BurstOffer struct {
	Pool          string  `json:"pool"`
	Slots         int     `json:"slots"`
	Cost          float64 `json:"cost"`
	NeedsApproval bool    `json:"needsApproval"`
}

// MoveOffer (experimental) is a move of a job's inputs to another site's
// pool that restores its deadline (sched.Stage): how (via move,
// recompute or reuse; staging when under way), over which channel, what
// it costs and how long until the job can start there.
type MoveOffer struct {
	Pool          string  `json:"pool"`
	Via           string  `json:"via"`
	Channel       string  `json:"channel,omitempty"`
	Cost          float64 `json:"cost"`
	DelaySeconds  float64 `json:"delaySeconds"`
	Slots         int     `json:"slots"`
	NeedsApproval bool    `json:"needsApproval"`
	Why           string  `json:"why,omitempty"`
}

type Snapshot struct {
	Now      time.Time  `json:"now"`
	Viewer   *Viewer    `json:"viewer"`
	Farm     Farm       `json:"farm"`
	Pools    []Pool     `json:"pools"`
	Classes  []Class    `json:"classes"`
	Projects []Project  `json:"projects"`
	Jobs     []Job      `json:"jobs"`
	Nodes    []Node     `json:"nodes"`
	Tiers    Tiers      `json:"tiers"`
	Capacity []Capacity `json:"capacity"`
	Usage    Usage      `json:"usage"`
	// Sites place nodes on a map; omitted when the farm declares none.
	Sites []Site `json:"sites,omitempty"`
	// Gates are the one-slot resources a project's jobs pass first come,
	// first served (a merge gate), each with its holder and line.
	Gates []Gate `json:"gates,omitempty"`
	// Incidents group what needs attention by root cause: one item per
	// cause, its symptoms folded in, with an ordered checklist (needs
	// first, most work first). Always present, so a client never groups
	// on its own.
	Incidents []Incident `json:"incidents"`
	// Observed are the Claude Code sessions the viewer's own machines
	// report (c4-agent observe, posted by each host runner), farm members
	// or not. Only an owner of a pool the runner's node is in sees them;
	// anyone else gets none, not even a count.
	Observed []ObservedSession `json:"observed,omitempty"`
}

// ObservedSession is one Claude Code session a host runner observed on its
// machine: c4-agent observe's row as the runner posted it, plus where it
// came from (Machine, Node), whom it is shown to (Owners) and when.
type ObservedSession struct {
	Session string `json:"session"`
	Name    string `json:"name,omitempty"`
	Kind    string `json:"kind"`
	Running bool   `json:"running"`
	// Word is its state in one word: needs you, at its limit, working,
	// failed, idle, done or stopped.
	Word string `json:"word"`
	// NeedsYou is the one thing that needs its person, or "".
	NeedsYou       string          `json:"needsYou,omitempty"`
	Cwd            string          `json:"cwd,omitempty"`
	StartedAt      *time.Time      `json:"startedAt,omitempty"`
	LastActive     *time.Time      `json:"lastActive,omitempty"`
	TurnAge        string          `json:"turnAge,omitempty"`
	BackgroundOpen int             `json:"backgroundOpen"`
	Usage          json.RawMessage `json:"usage,omitempty"`
	Limit          json.RawMessage `json:"limit,omitempty"`
	Transcript     string          `json:"transcript,omitempty"`
	// OnFarm: a member C4 runs (registered with c4-agent).
	OnFarm bool `json:"onFarm"`
	// Turns are a session's latest turns (at most 200, oldest first) of
	// TurnsTotal, its frames of work; Turn, on a worker's row, is the
	// turn of its starter's that started it. The snapshot's rows leave
	// Turns out: the session's lead entry in jobs carries them.
	Turns      []ObservedTurn `json:"turns,omitempty"`
	TurnsTotal int            `json:"turnsTotal,omitempty"`
	Turn       int            `json:"turn,omitempty"`
	// TurnLimit caps a session's turns, when something it runs under
	// (a workflow's lane) says so. Observing reads none yet; with one,
	// the lead entry plans the turns to come and gives an ETA.
	TurnLimit int `json:"turnLimit,omitempty"`
	// Parent, on a worker's row or a background session's, is the session
	// or worker that started it (ParentClaimed: matched, not recorded);
	// WaitsOn is lead or person while a worker waits on one of them.
	Parent        string `json:"parent,omitempty"`
	ParentClaimed bool   `json:"parentClaimed,omitempty"`
	Description   string `json:"description,omitempty"`
	WaitsOn       string `json:"waitsOn,omitempty"`
	AgentType     string `json:"agentType,omitempty"`
	Model         string `json:"model,omitempty"`
	Depth         int    `json:"depth,omitempty"`
	WorkersDone   int    `json:"workersDone,omitempty"`
	// Account is an opaque label of the sign-in a session runs under:
	// sessions that share it share one usage limit.
	Account    string    `json:"account,omitempty"`
	Weighted   float64   `json:"weighted,omitempty"`
	Machine    string    `json:"machine"`
	Node       string    `json:"node"`
	Owners     []string  `json:"owners"`
	ObservedAt time.Time `json:"observedAt"`
	PostedAt   time.Time `json:"postedAt"`
}

// ObservedTurn is one turn of an observed session, from the record that
// started it to its last, with what it used. State is done, running (the
// session works) or waiting (it ended on a call with no result).
type ObservedTurn struct {
	Index    int       `json:"index"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Tokens   int64     `json:"tokens"`
	Weighted float64   `json:"weighted"`
	State    string    `json:"state"`
}

// ObservedReport is POST /nodes/{node}/observed: a host runner's report of
// its machine's sessions (c4-agent observe --json).
type ObservedReport struct {
	Machine    string    `json:"machine"`
	ObservedAt time.Time `json:"observedAt"`
	// Owners are the runner's --owner users, whose machine it is.
	Owners   []string          `json:"owners"`
	Sessions []ObservedSession `json:"sessions"`
}

// NeedsMe is GET /needs-me: only what this viewer may act on now, the
// one-person view. Open questions of the jobs they own, decisions a wait
// addresses to them or their party, and bursts waiting for their
// approval, most urgent first. Each item's actions are ones the viewer may
// take: the same rules as the controls decide what is listed.
type NeedsMe struct {
	Now    time.Time     `json:"now"`
	Viewer *Viewer       `json:"viewer"`
	Items  []NeedsMeItem `json:"items"`
}

// NeedsMeItem is one thing waiting for the viewer.
type NeedsMeItem struct {
	// ID is question:<ns>/<job>/<unit>, decision:<ns>/<job>/<unit> or
	// burst:<pool>.
	ID string `json:"id"`
	// Kind is question (a unit stopped for information), decision (a wait
	// for the viewer) or burst (capacity waiting for approval).
	Kind     string `json:"kind"`
	Job      string `json:"job,omitempty"`
	Project  string `json:"project,omitempty"`
	Unit     *int   `json:"unit,omitempty"`
	UnitName string `json:"unitName,omitempty"`
	Title    string `json:"title"`
	// Ask is the question or the wait's ask; Why, the unit's reason.
	Ask string `json:"ask,omitempty"`
	Why string `json:"why,omitempty"`
	// State is raised or pressing (a question), open (a decision) or
	// pending (a burst); Severity is urgent once pressing, else warning.
	State    string    `json:"state"`
	Severity string    `json:"severity"`
	Since    time.Time `json:"since"`
	// AnswerBy is the latest an answer keeps the job on time.
	AnswerBy    *time.Time      `json:"answerBy,omitempty"`
	PressingWhy string          `json:"pressingWhy,omitempty"`
	Choices     []string        `json:"choices,omitempty"`
	Actions     []NeedsMeAction `json:"actions"`
	// Href is the HUD route to what it is about.
	Href string `json:"href,omitempty"`
	// Open is how to answer an observed session (kind session): it has
	// no farm control, only its own Claude Code (claude --resume <id>).
	Open string `json:"open,omitempty"`
}

// NeedsMeAction is one button: its words, the control, and the request
// that gives it (POST Path with Body; a question's answer or a
// withdrawal's why is the person's to add).
type NeedsMeAction struct {
	Act    string         `json:"act"`
	Action string         `json:"action"`
	Path   string         `json:"path"`
	Body   map[string]any `json:"body,omitempty"`
}

// Incident is one root cause and what it caused.
type Incident struct {
	ID string `json:"id"`
	// NeedsYou: a person must act (failures after their retries, a
	// decision that is the viewer's or a party's); false when the farm is
	// handling it (machines that stopped reporting, work moved).
	NeedsYou bool   `json:"needsYou"`
	Title    string `json:"title"`
	Detail   string `json:"detail,omitempty"`
	// Count of CountOf ("24", "frames moved").
	Count   int       `json:"count"`
	CountOf string    `json:"countOf,omitempty"`
	Jobs    []string  `json:"jobs"`
	Since   time.Time `json:"since"`
	// State is open, or acknowledged once every job in it has someone on
	// it (its failed units taken or assigned).
	State string `json:"state"`
	// Severity, when set, grades it: warning (at risk) or urgent.
	Severity  string         `json:"severity,omitempty"`
	Checklist []IncidentStep `json:"checklist"`
}

// IncidentStep is one step of an incident's checklist: a label, the
// button's words (Act), and a link (Href, a HUD route) or a job control
// (Action on Job, for Units).
type IncidentStep struct {
	Label  string `json:"label"`
	Act    string `json:"act,omitempty"`
	Href   string `json:"href,omitempty"`
	Action string `json:"action,omitempty"`
	Job    string `json:"job,omitempty"`
	Units  string `json:"units,omitempty"`
	Done   bool   `json:"done,omitempty"`
}

// Gate is a gate and the units at it.
type Gate struct {
	Namespace string     `json:"namespace"`
	Name      string     `json:"name"`
	Holder    *GateUnit  `json:"holder,omitempty"`
	Waiting   []GateUnit `json:"waiting"`
}

// GateUnit is a unit at a gate: its job, index and name, when it joined
// the line, and when it is expected to pass.
type GateUnit struct {
	Job         string     `json:"job"`
	Unit        int        `json:"unit"`
	Name        string     `json:"name,omitempty"`
	Since       *time.Time `json:"since,omitempty"`
	ExpectStart *time.Time `json:"expectStart,omitempty"`
}

// Site is a place the farm's nodes run: a studio machine room or a cloud
// region. Nodes join a site by region, and the site's localities are the
// node localities (racks, zones) it holds.
type Site struct {
	Name       string   `json:"name"`
	Label      string   `json:"label"`
	Region     string   `json:"region"`
	Lat        float64  `json:"lat"`
	Lon        float64  `json:"lon"`
	Kind       string   `json:"kind"` // onprem or cloud
	Localities []string `json:"localities"`
	// TZ is the site's time zone, an IANA name (America/New_York), so a
	// site's clock can show its local time; empty shows the viewer's.
	TZ string `json:"tz,omitempty"`
}

// Usage is metered use. Billing is by cluster-hours, container-hours or
// a production window, never by bytes; bytes avoided is the savings proof.
type Usage struct {
	ClusterHours      float64          `json:"clusterHours"`
	ContainerHours    []ContainerHours `json:"containerHours"`
	GPUHours          []GPUHours       `json:"gpuHours"`
	ProductionWindows []Window         `json:"productionWindows"`
}

type ContainerHours struct {
	Project string  `json:"project"`
	Pool    string  `json:"pool"`
	Hours   float64 `json:"hours"`
}

type GPUHours struct {
	Project string  `json:"project"`
	Hours   float64 `json:"hours"`
}

type Window struct {
	Project string    `json:"project"`
	Name    string    `json:"name"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Active  bool      `json:"active"`
}

type Farm struct {
	// ActOn is the farm itself as an act names it (farm:<farm ID>): the
	// binding, and a host enrolment's farm, are acts on it.
	ActOn *ActOn `json:"actOn,omitempty"`

	SlotsUsed          int     `json:"slotsUsed"`
	SlotsTotal         int     `json:"slotsTotal"`
	QueuedUnits        int     `json:"queuedUnits"`
	UnitsPerHour       int     `json:"unitsPerHour"`
	FailuresLastHour   int     `json:"failuresLastHour"`
	BurstSlots         int     `json:"burstSlots"`
	BurstCostPerHour   float64 `json:"burstCostPerHour"`
	BytesMaterialized  float64 `json:"bytesMaterialized"`
	BytesFetchedStore  float64 `json:"bytesFetchedFromStore"`
	BytesAvoided       float64 `json:"bytesAvoided"`
	OtherProjectsSlots int     `json:"otherProjectsSlots"`
}

type Pool struct {
	Name  string         `json:"name"`
	Attrs map[string]any `json:"attrs"`
	Slots int            `json:"slots"`
	Used  int            `json:"used"`
	// UsedOutside counts its nodes' observed sessions in use outside the
	// queue (Node.UsedOutside). Never slots: nothing schedules on it.
	UsedOutside     int        `json:"usedOutside,omitempty"`
	CostPerSlotHour float64    `json:"costPerSlotHour"`
	Burst           *PoolBurst `json:"burst,omitempty"`
}

type PoolBurst struct {
	// Approve is the capacity request waiting for approval, as an act on
	// it names it, when one waits (POST /pools/{pool}/approve).
	Approve *ActOn `json:"approve,omitempty"`

	MaxSlots            int     `json:"maxSlots"`
	ProvisioningSeconds float64 `json:"provisioningSeconds"`
	CostPerSlotHour     float64 `json:"costPerSlotHour"`
	Requested           int     `json:"requested"`
	Provisioned         int     `json:"provisioned"`
}

type Class struct {
	Name   string         `json:"name"`
	Driver string         `json:"driver"`
	SLO    map[string]any `json:"slo"`
	Lens   string         `json:"lens"`
}

type Project struct {
	Name string `json:"name"`
	// ActOn is the project as an act that makes something in it names it:
	// a grant, a submission.
	ActOn *ActOn `json:"actOn,omitempty"`
	// Root is where the project's trees mount in its units (Project
	// spec.root, /show by default).
	Root              string           `json:"root"`
	Quotas            []map[string]any `json:"quotas"`
	BurstSpendToday   float64          `json:"burstSpendToday"`
	BurstBudgetPerDay float64          `json:"burstBudgetPerDay"`
	BytesAvoided      float64          `json:"bytesAvoided"`
	WorkerHours       []map[string]any `json:"workerHours"`
	GPUHours          float64          `json:"gpuHours"`
}

// Spend is a job's spend so far: slot time at its pools' rates and model
// tokens at the prices its model units reported, in US dollars, and the
// model units' share of it (DESIGN.md 10.6, Procedural and model units).
type Spend struct {
	ModelUnits      int   `json:"modelUnits"`
	ProceduralUnits int   `json:"proceduralUnits"`
	ModelTokens     int64 `json:"modelTokens"`
	UnpricedTokens  int64 `json:"unpricedTokens,omitempty"`
	// The token classes, raw, and model tokens weighted by price
	// (input-equivalents); a dollar of output is not a dollar of cache
	// reads.
	InputTokens            int64   `json:"inputTokens,omitempty"`
	OutputTokens           int64   `json:"outputTokens,omitempty"`
	CacheReadTokens        int64   `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens       int64   `json:"cacheWriteTokens,omitempty"`
	WeightedTokens         int64   `json:"weightedTokens,omitempty"`
	UnpricedWeightedTokens int64   `json:"unpricedWeightedTokens,omitempty"`
	EstimatedTokenCost     float64 `json:"estimatedTokenCost,omitempty"`
	ModelShareBasis        string  `json:"modelShareBasis,omitempty"`
	TokenCost              float64 `json:"tokenCost"`
	ModelSlotCost          float64 `json:"modelSlotCost"`
	ProceduralSlotCost     float64 `json:"proceduralSlotCost"`
	ModelShare             float64 `json:"modelShare"`
	// Incomplete, when set, says the token spend is at least what is
	// shown: a model unit's usage could not be read from some time on.
	Incomplete string `json:"incomplete,omitempty"`
}

// Measure is a job's own measure of done: value of the target, from the
// latest reading a unit reported.
type Measure struct {
	Name   string    `json:"name,omitempty"`
	Value  int64     `json:"value"`
	Of     int64     `json:"of,omitempty"`
	Done   bool      `json:"done"`
	At     time.Time `json:"at,omitempty"`
	Detail string    `json:"detail,omitempty"`
	// Required: the job is done only when the measure is.
	Required bool `json:"required,omitempty"`
}

type Counts struct {
	Total       int `json:"total"`
	Unevaluated int `json:"unevaluated"`
	Queued      int `json:"queued"`
	Blocked     int `json:"blocked"`
	Running     int `json:"running"`
	Retrying    int `json:"retrying"`
	Succeeded   int `json:"succeeded"`
	Failed      int `json:"failed"`
	Held        int `json:"held"`
	// The phases a person is shown (each unit in exactly one count):
	// Preflight preparing to run; Running the first attempt working,
	// Retrying a later one; Backoff a failed attempt waiting for its
	// retry; Egress done, output still moving; Accepted failed and
	// accepted by a person.
	Preflight int `json:"preflight,omitempty"`
	Backoff   int `json:"backoff,omitempty"`
	Egress    int `json:"egress,omitempty"`
	Accepted  int `json:"accepted,omitempty"`
	// Waits counts wait units waiting for their decision ("waits for").
	Waits int `json:"waits,omitempty"`
	// Planned counts generators not evaluated yet (also Unevaluated, the
	// older name), Flagged units a review escalated to a person.
	Planned int `json:"planned,omitempty"`
	Flagged int `json:"flagged,omitempty"`
	// Locked counts units waiting for a unit that holds what they claim.
	Locked int `json:"locked,omitempty"`
	// Reused counts succeeded units that ran nothing: an earlier run of
	// the same computation gave their output (also in Succeeded).
	Reused int `json:"reused,omitempty"`
	// Superseded counts units a review ended because it chose others:
	// done, not accepted, out of the job's output.
	Superseded int `json:"superseded,omitempty"`
	// Needs counts units stopped on an open question (Job.Needs): not
	// failed; the job is held until each is answered or withdrawn.
	Needs int `json:"needs,omitempty"`
	// Withdrawn counts units its lead withdrew before they started
	// (c4_plan): done for what follows them, never run. Held also counts
	// the units its lead planned and has not released.
	Withdrawn int `json:"withdrawn,omitempty"`
}

type States struct {
	Unevaluated string `json:"unevaluated"`
	Queued      string `json:"queued"`
	Blocked     string `json:"blocked"`
	Running     string `json:"running"`
	Retrying    string `json:"retrying"`
	Succeeded   string `json:"succeeded"`
	Failed      string `json:"failed"`
	Preflight   string `json:"preflight,omitempty"`
	Backoff     string `json:"backoff,omitempty"`
	Egress      string `json:"egress,omitempty"`
	Accepted    string `json:"accepted,omitempty"`
	Waits       string `json:"waits,omitempty"`
	Planned     string `json:"planned,omitempty"`
	Flagged     string `json:"flagged,omitempty"`
	Locked      string `json:"locked,omitempty"`
	Superseded  string `json:"superseded,omitempty"`
	Needs       string `json:"needs,omitempty"`
	// Held are the units its lead planned and has not released, and
	// Withdrawn those it retired before they started (c4_plan).
	Held      string `json:"held,omitempty"`
	Withdrawn string `json:"withdrawn,omitempty"`
}

type Objective struct {
	Type                 string     `json:"type"`
	Deadline             *time.Time `json:"deadline,omitempty"`
	LatencyTargetSeconds float64    `json:"latencyTargetSeconds,omitempty"`
	From                 string     `json:"from,omitempty"`
	// Source is where the deadline comes from: spec (a person, a tool or
	// tracking), milestone (a Milestone covering the job), suggested (the
	// farm), or class (the class's objective).
	Source string `json:"source,omitempty"`
	// Milestone names the Milestone when Source is milestone.
	Milestone string `json:"milestone,omitempty"`
	// Mode is who owns the deadline: Pinned, Suggested or Tracking.
	Mode string `json:"mode,omitempty"`
	// Suggestion is the farm's suggested deadline, when it made one.
	Suggestion *Suggestion `json:"suggestion,omitempty"`
}

// Suggestion is a suggested deadline and how it got there.
type Suggestion struct {
	Deadline time.Time `json:"deadline"`
	// State is Estimating (it may still move later if at risk) or
	// Settled. The farm never moves a suggestion earlier.
	State string `json:"state"`
	// Policy is achievable, sessions or turnaround; Quantile the finish
	// percentile it meets (0.95 by default: suggestions are generous, and
	// tightening is the person's choice).
	Policy       string  `json:"policy"`
	Quantile     float64 `json:"quantile"`
	Revisions    int     `json:"revisions"`
	MaxRevisions int     `json:"maxRevisions"`
	// NextSession is the following session, offered when the job is not
	// expected to make the suggested one.
	NextSession *time.Time           `json:"nextSession,omitempty"`
	History     []SuggestionRevision `json:"history"`
	// AtRisk: the job's finish at Quantile is now after the suggestion
	// (the HUD shows it in orchid).
	AtRisk bool `json:"atRisk,omitempty"`
}

// SuggestionRevision is one value a suggestion took, with its signed
// record.
type SuggestionRevision struct {
	At            time.Time `json:"at"`
	Deadline      time.Time `json:"deadline"`
	UnitsMeasured int       `json:"unitsMeasured"`
	Record        string    `json:"record,omitempty"`
	// Reason is first, or at-risk for a later move the farm made because
	// the suggestion was at risk.
	Reason string `json:"reason,omitempty"`
}

// Band is a finish forecast: the times by which a job finishes with
// probability 50, 80, 90 and 95%.
type Band struct {
	P50 time.Time `json:"p50"`
	P80 time.Time `json:"p80"`
	P90 time.Time `json:"p90"`
	P95 time.Time `json:"p95"`
}

// DeadlineOptions is GET /jobs/{ns}/{name}/deadline-options: what each
// candidate deadline would take.
type DeadlineOptions struct {
	Job        string           `json:"job"`
	Now        time.Time        `json:"now"`
	Policy     string           `json:"policy"`
	Quantile   float64          `json:"quantile"`
	Deadline   *time.Time       `json:"deadline,omitempty"`
	Band       *Band            `json:"band,omitempty"`
	Achievable *time.Time       `json:"achievable,omitempty"`
	Floor      time.Time        `json:"floor"`
	FloorWhy   string           `json:"floorWhy"`
	Options    []DeadlineOption `json:"options"`
}

// DeadlineOption is the readout for one candidate time.
type DeadlineOption struct {
	At time.Time `json:"at"`
	// Label names a choice the queue offered ("dailies session Tue
	// 08:00"); empty for a time the caller gave.
	Label  string  `json:"label,omitempty"`
	Band   *Band   `json:"band,omitempty"`
	Meets  int     `json:"meets"`
	OnTime bool    `json:"onTime"`
	Boost  float64 `json:"boost,omitempty"`
	Burst  *Burst  `json:"burst,omitempty"`
	// Displaces counts the jobs this deadline would make late; Displaced
	// names those in the viewer's projects, and Unnamed counts the rest.
	Displaces int        `json:"displaces"`
	Displaced []string   `json:"displaced"`
	Unnamed   int        `json:"unnamed"`
	Floor     *time.Time `json:"floor,omitempty"`
	FloorWhy  string     `json:"floorWhy,omitempty"`
}

// Burst is the burst capacity that would serve a deadline.
type Burst struct {
	Slots     map[string]int `json:"slots"`
	Pools     []string       `json:"pools"`
	Cost      float64        `json:"cost"`
	Closes    bool           `json:"closes"`
	Automatic bool           `json:"automatic"`
	Why       string         `json:"why,omitempty"`
}

type Estimate struct {
	RemainingSeconds    float64   `json:"remainingSeconds"`
	P90RemainingSeconds float64   `json:"p90RemainingSeconds"`
	EtaP50              time.Time `json:"etaP50"`
	EtaP90              time.Time `json:"etaP90"`
	// NoETA, when set, says why the job has no ETA (held, suspended,
	// waiting for capacity, no deadline). EtaP50 and EtaP90 then carry the
	// snapshot's time, never a past start or the zero time; show the reason,
	// not a time.
	NoETA           string      `json:"noEta,omitempty"`
	RequiredSlots   float64     `json:"requiredSlots"`
	AttainableSlots float64     `json:"attainableSlots"`
	RunningSlots    int         `json:"runningSlots"`
	SlackSeconds    float64     `json:"slackSeconds"`
	Feasible        bool        `json:"feasible"`
	Message         string      `json:"message,omitempty"`
	Burst           *BurstOffer `json:"burst,omitempty"`
	Move            *MoveOffer  `json:"move,omitempty"`
	// EtaP80 and EtaP95 complete the band etaP50 and etaP90 begin.
	EtaP80 *time.Time `json:"etaP80,omitempty"`
	EtaP95 *time.Time `json:"etaP95,omitempty"`
	// Calibrated says the band comes from finished jobs' outcomes.
	Calibrated bool `json:"calibrated"`
	// Risk is the deadline risk a person is shown: none, atRisk,
	// willMiss or missed (WorkEstimate.Risk).
	Risk string `json:"risk,omitempty"`
	// NoHistory says the estimate rests on the class default
	// (WorkEstimate.NoHistory): little is known of the job's cost until
	// its first units finish. The ETAs are then the class default's guess,
	// SlackSeconds is 0 and the job is not at risk; show "no history yet:
	// the first frames set the estimate" in place of a slack.
	NoHistory bool `json:"noHistory,omitempty"`
}

type Input struct {
	Materialization string `json:"materialization,omitempty"`
	View            string `json:"view,omitempty"`
	FromJob         string `json:"fromJob,omitempty"`
}

type Job struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// UID and SpecDigest are what a signed act on the job names (act/v1):
	// its subject is workjob:<namespace>/<name>@<uid>, with SpecDigest as
	// its sha256, the SHA-256 of the job's spec as the farm serves it
	// (queue.SpecDigest). An act on a spec that has changed since is
	// refused, so a person signs only what they saw.
	UID        string `json:"uid,omitempty"`
	SpecDigest string `json:"specDigest,omitempty"`
	Project    string `json:"project"`
	Class      string `json:"class"`
	Driver     string `json:"driver"`
	Owner      string `json:"owner,omitempty"`
	// ToolTest names the tool a job tests when publishing it: its outcome
	// is the publisher's (the tool's versions), never a person's to-do,
	// and it offers no requeue or accept.
	ToolTest string `json:"toolTest,omitempty"`
	// TrackerRef is the tracker entity the job serves
	// (<tracker>/<type>/<id>), when a tracker's sync submitted it.
	TrackerRef string `json:"trackerRef,omitempty"`
	// TrackerURL is where a person opens that entity, as the tracker
	// links it: http(s), or a path on the HUD's own host.
	TrackerURL string `json:"trackerURL,omitempty"`
	// Note is the note: of the submission the job came from.
	Note         string    `json:"note,omitempty"`
	Phase        string    `json:"phase"`
	Order        string    `json:"order"`
	Units        Counts    `json:"units"`
	UnitStates   States    `json:"unitStates"`
	Objective    Objective `json:"objective"`
	Estimate     Estimate  `json:"estimate"`
	Rank         int       `json:"rank"`
	Pools        []string  `json:"pools"`
	Inputs       []Input   `json:"inputs"`
	Output       *Output   `json:"output,omitempty"`
	DependsOn    []string  `json:"dependsOn"`
	CreatedAt    time.Time `json:"createdAt"`
	Nudge        Nudge     `json:"nudge"`
	HeavyRegions []Heavy   `json:"heavyRegions,omitempty"`
	Blacklist    []string  `json:"blacklist,omitempty"`
	// Shot is the job's c4.avalanche.io/shot label: the jobs of one shot
	// (sim, render, comp, transcode) are drawn as one sheet.
	Shot string `json:"shot,omitempty"`
	// Work is the job's progress weighted by work, in slot-seconds.
	Work Work `json:"work"`
	// NeedsPerson is set while the job waits on a person.
	NeedsPerson *NeedsPerson `json:"needsPerson,omitempty"`
	// Lead is set on a lead's job (c4.avalanche.io/lead-session): whether
	// its lead may still add workers, and when and why it closed.
	Lead *Lead `json:"lead,omitempty"`
	// Plan is what its lead's edits to its plan did (c4_plan): the latest
	// calls, the units withdrawn and the order.
	Plan *LeadPlan `json:"plan,omitempty"`
	// NoNetwork is set once a unit of a job that names no tool has run:
	// the farm's sentence for why it reached no network (its Network
	// condition).
	NoNetwork string `json:"noNetwork,omitempty"`
	// Held says why the job's units are held back while it is otherwise
	// ready: a grant that no longer serves, a tool not ready, or a child
	// job a unit submitted that is itself held.
	Held []Hold `json:"held,omitempty"`
	// Measure is the job's own measure of done, when it declares one.
	Measure *Measure `json:"measure,omitempty"`
	// Spend splits what the job cost between procedural and model units.
	Spend *Spend `json:"spend,omitempty"`
	// Forecast is set on a forecast job (spec.forecast, DESIGN.md 10.12):
	// work expected, never run, as it is sized now.
	Forecast *JobForecast `json:"forecast,omitempty"`
	// ModelShare is the share of the job's work (slot time, every attempt)
	// that model units did, 0 to 1; absent before any unit ran. Spend's
	// ModelShare is their share of the cost.
	ModelShare *float64 `json:"modelShare,omitempty"`
	// Acks are the standing acknowledgements of failed units.
	Acks []Ack `json:"acks,omitempty"`
	// Causes are the job's failures and flags grouped by cause, newest
	// last (status.causes).
	Causes []Cause `json:"causes,omitempty"`
	// CausesDropped counts the older causes status no longer keeps
	// (status.causesDropped): Causes is the whole list only when it is 0.
	CausesDropped int `json:"causesDropped,omitempty"`
	// Waits are what the job waits for: its wait units (a ruling, an
	// approval, an outside party, a clock) and units a review escalated,
	// open and decided.
	Waits []Wait `json:"waits,omitempty"`
	// Rounds are the job's loops: generators run as bounded rounds of
	// siblings.
	Rounds []Rounds `json:"rounds,omitempty"`
	// Steers are the latest messages sent to the job's units while they
	// run.
	Steers []Steer `json:"steers,omitempty"`
	// Needs are the units that stopped for information their brief
	// lacked: what each asked for, and what was supplied.
	Needs []Needs `json:"needs,omitempty"`
	// Asks are the latest questions the job's units asked one another,
	// and their answers.
	Asks []Ask `json:"asks,omitempty"`
	// Branches are the git branches the job's blocks worked on, by unit:
	// their commits are the units' output, in the repository of the
	// machine that ran them.
	Branches []UnitBranch `json:"branches,omitempty"`
	// Observed marks a lead entry: a Claude Code session one of the
	// viewer's machines reports, drawn as a job whose turns are its frames
	// (driver lead). It is shown only to the runner's owners and is never
	// queued, ranked or planned. Label is the session's name, Account its
	// sign-in's opaque label, and TurnsTotal its turns in all, those
	// before the listed ones included.
	Observed   bool   `json:"observed,omitempty"`
	Label      string `json:"label,omitempty"`
	Account    string `json:"account,omitempty"`
	TurnsTotal int    `json:"turnsTotal,omitempty"`
}

// Ask is a question one unit asked another (or a wait unit asked the unit
// that serves it), and its answer once given.
type Ask struct {
	ID       string     `json:"id"`
	From     int        `json:"from"`
	To       int        `json:"to"`
	Text     string     `json:"text"`
	At       time.Time  `json:"at"`
	Answer   string     `json:"answer,omitempty"`
	Cannot   string     `json:"cannot,omitempty"`
	Answered *time.Time `json:"answered,omitempty"`
	Wait     bool       `json:"wait,omitempty"`
}

// UnitBranch is a unit's git branch (status.unitBranches): the repository
// on the machine that ran it, the branch, the commit it started from and
// its last, and how many commits it made.
type UnitBranch struct {
	Unit    int    `json:"unit"`
	Name    string `json:"name,omitempty"`
	Repo    string `json:"repo"`
	Branch  string `json:"branch"`
	Base    string `json:"base"`
	Head    string `json:"head,omitempty"`
	Commits int    `json:"commits"`
}

// Needs is what a unit stopped for (NeedsInformation): an error in the
// pipeline that can heal. State is raised (the rest of the job runs on),
// pressing (now urgent, PressingWhy says why), supplied (Supplied is the
// text, By who, at SuppliedAt) or withdrawn (Withdrawn). RaisedAt is At;
// AnswerBy is the latest an answer can come with the job on time.
type Needs struct {
	Unit int    `json:"unit"`
	Name string `json:"name,omitempty"`
	Text string `json:"text"`
	Why  string `json:"why,omitempty"`
	// For is whose question it is: lead:<session> on a job its lead
	// answers, else person:<name>, the job's owner.
	For            string          `json:"for,omitempty"`
	At             time.Time       `json:"at"`
	Record         string          `json:"record,omitempty"`
	State          string          `json:"state"`
	RaisedAt       time.Time       `json:"raisedAt"`
	AnswerBy       *time.Time      `json:"answerBy,omitempty"`
	PressingAt     *time.Time      `json:"pressingAt,omitempty"`
	PressingWhy    string          `json:"pressingWhy,omitempty"`
	PressingRecord string          `json:"pressingRecord,omitempty"`
	About          []string        `json:"about,omitempty"`
	Rechecks       *NeedsRechecks  `json:"rechecks,omitempty"`
	Supplied       string          `json:"supplied,omitempty"`
	By             string          `json:"by,omitempty"`
	SuppliedAt     *time.Time      `json:"suppliedAt,omitempty"`
	SuppliedRecord string          `json:"suppliedRecord,omitempty"`
	Withdrawn      *NeedsWithdrawn `json:"withdrawn,omitempty"`
}

// Lead is a lead's job's state (status.lead): Working (it has workers to
// run), Idle (every worker has ended: nothing to place, it waits for its
// lead, and closes by itself at ClosesAt if none is added) or Closed.
type Lead struct {
	Session   string     `json:"session"`
	State     string     `json:"state"`
	IdleSince *time.Time `json:"idleSince,omitempty"`
	ClosesAt  *time.Time `json:"closesAt,omitempty"`
	Closed    *Closed    `json:"closed,omitempty"`
}

// Closed is when a lead's job was closed, by whom (the person, their
// lead's agent, or c4 for the farm's idle close) and why, with the
// signed records of the request and of the queue's decision.
type Closed struct {
	At      time.Time `json:"at"`
	By      string    `json:"by"`
	Why     string    `json:"why"`
	Control string    `json:"control,omitempty"`
	Record  string    `json:"record,omitempty"`
}

// CloseRequest is the body of POST /jobs/{ns}/{name}/close, which may be
// empty: Why is the closer's reason, kept in status and the book.
type CloseRequest struct {
	Why string `json:"why,omitempty"`
}

// CloseResponse answers POST /jobs/{ns}/{name}/close: State is closing
// (the queue has not carried it out yet) or closed.
type CloseResponse struct {
	OK      bool   `json:"ok"`
	State   string `json:"state"`
	Record  string `json:"record,omitempty"`
	Message string `json:"message"`
}

// NeedsRechecks are a block's re-checks of its question: how many ran, the
// most allowed (UsedUp once they have all run: it waits for a person), the
// last and why, and whether one runs now. Only units whose reasoning is a
// model re-check.
type NeedsRechecks struct {
	Done     int        `json:"done"`
	Max      int        `json:"max"`
	UsedUp   bool       `json:"usedUp,omitempty"`
	LastAt   *time.Time `json:"lastAt,omitempty"`
	LastWhy  string     `json:"lastWhy,omitempty"`
	InFlight bool       `json:"inFlight"`
}

// NeedsWithdrawn says who withdrew a question (the block on a re-check,
// unit:<ns>/<job>/<unit>, or the lead) and why.
type NeedsWithdrawn struct {
	By     string    `json:"by"`
	Why    string    `json:"why"`
	At     time.Time `json:"at"`
	Record string    `json:"record,omitempty"`
}

// Steer is a message sent to a unit while it runs: delivered once it
// reached a pod of the unit, seen once the unit read it.
type Steer struct {
	Unit      int        `json:"unit"`
	Name      string     `json:"name,omitempty"`
	Seq       int        `json:"seq"`
	Actor     string     `json:"actor"`
	At        time.Time  `json:"at"`
	Text      string     `json:"text"`
	Record    string     `json:"record,omitempty"`
	Delivered *time.Time `json:"delivered,omitempty"`
	Seen      bool       `json:"seen,omitempty"`
	// Ask is the question this message puts to the unit, Answer the one
	// it answers (Job.Asks).
	Ask    string `json:"ask,omitempty"`
	Answer string `json:"answer,omitempty"`
}

// NeedsPerson says why a job waits on a person, and since when.
type NeedsPerson struct {
	// Reason is failed, stuck, approval, quota or permission.
	Reason  string    `json:"reason"`
	Message string    `json:"message"`
	Since   time.Time `json:"since"`
}

// Ack is a person taking failed units (acknowledge, or assign to
// Assignee) or accepting them as they are (accept).
// Cause is one cause of a job's failures or flags: what it is, the units
// it touched, and what the farm did about it.
type Cause struct {
	Kind   string    `json:"kind"`
	Key    string    `json:"key"`
	Title  string    `json:"title"`
	Units  string    `json:"units"`
	Count  int       `json:"count"`
	Sample int       `json:"sample"`
	First  time.Time `json:"first"`
	Last   time.Time `json:"last"`
	Nodes  []string  `json:"nodes,omitempty"`
	Did    []string  `json:"did,omitempty"`
	To     string    `json:"to,omitempty"`
}

type Ack struct {
	Kind     string    `json:"kind"`
	Units    string    `json:"units"`
	Actor    string    `json:"actor"`
	Assignee string    `json:"assignee,omitempty"`
	Note     string    `json:"note,omitempty"`
	At       time.Time `json:"at"`
	Record   string    `json:"record,omitempty"`
}

// Work is a job's work done, in flight and left, in slot-seconds. With
// Basis "units" no estimate exists and the fields count units instead.
type Work struct {
	DoneSlotSeconds             float64 `json:"doneSlotSeconds"`
	RunningSlotSeconds          float64 `json:"runningSlotSeconds"`
	RunningRemainingSlotSeconds float64 `json:"runningRemainingSlotSeconds"`
	RemainingSlotSeconds        float64 `json:"remainingSlotSeconds"`
	P90RemainingSlotSeconds     float64 `json:"p90RemainingSlotSeconds"`
	Basis                       string  `json:"basis"` // estimate or units
	// DoneFraction is the share of the job's work done, counting units
	// whose output is still moving; DeliveredFraction counts only units
	// whose output is added and recorded. Both are monotonic: the highest
	// seen for the job, lowered only when finished units are requeued.
	DoneFraction      *float64 `json:"doneFraction,omitempty"`
	DeliveredFraction *float64 `json:"deliveredFraction,omitempty"`
}

// Work bases.
const (
	BasisEstimate = "estimate"
	BasisUnits    = "units"
)

// UnitWork is one unit's work in slot-seconds: spent so far and expected
// in total.
type UnitWork struct {
	Spent    float64 `json:"spent"`
	Expected float64 `json:"expected"`
}

// UnitRead names units of another job that a unit reads, when that is
// not simply the same frame (a temporal comp reads frames n-1 to n+1).
type UnitRead struct {
	Job   string `json:"job"`
	Units string `json:"units"`
}

// Book is GET /book: the farm's history, newest last.
type Book struct {
	Entries []BookEntry `json:"entries"`
}

// BookEntry is one line of the book: who did what to which object, and
// the signed record that proves it when there is one.
type BookEntry struct {
	Seq     int64      `json:"seq"`
	At      time.Time  `json:"at"`
	Actor   string     `json:"actor"`
	Signer  string     `json:"signer"` // node, queue, controller, hud, importer, ingest
	Kind    string     `json:"kind"`
	Object  BookObject `json:"object"`
	Message string     `json:"message"`
	Record  string     `json:"record,omitempty"`
}

// BookObject is what a book entry is about.
type BookObject struct {
	Type string `json:"type"` // job, unit, node, capacity, view, grant, telemetry
	Job  string `json:"job,omitempty"`
	// Grant is a submit grant, <namespace>/<name>.
	Grant string `json:"grant,omitempty"`
	// People is a confirmed tracker login (a TrackerPerson),
	// <namespace>/<name>.
	People string `json:"people,omitempty"`
	Unit   *int   `json:"unit,omitempty"`
	Node   string `json:"node,omitempty"`
	Pool   string `json:"pool,omitempty"`
	View   string `json:"view,omitempty"`
}

// Signers of book entries.
const (
	SignerNode       = "node"
	SignerQueue      = "queue"
	SignerController = "controller"
	SignerHUD        = "hud"
	SignerImporter   = "importer"
	SignerIngest     = "ingest"
)

type Output struct {
	View       string `json:"view"`
	Changesets int    `json:"changesets"`
}

type Nudge struct {
	Hold  bool    `json:"hold"`
	Boost float64 `json:"boost"`
}

type Heavy struct {
	From   int     `json:"from"`
	To     int     `json:"to"`
	Factor float64 `json:"factor"`
	Label  string  `json:"label,omitempty"`
}

type Node struct {
	Name     string `json:"name"`
	Pool     string `json:"pool"`
	Locality string `json:"locality"`
	State    string `json:"state"`
	Slots    int    `json:"slots"`
	Used     int    `json:"used"`
	// UsedOutside is how many of the machine's own Claude Code sessions
	// (its runner's observed report) are in use outside the queue:
	// working, needing their person or at a usage limit. A bare count,
	// naming no one. It is never slots, so the queue does not read it:
	// a person's own sessions never make the farm refuse their queued work.
	UsedOutside      int       `json:"usedOutside,omitempty"`
	FailuresLastHour int       `json:"failuresLastHour"`
	Suspect          bool      `json:"suspect"`
	CacheBytes       float64   `json:"cacheBytes"`
	CacheHitRate     float64   `json:"cacheHitRate"`
	Running          []Running `json:"running,omitempty"`
	// Zone and Region are the node's topology.kubernetes.io/zone and
	// /region labels; Region joins the node to a Site.
	Zone   string `json:"zone,omitempty"`
	Region string `json:"region,omitempty"`
	// Capped says a limit (a host runner's power cap, the node's
	// c4.avalanche.io/slot-limit label) lowered the node below its pool's
	// shape: Slots is what it offers now, ShapeSlots what its pool gives
	// it, and CapacityReason says why in plain words.
	Capped         bool   `json:"capped,omitempty"`
	ShapeSlots     int    `json:"shapeSlots,omitempty"`
	CapacityReason string `json:"capacityReason,omitempty"`
}

type Running struct {
	Job   string `json:"job"`
	Unit  int    `json:"unit"`
	Slots int    `json:"slots"`
}

type Tiers struct {
	Tiers      []Tier         `json:"tiers"`
	FanIn      map[string]int `json:"fanIn"`
	PublishP50 float64        `json:"publishP50"`
	PublishP95 float64        `json:"publishP95"`
	CaptureP50 float64        `json:"captureP50"`
}

type Tier struct {
	Name             string  `json:"name"`
	HitRate          float64 `json:"hitRate"`
	RequestsIn       int     `json:"requestsIn"`
	UpstreamRequests int     `json:"upstreamRequests"`
	BytesServed      float64 `json:"bytesServed"`
	ShedRate         float64 `json:"shedRate"`
	InflightFills    int     `json:"inflightFills"`
}

type Capacity struct {
	Pool    string    `json:"pool"`
	Slots   int       `json:"slots"`
	Until   time.Time `json:"until"`
	Reason  string    `json:"reason"`
	Jobs    []string  `json:"jobs"`
	EstCost float64   `json:"estCost"`
	State   string    `json:"state"`
}

// Rounds is one loop of a job: a generator run as rounds of siblings,
// round k's units named r<k>/<name>. The HUD draws one row per round in
// the generator's group ("round 3 of at most 20"), finished rounds folded
// to one line, the current one open, and the expected rest as one dashed
// row ("about 1.6 more rounds") carrying ExpectSeconds.
type Rounds struct {
	// Unit is the first generator, Name its name.
	Unit int    `json:"unit"`
	Name string `json:"name,omitempty"`
	// Round is the round running or last run, Max the bound, Until the
	// review whose pass ends the loop.
	Round int    `json:"round"`
	Max   int    `json:"max"`
	Until string `json:"until,omitempty"`
	// StoppedBy is until, generator, max or failed once the loop ended.
	StoppedBy string `json:"stoppedBy,omitempty"`
	// Generators are each round's generator, in round order: round k's
	// units are the children of Generators[k-1].
	Generators []int `json:"generators,omitempty"`
	// ExpectMore is how many more rounds the queue expects, the pending
	// one included, and ExpectSeconds their time on the critical path.
	ExpectMore    float64 `json:"expectMore,omitempty"`
	ExpectSeconds int64   `json:"expectSeconds,omitempty"`
}

// Wait is one thing a job waits for (DESIGN.md 10.6, Waits; the HUD word
// is "waits for"). A person's open wait that holds up work needs them (red);
// one that holds up nothing yet is pale.
type Wait struct {
	Unit int    `json:"unit"`
	Name string `json:"name,omitempty"`
	// WaitsFor is person:<id>, party:<name> or clock:<time>.
	WaitsFor  string     `json:"waitsFor"`
	Ask       string     `json:"ask,omitempty"`
	Choices   []string   `json:"choices,omitempty"`
	Escalated bool       `json:"escalated,omitempty"`
	Since     *time.Time `json:"since,omitempty"`
	// ExpectSeconds is the expected wait in all, from the server's measured
	// decisions, else the unit's own figure.
	ExpectSeconds int64 `json:"expectSeconds,omitempty"`
	Blocking      bool  `json:"blocking,omitempty"`
	// NeedsYou: a person's open wait that holds up work, or a unit a
	// review escalated to them.
	NeedsYou bool `json:"needsYou,omitempty"`
	// Decision, once made.
	Do     string     `json:"do,omitempty"`
	Note   string     `json:"note,omitempty"`
	Actor  string     `json:"actor,omitempty"`
	At     *time.Time `json:"at,omitempty"`
	Record string     `json:"record,omitempty"`
	// Reply says the decision carries content; View is the reply once
	// decided, mounted by the units the wait holds up.
	Reply bool   `json:"reply,omitempty"`
	View  string `json:"view,omitempty"`
	// Block says the unit opened the wait for itself at a safe point
	// (c4-unit wait): it runs again, resuming, once decided.
	Block bool `json:"block,omitempty"`
}

// JobForecast is a forecast job's size (spec.forecast): numbers as
// decimal strings, empty where the class's plan or the default stands.
type JobForecast struct {
	SlotHours string     `json:"slotHours,omitempty"`
	SD        string     `json:"sd,omitempty"`
	UnitHours string     `json:"unitHours,omitempty"`
	Start     *time.Time `json:"start,omitempty"`
	Exists    string     `json:"exists,omitempty"`
}

// ForecastChange is POST /jobs/{ns}/{name}/forecast: a forecast job
// resized, as its tracker's bid changes. A field sent replaces the job's
// (an empty string clears it: the class's plan or the default stands); a
// field left out is kept.
type ForecastChange struct {
	SlotHours *string `json:"slotHours,omitempty"`
	SD        *string `json:"sd,omitempty"`
	UnitHours *string `json:"unitHours,omitempty"`
	// Start is RFC 3339, or empty to clear it.
	Start  *string `json:"start,omitempty"`
	Exists *string `json:"exists,omitempty"`
}

// HostPods is GET /nodes/{node}/pods: the unit pods bound to a host
// runner's Node, for that runner alone.
type HostPods struct {
	Node string    `json:"node"`
	Pods []HostPod `json:"pods"`
}

// HostPod is one of them: the pod as the API server has it (JSON), and
// what the runner needs of its job.
type HostPod struct {
	Pod json.RawMessage `json:"pod"`
	Job *HostPodJob     `json:"job,omitempty"`
}

// HostPodJob is a host pod's job: its owner (whose work it is), its UID (a
// job made again under the same name is another) and the grant it was
// submitted under, if any.
type HostPodJob struct {
	Name  string `json:"name"`
	UID   string `json:"uid"`
	Owner string `json:"owner"`
	Grant string `json:"grant,omitempty"`
	// Project is the project of the pod's namespace.
	Project string `json:"project,omitempty"`
	// AddedBy is, on a lead's job, the C4 ID of the control record that
	// added the pod's unit (the submission, or an append).
	AddedBy string `json:"addedBy,omitempty"`
}

// WaitAnswer is GET /jobs/{ns}/{name}/wait: the units waited on, each as it
// stands, and whether the wait is over (one of them, with any, or all of
// them settled: ended, or stopped on a question).
type WaitAnswer struct {
	Done  bool         `json:"done"`
	Units []UnitResult `json:"units"`
}

// UnitResult is one unit as a lead's wait reads it: its state, and once it
// settles, how: its result (its summary, in its own words, and its
// branch) or the question it stopped on.
type UnitResult struct {
	// Job is the unit's job, namespace/name.
	Job   string `json:"job"`
	Unit  int    `json:"unit"`
	Name  string `json:"name,omitempty"`
	Label string `json:"label,omitempty"`
	State string `json:"state"`
	// Settled is "ended" or "asks" once the unit settles, else empty.
	Settled         string        `json:"settled,omitempty"`
	Summary         *UnitSummary  `json:"summary,omitempty"`
	Branch          *UnitBranch   `json:"branch,omitempty"`
	DurationSeconds float64       `json:"durationSeconds,omitempty"`
	Ended           *UnitEnded    `json:"ended,omitempty"`
	Question        *UnitQuestion `json:"question,omitempty"`
}

// UnitSummary is the summary of its task a unit wrote (.c4/done): By is
// always "unit", its own words, not something the farm checked. Text is
// the whole of it from the store, or TextError says why it could not be
// read; Error says why the queue could not read it.
type UnitSummary struct {
	Excerpt   string `json:"excerpt,omitempty"`
	Text      string `json:"text,omitempty"`
	TextError string `json:"textError,omitempty"`
	By        string `json:"by"`
	Attempt   int32  `json:"attempt,omitempty"`
	Doc       string `json:"doc"`
	Error     string `json:"error,omitempty"`
}

// UnitEnded is how a unit's last attempt ended, in its runner's words.
type UnitEnded struct {
	Phase   string `json:"phase"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

// UnitQuestion is what a unit stopped for: information only someone else
// could give (NeedsInformation), answered with c4_supply.
type UnitQuestion struct {
	Kind string    `json:"kind"`
	Text string    `json:"text"`
	Why  string    `json:"why,omitempty"`
	At   time.Time `json:"at"`
	// For is whose question it is: lead:<session> (its lead answers it)
	// or person:<name>.
	For string `json:"for,omitempty"`
}

// ActOn is what a client signs an act on: the object
// by UID and the digest the HUD checks, or the project or the farm for an
// act that makes something. A client signs exactly this subject, and the
// HUD refuses an act on any other (X-C4-Act, internal/hud/API.md).
type ActOn struct {
	Name   string            `json:"name"`
	Digest map[string]string `json:"digest"`
}

// Act is a person's act as the HUD shows it beside what carried it out
// (internal/hud/API.md, A person's act): a farm book entry, a grant, a
// people-map confirmation. Grade is the act's: confirmed when the person's
// touch key signed too, else signed. Kind, Label and Protection are the
// device record in force for the device that signed, at the position the
// act is judged at; As is the role the person acted in, when the act names
// one (noor as artist on her one-person farm). It names no addresses.
// There is none for a record that cites no person's act, such as one the
// HUD signed for a person before personal keys.
type Act struct {
	Grade      string `json:"grade"`
	Kind       string `json:"kind"`
	Label      string `json:"label,omitempty"`
	Protection string `json:"protection"`
	As         string `json:"as,omitempty"`
}

// ActNeeds answers GET /api/v1/acts/needs: what each act kind needs of its
// signer, the product's list. A kind not in Acts needs neither a person
// nor a touch; one in Params needs what its params make it (in words).
type ActNeeds struct {
	Acts   map[string]ActNeed `json:"acts"`
	Params map[string]string  `json:"params"`
}

// ActNeed is what one act kind needs: a person (no unit, agent, CI job or
// relay may make it), a touch (the confirmed grade), and whether a
// tracker's relay may carry it for a person.
type ActNeed struct {
	Person  bool `json:"person,omitempty"`
	Touch   bool `json:"touch,omitempty"`
	Relayed bool `json:"relayed,omitempty"`
}
