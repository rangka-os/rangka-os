package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/errlog"
	"github.com/rangka-os/rangka-os/kernel/internal/files"
	"github.com/rangka-os/rangka-os/kernel/internal/imports"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/maps"
	"github.com/rangka-os/rangka-os/kernel/internal/mcp"
	"github.com/rangka-os/rangka-os/kernel/internal/packages"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/profiler"
	"github.com/rangka-os/rangka-os/kernel/internal/push"
	"github.com/rangka-os/rangka-os/kernel/internal/ratelimit"
	"github.com/rangka-os/rangka-os/kernel/internal/realtime"
	"github.com/rangka-os/rangka-os/kernel/internal/sandbox"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
	"github.com/rangka-os/rangka-os/kernel/internal/sso"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/telemetry"
)

// Server holds what the handlers need. The server package fills it.
type Server struct {
	Version string
	Started time.Time
	Engine  *engine.Engine
	DB      *pg.Pool
	Auth    *auth.Service
	Hub     *realtime.Hub
	// RealtimePoll is set in request-only mode (contract 0040 §4): no hub listener runs, so GET /events answers 409
	// realtime_poll instead of a stream that never carries an event
	RealtimePoll bool
	Queue        *jobs.Queue
	Sched        *jobs.Scheduler
	Changes      *changeset.Service
	Imports      *imports.Service
	WebDir       string              // rangka-os/web, served at /
	BrandDir     string              // installable-app brand files over web/app (RANGKA_BRAND_DIR); "" = the bundled Rangka ones
	TemplatesDir string              // rangka-os/templates (theme and layout templates)
	Org          string              // default organisation
	Site         string              // site name
	DeployTarget string              // dev, docker, helm, desktop, cloud, partner
	Files        files.Store         // attachments blob store; nil = files capability disabled (501 files_disabled)
	MaxUploadMB  int                 // files.max_upload_mb; 0 = 20
	AI           *AIConfig           // rangka-ai sidecar; nil = assistant off (contract 0020)
	Connectors   *connectors.Runtime // connector webhooks (/hooks/…); nil = 404
	Secrets      *secrets.Service    // connector secrets (contract 0017); nil = every auth field reports unset
	LDAP         sso.LDAPEnv         // directory connections: the egress check and the operator's plaintext flag (contract 0153 §6)
	Internal     *Internal           // /_rangka/ endpoints for the hosting side; nil = they do not exist (contract 0040 §1)
	Push         *push.Service       // push notifications (contract 0098); nil = not available
	Log          func(format string, args ...any)

	// HostConnectors are the host connectors this kernel serves (RANGKA_HOST_CONNECTORS, contract 0063 §2); nil or
	// empty = none, as on a self-hosted kernel
	HostConnectors map[string]bool

	// PackageWarnings reports the locked units that are unsigned (signed: false) and those whose pinned version is
	// yanked (contract 0004 §2, §8), for /system/status; nil reports none.
	PackageWarnings func() (unsigned, yanked []string)

	// Packages plans package change sets and lists packages (contract 0004 §5); nil = the routes answer 501.
	Packages *packages.Planner

	previewMu sync.Mutex // guards previews (preview.go)
	previews  []*previewEntry

	blobLocks keyedLocks // per (org, sha256): orders blob removal against uploads of the same bytes (one process)
	// Stop, set by a long-running kernel (server.Start: the serve context's Done), lets file clean-ups run after their
	// answer and cuts them short at shutdown; nil (a request-only kernel, whose process freezes after the answer, and
	// tests) runs them before the answer. cleanups tracks the running ones (WaitCleanups).
	Stop     <-chan struct{}
	cleanups sync.WaitGroup

	ai aiState // assistant limits and health probe (ai.go)

	limiter  ratelimit.Limiter // traffic shaping by the plan's rate (shape.go, contract 0040 §9)
	verified verifiedSet       // credentials verified in this process: they take the tenant's bucket (shape_verified.go)
	proxies  trustedProxies    // RANGKA_TRUSTED_PROXIES: whose X-Forwarded-For names the client (shape_verified.go)
	pairs    pairTries         // device pairing tries per address (devices_api.go, contract 0058 §2)
	portal   ratelimit.Limiter // customer link requests per address (portal.go, contract 0073 §6)
	samlLim  ratelimit.Limiter // SAML assertion consumer per address and per organisation (saml.go, contract 0096 §2.2)
	scimLim  ratelimit.Limiter // SCIM requests per token (scim.go, contract 0096 §5.1)
	ldapLim  ratelimit.Limiter // directory sign-in per address and the owner's test per organisation (ldap.go, contract 0153)
	pushSubs ratelimit.Limiter // device subscriptions per member (push.go, contract 0098 §2)

	formKeyMu sync.Mutex // guards formKey
	formKey   []byte     // open pages' form token key, read once from rk_keys (portal_guard.go, contract 0109 §5)

	corsOrigins corsOrigins // browser origins allowed credentialed CORS: auth.issuer's and RANGKA_CORS_ORIGINS (origins.go)

	// connector OAuth consent starts per person and callbacks per address (connector_oauth.go, contract 0090 §4)
	consentStart, consentCallback ratelimit.Limiter

	// MetadataHTTP fetches an owner's SAML metadata URL (contract 0096 §1.1); nil dials public addresses only.
	MetadataHTTP *http.Client

	// Telemetry is the process's metrics (GET /metrics) and OTLP state (contract 0131 §3, §4); nil = no metrics.
	Telemetry *telemetry.Telemetry
	// MetricsToken is RANGKA_METRICS_TOKEN, the scraper's bearer token; "" = GET /metrics answers 404.
	MetricsToken string

	// Profiler records the requests of organisations whose owner started a recording (contract 0155); nil = the
	// routes answer 501 and nothing is recorded.
	Profiler *profiler.Profiler
}

type ctxKey struct{}

type caller struct {
	p     *auth.Principal
	actor engine.Actor
}

// Actor converts a principal into an engine actor.
func Actor(p *auth.Principal) engine.Actor {
	u := p.User
	name := u.Record
	if name == "" {
		name = u.Email
	}
	a := engine.Actor{Org: u.Org, ID: u.Email, UserName: name, Roles: u.Roles, Human: p.Person(), Outlets: u.Outlets}
	if d := p.Device; d != nil {
		a.Device = &engine.DeviceRef{ID: d.ID, Code: d.Code, Outlet: d.Outlet}
	}
	if p.IsAppKey() { // contract 0164; without a reach every sensitive field stays closed
		a.Key = &engine.KeyReach{}
		if p.Reach != nil {
			a.Key = &engine.KeyReach{Reads: p.Reach.Reads, Sensitive: p.Reach.Sensitive}
		}
	}
	return a
}

// Source is how a principal's writes are attributed in the record history (contract 0101 §5): via is the channel.
func Source(p *auth.Principal, via string) engine.Source {
	kind := "person" // a browser session, a cashier PIN, dev-open
	switch p.Via {
	case "token", "oidc":
		kind = "token"
	case "ai":
		kind = "assistant"
	case "device":
		if p.User == nil {
			kind = "device"
		}
	}
	return engine.Source{Via: via, Kind: kind, TokenID: p.TokenID}
}

