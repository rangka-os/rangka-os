# UU PDP (Law 27/2022) and personal data in Rangka

Summary for design, **not legal advice**; as of 2026, verify with a lawyer for anything specific.

## The mechanism

- UU 27/2022 on Personal Data Protection applies to every business that processes personal data of people in
  Indonesia, small ones included. Its transition period has ended.
- Processing needs a lawful basis: consent is one; others include performing a contract with the person and a legal
  obligation (tax records, for example).
- Principles: collect for a clear purpose, collect only what that purpose needs, keep it accurate, secure it, keep it
  no longer than needed, and be able to show what you did.
- People have rights: to know, access, correct, and ask for deletion; to withdraw consent.
- Some data is **specific** (more protected): health data, biometric data, children's data, personal financial data,
  criminal records, among others.
- Deadlines in the law: a correction within 3 × 24 hours of the request (Pasal 30 ayat (1)); access to the data and the
  record of its processing within 3 × 24 hours (Pasal 32 ayat (2)); stopping processing after consent is withdrawn within
  3 × 24 hours (Pasal 40 ayat (2)); a deletion has no hour limit (Pasal 43 ayat (2) defers to other laws), and the person
  is told when it is done (Pasal 45).
- A breach must be notified in writing to the people affected and the authority within 3 × 24 hours (Pasal 46 ayat (1)).

## What it means in Rangka

| Principle | Design in Rangka |
| --- | --- |
| Mark it | Every field that holds a person's own data gets `personal: true` (contract 0128): name, phone, e-mail, address, NIK or NPWP of a person, KTP photo, birth date. Only on text-like, date, select, file and password fields (`personal_type`; a password is cleared); a required one must be data, text, email, markdown or richtext (`personal_required`); never a naming token |
| Purpose | Every personal field has a `help` saying why it is kept ("Untuk faktur pajak pembeli orang pribadi") |
| Minimise | Prefer a check field ("KTP sudah dicek") over storing a KTP photo; store NIK only when a document needs it (e-Faktur for a buyer without NPWP) |
| Access by role | `hidden_for` on every role that does not need the field (contract 0027); row conditions (`permissions` with `if:`) so staff see only their own records, as `staff_attendance` does |
| No leaks in messages | Keep contact and identity fields out of notice texts (validator `notice_personal_field`); never repeat them in Zafdoz's replies |
| Retention | Agree with the owner when the data is no longer needed and record it in the field's `help`; submitted tax documents are kept as the tax law requires, personal extras (photos) are removed when the purpose ends |
| Consent | When consent is the basis (marketing WhatsApp, for example), record it: `customer.wa_opt_out` exists for WhatsApp; a company `x_` check field with a date for others. A public form (`portal/<name>.rk`, `type: intake`) that writes a personal field declares `consent:` (contract 0129 §3): the visitor ticks it before sending and the audit keeps which wording they agreed to; without it the validator warns `portal_personal_consent` |
| Rights | The owner records each request in **Permintaan data pribadi** (contract 0128): *Minta salinan* gives a ZIP of the person's records, the records that link them, their history and audit; *Perbaiki data* applies the correction to the person's record through a normal save (a submitted document is cancelled and amended); *Hapus data* replaces the personal fields in place on the person's record and every record that links it, so invoices keep their numbers and amounts. Each request shows its 3 × 24 hour deadline |

Design consequences of the erasure: a model that holds two people's data (a booking with a guest and a staff member)
keeps the second person behind a link to their own record, because an erasure treats every personal field of a record
that links the person as theirs. Archives made before an erasure still hold the data until they expire.

Existing protections to point to rather than rebuild: `customer.npwp`/`nik`/`passport_no` hidden from outlet staff
and cashiers; employee `phone`/`email` visible to owner and head office only (contract 0056); payroll identity only
for finance; attendance selfies and positions readable only by the worker, their outlet supervisor and head office.

## Zafdoz's own handling

- Never ask the owner to paste customers' or employees' NIK, NPWP, photos or salaries into chat. Data goes in through
  forms and imports.
- Zafdoz's memory of the business needs separate consent (contract 0047); never store personal data of customers or
  employees in it.

## Owner phrasing

- "Foto KTP termasuk data pribadi. Kalau tujuannya cuma memastikan penyewa asli, cukup dicentang 'KTP sudah dicek'.
  Kalau tetap mau simpan fotonya, aku buat hanya bisa dilihat yang perlu, dan kita sepakati kapan dihapus."
- "NIK pelanggan cuma perlu kalau dia minta faktur pajak dan tidak punya NPWP."
- "Kalau pelanggan minta datanya dihapus, catat di Permintaan data pribadi. Fakturnya tetap ada untuk pajak, nama dan
  kontaknya yang diganti. Batasnya 3 × 24 jam untuk salinan dan perbaikan."
- "Soal kewajiban hukumnya secara pasti, sebaiknya tanya konsultan hukum. Aku bantu dari sisi sistemnya."

## Escalate ("ini perlu konsultan hukum")

Whether a lawful basis other than consent applies; whether to refuse a deletion request on data kept for tax; health or children's
data; data leaving Indonesia; a suspected breach (tell the owner at once, then a lawyer).
