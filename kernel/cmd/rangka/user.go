package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/plan"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// userOut is where `rangka user` reports what it did (tests swap it).
var userOut io.Writer = os.Stdout

// usageError is a missing or wrong flag: the command exits 2 instead of 1.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

const userUsage = `usage: rangka user add <email> --org <id> --role <role> [--outlets a,b] [--record USR-001] [--name "..."]
                       [--reset-password] [--create-org] [--allow-linked] [--db <url>] [--apps <dir> [--site <dir>]]
       rangka user remove <email> --org <id> [--db <url>] [--apps <dir> [--site <dir>]]
       rangka user unlock <email> [--ip <address>] [--db <url>]
       rangka user two-factor-reset <email> [--db <url>] [--apps <dir> [--site <dir>]]
unlock clears the sign-in lock of the account (contract 0099 §3), and with --ip also that address's lock.
two-factor-reset removes the account's two-factor sign-in, ends its sessions and prints a one-time enrolment code
the person needs to enrol again (contract 0100 §3, §7); with --apps the person is told in the app.
The email may also be given as --email <e>. The password comes from $RANGKA_USER_PASSWORD (or --password <p>)
and is needed only for a new account or with --reset-password. --db defaults to $DATABASE_URL, --org to $RANGKA_ORG.
Every outlet must be an existing outlet record of the organisation. With --apps (default $RANGKA_APPS) the member's
employee record is synced at once (contract 0056); without it the server syncs it within 10 minutes.`

// userArgs are the parsed arguments of `rangka user add|remove`.
type userArgs struct {
	Sub           string // add or remove
	Email         string
	Org           string
	Role          string
	Outlets       []string
	SetOutlet     bool // --outlets was given (an empty value clears the outlets)
	Record        string
	Name          string
	DB            string
	Password      string // --password, else $RANGKA_USER_PASSWORD
	ResetPassword bool
	CreateOrg     bool
	AllowLinked   bool   // add an existing account that is linked to upstream sign-in and not yet in the org
	IP            string // unlock: also clear this address's lock
	// metadata for the employee record sync (contract 0056 §2); no apps directory = no sync here
	Apps, Site, Modules, Connectors string
	Packages                        string // package cache; "" = pkg.DefaultDir(site)
	AllowUnsigned                   bool   // --allow-unsigned-packages
}

