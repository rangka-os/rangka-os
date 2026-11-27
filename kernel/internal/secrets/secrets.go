// Package secrets holds connector credentials (contract 0017). Values are bound per org and per connector, never in
// metadata files. The site picks one driver in system.rk secrets.driver:
//
//   - env, file, vault: read only. system.rk connector_auth: binds each field to a ${VAR} reference (or a literal for a
//     field that is not secret); env reads the process environment, file reads <secrets.path>/<VAR>, vault reads key
//     <VAR> of the KV secret at secrets.path (vault.go).
//   - db: values set through the write-only API, stored in rk_secrets with envelope encryption (keys.go).
//
// Nothing in this package returns a value to a caller outside the kernel: Status reports set, hint and version only.
// Value is for the connector runtime, which renders a request in memory at send time (§6).
package secrets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Errors with their API codes (contract 0017 §2, §3).
var (
	ErrReadOnlyDriver = errors.New("secrets_read_only_driver")
	ErrKeyMissing     = errors.New("secrets_key_missing")
	ErrUnknownField   = errors.New("unknown_field")
	ErrEmptyValue     = errors.New("empty_value")
	// ErrAccountHostFirst is a secret set while a host field of the connector is unset (contract 0082 §5).
	ErrAccountHostFirst = errors.New("account_host_first")
)

// Field is one auth field of a connector, as declared in connector.rk.
type Field struct {
	Name     string
	Label    any
	Secret   bool
	Required bool
}

// Status is what the API says about one field. It never carries a secret value; Value is set for fields that are not
// secret only (they are not credentials, e.g. a phone number id).
type Status struct {
	Field    string `json:"field"`
	Label    any    `json:"label,omitempty"`
	Secret   bool   `json:"secret"`
	Required bool   `json:"required"`
	Set      bool   `json:"set"`
	Hint     string `json:"hint,omitempty"`
	Version  int64  `json:"version,omitempty"`
	SetBy    string `json:"set_by,omitempty"`
	SetAt    string `json:"set_at,omitempty"`
	Value    any    `json:"value,omitempty"`
	// Source is "host" for every field of a host connector (contract 0063 §2): the host provides the value, so the
	// field carries no hint and no set_by person.
	Source string `json:"source,omitempty"`
}

// ByHost is the source of a value the host wrote with a secrets:host token (contract 0063 §2): rk_secrets.set_by
// holds it instead of a person, and the secret.set and secret.delete audit rows carry by: host.
const ByHost = "host"

// HostProvided reports whether a connector's auth fields come from the host (provided_by: host, contract 0063 §2).
func HostProvided(reg *meta.Registry, connector string) bool {
	c := reg.Connectors[connector]
	return c != nil && meta.ProvidedBy(meta.AsMap(c.Data)) == "host"
}

// Service resolves and stores connector secrets.
type Service struct {
	// Platform is the driver and path the platform fixed (RANGKA_SECRETS_DRIVER, RANGKA_SECRETS_PATH)
	Platform Platform
	DB       *pg.Pool
	Reg      func() *meta.Registry
	KEK      *KEK // nil = no key: the db driver refuses writes with secrets_key_missing
	// Vault reads the vault driver's KV secret (VAULT_ADDR, VAULT_TOKEN); nil = vault bindings read as unset.
	Vault *Vault
	// Log reports driver problems (never a value); nil = silent.
	Log func(format string, args ...any)
	// Getenv reads the environment (os.LookupEnv when nil).
	Getenv func(string) (string, bool)
	Now    func() time.Time
	// Grace is how long a replaced version still verifies inbound webhooks (§8); 24 hours when zero.
	Grace time.Duration

	mu    sync.Mutex
	cache map[string]cached // org|connector|field → decrypted newest value, at most 5 minutes (§6)
	// obtained holds what the kernel obtained for a read-only driver (an OAuth2 access token, contract 0084 §3):
	// org|connector|field → value, in this instance's memory only, never on disk.
	obtained map[string]string
}

type cached struct {
	value string
	at    time.Time
}

const cacheTTL = 5 * time.Minute

