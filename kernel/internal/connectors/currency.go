package connectors

import (
	"fmt"
	"slices"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/money"
)

// currencyRefusal is the refusal of a call whose action takes an amount (an input of type currency: whole minor units
// of the org's base currency) from an org whose base currency the connector does not list in currencies: (absent:
// [IDR]), contract 0159 §5. A rupiah gateway (DOKU, QRIS) is never sent cents of a USD organisation. An action without
// a currency input, and every call from an IDR organisation to a connector without currencies:, go through as before.
func currencyRefusal(reg *meta.Registry, org, connector, action string, c, a map[string]any) error {
	if reg == nil {
		return nil
	}
	takesAmount := false
	for _, in := range meta.AsList(a["input"]) {
		if meta.Str(meta.AsMap(in), "type") == "currency" {
			takesAmount = true
			break
		}
	}
	if !takesAmount {
		return nil
	}
	base := reg.BaseCurrency(org)
	accepted := []string{money.Base}
	if list := meta.AsList(c["currencies"]); len(list) > 0 {
		accepted = accepted[:0]
		for _, x := range list {
			if s, ok := x.(string); ok {
				accepted = append(accepted, s)
			}
		}
	}
	if slices.Contains(accepted, base) {
		return nil
	}
	return &CallError{Code: "connector_currency", Message: fmt.Sprintf("connector_currency: %s.%s menerima jumlah dalam %v, sedangkan mata uang usaha ini %s",
		connector, action, accepted, base)}
}
