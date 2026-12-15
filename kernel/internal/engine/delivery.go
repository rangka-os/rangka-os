package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Scheduled delivery (contract 0121): a dashboard, report or saved view sent on a cron to members of the
// organisation, by e-mail or WhatsApp. A schedule holds no access of its owner: every recipient's copy is rendered as
// that recipient when it is sent (§2). The engine keeps the schedules and decides who gets what; the server renders
// and sends (server/delivery.go).

// Limits of contract 0121.
const (
	ScheduleMaxRecipients = 20
	ScheduleMaxPerOwner   = 20
	ScheduleMaxPerOrg     = 200
	ScheduleMaxName       = 80
	ScheduleMaxParams     = 20
	ScheduleMaxParamValue = 1000
	DeliveryJob           = "delivery" // the job kind of one run (§6)
)

// Delivery channels, formats and source kinds.
var (
	DeliveryChannels = []string{"email", "whatsapp", "sms"}
	DeliveryFormats  = []string{"pdf", "xlsx", "text"}
	DeliveryKinds    = []string{"dashboard", "report", "view"}
)

// Skip reasons of a recipient (§2, §6).
const (
	SkipNotMember    = "not_member"
	SkipCannotOpen   = "cannot_open"
	SkipCannotExport = "cannot_export"
	SkipNoPhone      = "no_phone"
	SkipSourceGone   = "source_gone"
	SkipViewUnusable = "view_unusable"
)

// ScheduleSource is what a schedule sends (§4).
type ScheduleSource struct {
	Kind   string            `json:"kind"`
	Name   string            `json:"name,omitempty"`   // a dashboard or report
	Model  string            `json:"model,omitempty"`  // a view's model
	View   string            `json:"view,omitempty"`   // a view id
	Params map[string]string `json:"params,omitempty"` // a query report's parameters
	Period int               `json:"period,omitempty"` // a dashboard's period in days
	// a dashboard's declared filters (contract 0122 x 0121): the outlet, and a date range relative to each send
	// (DashRanges), resolved in the business's calendar when the copy is made
	Outlet string `json:"outlet,omitempty"`
	Range  string `json:"range,omitempty"`
}

// DashRanges are the date ranges a dashboard schedule may name, each relative to the day of the send: yesterday, the
// week (Monday to Sunday) or the month so far, or the whole previous week or month.
var DashRanges = []string{"yesterday", "this_week", "last_week", "this_month", "last_month"}

// ScheduleFilter is the dashboard filter a send of src applies on day today (YYYY-MM-DD, the business's day): its
// outlet, and its range as from and to, else its period (contract 0122 §4).
func ScheduleFilter(src ScheduleSource, today string) DashFilter {
	f := DashFilter{Period: src.Period, Outlet: src.Outlet}
	t, err := time.Parse("2006-01-02", today)
	if err != nil || src.Range == "" {
		return f
	}
	day := func(x time.Time) string { return x.Format("2006-01-02") }
	monday := t.AddDate(0, 0, -((int(t.Weekday()) + 6) % 7))
	first := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
	switch src.Range {
	case "yesterday":
		f.From, f.To = day(t.AddDate(0, 0, -1)), day(t.AddDate(0, 0, -1))
	case "this_week":
		f.From, f.To = day(monday), today
	case "last_week":
		f.From, f.To = day(monday.AddDate(0, 0, -7)), day(monday.AddDate(0, 0, -1))
	case "this_month":
		f.From, f.To = day(first), today
	case "last_month":
		f.From, f.To = day(first.AddDate(0, -1, 0)), day(first.AddDate(0, 0, -1))
	}
	if f.From != "" {
		f.Period = 0
	}
	return f
}

// ScheduleInput is the body of a create (every key but enabled required) or an update (only the keys sent change).
type ScheduleInput struct {
	Name       *string         `json:"name"`
	Source     *ScheduleSource `json:"source"`
	Cron       *string         `json:"cron"`
	Channel    *string         `json:"channel"`
	Format     *string         `json:"format"`
	Recipients *[]string       `json:"recipients"`
	Enabled    *bool           `json:"enabled"`
}

// ScheduleRecipient is a recipient as a caller sees it.
type ScheduleRecipient struct {
	Email  string `json:"email"`
	Name   string `json:"name"`
	Member bool   `json:"member"`
}

// ScheduleWarning is a recipient who could not receive the schedule right now (§5).
type ScheduleWarning struct {
	Code    string `json:"code"`
	Email   string `json:"email"`
	Message string `json:"message"`
}