// ChangeActor converts a principal into a change-set actor.
func ChangeActor(p *auth.Principal) changeset.Actor {
	kind := "user"
	switch p.Via {
	case "token":
		kind = "cli"
	case "oidc", "ai":
		kind = "ai"
	}
	return changeset.Actor{ID: p.User.Email, Org: p.User.Org, Roles: p.User.Roles, Human: p.Human(), Kind: kind, Assistant: p.Via == "ai", Pin: p.Via == "pin"}
}

func (s *Server) principal(r *http.Request) (*auth.Principal, error) {
	s.proxies.load(s.Log)
	s.proxies.noteForwarded(r, s.Log) // contract 0099 §3: a proxy nobody told the kernel about
	p, err := s.Auth.Resolve(r)
	// shaping (contract 0040 §9): a credential Resolve accepts takes the tenant's bucket from now on; one it does
	// not accept (refused, or a session cookie that is gone or expired: Resolve answers anonymous, dev for a cookie
	// naming no session, or refuses one naming a session) is forgotten. A database error decides nothing.
	switch {
	case err == nil && p != nil && p.Via != "dev":
		s.verified.note(credential(r))
	case err == nil || errors.Is(err, auth.ErrUnauthenticated):
		s.verified.forget(credential(r))
	}
	if err != nil {
		return nil, err
	}
	if p != nil && p.Via == "dev" && p.User.Org == "" {
		p.User.Org = s.Org
	}
	// an integration key reaches the routes its scopes name and nothing else (contract 0106 §4)
	if p != nil && p.IsIntegrationKey() {
		if p.IsAppKey() { // contract 0164
			if err := appKeyGuard(s.Engine.Reg(), p, r); err != nil {
				return nil, err
			}
			p.User, p.Reach = appKeyUser(s.Engine.Reg(), p.User), appKeyReach(s.Engine.Reg(), p)
		} else if err := keyGuard(p, r); err != nil {
			return nil, err
		}
		s.verified.noteKey(credential(r))
	}
	// a members:write token reaches the member API and nothing else (contract 0043 §1)
	if p != nil && p.Via == "token" && p.HasScope(auth.ScopeMembersWrite) && !memberRoute(r) {
		return nil, errScopeLimited
	}
	// viewing as a member (contract 0152 §4): reads, and writes only when asked for and only the member's work
	if p != nil && p.Impersonation != nil {
		if err := impersonationGuard(p, r); err != nil {
			var ref *impRefusal
			if errors.As(err, &ref) {
				s.impRefused(r, p, ref)
			}
			return nil, err
		}
	}
	return p, nil
}

// errScopeLimited refuses a scoped API token outside the routes its scope is for.
var errScopeLimited = errors.New("Token ini hanya untuk API anggota (members:write).")

// memberRoute matches exactly the member routes of contract 0043: PUT and DELETE /api/v1/members/{upstream}/{subject},
// plus GET /api/v1/members/options (contract 0056 §3). DELETE /api/v1/members/{user_id}/pin (contract 0058 §2),
// …/two-factor (0100 §7) and …/lock (0099 §3) are not among them.
func memberRoute(r *http.Request) bool {
	if r.Method == http.MethodGet {
		return r.URL.EscapedPath() == "/api/v1/members/options" // contract 0056 §3
	}
	if r.Method != http.MethodPut && r.Method != http.MethodDelete {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.EscapedPath(), "/api/v1/members/") // a subject may hold an escaped "/"
	if !ok {
		return false
	}
	seg := strings.Split(rest, "/")
	if len(seg) != 2 || seg[0] == "" || seg[1] == "" {
		return false
	}
	// DELETE …/pin, …/two-factor and …/lock are the owner's member actions (contracts 0058, 0100, 0099), not member API
	return !(r.Method == http.MethodDelete && (seg[1] == "pin" || seg[1] == "two-factor" || seg[1] == "lock"))
}

