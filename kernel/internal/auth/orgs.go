package auth

import (
	"context"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Membership is one organisation a user belongs to, with the roles held there.
type Membership struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Code  string   `json:"code"`
	Roles []string `json:"roles"`
	// Sandbox marks the ruang coba (contract 0052 §3): demo data, nothing sent outside.
	Sandbox bool `json:"sandbox"`
}

// Memberships lists the organisations of a user, sorted by org id.
func Memberships(ctx context.Context, q pg.Querier, userID int64) ([]Membership, error) {
	res, err := q.Query(ctx, `select o.id, o.name, case when o.code = '' then upper(o.id) else o.code end, m.role, o.sandbox
		from rk_members m join rk_orgs o on o.id = m.org_id where m.user_id = $1 order by o.id`, userID)
	if err != nil {
		return nil, err
	}
	out := []Membership{}
	for _, r := range res.Rows {
		m := Membership{ID: r[0].(string), Name: r[1].(string), Code: r[2].(string), Roles: []string{}, Sandbox: r[4] == true}
		if role := r[3].(string); role != "" {
			m.Roles = append(m.Roles, role)
		}
		out = append(out, m)
	}
	return out, nil
}

// OrgCode returns the short code of an org (upper-cased id when none is set).
func OrgCode(ctx context.Context, q pg.Querier, org string) (string, error) {
	res, err := q.Query(ctx, "select case when code = '' then upper(id) else code end from rk_orgs where id = $1", org)
	if err != nil {
		return "", err
	}
	if len(res.Rows) == 0 {
		return "", nil
	}
	return res.Rows[0][0].(string), nil
}

// EnsureOrgCode creates or updates an organisation's name and code (site sync).
func EnsureOrgCode(ctx context.Context, q pg.Querier, id, name, code string) error {
	if err := refuseNewReserved(ctx, q, id); err != nil {
		return err
	}
	_, err := q.Query(ctx, `insert into rk_orgs (id, name, code) values ($1, $2, $3)
		on conflict (id) do update set name = excluded.name, code = excluded.code`, id, name, code)
	return err
}

// SetOutlets limits a membership to the given outlet codes (empty: a scoped role sees no scoped records, an unscoped
// role ignores outlets). A real change clears the member's PIN (contract 0058 §2).
func SetOutlets(ctx context.Context, q pg.Querier, org string, userID int64, outlets []string) error {
	if outlets == nil {
		outlets = []string{}
	}
	res, err := q.Query(ctx, "select outlets from rk_members where org_id = $1 and user_id = $2", org, userID)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return ErrNoMembership
	}
	old := stringList(res.Rows[0][0])
	res, err = q.Query(ctx, "update rk_members set outlets = $3 where org_id = $1 and user_id = $2 returning user_id", org, userID, pg.Array(outlets))
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return ErrNoMembership
	}
	if !sameStrings(old, outlets) {
		return ClearPIN(ctx, q, org, userID)
	}
	return nil
}

// RemoveMember deletes a user's membership in an org, ending their PIN sessions there (contract 0058 §2);
// ErrNoMembership when there was none.
func RemoveMember(ctx context.Context, q pg.Querier, org string, userID int64) error {
	if err := ClearPIN(ctx, q, org, userID); err != nil {
		return err
	}
	// the person's tour states in this org go with the membership (contract 0053 §7)
	if _, err := q.Exec(ctx, "delete from rk_tours where org_id = $1 and email = (select email from rk_users where id = $2)", org, userID); err != nil {
		return err
	}
	// and their personal saved views: a later member with the same address must not find them (contract 0102 §2)
	if err := store.DeleteMemberViews(ctx, q, org, userID); err != nil {
		return err
	}
	// the delivery schedules they own, and their place on everyone else's (contract 0121 §3)
	if err := store.DeleteMemberSchedules(ctx, q, org, userID); err != nil {
		return err
	}
	// their open assignments there are cancelled: nobody is left waiting on a person who is gone (contract 0113 §6)
	if err := store.CancelMemberAssignments(ctx, q, org, userID, time.Now()); err != nil {
		return err
	}
	// their repeats are turned off (contract 0144 §7) and their reminders deleted (contract 0145 §7)
	if err := store.DisableMemberRepeats(ctx, q, org, userID); err != nil {
		return err
	}
	if err := store.DeleteMemberReminders(ctx, q, org, userID); err != nil {
		return err
	}
	// they stop following records there and lose what was shared with them (contract 0151 §2, §4.1)
	if err := store.MemberLeftFollowShare(ctx, q, org, userID, time.Now()); err != nil {
		return err
	}
	// and so does their inbox there (contract 0066 §4.1)
	if err := store.DeleteMemberNotices(ctx, q, org, userID); err != nil {
		return err
	}
	res, err := q.Query(ctx, "delete from rk_members where org_id = $1 and user_id = $2 returning user_id", org, userID)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return ErrNoMembership
	}
	return nil
}