// ScheduleOut is a schedule as one caller sees it (§7).
type ScheduleOut struct {
	ID          string              `json:"id"`
	Name        string              `json:"name"`
	Owner       string              `json:"owner"`
	Source      ScheduleSource      `json:"source"`
	SourceLabel string              `json:"source_label"`
	Cron        string              `json:"cron"`
	Timezone    string              `json:"timezone"`
	Channel     string              `json:"channel"`
	Format      string              `json:"format"`
	Recipients  []ScheduleRecipient `json:"recipients"`
	Enabled     bool                `json:"enabled"`
	NextRunAt   *time.Time          `json:"next_run_at"`
	LastRunAt   *time.Time          `json:"last_run_at"`
	LastResult  map[string]any      `json:"last_result"`
	Mine        bool                `json:"mine"`
	Receiving   bool                `json:"receiving"`
	CanEdit     bool                `json:"can_edit"`
	CreatedAt   time.Time           `json:"created_at"`
	UpdatedAt   time.Time           `json:"updated_at"`
	Warnings    []ScheduleWarning   `json:"warnings,omitempty"`
}

// ScheduleList is GET /schedules.
type ScheduleList struct {
	Data           []ScheduleOut `json:"data"`
	CanSendOthers  bool          `json:"can_send_to_others"`
	Timezone       string        `json:"timezone"`
	EmailAvailable bool          `json:"email_available"`
	WhatsApp       bool          `json:"whatsapp_available"`
	SMS            bool          `json:"sms_available"` // notify.sms names a connector action (contract 0136 §4)
}

var errScheduleNotFound = &StatusError{Status: 404, Code: "schedule_not_found", Msg: "Kiriman terjadwal tidak ditemukan."}

func scheduleInvalid(code, msg string) error { return &StatusError{Status: 422, Code: code, Msg: msg} }

// SourceOf is the source a stored schedule names.
func SourceOf(s store.Schedule) ScheduleSource {
	src := ScheduleSource{Kind: s.Kind}
	switch s.Kind {
	case "view":
		src.Model, src.View = s.Model, s.Source
	default:
		src.Name = s.Source
	}
	if s.Kind == "dashboard" {
		if p, ok := s.Params["period"]; ok {
			src.Period, _ = strconv.Atoi(fmt.Sprint(p)) // a JSON number as stored
		}
		src.Outlet, _ = s.Params["outlet"].(string)
		src.Range, _ = s.Params["range"].(string)
	}
	if s.Kind == "report" && len(s.Params) > 0 {
		src.Params = map[string]string{}
		for k, v := range s.Params {
			src.Params[k] = fmt.Sprint(v)
		}
	}
	return src
}

// scheduleTimezone is system.rk scheduler.timezone, the zone every cron is read in (§4).
func (e *Engine) scheduleTimezone() string {
	if tz, _ := e.Reg().SystemConfig("scheduler.timezone").(string); tz != "" {
		return tz
	}
	return "UTC"
}

// nextRun is the first cron time after now (NextRun, set by the server, reads the scheduler's time zone).
func (e *Engine) nextRun(spec string, now time.Time) (*time.Time, error) {
	if e.NextRun == nil {
		return nil, errors.New("delivery: no scheduler")
	}
	t, err := e.NextRun(spec, now)
	if err != nil {
		return nil, err
	}
	if t.IsZero() {
		return nil, nil
	}
	return &t, nil
}

// cronOncePerHour reports whether spec's minute field names one minute (§4: at most one run an hour). The macros all
// do.
func cronOncePerHour(spec string) bool {
	s := strings.TrimSpace(spec)
	if strings.HasPrefix(s, "@") {
		return true
	}
	f := strings.Fields(s)
	if len(f) != 5 {
		return true // the parser says what is wrong
	}
	n, err := strconv.Atoi(f[0])
	return err == nil && n >= 0 && n <= 59 && strconv.Itoa(n) == f[0]
}

// deliveryMember is a member of the organisation as delivery sees them: people only (never an integration key's
// service member), by lower-case e-mail.
type deliveryMember struct {
	user                      int64
	email, name, role, record string
	outlets                   []string
}

func (m deliveryMember) actor(org string) Actor {
	name := m.record
	if name == "" {
		name = m.email
	}
	return Actor{Org: org, ID: m.email, UserName: name, Roles: []string{m.role}, Outlets: m.outlets, Human: true}
}

func (e *Engine) deliveryMembers(ctx context.Context, org string) (map[string]deliveryMember, error) {
	res, err := e.DB.Query(pg.WithOrg(ctx, org), `select m.user_id, lower(u.email), u.full_name, m.role, coalesce(m.record, ''), m.outlets
		from rk_members m join rk_users u on u.id = m.user_id where m.org_id = $1 and not u.service`, org)
	if err != nil {
		return nil, err
	}
	out := map[string]deliveryMember{}
	for _, r := range res.Rows {
		id, _ := r[0].(int64)
		m := deliveryMember{user: id, email: str(r[1]), name: str(r[2]), role: str(r[3]), record: str(r[4]), outlets: meta.StrList(r[5])}
		out[m.email] = m
	}
	return out, nil
}

// MemberActor is the person a delivery recipient is right now (§2): their role, outlets and member record as the
// membership holds them. ok is false when email is no member of org (or an integration key's service member).
func (e *Engine) MemberActor(ctx context.Context, org, email string) (Actor, bool, error) {
	ms, err := e.deliveryMembers(ctx, org)
	if err != nil {
		return Actor{}, false, err
	}
	m, ok := ms[strings.ToLower(strings.TrimSpace(email))]
	if !ok {
		return Actor{}, false, nil
	}
	return m.actor(org), true, nil
}