// Driver is the site's secrets driver: env (the default), file, vault or db. The platform's RANGKA_SECRETS_DRIVER
// (Platform.Driver) wins over system.rk, which a hosted company controls (audit platform-env A3).
func (s *Service) Driver() string {
	if s.Platform.Driver != "" {
		return s.Platform.Driver
	}
	if s.Reg == nil {
		return "env"
	}
	if d, ok := s.Reg().SystemConfig("secrets.driver").(string); ok && d != "" {
		return d
	}
	return "env"
}

// Platform is what whoever runs the kernel decides about secrets, from the environment: a hosted company controls
// system.rk, so it may otherwise switch to the file driver and point secrets.path at any folder the kernel can read,
// or to the vault driver with the platform's Vault token and a path of its choosing (audit platform-env A3, A4).
type Platform struct {
	Driver string // RANGKA_SECRETS_DRIVER: env, file, vault or db; "" lets system.rk choose
	Path   string // RANGKA_SECRETS_PATH: the file folder or Vault path; "" lets system.rk choose
}

// PlatformFromEnv reads RANGKA_SECRETS_DRIVER and RANGKA_SECRETS_PATH; an unknown driver is an error.
func PlatformFromEnv(getenv func(string) string) (Platform, error) {
	p := Platform{Driver: strings.TrimSpace(getenv("RANGKA_SECRETS_DRIVER")), Path: strings.TrimSpace(getenv("RANGKA_SECRETS_PATH"))}
	switch p.Driver {
	case "", "env", "file", "vault", "db":
		return p, nil
	}
	return p, fmt.Errorf("RANGKA_SECRETS_DRIVER=%q: use env, file, vault or db", p.Driver)
}

// path is the file folder or Vault path: the platform's, else system.rk secrets.path.
func (s *Service) path(reg *meta.Registry) string {
	// a platform that fixes the driver fixes its path too: with RANGKA_SECRETS_DRIVER file or vault and no
	// RANGKA_SECRETS_PATH the bindings read as unset, never at the path system.rk names (audit secrets-platform-driver 2)
	if s.Platform.Path != "" || s.Platform.Driver != "" {
		return s.Platform.Path
	}
	if reg == nil {
		return ""
	}
	p, _ := reg.SystemConfig("secrets.path").(string)
	return p
}

// readSecretFile reads <dir>/<name> only when dir holds an entry spelled exactly name (a case-insensitive file system
// would otherwise turn ${HOSTKEYS} into hostkeys) that opens, through an os.Root on dir, as a regular file. The root
// follows a relative symlink only while it stays inside dir (Kubernetes mounts each secret key as KEY -> ..data/KEY;
// an absolute symlink is not followed) and the
// file is checked on the open descriptor, so a symlink swapped between the check and the read cannot lead out of the
// folder (audit secrets-platform-driver 1).
// maxSecretFile is the largest secret the file driver reads.
const maxSecretFile = 1 << 20

func readSecretFile(dir, name string) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	found := false
	for _, e := range entries {
		found = found || e.Name() == name
	}
	if !found {
		return "", false
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", false
	}
	defer root.Close()
	// O_NONBLOCK: a FIFO named like the variable would otherwise block the open; the descriptor check below refuses it
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	// a secret is at most maxSecretFile bytes (a Kubernetes Secret is capped at 1 MiB too); a longer file is refused
	// whole, never cut
	b, err := io.ReadAll(io.LimitReader(f, maxSecretFile+1))
	if err != nil || len(b) > maxSecretFile {
		return "", false
	}
	v := strings.TrimRight(string(b), "\r\n")
	return v, v != ""
}

// Writable reports whether values are set through the API (the db driver).
func (s *Service) Writable() bool { return s.Driver() == "db" }

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) grace() time.Duration {
	if s.Grace > 0 {
		return s.Grace
	}
	return 24 * time.Hour
}

// Fields lists the auth fields a connector declares; nil when the connector does not exist.
func Fields(reg *meta.Registry, connector string) []Field {
	c := reg.Connectors[connector]
	if c == nil {
		return nil
	}
	out := []Field{}
	for _, x := range meta.AsList(meta.AsMap(meta.AsMap(c.Data)["auth"])["fields"]) {
		f := meta.AsMap(x)
		out = append(out, Field{Name: meta.Str(f, "name"), Label: f["label"], Secret: f["secret"] == true, Required: f["required"] != false})
	}
	return out
}

