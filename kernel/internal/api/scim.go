package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/plan"
	"github.com/rangka-os/rangka-os/kernel/internal/ratelimit"
	"github.com/rangka-os/rangka-os/kernel/internal/sso"
)

// SCIM 2.0 provisioning (contract 0096 §5, RFC 7643/7644): an organisation's directory creates, changes and
// deactivates its non-owner members with a SCIM token. Every write goes through the member API's checked write
// (writeMember, removeMember), so plan limits, owner protection, account isolation and revocation are the same.

const (
	scimUserSchema  = "urn:ietf:params:scim:schemas:core:2.0:User"
	scimGroupSchema = "urn:ietf:params:scim:schemas:core:2.0:Group"
	scimListSchema  = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	scimErrSchema   = "urn:ietf:params:scim:api:messages:2.0:Error"
	scimPatchSchema = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
	scimMaxCount    = 200
	scimMaxBody     = 1 << 20
	scimActor       = "scim"
)

var scimRate = ratelimit.Rate{RPS: 10, Burst: 50}

// scimCaller is the organisation and token of a SCIM request.
type scimCaller struct {
	org   string
	token int64
	st    *sso.Settings
}

func scimJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/scim+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func scimError(w http.ResponseWriter, status int, scimType, detail string) {
	body := map[string]any{"schemas": []string{scimErrSchema}, "status": strconv.Itoa(status), "detail": detail}
	if scimType != "" {
		body["scimType"] = scimType
	}
	scimJSON(w, status, body)
}

// scimAuth admits a live SCIM token of an organisation that still has identity settings (contract 0096 §5.1).
func (s *Server) scimAuth(h func(w http.ResponseWriter, r *http.Request, c *scimCaller)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hdr := r.Header.Get("Authorization")
		tok, ok := strings.CutPrefix(hdr, "Bearer ")
		tok = strings.TrimSpace(tok)
		if !ok || !strings.HasPrefix(tok, SCIMTokenPrefix) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="rangka-scim"`)
			scimError(w, http.StatusUnauthorized, "", "Token SCIM tidak valid.")
			return
		}
		ctx := r.Context()
		res, err := s.DB.Query(ctx, `update rk_scim_tokens t set last_used_at = $2 where token_hash = $1 and (expires_at is null or expires_at > $2)
			and exists (select 1 from rk_org_sso x where x.org_id = t.org_id) returning id, org_id`, auth.HashToken(tok), s.samlNow())
		if err != nil {
			scimError(w, http.StatusInternalServerError, "", "Terjadi kesalahan.")
			return
		}
		if len(res.Rows) == 0 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="rangka-scim"`)
			scimError(w, http.StatusUnauthorized, "", "Token SCIM tidak valid.")
			return
		}
		c := &scimCaller{token: res.Rows[0][0].(int64), org: res.Rows[0][1].(string)}
		if _, err := s.scimLim.Wait(ctx, "scim:"+strconv.FormatInt(c.token, 10), scimRate); err != nil {
			var rf *ratelimit.Refused
			if errors.As(err, &rf) {
				w.Header().Set("Retry-After", strconv.Itoa(rf.RetrySeconds()))
			}
			scimError(w, http.StatusTooManyRequests, "", msgSSORateLimited)
			return
		}
		if c.st, err = sso.Load(ctx, s.DB, c.org); err != nil {
			scimError(w, http.StatusUnauthorized, "", "Token SCIM tidak valid.")
			return
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, scimMaxBody)
		}
		h(w, r, c)
	}
}

func (s *Server) scimRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /scim/v2/ServiceProviderConfig", s.scimAuth(s.scimConfig))
	mux.HandleFunc("GET /scim/v2/ResourceTypes", s.scimAuth(s.scimResourceTypes))
	mux.HandleFunc("GET /scim/v2/Schemas", s.scimAuth(s.scimSchemas))
	mux.HandleFunc("GET /scim/v2/Users", s.scimAuth(s.scimListUsers))
	mux.HandleFunc("POST /scim/v2/Users", s.scimAuth(s.scimCreateUser))
	mux.HandleFunc("GET /scim/v2/Users/{id}", s.scimAuth(s.scimGetUser))
	mux.HandleFunc("PUT /scim/v2/Users/{id}", s.scimAuth(s.scimPutUser))
	mux.HandleFunc("PATCH /scim/v2/Users/{id}", s.scimAuth(s.scimPatchUser))
	mux.HandleFunc("DELETE /scim/v2/Users/{id}", s.scimAuth(s.scimDeleteUser))
	mux.HandleFunc("GET /scim/v2/Groups", s.scimAuth(s.scimListGroups))
	mux.HandleFunc("GET /scim/v2/Groups/{id}", s.scimAuth(s.scimGetGroup))
	mux.HandleFunc("PATCH /scim/v2/Groups/{id}", s.scimAuth(s.scimPatchGroup))
	mux.HandleFunc("PUT /scim/v2/Groups/{id}", s.scimAuth(s.scimPutGroup))
	notImpl := s.scimAuth(func(w http.ResponseWriter, r *http.Request, c *scimCaller) {
		scimError(w, http.StatusNotImplemented, "", "Grup adalah peran dari aplikasi; tidak bisa dibuat atau dihapus lewat SCIM.")
	})
	mux.HandleFunc("POST /scim/v2/Groups", notImpl)
	mux.HandleFunc("DELETE /scim/v2/Groups/{id}", notImpl)
	unknown := s.scimAuth(func(w http.ResponseWriter, r *http.Request, c *scimCaller) {
		scimError(w, http.StatusNotFound, "", "Endpoint SCIM tidak ada.")
	})
	for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		mux.HandleFunc(m+" /scim/v2/", unknown)
	}
}

