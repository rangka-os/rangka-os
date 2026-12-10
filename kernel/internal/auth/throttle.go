package auth

import (
	"context"
	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Login protection (contract 0099 §3). Every try at a password or a second-step code is counted under up to three
// keys made from what the caller typed, never from whether the account exists, in rk_auth_throttle (Postgres, so the
// counts hold across replicas and restarts):
//
//   - pair (account + client address): after pairDelayAfter failures the next try waits 1, 2, 4 … pairDelayMax
//     seconds; failure pairLockAfter locks the pair.
//   - address: failure addressLockAfter within addressWindow, across any accounts, locks the address.
//   - account: failure accountLockAfter locks the account. A failure counts here only while its pair has not locked
//     in the last lockMemory, so one address cannot reach the account lock: that takes a spread attack.
//
// A lock lasts lockBase, doubling with each further lock of the key (at most lockMax); a key forgets its locks
// lockMemory after the last one. A try reserves its place (adds its failure) before the password is compared and a
// right answer gives it back, so parallel tries cannot pass a limit.
const (
	pairDelayAfter   = 3
	pairDelayMax     = 60 * time.Second
	pairLockAfter    = 5
	addressLockAfter = 30
	addressWindow    = 15 * time.Minute
	accountLockAfter = 10
	failMemory       = 24 * time.Hour
	lockBase         = 15 * time.Minute
	lockMax          = 4 * time.Hour
	lockMemory       = 24 * time.Hour
)

// TooManyAttemptsMessage is the one answer for a try any key refuses (contract 0099 §4).
const TooManyAttemptsMessage = "Terlalu banyak percobaan masuk. Coba lagi dalam beberapa menit."

// ErrTooManyAttempts is a try refused by the throttle; RetryAfter is when the refusing key lets the next one in.
type ErrTooManyAttempts struct{ RetryAfter time.Duration }

func (e *ErrTooManyAttempts) Error() string { return TooManyAttemptsMessage }

// RetrySeconds is RetryAfter in whole seconds, at least 1, for a Retry-After header.
func (e *ErrTooManyAttempts) RetrySeconds() int {
	s := int((e.RetryAfter + time.Second - 1) / time.Second)
	if s < 1 {
		return 1
	}
	return s
}

// knownLockAfter wrong tries carrying one rk_known (its account and generation) end its passing of locks.
const knownLockAfter = 5

const (
	keyKnown   = "known"
	keyPair    = "pair"
	keyAddress = "address"
	keyAccount = "account"
)

// emailKey is the hashed account part of a key: sha256 of the trimmed, lower-cased email.
func emailKey(email string) string { return HashToken(strings.ToLower(strings.TrimSpace(email))) }

// AddressKey is the address part of a key: an IPv4 address as is, an IPv6 address by its /64, anything else as given.
func AddressKey(ip string) string {
	a, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return strings.TrimSpace(ip)
	}
	a = a.Unmap()
	if a.Is4() {
		return a.String()
	}
	p, _ := a.Prefix(64)
	return p.String()
}

// attempt is one try: the typed email, the client address ("" = an internal call, counted on the account key only)
// and whether it comes from a known browser of that account (it passes the locks of all three keys, not the pair's
// delays).
type attempt struct {
	email, ip string
	known     bool
	knownKey  string // k:<user id>:<known_gen>: the known browser's own failures (contract 0099 §3)
	// addressOnly counts on the address key alone: a passkey sign-in names no account before it verifies (contract
	// 0127 §4), and nobody guesses a passkey, so its failures never lock an account
	addressOnly bool
}

type throttleKey struct{ key, kind string }

