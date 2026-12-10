package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/webhooks"
)

// Outbound webhooks (contract 0092 §9): owner only. Subscriptions an owner creates (wh_<hex>) and the ones system.rk
// declares (site.<name>), their secrets (shown once), test deliveries, the delivery log and redelivery.

const msgWebhookOwnerOnly = "Webhook keluar hanya bisa diatur oleh pemilik usaha."

const msgDeclarationChanged = "Deklarasi webhook ini di system.rk berubah sejak diaktifkan. Periksa pengaturannya, lalu konfirmasi ulang sebelum webhook mengirim lagi."

// webhookActive is §9's active: enabled, a secret, and a declared one still declared as its org activated it.
func webhookActive(row webhookRow) bool {
	return row.Enabled && row.HasSecret && (row.Source != "site" || (row.Declared && !row.Changed))
}

// webhookJobLive reports whether a delivery still has a job that will run it.
func (s *Server) webhookJobLive(ctx context.Context, org, id string) (bool, error) {
	res, err := s.DB.Query(ctx, `select 1 from rk_jobs where kind = $1 and org_id = $2 and args->>'delivery' = $3
		and state in ('available', 'running', 'retryable') limit 1`, engine.WebhookJob, org, id)
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}

// expectDeclaration reads expect_declaration, the declaration_hash the owner's view of a declared subscription
// showed, and returns the current hash when they are the same. Activation and confirmation bind to what the owner
// reviewed, never to a declaration a change set swapped in meanwhile (re-review 18.9): missing → 400
// expect_declaration_required, different → 409 declaration_changed with the current hash, so the Console reloads.
func (s *Server) expectDeclaration(w http.ResponseWriter, r *http.Request, row webhookRow) (string, bool) {
	body, ok := readObject(w, r)
	if !ok {
		return "", false
	}
	want, _ := body["expect_declaration"].(string)
	if want == "" {
		writeError(w, 400, "expect_declaration_required", `send {"expect_declaration": "<declaration_hash from GET /webhooks/`+row.ID+`>"}`)
		return "", false
	}
	h := engine.DeclarationHash(engine.SiteWebhook(s.Engine.Reg(), row.Name))
	if want != h {
		writeJSON(w, 409, map[string]any{"error": map[string]any{"code": "declaration_changed",
			"message": "Deklarasi webhook ini di system.rk berubah sejak halaman ini dimuat. Muat ulang, periksa pengaturannya, lalu coba lagi."},
			"declaration_hash": h})
		return "", false
	}
	return h, true
}

// confirmWebhook re-binds a declared subscription to the declaration system.rk holds now (§1): after a change set
// changed it, the subscription sends nothing in this org until its owner confirms here.
func (s *Server) confirmWebhook(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.webhookGuard(w, c, true) {
		return
	}
	ctx, org := r.Context(), c.actor.Org
	row, err := s.loadWebhook(ctx, org, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if row == nil || row.Source != "site" || !row.Declared || !row.HasRow || !row.HasSecret {
		writeError(w, 404, "not_found", "no activated declared webhook "+r.PathValue("id"))
		return
	}
	h, ok := s.expectDeclaration(w, r, *row)
	if !ok {
		return
	}
	if _, err := s.DB.Exec(ctx, "update rk_webhooks set decl_hash = $3, decl_notified = '', updated_at = $4 where org_id = $1 and id = $2",
		org, row.ID, h, s.Engine.Now()); err != nil {
		fail(w, err)
		return
	}
	if err := store.Audit(ctx, s.DB, org, c.actor.ID, "webhook.confirmed", "webhook/"+row.ID, "deklarasi webhook "+row.Label+" dikonfirmasi ulang",
		map[string]any{"host": webhooks.Host(row.URL), "events": row.Events, "role": row.Role}); err != nil {
		fail(w, err)
		return
	}
	saved, err := s.loadWebhook(ctx, org, row.ID)
	if err != nil || saved == nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, s.webhookOut(ctx, org, *saved))
}