func (s *Server) scimBase() string { return sso.SCIMURL(s.samlBase()) }

// ---- discovery ----

func (s *Server) scimConfig(w http.ResponseWriter, r *http.Request, c *scimCaller) {
	scimJSON(w, 200, map[string]any{
		"schemas":          []string{"urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"},
		"documentationUri": "https://rangka-os.github.io/rangka-os/",
		"patch":            map[string]any{"supported": true},
		"bulk":             map[string]any{"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
		"filter":           map[string]any{"supported": true, "maxResults": scimMaxCount},
		"changePassword":   map[string]any{"supported": false},
		"sort":             map[string]any{"supported": false},
		"etag":             map[string]any{"supported": false},
		"authenticationSchemes": []any{map[string]any{"type": "oauthbearertoken", "name": "Bearer token",
			"description": "Token SCIM dari Console, satu per usaha.", "primary": true}},
		"meta": map[string]any{"resourceType": "ServiceProviderConfig", "location": s.scimBase() + "/ServiceProviderConfig"},
	})
}

func (s *Server) scimResourceTypes(w http.ResponseWriter, r *http.Request, c *scimCaller) {
	rt := func(name, ep, schema string) map[string]any {
		return map[string]any{"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:ResourceType"}, "id": name, "name": name,
			"endpoint": ep, "schema": schema, "meta": map[string]any{"resourceType": "ResourceType", "location": s.scimBase() + "/ResourceTypes/" + name}}
	}
	scimJSON(w, 200, scimList([]any{rt("User", "/Users", scimUserSchema), rt("Group", "/Groups", scimGroupSchema)}, 1, 2))
}

func (s *Server) scimSchemas(w http.ResponseWriter, r *http.Request, c *scimCaller) {
	attr := func(name, typ string, req bool, extra map[string]any) map[string]any {
		a := map[string]any{"name": name, "type": typ, "multiValued": false, "required": req, "caseExact": false, "mutability": "readWrite", "returned": "default", "uniqueness": "none"}
		for k, v := range extra {
			a[k] = v
		}
		return a
	}
	user := map[string]any{"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:Schema"}, "id": scimUserSchema, "name": "User",
		"attributes": []any{attr("userName", "string", true, map[string]any{"uniqueness": "server"}), attr("externalId", "string", false, nil),
			attr("displayName", "string", false, nil), attr("active", "boolean", false, nil),
			attr("name", "complex", false, map[string]any{"subAttributes": []any{attr("formatted", "string", false, nil), attr("givenName", "string", false, nil), attr("familyName", "string", false, nil)}}),
			attr("emails", "complex", false, map[string]any{"multiValued": true, "subAttributes": []any{attr("value", "string", false, nil), attr("primary", "boolean", false, nil), attr("type", "string", false, nil)}}),
			attr("roles", "complex", false, map[string]any{"multiValued": true, "subAttributes": []any{attr("value", "string", false, nil)}})}}
	group := map[string]any{"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:Schema"}, "id": scimGroupSchema, "name": "Group",
		"attributes": []any{attr("displayName", "string", true, map[string]any{"mutability": "readOnly"}),
			attr("members", "complex", false, map[string]any{"multiValued": true, "subAttributes": []any{attr("value", "string", false, nil)}})}}
	scimJSON(w, 200, scimList([]any{user, group}, 1, 2))
}

func scimList(items []any, start, total int) map[string]any {
	if items == nil {
		items = []any{}
	}
	return map[string]any{"schemas": []string{scimListSchema}, "totalResults": total, "startIndex": start, "itemsPerPage": len(items), "Resources": items}
}

// ---- users ----

// scimUser is one person SCIM sees in an organisation: a non-owner member, or a person it deactivated.
type scimUser struct {
	id                    int64
	email, fullName, role string
	member, active        bool
	userName, externalID  string
	managed               bool // has an rk_scim_users row
	created, modified     time.Time
}