// keys lists the attempt's keys in the order they are locked: address, pair, account.
func (a attempt) keys() []throttleKey {
	if a.addressOnly {
		if a.ip == "" {
			return nil
		}
		return []throttleKey{{"i:" + AddressKey(a.ip), keyAddress}}
	}
	e := emailKey(a.email)
	out := []throttleKey{}
	if a.ip != "" {
		addr := AddressKey(a.ip)
		out = append(out, throttleKey{"i:" + addr, keyAddress}, throttleKey{"p:" + e + "|" + addr, keyPair})
	}
	return append(out, throttleKey{"a:" + e, keyAccount})
}

// reservation is what reserve took: the keys it counted, and which of them it locked.
type reservation struct {
	att    attempt
	taken  []takenKey
	refund bool
}

type takenKey struct {
	throttleKey
	lockedUntil *time.Time // the lock this try set, nil when it set none
	locks       int
}

type throttleRow struct {
	fails        int64
	lastFail     *time.Time
	lockedUntil  *time.Time
	locks        int64
	lastLock     *time.Time
	failMemoryOf time.Duration
}

func lockAfter(kind string) int64 {
	switch kind {
	case keyPair:
		return pairLockAfter
	case keyAddress:
		return addressLockAfter
	}
	return accountLockAfter
}

// lockFor is the length of a key's next lock after `locks` earlier ones: lockBase doubled each time, at most lockMax.
func lockFor(locks int64) time.Duration {
	d := lockBase
	for i := int64(0); i < locks && d < lockMax; i++ {
		d *= 2
	}
	if d > lockMax {
		d = lockMax
	}
	return d
}

// pairDelay is how long a pair waits after `fails` failures in a row: 0 before pairDelayAfter, then 1 s doubling to
// pairDelayMax.
func pairDelay(fails int64) time.Duration {
	if fails < pairDelayAfter {
		return 0
	}
	d := time.Second
	for i := int64(pairDelayAfter); i < fails && d < pairDelayMax; i++ {
		d *= 2
	}
	if d > pairDelayMax {
		d = pairDelayMax
	}
	return d
}

// normalise applies what time forgets: an ended lock starts the count again, old failures and old locks are dropped.
func (r *throttleRow) normalise(now time.Time) {
	if r.lockedUntil != nil && !r.lockedUntil.After(now) {
		r.lockedUntil, r.fails = nil, 0
	}
	if r.lockedUntil == nil && r.lastLock != nil && now.Sub(*r.lastLock) > lockMemory {
		r.locks = 0
	}
	if r.lastFail != nil && now.Sub(*r.lastFail) > r.failMemoryOf {
		r.fails = 0
	}
}

func readThrottle(ctx context.Context, q pg.Querier, key string, forUpdate bool) (*throttleRow, error) {
	sql := "select fails, last_fail_at, locked_until, locks, last_lock_at from rk_auth_throttle where key = $1"
	if forUpdate {
		sql += " for update"
	}
	res, err := q.Query(ctx, sql, key)
	if err != nil {
		return nil, err
	}
	r := &throttleRow{failMemoryOf: failMemory}
	switch {
	case strings.HasPrefix(key, "i:"):
		r.failMemoryOf = addressWindow
	case strings.HasPrefix(key, "m:"):
		r.failMemoryOf = mailWindow
	}
	if len(res.Rows) == 0 {
		return r, nil
	}
	row := res.Rows[0]
	r.fails, r.lastFail, r.lockedUntil, r.locks, r.lastLock = toInt64(row[0]), timePtr(row[1]), timePtr(row[2]), toInt64(row[3]), timePtr(row[4])
	return r, nil
}

