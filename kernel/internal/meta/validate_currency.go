package meta

import "fmt"

// currencyConfig checks config.rk's base currencies (contract 0159 §5): PPN is a rupiah tax, so a tax: block where
// the base currency is not IDR is an error (tax_needs_idr): on the site when its currency is not IDR, and in an org's
// config when the org's currency (its own, else the site's) is not IDR. An org that only inherits the site's tax:
// is fine: the kernel gives it no PPN (TaxSettings). The schema's enum already limits the codes. Twin of
// check_currency_config in rangka_validate.py.
func (v *validator) currencyConfig(path string, c map[string]any) {
	site := baseCode(c)
	if _, set := c["tax"]; set && site != "IDR" {
		v.rep.extra("error", path, "tax", "tax_needs_idr", fmt.Sprintf(`tax (PPN) is for rupiah amounts; currency is %s, so remove tax (contract 0159 §5)`, site))
	}
	orgs := asMap(c["orgs"])
	for _, id := range sortedKeys(orgs) {
		oc, ok := asMap(orgs[id])["config"].(map[string]any)
		if !ok {
			continue
		}
		code := site
		if own, ok := oc["currency"].(string); ok {
			code = own
		}
		if _, set := oc["tax"]; set && code != "IDR" {
			v.rep.extra("error", path, "orgs/"+id+"/config/tax", "tax_needs_idr",
				fmt.Sprintf(`tax (PPN) is for rupiah amounts; org "%s" has currency %s, so remove its tax (contract 0159 §5)`, id, code))
		}
	}
}

// baseCode is a config map's currency, IDR when it sets none (or a value that is not text, which the schema reports).
func baseCode(c map[string]any) string {
	if s, ok := c["currency"].(string); ok {
		return s
	}
	return "IDR"
}