// authed wraps handlers that need a signed-in caller.
func (s *Server) authed(h func(w http.ResponseWriter, r *http.Request, c *caller)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.principal(r)
		if errors.Is(err, errScopeLimited) {
			writeError(w, http.StatusForbidden, "scope_limited", err.Error())
			return
		}
		var ref *impRefusal
		if errors.As(err, &ref) { // contract 0152 §4
			writeError(w, http.StatusForbidden, ref.code, ref.msg)
			return
		}
		if errors.Is(err, auth.ErrDeviceRevoked) {
			writeError(w, http.StatusUnauthorized, "device_revoked", auth.DeviceRevokedMessage)
			return
		}
		var na *auth.ErrIPNotAllowed
		if errors.As(err, &na) { // contract 0114 §5.2: the role is limited to other addresses here
			writeIPNotAllowed(w, na)
			return
		}
		var ns *auth.ErrNeedsSecondStep
		if errors.As(err, &ns) { // contract 0100 §4: the session now waits for its second step
			e := map[string]any{"code": "two_factor_required", "message": ns.Error(), "step": ns.Step}
			if ns.Methods != nil { // contract 0127 §3: what the second step can be answered with
				e["methods"] = ns.Methods
			}
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": e})
			return
		}
		if err != nil && !errors.Is(err, auth.ErrUnauthenticated) {
			writeError(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		// a paired device alone is no person: it reads and writes nothing here (contract 0058 §2)
		if p == nil || p.User == nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="rangka"`)
			writeError(w, http.StatusUnauthorized, "unauthenticated", auth.ErrUnauthenticated.Error())
			return
		}
		// the embedded assistant only reads over REST; it proposes change sets over MCP (contract 0020 §4)
		if p.Via == "ai" && r.Method != http.MethodGet && r.Method != http.MethodHead && strings.HasPrefix(r.URL.Path, "/api/v1/") {
			writeError(w, http.StatusForbidden, "ai_forbidden", auth.AIForbiddenMessage)
			return
		}
		c := &caller{p: p, actor: Actor(p)}
		if err := s.virtualGate(r); err != nil { // contract 0157 §5: only the read routes reach a virtual model
			fail(w, err)
			return
		}
		errlog.SetCaller(r.Context(), c.actor.Org, c.actor.ID) // a 5xx of this request is entered in this org's error log (contract 0131 §1)
		// the request profiler learns the organisation (contract 0155): one atomic load while no recording runs
		if s.Profiler.Active() {
			s.Profiler.SetCaller(r.Context(), c.actor.Org, c.actor.ID, r.Pattern)
		}
		src := Source(p, "api")
		src.IP = s.ClientIP(r) // the access log's address (contract 0123 §2)
		r = r.WithContext(engine.WithSource(r.Context(), src))
		if strings.HasSuffix(c.actor.Org, sandbox.Suffix) { // a request in the ruang coba keeps it alive (contract 0052 §1)
			if err := sandbox.Touch(r.Context(), s.DB, c.actor.Org, time.Now()); err != nil && s.Log != nil {
				s.Log("sandbox: touch %s: %v", c.actor.Org, err)
			}
		}
		if im := p.Impersonation; im != nil { // contract 0152 §5: every audit entry and version names who is behind it
			r = r.WithContext(store.WithImpersonation(r.Context(), im.Tag()))
			if impAudited(p, r) {
				s.impWrite(w, r.WithContext(pg.WithOrg(r.Context(), c.actor.Org)), c, h)
				return
			}
		}
		// queries made while serving this request run with rangka.org set (row-level security backstop)
		h(w, r.WithContext(pg.WithOrg(r.Context(), c.actor.Org)), c)
	}
}

// Handler builds the router.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	a := s.authed
	// records
	mux.HandleFunc("GET /api/v1/meta", a(s.getMeta))
	// themes (contract 0067 §6)
	mux.HandleFunc("GET /api/v1/themes", a(s.listThemes))
	mux.HandleFunc("POST /api/v1/themes/derive", a(s.deriveTheme))
	mux.HandleFunc("POST /api/v1/themes/from-image", a(s.themeFromImage))
	mux.HandleFunc("GET /api/v1/me/appearance", a(s.getAppearance))
	mux.HandleFunc("PUT /api/v1/me/appearance", a(s.putAppearance))
	mux.HandleFunc("DELETE /api/v1/me/appearance", a(s.deleteAppearance))
	// a person's language and time zone, and the translation report (contract 0125)
	mux.HandleFunc("GET /api/v1/me/locale", a(s.getLocale))
	mux.HandleFunc("PUT /api/v1/me/locale", a(s.putLocale))
	mux.HandleFunc("DELETE /api/v1/me/locale", a(s.deleteLocale))
	mux.HandleFunc("GET /api/v1/translations/missing", a(s.missingTranslations))
	mux.HandleFunc("GET /api/v1/r/{model}", a(s.listRecords))
	mux.HandleFunc("GET /api/v1/aggregate/{model}", a(s.aggregateRecords))
	// saved views (contract 0102)
	mux.HandleFunc("GET /api/v1/views/{model}", a(s.listViews))
	mux.HandleFunc("POST /api/v1/views/{model}", a(s.createView))
	mux.HandleFunc("GET /api/v1/views/{model}/{id}", a(s.getView))
	mux.HandleFunc("PATCH /api/v1/views/{model}/{id}", a(s.patchView))
	mux.HandleFunc("DELETE /api/v1/views/{model}/{id}", a(s.deleteView))
	mux.HandleFunc("PUT /api/v1/views/{model}/defaults/{role}", a(s.putViewDefault))
	mux.HandleFunc("DELETE /api/v1/views/{model}/defaults/{role}", a(s.deleteViewDefault))
	mux.HandleFunc("POST /api/v1/r/{model}", a(s.idempotent(s.createRecord)))
	mux.HandleFunc("PUT /api/v1/r/{model}", a(s.idempotent(s.putSingle))) // contract 0112 §5: save a single model's record
	mux.HandleFunc("POST /api/v1/compute/{model}", a(s.computeRecord))
	mux.HandleFunc("GET /api/v1/r/{model}/{name}", a(s.getRecord))
	mux.HandleFunc("PATCH /api/v1/r/{model}/{name}", a(s.patchRecord))
	mux.HandleFunc("DELETE /api/v1/r/{model}/{name}", a(s.deleteRecord))
	mux.HandleFunc("POST /api/v1/r/{model}/submit", a(s.submitMany))
	mux.HandleFunc("POST /api/v1/r/{model}/{name}/{verb}", a(s.idempotent(s.lifecycle)))
	mux.HandleFunc("GET /api/v1/attachments/{id}", a(s.getAttachment))
	mux.HandleFunc("DELETE /api/v1/attachments/{id}", a(s.deleteAttachment))
	mux.HandleFunc("POST /api/v1/r/{model}/{name}/actions/{action}", a(s.idempotent(s.runAction)))
	// guarded record routes: the guard checks the permission, then the stream's handler runs
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/print", s.recordGuard("print", s.printRecord))
	// message files (contract 0116 §9)
	mux.HandleFunc("GET /api/v1/messages", a(s.listMessages))
	mux.HandleFunc("POST /api/v1/messages/{name}/preview", a(s.previewMessage))
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/attachments", s.recordGuard("read", s.listAttachments))
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/versions", a(s.listVersions))
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/links", a(s.recordLinks)) // contract 0106 §7
	// the owner's history routes by record uid, live or deleted (contract 0101 §7a, §10a)
	mux.HandleFunc("GET /api/v1/versions/{model}", a(s.listIncarnations))
	mux.HandleFunc("GET /api/v1/versions/{model}/{uid}", a(s.versionsByUID))
	mux.HandleFunc("DELETE /api/v1/versions/{model}/{uid}", a(s.eraseVersions))
	// Sampah, the restore bin (contract 0104)
	mux.HandleFunc("GET /api/v1/trash", a(s.listTrash))
	mux.HandleFunc("POST /api/v1/trash/purge", a(s.purgeTrashMany))
	mux.HandleFunc("GET /api/v1/trash/{model}/{uid}", a(s.getTrash))
	mux.HandleFunc("POST /api/v1/trash/{model}/{uid}/restore", a(s.restoreTrash))
	mux.HandleFunc("DELETE /api/v1/trash/{model}/{uid}", a(s.purgeTrash))
	mux.HandleFunc("POST /api/v1/r/{model}/{name}/attachments", s.recordGuard("write", s.uploadAttachment))
	// personal data requests under UU PDP (contract 0128 §5): the owner's register; the copy and completing need a person
	mux.HandleFunc("GET /api/v1/data-requests", a(s.listDataRequests))
	mux.HandleFunc("POST /api/v1/data-requests", a(s.createDataRequest))
	mux.HandleFunc("GET /api/v1/data-requests/{id}", a(s.getDataRequest))
	mux.HandleFunc("GET /api/v1/data-requests/{id}/export", a(s.exportDataRequest))
	mux.HandleFunc("POST /api/v1/data-requests/{id}/complete", a(s.completeDataRequest))
	mux.HandleFunc("POST /api/v1/data-requests/{id}/reject", a(s.rejectDataRequest))
	mux.HandleFunc("POST /api/v1/data-requests/{id}/notified", a(s.notifiedDataRequest))

	// comments and @mentions on records (contract 0103 §8)
	// the record timeline (contract 0105)
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/timeline", a(s.recordTimeline))
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/transitions", a(s.recordTransitions))
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/comments", a(s.listComments))
	mux.HandleFunc("POST /api/v1/r/{model}/{name}/comments", a(s.addComment))
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/comments/mentionable", a(s.mentionable))
	mux.HandleFunc("PATCH /api/v1/r/{model}/{name}/comments/{id}", a(s.editComment))
	mux.HandleFunc("DELETE /api/v1/r/{model}/{name}/comments/{id}", a(s.deleteComment))
	// assignments on records and Tugas saya (contract 0113 §7)
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/assignments", a(s.listAssignments))
	mux.HandleFunc("POST /api/v1/r/{model}/{name}/assignments", a(s.assign))
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/assignments/assignable", a(s.assignable))
	mux.HandleFunc("PATCH /api/v1/r/{model}/{name}/assignments/{id}", a(s.editAssignment))
	mux.HandleFunc("POST /api/v1/r/{model}/{name}/assignments/{id}/done", a(s.assignmentDone))
	mux.HandleFunc("POST /api/v1/r/{model}/{name}/assignments/{id}/cancel", a(s.assignmentCancel))
	mux.HandleFunc("GET /api/v1/assignments", a(s.myTasks))
	// auto-repeat (contract 0144 §8) and personal reminders (contract 0145 §8) on records
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/repeat", a(s.getRecordRepeat))
	mux.HandleFunc("PUT /api/v1/r/{model}/{name}/repeat", a(s.putRecordRepeat))
	mux.HandleFunc("DELETE /api/v1/r/{model}/{name}/repeat", a(s.deleteRecordRepeat))
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/repeat/runs", a(s.recordRepeatRuns))
	mux.HandleFunc("GET /api/v1/repeats", a(s.listRepeats))
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/reminders", a(s.recordReminders))
	mux.HandleFunc("POST /api/v1/r/{model}/{name}/reminders", a(s.setReminder))
	mux.HandleFunc("GET /api/v1/reminders", a(s.myReminders))
	mux.HandleFunc("DELETE /api/v1/reminders/{id}", a(s.cancelReminder))
	// follow, tags and shares of a record (contract 0151 §5)
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/follow", a(s.follow))
	mux.HandleFunc("PUT /api/v1/r/{model}/{name}/follow", a(s.follow))
	mux.HandleFunc("DELETE /api/v1/r/{model}/{name}/follow", a(s.follow))
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/tags", a(s.recordTags))
	mux.HandleFunc("PUT /api/v1/r/{model}/{name}/tags", a(s.setRecordTags))
	mux.HandleFunc("GET /api/v1/tags", a(s.orgTags))
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/shares", a(s.listShares))
	mux.HandleFunc("POST /api/v1/r/{model}/{name}/shares", a(s.share))
	mux.HandleFunc("GET /api/v1/r/{model}/{name}/shares/candidates", a(s.shareCandidates))
	mux.HandleFunc("DELETE /api/v1/r/{model}/{name}/shares/{id}", a(s.revokeShare))
	mux.HandleFunc("GET /api/v1/shared", a(s.sharedWithMe))
	// bulk field edit (contract 0119 §5)
	mux.HandleFunc("POST /api/v1/bulk-edits", a(s.startBulkEdit))
	mux.HandleFunc("GET /api/v1/bulk-edits", a(s.listBulkEdits))
	mux.HandleFunc("GET /api/v1/bulk-edits/{id}", a(s.getBulkEdit))
	mux.HandleFunc("POST /api/v1/bulk-edits/{id}/cancel", a(s.cancelBulkEdit))
	mux.HandleFunc("GET /api/v1/dashboards/{name}", a(s.getDashboard))
	mux.HandleFunc("GET /api/v1/screens/{name}", a(s.getScreen))
	mux.HandleFunc("GET /api/v1/export/r/{model}", a(s.exportRecords))
	mux.HandleFunc("GET /api/v1/export/dashboards/{name}", a(s.exportDashboard))
	// pivots and reports (contract 0120)
	mux.HandleFunc("GET /api/v1/pivot/{model}", a(s.pivotRecords))
	mux.HandleFunc("GET /api/v1/reports", a(s.listReports))
	mux.HandleFunc("GET /api/v1/reports/{name}", a(s.runReport))
	mux.HandleFunc("GET /api/v1/export/pivot/{model}", a(s.exportPivot))
	mux.HandleFunc("GET /api/v1/export/reports/{name}", a(s.exportReport))
	// background report runs (contract 0154 §7)
	mux.HandleFunc("POST /api/v1/reports/{name}/runs", a(s.startReportRun))
	mux.HandleFunc("POST /api/v1/pivot/{model}/runs", a(s.startPivotRun))
	mux.HandleFunc("GET /api/v1/report-runs", a(s.listReportRuns))
	mux.HandleFunc("GET /api/v1/report-runs/{id}", a(s.getReportRun))
	mux.HandleFunc("GET /api/v1/report-runs/{id}/result", a(s.reportRunResult))
	mux.HandleFunc("GET /api/v1/report-runs/{id}/export", a(s.exportReportRun))
	// scheduled delivery (contract 0121 §7)
	mux.HandleFunc("GET /api/v1/schedules", a(s.listSchedules))
	mux.HandleFunc("POST /api/v1/schedules", a(s.createSchedule))
	mux.HandleFunc("POST /api/v1/schedules/preview", a(s.previewSchedule))
	mux.HandleFunc("GET /api/v1/schedules/{id}", a(s.getSchedule))
	mux.HandleFunc("PATCH /api/v1/schedules/{id}", a(s.patchSchedule))
	mux.HandleFunc("DELETE /api/v1/schedules/{id}", a(s.deleteSchedule))
	mux.HandleFunc("POST /api/v1/schedules/{id}/run", a(s.runSchedule))
	mux.HandleFunc("POST /api/v1/schedules/{id}/unsubscribe", a(s.unsubscribeSchedule))
	mux.HandleFunc("GET /api/v1/schedules/{id}/sends", a(s.scheduleSends))
	mux.HandleFunc("POST /api/v1/flows/{name}/run", a(s.runFlow))
	// imports
	mux.HandleFunc("POST /api/v1/imports/{import}", a(s.previewImport))
	mux.HandleFunc("POST /api/v1/imports/{import}/{id}/commit", a(s.commitImport))
	mux.HandleFunc("GET /api/v1/imports/{import}/template", a(s.importTemplate))
	mux.HandleFunc("GET /api/v1/imports/{import}/{id}", a(s.getImport))
	mux.HandleFunc("GET /api/v1/imports/{import}", a(s.listImports))
	// realtime
	mux.HandleFunc("GET /api/v1/events", a(func(w http.ResponseWriter, r *http.Request, c *caller) {
		if s.RealtimePoll { // no hub listens in request-only mode: clients poll instead (contract 0040 §4)
			writeError(w, http.StatusConflict, "realtime_poll", "Server ini tidak mengirim kabar langsung; muat ulang secara berkala.")
			return
		}
		// the stream ends when its session or token does, or its address stops being allowed (contract 0114 §4)
		p, ip := c.p, s.ClientIP(r)
		cred := realtime.Credential{Session: p.Session, Token: p.TokenID, Alive: func(ctx context.Context) bool { return s.Auth.StillValid(ctx, p, ip) }}
		s.Hub.ServeSSE(w, r, c.actor.Org, s.eventAllow(r.Context(), c.actor), cred)
	}))
	// the person's inbox of kernel notices (contract 0066 §4.1)
	mux.HandleFunc("GET /api/v1/notices", a(s.listNotices))
	mux.HandleFunc("POST /api/v1/notices/read", a(s.readNotices))
	mux.HandleFunc("GET /api/v1/notices/prefs", a(s.getNoticePrefs))
	mux.HandleFunc("PUT /api/v1/notices/prefs", a(s.putNoticePrefs))
	// the person's devices for push notifications (contract 0098 §2)
	s.pushRoutes(mux, a)
	// approvals
	mux.HandleFunc("GET /api/v1/approvals", a(s.listApprovals))
	mux.HandleFunc("GET /api/v1/approvals/{id}", a(s.getApproval))
	mux.HandleFunc("POST /api/v1/approvals/{id}/approve", a(s.decideApproval(true)))
	mux.HandleFunc("POST /api/v1/approvals/{id}/reject", a(s.decideApproval(false)))
	// change sets
	mux.HandleFunc("GET /api/v1/changesets", a(s.listChangesets))
	mux.HandleFunc("POST /api/v1/changesets", a(s.proposeChangeset))
	mux.HandleFunc("GET /api/v1/changesets/{id}", a(s.getChangeset))
	mux.HandleFunc("POST /api/v1/changesets/{id}/{verb}", a(s.changesetVerb))
	// live preview of a change set (contract 0015 §4): read-only
	mux.HandleFunc("GET /api/v1/preview", a(s.previewRoot))
	mux.HandleFunc("GET /api/v1/preview/{id}/meta", a(s.previewGuard(s.previewMeta)))
	mux.HandleFunc("GET /api/v1/preview/{id}/r/{model}", a(s.previewGuard(s.previewList)))
	mux.HandleFunc("GET /api/v1/preview/{id}/r/{model}/{name}", a(s.previewGuard(s.previewGet)))
	mux.HandleFunc("GET /api/v1/preview/{id}/dashboards/{name}", a(s.previewGuard(s.previewDashboard)))
	mux.HandleFunc("GET /api/v1/preview/{id}/r/{model}/{name}/print", a(s.previewGuard(s.previewPrint))) // contract 0135 §5
	// the print format designer (contract 0135 §5)
	mux.HandleFunc("GET /api/v1/print-designer/{format}", a(s.getPrintDesign))
	mux.HandleFunc("POST /api/v1/print-designer/render", a(s.renderPrintDesign))
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		mux.HandleFunc(m+" /api/v1/preview/{path...}", a(s.previewReadOnly))
		mux.HandleFunc(m+" /api/v1/preview", a(s.previewReadOnly))
	}
	// process canvas (contract 0014)
	mux.HandleFunc("GET /api/v1/processes", a(s.listProcesses))
	mux.HandleFunc("GET /api/v1/processes/{name}", a(s.getProcess))
	mux.HandleFunc("POST /api/v1/processes/{name}/ops", a(s.processOps))
	mux.HandleFunc("PUT /api/v1/processes/{name}/layout", a(s.putProcessLayout))
	// Mulai di sini (contract 0053 §2–3)
	mux.HandleFunc("GET /api/v1/onboarding", a(s.getOnboarding))
	mux.HandleFunc("POST /api/v1/onboarding/hide", a(s.postOnboardingHide))
	mux.HandleFunc("GET /api/v1/onboarding/tours", a(s.getTours)) // tur sorotan (contract 0053 §7)
	mux.HandleFunc("PUT /api/v1/onboarding/tours/{tour...}", a(s.putTour))
	// system, orgs, files
	mux.HandleFunc("GET /api/v1/system/status", a(func(w http.ResponseWriter, r *http.Request, c *caller) {
		writeJSON(w, 200, s.Status(r.Context(), c.actor.Org))
	}))
	mux.HandleFunc("GET /api/v1/system/jobs", a(s.listJobs))
	mux.HandleFunc("GET /api/v1/system/jobs/{id}", a(s.getJob))
	mux.HandleFunc("POST /api/v1/system/jobs/{id}/replay", a(s.replayJob))
	// error log and metrics (contract 0131)
	mux.HandleFunc("GET /api/v1/system/errors", a(s.listErrors))
	mux.HandleFunc("GET /api/v1/system/errors/{id}", a(s.getErrorGroup))
	mux.HandleFunc("POST /api/v1/system/errors/{id}/resolve", a(s.resolveErrorGroup(true)))
	mux.HandleFunc("POST /api/v1/system/errors/{id}/reopen", a(s.resolveErrorGroup(false)))
	mux.HandleFunc("GET /metrics", s.serveMetrics)
	// request profiler (contract 0155): owner only
	mux.HandleFunc("GET /api/v1/fx-rates", a(s.listFXRates)) // contract 0159 §4
	mux.HandleFunc("POST /api/v1/fx-rates", a(s.saveFXRate))
	mux.HandleFunc("DELETE /api/v1/fx-rates/{currency}/{date}", a(s.deleteFXRate))
	mux.HandleFunc("GET /api/v1/system/profiles", a(s.listProfiles))
	mux.HandleFunc("POST /api/v1/system/profiles", a(s.startProfile))
	mux.HandleFunc("GET /api/v1/system/profiles/{id}", a(s.getProfile))
	mux.HandleFunc("POST /api/v1/system/profiles/{id}/stop", a(s.stopProfile))
	mux.HandleFunc("DELETE /api/v1/system/profiles/{id}", a(s.deleteProfile))
	mux.HandleFunc("GET /api/v1/system/profiles/{id}/requests", a(s.listProfileRequests))
	mux.HandleFunc("GET /api/v1/system/profiles/{id}/requests/{rid}", a(s.getProfileRequest))
	mux.HandleFunc("GET /api/v1/system/audit", a(s.listAudit))
	// the audit screen and its export, with the access log of sensitive models (contract 0123 §3): owner only
	mux.HandleFunc("GET /api/v1/audit", a(s.listAuditLog))
	mux.HandleFunc("GET /api/v1/audit/export", a(s.exportAuditLog))
	mux.HandleFunc("GET /api/v1/catalogue", a(s.getCatalogue))              // modules, apps and connectors to install (contract 0036)
	mux.HandleFunc("POST /api/v1/catalogue/propose", a(s.proposeCatalogue)) // Pasang / Lepas (contract 0036 §4)
	// app packages (contract 0004 §5): list, plan, refresh the index, propose a purge, read a detached model
	mux.HandleFunc("GET /api/v1/packages", a(s.getPackages))
	mux.HandleFunc("POST /api/v1/packages/plan", a(s.planPackages))
	mux.HandleFunc("POST /api/v1/packages/refresh", a(s.refreshPackages))
	mux.HandleFunc("POST /api/v1/packages/purge", a(s.purgePackage))
	mux.HandleFunc("GET /api/v1/packages/detached/{model}", a(s.detachedRows))
	mux.HandleFunc("GET /api/v1/patches", a(s.getPatches)) // data patches and this org's record (contract 0134 §6)
	// sandboxed scripts (contract 0108): api scripts, and the scripts' pages, run log and disable switch
	mux.HandleFunc("POST /api/v1/m/{name}", a(s.callScript))
	mux.HandleFunc("GET /api/v1/scripts", a(s.listScripts))
	mux.HandleFunc("GET /api/v1/scripts/{name}", a(s.getScript))
	mux.HandleFunc("GET /api/v1/scripts/{name}/runs", a(s.listScriptRuns))
	mux.HandleFunc("POST /api/v1/scripts/{name}/disable", a(s.disableScript))
	// connector field mappings (contract 0081 §5)
	mux.HandleFunc("GET /api/v1/mappings", a(s.listMappings))
	mux.HandleFunc("GET /api/v1/mappings/{name}", a(s.getMapping))
	mux.HandleFunc("POST /api/v1/mappings/preview", a(s.previewMapping))
	// connector secrets, write-only (contract 0017 §3): no answer ever carries a value
	mux.HandleFunc("GET /api/v1/connectors/{connector}/auth", a(s.getConnectorAuth))
	mux.HandleFunc("PUT /api/v1/connectors/{connector}/auth/{field}", a(s.putConnectorAuth))
	mux.HandleFunc("DELETE /api/v1/connectors/{connector}/auth/{field}", a(s.deleteConnectorAuth))
	mux.HandleFunc("GET /api/v1/connectors/{connector}/environment", a(s.getConnectorEnvironment))
	mux.HandleFunc("PUT /api/v1/connectors/{connector}/environment", a(s.putConnectorEnvironment))
	// connector health and quota (contract 0080 §6)
	mux.HandleFunc("GET /api/v1/connectors/health", a(s.listConnectorHealth))
	mux.HandleFunc("GET /api/v1/connectors/{connector}/health", a(s.getConnectorHealth))
	// OAuth consent (contract 0090 §4): the callback is the vendor's redirect, so it is not behind a(...)
	mux.HandleFunc("GET /api/v1/connectors/{connector}/oauth", a(s.getConnectorOAuth))
	mux.HandleFunc("POST /api/v1/connectors/{connector}/oauth/start", a(s.postConnectorOAuthStart))
	mux.HandleFunc("DELETE /api/v1/connectors/{connector}/oauth", a(s.deleteConnectorOAuth))
	mux.HandleFunc("GET "+connectors.ConsentCallbackPath, s.connectorOAuthCallback)
	// test and confirm a company connector (contract 0033 §3, §4)
	mux.HandleFunc("GET /api/v1/connectors/{connector}/test", a(s.getConnectorTest))
	mux.HandleFunc("POST /api/v1/connectors/{connector}/test", a(s.postConnectorTest))
	mux.HandleFunc("POST /api/v1/connectors/{connector}/confirm-writes", a(s.postConnectorConfirmWrites))
	// outbound webhooks (contract 0092 §9): owner only
	mux.HandleFunc("GET /api/v1/webhooks", a(s.listWebhooks))
	mux.HandleFunc("POST /api/v1/webhooks", a(s.createWebhook))
	mux.HandleFunc("GET /api/v1/webhooks/{id}", a(s.getWebhook))
	mux.HandleFunc("PATCH /api/v1/webhooks/{id}", a(s.patchWebhook))
	mux.HandleFunc("DELETE /api/v1/webhooks/{id}", a(s.deleteWebhook))
	mux.HandleFunc("POST /api/v1/webhooks/{id}/secret", a(s.rotateWebhookSecret))
	mux.HandleFunc("POST /api/v1/webhooks/{id}/confirm", a(s.confirmWebhook))
	mux.HandleFunc("POST /api/v1/webhooks/{id}/test", a(s.testWebhook))
	mux.HandleFunc("GET /api/v1/webhooks/{id}/deliveries", a(s.listWebhookDeliveries))
	mux.HandleFunc("GET /api/v1/webhooks/{id}/deliveries/{msg}", a(s.getWebhookDelivery))
	mux.HandleFunc("POST /api/v1/webhooks/{id}/deliveries/{msg}/redeliver", a(s.redeliverWebhook))
	// member API (contract 0043): API tokens with members:write only
	mux.HandleFunc("GET /api/v1/members/options", a(s.memberOptions)) // contract 0056 §3
	mux.HandleFunc("PUT /api/v1/members/{upstream}/{subject}", a(s.putMember))
	mux.HandleFunc("DELETE /api/v1/members/{upstream}/{subject}", a(s.deleteMember))
	// Pengaturan → Tim (contract 0056 §4): the owner's browser session only
	mux.HandleFunc("GET /api/v1/team", a(s.getTeam))
	mux.HandleFunc("POST /api/v1/team", a(s.postTeam))
	mux.HandleFunc("PATCH /api/v1/team/{user_id}", a(s.patchTeam))
	mux.HandleFunc("DELETE /api/v1/team/{user_id}", a(s.deleteTeam))
	mux.HandleFunc("GET /api/v1/plan", a(s.getPlan)) // plan limits and usage (contract 0028)
	mux.HandleFunc("GET /api/v1/orgs", a(s.listOrgs))
	mux.HandleFunc("GET /api/v1/sandbox", a(s.getSandbox)) // ruang coba (contract 0052)
	mux.HandleFunc("POST /api/v1/sandbox", a(s.createSandbox))
	mux.HandleFunc("POST /api/v1/sandbox/reset", a(s.resetSandbox))
	mux.HandleFunc("DELETE /api/v1/sandbox", a(s.deleteSandbox))
	mux.HandleFunc("GET /api/v1/orgs/{id}/members", a(s.listMembers))
	mux.HandleFunc("GET /api/v1/files", a(s.listFiles))
	mux.HandleFunc("GET /api/v1/files/{path...}", a(s.getFile))
	mux.HandleFunc("GET /api/v1/files/meta", a(s.listFiles)) // v0 aliases
	mux.HandleFunc("GET /api/v1/files/meta/{path...}", a(s.getFile))
	mux.HandleFunc("POST /api/v1/tokens", a(s.createToken))
	// integration keys (contract 0106 §2), the OpenAPI document and its docs page (contract 0133)
	mux.HandleFunc("POST /api/v1/integration-keys", a(s.createIntegrationKey))
	mux.HandleFunc("GET /api/v1/integration-keys", a(s.listIntegrationKeys))
	mux.HandleFunc("DELETE /api/v1/integration-keys/{id}", a(s.deleteIntegrationKey))
	mux.HandleFunc("GET /api/v1/openapi.json", a(s.openAPI))
	mux.HandleFunc("GET /api/v1/docs", a(s.openAPIDocs))
	// paired devices (contract 0058 §2): codes, list and revoke for owner and head office; pairing is not signed in
	mux.HandleFunc("POST /api/v1/devices/codes", a(s.createPairingCode))
	mux.HandleFunc("GET /api/v1/devices", a(s.listDevices))
	mux.HandleFunc("DELETE /api/v1/devices/{id}", a(s.revokeDevice))
	// rangka-edge self-update per outlet (contract 0138 §2): rollout or hold
	mux.HandleFunc("GET /api/v1/devices/updates", a(s.listEdgeUpdates))
	mux.HandleFunc("PUT /api/v1/devices/updates/{outlet}", a(s.putEdgeUpdate))
	mux.HandleFunc("DELETE /api/v1/devices/updates/{outlet}", a(s.deleteEdgeUpdate))
	// head-office exceptions (contract 0058 §10): owner and head office
	mux.HandleFunc("GET /api/v1/exceptions", a(s.listExceptions))
	mux.HandleFunc("POST /api/v1/exceptions/{id}/resolve", a(s.resolveException))
	mux.HandleFunc("POST /auth/device/pair", s.pairBrowser)
	// cashier PIN and unlock (contract 0058 §2): staff list and unlock take the device cookie alone
	mux.HandleFunc("PUT /auth/pin", a(s.putPin))
	mux.HandleFunc("GET /auth/device/staff", s.withDevice(s.deviceStaff))
	mux.HandleFunc("POST /auth/device/unlock", s.withDevice(s.deviceUnlock))
	mux.HandleFunc("DELETE /api/v1/members/{user_id}/pin", a(s.clearMemberPin))
	// two-factor sign-in and login protection (contracts 0099, 0100)
	mux.HandleFunc("POST /auth/two-factor/verify", s.verifyTwoFactor)
	mux.HandleFunc("POST /auth/two-factor/enrol", s.enrolTwoFactor)
	mux.HandleFunc("POST /auth/two-factor/confirm", s.confirmTwoFactor)
	mux.HandleFunc("GET /api/v1/me/security", a(s.getSecurity))
	mux.HandleFunc("DELETE /api/v1/me/two-factor", a(s.deleteMyTwoFactor))
	mux.HandleFunc("POST /api/v1/me/two-factor/recovery-codes", a(s.renewRecoveryCodes))
	// passkeys (contract 0127)
	mux.HandleFunc("POST /auth/passkey/sign-in/options", s.passkeySignInOptions)
	mux.HandleFunc("POST /auth/passkey/sign-in", s.passkeySignIn)
	mux.HandleFunc("POST /auth/two-factor/passkey/options", s.passkeySecondStepOptions)
	mux.HandleFunc("POST /auth/two-factor/passkey", s.passkeySecondStep)
	mux.HandleFunc("POST /auth/passkey/register/options", s.passkeyRegisterOptions)
	mux.HandleFunc("POST /auth/passkey/register", s.passkeyRegister)
	mux.HandleFunc("GET /api/v1/me/passkeys", a(s.listMyPasskeys))
	mux.HandleFunc("DELETE /api/v1/me/passkeys/{id}", a(s.deleteMyPasskey))
	mux.HandleFunc("POST /api/v1/me/password", a(s.changePassword))
	mux.HandleFunc("POST /api/v1/me/sign-out-everywhere", a(s.signOutEverywhere))
	s.sessionRoutes(mux, a)       // contract 0114
	s.impersonationRoutes(mux, a) // contract 0152
	mux.HandleFunc("DELETE /api/v1/members/{user_id}/two-factor", a(s.resetMemberTwoFactor))
	mux.HandleFunc("DELETE /api/v1/members/{user_id}/lock", a(s.unlockMember))
	mux.HandleFunc("POST /api/v1/edge/register", s.registerEdge)
	mux.HandleFunc("POST /api/v1/edge/events", s.withEdge(s.edgeEvents)) // contract 0058 §4: the device or its PIN session
	mux.HandleFunc("GET /api/v1/edge/config", s.withEdge(s.edgeConfig))  // contract 0058 §7
	mux.HandleFunc("GET /api/v1/edge/data/{set}", s.withEdge(s.edgeData))
	mux.HandleFunc("POST /api/v1/edge/heartbeat", s.withEdge(s.edgeHeartbeat)) // contract 0058 §11
	// embedded assistant (contract 0020): relayed to the rangka-ai sidecar; a() refuses assistant tokens
	mux.HandleFunc("POST /api/v1/ai/chat", a(s.aiChat))
	// portal pages (contract 0073): member link routes and the customer routes under /p/
	s.portalRoutes(mux)
	// connector webhooks (contract 0002 §A.1, 0017 §7): not signed in; the org's secrets verify each request
	mux.HandleFunc("POST /hooks/{org}/{connector}/{trigger}", s.hook)
	mux.HandleFunc("GET /hooks/{org}/{connector}/{trigger}", s.hook)
	mux.HandleFunc("POST /hooks/{connector}/{trigger}", s.hook)
	mux.HandleFunc("GET /hooks/{connector}/{trigger}", s.hook)
	// auth and Rangka ID
	mux.HandleFunc("POST /auth/login", s.login)
	mux.HandleFunc("POST /auth/link", s.useSigninLink) // sign-in link of Tim (contract 0056 §4)
	mux.HandleFunc("POST /auth/logout", s.logout)
	mux.HandleFunc("POST /auth/org", a(s.switchOrg))
	mux.HandleFunc("GET /auth/me", a(s.me))
	// upstream sign-in (contract 0042): the kernel as relying party of an external OpenID Provider
	mux.HandleFunc("GET /auth/providers", s.Auth.Providers)
	mux.HandleFunc("GET /auth/upstream/{id}/start", s.Auth.UpstreamStart)
	mux.HandleFunc("GET /auth/upstream/{id}/callback", s.Auth.UpstreamCallback)
	// SAML sign-in per organisation (contract 0096 §2): the kernel as service provider of the organisation's IdP
	mux.HandleFunc("GET /auth/saml/{org}/metadata", s.samlMetadata)
	mux.HandleFunc("GET /auth/saml/{org}/login", s.samlLogin)
	mux.HandleFunc("POST /auth/saml/{org}/acs", s.samlACS)
	mux.HandleFunc("POST /auth/saml/{org}/link", s.samlLink)
	// identity settings and SCIM tokens of the organisation (contract 0096 §1): its owner with a browser session
	mux.HandleFunc("GET /api/v1/sso", a(s.getSSO))
	mux.HandleFunc("PUT /api/v1/sso", a(s.putSSO))
	mux.HandleFunc("DELETE /api/v1/sso", a(s.deleteSSO))
	mux.HandleFunc("POST /api/v1/sso/metadata", a(s.postSSOMetadata))
	mux.HandleFunc("POST /api/v1/sso/sp-key/ack", a(s.ackSPKey))
	mux.HandleFunc("POST /api/v1/sso/scim-tokens", a(s.postSCIMToken))
	mux.HandleFunc("DELETE /api/v1/sso/scim-tokens/{id}", a(s.deleteSCIMToken))
	// SCIM 2.0 (contract 0096 §5): SCIM tokens only
	s.scimRoutes(mux)
	// LDAP / Active Directory sign-in and its settings (contract 0153)
	s.ldapRoutes(mux)
	mux.HandleFunc("GET /.well-known/openid-configuration", s.Auth.Discovery)
	mux.HandleFunc("GET /oauth/authorize", s.Auth.Authorize)
	mux.HandleFunc("POST /oauth/authorize", s.Auth.Authorize)
	mux.HandleFunc("POST /oauth/token", s.Auth.Token)
	mux.HandleFunc("GET /oauth/userinfo", s.Auth.UserInfo)
	mux.HandleFunc("GET /oauth/jwks", s.Auth.JWKS)
	// MCP
	mcpHandler := &mcp.Handler{
		Version: s.Version,
		// an integration key outside its scopes (contract 0106 §4) and an address outside the role's allowlist (contract
		// 0114 §5.2): 403, not 401
		Forbidden: func(err error) bool {
			var na *auth.ErrIPNotAllowed
			var ref *impRefusal
			return errors.Is(err, errKeyLimited) || errors.As(err, &na) || errors.As(err, &ref)
		},
		Resolve: func(r *http.Request) (*mcp.Caller, error) {
			p, err := s.principal(r)
			// a cashier's PIN session (contract 0058 §2) does not reach MCP: it answers like no credential
			if err != nil || p == nil || p.User == nil || p.Via == "pin" || !mcp.RequireScope(p) {
				return nil, err
			}
			src := Source(p, "mcp")
			src.IP = s.ClientIP(r) // the access log's address (contract 0123 §2)
			mc := &mcp.Caller{Actor: Actor(p), Change: ChangeActor(p), Principal: p.Kind(), UserID: inboxUser(p), Source: src, AppKey: p.IsAppKey()}
			if p.Reach != nil {
				mc.SensitiveApps = p.Reach.Apps
			}
			if im := p.Impersonation; im != nil { // contract 0152 §4.2: read tools only, audited under the impersonation
				tag := im.Tag()
				mc.Impersonation = &tag
			}
			return mc, nil
		},
		Engine:    func() *engine.Engine { return s.Engine },
		Changes:   s.Changes,
		Meta:      func(ctx context.Context, a engine.Actor) (any, error) { return s.Meta(ctx, a) },
		File:      func(ctx context.Context, p string) (any, error) { return s.File(p) },
		Status:    func(ctx context.Context, org string) any { return s.Status(ctx, org) },
		Catalogue: func() any { return s.Engine.Reg().Catalogue() },
		Packages:  s.mcpPackages,
		Patches:   s.mcpPatches,
		Scripts:   s.mcpScripts,
		Skills:    s.skillLibrary,
		Onboarding: func(ctx context.Context, a engine.Actor) (any, error) {
			return s.Onboarding(pg.WithOrg(ctx, a.Org), a)
		},
		Notices: func(ctx context.Context, a engine.Actor, userID int64, unread bool) (any, error) {
			if userID == 0 {
				return map[string]any{"data": []any{}, "unread": 0}, nil
			}
			items, n, _, err := store.ListNotices(pg.WithOrg(ctx, a.Org), s.DB, store.NoticeFilter{Org: a.Org, User: userID, Limit: 50, Unread: unread})
			if err != nil {
				return nil, err
			}
			return map[string]any{"data": items, "unread": n}, nil
		},
	}
	for _, m := range []string{"POST", "GET", "DELETE"} {
		mux.Handle(m+" /mcp", mcpHandler)
	}
	mux.HandleFunc("GET /api/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, 404, "not_found", "no such endpoint "+r.URL.Path)
	})
	if s.Internal != nil && s.Internal.Token != "" {
		mux.HandleFunc("POST /_rangka/tick", s.internalOnly(s.tick))
	}
	// static web (app, console, design system)
	if s.WebDir != "" {
		mux.Handle("GET /", s.static())
	}
	s.loadCORSOrigins()
	return s.logRequests(s.Profiler.Middleware(s.cors(s.shape(mux))))
}

func (s *Server) static() http.Handler {
	fsrv := http.FileServer(http.Dir(s.WebDir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// the end-user app moved from /prototype/ to /app/; old links keep working
		if r.URL.Path == "/prototype" || strings.HasPrefix(r.URL.Path, "/prototype/") {
			http.Redirect(w, r, "/app/", http.StatusMovedPermanently)
			return
		}
		if r.URL.Path == "/" {
			if _, err := os.Stat(filepath.Join(s.WebDir, "app", "index.html")); err == nil {
				http.Redirect(w, r, "/app/", http.StatusFound)
				return
			}
			if _, err := os.Stat(filepath.Join(s.WebDir, "index.html")); err != nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Write([]byte(indexPage(s.WebDir)))
				return
			}
		}
		if r.URL.Path == "/app/rkqjs.wasm" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			serveScriptWasm(w, r) // contract 0108, #365: the engine's own build, not a copy in web/app
			return
		}
		staticHeaders(w.Header(), r.URL.Path)
		if r.URL.Path == "/app/formscripts-worker.js" {
			w.Header().Set("Content-Security-Policy", FormScriptWorkerCSP)
		}
		if full := s.brandFile(r.URL.Path); full != "" {
			http.ServeFile(w, r, full)
			return
		}
		if appPage(r.URL.Path) {
			w.Header().Set("Content-Security-Policy", s.appCSP())
		}
		fsrv.ServeHTTP(w, r)
	})
}

// staticHeaders sets what the installable web app needs from the file server. The service worker and the pages it
// serves must be revalidated on every load, or a kernel upgrade keeps running yesterday's worker (browsers cap the
// worker's HTTP cache at 24 hours, but "no-cache" makes it immediate); the manifest needs its own media type, which
// Go's mime table does not know.
func staticHeaders(h http.Header, p string) {
	switch {
	case strings.HasSuffix(p, "/sw.js"):
		h.Set("Cache-Control", "no-cache")
		h.Set("Content-Type", "text/javascript; charset=utf-8")
	case strings.HasSuffix(p, ".webmanifest"):
		h.Set("Cache-Control", "no-cache")
		h.Set("Content-Type", "application/manifest+json")
	case strings.HasSuffix(p, "/") || strings.HasSuffix(p, ".html"):
		h.Set("Cache-Control", "no-cache")
	}
}

// brandFile is the file in BrandDir that replaces path, or "": the installable app's manifest and icons
// (/app/manifest.webmanifest, /app/icons/*) can come from the deployment, so a hosting provider installs the app on
// phones under its own name and icon while the bundled files stay Rangka's. Only those paths, only plain files.
func (s *Server) brandFile(p string) string {
	if s.BrandDir == "" || strings.Contains(p, "\\") {
		return ""
	}
	rel, ok := strings.CutPrefix(p, "/app/")
	if !ok || path.Clean("/"+rel) != "/"+rel {
		return ""
	}
	if rel != "manifest.webmanifest" && (!strings.HasPrefix(rel, "icons/") || strings.Count(rel, "/") != 1 || strings.HasPrefix(rel, "icons/.") || rel == "icons/") {
		return "" // dotfiles in icons/ are never served (an editor's or the OS's leftovers)
	}
	full := filepath.Join(s.BrandDir, filepath.FromSlash(rel))
	if fi, err := os.Stat(full); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	return full
}

// appPage is a page of the end-user app (/app/ and its .html files), which carries the app's CSP.
func appPage(p string) bool {
	return (p == "/app" || strings.HasPrefix(p, "/app/")) && (strings.HasSuffix(p, "/") || strings.HasSuffix(p, ".html"))
}

// appCSP is the web app's Content-Security-Policy (contract 0072 §6): images only from the kernel itself, data:,
// blob: and the tile source of system.rk maps, so no other host learns where a person looks.
func (s *Server) appCSP() string {
	var raw any
	if s.Engine != nil {
		raw = s.Engine.Reg().SystemConfig("maps")
	}
	return maps.FromSystem(raw).ImgSrc()
}

func indexPage(dir string) string {
	var links []string
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if e.IsDir() {
			links = append(links, `<li><a href="/`+e.Name()+`/">`+e.Name()+`</a></li>`)
		}
	}
	return `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Rangka OS</title>
<style>body{font:15px/1.5 system-ui,sans-serif;max-width:640px;margin:48px auto;padding:0 16px;color:#172b4d}code{background:#f1f2f4;padding:0 4px;border-radius:3px}</style></head>
<body><h1>Rangka OS kernel</h1><p>Web apps served from <code>rangka-os/web</code>:</p><ul>` + strings.Join(links, "") + `</ul>
<p>API: <a href="/api/v1/meta">/api/v1/meta</a>, <a href="/api/v1/system/status">/api/v1/system/status</a>, <a href="/.well-known/openid-configuration">OIDC discovery</a>, MCP at <code>POST /mcp</code>.</p></body></html>`
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(c int) { w.status = c; w.ResponseWriter.WriteHeader(c) }
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Server) logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: 200}
		h.ServeHTTP(sw, r)
		if s.Log != nil && (strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/mcp" || strings.HasPrefix(r.URL.Path, "/auth/") || strings.HasPrefix(r.URL.Path, "/oauth/") || strings.HasPrefix(r.URL.Path, "/scim/")) {
			target := r.URL.RequestURI()
			if strings.HasPrefix(r.URL.Path, "/auth/upstream/") || r.URL.Path == connectors.ConsentCallbackPath || strings.HasPrefix(r.URL.Path, "/scim/") {
				target = r.URL.EscapedPath() // the callback's query carries the provider's code and our state; a SCIM filter names a person
			}
			s.Log("%s %s %d %s", r.Method, target, sw.status, time.Since(start).Round(time.Millisecond))
		}
	})
}
