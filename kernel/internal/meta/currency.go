package meta

import "github.com/rangka-os/rangka-os/kernel/internal/money"

// BaseCurrency is org's base currency (contract 0159): config currency, the org's orgs.<id>.config over the
// site's, IDR when neither sets one. Amounts in currency fields and money twins are whole minor units of it.
func (r *Registry) BaseCurrency(org string) string {
	if c, ok := r.OrgConfig(org, "currency").(string); ok && c != "" {
		return c
	}
	return money.Base
}

// BaseMinorUnits is the exponent of org's base currency: 0 for IDR.
func (r *Registry) BaseMinorUnits(org string) int {
	return money.MinorUnits(r.BaseCurrency(org))
}

// IsRupiahOrg reports whether org's base currency is IDR: the rupiah-only features (PPN, terbilang in rupiah,
// QRIS, XML tax files, connectors that take rupiah) are refused or adapted for any other org (contract 0159 §5).
func (r *Registry) IsRupiahOrg(org string) bool {
	return r.BaseCurrency(org) == money.Base
}

// noRupiahTax is TaxSettings for an org whose base currency is not IDR: PPN is an Indonesian tax on rupiah
// amounts, so the org is never PKP and its PPN rate is 0 (contract 0159 §5). The validator refuses a tax: block
// for such an org (tax_needs_idr), so out holds only the defaults here.
func noRupiahTax(out map[string]any) map[string]any {
	out["ppn_rate"] = int64(0)
	out["pkp"] = false
	out["ppn_fee_only"] = false
	return out
}
