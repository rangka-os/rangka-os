function validate(doc, ctx) {
  const c = rk.get("customer", doc.name);
  rk.create("customer", { customer_name: "x" });
  form.set("city", "BANDUNG");
  rk.terbang();
  rk.connector("whatsapp", "send", {});
  rk.create("customer", { customer_name: "y" });
  return c.vip ? undefined : { error: "bukan VIP" };
}
