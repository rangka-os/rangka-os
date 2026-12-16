package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/plan"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Who a company identity provider vouched for (contract 0096 §3, shared by SAML and LDAP in contract 0153 §4): the
// person is resolved inside the provider's organisation only, never across organisations, then the group gate
// (contract 0153 §5) and the role from groups (contract 0096 §3.3) apply.

const msgSSONoGroup = "Akunmu tidak termasuk grup yang boleh masuk ke usaha ini. Hubungi admin perusahaanmu."

// idpPerson is a person a provider vouched for, with the organisation's rules for them.
type idpPerson struct {
	org, issuer, via     string // via: saml or ldap (audit, member writes)
	subject, email, name string
	linkUser             int64  // a signed-in member asking to link this identity (contract 0096 §3.2), 0 otherwise
	role                 string // the role the first matching role_map row gives, "" when none matches
	mapRoles             bool   // role_map applies (groups configured and rows present)
	requireGroup         bool
	jit                  bool
	jitRole              string
	domainOK             func(email string) bool
}

// idpResolve finds the person of p inside p.org (contract 0096 §3.1–§3.4, 0153 §5).
func (s *Server) idpResolve(ctx context.Context, p idpPerson) (*auth.User, *samlFail) {
	org, issuer := p.org, p.issuer
	if f := s.idpGate(ctx, p); f != nil {
		return nil, f
	}
	audit := func(uid int64, rule string) {
		var email string
		if res, err := s.DB.Query(ctx, "select email from rk_users where id = $1", uid); err == nil && len(res.Rows) > 0 {
			email = res.Rows[0][0].(string)
		}
		store.Audit(ctx, s.DB, org, email, "auth.identity_linked", "user/"+email, "linked to SSO", map[string]any{"via": p.via, "rule": rule})
	}
	// link links uid unless the account already has another subject at this issuer
	link := func(uid int64, rule string) *samlFail {
		res, err := s.DB.Query(ctx, "select 1 from rk_identities where issuer = $1 and user_id = $2 limit 1", issuer, uid)
		if err != nil {
			return failInternal(err)
		}
		if len(res.Rows) > 0 {
			return &samlFail{http.StatusForbidden, "sso_link_required", msgSSOLinkRequired, "account already linked to another subject at this provider"}
		}
		if err := auth.LinkIdentity(ctx, s.DB, issuer, p.subject, uid); errors.Is(err, auth.ErrConflict) {
			return &samlFail{http.StatusConflict, "sso_identity_conflict", msgSSOConflict, "subject linked to another account meanwhile"}
		} else if err != nil {
			return failInternal(err)
		}
		audit(uid, rule)
		return nil
	}
	uid, err := auth.UserByIdentity(ctx, s.DB, issuer, p.subject)
	switch {
	case err == nil:
		// 1. known link; a link request for another account is a conflict
		if p.linkUser != 0 && p.linkUser != uid {
			return nil, &samlFail{http.StatusConflict, "sso_identity_conflict", msgSSOConflict, "subject linked to another account"}
		}
	case !errors.Is(err, store.ErrNotFound):
		return nil, failInternal(err)
	case p.linkUser != 0:
		// 2. a signed-in member asked to link
		if m, err := loadMembership(ctx, s.DB, org, p.linkUser); err != nil {
			return nil, failInternal(err)
		} else if !m.member {
			return nil, &samlFail{http.StatusForbidden, "no_membership", auth.ErrNoMembership.Error(), "linking account left the organisation"}
		}
		if f := link(p.linkUser, "explicit"); f != nil {
			return nil, f
		}
		uid = p.linkUser
	default:
		found, f := s.idpMatch(ctx, p)
		if f != nil {
			return nil, f
		}
		switch {
		case found.uid != 0:
			if f := link(found.uid, found.rule); f != nil {
				return nil, f
			}
			uid = found.uid
		case found.exists:
			return nil, &samlFail{http.StatusForbidden, "sso_link_required", msgSSOLinkRequired, found.why}
		case p.jit && p.email != "" && p.domainOK(p.email):
			u, f := s.idpCreate(ctx, p)
			if f != nil {
				return nil, f
			}
			uid = u
		default:
			return nil, &samlFail{http.StatusForbidden, "sso_not_member", msgSSONotMember, "no account for this subject"}
		}
	}
	m, err := loadMembership(ctx, s.DB, org, uid)
	if err != nil {
		return nil, failInternal(err)
	}
	if !m.member {
		return nil, &samlFail{http.StatusForbidden, "no_membership", auth.ErrNoMembership.Error(), "linked account has no membership"}
	}
	if p.mapRoles && m.role != "owner" {
		if p.role != "" && p.role != m.role && s.checkRole(p.role) == nil {
			if err := s.idpSetRole(ctx, org, uid, m.role, p.role, p.via); err != nil {
				return nil, failInternal(err)
			}
		}
	}
	if name := strings.TrimSpace(p.name); name != "" {
		s.DB.Query(ctx, "update rk_users set full_name = $1 where id = $2 and full_name = ''", name, uid)
	}
	u, err := auth.LoadUser(ctx, s.DB, uid, org)
	if errors.Is(err, auth.ErrNoMembership) {
		return nil, &samlFail{http.StatusForbidden, "no_membership", auth.ErrNoMembership.Error(), "membership removed meanwhile"}
	}
	if err != nil {
		return nil, failInternal(err)
	}
	return u, nil
}

