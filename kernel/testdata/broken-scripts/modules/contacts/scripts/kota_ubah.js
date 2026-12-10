function form_change(doc, ctx) {
  form.hide("phone", !doc.city);
  rk.create("customer", { customer_name: "x" });
}
