package auth

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// IP allowlist per role (contract 0114 §5): an organisation's owner limits the addresses a role may be used from.

// MaxRangesPerRole is the most entries one role's list holds; MaxRangeLen the longest entry.
const (
	MaxRangesPerRole = 32
	MaxRangeLen      = 64
)

// allowlistTTL is how long one kernel keeps an organisation's list in memory; a change on another instance reaches
// this one within it (the instance that saved it forgets its copy at once).
const allowlistTTL = 5 * time.Second

var prefixBits = regexp.MustCompile(`^[0-9]{1,3}$`)

// ErrBadIPRange refuses an entry that is no address or CIDR range.
type ErrBadIPRange struct{ Entry string }

func (e *ErrBadIPRange) Error() string {
	return fmt.Sprintf("%q bukan alamat IP atau rentang CIDR (contoh: 203.0.113.7 atau 10.0.0.0/8).", e.Entry)
}

// ParseIPRange reads one allowlist entry: an IPv4 or IPv6 address, or a CIDR range. It answers the stored form: an
// address as written (IPv4-mapped IPv6 as IPv4), a range with its host bits masked. Zones, netmasks and anything else
// are *ErrBadIPRange.
func ParseIPRange(entry string) (string, error) {
	s := strings.TrimSpace(entry)
	bad := &ErrBadIPRange{Entry: entry}
	if s == "" || len(s) > MaxRangeLen || strings.Contains(s, "%") {
		return "", bad
	}
	addr, bits, isRange := strings.Cut(s, "/")
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return "", bad
	}
	a = a.Unmap()
	if !isRange {
		return a.String(), nil
	}
	if !prefixBits.MatchString(bits) {
		return "", bad
	}
	n := 0
	fmt.Sscanf(bits, "%d", &n)
	if n > a.BitLen() {
		return "", bad
	}
	p, err := a.Prefix(n)
	if err != nil {
		return "", bad
	}
	return p.String(), nil
}

// NormaliseRanges parses every entry of one role's list, drops duplicates and keeps the order of first appearance.
func NormaliseRanges(entries []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, e := range entries {
		n, err := ParseIPRange(e)
		if err != nil {
			return nil, err
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out, nil
}

// toPrefix reads a stored entry as a prefix (an address is its own /32 or /128).
func toPrefix(s string) (netip.Prefix, bool) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		return p, err == nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, false
	}
	return netip.PrefixFrom(a, a.BitLen()), true
}

// AddressInRanges reports whether ip is inside one of the stored entries.
func AddressInRanges(ranges []string, ip string) bool {
	a, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return false
	}
	a = a.Unmap().WithZone("")
	for _, r := range ranges {
		if p, ok := toPrefix(r); ok && p.Contains(a) {
			return true
		}
	}
	return false
}

// AllowedFor applies the rule of contract 0114 §5.2 to one list: ip must be inside the list of every role of roles
// that has a non-empty one; a role without one has no limit.
func AllowedFor(list map[string][]string, roles []string, ip string) bool {
	for _, r := range roles {
		if rs := list[r]; len(rs) > 0 && !AddressInRanges(rs, ip) {
			return false
		}
	}
	return true
}

// ErrIPNotAllowed refuses a member whose role is limited to other addresses in this organisation (403
// ip_not_allowed). errors.Is(err, ErrUnauthenticated) holds, so a reader that does not know it treats the request as
// having no credential.
type ErrIPNotAllowed struct{ Address string }

func (e *ErrIPNotAllowed) Error() string {
	a := e.Address
	if a == "" {
		a = "tidak diketahui"
	}
	return "Peranmu di usaha ini hanya bisa dipakai dari jaringan yang diizinkan pemilik usaha. Alamatmu sekarang: " + a + "."
}

func (e *ErrIPNotAllowed) Is(target error) bool { return target == ErrUnauthenticated }

// Code is the error code of the answer (MCP's 403 body).
func (e *ErrIPNotAllowed) Code() string { return "ip_not_allowed" }

type allowEntry struct {
	at   time.Time
	list map[string][]string
}

// Allowlist reads an organisation's list (role → stored entries); roles without entries are left out.
func Allowlist(ctx context.Context, q pg.Querier, org string) (map[string][]string, error) {
	res, err := q.Query(pg.WithOrg(ctx, org), "select role, ranges from rk_ip_allowlist where org_id = $1", org)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, row := range res.Rows {
		if rs := textList(row[1]); len(rs) > 0 {
			out[row[0].(string)] = rs
		}
	}
	return out, nil
}

// allowlist is Allowlist through this kernel's short cache.
func (s *Service) allowlist(ctx context.Context, org string) (map[string][]string, error) {
	now := time.Now()
	s.allowMu.Lock()
	if e, ok := s.allowCache[org]; ok && now.Sub(e.at) < allowlistTTL {
		s.allowMu.Unlock()
		return e.list, nil
	}
	s.allowMu.Unlock()
	list, err := Allowlist(ctx, s.DB, org)
	if err != nil {
		return nil, err
	}
	s.allowMu.Lock()
	if s.allowCache == nil {
		s.allowCache = map[string]allowEntry{}
	}
	s.allowCache[org] = allowEntry{at: now, list: list}
	s.allowMu.Unlock()
	return list, nil
}

// ForgetAllowlist drops this kernel's copy of org's list (after a save).
func (s *Service) ForgetAllowlist(org string) {
	s.allowMu.Lock()
	delete(s.allowCache, org)
	s.allowMu.Unlock()
}

