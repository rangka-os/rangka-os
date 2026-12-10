# Public forms

A public form is a page anyone can open from a fixed address or a QR code, without an account: a contact form, a
complaint form with a photo, a class registration. What a visitor sends becomes one draft record of a model, under
the business's row-level security. The rules are in
[contract 0109](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0109-open-portal-pages.md) §4 and
[contract 0129](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0129-public-web-forms.md); this page
is the short version.

## Make one in the app

**Pengaturan › Halaman publik › Buat formulir** asks for a title, the model the answers go to, the fields a visitor
fills, which fields keep the visitor's name, phone and e-mail, files, consent and who is told. "Simpan" proposes one
change set that writes `portal/<name>.rk` in the site. A new form that only the owner may share is low risk and
applies at once for someone who may approve; otherwise it waits in Persetujuan › Sistem.

A saved form is closed. The owner switches its address on in the same screen, then copies the address or downloads
the QR. Switching it off keeps the address, so a printed QR never points at another page.

## The file

A module ships forms in `portal/` like any portal page; a business's own forms live in the site's `portal/`. A site
form may only be an `intake` page, and it replaces a module's form of the same name.

```yaml
# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/portal.json
type: intake
model: lead
label: {id: Keluhan pelanggan}
intro: {id: "Ceritakan masalahnya, kami balas dalam 1×24 jam."}
visitor:
  name:  {field: lead_name, required: true}
  phone: {field: phone, required: true}
fields:
  - {field: notes, required: true}
attachments:                    # optional
  max_files: 2                  # 1 to 5, default 3
  max_mb: 5                     # per file, 1 to 10, default 5
  accept: [image]               # image (JPEG, PNG, WebP) and/or pdf
  required: false
consent: {id: "Saya setuju data saya dipakai Toko Sari untuk menanggapi keluhan ini."}
notify: [owner, sales_manager]  # told of every submission (notice kernel.portal.submitted)
thanks: {id: "Terima kasih, keluhan kamu sudah kami terima."}
daily_max: 200                  # submissions per day, default 200
```

- `fields` take text, number, date and time, select, check, phone, e-mail, web address, NPWP, colour and duration
  fields. Links, tables and file fields are refused: a visitor never names records.
- Files become attachments of the created record. The page uploads each one as soon as it is picked
  (`POST /p/<org>/<page>/upload`) and the submit names them; an upload nobody sends is removed after an hour.
- Fields marked `personal: true` show "Data pribadi" on the form. A form that writes one should declare `consent`
  (the validator warns `portal_personal_consent`): the visitor ticks it before sending, and the audit entry keeps a
  hash of the wording they agreed to.
- The notice names the record and the form, never what the visitor typed.

## Spam and limits

There is no third-party captcha. Every form carries a honeypot field and a signed form token that must be at least
2 seconds and at most 10 minutes old. Per visitor address: 5 submissions then one every 30 seconds, 10 uploads then
one every 6 seconds. Per form per day: `daily_max` submissions and `daily_max × max_files` files. Bodies are capped at
8 KB, text fields at 1,000 characters, files at `max_mb`; the kernel reads a file's type from its bytes, never from its
name.