// reserve checks the attempt's keys and adds its failure to each, in one transaction with the rows locked in a fixed
// order. A key that is locked, or a pair still in its delay, refuses the try with *ErrTooManyAttempts and nothing is
// counted. The failure that reaches a key's threshold sets its lock at once.
func (s *Service) reserve(ctx context.Context, a attempt) (*reservation, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	now := s.now()
	res := &reservation{att: a}
	pairLocked := false
	// a known browser's tries count on their own key first: after knownLockAfter wrong ones the cookie stops passing
	// locks until a full sign-in clears it, so a stolen rk_known buys only that many guesses past the locks
	bypass := false
	if a.known && a.knownKey != "" {
		if _, err := tx.Query(ctx, "insert into rk_auth_throttle (key) values ($1) on conflict (key) do nothing", a.knownKey); err != nil {
			return nil, err
		}
		r, err := readThrottle(ctx, tx, a.knownKey, true)
		if err != nil {
			return nil, err
		}
		r.normalise(now)
		bypass = r.lockedUntil == nil
		t := takenKey{throttleKey: throttleKey{a.knownKey, keyKnown}}
		r.fails++
		r.lastFail = &now
		if r.fails >= knownLockAfter && r.lockedUntil == nil {
			until := now.Add(lockFor(r.locks))
			r.lockedUntil, r.lastLock = &until, &now
			r.locks++
			t.lockedUntil, t.locks = &until, int(r.locks)
		}
		if _, err := tx.Query(ctx, `update rk_auth_throttle set fails = $2, last_fail_at = $3, locked_until = $4, locks = $5, last_lock_at = $6
			where key = $1`, a.knownKey, r.fails, tsArg(r.lastFail), tsArg(r.lockedUntil), r.locks, tsArg(r.lastLock)); err != nil {
			return nil, err
		}
		res.taken = append(res.taken, t)
	}
	for _, k := range a.keys() {
		if _, err := tx.Query(ctx, "insert into rk_auth_throttle (key) values ($1) on conflict (key) do nothing", k.key); err != nil {
			return nil, err
		}
		r, err := readThrottle(ctx, tx, k.key, true)
		if err != nil {
			return nil, err
		}
		r.normalise(now)
		// a known browser of the typed account passes every lock (contract 0099 §3), not the pair's delays (at most
		// pairDelayMax): a stolen cookie buys no fast guessing. Its failures still count.
		if r.lockedUntil != nil && !bypass {
			return nil, &ErrTooManyAttempts{RetryAfter: r.lockedUntil.Sub(now)}
		}
		if k.kind == keyPair && r.lastFail != nil {
			if wait := r.lastFail.Add(pairDelay(r.fails)); wait.After(now) {
				return nil, &ErrTooManyAttempts{RetryAfter: wait.Sub(now)}
			}
		}
		if k.kind == keyPair {
			pairLocked = r.locks > 0
		}
		if k.kind == keyAccount && pairLocked {
			continue // a pair that has locked no longer adds to the account (one address cannot lock the account)
		}
		t := takenKey{throttleKey: k}
		r.fails++
		r.lastFail = &now
		if r.fails >= lockAfter(k.kind) && r.lockedUntil == nil {
			until := now.Add(lockFor(r.locks))
			r.lockedUntil, r.lastLock = &until, &now
			r.locks++
			t.lockedUntil, t.locks = &until, int(r.locks)
		}
		if _, err := tx.Query(ctx, `update rk_auth_throttle set fails = $2, last_fail_at = $3, locked_until = $4, locks = $5, last_lock_at = $6
			where key = $1`, k.key, r.fails, tsArg(r.lastFail), tsArg(r.lockedUntil), r.locks, tsArg(r.lastLock)); err != nil {
			return nil, err
		}
		res.taken = append(res.taken, t)
	}
	return res, tx.Commit(ctx)
}

// tsArg passes a *time.Time to a query: nil as SQL null.
func tsArg(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}

// giveBack returns a reservation's places: the try was right. A lock it set is lifted when it is still the same lock.
func (s *Service) giveBack(ctx context.Context, res *reservation) error {
	if res == nil {
		return nil
	}
	for _, t := range res.taken {
		if _, err := s.DB.Query(ctx, "update rk_auth_throttle set fails = greatest(fails - 1, 0) where key = $1", t.key); err != nil {
			return err
		}
		if t.lockedUntil != nil {
			if _, err := s.DB.Query(ctx, `update rk_auth_throttle set locked_until = null, locks = greatest(locks - 1, 0)
				where key = $1 and locked_until = $2`, t.key, *t.lockedUntil); err != nil {
				return err
			}
		}
	}
	return nil
}

