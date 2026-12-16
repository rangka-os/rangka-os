package locale

// english holds the kernel's own strings in English, keyed by the Indonesian source exactly as the kernel writes it
// (contract 0125 §3). {name} placeholders are filled after the lookup, so both sides keep the same names.
var english = map[string]string{
	// approvals (contract 0066 §5)
	"{what} menunggu persetujuanmu": "{what} is waiting for your approval",
	"{label} · diajukan oleh {who}": "{label} · requested by {who}",
	"{what} disetujui":              "{what} approved",
	"{what} ditolak: {reason}":      "{what} rejected: {reason}",
	"{label} · oleh {who}":          "{label} · by {who}",

	// connectors (contract 0080 §8)
	"{label} perlu disambung ulang":                                    "{label} needs to be reconnected",
	"Panggilan ke {label} ditolak karena kuncinya tidak berlaku lagi.": "A call to {label} was refused because its keys are no longer valid.",

	// sandboxed scripts (contract 0108 §6)
	"Skrip {script} sering gagal": "Script {script} fails often",
	"{bad} dari 20 jalannya yang terakhir gagal. Pertimbangkan mematikannya dari halaman skrip.": "{bad} of its last 20 runs failed. Consider turning it off from the script's page.",
	"Skrip {script} menyerah":                                   "Script {script} gave up",
	"Skrip ini gagal empat kali dan tidak dicoba lagi: {error}": "This script failed four times and will not be tried again: {error}",

	// change sets
	"Perubahan sistem menunggu keputusanmu": "A system change is waiting for your decision",
	"{who}: {title}":                        "{who}: {title}",
	"Perubahan baru":                        "New change",
	"Raka mengusulkan perubahan":            "Raka proposes a change",

	// exceptions (contract 0058 §10)
	"{n} pengecualian baru":           "{n} new exceptions",
	"harga kasir beda":                "till price differs",
	"stok minus":                      "negative stock",
	"nomor perangkat loncat":          "device number skipped",
	"aturan dilewati":                 "rule overridden",
	"perangkat kasir tidak terhubung": "till device offline",
	"lainnya":                         "other",

	// printers of paired devices (contract 0162 §1)
	"Kertas printer habis di {outlet}": "Printer paper ran out at {outlet}",
	"Printer {printer} di perangkat {device} kehabisan kertas. Ganti gulungan kertasnya agar struk bisa dicetak lagi.": "Printer {printer} on device {device} ran out of paper. Replace the roll so receipts can print again.",

	// follows and shares (contract 0151)
	"{by} mengubah {name}":                    "{by} changed {name}",
	"{by} mengajukan {name}":                  "{by} submitted {name}",
	"{by} membatalkan {name}":                 "{by} cancelled {name}",
	"{by} mengubah status {name}":             "{by} changed the status of {name}",
	"Buka {name} untuk melihat perubahannya.": "Open {name} to see what changed.",
	"{author} berkomentar di {name}":          "{author} commented on {name}",
	"{by} membagikan {name} denganmu":         "{by} shared {name} with you",
	"Kamu bisa melihat {name}.":               "You can view {name}.",
	"Kamu bisa melihat dan mengubah {name}.":  "You can view and change {name}.",

	// comments and assignments (contracts 0103, 0113)
	"{author} menyebutmu di {name}":                     "{author} mentioned you on {name}",
	"Asisten (atas nama {author}) menyebutmu di {name}": "The assistant (for {author}) mentioned you on {name}",
	"{by} menugaskanmu di {name}":                       "{by} assigned you on {name}",
	"Formulir masuk: {page}":                            "Form received: {page}",
	"Reservasi masuk: {page}":                           "Booking received: {page}",
	"{name} dari halaman publik":                        "{name} from the public page",
	"Asisten (atas nama {by}) menugaskanmu di {name}":   "The assistant (for {by}) assigned you on {name}",
	"Buka {name} untuk melihat tugasnya.":               "Open {name} to see the task.",
	"Tugas di {record} lewat tenggat":                   "The task on {record} is overdue",
	"Tenggat":                                           "Due",
	"Tenggatnya":                                        "It was due",

	// account notices (contracts 0099 §5, 0100 §7, 0114)
	"Akunmu dikunci sementara": "Your account is locked for a while",
	"Ada beberapa percobaan masuk yang gagal ke akunmu. Kalau itu bukan kamu, ganti kata sandimu dan aktifkan verifikasi dua langkah.": "There were several failed sign-in attempts on your account. If that was not you, change your password and turn on two-step verification.",
	// impersonation for support (contract 0152 §7)
	"{by} melihat aplikasi sebagai kamu": "{by} is viewing the app as you",
	"{by} melihat aplikasi sebagai kamu sampai {until} ({mode}). Alasan: {reason}. Semua yang dilakukan dicatat di log audit.": "{by} is viewing the app as you until {until} ({mode}). Reason: {reason}. Everything done is recorded in the audit log.",
	"{by} selesai melihat sebagai kamu": "{by} stopped viewing as you",
	"{by} selesai melihat aplikasi sebagai kamu. Perubahan yang disimpan atas namamu: {n}. Rinciannya ada di log audit.": "{by} stopped viewing the app as you. Changes saved in your name: {n}. The details are in the audit log.",
	"Tim dukungan ({email})":                "Support team ({email})",
	"hanya melihat":                         "view only",
	"boleh mengubah data atas namamu":       "may change data in your name",
	"Tim dukungan melihat sebagai {member}": "The support team is viewing as {member}",
	"{by} melihat aplikasi sebagai {member} sampai {until} ({mode}). Alasan: {reason}.": "{by} is viewing the app as {member} until {until} ({mode}). Reason: {reason}.",
	"Tim dukungan selesai melihat sebagai {member}":                                     "The support team stopped viewing as {member}",
	"{by} selesai melihat aplikasi sebagai {member}. Perubahan yang disimpan: {n}.":     "{by} stopped viewing the app as {member}. Changes saved: {n}.",
	"Semua sesimu diakhiri": "All your sessions were ended",
	"Semua sesimu diakhiri oleh {by}. Masuk lagi dengan kata sandimu. Kalau kamu tidak memintanya, hubungi pemilik usaha.": "All your sessions were ended by {by}. Sign in again with your password. If you did not ask for this, contact the business owner.",
	"Verifikasi dua langkah diaktifkan": "Two-step verification turned on",
	"Verifikasi dua langkah untuk akunmu diaktifkan pada {at}. Kalau bukan kamu, hubungi pemilik usaha sekarang.":                           "Two-step verification was turned on for your account on {at}. If that was not you, contact the business owner now.",
	"Verifikasi dua langkah untuk akunmu diaktifkan pada {at} dari alamat {ip}. Kalau bukan kamu, hubungi pemilik usaha sekarang.":          "Two-step verification was turned on for your account on {at} from address {ip}. If that was not you, contact the business owner now.",
	"Pemilik lain mengaktifkan verifikasi dua langkah":                                                                                      "Another owner turned on two-step verification",
	"{name} mengaktifkan verifikasi dua langkah pada {at}. Kalau ini tidak wajar, reset verifikasi dua langkahnya di Tim.":                  "{name} turned on two-step verification on {at}. If this looks wrong, reset their two-step verification in Team.",
	"{name} mengaktifkan verifikasi dua langkah pada {at} dari alamat {ip}. Kalau ini tidak wajar, reset verifikasi dua langkahnya di Tim.": "{name} turned on two-step verification on {at} from address {ip}. If this looks wrong, reset their two-step verification in Team.",
	"Verifikasi dua langkahmu direset": "Your two-step verification was reset",
	"Verifikasi dua langkahmu direset oleh {by}. Kalau kamu tidak memintanya, hubungi pemilik usaha.": "Your two-step verification was reset by {by}. If you did not ask for this, contact the business owner.",

	"Verifikasi dua langkahmu direset oleh operator server. Kalau kamu tidak memintanya, hubungi pemilik usaha.": "Your two-step verification was reset by the server operator. If you did not ask for this, contact the business owner.",

	// outbound webhooks (contract 0092 §8)
	"Webhook {label} dijeda":                   "Webhook {label} paused",
	"Webhook {label} dimatikan":                "Webhook {label} turned off",
	"Webhook {label} perlu dikonfirmasi ulang": "Webhook {label} needs to be confirmed again",
	"Lebih dari {n} pengiriman menunggu. Webhook dijeda; naikkan batas per menit atau periksa penerima, lalu nyalakan lagi dan kirim ulang yang dilewati.": "More than {n} deliveries are waiting. The webhook is paused; raise the per-minute limit or check the receiver, then turn it on again and resend the skipped ones.",
	"{n} pengiriman berturut-turut gagal. Periksa alamat penerima lalu nyalakan lagi.":                                                                     "{n} deliveries in a row failed. Check the receiver's address, then turn it on again.",

	// bulk edits (contract 0119 §4)
	"Ubah massal {model} selesai":      "Bulk edit of {model} finished",
	"Ubah massal {model} dibatalkan":   "Bulk edit of {model} cancelled",
	"Ubah massal {model} gagal":        "Bulk edit of {model} failed",
	"{field} diubah di {updated} data": "{field} changed on {updated} records",
	"{failed} gagal":                   "{failed} failed",
	"{skipped} dilewati":               "{skipped} skipped",

	// message and notice values (contract 0116 §5)
	"Ya":    "Yes",
	"Tidak": "No",

	// passkeys (contract 0127 §5)
	"Passkey baru ditambahkan": "New passkey added",
	"Passkey \"{name}\" ditambahkan ke akunmu pada {at}. Kalau bukan kamu, hapus passkey itu di Keamanan dan hubungi pemilik usaha sekarang.":                  "Passkey \"{name}\" was added to your account on {at}. If it was not you, remove that passkey in Security and contact the business owner now.",
	"Passkey \"{name}\" ditambahkan ke akunmu pada {at} dari alamat {ip}. Kalau bukan kamu, hapus passkey itu di Keamanan dan hubungi pemilik usaha sekarang.": "Passkey \"{name}\" was added to your account on {at} from address {ip}. If it was not you, remove that passkey in Security and contact the business owner now.",
	"Pemilik lain menambahkan passkey": "Another owner added a passkey",
	"{who} menambahkan passkey pada {at}. Kalau ini tidak wajar, reset verifikasi dua langkahnya di Tim.":                  "{who} added a passkey on {at}. If this looks wrong, reset their two-step verification in Team.",
	"{who} menambahkan passkey pada {at} dari alamat {ip}. Kalau ini tidak wajar, reset verifikasi dua langkahnya di Tim.": "{who} added a passkey on {at} from address {ip}. If this looks wrong, reset their two-step verification in Team.",
	"Passkey ditolak": "Passkey refused",
	"Passkey \"{name}\" ditolak karena terlihat dipakai dari salinan lain. Hapus passkey itu di Keamanan, lalu buat yang baru. Kalau perlu, akhiri sesi lain.": "Passkey \"{name}\" was refused because it looks used from another copy. Remove that passkey in Security, then create a new one. If needed, end your other sessions.",
	"Passkey dihapus": "Passkey removed",
	"Passkey \"{name}\" dihapus dari akunmu. Kalau bukan kamu, ganti kata sandimu dan hubungi pemilik usaha.": "Passkey \"{name}\" was removed from your account. If it was not you, change your password and contact the business owner.",

	// scheduled delivery (contract 0121 x 0125): a recipient's copy in their language
	"Per {day}":                     "As of {day}",
	"Nilai":                         "Value",
	"Label":                         "Label",
	"Jumlah":                        "Count",
	"Nomor":                         "Number",
	"Periode sebelumnya":            "Previous period",
	"Jumlah dokumen":                "Documents",
	"(sebelumnya {value})":          "(previously {value})",
	"Periode {n} hari sampai {day}": "Last {n} days up to {day}",
	"Periode {from} sampai {to}":    "{from} to {to}",
	"Outlet {outlet}":               "Outlet {outlet}",
	"sebagian baris atau kolom tidak ditampilkan": "some rows or columns are not shown",
	"hanya {n} baris pertama":                     "only the first {n} rows",
	"… dan {n} baris lagi":                        "… and {n} more rows",
	"… {n} baris lagi":                            "… {n} more lines",
	"Tidak ada data.":                             "No data.",
	"Buka di aplikasi: {link}":                    "Open in the app: {link}",
	"File terlalu besar untuk dilampirkan (lebih dari 10 MB). Buka atau unduh dari aplikasi.":       "The file is too large to attach (over 10 MB). Open or download it in the app.",
	"Kamu menerima ini karena terdaftar di kiriman terjadwal \"{name}\". Berhenti menerima: {link}": "You get this because you are a recipient of the scheduled delivery \"{name}\". Stop receiving it: {link}",

	// auto-repeat on a record (contract 0144 §5)
	"{name} dibuat otomatis":                                                                "{name} was made automatically",
	"Salinan {template} untuk {day}.":                                                       "A copy of {template} for {day}.",
	"Salinan otomatis {template} gagal":                                                     "The automatic copy of {template} failed",
	"Pembuat pengulangan sudah tidak di tim ini; pengulangan dimatikan.":                    "The person who set up the repeat is no longer on this team; the repeat is turned off.",
	"Dokumen sumbernya sudah tidak ada; pengulangan dimatikan.":                             "Its source document no longer exists; the repeat is turned off.",
	"Dokumen sumbernya dibatalkan; pengulangan dimatikan.":                                  "Its source document was cancelled; the repeat is turned off.",
	"Pembuat pengulangan tidak bisa lagi membuka dokumen sumbernya; pengulangan dimatikan.": "The person who set up the repeat can no longer open its source document; the repeat is turned off.",
	"Jadwal usaha sedang dijeda.":                                                           "The business's schedules are paused.",

	// personal reminders (contract 0145 §6)
	"Pengingat: {record}":                         "Reminder: {record}",
	"Kamu minta diingatkan tentang {record}.":     "You asked to be reminded about {record}.",
	"Pengingat Rangka: {record}\n{link}":          "Rangka reminder: {record}\n{link}",
	"Pengingat Rangka: {record} — {note}\n{link}": "Rangka reminder: {record} — {note}\n{link}",

	// background report runs (contract 0154 §6)
	"Laporan {report} siap":                  "Report {report} is ready",
	"Laporan {report} gagal disiapkan":       "Report {report} could not be prepared",
	"{rows} baris. Tersimpan sampai {time}.": "{rows} rows. Kept until {time}.",
}