// MemberLocale is the language and time zone a member reads in (contract 0125): their saved choice over the
// business's; the business's for someone who is no member.
func (e *Engine) MemberLocale(ctx context.Context, org, email string) locale.Locale {
	ms, err := e.deliveryMembers(ctx, org)
	if err != nil {
		return e.BusinessLocale()
	}
	m, ok := ms[strings.ToLower(strings.TrimSpace(email))]
	if !ok {
		return e.BusinessLocale()
	}
	return e.PersonLocale(pg.WithOrg(ctx, org), e.DB, m.user)
}

// MemberPhone is the WhatsApp number of a member: the phone of their member record (`user.phone`, contract 0056 §2),
// read as stored; "" when they have no record, no phone or none that is a phone number.
func (e *Engine) MemberPhone(ctx context.Context, a Actor) string {
	reg := e.Reg()
	m := memberRecord(reg)
	if m == nil || m.Field("phone") == nil || a.UserName == "" || a.UserName == a.ID {
		return ""
	}
	rec, err := e.Get(pg.WithOrg(ctx, a.Org), Actor{Org: a.Org, ID: "system", System: true}, m.Name, a.UserName)
	if err != nil || rec == nil {
		return ""
	}
	return phoneDigits(str(rec["phone"]))
}

// CheckSource returns nil when a may open src now (§5), else the refusal: 404 when it does not exist, 403 when a may
// not open it, 409 view_unusable for a view a cannot use.
func (e *Engine) CheckSource(ctx context.Context, a Actor, src ScheduleSource) error {
	reg := e.Reg()
	switch src.Kind {
	case "dashboard":
		d := reg.Dashboard(src.Name)
		if d == nil {
			return notFound("dashboard " + src.Name)
		}
		if !e.DashboardAllowed(a, d) {
			return Denied("dashboard", "read")
		}
		return nil
	case "report":
		_, err := e.Report(a, src.Name)
		return err
	case "view":
		_, _, err := e.ApplyView(ctx, a, src.Model, src.View, ListOpts{}, true)
		return err
	}
	return scheduleInvalid("bad_source", "Sumber kiriman harus dashboard, laporan atau tampilan tersimpan.")
}

// SourceModels are the models a file of src reads (a dashboard: none here, its export leaves out each widget a may not
// export, contract 0024 §4).
func (e *Engine) SourceModels(src ScheduleSource) []string {
	switch src.Kind {
	case "report":
		if r := e.Reg().Report(src.Name); r != nil {
			return r.ReadModels()
		}
	case "view":
		return []string{src.Model}
	}
	return nil
}

// SourceSkip is the reason a recipient a does not get src in format right now, "" when they do (§2): the source gone,
// not theirs to open, a view they cannot use, or a file without the export grant.
func (e *Engine) SourceSkip(ctx context.Context, a Actor, src ScheduleSource, format string) string {
	if err := e.CheckSource(ctx, a, src); err != nil {
		var se *StatusError
		if errors.As(err, &se) {
			switch {
			case se.Status == 404 && src.Kind == "view" && se.Code == "view_not_found":
				// a view that exists but is not shared with a is theirs not to open; a deleted one is gone
				if _, gerr := store.GetView(pg.WithOrg(ctx, a.Org), e.DB, a.Org, src.Model, src.View); gerr == nil {
					return SkipCannotOpen
				}
				return SkipSourceGone
			case se.Status == 404:
				return SkipSourceGone
			case se.Code == "view_unusable":
				return SkipViewUnusable
			}
		}
		if src.Kind == "view" && e.Reg().Model(src.Model) == nil {
			return SkipSourceGone
		}
		return SkipCannotOpen
	}
	if format != "text" {
		for _, m := range e.SourceModels(src) {
			if !e.CanExportAll(a, m) {
				return SkipCannotExport
			}
		}
	}
	return ""
}

// SourceLabel names src for a caller: the dashboard's or report's label, the view's model and name.
func (e *Engine) SourceLabel(ctx context.Context, org string, src ScheduleSource) string {
	reg := e.Reg()
	switch src.Kind {
	case "dashboard":
		if d := reg.Dashboard(src.Name); d != nil && d.Label.Text() != "" {
			return d.Label.Text()
		}
		return src.Name
	case "report":
		if r := reg.Report(src.Name); r != nil && r.Label.Text() != "" {
			return r.Label.Text()
		}
		return src.Name
	case "view":
		label := src.Model
		if m := reg.Model(src.Model); m != nil && m.Label.Text() != "" {
			label = m.Label.Text()
		}
		if v, err := store.GetView(pg.WithOrg(ctx, org), e.DB, org, src.Model, src.View); err == nil {
			return label + " · " + v.Name
		}
		return label
	}
	return src.Name
}