const scimUserCols = `u.id, u.email, u.full_name, coalesce(m.role, x.role, ''), m.user_id is not null, coalesce(x.user_name, u.email),
	coalesce(x.external_id, ''), x.user_id is not null, coalesce(x.created_at, u.created_at), coalesce(x.updated_at, u.created_at)`

const scimUserFrom = ` from rk_users u
	left join rk_members m on m.user_id = u.id and m.org_id = $1
	left join rk_scim_users x on x.user_id = u.id and x.org_id = $1
	where ((m.user_id is not null and m.role <> 'owner') or (m.user_id is null and x.user_id is not null))
	and (x.user_id is not null or not exists (select 1 from rk_members o where o.user_id = u.id and o.org_id <> $1))`

func scanSCIMUser(row []any) *scimUser {
	u := &scimUser{id: row[0].(int64), email: row[1].(string), fullName: row[2].(string), role: row[3].(string), member: row[4].(bool),
		userName: row[5].(string), externalID: row[6].(string), managed: row[7].(bool)}
	u.active = u.member
	u.created, _ = row[8].(time.Time)
	u.modified, _ = row[9].(time.Time)
	return u
}

func (s *Server) scimFindUser(ctx context.Context, q pg.Querier, org string, id int64) (*scimUser, error) {
	res, err := q.Query(ctx, "select "+scimUserCols+scimUserFrom+" and u.id = $2", org, id)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	return scanSCIMUser(res.Rows[0]), nil
}

func (s *Server) roleLabel(role string) string {
	if r := s.Engine.Reg().Roles[role]; r != nil {
		if l := meta.LabelOf(meta.AsMap(r.Data)["label"]).Text(); l != "" {
			return l
		}
	}
	return role
}

func (s *Server) scimUserJSON(u *scimUser) map[string]any {
	loc := s.scimBase() + "/Users/" + strconv.FormatInt(u.id, 10)
	out := map[string]any{
		"schemas": []string{scimUserSchema}, "id": strconv.FormatInt(u.id, 10), "userName": u.userName,
		"displayName": u.fullName, "name": map[string]any{"formatted": u.fullName},
		"emails": []any{map[string]any{"value": u.email, "primary": true, "type": "work"}},
		"active": u.active,
		"meta":   map[string]any{"resourceType": "User", "location": loc, "created": u.created.UTC().Format(time.RFC3339), "lastModified": u.modified.UTC().Format(time.RFC3339)},
	}
	if u.externalID != "" {
		out["externalId"] = u.externalID
	}
	if u.role != "" {
		out["roles"] = []any{map[string]any{"value": u.role, "display": s.roleLabel(u.role), "primary": true}}
		if u.member {
			out["groups"] = []any{map[string]any{"value": u.role, "display": s.roleLabel(u.role), "$ref": s.scimBase() + "/Groups/" + u.role}}
		}
	}
	return out
}

var scimFilterRe = regexp.MustCompile(`(?i)^\s*([a-z.]+)\s+eq\s+("(?:[^"\\]|\\.)*")\s*$`)

// scimFilter reads `attr eq "value"`; ok false for any other filter.
func scimFilter(f string, attrs ...string) (attr, value string, ok bool) {
	m := scimFilterRe.FindStringSubmatch(f)
	if m == nil {
		return "", "", false
	}
	if err := json.Unmarshal([]byte(m[2]), &value); err != nil {
		return "", "", false
	}
	for _, a := range attrs {
		if strings.EqualFold(a, m[1]) {
			return a, value, true
		}
	}
	return "", "", false
}

func scimPage(r *http.Request) (start, count int) {
	start, count = 1, 100
	if v, err := strconv.Atoi(r.URL.Query().Get("startIndex")); err == nil && v > 1 {
		start = v
	}
	if v, err := strconv.Atoi(r.URL.Query().Get("count")); err == nil && v >= 0 {
		count = v
	}
	if count > scimMaxCount {
		count = scimMaxCount
	}
	return start, count
}

func (s *Server) scimListUsers(w http.ResponseWriter, r *http.Request, c *scimCaller) {
	where, args := "", []any{c.org}
	if f := r.URL.Query().Get("filter"); f != "" {
		attr, v, ok := scimFilter(f, "userName", "externalId", "emails.value")
		if !ok {
			scimError(w, http.StatusBadRequest, "invalidFilter", `Filter yang didukung: userName eq "…", externalId eq "…", emails.value eq "…".`)
			return
		}
		args = append(args, v)
		switch attr {
		case "userName":
			where = " and lower(coalesce(x.user_name, u.email)) = lower($2)"
		case "externalId":
			where = " and x.external_id = $2 and x.external_id <> ''"
		default:
			where = " and u.email = lower($2)"
		}
	}
	start, count := scimPage(r)
	res, err := s.DB.Query(r.Context(), "select "+scimUserCols+scimUserFrom+where+" order by u.id", args...)
	if err != nil {
		scimError(w, 500, "", "Terjadi kesalahan.")
		return
	}
	total := len(res.Rows)
	items := []any{}
	for i := start - 1; i < total && len(items) < count; i++ {
		items = append(items, s.scimUserJSON(scanSCIMUser(res.Rows[i])))
	}
	scimJSON(w, 200, scimList(items, start, total))
}

