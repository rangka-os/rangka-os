package engine

import (
	"context"
	"errors"

	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Exchange rates by hand (contract 0159 §4): GET/POST/DELETE /api/v1/fx-rates. Who may write is the API's call
// (owners); the engine keeps the org scope, the checks and the audit.

// FXRateList is GET /fx-rates: the org's base currency and its rates, newest day first.
type FXRateList struct {
	Base       string         `json:"base"`
	MinorUnits int            `json:"minor_units"`
	Data       []store.FXRate `json:"data"`
}

// ListFXRates lists a's org rates in its current base currency, of one currency when currency is not "".
func (e *Engine) ListFXRates(ctx context.Context, a Actor, currency string) (*FXRateList, error) {
	reg := e.Reg()
	out := &FXRateList{Base: reg.BaseCurrency(a.Org), MinorUnits: reg.BaseMinorUnits(a.Org), Data: []store.FXRate{}}
	err := e.run(ctx, a, func(o *op) error {
		list, err := store.ListFXRates(o.ctx, o.tx, a.Org, out.Base, currency, store.FXRateMaxList)
		if err != nil {
			return err
		}
		out.Data = list
		return nil
	})
	return out, err
}

// SaveFXRate sets a rate by hand: currency, rate (text or number) and date (today when empty).
func (e *Engine) SaveFXRate(ctx context.Context, a Actor, currency, rate, date any) (store.FXRate, error) {
	base := e.Reg().BaseCurrency(a.Org)
	x, msg := FXRateInput(base, currency, rate, date, e.todayIn(ctx))
	if msg != "" {
		return store.FXRate{}, &StatusError{Status: 422, Code: "invalid_rate", Msg: msg}
	}
	x.Source, x.SetBy = "manual", a.ID
	var saved store.FXRate
	err := e.run(ctx, a, func(o *op) error {
		var err error
		if saved, err = store.SaveFXRate(o.ctx, o.tx, a.Org, x); err != nil {
			return err
		}
		return store.Audit(o.ctx, o.tx, a.Org, a.ID, "fx_rate.saved", "fx_rate/"+x.Currency+"/"+x.Date,
			"kurs "+x.Currency+" "+x.Date+": "+x.Rate+" "+base, map[string]any{"currency": x.Currency, "date": x.Date, "rate": x.Rate, "base": base})
	})
	return saved, err
}

// DeleteFXRate removes the rate of currency on date; 404 when there is none.
func (e *Engine) DeleteFXRate(ctx context.Context, a Actor, currency, date string) error {
	return e.run(ctx, a, func(o *op) error {
		if err := store.DeleteFXRate(o.ctx, o.tx, a.Org, currency, date); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return &StatusError{Status: 404, Code: "not_found", Msg: "Kurs " + currency + " tanggal " + date + " tidak ada"}
			}
			return err
		}
		return store.Audit(o.ctx, o.tx, a.Org, a.ID, "fx_rate.deleted", "fx_rate/"+currency+"/"+date, "kurs "+currency+" "+date+" dihapus", nil)
	})
}