// Status reports every auth field of a connector for one org: set, and for the db driver hint, version, set_by and
// set_at. Fields that are not secret also carry their value.
func (s *Service) Status(ctx context.Context, org, connector string) ([]Status, error) {
	reg := s.Reg()
	fields := Fields(reg, connector)
	host := HostProvided(reg, connector)
	out := make([]Status, 0, len(fields))
	stored := map[string]Status{}
	if s.Driver() == "db" {
		res, err := s.DB.Query(ctx, `select distinct on (field) field, version, hint, set_by, set_at from rk_secrets
			where org_id = $1 and connector = $2 and retire_at is null order by field, version desc`, org, connector)
		if err != nil {
			return nil, err
		}
		for _, r := range res.Rows {
			st := Status{Set: true, Version: toInt(r[1]), Hint: r[2].(string), SetBy: r[3].(string)}
			if t, ok := r[4].(time.Time); ok {
				st.SetAt = t.UTC().Format(time.RFC3339)
			}
			stored[r[0].(string)] = st
		}
	}
	for _, f := range fields {
		st := Status{Field: f.Name, Label: f.Label, Secret: f.Secret, Required: f.Required}
		if s.Driver() == "db" {
			if v, ok := stored[f.Name]; ok {
				st.Set, st.Version, st.Hint, st.SetBy, st.SetAt = true, v.Version, v.Hint, v.SetBy, v.SetAt
				if !f.Secret && s.KEK != nil { // not a credential: its value is shown (§3)
					if val, ok, err := s.Value(ctx, org, connector, f.Name); err == nil && ok {
						st.Value = val
					}
				}
			}
			// a field that is not secret may still be bound in system.rk (e.g. phone_number_id)
			if !st.Set && !f.Secret {
				if v, ok := s.bound(ctx, reg, org, connector, f.Name); ok {
					st.Set, st.Value = true, v
				}
			}
		} else if v, ok := s.bound(ctx, reg, org, connector, f.Name); ok {
			st.Set = true
			if !f.Secret {
				st.Value = v
			}
		}
		if f.Secret {
			st.Value = nil
		}
		if host {
			st.Source, st.Hint, st.SetBy = ByHost, "", ""
		}
		out = append(out, st)
	}
	return out, nil
}

// SetMap reports, per field name, whether the field has a value (for the catalogue).
func (s *Service) SetMap(ctx context.Context, org, connector string) map[string]bool {
	out := map[string]bool{}
	list, err := s.Status(ctx, org, connector)
	if err != nil {
		return out
	}
	for _, st := range list {
		out[st.Field] = st.Set
	}
	return out
}

var varRef = regexp.MustCompile(`^\$\{([A-Z][A-Z0-9_]*)\}$`)

// bound resolves a system.rk connector_auth binding: orgs.<org>.<connector>.<field> first, then
// <connector>.<field>. A ${VAR} reads the environment (env) or <secrets.path>/<VAR> (file); an unset variable is unset.
func (s *Service) bound(ctx context.Context, reg *meta.Registry, org, connector, field string) (string, bool) {
	ca := meta.AsMap(reg.SystemConfig("connector_auth"))
	raw, ok := meta.AsMap(meta.AsMap(meta.AsMap(ca["orgs"])[org])[connector])[field]
	if !ok {
		raw, ok = meta.AsMap(ca[connector])[field]
	}
	if !ok || raw == nil {
		return "", false
	}
	return s.resolve(ctx, reg, fmt.Sprint(raw), "connector_auth "+connector+"."+field)
}

// Resolve reads a system.rk value outside connector_auth that may be a ${VAR} reference (notify.email host, username,
// password): a literal comes back as it is, a reference is read with the site's driver like a connector_auth binding,
// and a platform variable reads as unset. where names the key in the log line.
func (s *Service) Resolve(ctx context.Context, text, where string) (string, bool) {
	var reg *meta.Registry
	if s.Reg != nil {
		reg = s.Reg()
	}
	return s.resolve(ctx, reg, text, where)
}

