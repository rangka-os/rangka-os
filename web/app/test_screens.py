#!/usr/bin/env python3
"""Live suite for work screens (contract 0030) in the web app against a real kernel (Playwright + Chromium + Go +
PostgreSQL 16).

    python3 web/app/test_screens.py [--keep] [--shots DIR] [-k NAME]

Builds the kernel, serves kernel/testdata/screens (module kerja: screens isi_jam and catat of type entry, antrian
hidden by its if:; module kasir: screen jual of type counter; app kantor binds them with work:) on a throwaway
Postgres, adds staf@contoh.test (role staf, desk: false), mandor@contoh.test (role mandor) and kasir@contoh.test (role
kasir, desk: false), and runs the scenarios test_<name>(browser, ctx) in file order.
A scenario fails on an exception, on a console error, or on an HTTP answer >= 400 it did not expect.

Prints SKIP and exits 0 when Go, Playwright or the PostgreSQL server binaries are missing; any other failure exits 1.
"""
import argparse, json, os, re, shutil, socket, subprocess, sys, tempfile, time, traceback, urllib.parse, urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.abspath(os.path.join(HERE, "..", ".."))
KERNEL = os.path.join(ROOT, "kernel")
PASSWORD = "rangka-demo"  # the demo seed password, test users only
OWNER = ("ceo@saga.co.id", PASSWORD)
STAF = ("staf@contoh.test", PASSWORD)
MANDOR = ("mandor@contoh.test", PASSWORD)
KASIR = ("kasir@contoh.test", PASSWORD)
DAPUR = ("dapur@contoh.test", PASSWORD)
PEKERJA = ("pekerja@contoh.test", PASSWORD)
GURU = ("guru@contoh.test", PASSWORD)
PETUGAS = ("petugas@contoh.test", PASSWORD)
PENAGIH = ("penagih@contoh.test", PASSWORD)
PHONE375 = {"width": 375, "height": 812}
TABLET = {"width": 1024, "height": 768}
PHONE = {"width": 390, "height": 844}
DESK = {"width": 1280, "height": 800}
# The welcome tour (contract 0053 §7a) dims the screen on a person's first visit; every scenario is a fresh browser, so
# the others see the tours as already seen and only test_work_shell_welcome_tour plays it.
TOURS_SEEN = json.dumps({"tours": {t: {"state": "seen", "at": "2026-01-01T00:00:00Z"} for t in ("kenalan", "halaman:mulai")}})


def tours_seen(p):
    p.route("**/api/v1/onboarding/tours", lambda r: r.fulfill(status=200, content_type="application/json", body=TOURS_SEEN)
            if r.request.method == "GET" else r.continue_())


def page_for(browser, ctx, who, viewport, allow=(), tours=False):
    """A fresh context signed in as who; console errors and unexpected HTTP >= 400 are collected in ctx['errors'].
    tours: let the welcome tour start (else every tour reads as seen). allow: URL parts whose HTTP errors (and the
    browser's console line about them) are expected."""
    c = browser.new_context(viewport=viewport, base_url=ctx["base"])
    r = c.request.post("/auth/login", data=json.dumps({"email": who[0], "password": who[1]}), headers={"Content-Type": "application/json"})
    assert r.status == 200, f"login {who[0]}: {r.status}"
    p = c.new_page()
    if not tours:
        tours_seen(p)
    # a 403 is reported below with its URL (the response check), so the browser's own "Failed to load resource" line
    # adds nothing; the shell probes GET /api/v1/catalogue on every load and only the owner may read it (contract 0036)
    def console(m):
        if m.type != "error" or "401" in m.text or "status of 403" in m.text:
            return
        loc = (m.location or {}).get("url", "") if hasattr(m, "location") else ""
        if loc and any(a in loc for a in allow):
            return
        ctx["errors"].append(f"console: {m.text}")
    p.on("console", console)
    def resp(res):
        if res.status == 403 and res.url.endswith("/api/v1/catalogue"):
            return
        if res.status >= 400 and "/auth/" not in res.url and not any(a in res.url for a in allow):
            ctx["errors"].append(f"HTTP {res.status} {res.request.method} {res.url}")
    p.on("response", resp)
    return c, p


def shot(ctx, p, name):
    if ctx["shots"]:
        p.screenshot(path=os.path.join(ctx["shots"], name + ".png"), full_page=True)


def test_staff_lands_on_home_screen_in_work_shell(browser, ctx):
    c, p = page_for(browser, ctx, STAF, PHONE)
    p.goto("/app/")
    p.wait_for_url("**/#/w/isi_jam")
    p.wait_for_selector(".ap-workshell .ap-work-entry")
    assert p.locator(".rk-sidebar, .rk-side").count() == 0, "the work shell has no sidebar"
    bar = p.locator(".ap-workbar a span").all_inner_texts()
    assert bar == ["Isi jam kerja", "Catat"], bar
    assert p.locator(".ap-workbar button").inner_text().strip().startswith("Lainnya")
    assert p.locator("h1").first.inner_text() == "Isi jam kerja"
    shot(ctx, p, "staf-home")
    c.close()


PUSH_PARENT = """<!doctype html><meta charset="utf-8"><title>cloud</title>
<style>html,body,iframe{margin:0;border:0;width:100%;height:100%}</style>
<iframe src="/app/"></iframe>
<script>
window.__ops = []; var st = "off";
addEventListener("message", function (e) {
  var d = e.data; if (!d || d.type !== "rangka:push") return;
  window.__ops.push(d.op);
  if (d.op === "enable") st = "on"; else if (d.op === "disable") st = "off";
  e.source.postMessage({type: "rangka:push-state", id: d.id, state: st}, e.origin);
});
</script>"""


def test_staff_phone_shell_turns_push_on_through_cloud(browser, ctx):
    """Contract 0074 §6: a phone-only staff member in the work shell, framed by Rangka Cloud, finds "Nyalakan
    notifikasi" in the account menu; it asks the parent, and the entry flips to "Matikan notifikasi". Phone, tablet and
    desktop (the rail's account button)."""
    for size, vp in (("hp", PHONE375), ("tablet", TABLET), ("desktop", DESK)):
        c, p = page_for(browser, ctx, STAF, vp)
        p.route("**/parent.html", lambda r: r.fulfill(status=200, content_type="text/html", body=PUSH_PARENT))
        p.goto("/parent.html")
        fr = next(f for f in p.frames if f != p.main_frame)
        fr.wait_for_selector(".ap-workshell .ap-work-entry", timeout=15000)
        p.wait_for_timeout(800)
        acct = fr.locator(".ap-wacct") if size == "hp" else fr.locator(".ap-wme")
        acct.click()
        fr.get_by_role("menuitem", name="Nyalakan notifikasi").wait_for(timeout=5000)
        shot(ctx, p, f"push-staf-menu-{size}")
        fr.get_by_role("menuitem", name="Nyalakan notifikasi").click()
        fr.get_by_text("Notifikasi menyala").wait_for(timeout=5000)
        assert p.evaluate("() => window.__ops").count("enable") == 1
        acct.click()
        fr.get_by_role("menuitem", name="Matikan notifikasi").wait_for(timeout=5000)
        shot(ctx, p, f"push-staf-menyala-{size}")
        c.close()


def test_entry_saves_submits_and_starts_again(browser, ctx):
    c, p = page_for(browser, ctx, STAF, PHONE)
    p.goto("/app/#/w/isi_jam")
    hours = p.locator("#f-jam_kerja-hours")
    hours.fill("7,5")
    p.locator("#f-jam_kerja-note").fill("Shift pagi")
    p.get_by_role("button", name="Simpan & ajukan").click()
    p.wait_for_selector(".ap-work-done li")
    assert hours.input_value() == "", "the form starts empty again"
    assert p.locator("#f-jam_kerja-note").input_value() == ""
    name = p.locator(".ap-work-done li a").first.inner_text()
    rec = c.request.get(f"/api/v1/r/jam_kerja/{name}").json()
    assert rec["hours"] == 7.5 and rec["note"] == "Shift pagi" and rec["docstatus"] == 1, rec
    assert rec["staff"] == STAF[0], "set: staff = user.name filled by the kernel"
    # Enter in a field saves too; the cursor goes back to the first field
    hours.fill("8")
    hours.press("Enter")
    p.wait_for_function("document.querySelectorAll('.ap-work-done li').length === 2")
    shot(ctx, p, "staf-saved")
    c.close()


def test_lainnya_opens_the_desk_lists(browser, ctx):
    c, p = page_for(browser, ctx, STAF, PHONE)
    p.goto("/app/#/w/isi_jam")
    p.get_by_role("button", name="Lainnya").click()
    items = p.locator(".ap-wmore a span").all_inner_texts()
    assert "Jam kerja" in items and "Catatan harian" in items, items
    p.locator(".ap-wmore a", has_text="Jam kerja").click()
    p.wait_for_url("**/#/r/jam_kerja")
    p.get_by_role("link", name="Isi jam kerja").click()
    p.wait_for_url("**/#/w/isi_jam")
    c.close()


def test_entry_without_again_opens_the_record(browser, ctx):
    c, p = page_for(browser, ctx, STAF, PHONE)
    p.goto("/app/#/w/catat")
    p.locator("#f-catatan_harian-text").fill("Stok gula tinggal 2 kg")
    p.get_by_role("button", name="Simpan").click()
    p.wait_for_url("**/#/r/catatan_harian/CAT-*")
    c.close()


def total(c, model):
    return c.request.get(f"/api/v1/r/{model}?limit=1").json()["total"]


def close_cashier_sessions(browser, ctx, who=KASIR):
    """Closes who's open cashier sessions the way the counter does (a tutup_sesi created and submitted), so a scenario
    that opens the counter from "no open session" does not depend on what an earlier scenario left open."""
    c = browser.new_context(base_url=ctx["base"])
    hdr = {"Content-Type": "application/json"}
    try:
        assert c.request.post("/auth/login", data=json.dumps({"email": who[0], "password": who[1]}), headers=hdr).status == 200
        q = urllib.parse.quote("state == 'open' && cashier == '%s'" % who[0])
        for s in c.request.get(f"/api/v1/r/sesi_kasir?limit=50&filter={q}").json()["data"]:
            r = c.request.post("/api/v1/r/tutup_sesi", data=json.dumps({"shift": s["name"], "counted_cash": 0}), headers=hdr)
            assert r.status == 201, r.text()
            r = c.request.post(f"/api/v1/r/tutup_sesi/{r.json()['name']}/submit", data="{}", headers=hdr)
            assert r.status == 200, r.text()
    finally:
        c.close()


def test_offline_press_waits_in_the_queue_and_is_sent_once(browser, ctx):
    c, p = page_for(browser, ctx, STAF, PHONE)
    p.goto("/app/#/w/isi_jam")  # offline: queue
    p.wait_for_selector(".ap-work-entry")
    before = total(c, "jam_kerja")
    c.set_offline(True)
    p.locator("#f-jam_kerja-hours").fill("6")
    p.get_by_role("button", name="Simpan & ajukan").click()
    p.wait_for_selector(".ap-work-count")
    assert p.locator(".ap-work-count").inner_text() == "1 antre"
    assert "Menunggu dikirim" in p.locator(".ap-work-done").inner_text()
    assert p.locator("#f-jam_kerja-hours").input_value() == "", "the form starts again while offline"
    shot(ctx, p, "staf-antre")
    c.set_offline(False)
    p.evaluate("window.dispatchEvent(new Event('online'))")
    p.wait_for_selector(".ap-work-count", state="detached", timeout=20000)
    assert total(c, "jam_kerja") == before + 1
    rows = c.request.get("/api/v1/r/jam_kerja?limit=1&sort=-created_at").json()["data"]
    assert rows[0]["hours"] == 6 and rows[0]["docstatus"] == 1, rows
    ctx["errors"] = [x for x in ctx["errors"] if "ERR_INTERNET_DISCONNECTED" not in x]  # the offline requests themselves
    c.close()


def test_lost_answer_then_press_again_writes_once(browser, ctx):
    # catat has no offline queue: the answer of the first press is lost after the server wrote; pressing again sends
    # the same Idempotency-Key, so the record exists once
    c, p = page_for(browser, ctx, STAF, PHONE, allow=("/api/v1/r/catatan_harian",))
    lost = {"n": 0}
    def drop_answer(route):
        if route.request.method == "POST" and lost["n"] == 0:
            lost["n"] = 1
            route.fetch()  # the kernel writes
            route.abort("connectionreset")  # the phone never hears back
        else:
            route.continue_()
    p.route("**/api/v1/r/catatan_harian", drop_answer)
    p.goto("/app/#/w/catat")
    before = total(c, "catatan_harian")
    p.locator("#f-catatan_harian-text").fill("Gas tinggal satu tabung")
    p.get_by_role("button", name="Simpan").click()
    p.wait_for_selector(".ap-work-err")
    assert "tidak akan tercatat dua kali" in p.locator(".ap-work-err").inner_text()
    assert total(c, "catatan_harian") == before + 1, "the first press did write"
    p.get_by_role("button", name="Simpan").click()
    p.wait_for_url("**/#/r/catatan_harian/CAT-*")
    assert total(c, "catatan_harian") == before + 1, "pressing again wrote nothing new"
    ctx["errors"] = [x for x in ctx["errors"] if "ERR_CONNECTION_RESET" not in x and "Failed to fetch" not in x]
    c.close()