// SourceLink is the app path of src (§4 summary text).
func SourceLink(src ScheduleSource) string {
	switch src.Kind {
	case "dashboard":
		return "/app/#/d/" + src.Name
	case "report":
		return "/app/#/laporan/" + src.Name
	case "view":
		return "/app/#/r/" + src.Model
	}
	return "/app/"
}

// canManageSchedule: the schedule's owner and the view managers (§5).
func canManageSchedule(a Actor, s store.Schedule) bool {
	return s.Owner == a.ID || strings.EqualFold(s.Owner, a.ID) || IsViewManager(a)
}

func receives(a Actor, s store.Schedule) bool {
	for _, r := range s.Recipients {
		if strings.EqualFold(r, a.ID) {
			return true
		}
	}
	return false
}

// scheduleVisible: owned, received, or any for a view manager (§5).
func scheduleVisible(a Actor, s store.Schedule) bool {
	return canManageSchedule(a, s) || receives(a, s)
}

func (e *Engine) scheduleOut(ctx context.Context, a Actor, s store.Schedule, members map[string]deliveryMember) ScheduleOut {
	src := SourceOf(s)
	utc := func(t *time.Time) *time.Time {
		if t == nil {
			return nil
		}
		u := t.UTC()
		return &u
	}
	out := ScheduleOut{ID: s.ID, Name: s.Name, Owner: s.Owner, Source: src, SourceLabel: e.SourceLabel(ctx, a.Org, src), Cron: s.Cron,
		Timezone: e.scheduleTimezone(), Channel: s.Channel, Format: s.Format, Recipients: []ScheduleRecipient{}, Enabled: s.Enabled,
		NextRunAt: utc(s.NextRunAt), LastRunAt: utc(s.LastRunAt), LastResult: s.LastResult, Mine: strings.EqualFold(s.Owner, a.ID),
		Receiving: receives(a, s), CanEdit: canManageSchedule(a, s), CreatedAt: s.CreatedAt.UTC(), UpdatedAt: s.UpdatedAt.UTC()}
	for _, r := range s.Recipients {
		m, ok := members[r]
		name := m.name
		if name == "" {
			name = r
		}
		out.Recipients = append(out.Recipients, ScheduleRecipient{Email: r, Name: name, Member: ok})
	}
	return out
}

// ListSchedules answers GET /schedules: the schedules a sees, newest first.
func (e *Engine) ListSchedules(ctx context.Context, a Actor) (*ScheduleList, error) {
	rows, err := store.ListSchedules(ctx, e.DB, a.Org)
	if err != nil {
		return nil, err
	}
	members, err := e.deliveryMembers(ctx, a.Org)
	if err != nil {
		return nil, err
	}
	out := &ScheduleList{Data: []ScheduleOut{}, CanSendOthers: IsViewManager(a), Timezone: e.scheduleTimezone(),
		EmailAvailable: e.deliveryEmailOn(), WhatsApp: e.deliveryConnectorOn("whatsapp"), SMS: e.deliveryConnectorOn("sms")}
	for _, s := range rows {
		if scheduleVisible(a, s) {
			out.Data = append(out.Data, e.scheduleOut(ctx, a, s, members))
		}
	}
	return out, nil
}

// deliveryEmailOn: notify.email sends mail (smtp); with log the mail is only logged.
func (e *Engine) deliveryEmailOn() bool {
	d, _ := meta.AsMap(e.Reg().SystemConfig("notify.email"))["driver"].(string)
	return d == "smtp"
}

// deliveryConnectorOn: notify.<ch> (whatsapp, sms) names a connector action (contract 0116 §10, 0136 §4).
func (e *Engine) deliveryConnectorOn(ch string) bool {
	cfg := meta.AsMap(e.Reg().SystemConfig("notify." + ch))
	return str(cfg["call"]) != "" && cfg["enabled"] != false
}