// idpGate is the group gate of contract 0153 §5: with requireGroup on and no matching group, the sign-in is refused
// and a non-owner member the provider is already linked to loses the membership here. An owner passes (no sign-in
// ever changes an owner); a link request from an owner passes too.
func (s *Server) idpGate(ctx context.Context, p idpPerson) *samlFail {
	if !p.requireGroup || p.role != "" {
		return nil
	}
	uid, err := auth.UserByIdentity(ctx, s.DB, p.issuer, p.subject)
	if errors.Is(err, store.ErrNotFound) {
		uid, err = p.linkUser, nil
	}
	if err != nil {
		return failInternal(err)
	}
	if uid != 0 {
		m, err := loadMembership(ctx, s.DB, p.org, uid)
		if err != nil {
			return failInternal(err)
		}
		if m.member && m.role == "owner" {
			return nil
		}
		if m.member && uid != p.linkUser {
			if err := s.idpDeprovision(ctx, p.org, uid, p.via, "no group"); err != nil {
				return failInternal(err)
			}
		}
	}
	return &samlFail{http.StatusForbidden, "sso_no_group", msgSSONoGroup, "no mapped group"}
}

// idpDeprovision ends uid's membership in org because the provider says so at sign-in (contract 0153 §5): the checked
// removal of contract 0043 §2 (sessions and tokens revoked, PIN cleared, unused sign-in links dropped), audited
// member.remove with via. Owners are refused by the removal itself and stay.
func (s *Server) idpDeprovision(ctx context.Context, org string, uid int64, via, reason string) error {
	var removed int64
	err := s.memberTx(ctx, func(tx *pg.Tx) error {
		ok, err := s.removeMember(ctx, tx, org, uid, via, "membership ended at sign-in: "+reason, map[string]any{"via": via, "reason": reason})
		if ok {
			removed = uid
		}
		return err
	})
	var me *memberError
	if errors.As(err, &me) {
		return nil // owner_protected: an owner is never removed by a provider
	}
	if err == nil && removed != 0 {
		s.syncMemberRecord(ctx, org, removed)
	}
	return err
}

// idpFound is the outcome of matching an unlinked subject: an account to link (uid, by rule), or an existing
// account that may not be linked automatically (exists, why).
type idpFound struct {
	uid       int64
	rule, why string
	exists    bool
}

