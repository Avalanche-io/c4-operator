// Package server is the HUD's backend (DESIGN.md section 11): it serves
// the web app and the HUD API (internal/hud/API.md) from the cluster's own
// state: WorkJobs, Pools, Projects, CapacityRequests, Nodes, unit pods, and
// the metrics of the node daemons and the regional tier. It runs in the
// manager, next to the queue.
//
// Viewers: a bearer token (TokenReview), or headers from an SSO proxy
// that proves itself with a shared secret, or, in development only, ?as= with configured viewers. A viewer
// sees the projects whose namespaces it may list WorkJobs in
// (SubjectAccessReview). Controls are checked with a SubjectAccessReview
// for the write they make, made by the HUD's service account, and recorded
// as Kubernetes Events naming the user.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	authnv1 "k8s.io/api/authentication/v1"
	authzv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/hud/api"
	"github.com/Avalanche-io/c4-operator/internal/farmbook"
	"github.com/Avalanche-io/c4-operator/internal/imageref"
	"github.com/Avalanche-io/c4-operator/internal/provenance"
	"github.com/Avalanche-io/c4-operator/internal/provenance/people"
	"github.com/Avalanche-io/c4-operator/internal/telemetry/ring"
	"github.com/Avalanche-io/c4-operator/internal/work/class"
	"github.com/Avalanche-io/c4-operator/internal/work/queue"
	"github.com/Avalanche-io/c4-operator/schema"
)