// CheckAddress refuses (*ErrIPNotAllowed) a member whose role in u.Org is limited to addresses ip is not in. nil u,
// a user without an organisation and an organisation without a list pass.
func (s *Service) CheckAddress(ctx context.Context, u *User, ip string) error {
	if u == nil || u.Org == "" || len(u.Roles) == 0 {
		return nil
	}
	list, err := s.allowlist(ctx, u.Org)
	if err != nil {
		return err
	}
	if !AllowedFor(list, u.Roles, ip) {
		return &ErrIPNotAllowed{Address: ip}
	}
	return nil
}

// Restricted reports whether a role of u has a list in u.Org (GET /api/v1/me/security network.restricted).
func (s *Service) Restricted(ctx context.Context, u *User) (bool, error) {
	if u == nil || u.Org == "" {
		return false, nil
	}
	list, err := s.allowlist(ctx, u.Org)
	if err != nil {
		return false, err
	}
	for _, r := range u.Roles {
		if len(list[r]) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// ErrAllowlistLocksOut refuses a list that would refuse the owner saving it (409 ip_allowlist_locks_out).
type ErrAllowlistLocksOut struct{ Address, Role string }

func (e *ErrAllowlistLocksOut) Error() string {
	a := e.Address
	if a == "" {
		a = "tidak diketahui"
	}
	return "Alamatmu sekarang (" + a + ") tidak ada di daftar untuk peran " + e.Role + ". Tambahkan dulu supaya kamu tidak terkunci."
}

// ErrUnknownAllowlistRole refuses a role the installed modules and apps do not have (422 unknown_role).
type ErrUnknownAllowlistRole struct{ Role string }

func (e *ErrUnknownAllowlistRole) Error() string {
	return fmt.Sprintf("Peran %q tidak ada di modul dan aplikasi yang terpasang.", e.Role)
}

// ErrTooManyRanges refuses a role's list longer than MaxRangesPerRole (422 too_many_ranges).
var ErrTooManyRanges = fmt.Errorf("Satu peran paling banyak punya %d alamat atau rentang.", MaxRangesPerRole)

// SetAllowlist replaces org's whole list (contract 0114 §5.1). roleOK says whether a role exists. by is the actor
// (the owner's e-mail, or "cli"); self, when not nil, is the person saving it from ip: a list that would refuse them
// is *ErrAllowlistLocksOut. It answers the stored list.
func (s *Service) SetAllowlist(ctx context.Context, org string, roles map[string][]string, roleOK func(string) bool, by string, self *User, ip string) (map[string][]string, error) {
	next := map[string][]string{}
	names := make([]string, 0, len(roles))
	for r := range roles {
		names = append(names, r)
	}
	sort.Strings(names)
	for _, r := range names {
		if roleOK != nil && !roleOK(r) {
			return nil, &ErrUnknownAllowlistRole{Role: r}
		}
		if len(roles[r]) > MaxRangesPerRole {
			return nil, ErrTooManyRanges
		}
		rs, err := NormaliseRanges(roles[r])
		if err != nil {
			return nil, err
		}
		if len(rs) > MaxRangesPerRole {
			return nil, ErrTooManyRanges
		}
		if len(rs) > 0 {
			next[r] = rs
		}
	}
	if self != nil {
		for _, r := range self.Roles {
			if rs := next[r]; len(rs) > 0 && !AddressInRanges(rs, ip) {
				return nil, &ErrAllowlistLocksOut{Address: ip, Role: r}
			}
		}
	}
	ctx = pg.WithOrg(ctx, org)
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Query(ctx, "delete from rk_ip_allowlist where org_id = $1", org); err != nil {
		return nil, err
	}
	for _, r := range names {
		if rs, ok := next[r]; ok {
			if _, err := tx.Query(ctx, "insert into rk_ip_allowlist (org_id, role, ranges, updated_by, updated_at) values ($1, $2, $3, $4, $5)",
				org, r, pg.Array(rs), by, s.now()); err != nil {
				return nil, err
			}
		}
	}
	if err := store.Audit(ctx, tx, org, by, "auth.ip_allowlist_changed", "org/"+org, "IP allowlist changed", map[string]any{"roles": next}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.ForgetAllowlist(org)
	return next, nil
}

// ClearAllowlist removes org's list, or one role's when role is not "" (rangka ip-allowlist clear); it reports how
// many roles lost their list.
func (s *Service) ClearAllowlist(ctx context.Context, org, role, by string) (int, error) {
	ctx = pg.WithOrg(ctx, org)
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	q, args := "delete from rk_ip_allowlist where org_id = $1 returning role", []any{org}
	if role != "" {
		q, args = "delete from rk_ip_allowlist where org_id = $1 and role = $2 returning role", []any{org, role}
	}
	res, err := tx.Query(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	data := map[string]any{"cleared": true}
	if role != "" {
		data["role"] = role
	}
	if err := store.Audit(ctx, tx, org, by, "auth.ip_allowlist_changed", "org/"+org, "IP allowlist cleared", data); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	s.ForgetAllowlist(org)
	return len(res.Rows), nil
}

// textList reads a text[] column.
func textList(v any) []string {
	out := []string{}
	switch a := v.(type) {
	case []any:
		for _, x := range a {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	case []string:
		out = append(out, a...)
	}
	return out
}
