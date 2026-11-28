package auth

import (
	"context"
	"errors"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Sign-in links (contract 0056 §4): an owner adds a person in Pengaturan → Tim; a new account gets a link, shown once,
// valid SigninLinkTTL and usable once, with which the person sets a password and signs in.

// SigninLinkTTL is how long a sign-in link stays valid.
const SigninLinkTTL = 72 * time.Hour

// SessionLink is rk_sessions.method for a session opened with a sign-in link.
const SessionLink = "link"

var (
	// ErrLinkInvalid covers an unknown, used or expired link, the link of a person no longer a member there, and
	// the link of an account that has a password, an identity link or a membership in another organisation.
	ErrLinkInvalid = errors.New("Tautan masuk ini tidak berlaku. Minta tautan baru ke pemilik usaha.")
	// ErrWeakPassword is a password the policy refuses for its length (contract 0099 §1); the error itself is a
	// *WeakPasswordError that names the minimum.
	ErrWeakPassword = errors.New("Kata sandi terlalu pendek.")
)

// CreateSigninLink stores a new link for userID in org, inside the caller's transaction, and returns the token
// (32 random bytes, base64url). Only its sha256 is stored.
func (s *Service) CreateSigninLink(ctx context.Context, q pg.Querier, userID int64, org, createdBy string) (string, error) {
	tok := RandomToken("", 32)
	_, err := q.Query(ctx, "insert into rk_signin_links (token_hash, user_id, org_id, created_by, created_at, expires_at) values ($1, $2, $3, $4, $5, $6)",
		HashToken(tok), userID, org, createdBy, s.now(), s.now().Add(SigninLinkTTL))
	return tok, err
}

// DropSigninLinks ends the unused links of userID in org (the person was removed there).
func DropSigninLinks(ctx context.Context, q pg.Querier, userID int64, org string) error {
	_, err := q.Query(ctx, "delete from rk_signin_links where user_id = $1 and org_id = $2 and used_at is null", userID, org)
	return err
}

// dropUnusedLinks ends every unused link of userID, in every organisation (the account has a way in).
func dropUnusedLinks(ctx context.Context, q pg.Querier, userID int64) error {
	_, err := q.Query(ctx, "delete from rk_signin_links where user_id = $1 and used_at is null", userID)
	return err
}

// UseSigninLink sets the password of the link's account, marks the link used and opens a session in the link's
// organisation through openSignIn (contract 0100 §2): a full session (openSession, so the first sign-in turns the
// member record active), or a pending one that must enrol first when the person must use two-factor. A refusal
// writes nothing: ErrLinkInvalid, *WeakPasswordError (errors.Is ErrWeakPassword), ErrBreachedPassword, or
// *ErrPasswordDisabled when auth.password does not let this member sign in with a password. The password policy
// (contract 0099 §1) is checked before the link is taken, so a breach lookup never holds its rows.
func (s *Service) UseSigninLink(ctx context.Context, token, password, ip string) (*SignInResult, error) {
	if token == "" {
		return nil, ErrLinkInvalid
	}
	h := HashToken(token)
	if res, err := s.DB.Query(ctx, "select 1 from rk_signin_links where token_hash = $1 and used_at is null and expires_at > $2", h, s.now()); err != nil {
		return nil, err
	} else if len(res.Rows) == 0 {
		return nil, ErrLinkInvalid
	}
	if err := s.CheckNewPassword(ctx, password); err != nil {
		return nil, err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	res, err := tx.Query(ctx, "select user_id, org_id from rk_signin_links where token_hash = $1 and used_at is null and expires_at > $2 for update",
		h, s.now())
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrLinkInvalid
	}
	uid, org := res.Rows[0][0].(int64), res.Rows[0][1].(string)
	// the link sets only the first password of an account this organisation alone holds: an account that has a
	// password or an identity link already has a way in, and one another organisation holds is not this owner's
	// to open (the owner who saw the token would reach that organisation)
	if res, err = tx.Query(ctx, "select password_hash is null from rk_users where id = $1 for update", uid); err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 || !res.Rows[0][0].(bool) {
		return nil, ErrLinkInvalid
	}
	if res, err = tx.Query(ctx, `select 1 from rk_members where user_id = $1 and org_id <> $2
		union all select 1 from rk_identities where user_id = $1 limit 1`, uid, org); err != nil {
		return nil, err
	}
	if len(res.Rows) > 0 {
		return nil, ErrLinkInvalid
	}
	u, err := LoadUser(ctx, tx, uid, org)
	if errors.Is(err, ErrNoMembership) {
		return nil, ErrLinkInvalid
	}
	if err != nil {
		return nil, err
	}
	if err := s.checkPasswordPolicy(ctx, u); err != nil {
		return nil, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Query(ctx, "update rk_users set password_hash = $1 where id = $2", hash, u.ID); err != nil {
		return nil, err
	}
	if _, err := tx.Query(ctx, "update rk_signin_links set used_at = $2 where token_hash = $1", h, s.now()); err != nil {
		return nil, err
	}
	if err := dropUnusedLinks(ctx, tx, u.ID); err != nil { // the account has a way in now: its other links end
		return nil, err
	}
	// a new password ends the devices registered before it (contract 0098 §2: someone who had the account's
	// credentials keeps no push device)
	if err := store.DeletePushForUser(ctx, tx, u.ID, u.Email, "kata sandi diatur dengan tautan masuk: perangkat push dihapus"); err != nil {
		return nil, err
	}
	if err := store.Audit(ctx, tx, u.Org, u.Email, "auth.link_used", "user/"+u.Email, "password set with a sign-in link", nil); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.openSignIn(ctx, u, SessionLink, false, attempt{email: u.Email, ip: ip})
}