// Server is the HUD backend.
type Server struct {
	// RoleGroups maps the studio's group names to viewer roles
	// (api.Roles), ahead of groups named c4:role:<role> (RoleOf).
	RoleGroups map[string]string
	// StandIn is the farm's limit on deciding a person's wait for them
	// (decide.standIn, whomay.go): "allow" lets a project choose; anything
	// else denies.
	StandIn string
	// SinglePerson names the installer of a single-person farm (a local
	// farm, --single-person-farm), who holds every role there and so may
	// decide a wait addressed to any of them (whomay.go). Empty on a
	// shared farm.
	SinglePerson string
	Client       client.Client        // the manager's cached client
	Kube         kubernetes.Interface // logs, events, token and access reviews, c4-system pods
	Queue        Queue                // burst spend and deadline options (optional)
	// Reader reads from the API server, not the cache: for what the HUD
	// has just written (a submission's jobs). Nil reads through Client.
	Reader client.Reader
	// Progress, when set, receives units' reported progress from each
	// scrape of the node daemons, for the queue's estimates.
	Progress *queue.ProgressCache
	// Safepoints, when set, receives units' safe points from each scrape,
	// for the queue's soft stops and the unit list.
	Safepoints *queue.SafepointCache
	// TierToken is the operator's tier token, for the node daemons'
	// GET /units (what each running unit reports). MetricsToken is its
	// API token, for their /metrics and the regional replicas'. Either
	// may be nil (tests), which sends none.
	TierToken, MetricsToken func() string
	// Plans, when set, returns a job's unit table as the queue has it,
	// expansions included (queue.Queue.PlanOf); without it the HUD plans
	// jobs from their class alone.
	Plans  func(key string) (*class.Plan, int64)
	Stores queue.StoreFunc // project stores, for previews and objects
	Web    fs.FS           // the web app
	// Loc is the farm's time zone, for times inside sentences the HUD
	// writes (control confirmations). Every time field on the wire is UTC.
	Loc *time.Location
	// DevViewers enables ?as= with these viewers (tests and demos only),
	// for a request that carries InstallerToken or its cookie, or for
	// anyone with DevViewersOpen (installer.go).
	DevViewers map[string]*api.Viewer
	// InstallerToken is this machine's installer secret
	// (--hud-installer-token-file): X-C4-Installer carries it, and the
	// browser a cookie derived from it.
	InstallerToken []byte
	// DevViewersOpen makes anyone who reaches the HUD any development
	// viewer, as before the installer token (--hud-dev-viewers-open,
	// development and tests only).
	DevViewersOpen bool
	// Sandbox is a development farm's stand-in tracker (c4 farm up --tracker),
	// served at /sandbox/ on the HUD's own port; only with DevViewers.
	Sandbox *url.URL
	// Loopback is whether the HUD listens only on a loopback address. It
	// is informational: who a development viewer is rests on the
	// installer's secret (installer.go), never on the listen address,
	// which a cluster's Service can reach around.
	Loopback bool
	// TrustProxy reads X-Forwarded-User and X-Forwarded-Groups from an
	// SSO proxy in front of the HUD.
	TrustProxy bool
	// ProxySecret is what the proxy sends in ProxySecretHeader on every
	// request; with TrustProxy, a request whose X-Forwarded-User comes
	// without it is refused.
	ProxySecret []byte
	Namespace   string // the operator's namespace
	Log         logr.Logger
	// Signer signs a control record for each action a person or agent
	// takes through the HUD or MCP; nil signs none.
	Signer *provenance.Signer
	// Acts are the signed acts the HUD has taken, by payload hash, kept
	// for as long as their certificates live, so each is carried out
	// once; nil keeps them in this process's memory.
	Acts provenance.SeenSet
	// Sites place the farm's nodes on the HUD's map (--hud-sites); nil
	// leaves the map out.
	Sites []api.Site
	// DryRun plans jobs before they are submitted (POST /jobs); nil
	// answers dry runs with 503.
	DryRun DryRunFunc
	// DryRunAll plans a submission's jobs together (POST /submissions);
	// nil plans each alone with DryRun.
	DryRunAll DryRunAllFunc
	// PlanForecast forecasts a lead's job with its plan calls applied
	// (POST /jobs/{ns}/{name}/plan); nil answers none.
	PlanForecast PlanForecastFunc
	// AgentEnv is the version (C4 ID) of the agent environment blocks
	// run in by default ($C4_AGENT_ENV); "" sets none.
	AgentEnv string
	// Forecast is the queue's last forecast pass (DESIGN.md 10.12),
	// unscoped; nil answers GET /capacity/forecast with 503.
	Forecast func() api.CapacityForecast
	// MaxObjectBytes caps one uploaded object (default 64 GiB), and
	// SpoolDir is where uploads are held while they are identified
	// (default the system's temporary directory).
	MaxObjectBytes int64
	SpoolDir       string
	// Images pins a published tool's images by digest (tools.go); nil asks
	// registries with the defaults.
	Images *imageref.Resolver
	// ImageRegistry and ImageTag resolve a tool's c4/<name> image:
	// <ImageRegistry>/c4-<name>:<ImageTag>, or c4-<name>:<ImageTag> on a
	// farm whose images are loaded onto its nodes (ImageRegistry empty).
	ImageRegistry, ImageTag string
	// PlainRegistries are registries (host[:port]) reached without TLS,
	// such as a local farm's (kind-registry:5000); loopback always is.
	PlainRegistries []string
	// ReleaseTrees are the trees of the release's own tools, by C4 ID, and
	// the release each shipped in. They are built with their tool.lock
	// written, so the ID is final: publishing one of these trees marks it
	// tested in its release and runs no test, and no other tree is.
	ReleaseTrees map[string]string
	// Telemetry is the farm's telemetry ring, for diagnostic bundles
	// (GET /diagnose, diagnose.go); nil answers 503.
	Telemetry *ring.Ring
	// People is the people's issuer (internal/provenance/people), served
	// at /issuer/v1/people/ so the web app reaches it at its own origin;
	// nil serves none. It trusts the HUD for nothing: it certifies on an
	// ID token, or a one-person farm's installer token or code.
	People http.Handler
	// StandInSignIns are K2's stand-in sign-ins, the c4-sign-ins Secret,
	// which a person with no person Party yet still signs in by: a Party
	// write naming a provider subject they hold is refused, so one subject
	// stays one person's across both. nil on a farm with no people's
	// issuer.
	StandInSignIns people.SignIns
	// ProveSignIn checks an ID token as the people's issuer's whoami does
	// and answers the sign-in it proves: a provider subject goes on a
	// person's Party only so (PEOPLE-KEYS-2 10.4 item 27 R2). nil on a
	// farm with no people's issuer, which adds no provider subject.
	ProveSignIn func(ctx context.Context, idToken string) (people.SignIn, error)
	// partyMemo keeps what reading Parties' memberships costs (parties.go).
	partyMemo partyCache
	// HostIssuer is the farm's workload issuer for host runners, served at
	// /workload/v1/certificate: a machine outside the cluster reaches the
	// farm only at the HUD's address. It certifies on the runner's own
	// token (audience c4-signer), and only a host runner's account; nil
	// serves none.
	HostIssuer http.Handler
	// HostUnitIssuer certifies a host unit's key for its runner, at
	// /workload/v1/unit-certificate, on a request the runner signed as
	// itself; nil serves none.
	HostUnitIssuer http.Handler
	// hostIssuerLimits and peopleLimits bound the two issuer routes
	// (ratelimit.go).
	hostIssuerLimits, peopleLimits routeLimits
	// PeopleIndex is the people's index, on a farm that keeps one
	// (--people-store): a person's act is taken only from a device in
	// force at its current position, a confirmed one's touch key that
	// device's (PEOPLE-KEYS-2 10.4 item 21).
	PeopleIndex ActIndex
	// FarmBook writes the farm book's entries for the farm-level acts the
	// HUD signs, and FarmBookReader reads it for GET /book/farm
	// (farmbook.go); nil where the install names no system store.
	FarmBook       *farmbook.Writer
	FarmBookReader *farmbook.Reader
	// AgentGrants judges an agent's grant, the people's issuer's, so the
	// HUD takes an agent's own act (agentacts.go); nil takes none.
	AgentGrants AgentGrants

	mu      sync.RWMutex
	m       *model
	version uint64
	meter   meter
	hist    history
	viewers map[string]accessEntry
	// previewCache indexes preview proxies by output view.
	previewCache map[string]map[int]string
	trusted      trustSet
	// acts is the seen-set of acts when Acts is nil.
	acts *provenance.MemorySeen
	// marks are each job's highest done and delivered shares (work.go).
	marks     map[string]progressMark
	keysUntil time.Time
	// retire is when to try again to delete each replaced forecast a
	// failed delete left (replace.go); only Start's loop touches it.
	retire map[string]retireTry
	// sweepMu guards sweptAt, when sweepSubmissions last looked; keys
	// serializes submissions sent with the same key.
	// installerMu guards installerCodes, the outstanding single-use
	// codes and when each lapses; clock, when set, is the time they use
	// (tests).
	installerMu    sync.Mutex
	installerCodes map[string]time.Time
	clock          func() time.Time
	sweepMu        sync.Mutex
	sweptAt        time.Time
	submitKeys     keyLocks
	// fresh holds jobs read past the model (fresh.go).
	fresh freshJobs
	// toolMu guards spread: the projects each farm-wide tool tree has been
	// copied and granted into (tools.go).
	toolMu sync.Mutex
	spread map[string]bool
	// grantRefusedSaid is the Project generation each refused tool grant
	// was last said for (sayGrantRefused), by project and tree; toolMu
	// guards it too.
	grantRefusedSaid map[string]int64
	// obsMu guards observed: each host runner's last report of its
	// machine's sessions, by node, in memory only (observed.go).
	obsMu    sync.Mutex
	observed map[string]observedReport
	// offerMu guards offers: each machine's standing enrollment offer
	// (enroll.go). They live in this HUD's memory: a restart drops them
	// (the runner offers again), and a HUD with more than one replica must
	// move them to an object only the HUD writes.
	offerMu sync.Mutex
	offers  map[string]enrollOffer
}

