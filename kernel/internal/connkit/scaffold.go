// Package connkit is the connector SDK behind `rangka connector new | test | pack` (contract 0089): a scaffold that
// validates, a fixture checker that evaluates through the kernel's own bindings and CEL, and a deterministic archive.
package connkit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// NewOptions are the choices of `rangka connector new`.
type NewOptions struct {
	Auth     string // token (default), oauth2, basic, hmac or none
	Category string // catalogue group (default other)
	Vendor   string // the vendor's name (default: the connector name in title case)
}

// Auths are the auth types a scaffold can start from (schema 0.5 auth.type).
var Auths = []string{"token", "oauth2", "basic", "hmac", "none"}

// Categories are the catalogue groups (schema 0.5 catalogue_category).
var Categories = []string{"sales", "purchasing", "stock", "finance", "tax", "people", "operations", "messaging", "payments", "marketplace", "other"}

// reserved are names a connector folder may not take: Windows device names, and words of the CLI and its layout.
var reserved = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range []string{"con", "aux", "nul", "prn", "clock", "test", "tests", "new", "pack", "help", "import_openapi",
		"connector", "connectors", "fixtures", "docs", "rangka", "kernel"} {
		m[n] = true
	}
	for i := 1; i <= 9; i++ {
		m[fmt.Sprintf("com%d", i)], m[fmt.Sprintf("lpt%d", i)] = true, true
	}
	return m
}()

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// ErrExists is returned when the scaffold's folder already holds files: nothing is overwritten.
var ErrExists = errors.New("folder exists and is not empty")

// Scaffold returns the files of a new connector, by path relative to its folder.
func Scaffold(name string, o NewOptions) (map[string]string, error) {
	if !nameRe.MatchString(name) || strings.Contains(name, "__") || strings.HasSuffix(name, "_") {
		return nil, fmt.Errorf("name %q: use lower case letters, digits and single underscores, starting with a letter, at most 40 characters", name)
	}
	if reserved[name] {
		return nil, fmt.Errorf("name %q is reserved (a device name on Windows, or a word of the CLI): pick another", name)
	}
	if o.Auth == "" {
		o.Auth = "token"
	}
	if !contains(Auths, o.Auth) {
		return nil, fmt.Errorf("--auth %q: use %s", o.Auth, strings.Join(Auths, ", "))
	}
	if o.Category == "" {
		o.Category = "other"
	}
	if !contains(Categories, o.Category) {
		return nil, fmt.Errorf("--category %q: use %s", o.Category, strings.Join(Categories, ", "))
	}
	if o.Vendor == "" {
		o.Vendor = title(strings.TrimPrefix(name, "x_"))
	}
	if strings.ContainsAny(o.Vendor, "\n\r'\"{}[]#:") {
		return nil, fmt.Errorf("--vendor %q: plain text only", o.Vendor)
	}
	s := scaffoldParts(name, o)
	files := map[string]string{
		"connector.rk":                    s.connector(),
		"README.md":                       s.readme(),
		"fixtures/" + s.trigger + ".json": s.triggerFixture(),
		"fixtures/get_item.json":          getItemFixture,
		"fixtures/expect.json":            s.expect(),
	}
	if o.Auth == "none" {
		files["fixtures/list_items.json"] = listItemsFixture
	}
	return files, nil
}

// WriteScaffold writes the files under dir, which must not exist or be empty.
func WriteScaffold(dir string, files map[string]string) error {
	if ents, err := os.ReadDir(dir); err == nil && len(ents) > 0 {
		return fmt.Errorf("%s: %w", dir, ErrExists)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, p := range sortedKeys(files) {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(files[p]), 0o644); err != nil {
			return err
		}
	}
	return nil
}

type parts struct {
	name    string
	o       NewOptions
	trigger string
}

func scaffoldParts(name string, o NewOptions) parts {
	p := parts{name: name, o: o, trigger: "item_changed"}
	if o.Auth == "none" {
		p.trigger = "item_listed"
	}
	return p
}