func (e *Engine) visibleSchedule(ctx context.Context, a Actor, id string) (store.Schedule, error) {
	s, err := store.GetSchedule(ctx, e.DB, a.Org, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && !scheduleVisible(a, s) {
		return store.Schedule{}, errScheduleNotFound
	}
	return s, err
}

// GetSchedule returns one schedule as a sees it, or 404 schedule_not_found.
func (e *Engine) GetSchedule(ctx context.Context, a Actor, id string) (*ScheduleOut, error) {
	s, err := e.visibleSchedule(ctx, a, id)
	if err != nil {
		return nil, err
	}
	members, err := e.deliveryMembers(ctx, a.Org)
	if err != nil {
		return nil, err
	}
	out := e.scheduleOut(ctx, a, s, members)
	return &out, nil
}

func oneOf(v string, list []string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// applyScheduleInput copies the keys of in onto s and checks them (§4) as a, who saves it.
func (e *Engine) applyScheduleInput(ctx context.Context, a Actor, s *store.Schedule, in ScheduleInput, members map[string]deliveryMember) error {
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if n == "" || utf8.RuneCountInString(n) > ScheduleMaxName {
			return scheduleInvalid("bad_name", fmt.Sprintf("Nama kiriman wajib diisi, paling banyak %d karakter.", ScheduleMaxName))
		}
		s.Name = n
	}
	if in.Source != nil {
		src := *in.Source
		if !oneOf(src.Kind, DeliveryKinds) {
			return scheduleInvalid("bad_source", "Sumber kiriman harus dashboard, laporan atau tampilan tersimpan.")
		}
		s.Kind, s.Model, s.Source, s.Params = src.Kind, "", "", map[string]any{}
		switch src.Kind {
		case "dashboard":
			if src.Name == "" || src.Model != "" || src.View != "" || len(src.Params) > 0 {
				return scheduleInvalid("bad_source", "Dashboard: isi name, dan period bila perlu.")
			}
			if src.Period < 0 || src.Period > 366 {
				return scheduleInvalid("bad_source", "Periode dashboard 1 sampai 366 hari.")
			}
			// the dashboard's own filters (contract 0122): only those it declares, an outlet of bounded length
			d := e.Reg().Dashboard(src.Name)
			if src.Outlet != "" {
				if d != nil && !contains(d.Filters, "outlet") {
					return scheduleInvalid("bad_source", "Dasbor ini tidak punya saringan outlet.")
				}
				if utf8.RuneCountInString(src.Outlet) > DashMaxOutlet {
					return scheduleInvalid("bad_source", fmt.Sprintf("Outlet paling panjang %d karakter.", DashMaxOutlet))
				}
			}
			if src.Range != "" {
				if !oneOf(src.Range, DashRanges) {
					return scheduleInvalid("bad_source", "Rentang dasbor: yesterday, this_week, last_week, this_month atau last_month.")
				}
				if d != nil && !contains(d.Filters, "date_range") {
					return scheduleInvalid("bad_source", "Dasbor ini tidak punya saringan rentang tanggal.")
				}
				if src.Period != 0 {
					return scheduleInvalid("bad_source", "Dashboard: isi period atau range, tidak keduanya.")
				}
			}
			s.Source = src.Name
			if src.Period > 0 {
				s.Params["period"] = src.Period
			}
			if src.Outlet != "" {
				s.Params["outlet"] = src.Outlet
			}
			if src.Range != "" {
				s.Params["range"] = src.Range
			}
		case "report":
			if src.Name == "" || src.Model != "" || src.View != "" || src.Period != 0 || src.Outlet != "" || src.Range != "" {
				return scheduleInvalid("bad_source", "Laporan: isi name, dan params bila perlu.")
			}
			s.Source = src.Name
			if err := e.checkReportParams(src); err != nil {
				return err
			}
			for k, v := range src.Params {
				s.Params[k] = v
			}
		case "view":
			if src.Model == "" || src.View == "" || src.Name != "" || len(src.Params) > 0 || src.Period != 0 || src.Outlet != "" || src.Range != "" {
				return scheduleInvalid("bad_source", "Tampilan: isi model dan view.")
			}
			s.Model, s.Source = src.Model, src.View
		}
	}
	if in.Cron != nil {
		c := strings.TrimSpace(*in.Cron)
		if _, err := e.nextRun(c, e.Now()); err != nil {
			return scheduleInvalid("bad_cron", "Jadwal tidak bisa dibaca: "+err.Error())
		}
		if !cronOncePerHour(c) {
			return scheduleInvalid("cron_too_often", "Kiriman paling sering sekali sejam: isi satu menit saja (mis. 0 7 * * 1).")
		}
		s.Cron = c
	}
	if in.Channel != nil {
		if !oneOf(*in.Channel, DeliveryChannels) {
			return scheduleInvalid("bad_channel", "Kirim lewat email, whatsapp atau sms.")
		}
		s.Channel = *in.Channel
	}
	if in.Format != nil {
		if !oneOf(*in.Format, DeliveryFormats) {
			return scheduleInvalid("bad_format", "Bentuk kiriman pdf, xlsx atau text.")
		}
		s.Format = *in.Format
	}
	if s.Channel == "whatsapp" && s.Format != "text" {
		return scheduleInvalid("format_channel", "WhatsApp hanya bisa mengirim ringkasan teks.")
	}
	if s.Channel == "sms" && s.Format != "text" { // contract 0136 §4: an SMS carries the summary text, as WhatsApp
		return scheduleInvalid("format_channel", "SMS hanya bisa mengirim ringkasan teks.")
	}
	if in.Recipients != nil {
		seen := map[string]bool{}
		list := []string{}
		for _, r := range *in.Recipients {
			r = strings.ToLower(strings.TrimSpace(r))
			if r == "" || seen[r] {
				continue
			}
			seen[r] = true
			if _, ok := members[r]; !ok {
				return scheduleInvalid("recipient_not_member", "Penerima harus anggota tim: "+r+" bukan anggota.")
			}
			list = append(list, r)
		}
		if len(list) == 0 || len(list) > ScheduleMaxRecipients {
			return scheduleInvalid("bad_recipients", fmt.Sprintf("Isi 1 sampai %d penerima.", ScheduleMaxRecipients))
		}
		sort.Strings(list)
		if !IsViewManager(a) {
			for _, r := range list {
				if !strings.EqualFold(r, a.ID) {
					return &StatusError{Status: 403, Code: "permission_denied",
						Msg: "Kamu hanya bisa menjadwalkan kiriman untuk dirimu sendiri. Pemilik usaha dan kantor pusat bisa mengirim ke anggota lain."}
				}
			}
		}
		s.Recipients = list
	}
	if in.Enabled != nil {
		s.Enabled = *in.Enabled
	}
	return nil
}

// checkReportParams: each parameter is one the report declares, as text of a bounded length (§4).
func (e *Engine) checkReportParams(src ScheduleSource) error {
	if len(src.Params) > ScheduleMaxParams {
		return scheduleInvalid("bad_source", fmt.Sprintf("Paling banyak %d parameter.", ScheduleMaxParams))
	}
	r := e.Reg().Report(src.Name)
	if r == nil {
		return nil // CheckSource says 404
	}
	for k, v := range src.Params {
		known := false
		for _, p := range r.Params {
			known = known || p.Name == k
		}
		if !known {
			return scheduleInvalid("report_param_unknown", "Laporan "+src.Name+" tidak punya parameter "+k+".")
		}
		if len(v) > ScheduleMaxParamValue {
			return scheduleInvalid("report_param_invalid", "Nilai parameter "+k+" terlalu panjang.")
		}
	}
	return nil
}

// recipientWarnings lists the recipients of s who could not receive it right now (§5).
func (e *Engine) recipientWarnings(ctx context.Context, org string, s store.Schedule, members map[string]deliveryMember) []ScheduleWarning {
	src := SourceOf(s)
	var out []ScheduleWarning
	for _, r := range s.Recipients {
		m, ok := members[r]
		if !ok {
			continue
		}
		ra := m.actor(org)
		switch e.SourceSkip(ctx, ra, src, s.Format) {
		case SkipCannotExport:
			out = append(out, ScheduleWarning{Code: "recipient_cannot_export", Email: r, Message: m.display() + " tidak boleh mengunduh data ini, jadi tidak akan menerima filenya."})
			continue
		case "":
		default:
			out = append(out, ScheduleWarning{Code: "recipient_cannot_open", Email: r, Message: m.display() + " tidak bisa membuka sumber ini, jadi tidak akan menerimanya."})
			continue
		}
		if s.Channel == "whatsapp" && e.MemberPhone(ctx, ra) == "" {
			out = append(out, ScheduleWarning{Code: "recipient_no_phone", Email: r, Message: m.display() + " belum punya nomor WhatsApp di data anggotanya."})
		}
		if s.Channel == "sms" && e.MemberPhone(ctx, ra) == "" {
			out = append(out, ScheduleWarning{Code: "recipient_no_phone", Email: r, Message: m.display() + " belum punya nomor ponsel di data anggotanya."})
		}
	}
	return out
}

func (m deliveryMember) display() string {
	if m.name != "" {
		return m.name
	}
	return m.email
}

// CreateSchedule saves a new schedule for a (§5): a may open the source, and sends to others only as a view manager.
func (e *Engine) CreateSchedule(ctx context.Context, a Actor, in ScheduleInput) (*ScheduleOut, error) {
	if in.Name == nil || in.Source == nil || in.Cron == nil || in.Channel == nil || in.Format == nil || in.Recipients == nil {
		return nil, scheduleInvalid("missing", "Isi name, source, cron, channel, format dan recipients.")
	}
	members, err := e.deliveryMembers(ctx, a.Org)
	if err != nil {
		return nil, err
	}
	s := store.Schedule{ID: store.NewScheduleID(), Owner: a.ID, Enabled: true}
	if err := e.applyScheduleInput(ctx, a, &s, in, members); err != nil {
		return nil, err
	}
	if err := e.CheckSource(ctx, a, SourceOf(s)); err != nil {
		return nil, err
	}
	all, own, err := store.CountSchedules(ctx, e.DB, a.Org, a.ID)
	if err != nil {
		return nil, err
	}
	if own >= ScheduleMaxPerOwner || all >= ScheduleMaxPerOrg {
		return nil, &StatusError{Status: 409, Code: "schedule_limit",
			Msg: fmt.Sprintf("Batas kiriman terjadwal tercapai (%d per orang, %d per usaha). Hapus yang tidak dipakai dulu.", ScheduleMaxPerOwner, ScheduleMaxPerOrg)}
	}
	now := e.Now()
	if s.Enabled {
		if s.NextRunAt, err = e.nextRun(s.Cron, now); err != nil {
			return nil, err
		}
	}
	if err := store.InsertSchedule(ctx, e.DB, a.Org, s, now); err != nil {
		return nil, err
	}
	e.auditSchedule(ctx, a, "delivery.created", s)
	return e.savedOut(ctx, a, s.ID, members)
}

func (e *Engine) savedOut(ctx context.Context, a Actor, id string, members map[string]deliveryMember) (*ScheduleOut, error) {
	s, err := store.GetSchedule(ctx, e.DB, a.Org, id)
	if err != nil {
		return nil, err
	}
	out := e.scheduleOut(ctx, a, s, members)
	out.Warnings = e.recipientWarnings(pg.WithOrg(ctx, a.Org), a.Org, s, members)
	return &out, nil
}

// UpdateSchedule changes the keys of in (§5: the owner or a view manager). A changed source is checked as a, the
// recipients' rule as a; a changed cron or a resumed schedule starts from now.
func (e *Engine) UpdateSchedule(ctx context.Context, a Actor, id string, in ScheduleInput) (*ScheduleOut, error) {
	s, err := e.visibleSchedule(ctx, a, id)
	if err != nil {
		return nil, err
	}
	if !canManageSchedule(a, s) {
		return nil, &StatusError{Status: 403, Code: "permission_denied", Msg: "Hanya pembuatnya, pemilik usaha atau kantor pusat yang bisa mengubah kiriman ini."}
	}
	members, err := e.deliveryMembers(ctx, a.Org)
	if err != nil {
		return nil, err
	}
	was := s
	if err := e.applyScheduleInput(ctx, a, &s, in, members); err != nil {
		return nil, err
	}
	if in.Source != nil {
		if err := e.CheckSource(ctx, a, SourceOf(s)); err != nil {
			return nil, err
		}
	}
	if in.Enabled != nil && s.Enabled && len(s.Recipients) == 0 {
		return nil, scheduleInvalid("bad_recipients", fmt.Sprintf("Isi 1 sampai %d penerima.", ScheduleMaxRecipients))
	}
	now := e.Now()
	switch {
	case !s.Enabled:
		s.NextRunAt = nil
	case !was.Enabled || s.Cron != was.Cron || s.NextRunAt == nil:
		if s.NextRunAt, err = e.nextRun(s.Cron, now); err != nil {
			return nil, err
		}
	}
	if err := store.UpdateSchedule(ctx, e.DB, a.Org, s, now); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, errScheduleNotFound
		}
		return nil, err
	}
	e.auditSchedule(ctx, a, "delivery.updated", s)
	return e.savedOut(ctx, a, s.ID, members)
}