// Queue is what the HUD asks the work queue (*queue.Queue).
type Queue interface {
	// Spent is a project's burst spending today, in US dollars.
	Spent(project string) float64
	// DeadlineOptions reads out what candidate deadlines would take for a
	// job, naming displaced jobs only in projects sees reports.
	DeadlineOptions(job string, at []time.Time, sees func(project string) bool) (*queue.Options, error)
}

type accessEntry struct {
	viewer *api.Viewer
	until  time.Time
}

// Handler returns the HUD's routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/snapshot", s.handleSnapshot)
	mux.HandleFunc("GET /api/v1/needs-me", s.handleNeedsMe)
	mux.HandleFunc("POST /api/v1/nodes/{node}/observed", s.handleObserved)
	mux.HandleFunc("GET /api/v1/nodes/{node}/pods", s.handleHostPods)
	mux.HandleFunc("POST /api/v1/nodes/{node}/enroll-offer", s.handleEnrollOffer)
	mux.HandleFunc("POST /api/v1/nodes/{node}/enroll", s.handleNodeEnroll)
	mux.HandleFunc("GET /api/v1/events", s.handleEvents)
	mux.HandleFunc("GET /api/v1/graph", s.handleGraph)
	mux.HandleFunc("GET /api/v1/book", s.handleBook)
	mux.HandleFunc("GET /api/v1/jobs/{ns}/{name}", s.handleJob)
	mux.HandleFunc("GET /api/v1/jobs/{ns}/{name}/units/{i}", s.handleUnit)
	mux.HandleFunc("GET /api/v1/jobs/{ns}/{name}/wait", s.handleWait)
	mux.HandleFunc("POST /api/v1/lead/workers", s.handleLeadWorkers)
	mux.HandleFunc("GET /api/v1/jobs/{ns}/{name}/preview", s.handlePreview)
	mux.HandleFunc("GET /api/v1/jobs/{ns}/{name}/deadline-options", s.handleDeadlineOptions)
	mux.HandleFunc("GET /api/v1/objects/{project}/{id}", s.handleObject)
	mux.HandleFunc("GET /api/v1/views/{project}/diff", s.handleDiff)
	mux.HandleFunc("GET /api/v1/trace/{ns}/{name}", s.handleTrace)
	mux.HandleFunc("GET /api/v1/custody/{ns}/{name}", s.handleCustody)
	mux.HandleFunc("POST /api/v1/jobs", s.handleSubmit)
	mux.HandleFunc("POST /api/v1/submissions", s.handleSubmission)
	mux.HandleFunc("POST /api/v1/bundles/{project}", s.handleBundleCreate)
	mux.HandleFunc("GET /api/v1/bundles/{project}", s.handleBundles)
	mux.HandleFunc("GET /api/v1/bundles/{project}/{name}", s.handleBundle)
	mux.HandleFunc("DELETE /api/v1/bundles/{project}/{name}", s.handleBundleDelete)
	mux.HandleFunc("POST /api/v1/bundles/{project}/{name}/suspend", s.handleBundleSuspend)
	mux.HandleFunc("GET /api/v1/projects/{project}", s.handleProject)
	mux.HandleFunc("POST /api/v1/tools/{project}", s.handlePublishTool)
	mux.HandleFunc("GET /api/v1/tools/{project}", s.handleTools)
	mux.HandleFunc("GET /api/v1/tools/{project}/{tool}", s.handleTool)
	mux.HandleFunc("GET /api/v1/schema/{format}", s.handleSchema)
	mux.HandleFunc("GET /api/v1/book/farm", s.handleFarmBook)
	mux.HandleFunc("POST /api/v1/objects/{project}/missing", s.handleMissing)
	mux.HandleFunc("PUT /api/v1/objects/{project}/{id}", s.handlePutObject)
	mux.HandleFunc("POST /api/v1/views/{project}", s.handlePostView)
	mux.HandleFunc("GET /api/v1/views/{project}/{id}/files", s.handleViewFiles)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/nudge", s.handleNudge)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/requeue", s.handleRequeue)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/ack", s.handleAck)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/decide", s.handleDecide)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/steer", s.handleSteer)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/units", s.handleAppendUnits)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/close", s.handleClose)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/plan", s.handlePlan)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/supply", s.handleSupply)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/needs/{unit}/withdraw", s.handleWithdrawNeeds)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/blacklist", s.handleBlacklist)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/accept-validated", s.handleAcceptValidated)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/forecast", s.handleResize)
	mux.HandleFunc("POST /api/v1/jobs/{ns}/{name}/withdraw", s.handleWithdraw)
	mux.HandleFunc("POST /api/v1/nodes/{name}/disable", s.handleDisable)
	mux.HandleFunc("GET /api/v1/capacity/forecast", s.handleCapacityForecast)
	mux.HandleFunc("POST /api/v1/capacity/{pool}/approve", s.handleApprove)
	mux.HandleFunc("POST /api/v1/grants", s.handleGrant)
	mux.HandleFunc("GET /api/v1/grants", s.handleGrants)
	mux.HandleFunc("DELETE /api/v1/grants/{ns}/{name}", s.handleRevoke)
	mux.HandleFunc("GET /api/v1/trackers", s.handleTrackers)
	mux.HandleFunc("GET /api/v1/people", s.handlePeople)
	mux.HandleFunc("GET /api/v1/acts/needs", s.handleActNeeds)
	mux.HandleFunc("POST /api/v1/people", s.handlePeopleConfirm)
	mux.HandleFunc("DELETE /api/v1/people/{ns}/{name}", s.handlePeopleRevoke)
	mux.HandleFunc("GET /api/v1/held", s.handleHeld)
	mux.HandleFunc("GET /api/v1/farm/binding", s.handleFarmBinding)
	mux.HandleFunc("POST /api/v1/farm/binding", s.handleBind)
	mux.HandleFunc("GET /api/v1/bindings", s.handleBindings)
	mux.HandleFunc("POST /api/v1/bindings", s.handleMakeBinding)
	mux.HandleFunc("POST /api/v1/bindings/{name}/rotate", s.handleRotateBinding)
	mux.HandleFunc("POST /api/v1/bindings/{name}/end", s.handleEndBinding)
	mux.HandleFunc("GET /api/v1/parties", s.handleParties)
	mux.HandleFunc("POST /api/v1/parties", s.handleMakeParty)
	mux.HandleFunc("GET /api/v1/parties/{name}", s.handleParty)
	mux.HandleFunc("PATCH /api/v1/parties/{name}", s.handleChangeParty)
	mux.HandleFunc("PUT /api/v1/parties/{name}/sign-ins", s.handleSignIns)
	mux.HandleFunc("POST /api/v1/parties/{name}/members", s.handleMember("add-member"))
	mux.HandleFunc("PUT /api/v1/parties/{name}/members", s.handleMember("set-purposes"))
	mux.HandleFunc("POST /api/v1/parties/{name}/members/end", s.handleMember("end-member"))
	mux.HandleFunc("POST /api/v1/parties/{name}/accept", s.handleAccept)
	mux.HandleFunc("POST /api/v1/installer/code", s.handleInstallerCode)
	mux.HandleFunc("GET /installer", s.handleInstaller)
	mux.HandleFunc("GET /api/v1/diagnose", s.handleDiagnose)
	mux.HandleFunc("GET /api/v1/telemetry", s.handleTelemetry)
	mux.HandleFunc("POST /api/v1/telemetry/resolve", s.handleTelemetryResolve)
	mux.HandleFunc("POST /api/v1/telemetry/tier", s.handleTelemetryTier)
	mux.HandleFunc("POST /api/v1/telemetry/rotate", s.handleTelemetryRotate)
	mux.HandleFunc("POST /api/v1/held/{ns}/{link}/{field}", s.handleConfirm)
	// an API path with no route is a 404 in JSON, never the web page, so a
	// client can tell "no such call" from an answer
	for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} { // GET serves HEAD too
		mux.HandleFunc(m+" /api/", func(w http.ResponseWriter, r *http.Request) {
			fail(w, http.StatusNotFound, "no API call %s %s", r.Method, r.URL.Path)
		})
	}
	if s.People != nil {
		p := limited(&s.peopleLimits, peopleBudget, http.StripPrefix("/issuer", s.peopleIssuer()))
		mux.Handle("GET /issuer/v1/people/", p)
		mux.Handle("POST /issuer/v1/people/", p)
	}
	if s.HostIssuer != nil {
		mux.Handle("POST /workload/v1/certificate", limited(&s.hostIssuerLimits, hostIssuerBudget, http.StripPrefix("/workload", s.HostIssuer)))
	}
	if s.HostUnitIssuer != nil {
		mux.Handle("POST /workload/v1/unit-certificate", limited(&s.hostIssuerLimits, hostIssuerBudget, http.StripPrefix("/workload", s.HostUnitIssuer)))
	}
	if s.Sandbox != nil && s.DevViewers != nil {
		p := s.sandboxProxy()
		mux.Handle("GET /sandbox/", p)
		mux.Handle("POST /sandbox/", p)
	}
	files := http.FileServer(http.FS(s.Web))
	mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	}))
	return s.proxyGuard(noReferrer(s.signedOnce(mux)))
}

