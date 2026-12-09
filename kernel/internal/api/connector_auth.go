package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
)

// Connector secrets, write-only (contract 0017 §3). GET reports per field whether a value is set, never the value;
// PUT and DELETE change one field for the caller's org. Only a person who is the org's owner, or holds a role named in
// config.rk connector_auth:, reaches these routes. The assistant and OIDC helpers never do; API tokens may read, and
// write only with the secrets:write scope (Rangka Cloud provisioning).
//
// Host connectors (contract 0063 §2, provided_by: host): only a token with secrets:host writes or deletes their
// fields; every other caller, the owner included, gets 409 secret_host_provided. A secrets:host token on any other
// connector gets 403. GET reports their fields with source: host and no hint or set_by person.

const msgConnectorAuthForbidden = "Kunci penghubung hanya bisa diatur oleh pemilik atau peran yang diberi izin connector_auth"

const msgSecretHostProvided = "Kunci penghubung ini disediakan oleh Rangka Cloud, jadi tidak bisa diisi atau dihapus dari sini. Tunggu Rangka Cloud mengisinya."

const msgSecretsHostOnly = "Token secrets:host hanya mengatur kunci penghubung yang disediakan host (provided_by: host)."

// mayManageSecrets is the role rule: owner, or a role listed in config.rk connector_auth.
func (s *Server) mayManageSecrets(c *caller) bool {
	if c.actor.Org == "" {
		return false
	}
	allowed := map[string]bool{"owner": true}
	for _, r := range meta.StrList(s.Engine.Reg().SiteConfig("connector_auth")) {
		allowed[r] = true
	}
	for _, r := range c.actor.Roles {
		if allowed[r] {
			return true
		}
	}
	return false
}

// connectorAuthGuard checks the caller and that secrets are configured, and answers when either is refused.
func (s *Server) connectorAuthGuard(w http.ResponseWriter, c *caller, write bool) bool {
	if !s.connectorCallerGuard(w, c, write) {
		return false
	}
	if s.Secrets == nil {
		writeError(w, 501, "secrets_disabled", "secrets are not configured on this kernel")
		return false
	}
	return true
}

// connectorCallerGuard is the caller rule of a secret read or write (§3): the owner or a connector_auth role; never
// the assistant or an OIDC helper; a token writes only with secrets:write or secrets:host. It answers a refusal.
func (s *Server) connectorCallerGuard(w http.ResponseWriter, c *caller, write bool) bool {
	switch c.p.Via {
	case "ai", "oidc": // agents and helpers never reach connector secrets (§3, §4)
		writeError(w, 403, "ai_forbidden", "Zafdoz dan helper tidak bisa membaca atau mengatur kunci penghubung; minta pemilik usaha.")
		return false
	}
	if write && !c.p.Human() && !(c.p.Via == "token" && (c.p.HasScope(auth.ScopeSecretsWrite) || c.p.HasScope(auth.ScopeSecretsHost))) { // an API token needs secrets:write or secrets:host
		writeError(w, 403, "forbidden", msgConnectorAuthForbidden)
		return false
	}
	if !s.mayManageSecrets(c) {
		writeError(w, 403, "forbidden", msgConnectorAuthForbidden)
		return false
	}
	return true
}

func (s *Server) connectorExists(w http.ResponseWriter, name string) bool {
	if s.Engine.Reg().Connectors[name] == nil {
		writeError(w, 404, "not_found", "no connector "+name)
		return false
	}
	return true
}

// hostTokenCaller reports whether the caller is an API token with secrets:host (contract 0063 §2).
func hostTokenCaller(c *caller) bool {
	return c.p.Via == "token" && c.p.HasScope(auth.ScopeSecretsHost)
}

// hostWriteGuard is contract 0063 §2 for PUT and DELETE, after the caller and the connector are known: a host
// connector takes writes only from a secrets:host token (409 secret_host_provided for everyone else), and a
// secrets:host token writes only host connectors (403). source is secrets.ByHost for the host's write.
func (s *Server) hostWriteGuard(w http.ResponseWriter, c *caller, name string) (source string, ok bool) {
	host, hostTok := s.isHostConnector(name), hostTokenCaller(c)
	switch {
	case host && !hostTok:
		writeError(w, 409, "secret_host_provided", msgSecretHostProvided)
		return "", false
	case !host && hostTok:
		writeError(w, 403, "forbidden", msgSecretsHostOnly)
		return "", false
	case host:
		return secrets.ByHost, true
	}
	return "", true
}