func scimID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func (s *Server) scimGetUser(w http.ResponseWriter, r *http.Request, c *scimCaller) {
	id, ok := scimID(r)
	var u *scimUser
	var err error
	if ok {
		u, err = s.scimFindUser(r.Context(), s.DB, c.org, id)
	}
	if err != nil {
		scimError(w, 500, "", "Terjadi kesalahan.")
		return
	}
	if u == nil {
		scimError(w, 404, "", "Pengguna tidak ditemukan.")
		return
	}
	scimJSON(w, 200, s.scimUserJSON(u))
}

// scimUserIn is a User resource as a directory sends it.
type scimUserIn struct {
	ExternalID  string `json:"externalId"`
	UserName    string `json:"userName"`
	DisplayName string `json:"displayName"`
	Name        *struct {
		Formatted  string `json:"formatted"`
		GivenName  string `json:"givenName"`
		FamilyName string `json:"familyName"`
	} `json:"name"`
	Emails []struct {
		Value   string `json:"value"`
		Primary bool   `json:"primary"`
		Type    string `json:"type"`
	} `json:"emails"`
	Active *bool `json:"active"`
	Roles  []struct {
		Value   string `json:"value"`
		Primary bool   `json:"primary"`
	} `json:"roles"`
}

// fields resolves the e-mail, name and requested role of in (contract 0096 §5.3).
func (in *scimUserIn) fields() (email, name string, roles []string) {
	email = strings.TrimSpace(in.UserName)
	for _, e := range in.Emails {
		if e.Primary && strings.TrimSpace(e.Value) != "" {
			email = e.Value
			break
		}
	}
	if !strings.Contains(email, "@") && len(in.Emails) > 0 {
		email = in.Emails[0].Value
	}
	if in.Name != nil {
		name = strings.TrimSpace(in.Name.Formatted)
		if name == "" {
			name = strings.TrimSpace(in.Name.GivenName + " " + in.Name.FamilyName)
		}
	}
	if name == "" {
		name = strings.TrimSpace(in.DisplayName)
	}
	for _, r := range in.Roles {
		roles = append(roles, strings.TrimSpace(r.Value))
	}
	return email, name, roles
}

func (s *Server) scimRole(c *scimCaller, requested []string, current string) string {
	for _, r := range requested {
		if r != "" && r != "owner" && s.roleOK(r) {
			return r
		}
	}
	if current != "" && current != "owner" && s.roleOK(current) {
		return current
	}
	if c.st.SCIMRole != "" && s.roleOK(c.st.SCIMRole) {
		return c.st.SCIMRole
	}
	return ""
}

// scimWriteFail maps a member write refusal to SCIM.
func scimWriteFail(w http.ResponseWriter, err error) {
	var me *memberError
	var pe *plan.Error
	switch {
	case errors.As(err, &pe):
		scimError(w, http.StatusForbidden, "", pe.Msg)
	case errors.As(err, &me):
		switch me.code {
		case "owner_protected", "account_elsewhere", "identity_conflict", "email_taken":
			scimError(w, http.StatusConflict, "uniqueness", me.message)
		case "unknown_role":
			scimError(w, http.StatusBadRequest, "invalidValue", me.message)
		default:
			scimError(w, me.status, "", me.message)
		}
	default:
		scimError(w, 500, "", "Terjadi kesalahan.")
	}
}