// parseUserArgs reads the arguments after `rangka user`: the sub command, the email (positional, anywhere among
// the flags, or --email) and the flags. Every error is a usageError.
func parseUserArgs(args []string) (*userArgs, error) {
	if len(args) == 0 || (args[0] != "add" && args[0] != "remove" && args[0] != "unlock" && args[0] != "two-factor-reset") {
		return nil, usageError{"unknown or missing subcommand (want: add, remove, unlock or two-factor-reset)"}
	}
	ua := &userArgs{Sub: args[0]}
	fs := flag.NewFlagSet("user "+ua.Sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&ua.Org, "org", os.Getenv("RANGKA_ORG"), "organisation id (default $RANGKA_ORG)")
	fs.StringVar(&ua.DB, "db", os.Getenv("DATABASE_URL"), "Postgres URL (default $DATABASE_URL)")
	fs.StringVar(&ua.Apps, "apps", os.Getenv("RANGKA_APPS"), "apps directory, to sync the employee record (default $RANGKA_APPS)")
	fs.StringVar(&ua.Site, "site", os.Getenv("RANGKA_SITE"), "site directory (default $RANGKA_SITE)")
	fs.StringVar(&ua.Modules, "modules", os.Getenv("RANGKA_MODULES"), "modules directory (default: modules next to the apps directory)")
	fs.StringVar(&ua.Connectors, "connectors", os.Getenv("RANGKA_CONNECTORS"), "connectors directory")
	fs.StringVar(&ua.Packages, "packages", "", "package cache (default $RANGKA_PACKAGES, else .rangka/packages next to the site)")
	fs.BoolVar(&ua.AllowUnsigned, "allow-unsigned-packages", false, "load unsigned local packages named in rangka.lock (deploy target dev or desktop only, never request-only)")
	var email, outlets string
	fs.StringVar(&email, "email", "", "email address (or give it as the first argument)")
	if ua.Sub == "unlock" {
		fs.StringVar(&ua.IP, "ip", "", "also clear the lock of this client address")
	}
	if ua.Sub == "add" {
		fs.StringVar(&ua.Role, "role", "", "role of the member")
		fs.StringVar(&outlets, "outlets", "", "outlet codes the member works at, comma separated (empty clears)")
		fs.StringVar(&ua.Record, "record", "", "core user record (USR-001)")
		fs.StringVar(&ua.Name, "name", "", "full name of a new user")
		fs.StringVar(&ua.Password, "password", "", "password (prefer $RANGKA_USER_PASSWORD: flags land in shell history)")
		fs.BoolVar(&ua.ResetPassword, "reset-password", false, "set the password of an account that already exists")
		fs.BoolVar(&ua.CreateOrg, "create-org", false, "create the organisation when it does not exist")
		fs.BoolVar(&ua.AllowLinked, "allow-linked", false, "add an account that is linked to upstream sign-in elsewhere (its linked identities also enter this org)")
	}
	var positional []string
	rest := args[1:]
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			return nil, usageError{err.Error()}
		}
		rest = fs.Args()
		if len(rest) > 0 {
			positional = append(positional, rest[0])
			rest = rest[1:]
		}
	}
	if len(positional) > 1 {
		return nil, usageError{"more than one email given"}
	}
	if len(positional) == 1 {
		if email != "" && !strings.EqualFold(strings.TrimSpace(email), strings.TrimSpace(positional[0])) {
			return nil, usageError{"the email argument and --email differ"}
		}
		email = positional[0]
	}
	ua.Email = strings.ToLower(strings.TrimSpace(email))
	var missing []string
	if ua.Email == "" {
		missing = append(missing, "email")
	}
	if strings.TrimSpace(ua.Org) == "" && (ua.Sub == "add" || ua.Sub == "remove") {
		missing = append(missing, "--org")
	}
	if ua.Sub == "add" && strings.TrimSpace(ua.Role) == "" {
		missing = append(missing, "--role")
	}
	if len(missing) > 0 {
		return nil, usageError{"missing " + strings.Join(missing, ", ")}
	}
	if ua.Sub == "add" {
		if ua.Password == "" {
			ua.Password = os.Getenv("RANGKA_USER_PASSWORD")
		}
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "outlets" {
				ua.SetOutlet = true
			}
		})
		for _, o := range strings.Split(outlets, ",") {
			if o = strings.TrimSpace(o); o != "" {
				ua.Outlets = append(ua.Outlets, o)
			}
		}
	}
	return ua, nil
}

func cmdUser(args []string) int {
	err := runUser(args)
	var ue usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ue):
		fmt.Fprintln(os.Stderr, "rangka user:", err)
		fmt.Fprintln(os.Stderr, userUsage)
		return 2
	case errors.Is(err, errNotMember):
		fmt.Fprintln(os.Stderr, err)
		return 1
	default:
		return fail(err)
	}
}

// errNotMember wraps `<email> is not a member of <org>` from `rangka user remove`.
var errNotMember = errors.New("not a member")

type notMemberError struct{ email, org string }

func (e notMemberError) Error() string {
	return fmt.Sprintf("%s is not a member of %s", e.email, e.org)
}
func (e notMemberError) Is(target error) bool { return target == errNotMember }