def test_counter_variants_one_tile_and_sheet(browser, ctx):
    # issue #267: items sharing variant_group collapse into one tile; the sheet lists variants with price and stock
    owner, _ = page_for(browser, ctx, OWNER, DESK)
    hdr = {"Content-Type": "application/json"}
    for name, price, label in (("Kaos Polos Kecil", 50000, "Kecil"), ("Kaos Polos Sedang", 55000, "Sedang"), ("Kaos Polos Besar", 60000, "Besar")):
        r = owner.request.post("/api/v1/r/menu", data=json.dumps({"menu_name": name, "category": "Pakaian", "price": price,
                                                                  "variant_group": "KAOS-POLOS", "variant_label": label}), headers=hdr)
        assert r.status == 201, r.text()
    r = owner.request.post("/api/v1/r/menu", data=json.dumps({"menu_name": "Topi Hitam", "category": "Pakaian", "price": 35000}), headers=hdr)
    assert r.status == 201, r.text()
    menus = {m["menu_name"]: m["name"] for m in owner.request.get("/api/v1/r/menu?limit=100").json()["data"]}
    for menu, qty in (("Kaos Polos Kecil", 4), ("Kaos Polos Sedang", 9), ("Kaos Polos Besar", 0)):
        r = owner.request.post("/api/v1/r/stok_menu", data=json.dumps({"menu": menus[menu], "outlet": "Pusat", "qty": qty}), headers=hdr)
        assert r.status == 201, r.text()
    owner.close()
    for size, vp in (("tablet", TABLET), ("phone", PHONE375), ("desktop", DESK)):
        c, p = page_for(browser, ctx, KASIR, vp)
        p.goto("/app/")
        p.wait_for_url("**/#/w/jual")
        p.wait_for_selector(".ap-counter-open, .ap-counter-item")
        if p.locator(".ap-counter-open").count():
            p.locator(".ap-counter-open input").first.fill("100000")
            p.get_by_role("button", name="Buka sesi").click()
            p.wait_for_selector(".ap-counter-item")
        p.wait_for_selector(".ap-counter-item.variants")
        assert p.locator(".ap-counter-item", has_text="Kaos Polos").count() == 1, "one tile for the group of 3 sizes"
        tile = p.locator(".ap-counter-item.variants")
        assert "3 varian" in tile.inner_text() and "mulai" in tile.inner_text(), tile.inner_text()
        assert p.locator(".ap-counter-item", has_text="Topi Hitam").count() == 1
        if ctx["shots"]:
            p.screenshot(path=os.path.join(ctx["shots"], f"variants-tile-{size}.png"))
        tile.click()
        dlg = p.get_by_role("dialog")
        dlg.wait_for()
        rows = dlg.locator("button[data-row]")
        assert rows.count() == 3, rows.count()
        txt = dlg.inner_text()
        assert "Rp 50.000" in txt and "Rp 60.000" in txt and "sisa 4" in txt and "Habis" in txt, txt
        if ctx["shots"]:
            p.screenshot(path=os.path.join(ctx["shots"], f"variants-sheet-{size}.png"))
        if size == "tablet":
            dlg.locator("button[data-row]", has_text="Besar").click()
            assert p.get_by_role("dialog").count() == 0, "picking a variant closes the sheet"
            p.get_by_role("button", name="Bayar Rp 60.000").wait_for()   # Besar is in the order at its own price
            assert "1 di pesanan" in p.locator(".ap-counter-item.variants").get_attribute("aria-label")
        c.close()
    close_cashier_sessions(browser, ctx)  # the session it opened does not carry into the next scenario


def test_counter_open_sell_split_hold_close(browser, ctx):
    close_cashier_sessions(browser, ctx)  # this scenario starts from "no open session", whatever ran before it
    owner, _ = page_for(browser, ctx, OWNER, DESK)
    for name, cat, price, code in (("Kopi susu", "Minuman", 18000, "899001"), ("Es teh", "Minuman", 8000, ""), ("Roti bakar", "Makanan", 15000, "")):
        r = owner.request.post("/api/v1/r/menu", data=json.dumps({"menu_name": name, "category": cat, "price": price, "barcode": code}), headers={"Content-Type": "application/json"})
        assert r.status == 201, r.text()
    # stock per outlet (contract 0039): the open session's outlet is Pusat; Roti bakar has stock only in Cabang
    menus = {m["menu_name"]: m["name"] for m in owner.request.get("/api/v1/r/menu?limit=50").json()["data"]}
    for menu, outlet, qty in (("Kopi susu", "Pusat", 3), ("Es teh", "Pusat", 0), ("Roti bakar", "Cabang", 2)):
        r = owner.request.post("/api/v1/r/stok_menu", data=json.dumps({"menu": menus[menu], "outlet": outlet, "qty": qty}), headers={"Content-Type": "application/json"})
        assert r.status == 201, r.text()
    owner.close()
    c, p = page_for(browser, ctx, KASIR, TABLET)
    p.goto("/app/")
    p.wait_for_url("**/#/w/jual")
    # no open session: count the drawer and open one
    p.wait_for_selector(".ap-counter-open")
    p.locator(".ap-counter-open input").first.fill("100000")
    p.get_by_role("button", name="Buka sesi").click()
    p.wait_for_selector(".ap-counter-item")
    p.wait_for_selector(".ap-counter-left")
    badge = lambda name: p.locator(".ap-counter-item", has_text=name).locator(".ap-counter-left")
    assert badge("Kopi susu").inner_text() == "sisa 3" and badge("Es teh").inner_text() == "Habis", "the Pusat balances"
    assert badge("Roti bakar").count() == 0, "stock of another outlet shows no badge"
    sales_before = total(c, "penjualan")
    # the price changes after the catalogue loaded: the receipt panel shows the server's total and change (audit M1)
    kopi = c.request.get("/api/v1/r/menu?filter=" + urllib.parse.quote("menu_name == 'Kopi susu'")).json()["data"][0]["name"]
    o2, _ = page_for(browser, ctx, OWNER, DESK)
    assert o2.request.patch(f"/api/v1/r/menu/{kopi}", data=json.dumps({"price": 17000}), headers={"Content-Type": "application/json"}).status == 200
    o2.close()
    # a sale in 4 taps: item, item, Bayar, Uang pas. The cart's total is the model's (POST /compute, contract 0034):
    # the catalogue still says 18.000 + 15.000, the breakdown and Bayar say 32.000
    p.locator(".ap-counter-item", has_text="Kopi susu").click()
    p.locator(".ap-counter-item", has_text="Roti bakar").click()
    assert "2 di pesanan" not in p.locator(".ap-counter-item", has_text="Kopi susu").get_attribute("aria-label")
    assert "1 di pesanan" in p.locator(".ap-counter-item", has_text="Kopi susu").get_attribute("aria-label")
    bayar = p.get_by_role("button", name="Bayar Rp 32.000")
    bayar.wait_for()
    assert "Rp 32.000" in p.locator(".ap-counter-sum").inner_text() and "perkiraan" not in p.locator(".ap-counter-sum").inner_text()
    bayar.click()
    assert "Rp 32.000" in p.locator(".ap-counter-pay").inner_text()
    p.get_by_role("button", name="Uang pas").click()
    p.wait_for_selector(".ap-counter-done")
    first = p.locator(".ap-counter-done p").inner_text().split(" · ")[0]
    rec = c.request.get(f"/api/v1/r/penjualan/{first}").json()
    assert rec["docstatus"] == 1 and rec["grand_total"] == 32000 and rec["change_amount"] == 0, rec
    assert "Pembayaran berhasil" in p.locator(".ap-counter-done").inner_text()
    assert p.get_by_role("button", name="Cetak struk").count() == 1
    assert total(c, "penjualan") == sales_before + 1, "computing the cart wrote nothing"
    p.get_by_role("button", name="Pesanan baru").click()
    # hold a bill, scan a barcode into a new one, pay split QRIS + cash
    p.locator(".ap-counter-item", has_text="Es teh").click()
    p.locator(".ap-counter-cust").fill("Meja 3")
    p.get_by_role("button", name="Tahan").click()
    p.locator(".ap-counter-search").fill("899001")
    p.locator(".ap-counter-search").press("Enter")
    p.get_by_role("button", name="Bayar Rp 17.000").click()  # the catalogue reloaded after the sale
    p.locator(".ap-counter-part input").first.fill("10000")
    p.get_by_label("Tunai diterima").fill("20000")
    assert "Rp 13.000" in p.locator(".ap-counter-pay").inner_text()
    p.get_by_role("button", name="Selesai").click()
    p.wait_for_selector(".ap-counter-done")
    second = p.locator(".ap-counter-done p").inner_text().split(" · ")[0]
    rec = c.request.get(f"/api/v1/r/penjualan/{second}").json()
    assert rec["change_amount"] == 13000 and sorted(x["method"] for x in rec["payments"]) == ["cash", "qris"], rec
    # the held bill comes back with its table
    p.get_by_role("button", name="Ditahan · 1").click()
    p.locator(".ap-counter-held button").first.click()
    assert p.locator(".ap-counter-cust").input_value() == "Meja 3"
    assert "Es teh" in p.locator(".ap-counter-lines").inner_text()
    shot(ctx, p, "kasir-keranjang")
    # close blind: the expected cash never shows
    p.get_by_role("button", name="Menu pesanan").click()
    p.get_by_role("menuitem", name="Tutup sesi").click()
    form = p.locator(".ap-counter-close")
    assert "seharusnya Rp" not in form.inner_text()
    form.locator("input").first.fill("150000")
    form.get_by_role("button", name="Tutup sesi").click()
    p.wait_for_selector(".ap-counter-open")
    sessions = c.request.get("/api/v1/r/sesi_kasir?limit=50").json()["data"]
    assert sessions and all(s["state"] == "closed" for s in sessions), sessions
    c.close()


def test_counter_charges_and_split_bill(browser, ctx):
    # rangka-apps#121: dine-in service 5% and PBJT 10% show in the breakdown (Rp 100.000 -> 115.500), and the tender's
    # "Bayar terpisah" splits the bill into parts, one tab per person, each payment row naming its part
    owner, _ = page_for(browser, ctx, OWNER, DESK)
    r = owner.request.post("/api/v1/r/menu", data=json.dumps({"menu_name": "Paket makan malam", "category": "Makanan", "price": 100000}), headers={"Content-Type": "application/json"})
    assert r.status == 201, r.text()
    owner.close()
    for vp, tag in ((PHONE375, "375"), (TABLET, "1024"), (DESK, "1280")):
        c, p = page_for(browser, ctx, KASIR, vp)
        p.goto("/app/")
        p.wait_for_url("**/#/w/jual")
        p.wait_for_selector(".ap-counter-open, .ap-counter-item")
        if p.locator(".ap-counter-open").count():
            p.locator(".ap-counter-open input").first.fill("100000")
            p.get_by_role("button", name="Buka sesi").click()
            p.wait_for_selector(".ap-counter-item")
        p.locator(".ap-counter-item", has_text="Paket makan malam").click()
        if p.locator(".ap-counter-bar").is_visible():  # phone: the order is in a sheet
            p.locator(".ap-counter-bar").click()
        p.locator(".ap-counter-ck-h").click()
        p.locator(".ap-counter-ck-f .rk-select-btn").first.click()
        p.get_by_role("option", name="Makan di sini").click()
        p.locator(".ap-counter-ck-h").click()
        bayar = p.get_by_role("button", name="Bayar Rp 115.500")
        bayar.wait_for()
        sums = p.locator(".ap-counter-sum").inner_text()
        for want in ("Service charge", "5.000", "Pajak restoran", "10.500", "Pembulatan", "Rp 115.500"):
            assert want in sums, (want, sums)
        p.wait_for_timeout(500)  # the buttons' colour transitions settle
        assert "Makan di sini" in p.locator(".ap-counter-ck-h").inner_text(), "the folded checkout line says the label, not dine_in"
        shot(ctx, p, f"kasir-biaya-keranjang-{tag}")
        bayar.click()
        p.get_by_role("button", name="Bayar terpisah").click()
        p.get_by_role("button", name="Tambah orang").click()
        assert "3 orang" in p.locator(".ap-counter-split").inner_text()
        assert "Rp 38.500" in p.locator(".ap-counter-split").inner_text()
        assert p.get_by_role("button", name=re.compile("Belum lunas")).is_disabled()
        for k in (1, 2, 3):
            p.get_by_role("tab", name=re.compile(f"Orang {k}")).click()
            if k == 2:
                p.get_by_role("button", name="QRIS", exact=True).click()
            else:
                p.get_by_role("button", name="Uang pas").click()
        p.wait_for_timeout(500)  # the buttons' colour transitions settle
        shot(ctx, p, f"kasir-bayar-terpisah-{tag}")
        p.get_by_role("button", name="Selesai").click()
        p.wait_for_selector(".ap-counter-done")
        name = p.locator(".ap-counter-done p").inner_text().split(" · ")[0]
        rec = c.request.get(f"/api/v1/r/penjualan/{name}").json()
        assert rec["grand_total"] == 115500 and rec["parties"] == 3 and rec["service_charge"] == 5000 and rec["pbjt"] == 10500, rec
        assert sorted(x["party"] for x in rec["payments"]) == [1, 2, 3], rec["payments"]
        assert sum(x["amount"] for x in rec["payments"]) == 115500, rec["payments"]
        c.close()


