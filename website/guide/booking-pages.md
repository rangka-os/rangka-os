# Booking pages

A booking page lets a customer book a time without a chat: a haircut, a futsal court, a clinic visit. The business
puts one address in its Instagram bio or Google Maps listing; the customer picks a service, a chair or court, a day and
a free hour, types a name and phone number, and gets a receipt link. Two customers can never get the same hour from
the page. The full rules are in
[contract 0130](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0130-booking-portal-pages.md); this page
is the short version.

## Add a page to a module

A booking page is a `portal/<name>.rk` file of `type: booking`. It names the model the customer creates and the
fields of that model the kernel fills; the module never ships HTML.

```yaml
# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/portal.json
type: booking
model: reservasi
label: {id: Reservasi, en: Booking}
anchor: {model: cabang, field: cabang, title: nama}   # optional: one address per outlet
service: {model: layanan, field: layanan, title: nama, duration: durasi, price: harga, filter: "active != false"}
resource: {model: kursi, field: kursi, title: nama, filter: "active != false", anchor: cabang, any: true}
slots:
  start: mulai              # datetime fields of the booking
  end: selesai
  step: 30                  # a start every 30 minutes
  hours:
    mon: ["09:00-12:00", "13:00-21:00"]
    sat: ["08:00-22:00"]    # a day left out is closed
  days: 14                  # how far ahead
  lead: 60                  # minutes from now to the earliest start
closed: {model: hari_libur, date: tanggal}   # rows close their date
visitor:
  name:  {field: nama, required: true}
  phone: {field: hp, required: true}      # required on a booking page
note: catatan
status: {field: status, open: [baru, terkonfirmasi], cancel: batal}
cancel_before: 120          # the customer may cancel from the receipt until 2 hours before
receipt: [harga, bayar]     # fields shown on the receipt; a url field shows as a link
```

- The length of a booking is the service's `duration` (minutes); without a service it is `slots.length`.
- Prices come from the booking model's own computes (for example `harga: {compute: layanan.harga}`), never from the
  customer.
- `capacity` under `slots` lets more than one booking hold the same time (a class with 10 seats).
- `consent` (a text the customer ticks before booking) and `notify` (roles told of each booking) work as on a
  [public web form](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0129-public-web-forms.md); the
  validator warns when a page writes a personal field, such as the customer's phone, without `consent`.

## Switch it on

Installing the module publishes nothing. An owner (or a role in `share`) opens **Pengaturan → Halaman publik**, finds
the page under "Reservasi" and switches its address on; an anchored page gets one address per outlet, such as
`/p/<bisnis>/reservasi/@blok-m`. "Unduh QR" gives a QR of the address for the counter or a flyer.

## What the business sees

Each booking is an ordinary record of the module's model, made by `portal:open:<link>`: it shows on the calendar
view, a flow on create can notify staff, and staff confirm, finish or cancel it by status. Cancelling (by staff or by
the customer from the receipt) frees the hour.

A staff member's own bookings in the app are not checked against each other: the business may double-book on purpose.
A customer's booking always counts every held booking, staff's included.

## Payment

The page does not take payment. A business takes it at the counter, by transfer, or by pressing an action call such as
"Buat link bayar" on the booking (contract 0110); when that writes the payment address to a `url` field listed in
`receipt`, the customer finds it on the receipt they already hold.