// clearThrottle forgets the pair, account and known-browser keys of a full sign-in (never the address key: one good
// account behind an address must not wipe a spray from it).
func (s *Service) clearThrottle(ctx context.Context, a attempt) error {
	if a.knownKey != "" {
		if _, err := s.DB.Query(ctx, "delete from rk_auth_throttle where key = $1", a.knownKey); err != nil {
			return err
		}
	}
	for _, k := range a.keys() {
		if k.kind == keyAddress {
			continue
		}
		if _, err := s.DB.Query(ctx, "delete from rk_auth_throttle where key = $1", k.key); err != nil {
			return err
		}
	}
	return nil
}

// failed settles a wrong answer: the places stay counted, and each lock this try set is audited; the lock of an
// existing account's pair or account key also tells the person (contract 0099 §5), after the answer.
func (s *Service) failed(ctx context.Context, res *reservation) {
	if res == nil {
		return
	}
	email := strings.ToLower(strings.TrimSpace(res.att.email))
	notify := false
	for _, t := range res.taken {
		if t.lockedUntil == nil {
			continue
		}
		until := t.lockedUntil.UTC().Format(time.RFC3339)
		switch t.kind {
		case keyAddress:
			store.Audit(ctx, s.DB, "", "system", "auth.ip_locked", "address/"+AddressKey(res.att.ip), "too many failed sign-ins from this address",
				map[string]any{"address": AddressKey(res.att.ip), "until": until})
		default:
			store.Audit(ctx, s.DB, "", "system", "auth.locked", "user/"+email, "too many failed sign-ins: locked for now",
				map[string]any{"key": t.kind, "until": until, "locks": t.locks})
			notify = true
		}
	}
	if notify && s.Notify != nil {
		ctx := context.WithoutCancel(ctx)
		go func() {
			res, err := s.DB.Query(ctx, "select id from rk_users where email = $1", email)
			if err != nil || len(res.Rows) == 0 {
				return // an unknown email: nobody to tell
			}
			uid := res.Rows[0][0].(int64)
			s.Notify(ctx, Notice{UserID: uid, Kind: "kernel.auth.locked", ID: "kernel.auth.locked:" + strconv.FormatInt(uid, 10) + ":" + strconv.FormatInt(s.now().Unix()/3600, 10),
				Title: "Akunmu dikunci sementara",
				Text:  "Ada beberapa percobaan masuk yang gagal ke akunmu. Kalau itu bukan kamu, ganti kata sandimu dan aktifkan verifikasi dua langkah.",
				Local: fixedNotice("Akunmu dikunci sementara", "Ada beberapa percobaan masuk yang gagal ke akunmu. Kalau itu bukan kamu, ganti kata sandimu dan aktifkan verifikasi dua langkah.", nil)})
		}()
	}
}

// Notice is a kernel notice about one account, sent to that person in every organisation they belong to (contract
// 0066; kinds kernel.auth.locked and kernel.auth.two_factor_reset).
type Notice struct {
	UserID            int64
	Kind, ID          string
	Title, Text, Link string
	// Owners sends it instead to the other owners of every organisation where UserID is an owner.
	Owners bool
	// Local writes Title and Text in a reader's language and time zone (contract 0125 §3); nil keeps them for everyone.
	Local func(locale.Locale) (title, text string)
}

// fixedNotice is the Local of a notice whose words are kernel strings with {name} arguments (locale.T).
func fixedNotice(title, text string, args map[string]string) func(locale.Locale) (string, string) {
	return func(l locale.Locale) (string, string) {
		return locale.T(l.Language(), title, args), locale.T(l.Language(), text, args)
	}
}

