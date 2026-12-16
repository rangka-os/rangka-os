package connectors

import (
	"errors"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0159 §5: an action that takes an amount (a currency input) is refused for an org whose base currency the
// connector does not list (absent: IDR only); actions without an amount, and IDR orgs, go through as before.
func TestCurrencyRefusal(t *testing.T) {
	reg := &meta.Registry{Site: &meta.Site{Config: map[string]any{}}}
	reg.Site.Config["orgs"] = map[string]any{"toko_usd": map[string]any{"name": "USD", "config": map[string]any{"currency": "USD"}}}
	reg.Orgs = map[string]*meta.OrgDoc{"toko_usd": {ID: "toko_usd", Config: map[string]any{"currency": "USD"}}}
	pay := map[string]any{"input": []any{map[string]any{"name": "amount", "type": "currency"}}}
	look := map[string]any{"input": []any{map[string]any{"name": "id", "type": "data"}}}
	doku := map[string]any{"name": "doku"}
	stripe := map[string]any{"name": "stripe_like", "currencies": []any{"USD", "EUR"}}
	if err := currencyRefusal(reg, "kopi", "doku", "create_checkout", doku, pay); err != nil {
		t.Errorf("IDR org to a rupiah connector: %v", err)
	}
	err := currencyRefusal(reg, "toko_usd", "doku", "create_checkout", doku, pay)
	var ce *CallError
	if !errors.As(err, &ce) || ce.Code != "connector_currency" || ce.Retryable || !strings.Contains(ce.Message, "mata uang usaha ini USD") {
		t.Errorf("USD org to a rupiah connector: %v", err)
	}
	if err := currencyRefusal(reg, "toko_usd", "doku", "status", doku, look); err != nil {
		t.Errorf("an action without an amount: %v", err)
	}
	if err := currencyRefusal(reg, "toko_usd", "stripe_like", "charge", stripe, pay); err != nil {
		t.Errorf("a connector that lists USD: %v", err)
	}
	if err := currencyRefusal(reg, "kopi", "stripe_like", "charge", stripe, pay); err == nil {
		t.Error("an IDR org to a connector that lists only USD and EUR went through")
	}
}