def test_counter_split_waits_for_the_real_total(browser, ctx):
    # rangka-apps#121 audit F8: when the kernel's preview fails the total is an estimate without service, PBJT or
    # rounding; "Bayar terpisah" stays off (shares would undershoot party_share) and says why
    for vp, tag in ((PHONE375, "375"), (TABLET, "1024"), (DESK, "1280")):
        c, p = page_for(browser, ctx, KASIR, vp, allow=("/api/v1/compute/",))
        p.route("**/api/v1/compute/**", lambda r: r.fulfill(status=503, content_type="application/json", body='{"error": "unavailable"}'))
        p.goto("/app/")
        p.wait_for_url("**/#/w/jual")
        p.wait_for_selector(".ap-counter-open, .ap-counter-item")
        if p.locator(".ap-counter-open").count():
            p.locator(".ap-counter-open input").first.fill("100000")
            p.get_by_role("button", name="Buka sesi").click()
            p.wait_for_selector(".ap-counter-item")
        p.locator(".ap-counter-item", has_text="Paket makan malam").click()
        if p.locator(".ap-counter-bar").is_visible():  # phone: the order is in a sheet
            p.locator(".ap-counter-bar").click()
        p.wait_for_selector("text=Total (perkiraan)")
        p.get_by_role("button", name=re.compile("^Bayar")).first.click()
        split = p.get_by_role("button", name="Bayar terpisah")
        split.wait_for()
        assert split.is_disabled(), "split stays off while the total is an estimate"
        assert "Total masih perkiraan" in p.locator(".ap-counter-pay").inner_text()
        p.wait_for_timeout(500)  # the buttons' colour transitions settle
        shot(ctx, p, f"r3-kasir-terpisah-perkiraan-{tag}")
        p.get_by_role("button", name="Kembali").click()
        c.close()
    ctx["errors"][:] = [e for e in ctx["errors"] if "/api/v1/compute/" not in e and "503" not in e]


def test_counter_lost_answer_then_press_again_is_one_sale(browser, ctx):
    # jual_online has no offline queue: the submit answer is lost after the server wrote, set: sold_at = now() changes,
    # and the cashier presses Kirim ulang: the same job and keys go again, one cart is one sale (audit WS3 R2-1, R3-1)
    o, _ = page_for(browser, ctx, OWNER, DESK)
    if not o.request.get("/api/v1/r/menu?limit=1").json()["data"]:
        o.request.post("/api/v1/r/menu", data=json.dumps({"menu_name": "Es teh", "category": "Minuman", "price": 8000}), headers={"Content-Type": "application/json"})
    o.close()
    c, p = page_for(browser, ctx, KASIR, TABLET, allow=("/api/v1/r/penjualan",))
    p.goto("/app/#/w/jual_online")
    p.wait_for_selector(".ap-counter-open, .ap-counter-item")
    if p.locator(".ap-counter-open").count():
        p.locator(".ap-counter-open input").first.fill("50000")
        p.get_by_role("button", name="Buka sesi").click()
        p.wait_for_selector(".ap-counter-item")
    before = total(c, "penjualan")
    drops = {"n": 0}
    def drop_submit(route):
        if route.request.method == "POST" and drops["n"] == 0:
            drops["n"] = 1
            route.fetch()
            route.abort("connectionreset")
        else:
            route.continue_()
    p.route("**/api/v1/r/penjualan/*/submit", drop_submit)
    p.locator(".ap-counter-item").first.click()
    p.locator(".ap-counter-foot").get_by_role("button").last.click()  # Bayar
    p.get_by_role("button", name="Uang pas").click()
    p.wait_for_selector(".ap-counter-cart .ap-work-err")
    assert "tidak akan tercatat dua kali" in p.locator(".ap-counter-cart .ap-work-err").inner_text()
    # locked: no tender to change, a tapped item does not change the cart (audit WS3 R3-1)
    assert p.get_by_role("button", name="Selesai").count() == 0 and p.get_by_role("button", name="Uang pas").count() == 0
    lines = p.locator(".ap-counter-lines").inner_text()
    p.locator(".ap-counter-item").nth(1).click() if p.locator(".ap-counter-item").count() > 1 else p.locator(".ap-counter-item").first.click()
    assert p.locator(".ap-counter-lines").inner_text() == lines
    assert p.get_by_role("button", name="Tutup sesi").count() == 0, "no closing while a sale is pending"
    # a reload keeps the pending sale locked with its cart
    p.reload()
    p.get_by_role("button", name="Kirim ulang").wait_for()
    assert p.locator(".ap-counter-lines").inner_text() == lines
    time.sleep(1.2)  # now() moves on
    p.get_by_role("button", name="Kirim ulang").click()
    p.wait_for_selector(".ap-counter-done")
    sales = c.request.get("/api/v1/r/penjualan?limit=5&sort=-created_at").json()["data"]
    assert total(c, "penjualan") == before + 1 and sales[0]["docstatus"] == 1, sales
    ctx["errors"] = [x for x in ctx["errors"] if "ERR_CONNECTION_RESET" not in x and "Failed to fetch" not in x]
    c.close()


def test_lost_answer_on_queue_screen_is_replayed_once(browser, ctx):
    # isi_jam queues: the server writes, the answer is lost, the job waits; its replay (with _occurred_at) answers the
    # stored result instead of a conflict, and the record ends submitted, once (audit WS2 F1)
    c, p = page_for(browser, ctx, STAF, PHONE, allow=("/api/v1/r/jam_kerja",))
    lost = {"n": 0}
    def drop_answer(route):
        if route.request.method == "POST" and lost["n"] == 0:
            lost["n"] = 1
            route.fetch()
            route.abort("connectionreset")
        else:
            route.continue_()
    p.route("**/api/v1/r/jam_kerja", drop_answer)
    p.goto("/app/#/w/isi_jam")
    before = total(c, "jam_kerja")
    p.locator("#f-jam_kerja-hours").fill("5")
    p.get_by_role("button", name="Simpan & ajukan").click()
    p.wait_for_selector(".ap-work-count")
    p.evaluate("window.dispatchEvent(new Event('online'))")
    p.wait_for_selector(".ap-work-count", state="detached", timeout=20000)
    assert p.locator(".ap-work-queue .ap-work-err").count() == 0, p.locator(".ap-work-queue").inner_text()
    assert total(c, "jam_kerja") == before + 1
    rows = c.request.get("/api/v1/r/jam_kerja?limit=1&sort=-created_at").json()["data"]
    assert rows[0]["hours"] == 5 and rows[0]["docstatus"] == 1, rows
    ctx["errors"] = [x for x in ctx["errors"] if "ERR_CONNECTION_RESET" not in x and "Failed to fetch" not in x]
    c.close()


TV = {"width": 1920, "height": 1080}
# A Web Audio stand-in: suspended until resume() (the browser's autoplay rule), counts every tone started.
FAKE_AUDIO = """
window.__tones = 0;
window.AudioContext = function () {
  var self = this; this.state = 'suspended'; this.currentTime = 0; this.destination = {};
  this.resume = function () { self.state = 'running'; return Promise.resolve(); };
  var node = function () { return { connect: function () {}, gain: { setValueAtTime: function () {}, exponentialRampToValueAtTime: function () {} },
    frequency: {}, start: function () { window.__tones++; }, stop: function () {} }; };
  this.createOscillator = node; this.createGain = node;
};
"""


def kitchen_setup(browser, ctx):
    """A menu and a cashier page that writes tickets with rows (tiket_dapur: line_status, held per row)."""
    o, _ = page_for(browser, ctx, OWNER, DESK)
    menu = o.request.get("/api/v1/r/menu?limit=1").json()["data"]
    if not menu:  # run alone (-k): make one
        o.request.post("/api/v1/r/menu", data=json.dumps({"menu_name": "Nasi goreng", "category": "Makanan", "price": 25000}), headers={"Content-Type": "application/json"})
        menu = o.request.get("/api/v1/r/menu?limit=1").json()["data"]
    o.close()
    k, _ = page_for(browser, ctx, KASIR, PHONE)

    def ticket(table, rows):
        r = k.request.post("/api/v1/r/tiket_dapur", data=json.dumps({"table_no": table, "items": [dict({"menu": menu[0]["name"]}, **x) for x in rows]}),
                           headers={"Content-Type": "application/json"})
        assert r.status == 201, r.text()
        return r.json()["name"]
    return k, ticket


def row_state(c, name):
    return [(x["qty"], x.get("line_status"), bool(x.get("held"))) for x in c.request.get(f"/api/v1/r/tiket_dapur/{name}").json()["items"]]


def test_kitchen_rows_steps_undo_stale_and_recall(browser, ctx):
    # contract 0077: a tap moves one row, "Semua siap" the rest, Urungkan for 5 seconds, a stale row write is refused,
    # held rows wait greyed with no button, totals count what is left, Baru selesai brings a ticket back
    k, ticket = kitchen_setup(browser, ctx)
    t1 = ticket("Meja R1", [{"qty": 2, "note": "pedas"}, {"qty": 1}, {"qty": 3, "held": True}])
    c, p = page_for(browser, ctx, DAPUR, TABLET, allow=("/api/v1/r/tiket_dapur/",))
    p.goto("/app/#/w/dapur")
    card = p.locator(".ap-qcard", has_text="Meja R1")
    card.wait_for()
    assert card.locator(".ap-qrow").count() == 3, card.inner_text()
    assert card.locator(".ap-qrow-muted").count() == 1 and card.locator(".ap-qrow-muted .ap-qrow-verb").count() == 0, "a held row has no button"
    first = card.locator("button.ap-qrow", has_text="pedas")
    assert "Proses" in first.inner_text()
    first.click()
    card.locator("button.ap-qrow", has_text="pedas").locator(".ap-lz", has_text="Diproses").wait_for()
    p.get_by_role("button", name="Urungkan").click()
    p.wait_for_timeout(800)
    assert row_state(c, t1)[0][1] == "new", row_state(c, t1)
    p.reload(); card.wait_for()
    # Proses then Siap on one row: it leaves the card; the second row is still Baru
    card.locator("button.ap-qrow", has_text="pedas").click()
    card.locator("button.ap-qrow", has_text="pedas").locator(".ap-lz", has_text="Diproses").wait_for()
    p.wait_for_timeout(600)
    card.locator("button.ap-qrow", has_text="pedas").click()
    card.locator(".ap-qrow", has_text="pedas").wait_for(state="detached")
    assert [s for _, s, _ in row_state(c, t1)] == ["ready", "new", "new"], row_state(c, t1)
    assert c.request.get(f"/api/v1/r/tiket_dapur/{t1}").json()["items"][0].get("ready_at"), "now() stamps ready_at"
    # totals: what is still to make, held apart
    p.get_by_role("button", name="Total item").click()
    tot = p.locator(".ap-qtotals").inner_text()
    assert "Total item" in tot and "ditahan" in tot, tot
    shot(ctx, p, "dapur-rows-tablet")
    # a stale tablet: another device moved the second row; this screen's tap is refused and the card reloads
    frozen = {}
    def freeze(route):
        if route.request.method == "GET" and "frozen" in frozen:
            route.fulfill(status=200, content_type="application/json", body=frozen["frozen"])
        else:
            resp = route.fetch()
            if route.request.method == "GET":
                frozen["last"] = resp.text()
            route.fulfill(response=resp)
    p.route("**/api/v1/r/tiket_dapur?*", freeze)
    p.wait_for_timeout(6000)
    frozen["frozen"] = frozen["last"]
    rows = c.request.get(f"/api/v1/r/tiket_dapur/{t1}").json()["items"]
    rows[1]["line_status"] = "in_progress"
    assert c.request.patch(f"/api/v1/r/tiket_dapur/{t1}", data=json.dumps({"items": rows}), headers={"Content-Type": "application/json"}).status == 200
    card.locator("button.ap-qrow").nth(0).click()
    p.wait_for_selector("text=sudah diubah di perangkat lain")
    assert [s for _, s, _ in row_state(c, t1)] == ["ready", "in_progress", "new"], "the stale write changed nothing"
    p.unroute("**/api/v1/r/tiket_dapur?*")
    ctx["errors"] = [x for x in ctx["errors"] if "409" not in x]
    # recall: the ticket marked ready (stored status in this fixture) is listed; Kembalikan sets its ready rows back
    assert c.request.patch(f"/api/v1/r/tiket_dapur/{t1}", data=json.dumps({"status": "ready"}), headers={"Content-Type": "application/json"}).status == 200
    p.reload()
    p.get_by_role("button", name=re.compile(r"Baru selesai \(\d+\)")).click()
    p.locator(".ap-qrecall-row", has_text="Meja R1").get_by_role("button", name="Kembalikan").click()
    p.wait_for_timeout(1000)
    assert [s for _, s, _ in row_state(c, t1)] == ["in_progress", "in_progress", "new"], row_state(c, t1)
    k.close()