// webhookGuard (§9): the org's owner. Zafdoz, OIDC helpers and PIN sessions on a paired device never reach these
// routes. Reads take an owner's session or API token; writes (create, change, delete, secret, confirm, test,
// redeliver) take an owner's browser session or an API token with webhooks:write, because a webhook keeps sending
// after the token that made it is revoked.
func (s *Server) webhookGuard(w http.ResponseWriter, c *caller, write bool) bool {
	switch c.p.Via {
	case "ai", "oidc":
		writeError(w, 403, "ai_forbidden", "Zafdoz dan helper tidak bisa membaca atau mengatur webhook keluar; minta pemilik usaha.")
		return false
	case "pin":
		writeError(w, 403, "forbidden", "Webhook keluar tidak bisa diatur dari sesi PIN perangkat; masuk dengan akun pemilik.")
		return false
	}
	if c.actor.Org == "" || !engine.HasRole(c.actor, "owner") {
		writeError(w, 403, "forbidden", msgWebhookOwnerOnly)
		return false
	}
	if write && !c.p.Human() && !(c.p.Via == "token" && c.p.HasScope(auth.ScopeWebhooksWrite)) {
		writeError(w, 403, "forbidden", "Mengubah webhook keluar butuh sesi pemilik di browser, atau token dengan cakupan webhooks:write.")
		return false
	}
	return true
}

// webhookRow is one rk_webhooks row (or a declaration without one).
type webhookRow struct {
	ID, Source, Name, Label, URL, Filter, Role, DisabledReason, CreatedBy string
	Events                                                                []string
	Rate, Failures, SecretVersion                                         int
	Enabled, HasRow, HasSecret, Declared                                  bool
	// DeclHash is the declaration the org's owner activated; Changed: the current one differs (§1)
	DeclHash                       string
	Changed                        bool
	SecretAt, PrevUntil, CreatedAt *time.Time
}

const webhookCols = `id, source, name, label, url, events, filter, role, rate_per_minute, enabled, disabled_reason,
	consecutive_failures, secret_ct is not null, secret_version, secret_at, prev_until, created_by, created_at, decl_hash`

func scanWebhook(r []any) webhookRow {
	t := func(v any) *time.Time {
		if x, ok := v.(time.Time); ok {
			return &x
		}
		return nil
	}
	return webhookRow{ID: str(r[0]), Source: str(r[1]), Name: str(r[2]), Label: str(r[3]), URL: str(r[4]), Events: meta.StrList(r[5]),
		Filter: str(r[6]), Role: str(r[7]), Rate: int(toInt64(r[8])), Enabled: r[9] == true, DisabledReason: str(r[10]),
		Failures: int(toInt64(r[11])), HasSecret: r[12] == true, SecretVersion: int(toInt64(r[13])), SecretAt: t(r[14]),
		PrevUntil: t(r[15]), CreatedBy: str(r[16]), CreatedAt: t(r[17]), DeclHash: str(r[18]), HasRow: true}
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int32:
		return int64(n)
	case int:
		return int64(n)
	case float64:
		return int64(n)
	}
	return 0
}

// withDeclaration fills a declared subscription's settings from system.rk.
func (s *Server) withDeclaration(row webhookRow) webhookRow {
	if row.Source != "site" {
		return row
	}
	d := engine.SiteWebhook(s.Engine.Reg(), row.Name)
	if d == nil {
		row.Declared = false
		return row
	}
	row.Declared = true
	row.Changed = row.HasSecret && row.DeclHash != engine.DeclarationHash(d)
	row.Label, row.URL, row.Filter, row.Role = meta.Str(d, "label"), meta.Str(d, "url"), meta.Str(d, "filter"), meta.Str(d, "role")
	row.Events = meta.StrList(d["events"])
	row.Rate = webhooks.DefaultRate
	if n := toInt64(d["rate_per_minute"]); n > 0 {
		row.Rate = int(n)
	}
	if row.Label == "" {
		row.Label = row.Name
	}
	return row
}

func (s *Server) loadWebhooks(ctx context.Context, org string) ([]webhookRow, error) {
	res, err := s.DB.Query(ctx, "select "+webhookCols+" from rk_webhooks where org_id = $1 order by created_at, id", org)
	if err != nil {
		return nil, err
	}
	out := []webhookRow{}
	have := map[string]bool{}
	for _, r := range res.Rows {
		row := s.withDeclaration(scanWebhook(r))
		have[row.ID] = true
		out = append(out, row)
	}
	for _, x := range meta.AsList(s.Engine.Reg().SystemConfig("webhooks")) {
		d := meta.AsMap(x)
		name := meta.Str(d, "name")
		if name == "" || have["site."+name] {
			continue
		}
		out = append(out, s.withDeclaration(webhookRow{ID: "site." + name, Source: "site", Name: name, Enabled: true}))
	}
	return out, nil
}