// runUser runs `rangka user add|remove`. add creates a Rangka ID account (or reuses an existing one) and sets its
// membership (one role per member, optional outlets) in an organisation. An existing account keeps its password
// unless --reset-password is given; an unknown organisation is refused unless --create-org is given. remove ends a
// membership.
func runUser(args []string) error {
	ua, err := parseUserArgs(args)
	if err != nil {
		return err
	}
	if strings.TrimSpace(ua.DB) == "" {
		return usageError{"missing --db (or set DATABASE_URL)"}
	}
	ctx := context.Background()
	pool, err := pg.NewPool(ctx, ua.DB, 2)
	if err != nil {
		return err
	}
	defer pool.Close()

	if ua.Sub == "unlock" || ua.Sub == "two-factor-reset" {
		return runUserSecurity(ctx, pool, ua)
	}

	res, err := pool.Query(ctx, `select u.id, coalesce(m.role, '') from rk_users u
		left join rk_members m on m.user_id = u.id and m.org_id = $2 where u.email = $1`, ua.Email, ua.Org)
	if err != nil {
		return err
	}
	exists, oldRole, userID := len(res.Rows) > 0, "", int64(0)
	if exists {
		userID, oldRole = res.Rows[0][0].(int64), res.Rows[0][1].(string)
	}

	if ua.Sub == "remove" {
		if !exists {
			return fmt.Errorf("no user %s", ua.Email)
		}
		if err := auth.RemoveMember(ctx, pool, ua.Org, res.Rows[0][0].(int64)); err != nil {
			if errors.Is(err, auth.ErrNoMembership) {
				return notMemberError{ua.Email, ua.Org}
			}
			return err
		}
		fmt.Fprintf(userOut, "removed %s from %s\n", ua.Email, ua.Org)
		syncUserRecord(ctx, pool, ua, res.Rows[0][0].(int64))
		return nil
	}

	// an account linked to upstream sign-in (by another org's member API) and not yet in this org: adding it
	// also lets whoever holds those upstream identities in here, so the operator must say so (contract 0043)
	if exists && oldRole == "" && !ua.AllowLinked {
		linked, err := auth.LinkedOutside(ctx, pool, ua.Email, ua.Org)
		if err != nil {
			return err
		}
		if len(linked) > 0 {
			return fmt.Errorf("account %s is linked to upstream sign-in (%s) and is not a member of %s: whoever holds "+
				"that sign-in would enter %s as this person; pass --allow-linked if that is intended",
				ua.Email, strings.Join(linked, ", "), ua.Org, ua.Org)
		}
	}

	if (!exists || ua.ResetPassword) && ua.Password == "" {
		why := "a new account"
		if exists {
			why = "--reset-password"
		}
		return usageError{"a password is required for " + why + ": set RANGKA_USER_PASSWORD (or pass --password)"}
	}

	res, err = pool.Query(ctx, "select 1 from rk_orgs where id = $1", ua.Org)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		if !ua.CreateOrg {
			return fmt.Errorf("organisation %q does not exist (pass --create-org to create it)", ua.Org)
		}
		if err := auth.EnsureOrg(ctx, pool, ua.Org, titleCase(ua.Org)); err != nil {
			return err
		}
		fmt.Fprintf(userOut, "created organisation %s\n", ua.Org)
	}

	password := ua.Password
	// contract 0099 §1: the operator may set a short password, with a warning (the app's own rule is system.rk's)
	if (!exists || ua.ResetPassword) && utf8.RuneCountInString(ua.Password) < auth.DefaultPasswordMinLength {
		fmt.Fprintf(os.Stderr, "rangka user: warning: the password is shorter than %d characters (auth.password_min_length)\n", auth.DefaultPasswordMinLength)
	}
	if !exists && ua.Name == "" {
		ua.Name = ua.Email
	}
	if exists && !ua.ResetPassword {
		// the password of an existing account is never changed here; a throwaway value satisfies EnsureUser
		password = auth.RandomToken("unused", 16)
	}
	// contract 0056 §2: every outlet must be an outlet record of the organisation, as the member API checks
	if ua.SetOutlet {
		if err := checkOutlets(ctx, pool, ua.Org, ua.Outlets); err != nil {
			return err
		}
	}
	// contract 0056 §3: the record must not be another account's, or the sync would hand it back and forth
	if ua.Record != "" {
		if err := checkRecord(ctx, pool, ua.Org, ua.Record, userID); err != nil {
			return err
		}
	}
	// contract 0028: a new person past the plan's people limit is refused (an existing member is not a new person)
	// contract 0074 §5: which roles are phone-only comes from the metadata (--apps); without it every role counts
	// under users, which refuses too early rather than too late, and the CLI says so (audit 261a F5)
	var staffRoles map[string]bool
	if strings.TrimSpace(ua.Apps) != "" {
		c := ua.common()
		if reg, err := c.registry(); err == nil {
			staffRoles = plan.StaffRoles(reg)
		} else {
			fmt.Fprintf(os.Stderr, "rangka user: --apps could not be read (%v); every role counts under users\n", err)
		}
	} else if st, err := plan.LoadStored(ctx, pool); err == nil && st != nil && st.Limits[plan.Staff] > 0 {
		fmt.Fprintf(os.Stderr, "rangka user: the plan limits staff, but without --apps every role counts under users\n")
	}
	if err := plan.CheckNewPerson(ctx, pool, ua.Org, ua.Email, ua.Role, staffRoles); err != nil {
		return err
	}
	id, err := auth.EnsureUser(ctx, pool, ua.Email, ua.Name, password, ua.Org, ua.Role, ua.Record)
	if err != nil {
		return err
	}
	if oldRole != "" && oldRole != ua.Role { // a new role clears the cashier PIN (contract 0058 §2)
		if err := auth.ClearPIN(ctx, pool, ua.Org, id); err != nil {
			return err
		}
		// and, as through the member API (contract 0043 §4), ends the person's sessions and tokens in this
		// organisation: a session opened under the old role must not keep working under one that needs two-factor
		// (contract 0100 §4)
		if err := (&auth.Service{DB: pool}).RevokeMember(ctx, pool, id, ua.Org); err != nil {
			return err
		}
	}
	if exists {
		if ua.ResetPassword {
			hash, err := auth.HashPassword(ua.Password)
			if err != nil {
				return err
			}
			if _, err := pool.Query(ctx, "update rk_users set password_hash = $1 where id = $2", hash, id); err != nil {
				return err
			}
			if err := auth.ForgetKnownBrowsers(ctx, pool, id); err != nil { // contract 0099 §3
				return err
			}
			// a new password ends the push devices registered before it (contract 0098 §2); its sessions and tokens
			// stay, as they always have
			if err := store.DeletePushForUser(ctx, pool, id, "system", "kata sandi diatur ulang (rangka user add --reset-password): perangkat push dihapus"); err != nil {
				return err
			}
			fmt.Fprintf(userOut, "account %s exists; password reset\n", ua.Email)
		} else {
			fmt.Fprintf(userOut, "account %s exists; password unchanged\n", ua.Email)
		}
	}
	if ua.SetOutlet {
		if err := auth.SetOutlets(ctx, pool, ua.Org, id, ua.Outlets); err != nil {
			return err
		}
		if len(ua.Outlets) == 0 {
			fmt.Fprintf(userOut, "outlets cleared\n")
		} else {
			fmt.Fprintf(userOut, "outlets %s\n", strings.Join(ua.Outlets, ", "))
		}
	}
	if oldRole != "" && oldRole != ua.Role {
		fmt.Fprintf(userOut, "role %s → %s\n", oldRole, ua.Role)
	}
	fmt.Fprintf(userOut, "user %s is %s in %s\n", ua.Email, ua.Role, ua.Org)
	syncUserRecord(ctx, pool, ua, id)
	return nil
}