def test_kitchen_pass_fire_and_hand_over_offline_queue(browser, ctx):
    # contract 0077: the pass joins tickets by table, fires a held row (Lepas), hands over ready rows; offline, a row
    # write waits in the outbox and is sent when the connection is back
    k, ticket = kitchen_setup(browser, ctx)
    a = ticket("Meja P5", [{"qty": 1, "line_status": "ready"}, {"qty": 2, "held": True}])
    b = ticket("Meja P5", [{"qty": 1, "line_status": "in_progress"}])
    c, p = page_for(browser, ctx, DAPUR, TABLET, allow=("/api/v1/r/tiket_dapur/",))
    p.goto("/app/#/w/pass")
    card = p.locator(".ap-qcard", has_text="Meja P5")
    card.wait_for()
    assert p.locator(".ap-qcard", has_text="Meja P5").count() == 1, "one card per table across tickets"
    assert card.locator(".ap-qrow").count() == 3
    card.locator("button.ap-qrow", has_text="Lepas").click()
    p.wait_for_timeout(1000)
    assert row_state(c, a)[1][2] is False, row_state(c, a)
    card.get_by_role("button", name=re.compile("Serahkan yang siap")).click()
    p.wait_for_timeout(1000)
    assert row_state(c, a)[0][1] == "done", row_state(c, a)
    shot(ctx, p, "pass-tablet")
    # Urungkan after the step took the card off the list (its last row handed over): the device's own copy is undone
    e = ticket("Meja P6", [{"qty": 1, "line_status": "ready"}])
    card6 = p.locator(".ap-qcard", has_text="Meja P6")
    card6.wait_for(timeout=15000)
    card6.get_by_role("button", name=re.compile("Serahkan yang siap")).click()
    p.wait_for_timeout(1000)
    assert row_state(c, e)[0][1] == "done", row_state(c, e)
    p.locator(".ap-qsnack").get_by_role("button", name="Urungkan").click()
    p.wait_for_timeout(1200)
    assert row_state(c, e)[0][1] == "ready", ("undo after the card left the list", row_state(c, e))
    # offline: the tap is shown at once and waits; back online it is sent
    p.context.set_offline(True)
    rows_b = c.request.get(f"/api/v1/r/tiket_dapur/{b}").json()["items"]
    assert rows_b[0]["line_status"] == "in_progress"
    p.goto("/app/#/w/dapur") if False else None
    c2, d = page_for(browser, ctx, DAPUR, TABLET, allow=("/api/v1/r/tiket_dapur/",))
    d.goto("/app/#/w/dapur")
    dcard = d.locator(".ap-qcard", has_text="Meja P5").filter(has=d.locator("button.ap-qrow", has_text="Siap"))
    dcard.first.wait_for()
    d.context.set_offline(True)
    dcard.first.locator("button.ap-qrow", has_text="Siap").click()
    d.wait_for_timeout(1500)
    assert c.request.get(f"/api/v1/r/tiket_dapur/{b}").json()["items"][0]["line_status"] == "in_progress", "not sent while offline"
    d.context.set_offline(False)
    d.evaluate("window.dispatchEvent(new Event('online'))")
    deadline = time.time() + 20
    while time.time() < deadline and c.request.get(f"/api/v1/r/tiket_dapur/{b}").json()["items"][0]["line_status"] != "ready":
        d.wait_for_timeout(500)
    assert c.request.get(f"/api/v1/r/tiket_dapur/{b}").json()["items"][0]["line_status"] == "ready", "sent once back online"
    ctx["errors"] = [x for x in ctx["errors"] if "ERR_INTERNET_DISCONNECTED" not in x and "Failed to fetch" not in x and "net::" not in x]
    p.context.set_offline(False)
    k.close()


def test_kitchen_tv_mode_tone_badge_and_guest_board(browser, ctx):
    # rangka-apps#131: dark (screen theme), one tone when a row the station can work appears (also a fired held row),
    # the rail badge counts open tickets, TV sizes; the guest board (siap_ambil) is read-only
    k, ticket = kitchen_setup(browser, ctx)
    ticket("Meja TV 1", [{"qty": 1}])
    c, p = page_for(browser, ctx, DAPUR, TV, allow=("/api/v1/r/tiket_dapur/",))
    p.add_init_script(FAKE_AUDIO)
    p.goto("/app/")
    p.wait_for_url("**/#/w/dapur")
    p.wait_for_selector(".ap-qcard")
    assert p.evaluate("document.documentElement.getAttribute('data-theme')") == "dark"
    size = p.evaluate("parseFloat(getComputedStyle(document.querySelector('.ap-qrow')).fontSize)")
    assert size >= 22, f"row text {size}px on a TV"
    assert p.locator(".ap-qtotals").count() == 1, "Total item is open by default on a TV"
    badge = p.locator(".ap-workbar a[href='#/w/dapur'] .ap-tabbar-n")
    badge.wait_for()
    p.get_by_role("button", name="Nyalakan suara").click()
    p.get_by_role("button", name="Nyalakan suara").wait_for(state="detached")
    assert p.evaluate("window.__tones") == 0, "the first load does not sound"
    held = ticket("Meja TV 2", [{"qty": 1, "held": True}])
    p.locator(".ap-qcard", has_text="Meja TV 2").wait_for(timeout=12000)
    p.wait_for_timeout(500)
    assert p.evaluate("window.__tones") == 0, "a held row is not something to make yet: no tone"
    rows = c.request.get(f"/api/v1/r/tiket_dapur/{held}").json()["items"]
    rows[0]["held"] = False
    assert c.request.patch(f"/api/v1/r/tiket_dapur/{held}", data=json.dumps({"items": rows}), headers={"Content-Type": "application/json"}).status == 200
    p.wait_for_function("window.__tones > 0", timeout=12000)
    tones = p.evaluate("window.__tones")
    p.wait_for_timeout(6000)
    assert p.evaluate("window.__tones") == tones, "one tone per new row"
    shot(ctx, p, "dapur-tv")
    p.goto("/app/#/w/pass")
    p.wait_for_selector(".ap-qcard")
    shot(ctx, p, "pass-tv")
    p.goto("/app/#/w/siap_ambil")
    p.wait_for_selector(".ap-queue-board .ap-queue-card")
    assert p.locator(".ap-queue button.rk-btn").count() == 0, "no steps on the board"
    shot(ctx, p, "siap-ambil-tv")
    p.goto("/app/#/r/tiket_dapur")
    p.wait_for_function("document.documentElement.getAttribute('data-theme') !== 'dark'")
    k.close()


def test_owner_keeps_dashboard_home_with_kerja_group(browser, ctx):
    c, p = page_for(browser, ctx, OWNER, DESK)
    p.goto("/app/")
    p.wait_for_url("**/#/r/jam_kerja")  # testdata has no dashboards: the first menu list stays the owner's home
    side = p.locator(".rk-sidebar, nav").first.inner_text()
    assert "Kerja" in side, side
    # with ten bound screens the Kerja group may start folded; meta lists them all for the owner
    work = [w["screen"] for w in c.request.get("/api/v1/meta").json()["work"]]
    assert work[:2] == ["isi_jam", "catat"] and "rute_tagih" in work, work
    assert p.locator(".ap-workshell").count() == 0
    p.goto("/app/#/w/catat")
    p.wait_for_selector(".ap-work-entry")
    shot(ctx, p, "owner-kerja")
    c.close()


def test_role_without_screens_sees_no_kerja_and_404(browser, ctx):
    c, p = page_for(browser, ctx, MANDOR, DESK, allow=("/api/v1/screens/isi_jam",))
    p.goto("/app/")
    p.wait_for_url("**/#/r/jam_kerja")
    assert "Isi jam kerja" not in p.locator("body").inner_text()
    p.goto("/app/#/w/isi_jam")
    p.wait_for_selector("text=Halaman tidak ditemukan")
    assert c.request.get("/api/v1/screens/isi_jam").status == 404
    c.close()


FIT_JS = """(minTouch) => {
  const W = innerWidth, small = [];
  for (const el of document.querySelectorAll('button, a[href], input, select, textarea, [role=button]')) {
    if (el.tagName === 'INPUT' && el.type === 'hidden') continue;
    const cs = getComputedStyle(el), r = el.getBoundingClientRect();
    if (cs.visibility === 'hidden' || cs.display === 'none' || !r.width || !r.height) continue;
    if (r.bottom < 0 || r.top > innerHeight || r.right < 0 || r.left > W) continue;
    if (Math.min(r.height, r.width) < minTouch - 0.5) small.push((el.getAttribute('aria-label') || el.textContent || el.tagName).trim().slice(0, 24) + ' ' + Math.round(r.width) + 'x' + Math.round(r.height));
  }
  return {sw: document.documentElement.scrollWidth, W, small};
}"""
POS_SIZES = {"phone": {"width": 375, "height": 812}, "tablet-portrait": {"width": 834, "height": 1194},
             "tablet": {"width": 1194, "height": 834}, "desk": DESK}


def test_counter_fits_phone_and_tablet(browser, ctx):
    """The counter at the rangka.pen POS sizes (phone 375, tablet portrait 834, tablet landscape 1194, desk): no
    sideways page scroll, and on touch sizes every control is at least 44px in both directions."""
    o, _ = page_for(browser, ctx, OWNER, DESK)
    if not o.request.get("/api/v1/r/menu?limit=1").json()["data"]:
        o.request.post("/api/v1/r/menu", data=json.dumps({"menu_name": "Es teh", "category": "Minuman", "price": 8000}), headers={"Content-Type": "application/json"})
    o.close()
    problems = []
    for size, vp in POS_SIZES.items():
        touch = size != "desk"
        c = browser.new_context(viewport=vp, base_url=ctx["base"], is_mobile=size == "phone", has_touch=touch)
        assert c.request.post("/auth/login", data=json.dumps({"email": KASIR[0], "password": KASIR[1]}), headers={"Content-Type": "application/json"}).status == 200
        p = c.new_page()
        tours_seen(p)
        p.on("console", lambda m: m.type == "error" and "401" not in m.text and "status of 403" not in m.text and ctx["errors"].append(f"console: {m.text}"))
        p.goto("/app/#/w/jual")
        p.wait_for_selector(".ap-counter-open, .ap-counter-item")
        if p.locator(".ap-counter-open").count():
            shot(ctx, p, f"kasir-buka-{size}")
            p.locator(".ap-counter-open input").first.fill("50000")
            p.get_by_role("button", name="Buka sesi").click()
            p.wait_for_selector(".ap-counter-item")
        p.locator(".ap-counter-item").first.click()
        p.wait_for_timeout(400)
        states = [("katalog", None)]
        if p.locator(".ap-counter-bar").is_visible():  # phone and tablet portrait: the order opens as a sheet
            states.append(("pesanan", lambda: p.locator(".ap-counter-bar").click()))
        states.append(("bayar", lambda: p.locator(".ap-counter-foot").get_by_role("button").last.click()))
        for name, go in states:
            if go:
                go()
                p.wait_for_timeout(400)
            m = p.evaluate(FIT_JS, 44 if touch else 0)
            if m["sw"] > m["W"]:
                problems.append(f"{size} {name}: page scrolls sideways ({m['sw']} > {m['W']})")
            if m["small"]:
                problems.append(f"{size} {name}: touch targets under 44px: {m['small'][:8]}")
            shot(ctx, p, f"kasir-{name}-{size}")
        c.close()
    assert not problems, "\n".join(problems)


# ---------------------------------------------------------------- WS5-WS9 (scan, clock, roll, handover, route) and "Ajukan"
PNG = bytes.fromhex("89504e470d0a1a0a0000000d4948445200000010000000100802000000909168360000001649444154789c63d8521145126218d530aa61f86a0000b00b86102a8e68ff0000000049454e44ae426082")


def jpost(c, path, body):
    r = c.request.post(path, data=json.dumps(body), headers={"Content-Type": "application/json"})
    assert r.status in (200, 201), f"POST {path}: {r.status} {r.text()}"
    return r.json()


