// A city in capitals: the form and the server give the same answer.
function validate(doc, ctx) {
  const re = /^[A-Z ]+$/;
  if (doc.city && !re.test(doc.city)) {
    rk.log(`kota ${doc.city} ditolak`, { name: doc.name });
    return { error: "Kota ditulis dengan huruf besar.", field: "city" };
  }
}