// DeleteSchedule removes a schedule (the owner or a view manager).
func (e *Engine) DeleteSchedule(ctx context.Context, a Actor, id string) error {
	s, err := e.visibleSchedule(ctx, a, id)
	if err != nil {
		return err
	}
	if !canManageSchedule(a, s) {
		return &StatusError{Status: 403, Code: "permission_denied", Msg: "Hanya pembuatnya, pemilik usaha atau kantor pusat yang bisa menghapus kiriman ini."}
	}
	if err := store.DeleteSchedule(ctx, e.DB, a.Org, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errScheduleNotFound
		}
		return err
	}
	e.auditSchedule(ctx, a, "delivery.deleted", s)
	return nil
}

// UnsubscribeSchedule takes a out of a schedule's recipients (§5: any recipient, whoever owns it).
func (e *Engine) UnsubscribeSchedule(ctx context.Context, a Actor, id string) error {
	s, err := e.visibleSchedule(ctx, a, id)
	if err != nil {
		return err
	}
	if !receives(a, s) {
		return &StatusError{Status: 409, Code: "not_recipient", Msg: "Kamu bukan penerima kiriman ini."}
	}
	if err := store.RemoveScheduleRecipient(ctx, e.DB, a.Org, id, strings.ToLower(a.ID), e.Now()); err != nil {
		return err
	}
	store.Audit(ctx, e.DB, a.Org, a.ID, "delivery.unsubscribed", "delivery/"+id, fmt.Sprintf("%q: %s stopped receiving it", s.Name, a.ID), nil)
	return nil
}