def phone_for(browser, ctx, who, geo=None, allow=()):
    """A 375px phone signed in as who, with location (geo) granted and the camera faked."""
    c = browser.new_context(viewport=PHONE375, base_url=ctx["base"], is_mobile=True, has_touch=True,
                            geolocation=geo, permissions=["geolocation", "camera"] if geo else ["camera"])
    r = c.request.post("/auth/login", data=json.dumps({"email": who[0], "password": who[1]}), headers={"Content-Type": "application/json"})
    assert r.status == 200, f"login {who[0]}: {r.status}"
    p = c.new_page()
    tours_seen(p)
    p.on("console", lambda m: m.type == "error" and "401" not in m.text and "status of 403" not in m.text and ctx["errors"].append(f"console: {m.text}"))
    def resp(res):
        if res.status == 403 and res.url.endswith("/api/v1/catalogue"):
            return
        if res.status >= 400 and "/auth/" not in res.url and not any(a in res.url for a in allow):
            ctx["errors"].append(f"HTTP {res.status} {res.request.method} {res.url}")
    p.on("response", resp)
    return c, p


def take_photo(p, button):
    with p.expect_file_chooser() as fc:
        p.get_by_role("button", name=button).click()
    fc.value.set_files(files=[{"name": "foto.png", "mimeType": "image/png", "buffer": PNG}])


def type_code(p, code):
    p.locator("#scan-typed").fill(code)
    p.get_by_role("button", name="Pakai").click()


def fits(p, ctx, where):
    """No sideways scroll at 375px and every control in the screen itself at least 44px (the shell is checked elsewhere)."""
    m = p.evaluate(FIT_JS, 44)
    assert m["sw"] <= m["W"], f"{where}: page scrolls sideways ({m['sw']} > {m['W']})"
    small = [x for x in m["small"] if not x.startswith(("Tutup", "Site", "Akun", "Menu"))]
    small = p.evaluate("""() => Array.from(document.querySelectorAll('.ap-work button, .ap-work a[href], .ap-work input'))
      .filter(el => { const r = el.getBoundingClientRect(), cs = getComputedStyle(el);
        return r.width && r.height && cs.visibility !== 'hidden' && el.type !== 'radio' && !el.closest('.rk-toast, [role=dialog]') && r.bottom > 0 && r.top < innerHeight && Math.min(r.width, r.height) < 43.5; })
      .map(el => (el.getAttribute('aria-label') || el.textContent || el.tagName).trim().slice(0, 24) + ' ' + Math.round(el.getBoundingClientRect().width) + 'x' + Math.round(el.getBoundingClientRect().height))""")
    assert not small, f"{where}: touch targets under 44px: {small}"

def test_counter_empty_catalogue_offers_add_item(browser, ctx):
    """A new site has no items yet: the counter says the catalogue is empty and offers "Tambah barang" instead of a
    blank grid that leaves only the scan box."""
    o, _ = page_for(browser, ctx, OWNER, DESK)
    o.close()
    c = browser.new_context(viewport=POS_SIZES["tablet"], base_url=ctx["base"], has_touch=True)
    assert c.request.post("/auth/login", data=json.dumps({"email": KASIR[0], "password": KASIR[1]}), headers={"Content-Type": "application/json"}).status == 200
    p = c.new_page()
    tours_seen(p)
    p.route(re.compile(r".*/api/v1/r/menu\?.*"), lambda r: r.fulfill(status=200, content_type="application/json", body='{"data": [], "total": 0}'))
    p.goto("/app/#/w/jual")
    p.wait_for_selector(".ap-counter-open, .ap-counter-nocat")
    if p.locator(".ap-counter-open").count():
        p.locator(".ap-counter-open input").first.fill("50000")
        p.get_by_role("button", name="Buka sesi").click()
    box = p.locator(".ap-counter-nocat")
    box.wait_for(timeout=10000)
    assert "Katalog masih kosong" in box.inner_text()
    shot(ctx, p, "kasir-katalog-kosong-tablet")
    c.close()


class FakeEdge:
    """rangka-edge serve's device endpoints as the browser sees them (rangka-edge#10, contract 0138 §5): the print
    token, CORS for one origin, GET /v1/devices, the long poll GET /v1/devices/events and POST /v1/devices/<scale>/read,
    which answers the queued answers in turn. scan(code) queues a scanner.scanned event."""

    TOKEN = "tok-edge-uji"

    def __init__(self, origin):
        import http.server, threading
        self.origin, self.reads, self.answers, self.events, self.seq = origin, [], [], [], 10
        self.cv = threading.Condition()
        edge = self

        class H(http.server.BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def reply(self, code, body):
                b = json.dumps(body).encode()
                self.send_response(code)
                self.cors()
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(b)))
                self.end_headers()
                try:
                    self.wfile.write(b)
                except (BrokenPipeError, ConnectionResetError):
                    pass  # the page went on (a long poll cut by navigation)

            def cors(self):
                if self.headers.get("Origin") == edge.origin:
                    self.send_header("Access-Control-Allow-Origin", edge.origin)
                    self.send_header("Vary", "Origin")

            def do_OPTIONS(self):
                self.send_response(204)
                self.cors()
                self.send_header("Access-Control-Allow-Methods", "GET, POST")
                self.send_header("Access-Control-Allow-Headers", "Authorization, Content-Type")
                self.send_header("Content-Length", "0")
                self.end_headers()

            def authed(self):
                if self.headers.get("Authorization") != "Bearer " + edge.TOKEN:
                    self.reply(401, {"error": {"code": "unauthorized"}})
                    return False
                return True

            def do_GET(self):
                if not self.authed():
                    return
                u = urllib.parse.urlparse(self.path)
                if u.path == "/v1/devices":
                    return self.reply(200, {"devices": [
                        {"name": "pemindai", "driver": "scanner", "protocol": "line", "status": "ok", "error": "", "last_read_at": None},
                        {"name": "timbangan", "driver": "scale", "protocol": "ascii", "status": "ok", "error": "", "last_read_at": None}]})
                if u.path == "/v1/devices/events":
                    q = urllib.parse.parse_qs(u.query)
                    if "after" not in q:
                        return self.reply(200, {"events": [], "next": edge.seq})
                    after, wait = int(q["after"][0]), min(int(q.get("wait", ["20"])[0]), 2)
                    with edge.cv:
                        edge.cv.wait_for(lambda: any(e["seq"] > after for e in edge.events), timeout=wait)
                        evs = [e for e in edge.events if e["seq"] > after]
                    return self.reply(200, {"events": evs, "next": max([after] + [e["seq"] for e in evs])})
                self.reply(404, {"error": {"code": "not_found"}})

            def do_POST(self):
                if not self.authed():
                    return
                body = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or b"{}")
                if self.path == "/v1/devices/timbangan/read":
                    edge.reads.append(body)
                    code, ans = edge.answers.pop(0) if edge.answers else (504, {"error": {"code": "no_reading", "message": "Timbangan tidak mengirim berat. Periksa protokol dan baud rate di pengaturan."}})
                    return self.reply(code, ans)
                self.reply(404, {"error": {"code": "device_not_found"}})

        self.srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.srv.daemon_threads = True
        self.url = f"http://127.0.0.1:{self.srv.server_address[1]}"
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def scan(self, code):
        with self.cv:
            self.seq += 1
            self.events.append({"seq": self.seq, "device": "pemindai", "kind": "scanner.scanned", "at": "2026-12-10T03:00:00Z", "scan": {"code": code}})
            self.cv.notify_all()

    def close(self):
        self.srv.shutdown()


def test_counter_scanner_and_scale_through_rangka_edge(browser, ctx):
    """Contract 0138 §5 (rangka-edge#10): on a paired device, Pengaturan perangkat turns rangka-edge's scanner and scale
    on and picks the scale from rangka-edge's own list. At the counter a scan on the edge's scanner adds its item the way
    a typed barcode does; tapping an item sold by weight weighs it on that scale: rangka-edge's Indonesian refusal shows,
    the next weight becomes a line of 1,234 Kg at exactly Rp 14.808, and the sale carries that qty and amount."""
    owner, _ = page_for(browser, ctx, OWNER, DESK)
    hdr = {"Content-Type": "application/json"}
    for name, price, code, uom in (("Kerupuk udang", 5000, "KRP-01", ""), ("Tahu putih", 12000, "TAHU-01", "Kg")):
        r = owner.request.post("/api/v1/r/menu", data=json.dumps({"menu_name": name, "category": "Pasar", "price": price, "barcode": code, "sales_uom": uom}), headers=hdr)
        assert r.status == 201, r.text()
    tahu = owner.request.get("/api/v1/r/menu?filter=" + urllib.parse.quote("menu_name == 'Tahu putih'")).json()["data"][0]["name"]
    owner.close()
    # a pairing code as the owner's Pengaturan › Perangkat makes it (the API wants the owner's two-factor first)
    import hashlib
    code = "EDGE2345"
    r = subprocess.run(["psql", ctx["db"], "-v", "ON_ERROR_STOP=1", "-q", "-c",
                        "insert into rk_device_codes (code_hash, org_id, outlet, created_by, expires_at) values ('%s', 'site', 'Pusat', '%s', now() + interval '15 minutes')"
                        % (hashlib.sha256(code.encode()).hexdigest(), OWNER[0])], capture_output=True, text=True, timeout=60)
    assert r.returncode == 0, r.stderr
    edge = FakeEdge(ctx["base"])
    try:
        # the paired browser's heartbeat is refused while a person's full session is signed in on it (contract 0058 §4)
        c, p = page_for(browser, ctx, KASIR, TABLET, allow=("/v1/devices/", "/api/v1/edge/heartbeat"))
        # pair this browser, then Pengaturan perangkat: rangka-edge's address and token, the scale from its list
        p.goto("/app/#/pasang")
        p.get_by_label("Kode pemasangan").fill(code)
        p.get_by_label("Nama perangkat").fill("Kasir pasar")
        p.get_by_role("button", name="Pasangkan perangkat").click()
        p.get_by_text("Perangkat terpasang").wait_for(timeout=10000)
        p.goto("/app/#/perangkat")
        sec = p.locator("section", has=p.get_by_role("heading", name="Pemindai dan timbangan"))
        sec.wait_for(timeout=10000)
        sec.get_by_role("switch", name="Pakai pemindai dan timbangan dari rangka-edge").click()
        sec.get_by_label("Alamat rangka-edge").fill(edge.url)
        sec.get_by_label("Alamat rangka-edge").blur()
        sec.get_by_label("Token cetak").fill(FakeEdge.TOKEN)
        sec.get_by_role("button", name="Muat ulang perangkat").click()
        lst = sec.get_by_role("list", name="Perangkat di rangka-edge")
        lst.wait_for(timeout=10000)
        assert "pemindai" in lst.inner_text() and "Timbangan" in lst.inner_text() and "Tersambung" in lst.inner_text(), lst.inner_text()
        sec.get_by_label("Timbangan untuk barang yang dijual per berat").select_option("timbangan")
        shot(ctx, p, "perangkat-pemindai-timbangan")
        saved = p.evaluate("() => [localStorage.getItem('rangka-devices'), JSON.parse(localStorage.getItem('rangka-printer')).edgeToken]")
        assert json.loads(saved[0]) == {"on": True, "scale": "timbangan"} and saved[1] == FakeEdge.TOKEN, saved
        # the counter
        p.goto("/app/#/w/jual")
        p.reload()
        p.wait_for_selector(".ap-counter-open, .ap-counter-item")
        if p.locator(".ap-counter-open").count():
            p.locator(".ap-counter-open input").first.fill("100000")
            p.get_by_role("button", name="Buka sesi").click()
        p.locator(".ap-counter-item", has_text="Tahu putih").wait_for(timeout=10000)
        p.wait_for_timeout(500)  # the first long poll has taken the newest seq
        edge.scan("KRP-01")
        line = p.locator(".ap-counter-lines li", has_text="Kerupuk udang")
        line.wait_for(timeout=10000)
        assert "Rp 5.000" in line.inner_text(), line.inner_text()
        # an item sold by weight: the first weight has not settled, rangka-edge says so in its own words
        edge.answers += [(409, {"error": {"code": "weight_unstable", "message": "Berat belum stabil. Tunggu sebentar lalu coba lagi."}}),
                         (200, {"device": "timbangan", "weight": {"mg": 1234000, "value": "1.234", "unit": "kg", "stable": True, "status": "ok"},
                                "line": {"item": tahu, "qty": 1.234, "uom": "Kg", "weight_mg": 1234000}})]
        p.locator(".ap-counter-item", has_text="Tahu putih").click()
        p.get_by_text("Berat belum stabil. Tunggu sebentar lalu coba lagi.").first.wait_for(timeout=10000)
        assert p.locator(".ap-counter-lines li", has_text="Tahu putih").count() == 0, "a refused weight adds nothing"
        p.wait_for_function("() => !document.querySelector('.ap-counter-edge') || !document.querySelector('.ap-counter-edge').textContent")
        p.locator(".ap-counter-item", has_text="Tahu putih").click()
        tl = p.locator(".ap-counter-lines li", has_text="Tahu putih")
        tl.wait_for(timeout=10000)
        assert "1,234 Kg" in tl.inner_text() and "Rp 14.808" in tl.inner_text(), tl.inner_text()
        assert edge.reads == [{"item": tahu, "set": "menu"}, {"item": tahu, "set": "menu"}], edge.reads
        shot(ctx, p, "kasir-timbang-tablet")
        bayar = p.get_by_role("button", name="Bayar Rp 19.808")
        bayar.wait_for(timeout=10000)
        bayar.click()
        p.get_by_role("button", name="Uang pas").click()
        p.wait_for_selector(".ap-counter-done")
        name = p.locator(".ap-counter-done p").inner_text().split(" · ")[0]
        rec = c.request.get(f"/api/v1/r/penjualan/{name}").json()
        rows = sorted((r["menu"], r["qty"], r["amount"]) for r in rec["items"])
        assert rec["grand_total"] == 19808 and rec["docstatus"] == 1, rec
        assert (tahu, 1.234, 14808) in rows and any(r[1] == 1 and r[2] == 5000 for r in rows), rows
        c.close()
    finally:
        edge.close()
    close_cashier_sessions(browser, ctx)
    # head office sees the outlet's devices with rangka-edge's last heartbeat, and holds the outlet at one version
    status = {"version": "0.9.0", "platform": "linux/amd64", "queue": {"pending": 2, "rejected": 0}, "shift_open": True, "printers": [],
              "devices": [{"name": "timbangan", "driver": "scale", "status": "error", "error": "Timbangan tidak tersambung. Periksa kabel dan nyalakan timbangan.", "last_read_at": None}],
              "update": {"state": "rolled_back", "version": "v0.9.1", "error": "crashed twice", "checked_at": "2026-12-10T02:00:00Z"}}
    r = subprocess.run(["psql", ctx["db"], "-v", "ON_ERROR_STOP=1", "-q", "-c",
                        "update rk_devices set status = '%s'::jsonb, status_at = now() where name = 'Kasir pasar'" % json.dumps(status).replace("'", "''")],
                       capture_output=True, text=True, timeout=60)
    assert r.returncode == 0, r.stderr
    o, p = page_for(browser, ctx, OWNER, PHONE)
    p.goto("/app/#/pengaturan/perangkat")
    sec = p.locator("section.ap-odev-outlet", has=p.get_by_role("heading", name="Outlet Pusat"))
    sec.wait_for(timeout=10000)
    card = sec.locator(".ap-odev-card", has_text="Kasir pasar")
    txt = card.inner_text()
    for want in ("versi 0.9.0", "2 menunggu dikirim", "timbangan · Timbangan", "Bermasalah", "Timbangan tidak tersambung", "Dikembalikan ke versi lama", "v0.9.1"):
        assert want in txt, (want, txt)
    sec.get_by_text("Tahan di satu versi").click()
    sec.get_by_label("Versi", exact=True).fill("terbaru")
    sec.get_by_role("button", name="Simpan").click()
    sec.get_by_text("Tulis versi yang ditahan seperti 1.4.2").wait_for(timeout=5000)
    sec.get_by_label("Versi", exact=True).fill("1.4.2")
    sec.get_by_role("button", name="Simpan").click()
    p.get_by_text("Pengaturan pembaruan disimpan.").wait_for(timeout=10000)
    shot(ctx, p, "perangkat-outlet-phone")
    items = o.request.get("/api/v1/devices/updates").json()["items"]
    assert [(i["outlet"], i["mode"], i["version"]) for i in items] == [("Pusat", "hold", "1.4.2")], items
    sec.get_by_role("button", name="Pakai sumber bawaan perangkat").click()
    p.get_by_text("Perangkat outlet ini kembali memakai sumber rilisnya sendiri.").wait_for(timeout=10000)
    assert o.request.get("/api/v1/devices/updates").json()["items"] == []
    o.close()