// noReferrer keeps the HUD's addresses out of every Referer it would send:
// a page can carry a secret in its address for a moment (the one-time
// browser code, the provider's sign-in answer, /installer's code), and a
// link or a fetch to another site must not take it along (PEOPLE-KEYS-2
// K3).
func noReferrer(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		h.ServeHTTP(w, r)
	})
}

// proxyGuard lets X-Forwarded-User and X-Forwarded-Groups through only on
// a request that carries the proxy's secret, and refuses one that names a
// viewer without it: whoever reaches the HUD past the proxy could
// otherwise sign in as anyone. Without TrustProxy the headers mean
// nothing and are dropped. The secret itself goes no further.
func (s *Server) proxyGuard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secret := r.Header.Get(ProxySecretHeader)
		r.Header.Del(ProxySecretHeader)
		if s.TrustProxy && len(s.ProxySecret) > 0 && subtle.ConstantTimeCompare([]byte(secret), s.ProxySecret) == 1 {
			// The proxy sent this request: its X-Forwarded-For names the
			// client, which the people's issuer reads (peopleissuer.go).
			r = r.WithContext(context.WithValue(r.Context(), proxiedKey{}, true))
		}
		named := r.Header.Get("X-Forwarded-User") != "" || r.Header.Get("X-Forwarded-Groups") != ""
		switch {
		case !named:
		case !s.TrustProxy:
			r.Header.Del("X-Forwarded-User")
			r.Header.Del("X-Forwarded-Groups")
		case len(s.ProxySecret) == 0 || subtle.ConstantTimeCompare([]byte(secret), s.ProxySecret) != 1:
			http.Error(w, "X-Forwarded-User came without the SSO proxy's secret: sign in through the proxy", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// Start collects the farm's state once a second until ctx ends. It runs
// on every replica: the HUD is read-mostly and needs no leader.
func (s *Server) Start(ctx context.Context) error {
	if s.Loc == nil {
		s.Loc = time.UTC
	}
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		if err := s.collect(ctx); err != nil && ctx.Err() == nil {
			s.Log.Error(err, "collect")
		}
		s.sweepReplaced(ctx, time.Now())
		s.sweepSubmissions(ctx, time.Now())
		s.settleToolTests(ctx, s.current())
		s.reconcileFarmTools(ctx, s.current())
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// NeedLeaderElection runs the HUD's collector in every manager, as its
// listener does (cmd/c4-operator hudListener), leader or not.
func (s *Server) NeedLeaderElection() bool { return false }

// ProxySecretHeader carries the SSO proxy's shared secret (ProxySecret).
const ProxySecretHeader = "X-C4-Proxy-Secret"

var errUnauthenticated = errors.New("sign in: send a bearer token, or reach the HUD through the SSO proxy")

// viewer resolves who is asking.
func (s *Server) viewer(r *http.Request) (*api.Viewer, error) {
	if h := r.Header.Get(schema.RequestHeader); h != "" {
		// a request its client signed (request/v1): its own key, not a
		// token, names who calls (requests.go), checked once a request
		if c, ok := r.Context().Value(signedKey{}).(*signedCaller); ok {
			return c.v, c.err
		}
		return s.requestViewer(r, h)
	}
	if v, err := s.devViewer(r); v != nil || err != nil {
		return v, err
	}
	var user string
	var groups []string
	switch {
	case s.TrustProxy && r.Header.Get("X-Forwarded-User") != "":
		user = r.Header.Get("X-Forwarded-User")
		for _, g := range strings.Split(r.Header.Get("X-Forwarded-Groups"), ",") {
			if g = strings.TrimSpace(g); g != "" {
				groups = append(groups, g)
			}
		}
	default:
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || s.Kube == nil {
			return nil, errUnauthenticated
		}
		if forHUD(tok) {
			// A unit's own token (tools.go in the queue).
			return s.unitViewer(r.Context(), tok)
		}
		// A token minted for the HUD alone is reviewed at the HUD's
		// audience, which the API server would refuse it for; any other
		// (a person's sign-in) at the API server's own.
		var aud []string
		if claimsAudience(tok, c4v1.HUDAPIAudience) {
			aud = []string{c4v1.HUDAPIAudience}
		}
		tr, err := s.Kube.AuthenticationV1().TokenReviews().Create(r.Context(),
			&authnv1.TokenReview{Spec: authnv1.TokenReviewSpec{Token: tok, Audiences: aud}}, metav1.CreateOptions{})
		if err != nil {
			return nil, err
		}
		if !tr.Status.Authenticated || (aud != nil && !slices.Contains(tr.Status.Audiences, c4v1.HUDAPIAudience)) {
			return nil, errUnauthenticated
		}
		user, groups = tr.Status.User.Username, tr.Status.User.Groups
	}
	return s.access(r.Context(), user, groups)
}

// access lists the projects a user may see: those with a namespace where
// the user may list WorkJobs. Cached for a minute.
func (s *Server) access(ctx context.Context, user string, groups []string) (*api.Viewer, error) {
	key := user + "|" + strings.Join(groups, ",")
	s.mu.Lock()
	if e, ok := s.viewers[key]; ok && time.Now().Before(e.until) {
		s.mu.Unlock()
		return e.viewer, nil
	}
	m := s.m
	s.mu.Unlock()
	v := &api.Viewer{User: user, Projects: []string{}, All: true, Role: RoleOf(groups, s.RoleGroups), Parties: PartiesOf(groups), Groups: groups}
	if m != nil {
		for _, p := range m.projects {
			ok := false
			for _, ns := range p.Spec.Namespaces {
				if m.nsProject[ns] != p.Name {
					continue // a namespace it doesn't own (project.Owners)
				}
				allowed, err := s.allowed(ctx, user, groups, ns, "list", "workjobs", "")
				if err != nil {
					return nil, err
				}
				if allowed {
					ok = true
					break
				}
			}
			if ok {
				v.Projects = append(v.Projects, p.Name)
			} else {
				v.All = false
			}
		}
	}
	s.mu.Lock()
	if s.viewers == nil {
		s.viewers = map[string]accessEntry{}
	}
	s.viewers[key] = accessEntry{viewer: v, until: time.Now().Add(time.Minute)}
	s.mu.Unlock()
	return v, nil
}

// allowed asks the API server whether a user may make a request.
func (s *Server) allowed(ctx context.Context, user string, groups []string, ns, verb, resource, name string) (bool, error) {
	if s.Kube == nil {
		return false, nil
	}
	group := "c4.avalanche.io"
	if resource == "nodes" {
		group = ""
	}
	sar := &authzv1.SubjectAccessReview{Spec: authzv1.SubjectAccessReviewSpec{User: user, Groups: groups,
		ResourceAttributes: &authzv1.ResourceAttributes{Namespace: ns, Verb: verb, Group: group, Resource: resource, Name: name}}}
	out, err := s.Kube.AuthorizationV1().SubjectAccessReviews().Create(ctx, sar, metav1.CreateOptions{})
	if err != nil {
		return false, err
	}
	return out.Status.Allowed, nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, format string, args ...any) {
	out := map[string]string{"error": fmt.Sprintf(format, args...)}
	for _, a := range args {
		// an act refused only for want of the person's touch: a client
		// asks for it and signs again (PEOPLE-KEYS-2 4.3)
		if err, ok := a.(error); ok && errors.Is(err, provenance.ErrNeedsTouch) {
			out["needs"] = schema.GradeConfirmed
		}
	}
	writeJSON(w, code, out)
}

// badViewer is a request that names a viewer that isn't there (400).
type badViewer string

func (e badViewer) Error() string { return string(e) }

// withViewer resolves the viewer or answers 401 (400 for an unknown
// development viewer, 403 for a browser's write without the HUD's
// header).
func (s *Server) withViewer(w http.ResponseWriter, r *http.Request) *api.Viewer {
	v, err := s.viewer(r)
	var bad badViewer
	var forbidden forbiddenViewer
	switch {
	case errors.As(err, &bad):
		fail(w, http.StatusBadRequest, "%v", err)
		return nil
	case errors.As(err, &forbidden):
		fail(w, http.StatusForbidden, "%v", err)
		return nil
	case err != nil:
		fail(w, http.StatusUnauthorized, "%v", err)
		return nil
	}
	if one := s.singlePersonFlag(); one != "" && v.User == one && !v.Solo {
		// A copy: dev viewers are shared.
		solo := *v
		solo.Solo = true
		v = &solo
	}
	return v
}

func (s *Server) current() *model {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.m
}

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	v := s.withViewer(w, r)
	if v == nil {
		return
	}
	m := s.current()
	if m == nil {
		fail(w, http.StatusServiceUnavailable, "the HUD is still reading the farm")
		return
	}
	writeJSON(w, http.StatusOK, s.snapshot(m, s.withPartyRights(r, v)))
}

// handleEvents streams snapshots: at most one a second, only when the
// viewer's snapshot changed, with keepalives in between.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	v := s.withViewer(w, r)
	if v == nil {
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		fail(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	// what the viewer may do about the party list, as of the stream's start
	v = s.withPartyRights(r, v)
	var last []byte
	idle := 0
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		if m := s.current(); m != nil {
			snap := s.snapshot(m, v)
			body, _ := json.Marshal(snap)
			// now changes every second; compare the rest.
			cmp, _ := json.Marshal(struct {
				*api.Snapshot
				Now string `json:"now"`
			}{snap, ""})
			switch {
			case string(cmp) != string(last):
				fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", body)
				last, idle = cmp, 0
			case idle >= 15:
				fmt.Fprint(w, ": keepalive\n\n")
				idle = 0
			default:
				idle++
			}
			fl.Flush()
		}
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
		}
	}
}

// expand gives a development viewer configured with every project ("*")
// the projects that exist now.
func (s *Server) expand(v *api.Viewer) *api.Viewer {
	if !v.All || len(v.Projects) > 0 {
		return v
	}
	out := &api.Viewer{User: v.User, All: true, Projects: []string{}, Role: v.Role, Parties: v.Parties, Groups: v.Groups}
	if m := s.current(); m != nil {
		for _, p := range m.projects {
			out.Projects = append(out.Projects, p.Name)
		}
	}
	return out
}

// RoleOf is a viewer's role from their groups: a group the map names
// (the studio's own group names, --role-groups), else a group named
// c4:role:<role> or c4-role-<role>, for a role in api.Roles. The first
// match wins; none leaves the role empty and the HUD guesses.
func RoleOf(groups []string, byGroup map[string]string) string {
	for _, g := range groups {
		if r, ok := byGroup[g]; ok && slices.Contains(api.Roles, r) {
			return r
		}
	}
	for _, g := range groups {
		r, ok := strings.CutPrefix(g, "c4:role:")
		if !ok {
			r, ok = strings.CutPrefix(g, "c4-role-")
		}
		if ok && slices.Contains(api.Roles, r) {
			return r
		}
	}
	return ""
}

// sandboxProxy passes /sandbox/ to the stand-in tracker as it is, path and
// all. Nothing of the person's sign-in goes with it: the sandbox knows
// people only as the page names them.
func (s *Server) sandboxProxy() http.Handler {
	return &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(s.Sandbox)
		pr.Out.URL.Path, pr.Out.URL.RawPath = pr.In.URL.Path, pr.In.URL.RawPath
		pr.Out.Host = s.Sandbox.Host
		for _, h := range []string{"Authorization", "Cookie", "X-Forwarded-User", "X-Forwarded-Groups", ProxySecretHeader, InstallerHeader, HUDHeader} {
			pr.Out.Header.Del(h)
		}
	}}
}
