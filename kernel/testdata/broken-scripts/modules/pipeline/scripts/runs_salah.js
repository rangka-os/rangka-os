async function after_save(doc, ctx) { rk.notify(doc.owner, "Disimpan", doc.name); }