// UnlockAccount clears the account key and every pair key of email (owner unlock, rangka user unlock); it reports
// whether anything was locked.
func UnlockAccount(ctx context.Context, q pg.Querier, email string, now time.Time) (bool, error) {
	e := emailKey(email)
	res, err := q.Query(ctx, "delete from rk_auth_throttle where key = $1 or key like $2 returning locked_until", "a:"+e, "p:"+e+"|%")
	if err != nil {
		return false, err
	}
	was := false
	for _, r := range res.Rows {
		if t := timePtr(r[0]); t != nil && t.After(now) {
			was = true
		}
	}
	return was, nil
}

// UnlockAddress clears the address key of ip (rangka user unlock --ip).
func UnlockAddress(ctx context.Context, q pg.Querier, ip string) error {
	_, err := q.Query(ctx, "delete from rk_auth_throttle where key = $1", "i:"+AddressKey(ip))
	return err
}

// AccountLocked reports whether the account key of email is locked at now (the members list's locked).
func AccountLocked(ctx context.Context, q pg.Querier, email string, now time.Time) (bool, error) {
	res, err := q.Query(ctx, "select 1 from rk_auth_throttle where (key = $1 or key like $2) and locked_until > $3 limit 1",
		"a:"+emailKey(email), "p:"+emailKey(email)+"|%", now)
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}

// LockedEmails is AccountLocked for many: the subset of emails with a locked account or pair key at now.
func LockedEmails(ctx context.Context, q pg.Querier, emails []string, now time.Time) (map[string]bool, error) {
	out := map[string]bool{}
	if len(emails) == 0 {
		return out, nil
	}
	byKey := map[string]string{}
	keys := []string{}
	for _, e := range emails {
		h := emailKey(e)
		byKey[h] = e
		keys = append(keys, h)
	}
	res, err := q.Query(ctx, `select distinct split_part(substr(key, 3), '|', 1) from rk_auth_throttle
		where (key like 'a:%' or key like 'p:%') and locked_until > $2 and split_part(substr(key, 3), '|', 1) = any($1)`, pg.Array(keys), now)
	if err != nil {
		return nil, err
	}
	for _, r := range res.Rows {
		if e, ok := byKey[r[0].(string)]; ok {
			out[e] = true
		}
	}
	return out, nil
}

// ThrottleMaxRows bounds rk_auth_throttle: IPv6 gives an attacker as many /64 address keys as their bandwidth allows.
const ThrottleMaxRows = 100000

// PruneThrottle drops keys untouched for two days and, past ThrottleMaxRows, evicts in this order: address and pair
// keys (those without recent lock memory first), then other keys with at most one failure and no lock memory, least
// recently touched first. A key locked now, and an account (or known-browser, mail) key with two or more failures or
// with a lock in the last lockMemory, is never evicted: a flood of junk rows must not reset a real count or the
// doubling of its locks (rangka serve, every minute).
func PruneThrottle(ctx context.Context, q pg.Querier, now time.Time) error {
	if _, err := q.Query(ctx, `delete from rk_auth_throttle where (locked_until is null or locked_until < $1)
		and coalesce(greatest(last_fail_at, last_lock_at), '-infinity') < $1`, now.Add(-48*time.Hour)); err != nil {
		return err
	}
	_, err := q.Query(ctx, `delete from rk_auth_throttle where key in (
		select key from rk_auth_throttle
		where (locked_until is null or locked_until <= $1)
			and (key like 'i:%' or key like 'p:%' or (fails <= 1 and (locks = 0 or last_lock_at is null or last_lock_at < $3)))
		order by case when key like 'i:%' or key like 'p:%' then 0 else 1 end,
			case when locks > 0 and last_lock_at >= $3 then 1 else 0 end,
			coalesce(greatest(last_fail_at, last_lock_at), '-infinity')
		limit greatest((select count(*) from rk_auth_throttle) - $2, 0))`, now, ThrottleMaxRows, now.Add(-lockMemory))
	return err
}