def test_printer_paper_and_cover_from_rangka_edge_heartbeat(browser, ctx):
    """Contract 0162 §1 (rangka-edge#12): rangka-edge's heartbeat says a printer's paper is near its end, then out with
    the cover open and the printer offline. Pengaturan › Perangkat outlet shows each in words (Kertas hampir habis,
    Kertas habis, Tutup printer terbuka, Offline) beside the printer, and the owner gets one notice that the paper ran
    out, however often the heartbeat repeats it."""
    import hashlib
    code = "PRNT2345"
    r = subprocess.run(["psql", ctx["db"], "-v", "ON_ERROR_STOP=1", "-q", "-c",
                        "insert into rk_device_codes (code_hash, org_id, outlet, created_by, expires_at) values ('%s', 'site', 'Pusat', '%s', now() + interval '15 minutes')"
                        % (hashlib.sha256(code.encode()).hexdigest(), OWNER[0])], capture_output=True, text=True, timeout=60)
    assert r.returncode == 0, r.stderr

    def call(path, body, token=None):
        hdr = {"Content-Type": "application/json", "Rangka-Edge-Sync": "v1"}
        if token:
            hdr["Authorization"] = "Bearer " + token
        req = urllib.request.Request(ctx["base"] + path, data=json.dumps(body).encode(), headers=hdr, method="POST")
        with urllib.request.urlopen(req, timeout=30) as res:
            return json.loads(res.read() or b"{}")

    token = call("/api/v1/edge/register", {"pairing_code": code, "device": {"name": "Kasir printer", "platform": "windows/amd64", "version": "1.6.0"}})["token"]

    def beat(printer):
        call("/api/v1/edge/heartbeat", {"version": "rangka-edge 1.6.0", "platform": "windows/amd64", "queue": {"pending": 0, "rejected": 0},
                                        "shift_open": True, "printers": [printer]}, token)

    beat({"name": "Kasir 80", "status": "ok", "error": "", "paper": "near_end", "cover": "closed", "online": True, "checked_at": "2026-12-16T02:00:00Z"})
    o, p = page_for(browser, ctx, OWNER, PHONE)
    p.goto("/app/#/pengaturan/perangkat")
    card = p.locator(".ap-odev-card", has_text="Kasir printer")
    card.wait_for(timeout=10000)
    printer = card.get_by_role("listitem").filter(has_text="Kasir 80")
    txt = printer.inner_text()
    assert "Kertas hampir habis" in txt and "Dicek" in txt and "Kertas habis" not in txt, txt
    out = {"name": "Kasir 80", "status": "error", "error": "printer paper is out", "paper": "out", "cover": "open", "online": False, "checked_at": "2026-12-16T02:01:00Z"}
    for _ in range(3):
        beat(out)
    p.reload()
    card.wait_for(timeout=10000)
    txt = printer.inner_text()
    for want in ("Kertas habis", "Tutup printer terbuka", "Offline", "printer paper is out"):
        assert want in txt, (want, txt)
    assert "Kertas hampir habis" not in txt, txt
    shot(ctx, p, "perangkat-outlet-printer-phone")
    notices = o.request.get("/api/v1/notices?limit=50").json()
    items = notices.get("items") or notices.get("data") or []
    paper = [n for n in items if n.get("kind") == "kernel.devices.paper_out"]
    assert len(paper) == 1 and paper[0]["title"] == "Kertas printer habis di Pusat", items
    o.close()


def test_clock_in_outside_with_reason_then_out(browser, ctx):
    o, _ = page_for(browser, ctx, OWNER, DESK)
    c, p = phone_for(browser, ctx, PEKERJA, geo={"latitude": -6.21, "longitude": 106.8, "accuracy": 12})
    p.goto("/app/")
    p.wait_for_url("**/#/w/absen_masuk")
    p.wait_for_selector("text=Belum ada lokasi kerja")
    shot(ctx, p, "clock-kosong")
    jpost(o, "/api/v1/r/lokasi", {"title": "Gudang Cikarang", "pos": {"lat": -6.2, "lng": 106.8}, "radius_m": 150})
    p.reload()
    p.wait_for_selector(".ap-clock-geo.t-warn")  # about 1.1 km away, one site picked by itself
    assert "Di luar lokasi" in p.locator(".ap-clock-geo").inner_text()
    p.get_by_role("button", name="Absen masuk").click()
    assert "Ambil foto dulu" in p.locator(".ap-work-err").inner_text()
    take_photo(p, "Ambil foto")
    p.wait_for_selector(".ap-clock-photo img")
    p.get_by_role("button", name="Absen masuk").click()
    assert "tulis alasannya" in p.locator(".ap-work-err").inner_text()
    shot(ctx, p, "clock-error")
    p.locator("#clock-reason").fill("Dipindah ke gudang klien sementara")
    p.get_by_role("button", name="Absen masuk").click()
    p.wait_for_selector("text=Sedang bekerja")
    rec = c.request.get("/api/v1/r/absen?limit=1&sort=-created_at").json()["data"][0]
    assert rec["outside"] is True and rec["reason"] and rec["in_photo"].startswith("att_") and rec["clock_in"], rec
    assert rec["in_pos"]["lat"] == -6.21 and rec["in_m"] > 1000, rec
    shot(ctx, p, "clock-fokus")
    fits(p, ctx, "clock")
    # clock-out near the site: photo, out time, submitted
    c.set_geolocation({"latitude": -6.2, "longitude": 106.8005})
    p.get_by_role("button", name="Perbarui").click()
    p.wait_for_selector(".ap-clock-geo.t-ok")
    take_photo(p, "Ambil foto")
    p.get_by_role("button", name="Absen keluar").click()
    p.wait_for_selector("text=Belum absen masuk")
    done = c.request.get(f"/api/v1/r/absen?limit=1&sort=-modified_at").json()["data"][0]
    assert done["docstatus"] == 1 and done["out_photo"].startswith("att_") and done["clock_out"], done
    o.close(); c.close()


def test_roll_class_attendance_by_scan(browser, ctx):
    o, _ = page_for(browser, ctx, OWNER, DESK)
    for code, title in (("K-001", "Ani"), ("K-002", "Budi"), ("K-003", "Citra")):
        jpost(o, "/api/v1/r/siswa", {"code": code, "title": title})
    c, p = phone_for(browser, ctx, GURU, allow=())
    p.goto("/app/")
    p.wait_for_url("**/#/w/absen_kelas")
    p.wait_for_selector("text=Belum ada yang perlu diisi")
    shot(ctx, p, "roll-kosong")
    p.get_by_role("button", name="Mulai baru").click()
    p.wait_for_selector(".ap-roll-doc")
    p.get_by_role("button", name="Pindai kartu atau kode").click()
    p.wait_for_selector(".ap-scan-video, .ap-scan-type")
    for code in ("K-001", "K-002", "K-003"):
        type_code(p, code)
        p.wait_for_selector(f".ap-scan-got:has-text('{code}')")
    type_code(p, "K-999")
    p.wait_for_selector("text=Kode tidak dikenal")
    shot(ctx, p, "roll-error")
    p.get_by_role("button", name="Selesai").click()
    assert p.locator(".ap-roll-row").count() == 3
    p.locator(".ap-roll-row", has_text="Budi").get_by_role("radio", name="Izin").click()
    assert "Izin 1" in p.locator(".ap-roll-counts").inner_text() and "Hadir 2" in p.locator(".ap-roll-counts").inner_text()
    shot(ctx, p, "roll-fokus")
    fits(p, ctx, "roll")
    p.get_by_role("button", name="Simpan & ajukan").click()
    p.wait_for_selector("text=Belum ada yang perlu diisi")
    k = c.request.get("/api/v1/r/kelas?limit=1&sort=-modified_at&children=1").json()["data"][0]
    assert k["docstatus"] == 1 and k["present"] == 2 and len(k["attendance"]) == 3, k
    o.close(); c.close()


def test_handover_scan_photo_signature_print(browser, ctx):
    o, _ = page_for(browser, ctx, OWNER, DESK)
    for code, title in (("BOR-01", "Bor listrik"), ("BOR-02", "Bor listrik")):
        jpost(o, "/api/v1/r/unit_alat", {"code": code, "title": title})
    c, p = phone_for(browser, ctx, PETUGAS)
    p.goto("/app/")
    p.wait_for_url("**/#/w/serah_alat")
    p.wait_for_selector("text=Belum ada serah terima")
    shot(ctx, p, "handover-kosong")
    p.get_by_role("button", name="Mulai baru").click()
    p.wait_for_selector(".ap-ho-step")
    p.get_by_role("button", name="Pindai kode unit").click()
    for code in ("BOR-01", "BOR-02"):
        type_code(p, code)
        p.wait_for_selector(f".ap-scan-got:has-text('{code}')")
    p.get_by_role("button", name="Selesai").click()
    p.locator(".ap-roll-row").nth(1).get_by_role("radio", name="Lecet").click()
    assert p.get_by_role("button", name="Ajukan & cetak").is_disabled()
    assert "foto lagi" in p.locator(".ap-ho-miss").inner_text() and "tanda tangan" in p.locator(".ap-ho-miss").inner_text()
    shot(ctx, p, "handover-error")
    take_photo(p, "Ambil foto")
    p.wait_for_selector(".ap-ho-photos img")
    p.locator("#ho-by").fill("Pak Rahmat")
    p.get_by_role("button", name="Minta tanda tangan").click()
    pad = p.locator(".ap-sig-pad")
    b = pad.bounding_box()
    p.mouse.move(b["x"] + 30, b["y"] + 120); p.mouse.down()
    for i in range(12):
        p.mouse.move(b["x"] + 40 + i * 18, b["y"] + 80 + (i % 3) * 30)
    p.mouse.up()
    p.get_by_role("button", name="Simpan tanda tangan").click()
    p.wait_for_selector(".ap-att-sig")
    shot(ctx, p, "handover-fokus")
    fits(p, ctx, "handover")
    with p.expect_request(lambda r: "/print" in r.url) as pr:
        p.get_by_role("button", name="Ajukan & cetak").click()
    p.wait_for_selector("text=Serah terima selesai")
    rec = c.request.get("/api/v1/r/serah?limit=1&sort=-modified_at&children=1").json()["data"][0]
    assert rec["docstatus"] == 1 and rec["signed_by"] == "Pak Rahmat" and rec["photo"].startswith("att_") and rec["signature"].startswith("att_"), rec
    assert [u["condition"] for u in rec["units"]] == ["baik", "lecet"], rec["units"]
    assert rec["name"] in pr.value.url
    o.close(); c.close()