// RunScheduleNow enqueues a run for the current minute (§6 send now); the unique key keeps one per minute.
func (e *Engine) RunScheduleNow(ctx context.Context, a Actor, id string) (int64, error) {
	s, err := e.visibleSchedule(ctx, a, id)
	if err != nil {
		return 0, err
	}
	if !canManageSchedule(a, s) {
		return 0, &StatusError{Status: 403, Code: "permission_denied", Msg: "Hanya pembuatnya, pemilik usaha atau kantor pusat yang bisa mengirim sekarang."}
	}
	if len(s.Recipients) == 0 {
		return 0, scheduleInvalid("bad_recipients", "Kiriman ini belum punya penerima.")
	}
	if e.Queue == nil {
		return 0, &StatusError{Status: 503, Code: "queue_unavailable", Msg: "Antrean kerja tidak berjalan."}
	}
	slot := e.Now().UTC().Truncate(time.Minute)
	jid, err := e.Queue.Enqueue(ctx, nil, DeliveryJob, a.Org, DeliveryJobArgs(s.ID, slot, a.ID), DeliveryJobOpts(a.Org, s.ID, slot))
	if err != nil {
		return 0, err
	}
	store.Audit(ctx, e.DB, a.Org, a.ID, "delivery.run_now", "delivery/"+id, fmt.Sprintf("%q sent now", s.Name), map[string]any{"job": jid})
	return jid, nil
}