func (s *Server) getConnectorAuth(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.connectorAuthGuard(w, c, false) {
		return
	}
	name := r.PathValue("connector")
	if !s.connectorExists(w, name) {
		return
	}
	list, err := s.Secrets.Status(r.Context(), c.actor.Org, name)
	if err != nil {
		fail(w, err)
		return
	}
	var providedBy any
	if s.isHostConnector(name) {
		providedBy = secrets.ByHost
	}
	// the account the keys are for (contract 0082 §5): a secret PUT sends it back as expect_account
	var account any
	if _, binding, _, err := s.Secrets.Account(r.Context(), c.actor.Org, name); err != nil {
		fail(w, err)
		return
	} else if fp := secrets.Fingerprint(binding); fp != "" {
		account = fp
	}
	writeJSON(w, 200, map[string]any{"connector": name, "org": c.actor.Org, "driver": s.Secrets.Driver(),
		"writable": s.Secrets.Writable(), "provided_by": providedBy, "fields": list, "account": account})
}

func (s *Server) putConnectorAuth(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.connectorAuthGuard(w, c, true) {
		return
	}
	name, field := r.PathValue("connector"), r.PathValue("field")
	if !s.connectorExists(w, name) {
		return
	}
	source, ok := s.hostWriteGuard(w, c, name)
	if !ok {
		return
	}
	var body struct {
		Value         *string `json:"value"`
		ExpectAccount string  `json:"expect_account"`
	}
	if err := readJSON(r, &body); err != nil || body.Value == nil {
		writeError(w, 400, "bad_json", `send {"value": "…"}`)
		return
	}
	// a secret of a connector with account hosts says which account it is for: the one GET …/auth showed
	// (contract 0082 §5), so a host changed while the person typed the key never receives it
	_, err := s.Secrets.SetExpect(r.Context(), c.actor.Org, name, field, *body.Value, c.actor.ID, source, body.ExpectAccount)
	if secretsFail(w, err) {
		return
	}
	s.forgetConsent(r, c, name, field)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteConnectorAuth(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.connectorAuthGuard(w, c, true) {
		return
	}
	name, field := r.PathValue("connector"), r.PathValue("field")
	if !s.connectorExists(w, name) {
		return
	}
	source, ok := s.hostWriteGuard(w, c, name)
	if !ok {
		return
	}
	if secretsFail(w, s.Secrets.DeleteFrom(r.Context(), c.actor.Org, name, field, c.actor.ID, source)) {
		return
	}
	s.forgetConsent(r, c, name, field)
	w.WriteHeader(http.StatusNoContent)
}

// secretsFail answers a secrets error; the message never repeats the value.
func secretsFail(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, secrets.ErrReadOnlyDriver):
		writeError(w, 409, "secrets_read_only_driver", "Kunci penghubung di situs ini diatur lewat system.rk connector_auth (driver env, file atau vault), bukan dari sini.")
	case errors.Is(err, secrets.ErrKeyMissing):
		writeError(w, 409, "secrets_key_missing", "Kernel belum punya kunci enkripsi (RANGKA_MASTER_KEY); jalankan rangka keygen lalu mulai ulang.")
	case errors.Is(err, secrets.ErrUnknownField):
		writeError(w, 404, "unknown_field", "Penghubung ini tidak punya field itu.")
	case errors.Is(err, meta.ErrAccountHostInvalid): // contract 0082 §2: the value is a host name, never a secret
		writeError(w, 400, "account_host_invalid", "Alamat akun tidak sah: "+strings.TrimPrefix(err.Error(), "account_host_invalid: "))
	case errors.Is(err, secrets.ErrAccountExpected): // contract 0082 §5: a key says which account it is for
		writeError(w, 428, "account_expected", "Muat ulang kunci penghubung ini lalu simpan lagi: kunci harus menyebut akun yang dituju (expect_account dari GET …/auth).")
	case errors.Is(err, secrets.ErrAccountChanged): // contract 0082 §5: the account changed since the form was read
		writeError(w, 409, "account_host_changed", "Alamat akun penghubung ini berubah sejak halaman dibuka. Periksa alamatnya, lalu isi kuncinya lagi.")
	case errors.Is(err, secrets.ErrAccountHostFirst): // contract 0082 §5
		writeError(w, 409, "account_host_first", "Isi dulu alamat akun penghubung ini, baru kuncinya ("+strings.TrimPrefix(err.Error(), "account_host_first: ")+").")
	case errors.Is(err, secrets.ErrEmptyValue):
		writeError(w, 400, "empty_value", "Nilai tidak boleh kosong; untuk menghapus pakai DELETE.")
	default:
		writeError(w, 500, "internal", "could not store the secret")
	}
	return true
}
