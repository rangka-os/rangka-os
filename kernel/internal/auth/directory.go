package auth

import (
	"context"
	"strings"
)

// Directory sign-in (contract 0153 §2): the person types a directory user name and password that the kernel checks
// with a bind. The try runs under the login throttle of contract 0099 §3, keyed by the directory account
// ("ldap:<org>:<user name>") and the client address, so the kernel's locks stop guessing before it reaches the
// company's directory. The account key is never an e-mail, so a lock never mails anyone.

// DirectoryAccount is the throttle account of a directory user name in org.
func DirectoryAccount(org, username string) string {
	return "ldap:" + org + ":" + strings.ToLower(strings.TrimSpace(username))
}

// DirectoryCheck runs check (the directory bind) under the throttle: a locked key refuses with *ErrTooManyAttempts
// before check runs; check's false counts a failure (ErrBadLogin); check's error is the directory's, given back and
// returned as is; true gives the place back.
func (s *Service) DirectoryCheck(ctx context.Context, account, ip string, check func() (bool, error)) error {
	res, err := s.reserve(ctx, attempt{email: account, ip: ip})
	if err != nil {
		return err
	}
	ok, err := check()
	if err != nil {
		s.giveBack(ctx, res)
		return err
	}
	if !ok {
		s.failed(ctx, res)
		return ErrBadLogin
	}
	return s.giveBack(ctx, res)
}

// OpenDirectorySignIn opens the sign-in of u after DirectoryCheck passed for account: the IP allowlist (contract 0114
// §5.2), then a full session with method ldap or a pending one when the person must pass the second step (contract
// 0100 §4). A full session clears the account's pair and account keys.
func (s *Service) OpenDirectorySignIn(ctx context.Context, u *User, account, ip string) (*SignInResult, error) {
	return s.openSignIn(ctx, u, SessionLDAP, false, attempt{email: account, ip: ip})
}