func (s *Service) resolve(ctx context.Context, reg *meta.Registry, text, where string) (string, bool) {
	m := varRef.FindStringSubmatch(text)
	if m == nil {
		return text, text != ""
	}
	if meta.PlatformEnv(m[1]) { // the validator refuses it too; never resolve the platform's own variables (audit business-raka F1)
		s.logf("secrets: %s reads ${%s}, a platform variable: left unset", where, m[1])
		return "", false
	}
	switch s.Driver() {
	case "file":
		dir := s.path(reg)
		if dir == "" {
			return "", false
		}
		return readSecretFile(dir, m[1])
	case "vault":
		// ${VAR} is key VAR of the KV secret at secrets.path; Vault down or the key missing reads as unset
		path := s.path(reg)
		if path == "" || s.Vault == nil {
			return "", false
		}
		v, ok, err := s.Vault.Read(ctx, path, m[1])
		if err != nil {
			s.logf("secrets: vault: %v", err)
			return "", false
		}
		return v, ok
	default: // env, and db for fields that are not secret
		get := s.Getenv
		if get == nil {
			get = os.LookupEnv
		}
		v, ok := get(m[1])
		return v, ok && v != ""
	}
}

func (s *Service) checkField(connector, field string) (Field, error) {
	for _, f := range Fields(s.Reg(), connector) {
		if f.Name == field {
			return f, nil
		}
	}
	return Field{}, ErrUnknownField
}

// Hint is the last 4 characters of a value of 16 characters or more, else empty (§2).
func Hint(v string) string {
	r := []rune(v)
	if len(r) < 16 {
		return ""
	}
	return string(r[len(r)-4:])
}

// Set stores a new version of a field for one org (db driver only) and audits secret.set without the value.
// The previous version stays valid for inbound verification until its retire_at.
func (s *Service) Set(ctx context.Context, org, connector, field, value, actor string) (Status, error) {
	return s.SetFrom(ctx, org, connector, field, value, actor, "")
}

// SetFrom is Set with the value's source: ByHost for the host's secrets:host write (contract 0063 §2), which stores
// no hint, records set_by host and audits by: host; "" for a person or a secrets:write token.
func (s *Service) SetFrom(ctx context.Context, org, connector, field, value, actor, source string) (Status, error) {
	if !s.Writable() {
		return Status{}, ErrReadOnlyDriver
	}
	f, err := s.checkField(connector, field)
	if err != nil {
		return Status{}, err
	}
	if value == "" {
		return Status{}, ErrEmptyValue
	}
	if s.KEK == nil {
		return Status{}, ErrKeyMissing
	}
	repoint, err := s.accountHostWrite(ctx, org, connector, field, value, f.Secret)
	if err != nil {
		return Status{}, err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return Status{}, err
	}
	defer tx.Rollback(ctx)
	if repoint {
		if err := s.dropAccountSecrets(ctx, tx, org, connector, actor, source); err != nil {
			return Status{}, err
		}
	}
	// one writer per (org, connector, field) at a time, so versions do not collide
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 17))", org+"|"+connector+"|"+field); err != nil {
		return Status{}, err
	}
	dekID, dek, err := s.orgKey(ctx, tx, org)
	if err != nil {
		return Status{}, err
	}
	res, err := tx.Query(ctx, "select coalesce(max(version), 0) from rk_secrets where org_id = $1 and connector = $2 and field = $3", org, connector, field)
	if err != nil {
		return Status{}, err
	}
	version := toInt(res.Rows[0][0]) + 1
	ct, nonce, err := seal(dek, []byte(value), valueAAD(org, connector, field, version))
	if err != nil {
		return Status{}, err
	}
	now := s.now()
	if _, err := tx.Exec(ctx, `update rk_secrets set retire_at = $4 where org_id = $1 and connector = $2 and field = $3 and retire_at is null`,
		org, connector, field, now.Add(s.grace())); err != nil {
		return Status{}, err
	}
	hint, setBy := "", actor
	if f.Secret && source != ByHost {
		hint = Hint(value)
	}
	if source == ByHost {
		setBy = ByHost
	}
	if _, err := tx.Exec(ctx, `insert into rk_secrets (org_id, connector, field, version, ciphertext, nonce, dek_id, hint, set_by, set_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`, org, connector, field, version, ct, nonce, dekID, hint, setBy, now); err != nil {
		return Status{}, err
	}
	// drop versions whose grace period is over
	if _, err := tx.Exec(ctx, `delete from rk_secrets where org_id = $1 and connector = $2 and field = $3 and retire_at < $4`,
		org, connector, field, now); err != nil {
		return Status{}, err
	}
	data := map[string]any{"connector": connector, "field": field, "version": version}
	if hint != "" {
		data["hint"] = hint
	}
	if source == ByHost {
		data["by"] = ByHost
	}
	if err := store.Audit(ctx, tx, org, actor, "secret.set", "connector/"+connector, "secret "+field+" set (version "+fmt.Sprint(version)+")", data); err != nil {
		return Status{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Status{}, err
	}
	s.forget(org, connector)
	st := Status{Field: field, Secret: f.Secret, Required: f.Required, Set: true, Version: version, Hint: hint, SetBy: actor,
		SetAt: now.UTC().Format(time.RFC3339)}
	if source == ByHost {
		st.Source, st.SetBy = ByHost, ""
	}
	return st, nil
}