def test_route_check_in_and_actions(browser, ctx):
    o, _ = page_for(browser, ctx, OWNER, DESK)
    c, p = phone_for(browser, ctx, PENAGIH, geo={"latitude": -6.2, "longitude": 106.8})
    p.goto("/app/")
    p.wait_for_url("**/#/w/rute_tagih")
    p.wait_for_selector("text=Tidak ada tujuan hari ini")
    shot(ctx, p, "route-kosong")
    jpost(o, "/api/v1/r/pelanggan", {"title": "Bu Ani", "address": "Jl. Melati 3", "due": 150000, "pos": {"lat": -6.2, "lng": 106.8012}})
    jpost(o, "/api/v1/r/pelanggan", {"title": "Pak Dodi", "address": "Jl. Kenanga 9", "due": 90000, "pos": {"lat": -6.205, "lng": 106.8}})
    p.reload()
    p.wait_for_selector(".ap-route-item")
    assert p.locator(".ap-route-item").count() == 2 and " m" in p.locator(".ap-route-item").first.inner_text()
    p.locator(".ap-route-item", has_text="Bu Ani").click()
    p.wait_for_selector(".ap-route-stop h2")
    p.get_by_role("button", name="Check-in di sini").click()
    assert "Ambil foto dulu" in p.locator(".ap-work-err").inner_text()
    shot(ctx, p, "route-error")
    take_photo(p, "Ambil foto")
    p.get_by_role("button", name="Check-in di sini").click()
    p.wait_for_selector(".ap-route-ok")
    v = c.request.get("/api/v1/r/kunjungan?limit=1&sort=-created_at").json()["data"][0]
    assert v["by"] == PENAGIH[0] and v["photo"].startswith("att_") and 120 < v["dist_m"] < 150, v
    shot(ctx, p, "route-fokus")
    fits(p, ctx, "route")
    # an action that creates a record from the stop, then one that opens another screen for it
    p.get_by_role("button", name="Catat keluhan").click()
    p.wait_for_url("**/#/r/keluhan/KLH-*")
    k = c.request.get("/api/v1/r/keluhan?limit=1&sort=-created_at").json()["data"][0]
    assert k["text"] == "Keluhan Bu Ani" and k["customer"] == v["customer"], k
    p.goto("/app/#/w/rute_tagih")
    p.locator(".ap-route-item", has_text="Bu Ani").click()
    p.get_by_role("button", name="Terima bayar").click()
    p.wait_for_url("**/#/w/terima_bayar?stop=*")
    p.locator("#f-bayar-amount").fill("150000")
    p.get_by_role("button", name="Simpan & ajukan").click()
    p.wait_for_url("**/#/r/bayar/BYR-*")
    b = c.request.get("/api/v1/r/bayar?limit=1&sort=-created_at").json()["data"][0]
    assert b["customer"] == v["customer"] and b["amount"] == 150000 and b["docstatus"] == 1 and b["by"] == PENAGIH[0], b
    o.close(); c.close()


DECODE_JS = """async () => {
  const ZX = await new Promise((ok, no) => { const s = document.createElement('script'); s.src = 'vendor/zxing.min.js'; s.onload = () => ok(window.ZXing); s.onerror = no; document.head.appendChild(s); });
  const draw = (m, scale) => { const c = document.createElement('canvas'); c.width = (m.getWidth() + 20) * scale; c.height = (m.getHeight() + 20) * scale;
    const g = c.getContext('2d'); g.fillStyle = '#fff'; g.fillRect(0, 0, c.width, c.height); g.fillStyle = '#000';
    for (let y = 0; y < m.getHeight(); y++) for (let x = 0; x < m.getWidth(); x++) if (m.get(x, y)) g.fillRect((x + 10) * scale, (y + 10) * scale, scale, scale); return c; };
  const qr = draw(new ZX.QRCodeWriter().encode('BOR-01', ZX.BarcodeFormat.QR_CODE, 0, 0, new Map()), 6);
  const L = ['0001101','0011001','0010011','0111101','0100011','0110001','0101111','0111011','0110111','0001011'];
  const G = L.map(x => x.split('').map(b => b === '1' ? '0' : '1').reverse().join('')), Rc = L.map(x => x.split('').map(b => b === '1' ? '0' : '1').join(''));
  const PAR = ['LLLLLL','LLGLGG','LLGGLG','LLGGGL','LGLLGG','LGGLLG','LGGGLL','LGLGLG','LGLGGL','LGGLGL'];
  const code = '4006381333931', dg = code.split('').map(Number);
  let bits = '101'; for (let i = 1; i <= 6; i++) bits += (PAR[dg[0]][i - 1] === 'L' ? L : G)[dg[i]];
  bits += '01010'; for (let i = 7; i <= 12; i++) bits += Rc[dg[i]]; bits += '101';
  const eanM = {getWidth: () => bits.length, getHeight: () => 60, get: (x) => bits[x] === '1'};
  const ean = draw(eanM, 3);
  const fb = await window.RangkaApp.scan.decodeCanvas(qr, {fallback: true});
  const fe = await window.RangkaApp.scan.decodeCanvas(ean, {fallback: true});
  const d = await window.RangkaApp.scan.detector();
  const nq = await d.detect(qr), ne = await d.detect(ean);
  return {kind: d.kind, fallback: [fb[0] && fb[0].value, fe[0] && fe[0].value], first: [nq[0] && nq[0].value, ne[0] && ne[0].value]};
}"""


def test_scan_decoders_read_qr_and_ean13(browser, ctx):
    """The ZXing fallback (iPhone, Firefox) and the decoder this browser picks both read a drawn QR and EAN-13."""
    c, p = page_for(browser, ctx, OWNER, DESK)
    p.goto("/app/")
    p.wait_for_function("window.RangkaApp && window.RangkaApp.scan")
    r = p.evaluate(DECODE_JS)
    assert r["fallback"] == ["BOR-01", "4006381333931"], r
    assert r["first"] == ["BOR-01", "4006381333931"], r
    print(f"      decoder in this browser: {r['kind']}")
    c.close()


def test_list_submits_many_drafts(browser, ctx):
    c, p = page_for(browser, ctx, OWNER, DESK)  # the checkbox column is the desk table (phones get cards)
    plg = jpost(c, "/api/v1/r/pelanggan", {"title": "Toko Sinar", "due": 0})["name"]
    for amount in (100000, 200000, 2000000, 9000000):
        jpost(c, "/api/v1/r/bayar", {"customer": plg, "amount": amount})
    p.goto("/app/#/r/bayar")
    p.wait_for_selector("table tbody tr")
    p.locator("thead input[type=checkbox]").first.check()
    p.get_by_role("button", name="Ajukan 4 draf").click()
    p.wait_for_selector(".ap-bulk-sum")
    assert p.locator(".ap-bulk-sum").inner_text() == "2 diajukan · 2 ditolak", p.locator(".ap-bulk-sum").inner_text()
    assert "Di atas batas" in p.locator(".ap-bulk-list .is-bad").first.inner_text()
    shot(ctx, p, "list-ajukan")
    p.get_by_role("button", name="Ajukan tetap 1").click()
    p.wait_for_selector(".ap-bulk-sum:has-text('1 diajukan')")
    rows = c.request.get("/api/v1/r/bayar?limit=20").json()["data"]
    done = sorted(r["amount"] for r in rows if r["customer"] == plg and r["docstatus"] == 1)
    assert done == [100000, 200000, 2000000], done
    c.close()


def tour_state(c, tour="kenalan"):
    """The kernel's state of one tour for the signed-in person, once the app's PUT has landed (None: not kept)."""
    state = None
    for _ in range(50):
        state = ((c.request.get("/api/v1/onboarding/tours").json().get("tours") or {}).get(tour) or {}).get("state")
        if state:
            return state
        time.sleep(0.1)
    return state


def test_work_shell_welcome_tour(browser, ctx):
    """Contract 0053 §7a and 0030 §3: staff in the work shell get their own welcome tour on their first visit, even
    when the layout asks for the top-nav shell (the work shell draws its own bar); it names their screens, and on a
    phone the card sits at the top while the lit place is in the bottom bar, at the bottom otherwise."""
    c, p = page_for(browser, ctx, STAF, PHONE, tours=True)
    assert c.request.put("/api/v1/onboarding/tours/kenalan", data=json.dumps({"state": ""}), headers={"Content-Type": "application/json"}).ok
    def top_nav(route):
        r = route.fetch()
        body = r.json()
        body["layout"] = dict(body.get("layout") or {}, shell="top-nav")
        route.fulfill(response=r, json=body)
    p.route(re.compile(r".*/api/v1/meta(\?.*)?$"), top_nav)
    p.goto("/app/")
    p.wait_for_selector(".ap-workshell")
    card = p.locator(".ap-tur-card")
    card.wait_for(timeout=10000)
    assert re.search(r"1 dari \d+", card.locator(".ap-tur-n").inner_text())
    assert "Isi jam kerja dan Catat" in card.inner_text(), card.inner_text()
    titles, n = [], int(re.search(r"dari (\d+)", card.locator(".ap-tur-n").inner_text()).group(1))
    for i in range(1, n + 1):
        if i > 1:
            p.wait_for_function(f"() => /Langkah {i} dari/.test((document.querySelector('.ap-tur-n') || {{}}).textContent || '')", timeout=5000)
            p.wait_for_timeout(400)  # the light settles on its place
        title = card.locator(".ap-tur-title").inner_text().strip()
        titles.append(title)
        if title in ("Isi jam kerja", "Catat"):
            hole, bar, box = p.locator(".ap-tur-hole").bounding_box(), p.locator(".ap-workbar").bounding_box(), card.bounding_box()
            assert hole["y"] >= bar["y"] - 12, f"{title}: the light is on the bottom bar ({hole} vs {bar})"
            assert "top" in card.get_attribute("class").split(), f"{title}: the sheet moves to the top"
            assert box["y"] + box["height"] <= hole["y"], f"{title}: the sheet does not cover the lit place"
            shot(ctx, p, "staf-tur-" + title.lower().replace(" ", "-"))
        if title == "Bantuan ada di sini":
            assert "top" not in card.get_attribute("class").split(), "the account button is at the top: the sheet stays at the bottom"
        card.locator("[data-tur-primary]").click()
    p.locator(".ap-tur").wait_for(state="detached", timeout=5000)
    assert titles[0].startswith("Selamat datang di"), titles
    assert titles[1:3] == ["Isi jam kerja", "Catat"], titles
    assert titles[-1] == "Bantuan ada di sini", titles
    assert len(titles) - 1 <= 5, f"at most five lit places: {titles}"
    assert tour_state(c) == "seen", "finishing the tour is kept for the person"
    c.close()


def pair_device(p):
    """Pair this browser as an offline device (deviceoutbox.js meta "device"): the sync pill shows and html gets
    ap-sync-on, as on a phone paired from Perangkat."""
    p.evaluate("""() => window.RangkaApp.deviceOutbox.setDevice({device_id: "dev-uji-1", name: "HP uji", outlet: null})""")
    p.wait_for_selector("html.ap-sync-on .ap-sync-pill", timeout=5000)


