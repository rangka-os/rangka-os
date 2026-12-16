package api

import (
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/money"
)

// Base currencies (contract 0159): the organisation's base currency in /api/v1/meta, and the one place the human
// surfaces (printed tables, exports, imports) turn a stored base amount (whole minor units) into major units.

// currencyMeta is /api/v1/meta's currency: the caller's org base currency, its minor units and whether it is rupiah.
func currencyMeta(reg *meta.Registry, org string) map[string]any {
	code := reg.BaseCurrency(org)
	return map[string]any{"code": code, "minor_units": money.MinorUnits(code), "rupiah": code == money.Base}
}

// baseFmt is how an org writes its base amounts for people: the code and its exponent. The zero value is IDR.
type baseFmt struct {
	code string
	exp  int
}

func baseOf(reg *meta.Registry, org string) baseFmt {
	c := reg.BaseCurrency(org)
	return baseFmt{code: c, exp: money.MinorUnits(c)}
}

func (b baseFmt) rupiah() bool { return b.code == "" || b.code == money.Base }

// major is a stored base amount as people read it, "." as the point: IDR unchanged, USD 125050 as "1250.50" (a
// sum or average that is not whole keeps its extra digits: 1250.5 cents is "12.505"). Text that is not a plain
// number is left as it is.
func (b baseFmt) major(s string) string {
	if b.rupiah() || b.exp == 0 {
		return s
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return money.MajorText(n, b.exp)
	}
	if !plainNumber.MatchString(s) {
		return s
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return s
	}
	r.Quo(r, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(b.exp)), nil)))
	out := strings.TrimRight(r.FloatString(b.exp+6), "0")
	if dot := strings.IndexByte(out, '.'); dot >= 0 && len(out)-dot-1 < b.exp {
		out += strings.Repeat("0", b.exp-(len(out)-dot-1))
	}
	return out
}

// moneyCol reports whether field f is written as a base amount: a currency field (and an IDR twin). An IDR
// organisation also marks money fields as before where a surface did; for another base a money field is an amount in
// its document's currency and is never scaled.
func (b baseFmt) moneyCol(f *meta.Field) bool {
	return f.Type == "currency" || f.Type == "money" && b.rupiah()
}

// kpiCell is a delivery KPI's printed value as a workbook cell: "Rp 1.250.000" is 1250000 as before; a base amount
// of another currency ("USD 1.250,50") is 1250.50.
func kpiCell(v string) string {
	body, neg := strings.CutPrefix(v, "-")
	if code, rest, ok := strings.Cut(body, " "); ok && len(code) == 3 && code != "IDR" && money.ValidCode(code) {
		n := strings.ReplaceAll(strings.ReplaceAll(rest, ".", ""), ",", ".")
		if neg {
			n = "-" + n
		}
		return n
	}
	return strings.TrimPrefix(strings.ReplaceAll(v, ".", ""), "Rp ")
}

// cellOf is a spreadsheet cell of field f: a base amount (currency field or twin) in major units for an org whose
// base is not IDR, anything else as it is.
func (b baseFmt) cellOf(f *meta.Field, s string) string {
	if f == nil || f.Type != "currency" || b.rupiah() {
		return s
	}
	return b.major(s)
}

// Exchange rates (contract 0159 §4).
//
//	GET    /api/v1/fx-rates?currency=USD     every member of the org (not a paired device): the rates, newest first
//	POST   /api/v1/fx-rates                  owners: {currency, rate, date?}; replaces the rate of that day
//	DELETE /api/v1/fx-rates/{currency}/{date} owners

const msgFXOwner = "Hanya pemilik usaha yang bisa mengubah kurs."

// fxCaller admits a signed-in member (owners only when write): never a paired device or the embedded assistant's
// writes. It answers when it refuses.
func fxCaller(w http.ResponseWriter, c *caller, write bool) bool {
	if c.actor.Org == "" || c.p.Via == "pin" {
		writeError(w, http.StatusForbidden, "forbidden", "Kurs hanya untuk anggota usaha yang masuk.")
		return false
	}
	if write && (c.p.Chat || c.p.Via == "ai" || !isOwner(c)) {
		writeError(w, http.StatusForbidden, "forbidden", msgFXOwner)
		return false
	}
	return true
}

func (s *Server) listFXRates(w http.ResponseWriter, r *http.Request, c *caller) {
	if !fxCaller(w, c, false) {
		return
	}
	cur := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("currency")))
	if cur != "" && (len(cur) != 3 || !money.ValidCode(cur)) {
		writeError(w, http.StatusBadRequest, "bad_request", "currency harus tiga huruf besar, misalnya USD")
		return
	}
	out, err := s.Engine.ListFXRates(r.Context(), c.actor, cur)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) saveFXRate(w http.ResponseWriter, r *http.Request, c *caller) {
	if !fxCaller(w, c, true) {
		return
	}
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	for k := range body {
		if k != "currency" && k != "rate" && k != "date" {
			writeError(w, http.StatusBadRequest, "bad_request", "kunci tidak dikenal: "+k)
			return
		}
	}
	out, err := s.Engine.SaveFXRate(r.Context(), c.actor, body["currency"], body["rate"], body["date"])
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deleteFXRate(w http.ResponseWriter, r *http.Request, c *caller) {
	if !fxCaller(w, c, true) {
		return
	}
	cur, day := r.PathValue("currency"), r.PathValue("date")
	if len(cur) != 3 || !money.ValidCode(cur) || len(day) != 10 {
		writeError(w, http.StatusBadRequest, "bad_request", "alamat kurs harus /fx-rates/<KODE>/<YYYY-MM-DD>")
		return
	}
	if _, err := time.Parse("2006-01-02", day); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "alamat kurs harus /fx-rates/<KODE>/<YYYY-MM-DD>")
		return
	}
	if err := s.Engine.DeleteFXRate(r.Context(), c.actor, cur, day); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// moneyNote is the OpenAPI document's sentence on money for org: IDR keeps its sentence; another base names its
// minor units (contract 0159 §6).
func moneyNote(reg *meta.Registry, org string) string {
	if reg.IsRupiahOrg(org) {
		return "Money is integer rupiah in currency fields; a money field holds a decimal text in its own currency."
	}
	b := baseOf(reg, org)
	return "Money is an integer in currency fields: whole minor units of " + b.code + " (10^" + strconv.Itoa(b.exp) +
		" per unit, so 1250 is " + b.code + " " + money.MajorText(1250, b.exp) + "); a money field holds a decimal text in its own currency."
}

// baseUnits names what a base amount counts: "whole rupiah", or "minor units of USD (1/100)".
func (b *oaBuilder) baseUnits() string {
	if b.reg.IsRupiahOrg(b.a.Org) {
		return "whole rupiah"
	}
	c := baseOf(b.reg, b.a.Org)
	return "minor units of " + c.code + " (" + strconv.Itoa(c.exp) + " decimals)"
}