// runUserSecurity runs `rangka user unlock` and `rangka user two-factor-reset`, audited with actor cli.
func runUserSecurity(ctx context.Context, pool *pg.Pool, ua *userArgs) error {
	res, err := pool.Query(ctx, "select id from rk_users where email = $1", ua.Email)
	if err != nil {
		return err
	}
	if ua.Sub == "unlock" {
		// an unknown email is unlocked too: its keys count like a real account's (contract 0099 §4)
		was, err := auth.UnlockAccount(ctx, pool, ua.Email, time.Now())
		if err != nil {
			return err
		}
		if strings.TrimSpace(ua.IP) != "" {
			if err := auth.UnlockAddress(ctx, pool, ua.IP); err != nil {
				return err
			}
			fmt.Fprintf(userOut, "address %s unlocked\n", auth.AddressKey(ua.IP))
		}
		store.Audit(ctx, pool, "", "cli", "auth.unlocked", "user/"+ua.Email, "sign-in unlocked from the CLI", map[string]any{"was_locked": was, "address": ua.IP})
		if was {
			fmt.Fprintf(userOut, "%s unlocked\n", ua.Email)
		} else {
			fmt.Fprintf(userOut, "%s was not locked; its counts are cleared\n", ua.Email)
		}
		return nil
	}
	if len(res.Rows) == 0 {
		return fmt.Errorf("no user %s", ua.Email)
	}
	id := res.Rows[0][0].(int64)
	had, err := auth.ResetTwoFactor(ctx, pool, id)
	if err != nil {
		return err
	}
	if err := store.DeletePushForUser(ctx, pool, id, "system", "verifikasi dua langkah direset (rangka user): perangkat push dihapus"); err != nil {
		return err
	}
	code, err := auth.IssueEnrolCode(ctx, pool, id, "cli", time.Now())
	if err != nil {
		return err
	}
	store.Audit(ctx, pool, "", "cli", "auth.two_factor_reset", "user/"+ua.Email, "two-factor sign-in reset from the CLI", map[string]any{"had_two_factor": had})
	if had {
		fmt.Fprintf(userOut, "two-factor sign-in of %s reset; its sessions ended\n", ua.Email)
	} else {
		fmt.Fprintf(userOut, "%s had no two-factor sign-in; its sessions ended\n", ua.Email)
	}
	// contract 0100 §3: the next enrolment needs it; hand it to the person yourself, never through their e-mail alone
	fmt.Fprintf(userOut, "enrolment code (72 hours, one use; give it to the person): %s\n", code)
	if strings.TrimSpace(ua.Apps) == "" {
		fmt.Fprintf(userOut, "notice: not sent here (no --apps)\n")
		return nil
	}
	c := common{apps: ua.Apps, site: ua.Site, modules: ua.Modules, connectors: ua.Connectors}
	reg, err := c.registry()
	if err != nil {
		fmt.Fprintf(os.Stderr, "rangka user: notice not sent: %v\n", err)
		return nil
	}
	engine.New(pool, reg).NoticeAccount(ctx, id, "kernel.auth.two_factor_reset",
		fmt.Sprintf("kernel.auth.two_factor_reset:%d:%d", id, time.Now().Unix()), "Verifikasi dua langkahmu direset",
		"Verifikasi dua langkahmu direset oleh operator server. Kalau kamu tidak memintanya, hubungi pemilik usaha.", "/app/#/pengaturan/keamanan",
		func(l locale.Locale) (string, string) { // contract 0125 §3
			return locale.T(l.Language(), "Verifikasi dua langkahmu direset", nil),
				locale.T(l.Language(), "Verifikasi dua langkahmu direset oleh operator server. Kalau kamu tidak memintanya, hubungi pemilik usaha.", nil)
		})
	fmt.Fprintf(userOut, "notice sent\n")
	return nil
}