func (p parts) authBlock() string {
	hook := `    - name: webhook_secret
      label: {id: Secret webhook}
      secret: true
      required: true
      help: {id: 'Rahasia yang sama dengan yang diisi di pengaturan webhook vendor'}
`
	switch p.o.Auth {
	case "oauth2":
		return `auth:
  type: oauth2
  # where the kernel refreshes the access token with refresh_token, client_id and client_secret (contract 0017 §8);
  # its host is in hosts:
  token_url: https://api.example.com/oauth/token
  fields:
    - name: client_id
      label: {id: Client ID}
      required: true
      help: {id: 'Dari halaman aplikasi di dasbor vendor'}
    - name: client_secret
      label: {id: Client secret}
      secret: true
      required: true
    # the kernel sends access_token as a Bearer header itself; the owner pastes the first access and refresh token
    - name: access_token
      label: {id: Access token}
      secret: true
    - name: refresh_token
      label: {id: Refresh token}
      secret: true
` + hook
	case "basic":
		return `auth:
  # Basic: the kernel sends the first secret field as the user name with an empty password
  type: basic
  fields:
    - name: api_key
      label: {id: API key}
      secret: true
      required: true
      help: {id: 'Di mana pemilik usaha menemukan kunci ini di dasbor vendor'}
` + hook
	case "hmac":
		return `auth:
  # every request is signed with an HMAC over these lines (contract 0002, refinement of 11 Nov 2026)
  type: hmac
  fields:
    - name: client_id
      label: {id: Client ID}
      required: true
      help: {id: 'Dari dasbor vendor'}
    - name: secret_key
      label: {id: Secret key}
      secret: true
      required: true
` + hook + `  sign:
    alg: hmac-sha256
    key: secret_key
    encoding: base64
    header: Signature
    headers: {Client-Id: '{auth.client_id}', Request-Id: '{request.id}', Request-Timestamp: '{request.timestamp}'}
    lines:
      - 'Client-Id:{auth.client_id}'
      - 'Request-Id:{request.id}'
      - 'Request-Timestamp:{request.timestamp}'
      - 'Request-Target:{request.target}'
      - 'Digest:{request.digest}'
`
	case "none":
		return `auth:
  # no keys: a public API. A webhook needs a secret to be verified, so this scaffold polls instead
  type: none
`
	}
	return `auth:
  type: token
  fields:
    - name: api_key
      label: {id: API key}
      secret: true
      required: true
      help: {id: 'Di mana pemilik usaha menemukan kunci ini di dasbor vendor'}
` + hook
}

// authHeader is the Authorization header line of the example action ("" when the kernel adds it, or there is none).
func (p parts) authHeader() string {
	if p.o.Auth == "token" {
		return "      headers: {Authorization: 'Bearer {auth.api_key}'}\n"
	}
	return ""
}

func (p parts) triggerBlock() string {
	if p.o.Auth == "none" {
		return `triggers:
  # Example trigger: every 15 minutes the kernel sends list_items with input (CEL over cursor and settings), turns
  # each item of the answer into an event (for_each, emit) and drops what it has seen (contract 0002 §A.1)
  - name: item_listed
    label: {id: Item baru atau berubah}
    via: poll
    every: 15m
    action: list_items
    input: {updated_since: cursor}
    cursor: "size(items) > 0 ? items[size(items) - 1].updated_at : null"
    for_each: items[]
    emit:
      item_ref: item.id
      status: item.status
      updated_at: item.updated_at
`
	}
	return `triggers:
  # Example trigger: the vendor POSTs JSON to /hooks/<org>/` + p.name + `/item_changed. The kernel checks the HMAC-SHA256
  # of the raw body in X-Example-Signature against webhook_secret and refuses the call otherwise (contract 0002 §A.1).
  # emit: name → CEL over the body's fields; a flow reads event.<name>
  - name: item_changed
    label: {id: Item berubah}
    via: webhook
    verify:
      signature: {header: X-Example-Signature, alg: hmac-sha256, key: webhook_secret}
    emit:
      item_ref: data.id
      status: data.status
      done: "data.status == 'done'"
      note: "'note' in data ? data.note : null"
`
}

func (p parts) actionsBlock() string {
	out := `actions:
  # Example action: GET one item. URL, headers, query and body take {input.x}, {auth.x} and {settings.x}; a value
  # that is empty leaves its query key or body field out. output: name → CEL over the answer (response is all of it)
  - name: get_item
    label: {id: Ambil item}
    request:
      method: GET
      url: https://api.example.com/v1/items/{input.item_id}
` + p.authHeader() + `    input:
      - {name: item_id, type: data, required: true}
    output: {item_ref: data.id, status: data.status, updated_at: data.updated_at}
    retry: {max: 3, backoff: exponential, on: [429, 500, 502, 503]}
`
	if p.o.Auth == "none" {
		out += `  # the poll trigger's action
  - name: list_items
    label: {id: Daftar item}
    request:
      method: GET
      url: https://api.example.com/v1/items
      query: {updated_since: '{input.updated_since}'}
    input:
      - {name: updated_since, type: datetime}
    output: {items: data}
    retry: {max: 3, backoff: exponential, on: [429, 500, 502, 503]}
`
	}
	return out
}

