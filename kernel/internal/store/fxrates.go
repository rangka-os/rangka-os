package store

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Exchange rates and the base-currency lock (contract 0159 §4, §2).

// FXRate is one row of rk_fx_rates: Rate units of Base per one unit of Currency on Date.
type FXRate struct {
	Currency  string    `json:"currency"`
	Base      string    `json:"base"`
	Date      string    `json:"date"` // YYYY-MM-DD
	Rate      string    `json:"rate"` // exact decimal text
	Source    string    `json:"source"`
	SetBy     string    `json:"set_by"`
	UpdatedAt time.Time `json:"updated_at"`
}

// FXRateMaxList is the most rows one list returns.
const FXRateMaxList = 500

const fxCols = "currency, base, rate_date::text, rate::text, source, set_by, updated_at"

func scanFX(r []any) FXRate {
	t, _ := r[6].(time.Time)
	return FXRate{Currency: r[0].(string), Base: r[1].(string), Date: r[2].(string), Rate: trimRate(r[3].(string)),
		Source: r[4].(string), SetBy: r[5].(string), UpdatedAt: t}
}

// trimRate drops trailing zeros of numeric(24,10) text: "15873.5000000000" is "15873.5".
func trimRate(s string) string {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return s
	}
	out := r.FloatString(10)
	for len(out) > 1 && out[len(out)-1] == '0' {
		out = out[:len(out)-1]
	}
	if out[len(out)-1] == '.' {
		out = out[:len(out)-1]
	}
	return out
}

// SaveFXRate sets org's rate of currency on date (replacing one set before for that day).
func SaveFXRate(ctx context.Context, q pg.Querier, org string, x FXRate) (FXRate, error) {
	res, err := q.Query(ctx, `insert into rk_fx_rates (org_id, currency, base, rate_date, rate, source, set_by)
		values ($1, $2, $3, $4::date, $5::numeric, $6, $7)
		on conflict (org_id, currency, rate_date) do update set base = excluded.base, rate = excluded.rate,
			source = excluded.source, set_by = excluded.set_by, updated_at = now()
		returning `+fxCols, org, x.Currency, x.Base, x.Date, x.Rate, x.Source, x.SetBy)
	if err != nil {
		return FXRate{}, err
	}
	return scanFX(res.Rows[0]), nil
}

// ListFXRates lists org's rates in base, newest day first, of one currency when currency is not "".
func ListFXRates(ctx context.Context, q pg.Querier, org, base, currency string, limit int) ([]FXRate, error) {
	if limit <= 0 || limit > FXRateMaxList {
		limit = FXRateMaxList
	}
	res, err := q.Query(ctx, "select "+fxCols+` from rk_fx_rates where org_id = $1 and base = $2 and ($3 = '' or currency = $3)
		order by rate_date desc, currency limit $4`, org, base, currency, limit)
	if err != nil {
		return nil, err
	}
	out := make([]FXRate, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanFX(r))
	}
	return out, nil
}

// DeleteFXRate removes org's rate of currency on date; ErrNotFound when there is none.
func DeleteFXRate(ctx context.Context, q pg.Querier, org, currency, date string) error {
	res, err := q.Query(ctx, "delete from rk_fx_rates where org_id = $1 and currency = $2 and rate_date = $3::date returning currency", org, currency, date)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return ErrNotFound
	}
	return nil
}

// FXRateOn is org's newest rate of currency in base on or before date (YYYY-MM-DD) as exact decimal text; ok is
// false when there is none.
func FXRateOn(ctx context.Context, q pg.Querier, org, base, currency, date string) (string, bool, error) {
	res, err := q.Query(ctx, `select rate::text from rk_fx_rates where org_id = $1 and base = $2 and currency = $3 and rate_date <= $4::date
		order by rate_date desc limit 1`, org, base, currency, date)
	if err != nil {
		return "", false, err
	}
	if len(res.Rows) == 0 {
		return "", false, nil
	}
	return trimRate(res.Rows[0][0].(string)), true, nil
}

// ErrBaseCurrencyChanged is returned when config names another base currency for an org whose amounts are kept in
// the one recorded first.
var ErrBaseCurrencyChanged = errors.New("base currency changed")

// LockBaseCurrencies records each org's base currency the first time it is seen (base(org) gives the configured one)
// and refuses a config that names another for an org already recorded. Ruang coba orgs (sandbox) are skipped: they
// are copies that are reset, and follow their site.
func LockBaseCurrencies(ctx context.Context, q pg.Querier, base func(org string) string) error {
	res, err := q.Query(ctx, `select o.id, coalesce(c.code, '') from rk_orgs o left join rk_org_currency c on c.org_id = o.id
		where not coalesce(o.sandbox, false) order by o.id`)
	if err != nil {
		return err
	}
	for _, r := range res.Rows {
		id, had := r[0].(string), r[1].(string)
		want := base(id)
		switch {
		case had == "":
			if _, err := q.Query(ctx, "insert into rk_org_currency (org_id, code) values ($1, $2) on conflict (org_id) do nothing", id, want); err != nil {
				return err
			}
		case had != want:
			return fmt.Errorf("%w: org %s keeps its amounts in %s, config.rk now says currency %s; a base currency cannot change once set (contract 0159 §2)",
				ErrBaseCurrencyChanged, id, had, want)
		}
	}
	return nil
}