// checkRecord refuses a user record that does not exist (unknown_record) or that is another account's or would move
// the member off the record it already has (record_taken). Without a user table with account_id the record is
// stored as given, as before contract 0056.
func checkRecord(ctx context.Context, pool *pg.Pool, org, record string, userID int64) error {
	err := engine.MemberRecordClaim(pg.WithOrg(ctx, org), pool, org, record, userID)
	switch {
	case errors.Is(err, engine.ErrUnknownRecord):
		return fmt.Errorf("%w: employee record %q does not exist in %s", err, record, org)
	case errors.Is(err, engine.ErrRecordTaken):
		return fmt.Errorf("%w: employee record %q of %s belongs to another account, or the member already has another record", err, record, org)
	}
	return err
}

// checkOutlets refuses an outlet that is not an outlet record of org (unknown_outlet); without an outlet table
// (outlets not installed) every outlet is unknown.
func checkOutlets(ctx context.Context, pool *pg.Pool, org string, outlets []string) error {
	if len(outlets) == 0 {
		return nil
	}
	table := store.TableName("outlet")
	res, err := pool.Query(ctx, "select to_regclass($1) is not null", table)
	if err != nil {
		return err
	}
	installed := res.Rows[0][0].(bool)
	for _, o := range outlets {
		found := false
		if installed {
			if found, err = store.Exists(pg.WithOrg(ctx, org), pool, org, "outlet", o); err != nil {
				return err
			}
		}
		if !found {
			return fmt.Errorf("unknown_outlet: outlet %q does not exist in %s", o, org)
		}
	}
	return nil
}

// common is the metadata configuration --apps, --site, --modules, --connectors and --packages name.
func (ua *userArgs) common() common {
	return common{apps: ua.Apps, site: ua.Site, modules: ua.Modules, connectors: ua.Connectors, packages: ua.Packages, allowUnsigned: ua.AllowUnsigned}
}

// syncUserRecord keeps the member's employee record in step (contract 0056 §2) when --apps names the metadata.
// The membership is already written: a failure here is reported, not returned, and the server's repair catches up.
func syncUserRecord(ctx context.Context, pool *pg.Pool, ua *userArgs, userID int64) {
	if strings.TrimSpace(ua.Apps) == "" {
		fmt.Fprintf(userOut, "employee record: not synced here (no --apps); the server syncs it within 10 minutes\n")
		return
	}
	c := ua.common()
	reg, err := c.registry()
	if err == nil {
		var name string
		if name, err = engine.New(pool, reg).SyncMemberRecord(ctx, ua.Org, userID); err == nil {
			if name != "" {
				fmt.Fprintf(userOut, "employee record %s\n", name)
			}
			return
		}
	}
	fmt.Fprintf(os.Stderr, "rangka user: employee record not synced: %v (the server syncs it within 10 minutes)\n", err)
}