// DeliveryJobArgs are the args of one run's job.
func DeliveryJobArgs(id string, slot time.Time, by string) map[string]any {
	args := map[string]any{"schedule": id, "slot": slot.UTC().Format(time.RFC3339)}
	if by != "" {
		args["by"] = by
	}
	return args
}

// DeliveryJobOpts: one job per schedule and slot across instances (§6), three attempts.
func DeliveryJobOpts(org, id string, slot time.Time) EnqueueOpts {
	return EnqueueOpts{MaxAttempts: 3, UniqueKey: "delivery:" + org + ":" + id + ":" + strconv.FormatInt(slot.Unix(), 10)}
}

// ListScheduleSends answers GET /schedules/{id}/sends (the owner or a view manager).
func (e *Engine) ListScheduleSends(ctx context.Context, a Actor, id string) ([]store.Send, error) {
	s, err := e.visibleSchedule(ctx, a, id)
	if err != nil {
		return nil, err
	}
	if !canManageSchedule(a, s) {
		return nil, &StatusError{Status: 403, Code: "permission_denied", Msg: "Riwayat kiriman hanya untuk pembuatnya, pemilik usaha dan kantor pusat."}
	}
	return store.ListSends(ctx, e.DB, a.Org, id, 100)
}

func (e *Engine) auditSchedule(ctx context.Context, a Actor, kind string, s store.Schedule) {
	summary := fmt.Sprintf("%q: %s %s %s to %s (%s)", s.Name, s.Kind, s.Source, s.Format, strings.Join(s.Recipients, ", "), s.Cron)
	store.Audit(ctx, e.DB, a.Org, a.ID, kind, "delivery/"+s.ID, summary, map[string]any{"kind": s.Kind, "source": s.Source, "model": s.Model,
		"cron": s.Cron, "channel": s.Channel, "format": s.Format, "recipients": s.Recipients, "enabled": s.Enabled})
}

// QueueDeliveryText queues one call job that sends text to phone through system.rk notify.<ch> (whatsapp, contract
// 0116 §10; sms, contract 0136 §4); ok is false when notify.<ch> names no action (the log driver). ref names who sent it
// in the job's args (delivery: <schedule id>); msgID, when notify.<ch>.ref names the action's message id input, is the
// id it carries, so a retried run of the same slot sends the message once.
func (e *Engine) QueueDeliveryText(ctx context.Context, ch, org, phone, text, ref, msgID string) (job int64, ok bool, err error) {
	return e.queueText(ctx, nil, ch, org, phone, text, map[string]any{"delivery": ref}, msgID, "")
}

// queueText is QueueDeliveryText in q's transaction (nil: on its own), with by naming the sender in the job's args;
// unique, when the action sets no key of its own, is the call job's unique key (a reminder's, contract 0145 §5).
func (e *Engine) queueText(ctx context.Context, q pg.Querier, ch, org, phone, text string, by map[string]any, msgID, unique string) (job int64, ok bool, err error) {
	reg := e.Reg()
	cfg := meta.AsMap(reg.SystemConfig("notify." + ch))
	call := str(cfg["call"])
	if call == "" || cfg["enabled"] == false || e.Queue == nil || e.CallTarget == nil {
		return 0, false, nil
	}
	toKey, textKey := str(cfg["to"]), str(cfg["text"])
	if toKey == "" {
		toKey = "to"
	}
	if textKey == "" {
		textKey = "text"
	}
	input := map[string]any{toKey: phone, textKey: text}
	if refKey := str(cfg["ref"]); refKey != "" && msgID != "" {
		input[refKey] = msgID
	}
	c, act, opts, err := e.CallTarget(reg, call, input)
	if err != nil {
		return 0, false, fmt.Errorf("notify.%s %s: %w", ch, call, err)
	}
	if opts.UniqueKey != "" {
		opts.UniqueKey = "call:" + org + ":" + c + "." + act + ":" + opts.UniqueKey
	} else if unique != "" {
		opts.UniqueKey = unique
	}
	args := map[string]any{"connector": c, "action": act, "input": input}
	for k, v := range by {
		args[k] = v
	}
	ctx = pg.WithOrg(ctx, org)
	if e.CallEnvironment != nil {
		var rq pg.Querier = e.DB
		if q != nil { // never a second connection while q's transaction holds locks
			rq = q
		}
		env, err := e.CallEnvironment(ctx, rq, reg, org, c)
		if err != nil {
			return 0, false, err
		}
		if env != "" {
			args["environment"] = env
		}
	}
	id, err := e.Queue.Enqueue(ctx, q, "call", org, args, opts)
	if err != nil {
		return 0, false, fmt.Errorf("notify.%s: queue call: %w", ch, err)
	}
	return id, true, nil
}
