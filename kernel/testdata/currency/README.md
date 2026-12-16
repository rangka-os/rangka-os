Contract 0159 (base currencies): the billing app of money-apps with a rate feed, a mock rate connector, and a site whose
organisations keep their amounts in IDR (the site) and USD (org toko_usd). broken-currency/site raises tax_needs_idr.
internal/server/currency_test.go copies the flow and the connector into the catalogue to feed rates through a mock
vendor (the fake transport of the action call tests).