func (s *Server) loadWebhook(ctx context.Context, org, id string) (*webhookRow, error) {
	res, err := s.DB.Query(ctx, "select "+webhookCols+" from rk_webhooks where org_id = $1 and id = $2", org, id)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) > 0 {
		row := s.withDeclaration(scanWebhook(res.Rows[0]))
		return &row, nil
	}
	if name, ok := strings.CutPrefix(id, "site."); ok && engine.SiteWebhook(s.Engine.Reg(), name) != nil {
		row := s.withDeclaration(webhookRow{ID: id, Source: "site", Name: name, Enabled: true})
		return &row, nil
	}
	return nil, nil
}

func (s *Server) webhookOut(ctx context.Context, org string, row webhookRow) map[string]any {
	ts := func(t *time.Time) any {
		if t == nil {
			return nil
		}
		return t.UTC().Format(time.RFC3339)
	}
	var prev *time.Time
	if row.PrevUntil != nil && row.PrevUntil.After(s.Engine.Now()) {
		prev = row.PrevUntil
	}
	events := row.Events
	if events == nil {
		events = []string{}
	}
	out := map[string]any{"id": row.ID, "source": row.Source, "name": row.Name, "label": row.Label, "url": webhooks.MaskURL(row.URL),
		"events": events, "filter": row.Filter, "role": row.Role, "rate_per_minute": row.Rate, "enabled": row.Enabled,
		"active": webhookActive(row), "disabled_reason": row.DisabledReason,
		"consecutive_failures": row.Failures, "secret": map[string]any{"set": row.HasSecret, "created_at": ts(row.SecretAt), "previous_valid_until": ts(prev)},
		"last_delivery": nil, "created_by": row.CreatedBy, "created_at": ts(row.CreatedAt)}
	if row.Source == "site" {
		out["declared"], out["declaration_changed"] = row.Declared, row.Changed
		out["declaration_hash"] = engine.DeclarationHash(engine.SiteWebhook(s.Engine.Reg(), row.Name))
	}
	if row.HasRow {
		res, err := s.DB.Query(ctx, `select id, status, created_at from rk_webhook_deliveries where org_id = $1 and webhook_id = $2
			order by created_at desc, id desc limit 1`, org, row.ID)
		if err == nil && len(res.Rows) > 0 {
			r := res.Rows[0]
			at, _ := r[2].(time.Time)
			out["last_delivery"] = map[string]any{"id": r[0], "status": r[1], "at": at.UTC().Format(time.RFC3339)}
		}
	}
	return out
}