// idpMatch applies rules 3 and 4 of contract 0096 §3.1: a person this organisation's SCIM provisioned, then an
// e-mail in the configured domains whose account belongs to this organisation alone.
func (s *Server) idpMatch(ctx context.Context, p idpPerson) (idpFound, *samlFail) {
	org := p.org
	res, err := s.DB.Query(ctx, `select x.user_id from rk_scim_users x join rk_members m on m.org_id = x.org_id and m.user_id = x.user_id
		where x.org_id = $1 and x.active and m.role <> 'owner' and (lower(x.user_name) = lower($2) or ($3 <> '' and lower(x.user_name) = $3))
		order by x.user_id limit 1`, org, p.subject, p.email)
	if err != nil {
		return idpFound{}, failInternal(err)
	}
	if len(res.Rows) > 0 {
		// like rule 4: an account another organisation also holds is never linked by what this provider says
		uid := res.Rows[0][0].(int64)
		el, err := s.DB.Query(ctx, "select 1 from rk_members where user_id = $1 and org_id <> $2 limit 1", uid, org)
		if err != nil {
			return idpFound{}, failInternal(err)
		}
		if len(el.Rows) > 0 {
			return idpFound{exists: true, why: "SCIM-provisioned account has a membership in another organisation"}, nil
		}
		return idpFound{uid: uid, rule: "scim"}, nil
	}
	if p.email == "" {
		return idpFound{}, nil
	}
	res, err = s.DB.Query(ctx, `select u.id, exists (select 1 from rk_members m where m.user_id = u.id and m.org_id = $2),
		exists (select 1 from rk_members m where m.user_id = u.id and m.org_id <> $2),
		exists (select 1 from rk_members m where m.user_id = u.id and m.org_id = $2 and m.role = 'owner') from rk_users u where u.email = $1`, p.email, org)
	if err != nil {
		return idpFound{}, failInternal(err)
	}
	if len(res.Rows) == 0 {
		return idpFound{}, nil
	}
	uid, here, elsewhere, owner := res.Rows[0][0].(int64), res.Rows[0][1].(bool), res.Rows[0][2].(bool), res.Rows[0][3].(bool)
	switch {
	case here && owner:
		// an owner is the break-glass way in: linked only explicitly, with the password (contract 0096 §3.1)
		return idpFound{exists: true, why: "owners are never linked by e-mail"}, nil
	case !here && !p.jit:
		return idpFound{}, &samlFail{http.StatusForbidden, "sso_not_member", msgSSONotMember, "account is not a member here"}
	case !here:
		return idpFound{exists: true, why: "account exists but is not a member here"}, nil
	case !p.domainOK(p.email):
		return idpFound{exists: true, why: "e-mail domain not in the configured domains"}, nil
	case elsewhere:
		return idpFound{exists: true, why: "account has a membership in another organisation"}, nil
	}
	return idpFound{uid: uid, rule: "email"}, nil
}

// idpCreate makes a member from a first sign-in (jit, contract 0096 §3.4) through the checked member write.
func (s *Server) idpCreate(ctx context.Context, p idpPerson) (int64, *samlFail) {
	role := p.role
	if role == "" {
		role = p.jitRole
	}
	if err := s.checkRole(role); err != nil {
		return 0, failInternal(fmt.Errorf("jit role %q unusable", role))
	}
	var uid int64
	err := s.memberTx(ctx, func(tx *pg.Tx) error {
		var err error
		uid, _, err = s.writeMember(ctx, tx, p.org, memberInput{Email: p.email, Name: p.name, Role: role,
			actor: p.via, via: p.via, note: "member created at first SSO sign-in",
			link: &memberLink{issuer: p.issuer, upstream: p.via, subject: p.subject}})
		return err
	})
	var me *memberError
	var pe *plan.Error
	switch {
	case errors.As(err, &pe):
		return 0, &samlFail{http.StatusForbidden, pe.Code, pe.Msg, "plan limit"}
	case errors.As(err, &me):
		return 0, &samlFail{http.StatusForbidden, "sso_link_required", msgSSOLinkRequired, "member write refused: " + me.code}
	case err != nil:
		return 0, failInternal(err)
	}
	s.syncMemberRecord(ctx, p.org, uid)
	return uid, nil
}

// idpSetRole writes a role the provider's groups give (contract 0096 §3.3) as a member change: revoke the person's
// sessions and tokens here, clear the cashier PIN, audit. Owners never reach it.
func (s *Server) idpSetRole(ctx context.Context, org string, uid int64, from, to, via string) error {
	err := s.memberTx(ctx, func(tx *pg.Tx) error {
		res, err := tx.Query(ctx, "update rk_members set role = $3 where org_id = $1 and user_id = $2 and role <> 'owner' returning 1", org, uid, to)
		if err != nil || len(res.Rows) == 0 {
			return err
		}
		if err := s.Auth.RevokeMember(ctx, tx, uid, org); err != nil {
			return err
		}
		if err := auth.ClearPIN(ctx, tx, org, uid); err != nil {
			return err
		}
		res, err = tx.Query(ctx, "select email from rk_users where id = $1", uid)
		if err != nil {
			return err
		}
		email := res.Rows[0][0].(string)
		return store.Audit(ctx, tx, org, via, "member.upsert", "user/"+email, "role from SSO groups",
			map[string]any{"via": via, "role": to, "previous_role": from, "revoked": true})
	})
	if err == nil {
		s.syncMemberRecord(ctx, org, uid)
	}
	return err
}
