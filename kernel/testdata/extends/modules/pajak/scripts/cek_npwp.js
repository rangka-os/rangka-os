function validate(doc, ctx) {
  if (doc.total > 5000000 && !doc.npwp) return { error: "NPWP wajib untuk faktur di atas Rp 5.000.000.", field: "npwp" };
}