// scimSave writes the person: active → the checked member write plus the SCIM record; inactive → deprovision.
// uid 0 creates. It runs in one serialised transaction and returns the account id.
func (s *Server) scimSave(ctx context.Context, c *scimCaller, uid int64, in *scimUserIn, current *scimUser) (int64, error) {
	email, name, roles := in.fields()
	email, ok := validEmail(email)
	if !ok {
		return 0, &memberError{http.StatusBadRequest, "bad_email", "userName atau emails harus alamat e-mail yang valid."}
	}
	userName := strings.TrimSpace(in.UserName)
	if userName == "" {
		userName = email
	}
	cur := ""
	if current != nil {
		cur = current.role
	}
	role := s.scimRole(c, roles, cur)
	if role == "" {
		return 0, &memberError{http.StatusBadRequest, "unknown_role", "Tidak ada peran untuk pengguna ini: kirim roles yang ada di usaha ini atau atur peran bawaan SCIM."}
	}
	active := in.Active == nil || *in.Active
	err := s.memberTx(ctx, func(tx *pg.Tx) error {
		res, err := tx.Query(ctx, "select user_id from rk_scim_users where org_id = $1 and lower(user_name) = lower($2) and user_id <> $3", c.org, userName, uid)
		if err != nil {
			return err
		}
		if len(res.Rows) > 0 {
			return &memberError{http.StatusConflict, "email_taken", "userName ini sudah dipakai pengguna lain."}
		}
		if uid == 0 {
			// a person this organisation already has (a member, or one SCIM deactivated) is not created again
			res, err := tx.Query(ctx, "select 1"+scimUserFrom+" and u.email = $2", c.org, email)
			if err != nil {
				return err
			}
			if len(res.Rows) > 0 {
				return &memberError{http.StatusConflict, "email_taken", "Pengguna dengan e-mail ini sudah ada di usaha ini."}
			}
		}
		if uid != 0 && current != nil {
			// a person another organisation also holds (they joined it after SCIM provisioned them) keeps their
			// account: SCIM neither renames nor brings them back (contract 0096 §5.4)
			res, err := tx.Query(ctx, "select 1 from rk_members where user_id = $1 and org_id <> $2 limit 1", uid, c.org)
			if err != nil {
				return err
			}
			if len(res.Rows) > 0 {
				if !strings.EqualFold(userName, current.userName) || email != current.email {
					return &memberError{http.StatusConflict, "account_elsewhere", "Pengguna ini juga anggota usaha lain; userName dan e-mailnya tidak bisa diubah lewat SCIM usaha ini."}
				}
				if active && !current.member {
					return &memberError{http.StatusConflict, "account_elsewhere", "Pengguna ini sudah bergabung di usaha lain; tidak bisa diaktifkan lagi lewat SCIM usaha ini."}
				}
			}
		}
		data := map[string]any{"via": "scim", "token": c.token}
		if active || uid == 0 {
			id, _, err := s.writeMember(ctx, tx, c.org, memberInput{Email: email, Name: name, Role: role, userID: uid,
				actor: scimActor, via: "scim", note: "member set by SCIM"})
			if err != nil {
				return err
			}
			uid = id
		}
		if _, err := tx.Query(ctx, `insert into rk_scim_users (org_id, user_id, user_name, external_id, active, role, created_at, updated_at)
			values ($1, $2, $3, $4, $5, $6, $7, $7) on conflict (org_id, user_id) do update set user_name = excluded.user_name,
			external_id = excluded.external_id, active = excluded.active, role = excluded.role, updated_at = excluded.updated_at`,
			c.org, uid, userName, strings.TrimSpace(in.ExternalID), active, role, s.samlNow()); err != nil {
			return err
		}
		if !active {
			if _, err := s.removeMember(ctx, tx, c.org, uid, scimActor, "member deactivated by SCIM", data); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && uid != 0 {
		s.syncMemberRecord(ctx, c.org, uid)
	}
	return uid, err
}

func (s *Server) scimCreateUser(w http.ResponseWriter, r *http.Request, c *scimCaller) {
	var in scimUserIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		scimError(w, http.StatusBadRequest, "invalidSyntax", "Isi permintaan harus JSON yang valid.")
		return
	}
	if strings.TrimSpace(in.UserName) == "" {
		scimError(w, http.StatusBadRequest, "invalidValue", "userName wajib diisi.")
		return
	}
	uid, err := s.scimSave(r.Context(), c, 0, &in, nil)
	if err != nil {
		scimWriteFail(w, err)
		return
	}
	s.scimRespondUser(w, r, c, uid, http.StatusCreated)
}

func (s *Server) scimRespondUser(w http.ResponseWriter, r *http.Request, c *scimCaller, uid int64, status int) {
	u, err := s.scimFindUser(r.Context(), s.DB, c.org, uid)
	if err != nil || u == nil {
		scimError(w, 500, "", "Terjadi kesalahan.")
		return
	}
	if status == http.StatusCreated {
		w.Header().Set("Location", s.scimBase()+"/Users/"+strconv.FormatInt(uid, 10))
	}
	scimJSON(w, status, s.scimUserJSON(u))
}

// scimLoad finds the person of {id}; it answers 404 itself.
func (s *Server) scimLoad(w http.ResponseWriter, r *http.Request, c *scimCaller) *scimUser {
	id, ok := scimID(r)
	if !ok {
		scimError(w, 404, "", "Pengguna tidak ditemukan.")
		return nil
	}
	u, err := s.scimFindUser(r.Context(), s.DB, c.org, id)
	if err != nil {
		scimError(w, 500, "", "Terjadi kesalahan.")
		return nil
	}
	if u == nil {
		scimError(w, 404, "", "Pengguna tidak ditemukan.")
	}
	return u
}

func (s *Server) scimPutUser(w http.ResponseWriter, r *http.Request, c *scimCaller) {
	u := s.scimLoad(w, r, c)
	if u == nil {
		return
	}
	var in scimUserIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		scimError(w, http.StatusBadRequest, "invalidSyntax", "Isi permintaan harus JSON yang valid.")
		return
	}
	if strings.TrimSpace(in.UserName) == "" {
		in.UserName = u.userName
	}
	if _, err := s.scimSave(r.Context(), c, u.id, &in, u); err != nil {
		scimWriteFail(w, err)
		return
	}
	s.scimRespondUser(w, r, c, u.id, http.StatusOK)
}

// asIn is the person as a User resource to patch.
func (u *scimUser) asIn() *scimUserIn {
	in := &scimUserIn{ExternalID: u.externalID, UserName: u.userName, DisplayName: u.fullName}
	active := u.active
	in.Active = &active
	in.Emails = append(in.Emails, struct {
		Value   string `json:"value"`
		Primary bool   `json:"primary"`
		Type    string `json:"type"`
	}{u.email, true, "work"})
	return in
}

type scimOp struct {
	Op    string          `json:"op"`
	Path  string          `json:"path"`
	Value json.RawMessage `json:"value"`
}

// scimBool reads true/false, also as the strings some directories send ("False").
func scimBool(raw json.RawMessage) (bool, bool) {
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b, true
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return false, false
}

var scimEmailPath = regexp.MustCompile(`(?i)^emails(\[.*\])?(\.value)?$`)

// applyUserAttr sets one attribute of in from a PATCH value; unknown attributes are ignored (contract 0096 §5.2).
func applyUserAttr(in *scimUserIn, path string, raw json.RawMessage, remove bool) error {
	str := func() string {
		var v string
		json.Unmarshal(raw, &v)
		return v
	}
	ensureName := func() {
		if in.Name == nil {
			in.Name = &struct {
				Formatted  string `json:"formatted"`
				GivenName  string `json:"givenName"`
				FamilyName string `json:"familyName"`
			}{}
		}
	}
	p := strings.ToLower(path)
	switch {
	case p == "active":
		if remove {
			return nil
		}
		b, ok := scimBool(raw)
		if !ok {
			return errors.New("active harus boolean")
		}
		in.Active = &b
	case p == "username":
		if !remove {
			in.UserName = str()
		}
	case p == "externalid":
		if remove {
			in.ExternalID = ""
		} else {
			in.ExternalID = str()
		}
	case p == "displayname":
		if !remove {
			in.DisplayName = str()
		}
	case p == "name":
		if !remove {
			ensureName()
			json.Unmarshal(raw, in.Name)
		}
	case p == "name.formatted", p == "name.givenname", p == "name.familyname":
		if !remove {
			ensureName()
			switch p {
			case "name.formatted":
				in.Name.Formatted = str()
			case "name.givenname":
				in.Name.GivenName = str()
			default:
				in.Name.FamilyName = str()
			}
		}
	case scimEmailPath.MatchString(path):
		if remove {
			return nil
		}
		var list []struct {
			Value   string `json:"value"`
			Primary bool   `json:"primary"`
			Type    string `json:"type"`
		}
		if json.Unmarshal(raw, &list) != nil {
			list = list[:0]
			list = append(list, struct {
				Value   string `json:"value"`
				Primary bool   `json:"primary"`
				Type    string `json:"type"`
			}{str(), true, "work"})
		}
		if len(list) > 0 && list[0].Value != "" {
			in.Emails = list
		}
	case p == "roles":
		if remove {
			in.Roles = nil
			return nil
		}
		var list []struct {
			Value   string `json:"value"`
			Primary bool   `json:"primary"`
		}
		if json.Unmarshal(raw, &list) != nil {
			list = append(list[:0], struct {
				Value   string `json:"value"`
				Primary bool   `json:"primary"`
			}{str(), true})
		}
		in.Roles = list
	}
	return nil
}

func decodePatch(r *http.Request) ([]scimOp, error) {
	var body struct {
		Operations []scimOp `json:"Operations"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	for i := range body.Operations {
		body.Operations[i].Op = strings.ToLower(body.Operations[i].Op)
		switch body.Operations[i].Op {
		case "add", "replace", "remove":
		default:
			return nil, fmt.Errorf("op %q", body.Operations[i].Op)
		}
	}
	return body.Operations, nil
}

func (s *Server) scimPatchUser(w http.ResponseWriter, r *http.Request, c *scimCaller) {
	u := s.scimLoad(w, r, c)
	if u == nil {
		return
	}
	ops, err := decodePatch(r)
	if err != nil {
		scimError(w, http.StatusBadRequest, "invalidSyntax", "PatchOp tidak valid.")
		return
	}
	in := u.asIn()
	if u.role != "" {
		in.Roles = append(in.Roles, struct {
			Value   string `json:"value"`
			Primary bool   `json:"primary"`
		}{u.role, true})
	}
	for _, op := range ops {
		if op.Path == "" {
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(op.Value, &obj); err != nil {
				scimError(w, http.StatusBadRequest, "invalidValue", "Nilai operasi tanpa path harus objek.")
				return
			}
			keys := make([]string, 0, len(obj))
			for k := range obj {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if err := applyUserAttr(in, k, obj[k], op.Op == "remove"); err != nil {
					scimError(w, http.StatusBadRequest, "invalidValue", err.Error())
					return
				}
			}
			continue
		}
		if err := applyUserAttr(in, op.Path, op.Value, op.Op == "remove"); err != nil {
			scimError(w, http.StatusBadRequest, "invalidValue", err.Error())
			return
		}
	}
	if _, err := s.scimSave(r.Context(), c, u.id, in, u); err != nil {
		scimWriteFail(w, err)
		return
	}
	s.scimRespondUser(w, r, c, u.id, http.StatusOK)
}

func (s *Server) scimDeleteUser(w http.ResponseWriter, r *http.Request, c *scimCaller) {
	u := s.scimLoad(w, r, c)
	if u == nil {
		return
	}
	ctx := r.Context()
	err := s.memberTx(ctx, func(tx *pg.Tx) error {
		if u.member {
			if _, err := s.removeMember(ctx, tx, c.org, u.id, scimActor, "member removed by SCIM", map[string]any{"via": "scim", "token": c.token}); err != nil {
				return err
			}
		}
		_, err := tx.Query(ctx, "delete from rk_scim_users where org_id = $1 and user_id = $2", c.org, u.id)
		return err
	})
	if err != nil {
		scimWriteFail(w, err)
		return
	}
	s.syncMemberRecord(ctx, c.org, u.id)
	w.WriteHeader(http.StatusNoContent)
}

// ---- groups: one per role but owner ----

func (s *Server) scimRoles() []string {
	names := []string{}
	for n := range s.Engine.Reg().Roles {
		if n != "owner" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

func (s *Server) scimGroupJSON(ctx context.Context, org, role string) (map[string]any, error) {
	// the members SCIM may see (scimUserFrom, contract 0096 §5): a shared member stays out of a group as out of /Users
	res, err := s.DB.Query(ctx, "select u.id, u.email"+scimUserFrom+" and m.role = $2 order by u.id", org, role)
	if err != nil {
		return nil, err
	}
	members := []any{}
	for _, row := range res.Rows {
		id := strconv.FormatInt(row[0].(int64), 10)
		members = append(members, map[string]any{"value": id, "display": row[1], "$ref": s.scimBase() + "/Users/" + id})
	}
	return map[string]any{"schemas": []string{scimGroupSchema}, "id": role, "displayName": role, "members": members,
		"meta": map[string]any{"resourceType": "Group", "location": s.scimBase() + "/Groups/" + role, "label": s.roleLabel(role)}}, nil
}

func (s *Server) scimListGroups(w http.ResponseWriter, r *http.Request, c *scimCaller) {
	roles := s.scimRoles()
	if f := r.URL.Query().Get("filter"); f != "" {
		_, v, ok := scimFilter(f, "displayName", "id")
		if !ok {
			scimError(w, http.StatusBadRequest, "invalidFilter", `Filter yang didukung: displayName eq "…".`)
			return
		}
		var keep []string
		for _, n := range roles {
			if strings.EqualFold(n, v) {
				keep = append(keep, n)
			}
		}
		roles = keep
	}
	start, count := scimPage(r)
	items := []any{}
	for i := start - 1; i < len(roles) && len(items) < count; i++ {
		g, err := s.scimGroupJSON(r.Context(), c.org, roles[i])
		if err != nil {
			scimError(w, 500, "", "Terjadi kesalahan.")
			return
		}
		items = append(items, g)
	}
	scimJSON(w, 200, scimList(items, start, len(roles)))
}

func (s *Server) scimGroupRole(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if id == "owner" || !s.roleOK(id) {
		scimError(w, 404, "", "Grup tidak ditemukan.")
		return "", false
	}
	return id, true
}

func (s *Server) scimGetGroup(w http.ResponseWriter, r *http.Request, c *scimCaller) {
	role, ok := s.scimGroupRole(w, r)
	if !ok {
		return
	}
	g, err := s.scimGroupJSON(r.Context(), c.org, role)
	if err != nil {
		scimError(w, 500, "", "Terjadi kesalahan.")
		return
	}
	scimJSON(w, 200, g)
}

type scimMemberRef struct {
	Value string `json:"value"`
}

var scimMemberPath = regexp.MustCompile(`(?i)^members\[\s*value\s+eq\s+"([^"]*)"\s*\]$`)

// scimSetRoles gives each person in add the role and each person in drop the organisation's SCIM role, through
// the checked member write (role changes revoke, contract 0043 §4).
func (s *Server) scimSetRoles(ctx context.Context, c *scimCaller, role string, add, drop []string) error {
	set := func(idText, to string) error {
		id, err := strconv.ParseInt(idText, 10, 64)
		if err != nil {
			return &memberError{http.StatusBadRequest, "bad_member", fmt.Sprintf("Anggota %q tidak valid.", idText)}
		}
		u, err := s.scimFindUser(ctx, s.DB, c.org, id)
		if err != nil {
			return err
		}
		if u == nil || !u.member {
			return &memberError{http.StatusBadRequest, "bad_member", fmt.Sprintf("Anggota %q tidak ditemukan di usaha ini.", idText)}
		}
		if u.role == to {
			return nil
		}
		in := u.asIn()
		in.Roles = []struct {
			Value   string `json:"value"`
			Primary bool   `json:"primary"`
		}{{to, true}}
		_, err = s.scimSave(ctx, c, u.id, in, u)
		return err
	}
	for _, id := range add {
		if err := set(id, role); err != nil {
			return err
		}
	}
	for _, id := range drop {
		u, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			continue
		}
		cur, err := s.scimFindUser(ctx, s.DB, c.org, u)
		if err != nil {
			return err
		}
		if cur == nil || cur.role != role {
			continue
		}
		if c.st.SCIMRole == "" || c.st.SCIMRole == role {
			return &memberError{http.StatusBadRequest, "unknown_role", "Atur peran bawaan SCIM dulu: orang yang dikeluarkan dari grup butuh peran lain."}
		}
		if err := set(id, c.st.SCIMRole); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) scimPatchGroup(w http.ResponseWriter, r *http.Request, c *scimCaller) {
	role, ok := s.scimGroupRole(w, r)
	if !ok {
		return
	}
	ops, err := decodePatch(r)
	if err != nil {
		scimError(w, http.StatusBadRequest, "invalidSyntax", "PatchOp tidak valid.")
		return
	}
	ctx := r.Context()
	for _, op := range ops {
		var refs []scimMemberRef
		path := strings.TrimSpace(op.Path)
		if m := scimMemberPath.FindStringSubmatch(path); m != nil {
			refs, path = []scimMemberRef{{m[1]}}, "members"
		} else if len(op.Value) > 0 {
			if strings.EqualFold(path, "members") {
				json.Unmarshal(op.Value, &refs)
			} else if path == "" {
				var obj struct {
					Members []scimMemberRef `json:"members"`
				}
				json.Unmarshal(op.Value, &obj)
				refs, path = obj.Members, "members"
			}
		}
		if !strings.EqualFold(path, "members") {
			continue // displayName and the rest are the role's, not the directory's
		}
		ids := []string{}
		for _, ref := range refs {
			ids = append(ids, ref.Value)
		}
		switch op.Op {
		case "add":
			err = s.scimSetRoles(ctx, c, role, ids, nil)
		case "remove":
			err = s.scimSetRoles(ctx, c, role, nil, ids)
		case "replace":
			err = s.scimReplaceMembers(ctx, c, role, ids)
		}
		if err != nil {
			scimWriteFail(w, err)
			return
		}
	}
	s.scimGetGroup(w, r, c)
}

func (s *Server) scimReplaceMembers(ctx context.Context, c *scimCaller, role string, ids []string) error {
	keep := map[string]bool{}
	for _, id := range ids {
		keep[id] = true
	}
	res, err := s.DB.Query(ctx, "select user_id from rk_members where org_id = $1 and role = $2", c.org, role)
	if err != nil {
		return err
	}
	var drop []string
	for _, row := range res.Rows {
		if id := strconv.FormatInt(row[0].(int64), 10); !keep[id] {
			drop = append(drop, id)
		}
	}
	return s.scimSetRoles(ctx, c, role, ids, drop)
}

func (s *Server) scimPutGroup(w http.ResponseWriter, r *http.Request, c *scimCaller) {
	role, ok := s.scimGroupRole(w, r)
	if !ok {
		return
	}
	var body struct {
		Members []scimMemberRef `json:"members"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		scimError(w, http.StatusBadRequest, "invalidSyntax", "Isi permintaan harus JSON yang valid.")
		return
	}
	ids := []string{}
	for _, m := range body.Members {
		ids = append(ids, m.Value)
	}
	if err := s.scimReplaceMembers(r.Context(), c, role, ids); err != nil {
		scimWriteFail(w, err)
		return
	}
	s.scimGetGroup(w, r, c)
}