// Delete removes every version of a field for one org (db driver only) and audits secret.delete.
func (s *Service) Delete(ctx context.Context, org, connector, field, actor string) error {
	return s.DeleteFrom(ctx, org, connector, field, actor, "")
}

// DeleteFrom is Delete with the caller's source: ByHost audits by: host (contract 0063 §2).
func (s *Service) DeleteFrom(ctx context.Context, org, connector, field, actor, source string) error {
	if !s.Writable() {
		return ErrReadOnlyDriver
	}
	if _, err := s.checkField(connector, field); err != nil {
		return err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// a host field going away takes the secrets of its account with it (contract 0082 §5)
	if s.isHostField(connector, field) {
		if err := s.dropAccountSecrets(ctx, tx, org, connector, actor, source); err != nil {
			return err
		}
	}
	res, err := tx.Query(ctx, "delete from rk_secrets where org_id = $1 and connector = $2 and field = $3 returning version", org, connector, field)
	if err != nil {
		return err
	}
	var version int64
	for _, r := range res.Rows {
		if v := toInt(r[0]); v > version {
			version = v
		}
	}
	data := map[string]any{"connector": connector, "field": field, "version": version}
	if source == ByHost {
		data["by"] = ByHost
	}
	if err := store.Audit(ctx, tx, org, actor, "secret.delete", "connector/"+connector, "secret "+field+" deleted", data); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.forget(org, connector)
	return nil
}

// connectorData is the connector's raw definition (nil when unknown).
func (s *Service) connectorData(connector string) map[string]any {
	if c := s.Reg().Connectors[connector]; c != nil {
		return meta.AsMap(c.Data)
	}
	return nil
}

func (s *Service) isHostField(connector, field string) bool {
	_, ok := meta.HostFieldRule(s.connectorData(connector), field)
	return ok
}

// accountHostWrite is contract 0082 §5 before a value is stored: a host field's value must fit its pattern
// (meta.ErrAccountHostInvalid), a secret waits for every host field (ErrAccountHostFirst), and repoint says that a
// host field that had another value moves the connector to another account, so its secrets must go.
func (s *Service) accountHostWrite(ctx context.Context, org, connector, field, value string, secret bool) (repoint bool, err error) {
	c := s.connectorData(connector)
	if rule, ok := meta.HostFieldRule(c, field); ok {
		if _, err := rule.Resolve(value); err != nil {
			return false, err
		}
		prev, had, err := s.Value(ctx, org, connector, field)
		if err != nil {
			return false, err
		}
		return had && !strings.EqualFold(prev, value), nil
	}
	if !secret || generated(c, field) {
		return false, nil
	}
	for _, hf := range meta.HostFields(c) {
		if _, have, err := s.Value(ctx, org, connector, hf); err != nil {
			return false, err
		} else if !have {
			return false, fmt.Errorf("%w: set %s first", ErrAccountHostFirst, hf)
		}
	}
	return false, nil
}

func generated(c map[string]any, field string) bool {
	for _, x := range meta.AsList(meta.AsMap(c["auth"])["fields"]) {
		if f := meta.AsMap(x); meta.Str(f, "name") == field {
			return f["generate"] == true
		}
	}
	return false
}

// dropAccountSecrets deletes every version of the connector's secret fields (not generated ones) for org in tx and
// audits secret.delete for each, with reason account_host_changed (contract 0082 §5).
func (s *Service) dropAccountSecrets(ctx context.Context, tx pg.Querier, org, connector, actor, source string) error {
	for _, f := range Fields(s.Reg(), connector) {
		if !f.Secret || generated(s.connectorData(connector), f.Name) {
			continue
		}
		res, err := tx.Query(ctx, "delete from rk_secrets where org_id = $1 and connector = $2 and field = $3 returning version", org, connector, f.Name)
		if err != nil {
			return err
		}
		if len(res.Rows) == 0 {
			continue
		}
		var version int64
		for _, r := range res.Rows {
			if v := toInt(r[0]); v > version {
				version = v
			}
		}
		data := map[string]any{"connector": connector, "field": f.Name, "version": version, "reason": "account_host_changed"}
		if source == ByHost {
			data["by"] = ByHost
		}
		if err := store.Audit(ctx, tx, org, actor, "secret.delete", "connector/"+connector, "secret "+f.Name+" deleted: the account host changed", data); err != nil {
			return err
		}
	}
	return nil
}

// Value returns the newest value of a field for the connector runtime, which renders a request in memory and drops it
// after the call (§6). It is never served by the API.
func (s *Service) Value(ctx context.Context, org, connector, field string) (string, bool, error) {
	vals, err := s.values(ctx, org, connector, field, false)
	if err != nil || len(vals) == 0 {
		return "", false, err
	}
	return vals[0], true, nil
}

// Accepted returns the values that verify an inbound webhook: the newest, and the previous one until its retire_at
// (§8). For read-only drivers it is the bound value.
func (s *Service) Accepted(ctx context.Context, org, connector, field string) ([]string, error) {
	return s.values(ctx, org, connector, field, true)
}

func (s *Service) values(ctx context.Context, org, connector, field string, inGrace bool) ([]string, error) {
	if s.Driver() != "db" {
		s.mu.Lock()
		v, ok := s.obtained[org+"|"+connector+"|"+field]
		s.mu.Unlock()
		if ok {
			return []string{v}, nil
		}
		if v, ok := s.bound(ctx, s.Reg(), org, connector, field); ok {
			return []string{v}, nil
		}
		return nil, nil
	}
	key := org + "|" + connector + "|" + field
	if !inGrace {
		s.mu.Lock()
		if c, ok := s.cache[key]; ok && s.now().Sub(c.at) < cacheTTL {
			s.mu.Unlock()
			return []string{c.value}, nil
		}
		s.mu.Unlock()
	}
	if s.KEK == nil {
		return nil, ErrKeyMissing
	}
	res, err := s.DB.Query(ctx, `select s.version, s.ciphertext, s.nonce, k.wrapped, k.nonce, k.dek_id, k.kek_id from rk_secrets s
		join rk_org_keys k on k.org_id = s.org_id and k.dek_id = s.dek_id
		where s.org_id = $1 and s.connector = $2 and s.field = $3 and (s.retire_at is null or ($4 and s.retire_at > $5))
		order by s.version desc`, org, connector, field, inGrace, s.now())
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, r := range res.Rows {
		dek, err := s.KEK.unwrap(ctx, org, r[5].(string), r[6].(string), r[3].([]byte), r[4].([]byte))
		if err != nil {
			return nil, err
		}
		v, err := open(dek, r[1].([]byte), r[2].([]byte), valueAAD(org, connector, field, toInt(r[0])))
		if err != nil {
			return nil, err
		}
		out = append(out, string(v))
		if !inGrace {
			break
		}
	}
	if len(out) > 0 && !inGrace {
		s.mu.Lock()
		if s.cache == nil {
			s.cache = map[string]cached{}
		}
		s.cache[key] = cached{value: out[0], at: s.now()}
		s.mu.Unlock()
	}
	return out, nil
}

// forget clears the cached values of one (org, connector) after a set or delete (§6).
func (s *Service) forget(org, connector string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prefix := org + "|" + connector + "|"
	for k := range s.cache {
		if strings.HasPrefix(k, prefix) {
			delete(s.cache, k)
		}
	}
}

func valueAAD(org, connector, field string, version int64) []byte {
	return []byte(org + "|" + connector + "|" + field + "|" + fmt.Sprint(version))
}

func toInt(v any) int64 {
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

// Requires builds the change-set hook of contract 0017 §4: for each connector the change installs (installed after,
// not before) or creates (a company connector drafted before any flow uses it, contract 0033 §2), the required auth
// fields still unset for the org. installed lists a registry's installed connectors. The definitions are the
// change's own: the sandbox loads the site's connectors, a drafted one included.
func (s *Service) Requires(installed func(*meta.Registry) []string) func(ctx context.Context, org string, before, after *meta.Registry) []changeset.Requirement {
	return func(ctx context.Context, org string, before, after *meta.Registry) []changeset.Requirement {
		was := map[string]bool{}
		for _, n := range installed(before) {
			was[n] = true
		}
		names := map[string]bool{}
		for _, n := range installed(after) {
			if !was[n] {
				names[n] = true
			}
		}
		for n := range after.Connectors {
			if before.Connectors[n] == nil {
				names[n] = true
			}
		}
		sorted := make([]string, 0, len(names))
		for n := range names {
			sorted = append(sorted, n)
		}
		sort.Strings(sorted)
		out := []changeset.Requirement{}
		for _, n := range sorted {
			set := s.SetMap(ctx, org, n)
			fields := Fields(after, n)
			if fields == nil { // a kernel without a connectors dir: the sandbox has no catalogue copy
				fields = Fields(before, n)
			}
			for _, f := range fields {
				if f.Required && !set[f.Name] {
					r := changeset.Requirement{Connector: n, Field: f.Name, Label: f.Label, Secret: f.Secret}
					if HostProvided(after, n) || (after.Connectors[n] == nil && HostProvided(before, n)) {
						r.Source = ByHost
					}
					out = append(out, r)
				}
			}
		}
		return out
	}
}

// Forget clears the cached values of one (org, connector), so the next read goes to the database (another worker
// may have rotated them).
func (s *Service) Forget(org, connector string) { s.forget(org, connector) }

// Obtain stores a value the kernel obtained itself for an org's connector, an OAuth2 access token and its expiry
// (contract 0084 §3): a new version under the db driver (shared by every instance), else this instance's memory,
// since env, file and vault bindings cannot be written. The field must be declared. Nothing is logged.
func (s *Service) Obtain(ctx context.Context, org, connector, field, value, actor string) error {
	if s.Driver() == "db" {
		_, err := s.Set(ctx, org, connector, field, value, actor)
		return err
	}
	if _, err := s.checkField(connector, field); err != nil {
		return err
	}
	if value == "" {
		return ErrEmptyValue
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.obtained == nil {
		s.obtained = map[string]string{}
	}
	s.obtained[org+"|"+connector+"|"+field] = value
	return nil
}

// Discard drops a value the kernel obtained (contract 0084 §4): every version under the db driver, else the memory
// copy. A value bound in system.rk stays (it is the site's).
func (s *Service) Discard(ctx context.Context, org, connector, field, actor string) error {
	if s.Driver() == "db" {
		return s.Delete(ctx, org, connector, field, actor)
	}
	s.mu.Lock()
	delete(s.obtained, org+"|"+connector+"|"+field)
	s.mu.Unlock()
	return nil
}

func (s *Service) logf(format string, args ...any) {
	if s.Log != nil {
		s.Log(format, args...)
	}
}
