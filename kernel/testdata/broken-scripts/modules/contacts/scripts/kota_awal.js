// A form script: no error expected. It narrows the form and calls only shared reads.
function form_load(doc, ctx) {
  if (!doc.city) form.set("city", "JAKARTA");
  form.message("Isi kota dengan huruf besar.", "info");
  return rk.tz().name;
}