// webhookCatalogue is what can be subscribed (§9): installed models with their ops, and the custom events of
// installed flows.
func webhookCatalogue(reg *meta.Registry) map[string]any {
	var names []string
	for n := range reg.Models {
		if m := reg.Model(n); m != nil && !m.IsChild {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	models := []any{}
	for _, n := range names {
		m := reg.Model(n)
		ops := []string{"created", "updated", "deleted"}
		if m.IsSubmittable {
			ops = []string{"created", "updated", "submitted", "cancelled", "deleted"}
		}
		if m.AllowRename() { // contract 0124 §3, §5
			ops = append(ops, "renamed")
			if !m.IsSubmittable {
				ops = append(ops, "merged")
			}
		}
		label := m.Label.Text()
		if label == "" {
			label = n
		}
		models = append(models, map[string]any{"name": n, "label": label, "ops": ops})
	}
	custom := map[string][]string{}
	for fn, f := range reg.Flows {
		if !reg.IsInstalled(f.App) {
			continue
		}
		var walk func(steps []any)
		walk = func(steps []any) {
			for _, x := range steps {
				st := meta.AsMap(x)
				if e := meta.Str(st, "emit"); e != "" {
					custom[e] = append(custom[e], fn)
				}
				for _, k := range []string{"then", "else", "do", "on_fail"} {
					walk(meta.AsList(st[k]))
				}
			}
		}
		steps := make([]any, len(f.Steps))
		for i, st := range f.Steps {
			steps[i] = st
		}
		walk(steps)
	}
	cnames := make([]string, 0, len(custom))
	for n := range custom {
		cnames = append(cnames, n)
	}
	sort.Strings(cnames)
	cout := []any{}
	for _, n := range cnames {
		fl := custom[n]
		sort.Strings(fl)
		cout = append(cout, map[string]any{"name": n, "event": webhooks.CustomPrefix + n, "flows": fl})
	}
	return map[string]any{"models": models, "custom": cout}
}

func (s *Server) webhookRoles() []string {
	roles := map[string]bool{"owner": true}
	for _, a := range s.Engine.Reg().Apps {
		for _, r := range a.Roles {
			roles[r] = true
		}
	}
	out := make([]string, 0, len(roles))
	for r := range roles {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

func (s *Server) listWebhooks(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.webhookGuard(w, c, false) {
		return
	}
	rows, err := s.loadWebhooks(r.Context(), c.actor.Org)
	if err != nil {
		fail(w, err)
		return
	}
	data := []any{}
	for _, row := range rows {
		data = append(data, s.webhookOut(r.Context(), c.actor.Org, row))
	}
	writeJSON(w, 200, map[string]any{"data": data, "catalogue": webhookCatalogue(s.Engine.Reg()), "roles": s.webhookRoles(),
		"secrets_ready": s.Secrets != nil && s.Secrets.KEK != nil})
}

func (s *Server) getWebhook(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.webhookGuard(w, c, false) {
		return
	}
	row, err := s.loadWebhook(r.Context(), c.actor.Org, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if row == nil {
		writeError(w, 404, "not_found", "no webhook "+r.PathValue("id"))
		return
	}
	writeJSON(w, 200, s.webhookOut(r.Context(), c.actor.Org, *row))
}

type fieldErr struct {
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// webhookInput validates the settings of §1 present in body into row; create requires url, events and role.
func (s *Server) webhookInput(body map[string]any, row *webhookRow, create bool) []fieldErr {
	var errs []fieldErr
	add := func(f, code, msg string) { errs = append(errs, fieldErr{f, code, msg}) }
	reg := s.Engine.Reg()
	if v, ok := body["label"]; ok {
		l, isStr := v.(string)
		switch {
		case !isStr:
			add("label", "bad_value", "label harus teks")
		case utf8.RuneCountInString(strings.TrimSpace(l)) > webhooks.MaxLabel:
			add("label", "bad_value", "label paling panjang 80 karakter")
		default:
			row.Label = strings.TrimSpace(l)
		}
	}
	if v, ok := body["url"]; ok || create {
		u, isStr := v.(string)
		u = strings.TrimSpace(u)
		switch {
		case !isStr || u == "":
			add("url", "webhook_url_invalid", "alamat penerima wajib diisi (https://…)")
		case len(u) > webhooks.MaxURL:
			add("url", "webhook_url_invalid", "alamat penerima paling panjang 2.048 karakter")
		default:
			if why := meta.WebhookURLProblem(u); why != "" {
				add("url", "webhook_url_invalid", "webhook url "+why+" (contract 0092 §1)")
			} else {
				row.URL = u
			}
		}
	}
	if v, ok := body["events"]; ok || create {
		list, isList := v.([]any)
		switch {
		case !isList || len(list) == 0:
			add("events", "webhook_event_unknown", "pilih paling sedikit satu kejadian")
		case len(list) > webhooks.MaxEvents:
			add("events", "webhook_event_unknown", "paling banyak 50 kejadian per webhook")
		default:
			var names []string
			for n := range reg.Models {
				if reg.Model(n) != nil {
					names = append(names, n)
				}
			}
			sort.Strings(names)
			isModel := func(m string) bool { return reg.Model(m) != nil }
			seen := map[string]bool{}
			var evs []string
			for i, x := range list {
				e, _ := x.(string)
				if why := meta.WebhookEventProblem(e, isModel, names); e == "" || why != "" {
					if why == "" {
						why = "event must be text"
					}
					add(fmt.Sprintf("events/%d", i), "webhook_event_unknown", why)
					continue
				}
				if !seen[e] {
					seen[e] = true
					evs = append(evs, e)
				}
			}
			row.Events = evs
		}
	}
	if v, ok := body["filter"]; ok {
		f, isStr := v.(string)
		if v != nil && !isStr {
			add("filter", "webhook_filter_invalid", "filter harus teks")
		} else if f = strings.TrimSpace(f); f != "" {
			if why := webhooks.FilterProblem(f); why != "" {
				add("filter", "webhook_filter_invalid", why)
			} else {
				row.Filter = f
			}
		} else {
			row.Filter = ""
		}
	}
	if v, ok := body["role"]; ok || create {
		role, _ := v.(string)
		known := false
		for _, r := range s.webhookRoles() {
			known = known || r == role
		}
		if !known {
			add("role", "webhook_role_unknown", fmt.Sprintf(`role "%s" is not a role of any module or app`, role))
		} else {
			row.Role = role
		}
	}
	if v, ok := body["rate_per_minute"]; ok && v != nil {
		n, isNum := v.(float64)
		if !isNum || n != float64(int(n)) || n < 1 || n > webhooks.MaxRate {
			add("rate_per_minute", "bad_value", "rate_per_minute antara 1 dan 600")
		} else {
			row.Rate = int(n)
		}
	}
	if v, ok := body["enabled"]; ok {
		if b, isBool := v.(bool); !isBool {
			add("enabled", "bad_value", "enabled harus true atau false")
		} else {
			row.Enabled = b
		}
	}
	return errs
}

func webhookAAD(org, id string, version int) string {
	return "rk_webhooks|" + org + "|" + id + "|" + strconv.Itoa(version)
}

// secretsReady answers 409 secrets_key_missing when the kernel cannot seal a secret (§3).
func (s *Server) secretsReady(w http.ResponseWriter) bool {
	if s.Secrets == nil || s.Secrets.KEK == nil {
		writeError(w, 409, "secrets_key_missing", "Kernel ini belum punya kunci induk (RANGKA_MASTER_KEY), jadi rahasia webhook tidak bisa disimpan. Jalankan rangka keygen dan pasang kuncinya.")
		return false
	}
	return true
}

// newWebhookSecret makes and seals a secret as version, moving the current one to prev_* when keepPrev (§3).
func (s *Server) newWebhookSecret(ctx context.Context, q pg.Querier, org, id string, version int, keepPrev bool) (string, *time.Time, error) {
	secret, err := webhooks.NewSecret()
	if err != nil {
		return "", nil, err
	}
	ct, nonce, dek, err := s.Secrets.Seal(ctx, q, org, []byte(secret), webhookAAD(org, id, version))
	if err != nil {
		return "", nil, err
	}
	now := s.Engine.Now()
	var until *time.Time
	if keepPrev {
		u := now.Add(webhooks.PreviousGrace)
		until = &u
		_, err = q.Exec(ctx, `update rk_webhooks set prev_ct = secret_ct, prev_nonce = secret_nonce, prev_dek = secret_dek,
			prev_version = secret_version, prev_until = $3 where org_id = $1 and id = $2 and secret_ct is not null`, org, id, u)
		if err != nil {
			return "", nil, err
		}
	}
	_, err = q.Exec(ctx, `update rk_webhooks set secret_ct = $3, secret_nonce = $4, secret_dek = $5, secret_version = $6, secret_at = $7,
		updated_at = $7 where org_id = $1 and id = $2`, org, id, ct, nonce, dek, version, now)
	return secret, until, err
}

func (s *Server) createWebhook(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.webhookGuard(w, c, true) || !s.secretsReady(w) {
		return
	}
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	row := webhookRow{Source: "api", Rate: webhooks.DefaultRate, Enabled: true}
	if errs := s.webhookInput(body, &row, true); len(errs) > 0 {
		writeJSON(w, 422, map[string]any{"errors": errs})
		return
	}
	if _, has := body["enabled"]; has && !row.Enabled {
		row.DisabledReason = "owner"
	}
	if row.Label == "" {
		row.Label = webhooks.Host(row.URL)
	}
	ctx, org := r.Context(), c.actor.Org
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 92))", "rk_webhooks|"+org); err != nil {
		fail(w, err)
		return
	}
	res, err := tx.Query(ctx, "select count(*) from rk_webhooks where org_id = $1 and source = 'api'", org)
	if err != nil {
		fail(w, err)
		return
	}
	if toInt64(res.Rows[0][0]) >= webhooks.MaxPerOrg {
		writeError(w, 409, "webhook_limit", "Paling banyak 100 webhook keluar per usaha.")
		return
	}
	row.ID = webhooks.NewID("wh_", 6)
	if _, err := tx.Exec(ctx, `insert into rk_webhooks (id, org_id, source, label, url, events, filter, role, rate_per_minute, enabled,
		disabled_reason, created_by, created_at, updated_at) values ($1, $2, 'api', $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $12)`,
		row.ID, org, row.Label, row.URL, pg.JSON{V: row.Events}, row.Filter, row.Role, row.Rate, row.Enabled, row.DisabledReason, c.actor.ID, s.Engine.Now()); err != nil {
		fail(w, err)
		return
	}
	secret, _, err := s.newWebhookSecret(ctx, tx, org, row.ID, 1, false)
	if err != nil {
		webhookSecretFail(w, err)
		return
	}
	if err := store.Audit(ctx, tx, org, c.actor.ID, "webhook.created", "webhook/"+row.ID, "webhook "+row.Label+" → "+webhooks.Host(row.URL),
		map[string]any{"events": row.Events, "role": row.Role, "host": webhooks.Host(row.URL)}); err != nil {
		fail(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		fail(w, err)
		return
	}
	saved, err := s.loadWebhook(ctx, org, row.ID)
	if err != nil || saved == nil {
		fail(w, err)
		return
	}
	out := s.webhookOut(ctx, org, *saved)
	out["secret_value"] = secret
	writeJSON(w, 201, out)
}

func webhookSecretFail(w http.ResponseWriter, err error) {
	if errors.Is(err, secrets.ErrKeyMissing) {
		writeError(w, 409, "secrets_key_missing", "Kernel ini belum punya kunci induk (RANGKA_MASTER_KEY).")
		return
	}
	fail(w, err)
}

// ensureWebhookRow gives a declared subscription its row (on activation or an enabled change).
func (s *Server) ensureWebhookRow(ctx context.Context, q pg.Querier, org string, row *webhookRow, by string) error {
	if row.HasRow {
		return nil
	}
	_, err := q.Exec(ctx, `insert into rk_webhooks (id, org_id, source, name, enabled, created_by, created_at, updated_at)
		values ($1, $2, 'site', $3, true, $4, $5, $5) on conflict (org_id, id) do nothing`, row.ID, org, row.Name, by, s.Engine.Now())
	row.HasRow = err == nil
	return err
}

func (s *Server) patchWebhook(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.webhookGuard(w, c, true) {
		return
	}
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	ctx, org := r.Context(), c.actor.Org
	row, err := s.loadWebhook(ctx, org, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if row == nil {
		writeError(w, 404, "not_found", "no webhook "+r.PathValue("id"))
		return
	}
	if row.Source == "site" {
		for k := range body {
			if k != "enabled" {
				writeError(w, 409, "webhook_declared", "Webhook ini dideklarasikan di system.rk: ubah lewat change set. Di sini hanya bisa dinyalakan, dimatikan, atau dibuatkan rahasia.")
				return
			}
		}
	}
	wasEnabled := row.Enabled
	if errs := s.webhookInput(body, row, false); len(errs) > 0 {
		writeJSON(w, 422, map[string]any{"errors": errs})
		return
	}
	reason, failures := row.DisabledReason, row.Failures
	switch {
	case row.Enabled && !wasEnabled:
		reason, failures = "", 0 // turned back on: the count starts again (§8)
	case !row.Enabled && wasEnabled:
		reason = "owner"
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := s.ensureWebhookRow(ctx, tx, org, row, c.actor.ID); err != nil {
		fail(w, err)
		return
	}
	if row.Source == "site" {
		_, err = tx.Exec(ctx, `update rk_webhooks set enabled = $3, disabled_reason = $4, consecutive_failures = $5, updated_at = $6
			where org_id = $1 and id = $2`, org, row.ID, row.Enabled, reason, failures, s.Engine.Now())
	} else {
		_, err = tx.Exec(ctx, `update rk_webhooks set label = $3, url = $4, events = $5, filter = $6, role = $7, rate_per_minute = $8,
			enabled = $9, disabled_reason = $10, consecutive_failures = $11, updated_at = $12 where org_id = $1 and id = $2`,
			org, row.ID, row.Label, row.URL, pg.JSON{V: row.Events}, row.Filter, row.Role, row.Rate, row.Enabled, reason, failures, s.Engine.Now())
	}
	if err != nil {
		fail(w, err)
		return
	}
	kind := "webhook.updated"
	switch {
	case row.Enabled && !wasEnabled:
		kind = "webhook.enabled"
	case !row.Enabled && wasEnabled:
		kind = "webhook.disabled"
	}
	keys := make([]string, 0, len(body))
	for k := range body {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if err := store.Audit(ctx, tx, org, c.actor.ID, kind, "webhook/"+row.ID, "webhook "+row.Label+": "+strings.Join(keys, ", "), map[string]any{"changed": keys}); err != nil {
		fail(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		fail(w, err)
		return
	}
	saved, err := s.loadWebhook(ctx, org, row.ID)
	if err != nil || saved == nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, s.webhookOut(ctx, org, *saved))
}

func (s *Server) deleteWebhook(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.webhookGuard(w, c, true) {
		return
	}
	ctx, org := r.Context(), c.actor.Org
	row, err := s.loadWebhook(ctx, org, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if row == nil {
		writeError(w, 404, "not_found", "no webhook "+r.PathValue("id"))
		return
	}
	if row.Source == "site" {
		writeError(w, 409, "webhook_declared", "Webhook ini dideklarasikan di system.rk: hapus lewat change set, atau matikan di sini.")
		return
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback(ctx)
	for _, q := range []string{"delete from rk_webhook_deliveries where org_id = $1 and webhook_id = $2", "delete from rk_webhook_rate where org_id = $1 and webhook_id = $2",
		"delete from rk_webhooks where org_id = $1 and id = $2"} {
		if _, err := tx.Exec(ctx, q, org, row.ID); err != nil {
			fail(w, err)
			return
		}
	}
	if err := store.Audit(ctx, tx, org, c.actor.ID, "webhook.deleted", "webhook/"+row.ID, "webhook "+row.Label+" dihapus", nil); err != nil {
		fail(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) rotateWebhookSecret(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.webhookGuard(w, c, true) || !s.secretsReady(w) {
		return
	}
	ctx, org := r.Context(), c.actor.Org
	row, err := s.loadWebhook(ctx, org, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if row == nil || (row.Source == "site" && !row.Declared) {
		writeError(w, 404, "not_found", "no webhook "+r.PathValue("id"))
		return
	}
	if row.Changed {
		writeError(w, 409, "webhook_declaration_changed", msgDeclarationChanged)
		return
	}
	activating := row.Source == "site" && !row.HasSecret
	var declHash string
	if activating { // the declaration the owner was looking at is the one this org is bound to (§1)
		var ok bool
		if declHash, ok = s.expectDeclaration(w, r, *row); !ok {
			return
		}
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := s.ensureWebhookRow(ctx, tx, org, row, c.actor.ID); err != nil {
		fail(w, err)
		return
	}
	// one rotation at a time per subscription, so versions do not collide
	res, err := tx.Query(ctx, "select secret_version, secret_ct is not null from rk_webhooks where org_id = $1 and id = $2 for update", org, row.ID)
	if err != nil || len(res.Rows) == 0 {
		fail(w, err)
		return
	}
	version, had := int(toInt64(res.Rows[0][0]))+1, res.Rows[0][1] == true
	secret, until, err := s.newWebhookSecret(ctx, tx, org, row.ID, version, had)
	if err != nil {
		webhookSecretFail(w, err)
		return
	}
	if activating && !had { // activation binds the org to the declaration it saw (§1)
		if _, err := tx.Exec(ctx, "update rk_webhooks set decl_hash = $3, decl_notified = '' where org_id = $1 and id = $2",
			org, row.ID, declHash); err != nil {
			fail(w, err)
			return
		}
	}
	kind, what := "webhook.secret_rotated", "rahasia webhook "+row.Label+" diganti"
	if !had {
		what = "rahasia webhook " + row.Label + " dibuat"
	}
	if err := store.Audit(ctx, tx, org, c.actor.ID, kind, "webhook/"+row.ID, what, map[string]any{"version": version}); err != nil {
		fail(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		fail(w, err)
		return
	}
	var prev any
	if until != nil {
		prev = until.UTC().Format(time.RFC3339)
	}
	writeJSON(w, 200, map[string]any{"id": row.ID, "secret_value": secret, "previous_valid_until": prev})
}

func (s *Server) testWebhook(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.webhookGuard(w, c, true) {
		return
	}
	ctx, org := r.Context(), c.actor.Org
	row, err := s.loadWebhook(ctx, org, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if row == nil {
		writeError(w, 404, "not_found", "no webhook "+r.PathValue("id"))
		return
	}
	if !row.HasSecret {
		writeError(w, 409, "webhook_no_secret", "Buat rahasia webhook ini dulu, baru kirim uji.")
		return
	}
	if row.Changed {
		writeError(w, 409, "webhook_declaration_changed", msgDeclarationChanged)
		return
	}
	at := s.Engine.Now().UTC()
	id := webhooks.NewID("msg_", 12)
	body, err := engine.WebhookBody(id, webhooks.TestEvent, at, org, row.ID, map[string]any{"test": true}, "")
	if err == nil {
		err = engine.EnqueueWebhookDelivery(ctx, s.DB, s.Queue, org, row.ID, id, webhooks.TestEvent, "", "", body, at, true, "", row.DeclHash)
	}
	if err != nil {
		fail(w, err)
		return
	}
	d, err := s.webhookDelivery(ctx, org, row.ID, id, false)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 202, map[string]any{"delivery": d})
}

const deliveryCols = `id, type, model, record, status, attempts, last_code, last_error, test, event_at, created_at, next_at, finished_at`

func deliveryOut(r []any) map[string]any {
	ts := func(v any) any {
		if t, ok := v.(time.Time); ok {
			return t.UTC().Format(time.RFC3339)
		}
		return nil
	}
	return map[string]any{"id": r[0], "type": r[1], "model": r[2], "record": r[3], "status": r[4], "attempts": r[5], "last_code": r[6],
		"last_error": r[7], "test": r[8], "event_at": ts(r[9]), "created_at": ts(r[10]), "next_at": ts(r[11]), "finished_at": ts(r[12])}
}

// webhookDelivery is one delivery of webhook id (nil when there is none); full adds its body, attempts and answer.
func (s *Server) webhookDelivery(ctx context.Context, org, webhook, id string, full bool) (map[string]any, error) {
	res, err := s.DB.Query(ctx, "select "+deliveryCols+", body, attempt_log, last_response from rk_webhook_deliveries where org_id = $1 and webhook_id = $2 and id = $3", org, webhook, id)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	r := res.Rows[0]
	out := deliveryOut(r)
	if full {
		var body any
		if json.Unmarshal([]byte(str(r[13])), &body) != nil {
			body = str(r[13])
		}
		out["body"], out["attempt_log"], out["last_response"] = body, r[14], r[15]
	}
	return out, nil
}

func (s *Server) listWebhookDeliveries(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.webhookGuard(w, c, false) {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	res, err := s.DB.Query(r.Context(), "select "+deliveryCols+` from rk_webhook_deliveries where org_id = $1 and webhook_id = $2
		and ($3 = '' or status = $3) order by created_at desc, id desc limit $4`, c.actor.Org, r.PathValue("id"), r.URL.Query().Get("status"), limit)
	if err != nil {
		fail(w, err)
		return
	}
	data := []any{}
	for _, row := range res.Rows {
		data = append(data, deliveryOut(row))
	}
	writeJSON(w, 200, map[string]any{"data": data})
}

func (s *Server) getWebhookDelivery(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.webhookGuard(w, c, false) {
		return
	}
	d, err := s.webhookDelivery(r.Context(), c.actor.Org, r.PathValue("id"), r.PathValue("msg"), true)
	if err != nil {
		fail(w, err)
		return
	}
	if d == nil {
		writeError(w, 404, "not_found", "no delivery "+r.PathValue("msg"))
		return
	}
	writeJSON(w, 200, d)
}

func (s *Server) redeliverWebhook(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.webhookGuard(w, c, true) {
		return
	}
	ctx, org := r.Context(), c.actor.Org
	row, err := s.loadWebhook(ctx, org, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if row == nil {
		writeError(w, 404, "not_found", "no webhook "+r.PathValue("id"))
		return
	}
	res, err := s.DB.Query(ctx, "select type, model, record, body, status, test, event_at, decl_hash from rk_webhook_deliveries where org_id = $1 and webhook_id = $2 and id = $3",
		org, row.ID, r.PathValue("msg"))
	if err != nil {
		fail(w, err)
		return
	}
	if len(res.Rows) == 0 {
		writeError(w, 404, "not_found", "no delivery "+r.PathValue("msg"))
		return
	}
	d := res.Rows[0]
	id := r.PathValue("msg")
	switch str(d[4]) {
	case "pending", "retrying":
		// still running, unless its job is gone (discarded by the queue's cap): then it may go again (§10)
		if live, err := s.webhookJobLive(ctx, org, id); err != nil {
			fail(w, err)
			return
		} else if live {
			writeError(w, 409, "webhook_delivery_pending", "Pengiriman ini masih berjalan.")
			return
		}
	}
	if row.Source == "site" && str(d[7]) != row.DeclHash {
		writeError(w, 409, "webhook_declaration_changed", "Pengiriman ini dibuat dengan deklarasi webhook yang lama, jadi tidak dikirim ulang ke deklarasi yang baru.")
		return
	}
	if !webhookActive(*row) {
		writeError(w, 409, "webhook_inactive", "Nyalakan webhook ini (dan pastikan rahasianya ada) sebelum mengirim ulang.")
		return
	}
	at, _ := d[6].(time.Time)
	if err := engine.EnqueueWebhookDelivery(ctx, s.DB, s.Queue, org, row.ID, id, str(d[0]), str(d[1]), str(d[2]), []byte(str(d[3])), at, d[5] == true,
		webhooks.NewID("r", 4), str(d[7])); err != nil {
		fail(w, err)
		return
	}
	if err := store.Audit(ctx, s.DB, org, c.actor.ID, "webhook.redelivered", "webhook/"+row.ID, "pengiriman "+id+" dikirim ulang", map[string]any{"delivery": id}); err != nil {
		fail(w, err)
		return
	}
	out, err := s.webhookDelivery(ctx, org, row.ID, id, false)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 202, map[string]any{"delivery": out})
}
