function api(body, ctx) {
  const rows = rk.find("deal", "stage == 'won'", { fields: ["name", "value"], limit: 200 });
  return { total: rows.reduce((s, r) => s + r.value, 0), at: rk.now(), tz: rk.tz().name };
}