def test_work_shell_tour_clears_sync_pill(browser, ctx):
    """Audit F9 (2026-11-19): on a paired phone the sync pill floats above the tour (device.css z-index 1310). When
    the lit place is in the bottom bar the tour's sheet moves to the top; it must start below the pill, so the step's
    title and text are not covered, and its buttons stay on screen. The pill stays visible (the sync state)."""
    for size, vp in (("hp", PHONE375), ("hp-landscape", {"width": 568, "height": 320}), ("hp-landscape-long", {"width": 568, "height": 320}), ("tablet", TABLET)):
        # pair_device fakes the pairing (no device token), so the browser's heartbeat is refused: status only, ignored
        c, p = page_for(browser, ctx, STAF, vp, tours=True, allow=("/api/v1/edge/heartbeat",))
        put = lambda state: c.request.put("/api/v1/onboarding/tours/kenalan", data=json.dumps({"state": state}), headers={"Content-Type": "application/json"})
        assert put("seen").ok
        p.goto("/app/")
        p.wait_for_selector(".ap-workshell")
        pair_device(p)
        assert put("").ok
        p.reload()
        p.wait_for_selector(".ap-workshell")
        p.wait_for_selector("html.ap-sync-on .ap-sync-pill")

        card = p.locator(".ap-tur-card")
        card.wait_for(timeout=10000)
        n = int(re.search(r"dari (\d+)", card.locator(".ap-tur-n").inner_text()).group(1))
        checked = 0
        for i in range(1, n + 1):
            if i > 1:
                p.wait_for_function(f"() => /Langkah {i} dari/.test((document.querySelector('.ap-tur-n') || {{}}).textContent || '')", timeout=5000)
            p.wait_for_timeout(450)  # the light and the card settle
            if size.endswith("-long") and i == 2:
                # the pill grows while the step is open (audit N2) to its longest state text (deviceoutbox.js
                # pillState, when the browser cannot keep the queue): the sheet is placed again
                p.evaluate("""() => { const t = document.querySelector('.ap-sync-pill .ap-sync-text'); t.textContent = 'Antrean tidak tersimpan permanen · 12 antre'; }""")
                p.wait_for_timeout(300)
            title = card.locator(".ap-tur-title").inner_text().strip()
            pill, box = p.locator(".ap-sync-pill").bounding_box(), card.bounding_box()
            assert pill and pill["height"] > 0, f"{size} {title}: the sync pill stays visible during the tour"
            for part in (".ap-tur-n", ".ap-tur-title", ".ap-tur-body", ".ap-tur-acts"):
                b = card.locator(part).bounding_box()
                over = b["y"] < pill["y"] + pill["height"] and b["y"] + b["height"] > pill["y"] and b["x"] < pill["x"] + pill["width"] and b["x"] + b["width"] > pill["x"]
                assert not over, f"{size} {title}: the pill {pill} covers {part} {b}"
            for btn in card.locator(".ap-tur-acts button").all():
                b = btn.bounding_box()
                assert b and b["y"] >= 0 and b["y"] + b["height"] <= vp["height"], f"{size} {title}: a button is off screen {b}"
                assert b["y"] + b["height"] <= box["y"] + box["height"] + 1, f"{size} {title}: a button is outside the sheet {b} vs {box}"
                hit = p.evaluate("(b) => { const e = document.elementFromPoint(b.x + b.width / 2, b.y + b.height / 2); return !!(e && e.closest('.ap-tur-acts')); }", b)
                assert hit, f"{size} {title}: a button cannot be pressed {b}"
            assert p.evaluate("() => { const t = document.querySelector('.ap-tur-title'); return t.scrollWidth <= t.clientWidth + 1; }"), f"{size} {title}: the title overflows"
            cls = (card.get_attribute("class") or "").split()
            if "top" in cls:
                hole = p.locator(".ap-tur-hole").bounding_box()
                if "beside-pill" in cls:  # a phone held sideways: left of the pill, from the top edge
                    assert box["x"] + box["width"] <= pill["x"], f"{size} {title}: the sheet keeps left of the pill ({box} vs {pill})"
                    assert box["width"] >= 280, f"{size} {title}: the sheet beside the pill keeps its minimum width {box}"
                else:
                    assert "under-pill" in cls, f"{size} {title}: the top sheet keeps below the pill"
                    assert box["y"] >= pill["y"] + pill["height"], f"{size} {title}: the sheet starts below the pill ({box} vs {pill})"
                assert box["y"] + box["height"] <= hole["y"], f"{size} {title}: the sheet does not cover the lit place ({box} vs {hole})"
                checked += 1
            if ctx["shots"] and i > 1:  # the viewport as the person sees it (a full-page shot re-lays the fixed dim)
                p.screenshot(path=os.path.join(ctx["shots"], f"tur-pill-{size}-{i}-" + title.lower().replace(" ", "-") + ".png"))
            card.locator("[data-tur-primary]").click()
        p.locator(".ap-tur").wait_for(state="detached", timeout=5000)
        if size.startswith("hp"):
            assert checked >= 1, f"{size}: a step lit the bottom bar with the sheet at the top"
        c.close()


def test_staff_without_setup_or_approvals(browser, ctx):
    """Owner-only blocks (card t_0ebcf404, contract 0053 §5): staff who do not set the business up get no "Mulai di
    sini" entry. Mulai di sini answers with steps here (mocked) so the entry would show; the owner keeps it."""
    ob = json.dumps({"process": None, "current": "isi", "hidden": False, "locks": {}, "steps": [
        {"stage": "catat", "label": {"id": "Catat harian"}, "model": "catatan_harian", "state": "done", "needs": [], "answers": []},
        {"stage": "isi", "label": {"id": "Isi jam kerja"}, "model": "jam_kerja", "state": "open", "needs": [], "answers": []}]})
    for who, vp, size in ((OWNER, TABLET, "tablet"), (MANDOR, TABLET, "tablet"), (MANDOR, PHONE375, "hp"), (KASIR, PHONE375, "hp"), (KASIR, TABLET, "tablet")):
        c, p = page_for(browser, ctx, who, vp)
        p.route(re.compile(r".*/api/v1/onboarding$"), lambda r: r.fulfill(status=200, content_type="application/json", body=ob) if r.request.method == "GET" else r.continue_())
        p.goto("/app/")
        p.wait_for_selector(".ap-workshell, .ap-shell .rk-shell-content")
        p.wait_for_timeout(600)
        name = who[0].split("@")[0]
        shot(ctx, p, f"beranda-{name}-{size}")
        if p.locator(".ap-menu-btn").count() and p.locator(".ap-menu-btn").first.is_visible():
            p.locator(".ap-menu-btn").first.click()
            p.wait_for_selector(".ap-nav-open")
            p.wait_for_timeout(300)
            shot(ctx, p, f"beranda-{name}-{size}-menu")
        mulai = p.locator('[data-nav="mulai"]').count()
        if who == OWNER:
            assert mulai == 1, "the owner keeps Mulai di sini"
        else:
            assert mulai == 0, f"{name}: no Mulai di sini for staff"
        c.close()


def test_setujui_tab_only_for_approvers(browser, ctx):
    """Card t_0ebcf404 (audit F7): a desk staff member in the top-nav shell with phone tabs that list page:approvals.
    The mandor approves nothing on this site, so their tab bar has no "Setujui"; the owner's has it."""
    def tabs_layout(route):
        r = route.fetch()
        body = r.json()
        body["layout"] = dict(body.get("layout") or {}, shell="top-nav",
                              responsive={"phone": "tabs", "tabs": [{"to": "model:jam_kerja"}, {"to": "page:approvals"}, {"to": "page:search"}]})
        route.fulfill(response=r, json=body)
    seen = {}
    for who in (OWNER, MANDOR):
        c, p = page_for(browser, ctx, who, PHONE375)
        p.route(re.compile(r".*/api/v1/meta(\?.*)?$"), tabs_layout)
        p.goto("/app/")
        p.wait_for_selector(".ap-tabbar-layout")
        p.wait_for_timeout(400)
        seen[who[0]] = [t.strip() for t in p.locator(".ap-tabbar-layout a span, .ap-tabbar-layout button span").all_inner_texts()]
        shot(ctx, p, "tab-setujui-" + who[0].split("@")[0] + "-hp")
        c.close()
    owner, mandor = seen[OWNER[0]], seen[MANDOR[0]]
    assert "Setujui" in owner and "Cari" in owner, f"the owner's tabs {owner}"
    assert len(mandor) >= 3 and "Cari" in mandor, f"the mandor gets the layout tabs {mandor}"
    assert "Setujui" not in mandor, f"the mandor approves nothing: no Setujui {mandor}"


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--keep", action="store_true")
    ap.add_argument("--shots")
    ap.add_argument("-k")
    a = ap.parse_args()
    try:
        from playwright.sync_api import sync_playwright
    except ImportError:
        print("SKIP: playwright not installed")
        return 0
    if not shutil.which("go"):
        print("SKIP: go not found")
        return 0
    tmp = tempfile.mkdtemp(prefix="rk-screens-")
    pgtemp = os.path.join(KERNEL, "scripts", "pgtemp.sh")
    env = dict(os.environ, PGTEMP_STATE=os.path.join(tmp, "pgtemp"), LC_ALL=os.environ.get("LC_ALL", "en_US.UTF-8"))
    server = log = None
    pg_started = False
    failed = []
    try:
        bin_path = os.path.join(tmp, "rangka")
        b = subprocess.run(["go", "build", "-o", bin_path, "./cmd/rangka"], cwd=KERNEL, capture_output=True, text=True, timeout=600)
        if b.returncode:
            raise RuntimeError("kernel does not build:\n" + b.stderr[-1500:])
        work = os.path.join(tmp, "screens")
        shutil.copytree(os.path.join(KERNEL, "testdata", "screens"), work)
        apps, site = os.path.join(work, "apps"), os.path.join(work, "site")
        # the owner signs in with a password alone, as in the kernel's tests (auth.two_factor otherwise reads as
        # owners, contract 0100 §1, and every owner write here would ask for two-factor first)
        with open(os.path.join(site, "system.rk"), "w") as f:
            f.write("db: {driver: postgres, url: '${DATABASE_URL}'}\nauth: {two_factor: optional}\n")
        pg_started = True
        pg = subprocess.run([pgtemp, "start"], capture_output=True, text=True, env=env, timeout=180)
        if pg.returncode:
            if "no PostgreSQL server binaries found" in pg.stderr:
                print("SKIP: PostgreSQL server binaries not found")
                return 0
            raise RuntimeError("postgres did not start: " + pg.stderr[-800:])
        db = pg.stdout.strip().splitlines()[-1]
        common = ["--apps", apps, "--site", site, "--db", db]
        steps = [["migrate"] + common, ["seed"] + common + ["--email", OWNER[0], "--password", OWNER[1]]]
        for email, role, name in (("staf@contoh.test", "staf", "Sari Staf"), ("mandor@contoh.test", "mandor", "Mandor"), ("kasir@contoh.test", "kasir", "Kasir"), ("dapur@contoh.test", "dapur", "Dapur"),
                                  (PEKERJA[0], "pekerja", "Pak Joko"), (GURU[0], "pengajar", "Bu Guru"), (PETUGAS[0], "petugas", "Petugas Gudang"), (PENAGIH[0], "penagih", "Penagih")):
            steps.append(["user", "add", email, "--db", db, "--org", "site", "--role", role, "--name", name, "--password", PASSWORD])
        for cmd in steps:
            r = subprocess.run([bin_path] + cmd, capture_output=True, text=True, timeout=180)
            if r.returncode:
                raise RuntimeError(f"rangka {' '.join(cmd[:2])} failed: {r.stderr[-800:]}")
        s = socket.socket(); s.bind(("127.0.0.1", 0)); port = s.getsockname()[1]; s.close()
        log = open(os.path.join(tmp, "serve.log"), "w")
        server = subprocess.Popen([bin_path, "serve"] + common + ["--addr", f"127.0.0.1:{port}", "--web", os.path.join(ROOT, "web")],
                                  stdout=log, stderr=subprocess.STDOUT, env=dict(os.environ, RANGKA_FILES_DIR=os.path.join(tmp, "files")))
        base = f"http://127.0.0.1:{port}"
        for _ in range(150):
            if server.poll() is not None:
                raise RuntimeError(f"rangka serve exited with {server.returncode}")
            try:
                urllib.request.urlopen(base + "/app/index.html", timeout=1)
                break
            except Exception:
                time.sleep(0.2)
        if a.shots:
            os.makedirs(a.shots, exist_ok=True)
        tests = [(n, f) for n, f in globals().items() if n.startswith("test_") and callable(f) and (not a.k or a.k in n)]
        with sync_playwright() as pw:
            # a fake camera, so the scanner dialog opens its video like on a phone (codes are typed in the tests)
            browser = pw.chromium.launch(args=["--use-fake-ui-for-media-stream", "--use-fake-device-for-media-stream"])
            for n, f in tests:
                ctx = {"base": base, "errors": [], "shots": a.shots, "db": db}
                try:
                    f(browser, ctx)
                    if ctx["errors"]:
                        raise AssertionError("; ".join(ctx["errors"]))
                    print(f"ok    {n}")
                except Exception:
                    failed.append(n)
                    print(f"FAIL  {n}\n{traceback.format_exc()}")
            browser.close()
        print(f"\n{len(tests) - len(failed)} passed, {len(failed)} failed")
        return 1 if failed else 0
    except Exception as e:
        print(f"ERROR: {e}")
        return 1
    finally:
        if server:
            server.terminate()
            try:
                server.wait(10)
            except Exception:
                server.kill()
        if pg_started:
            subprocess.run([pgtemp, "stop"], capture_output=True, env=env)
        if a.keep:
            print("kept " + tmp)
        else:
            shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
