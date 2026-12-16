package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// PaperOutKind is the notice of a printer whose paper ran out (contract 0162 §1).
const PaperOutKind = "kernel.devices.paper_out"

// PaperOut is one printer of a paired device that ran out of paper.
type PaperOut struct {
	Device, DeviceName, DeviceCode, Outlet, Printer string
	At                                              time.Time
}

// NoticePaperOut tells the owner, head office and the members of the device's outlet that a printer ran out of
// paper. The heartbeat calls it once per transition (paper not out → out); the notice id carries the device, the
// printer and the hour, so a printer whose paper flaps out and back tells at most once an hour, and the per-minute
// cap of notices (contract 0066 §3) still applies.
func (e *Engine) NoticePaperOut(ctx context.Context, org string, p PaperOut) error {
	ctx = pg.WithOrg(ctx, org)
	sum := sha256.Sum256([]byte(p.Printer))
	at := p.At.UTC().Truncate(time.Second)
	id := fmt.Sprintf("%s:%s:%s:%d", PaperOutKind, p.Device, hex.EncodeToString(sum[:6]), at.Truncate(time.Hour).Unix())
	device := p.DeviceName
	if device == "" {
		device = p.DeviceCode
	}
	words := func(l locale.Locale) (string, string) {
		v := map[string]string{"printer": p.Printer, "device": device, "outlet": p.Outlet}
		return locale.T(l.Language(), "Kertas printer habis di {outlet}", v),
			locale.T(l.Language(), "Printer {printer} di perangkat {device} kehabisan kertas. Ganti gulungan kertasnya agar struk bisa dicetak lagi.", v)
	}
	title, text := words(e.BusinessLocale())
	return e.run(ctx, Actor{Org: org, ID: "system", System: true}, func(o *op) error {
		emails, err := o.outletMemberEmails(p.Outlet)
		if err != nil {
			return err
		}
		return o.notice(NoticeEvent{ID: id, Kind: PaperOutKind, Severity: "warn",
			To:    NoticeTo{Owner: true, Roles: []string{"head_office"}, Emails: emails, Outlet: p.Outlet},
			Title: title, Text: text, Local: words, Link: "/app/#/pengaturan/perangkat",
			Data: map[string]any{"device": p.Device, "device_code": p.DeviceCode, "outlet": p.Outlet, "printer": p.Printer, "paper": "out"},
			At:   at.Format(time.RFC3339)}, noticeOpts{})
	})
}

// outletMemberEmails are the members assigned to outlet (their rk_members.outlets name it): the people of the outlet.
func (o *op) outletMemberEmails(outlet string) ([]string, error) {
	if outlet == "" {
		return nil, nil
	}
	members, err := o.noticeMembers()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range members {
		if contains(m.outlets, outlet) {
			out = append(out, m.email)
		}
	}
	return out, nil
}