func (p parts) connector() string {
	return `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
# ` + p.name + `: made with rangka connector new (contract 0089). Replace every example below with the vendor's API, the
# fixtures with payloads from its documentation, then run: rangka connector test ` + p.name + `
# Docs: write the pages of the API reference you used here, and under Sources in README.md
name: ` + p.name + `
label: {id: ` + p.o.Vendor + `}
summary:
  id: Satu kalimat untuk katalog tentang apa yang dilakukan penghubung ini.
  en: One sentence for the catalogue on what this connector does.
category: ` + p.o.Category + `
version: 0.1.0
vendor: ` + p.o.Vendor + `
docs: https://api.example.com/docs
# every host a request carrying a secret may reach: https only (contract 0017 §5)
hosts: [api.example.com]
` + p.authBlock() + p.triggerBlock() + p.actionsBlock() + p.source()
}

// source is the provenance a company connector carries (contract 0062 §5).
func (p parts) source() string {
	if !strings.HasPrefix(p.name, "x_") {
		return ""
	}
	return `experimental:
  # where this connector was written from: kind openapi, docs or owner_file, the URL, and the day it was read
  source: {kind: docs, url: 'https://api.example.com/docs', fetched_at: '2026-01-01'}
`
}

func (p parts) readme() string {
	hook := "## Webhook\n\nRegister `/hooks/<org>/" + p.name + "/item_changed` in the vendor's dashboard, with the same secret as\n" +
		"`webhook_secret`. The kernel checks the HMAC-SHA256 of the body in `X-Example-Signature` and refuses anything else.\n" +
		"Write here what the vendor sends, how often it retries, and which field is stable per event.\n"
	if p.o.Auth == "none" {
		hook = "## Webhook\n\nNone: `item_listed` polls `list_items` every 15 minutes. Write here why (the vendor has no webhook, or\n" +
			"no way to sign one) and how far back a poll reads.\n"
	}
	return "# " + p.name + ": " + p.o.Vendor + "\n\n" +
		"Status: **Spec**, checked against synthetic fixtures only (`rangka connector test " + p.name + "`). No account used.\n\n" +
		"## What it covers\n\n" +
		"| | Name | " + p.o.Vendor + " API |\n| --- | --- | --- |\n" +
		"| Trigger | `" + p.trigger + "` | " + map[bool]string{true: "`GET /v1/items` (poll)", false: "the item webhook"}[p.o.Auth == "none"] + " |\n" +
		"| Action | `get_item {item_id}` | `GET https://api.example.com/v1/items/{id}` |\n\n" +
		"## Setup\n\n" +
		"1. Where the owner finds each key in the vendor's dashboard, and which auth field it goes in.\n" +
		"2. Sandbox or production, and how to tell them apart.\n\n" +
		hook + "\n" +
		"## Needs from the kernel\n\n" +
		"- Nothing yet. List here anything the vendor needs that the kernel cannot do, with the action it blocks.\n\n" +
		"## Sources\n\n" +
		"- https://api.example.com/docs (the pages of the API reference this connector is written from)\n"
}

func (p parts) triggerFixture() string {
	if p.o.Auth == "none" {
		return `{
  "item": {"id": "itm_1001", "status": "open", "updated_at": "2026-11-20T08:00:00Z"}
}
`
	}
	return `{
  "event": "item.updated",
  "data": {"id": "itm_1001", "status": "done", "note": "Dikirim ulang"}
}
`
}

func (p parts) expect() string {
	if p.o.Auth == "none" {
		return `{
  "item_listed.json": {"item_ref": "itm_1001", "status": "open", "updated_at": "2026-11-20T08:00:00Z"},
  "get_item.json": {"item_ref": "itm_1001", "status": "done", "updated_at": "2026-11-20T08:00:00Z"},
  "list_items.json": {"items": [{"id": "itm_1001", "status": "open", "updated_at": "2026-11-20T08:00:00Z"}]}
}
`
	}
	return `{
  "item_changed.json": {"item_ref": "itm_1001", "status": "done", "done": true, "note": "Dikirim ulang"},
  "get_item.json": {"item_ref": "itm_1001", "status": "done", "updated_at": "2026-11-20T08:00:00Z"}
}
`
}

const getItemFixture = `{
  "data": {"id": "itm_1001", "status": "done", "updated_at": "2026-11-20T08:00:00Z"}
}
`

const listItemsFixture = `{
  "data": [{"id": "itm_1001", "status": "open", "updated_at": "2026-11-20T08:00:00Z"}]
}
`

func title(s string) string {
	parts := strings.Split(s, "_")
	for i, x := range parts {
		if x != "" {
			parts[i] = strings.ToUpper(x[:1]) + x[1:]
		}
	}
	return strings.Join(parts, " ")
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
