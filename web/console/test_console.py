#!/usr/bin/env python3
"""Headless check of Rangka Console in demo mode (Playwright + Chromium).

    python3 test_console.py --react-dir <dir with react.production.min.js and react-dom.production.min.js> [--shots <dir>]

React comes from cdnjs in index.html; the sandbox may block it, so the test serves local UMD files for those URLs
(get them with: npm pack react@18.3.1 react-dom@18.3.1 and untar). Checks every screen at 1440, 768 (touch tablet) and 390 px (phone) in light
and dark (44px tap targets below 1280): no console errors, a page title, no horizontal page scroll and no content clipped outside a scroller.
Then walks a change set proposed -> validated -> previewed -> approved -> applied -> reverted, the owner-only rule,
the command menu, the theme switch, proposing a change, the sidebar (pinned, collapse) and the phone drawer.
"""
import argparse, functools, http.server, json, os, re, socketserver, sys, threading
from playwright.sync_api import sync_playwright

HERE = os.path.dirname(os.path.abspath(__file__))
ap = argparse.ArgumentParser()
ap.add_argument("--react-dir", required=True)
ap.add_argument("--shots", default=None)
args = ap.parse_args()
WEB = os.path.dirname(HERE)  # rangka-os/web: serves console/ and design-system/

class Quiet(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *a):
        pass


class Server(socketserver.ThreadingTCPServer):
    # threaded: the browser opens parallel connections; socketserver's default listen backlog of 5 is too short for
    # them, and on macOS the overflow is reset (net::ERR_CONNECTION_RESET on a random script, a flaky failure)
    request_queue_size = 128
    daemon_threads = True


handler = functools.partial(Quiet, directory=WEB)
httpd = Server(("127.0.0.1", 0), handler)
port = httpd.server_address[1]
threading.Thread(target=httpd.serve_forever, daemon=True).start()
BASE = f"http://127.0.0.1:{port}/console/index.html"

REACT = {"react.production.min.js": os.path.join(args.react_dir, "react.production.min.js"),
         "react-dom.production.min.js": os.path.join(args.react_dir, "react-dom.production.min.js")}
ROUTES = ["ringkasan", "system", "system/source", "connectors", "webhooks", "webhooks/wh_3b1f0a9c2d4e", "webhooks/site.data_harian", "webhooks/site.laporan_harian", "mappings", "mappings/hubspot_deal", "orgs", "orgs/cv-maju-jaya", "sso", "apps", "apps/model/deal", "apps/model/deal/views",
          "apps/model/deal/rules", "apps/model/lead/caps", "apps/model/sales_invoice/source", "apps/model/customer", "apps/model/customer/views", "apps/model/customer/source", "apps/dashboard/crm_overview", "apps/flow/whatsapp_to_lead",
          "apps/app/crm", "processes", "catalogue", "packages", "processes/lead_to_cash", "processes/quote_to_cash", "appearance", "changesets", "changesets/cs_ai7k2p9q", "changesets/cs_sy9q4w2e", "changesets/cs_tm3x8a1b", "changesets/cs_ai2r7d4n", "changesets/cs_ai5ig3wq", "audit", "sampah",
          "jobs", "jobs/1284", "errors", "errors/1", "profiler", "profiler/1", "profiler/1/1", "scripts", "scripts/cek_tanggal_kirim", "scripts/pengingat_tempo"]
failures, notes = [], []


def fail(msg):
    failures.append(msg)
    print("FAIL", msg)


def route_react(page):
    def serve(route):
        name = route.request.url.rsplit("/", 1)[-1]
        if name in REACT:
            route.fulfill(path=REACT[name], content_type="application/javascript")
        else:
            route.abort()
    page.route("https://cdnjs.cloudflare.com/**", serve)
    page.route("https://fonts.googleapis.com/**", lambda r: r.abort())


OVERFLOW_JS = """() => {
  const W = window.innerWidth, out = [];
  const doc = document.documentElement.scrollWidth;
  for (const el of document.querySelectorAll('.cn-main *, .cn-mhead *')) {
    const r = el.getBoundingClientRect();
    if (!r.width || r.right <= W + 1) continue;
    let p = el.parentElement, clipped = false;
    while (p && p !== document.body) { const s = getComputedStyle(p); if (/(auto|scroll|hidden)/.test(s.overflowX)) { const pr = p.getBoundingClientRect(); if (pr.right <= W + 1) { clipped = true; break; } } p = p.parentElement; }
    if (!clipped) out.push((el.className && el.className.baseVal === undefined ? el.className : el.tagName) + ' right=' + Math.round(r.right));
    if (out.length > 4) break;
  }
  return { doc, W, out };
}"""


SMALL_JS = """() => {
  const out = [];
  for (const el of document.querySelectorAll('button, a[href], input, select, textarea, [role=button]')) {
    if (el.tagName === 'INPUT' && ['file', 'hidden'].includes(el.type)) continue;
    const cs = getComputedStyle(el), r = el.getBoundingClientRect();
    if (cs.visibility === 'hidden' || cs.display === 'none' || !r.width || !r.height) continue;
    if (r.bottom < 0 || r.top > innerHeight || r.right < 0 || r.left > innerWidth) continue;
    let t = r;  // a checkbox or radio keeps its look; its table cell or label is the target
    if (el.tagName === 'INPUT' && ['checkbox', 'radio'].includes(el.type)) { const c = el.closest('td, th, label'); if (c) t = c.getBoundingClientRect(); }
    if (el.tagName === 'A' && el.closest('p, li, .rk-desc, .cn-demo-note')) continue;  // links in running text stay inline
    if (Math.min(t.width, t.height) < 43.5) out.push((el.getAttribute('aria-label') || el.textContent || el.tagName).trim().slice(0, 24) + ' ' + Math.round(t.width) + 'x' + Math.round(t.height));
  }
  return [...new Set(out)];
}"""


def new_page(browser, width, scheme):
    # below 1280px a touch screen (tokens.json breakpoint): coarse pointer, 44px targets; below 768px a phone
    ctx = browser.new_context(viewport={"width": width, "height": 900}, color_scheme=scheme, device_scale_factor=1,
                              has_touch=width < 1280, is_mobile=width < 768)
    # the Console is light unless the person picked a mode: pick the scheme under test
    ctx.add_init_script("try { localStorage.setItem('rk.console.theme', %r) } catch (e) {}" % scheme)
    page = ctx.new_page()
    route_react(page)
    errs = []
    # resource failures are reported with their URL by requestfailed below
    page.on("console", lambda m: errs.append(m.text) if m.type == "error" and not m.text.startswith("Failed to load resource") else None)
    page.on("pageerror", lambda e: errs.append("pageerror: " + str(e)))
    page.on("requestfailed", lambda r: errs.append("requestfailed: " + r.url) if "cdnjs" not in r.url and "/api/v1/" not in r.url and "fonts.g" not in r.url else None)
    return ctx, page, errs


with sync_playwright() as pw:
    browser = pw.chromium.launch()

    # 1. every screen, three widths, two themes
    for width in (1440, 768, 390):
        for scheme in ("light", "dark"):
            ctx, page, errs = new_page(browser, width, scheme)
            page.goto(BASE + "?demo=1#/ringkasan")
            page.wait_for_selector(".rk-pagehead h1", timeout=15000)
            if args.shots:  # let full-page screenshots see the whole page instead of the scrolling main
                page.add_style_tag(content=".cn-shell{height:auto!important}.cn-shell>.rk-side{align-self:stretch}.cn-main{overflow:visible!important}")
            for r in ROUTES:
                errs.clear()
                page.evaluate(f"location.hash = '#/{r}'")
                page.wait_for_timeout(450)
                title = page.locator(".rk-pagehead h1").first
                if not title.count() or not title.inner_text().strip():
                    fail(f"{width}/{scheme} #{r}: no page title")
                ov = page.evaluate(OVERFLOW_JS)
                if ov["doc"] > ov["W"] + 1:
                    fail(f"{width}/{scheme} #{r}: horizontal page scroll {ov['doc']} > {ov['W']}")
                if ov["out"]:
                    fail(f"{width}/{scheme} #{r}: content outside viewport {ov['out']}")
                if errs:
                    fail(f"{width}/{scheme} #{r}: console errors {errs[:3]}")
                if width < 1280 and scheme == "light":
                    small = page.evaluate(SMALL_JS)
                    if small:
                        fail(f"{width} #{r}: tap targets under 44px {small[:6]}")
                if args.shots and (scheme == "light" or r in ("ringkasan", "changesets/cs_ai7k2p9q", "appearance", "system")):
                    page.screenshot(path=os.path.join(args.shots, f"{width}-{scheme}-{r.replace('/', '_')}.png"), full_page=True)
            ctx.close()
    print("screens checked:", len(ROUTES) * 4)

    # 1a. wide screen: page header and content reach the right edge (no max-width gap)
    ctx, page, errs = new_page(browser, 1920, "light")
    page.goto(BASE + "?demo=1#/ringkasan")
    page.wait_for_selector(".rk-pagehead h1", timeout=15000)
    gap = page.evaluate("""() => ['.cn-main > .rk-pagehead', '.cn-main > .rk-shell-content'].map(s => {
        const el = document.querySelector(s); return el ? Math.round(innerWidth - el.getBoundingClientRect().right) : null; })""")
    if not all(g is not None and g <= 1 for g in gap):
        fail(f"1920 #ringkasan: header/content stop {gap}px before the right edge")
    ctx.close()

    # 1b. process canvas screen in demo mode: list, then four stage groups for lead_to_cash at both widths
    for width in (1440, 390):
        ctx, page, errs = new_page(browser, width, "light")
        page.goto(BASE + "?demo=1#/processes")
        page.wait_for_selector(".rk-pagehead h1", timeout=15000)
        page.wait_for_selector(".rk-table tbody tr", timeout=5000)
        txt = page.locator(".cn-main").inner_text()
        if "lead_to_cash" not in txt or "quote_to_cash" not in txt:
            fail(f"{width} processes list: missing demo processes")
        page.locator(".rk-table tbody tr", has_text="lead_to_cash").first.click()
        page.wait_for_selector("[data-group]", timeout=5000)
        ids = page.eval_on_selector_all("[data-group]", "els => els.map(e => e.dataset.group)")
        if ids != ["lead_in", "deal", "invoice", "paid"]:
            fail(f"{width} processes/lead_to_cash: groups {ids}")
        head = page.locator(".rk-pagehead h1").inner_text()
        if head != "Dari lead sampai lunas":
            fail(f"{width} processes/lead_to_cash: header {head!r}, want the process label")
        page.locator('[data-group="deal"] button[aria-expanded]').first.click()
        page.locator('[data-node="modules/pipeline/models/deal.rk#/automations/0"]').click()
        page.locator("[data-panel] input[name=when]").fill("stage changes to 'lost'")
        page.locator("[data-panel]").get_by_role("button", name="Usulkan perubahan").click()
        page.wait_for_function("document.querySelector('[data-panel]').textContent.includes('cs_demo')", timeout=3000)
        if args.shots:
            page.screenshot(path=os.path.join(args.shots, f"processes-canvas-{width}.png"))
        if errs:
            fail(f"{width} processes: console errors {errs[:3]}")
        ctx.close()

    # 1b2. directory sign-in (contract 0153 §8): the LDAP section saves in demo mode, keeps the service password
    #      write-only, and the connection test shows the person and the role their groups give
    for width in (1440, 390):
        ctx, page, errs = new_page(browser, width, "light")
        page.goto(BASE + "?demo=1#/sso")
        page.wait_for_selector("text=Direktori LDAP / Active Directory", timeout=15000)
        page.get_by_label("Alamat server").fill("ldap://dc1.kantor.co.id")
        page.get_by_label("Akun layanan (DN)").fill("cn=rangka,ou=layanan,dc=kantor,dc=co,dc=id")
        page.get_by_label("Kata sandi akun layanan").fill("rahasia-layanan")
        page.get_by_label("Base pengguna").fill("ou=people,dc=kantor,dc=co,dc=id")
        page.get_by_role("button", name="Simpan LDAP").click()
        page.wait_for_selector("text=Pakai ldaps:// atau StartTLS.", timeout=5000)
        page.get_by_label("Alamat server").fill("ldaps://dc1.kantor.co.id")
        page.get_by_role("button", name="Simpan LDAP").click()
        page.wait_for_selector("text=Pengaturan LDAP disimpan", timeout=5000)
        page.wait_for_function("[...document.querySelectorAll('input[type=password]')].some(i => i.placeholder.indexOf('Tersimpan') === 0 && i.value === '')", timeout=5000)
        page.get_by_label("Nama pengguna (opsional)").fill("sari")
        page.get_by_role("button", name="Uji koneksi").click()
        page.wait_for_selector("text=Pengguna ditemukan", timeout=5000)
        if "uid=sari" not in page.locator(".cn-main").inner_text():
            fail(f"{width} sso ldap: test result without the DN")
        ov = page.evaluate(OVERFLOW_JS)
        if ov["doc"] > ov["W"] + 1:
            fail(f"{width} sso ldap: horizontal page scroll {ov['doc']} > {ov['W']}")
        if errs:
            fail(f"{width} sso ldap: console errors {errs[:3]}")
        ctx.close()

    # 1c. catalogue (contract 0036, read only): Katalog lists the apps with a status word; Konektor also lists
    #     connectors that are not installed, and a not-installed one opens with its auth fields (never a value)
    ctx, page, errs = new_page(browser, 1440, "light")
    page.goto(BASE + "?demo=1#/catalogue")
    page.wait_for_selector(".rk-table tbody tr", timeout=15000)
    txt = page.locator(".cn-main").inner_text()
    if "Katalog" not in page.locator(".rk-pagehead h1").inner_text() or "crm" not in txt or "Terpasang" not in txt:
        fail("catalogue: no crm row with Terpasang")
    page.locator(".rk-table tbody tr", has_text="crm").first.click()
    page.wait_for_selector(".rk-drawer", timeout=5000)
    if "apps/crm/app.rk" not in page.locator(".rk-drawer").inner_text():
        fail("catalogue drawer: no source path")
    # Lepas (contract 0036 §4): the demo backend writes the same config.rk patch and opens the previewed change set
    page.locator(".rk-drawer").get_by_role("button", name="Lepas", exact=True).click()
    page.wait_for_function("location.hash.indexOf('#/changesets/cs_') === 0", timeout=5000)
    page.wait_for_function("document.querySelector('.rk-pagehead h1') && document.querySelector('.rk-pagehead h1').innerText.indexOf('Lepas') === 0", timeout=5000)
    if "dipratinjau" not in page.locator(".rk-pagehead").inner_text().lower():
        fail(f"catalogue Lepas: change set not previewed: {page.locator('.rk-pagehead').inner_text()!r}")
    page.goto(BASE + "?demo=1#/connectors")
    page.wait_for_selector(".rk-table tbody tr", timeout=15000)
    page.wait_for_function("document.querySelector('.cn-main').innerText.includes('xendit')", timeout=5000)
    txt = page.locator(".cn-main").inner_text()
    if "Belum dipasang" not in txt or "whatsapp_business" not in txt:
        fail("connectors: not-installed connectors are not listed")
    # Kesehatan (contract 0080): the health column says the state in a word, the drawer has the reason, the windows,
    # the provider's limit and the recent errors
    page.wait_for_function("[...document.querySelectorAll('.rk-table tbody tr')].some(function (r) { return r.innerText.includes('whatsapp_business') && r.innerText.includes('Terganggu'); })", timeout=5000)
    page.locator(".rk-table tbody tr", has_text="whatsapp_business").first.click()
    page.wait_for_selector(".rk-drawer .cn-health-line", timeout=5000)
    hsec = page.locator(".rk-drawer section.rk-dw-sec", has=page.locator("h3", has_text="Kesehatan")).first.inner_text()
    for want in ["Terganggu", "HTTP 429", "Batas penyedia", "80 per detik", "24 jam", "7 hari", "Galat terbaru", "webhook_refused", "ditolak (tanda tangan atau token salah)"]:
        if want not in hsec:
            fail(f"connectors health: {want!r} missing in {hsec[:400]!r}")
    page.locator(".rk-drawer").get_by_role("button", name="Tutup", exact=True).click()
    page.wait_for_selector(".rk-drawer", state="detached", timeout=5000)
    page.locator(".rk-table tbody tr", has_text="xendit").first.click()
    page.wait_for_selector(".rk-drawer", timeout=5000)
    dt_ = page.locator(".rk-drawer").inner_text()
    if "Katalog" not in dt_ or "api.xendit.co" not in dt_ or "Belum" not in dt_:
        fail(f"connectors drawer (xendit): {dt_[:300]!r}")
    # Kunci (contract 0017 §3): a key is sent once and never shown again; the drawer shows Terisi and the last 4
    # characters, the page never holds the value after Simpan, and Hapus clears it
    secret = "xnd_development_console_0017_k3y9"
    keys = page.locator(".rk-drawer section.rk-dw-sec", has=page.locator("h3", has_text="Kunci")).first
    row = keys.locator("tr", has_text="secret_key")
    row.get_by_role("button", name="Isi", exact=True).click()
    keys.locator("input[type=password]").fill(secret)
    keys.get_by_role("button", name="Simpan", exact=True).click()
    page.wait_for_function("[...document.querySelectorAll('.rk-drawer tr')].some(function (r) { return r.innerText.includes('secret_key') && r.innerText.includes('Terisi ····k3y9'); })", timeout=5000)
    if secret in page.content():
        fail("Kunci: the page still holds the secret value after Simpan")
    keys.locator("tr", has_text="secret_key").get_by_role("button", name="Hapus", exact=True).click()
    page.wait_for_function("[...document.querySelectorAll('.rk-drawer tr')].some(function (r) { return r.innerText.includes('secret_key') && r.innerText.includes('Belum diisi'); })", timeout=5000)
    # Sambungkan (contract 0090): a consent connector connects from the drawer and shows the account; Putuskan asks
    # first, then clears the tokens and offers Sambungkan again
    page.locator(".rk-drawer").get_by_role("button", name="Tutup").first.click()
    page.locator(".rk-table tbody tr", has_text="moka").first.click()
    page.wait_for_selector(".rk-drawer", timeout=5000)
    consent = page.locator(".rk-drawer section.rk-dw-sec", has=page.locator("h3", has_text="Sambungkan akun")).first
    consent.get_by_role("button", name="Sambungkan", exact=True).wait_for(timeout=5000)
    consent.get_by_role("button", name="Sambungkan", exact=True).click()
    page.wait_for_function("[...document.querySelectorAll('.rk-drawer .cn-consent')].some(function (e) { return e.innerText.includes('Tersambung') && e.innerText.includes('pemilik@kopisenja.id'); })", timeout=5000)
    if "Terisi" not in page.locator(".rk-drawer section.rk-dw-sec", has=page.locator("h3", has_text="Kunci")).first.locator("tr", has_text="refresh_token").inner_text():
        fail("Sambungkan: Kunci does not show refresh_token as set")
    consent.get_by_role("button", name="Putuskan", exact=True).click()
    page.wait_for_function("document.activeElement && document.activeElement.innerText === 'Ya, putuskan'", timeout=5000)  # focus moves into the confirmation
    consent.get_by_role("button", name="Ya, putuskan", exact=True).click()
    consent.get_by_role("button", name="Sambungkan", exact=True).wait_for(timeout=5000)
    if errs:
        fail(f"catalogue: console errors {errs[:3]}")
    ctx.close()

    # 1d. packages (contract 0004 §9): Paket lists installed, updates and detached units and the index line; Perbarui opens
    #     the change set with "Rencana paket"; Hapus data needs the unit name; request-only disables refresh and purge
    for width in (1440, 390):
        ctx, page, errs = new_page(browser, width, "light")
        page.goto(BASE + "?demo=1#/packages")
        page.wait_for_selector(".rk-table tbody tr", timeout=15000)
        page.wait_for_function("document.querySelector('.cn-main').innerText.includes('Terpasang')", timeout=5000)
        txt = page.locator(".cn-main").inner_text()
        for want in ("Terpasang", "Pembaruan", "Dilepas", "Indeks", "412", "pipeline", "campaigns", "bundled"):
            if want not in txt:
                fail(f"{width} packages: missing {want!r}")
        # data patches (contract 0134 §6): each patch with its record here, or waiting for the migration
        page.wait_for_selector(".cn-patches .rk-table tbody tr", timeout=5000)
        ptxt = page.locator(".cn-patches").inner_text()
        for want in ("Perbaikan data", "Pisahkan nama depan dan belakang", "41 diubah", "Tidak perlu", "Menunggu migrasi", "1 menunggu migrasi", "parties/pisah_nama"):
            if want not in ptxt:
                fail(f"{width} packages data patches: missing {want!r} in {ptxt[:300]!r}")
        if page.locator(".cn-nav, .rk-sidebar").first.count() and width >= 1280 and "Paket" not in page.locator(".rk-sidebar, nav").first.inner_text():
            fail(f"{width} packages: no Paket entry in the sidebar")
        # Lepas follows installed_by membership (a list): enabled when it holds "config", disabled when only required
        lepas = lambda name: page.locator("tr", has_text=name).filter(has=page.get_by_role("button", name="Lepas", exact=True)).first.get_by_role("button", name="Lepas", exact=True)
        if lepas("pipeline").is_disabled():
            fail(f"{width} packages: Lepas disabled for pipeline (installed_by [config])")
        if not lepas("parties").is_disabled():
            fail(f"{width} packages: Lepas enabled for parties (installed_by [pipeline])")
        page.locator("tr", has_text="pipeline").filter(has=page.get_by_role("button", name="Perbarui", exact=True)).first.get_by_role("button", name="Perbarui", exact=True).click()
        page.wait_for_function("location.hash.indexOf('#/changesets/cs_') === 0", timeout=5000)
        page.wait_for_selector(".cn-pkgplan", timeout=5000)
        pl = page.locator(".cn-pkgplan").inner_text()
        for want in ("Rencana paket", "1.0.0 \u2192 2.0.0", "sedang", "deal-value-to-amount", "custom/deal.rk", "Buka di Ubah", "tidak ada di model deal"):
            if want not in pl.replace("\n", " ") and want not in pl:
                fail(f"{width} packages plan: missing {want!r} in {pl[:400]!r}")
        # the data patch the upgrade ships, rehearsed in this org (contract 0134 §5); its steps open with the keyboard
        page.wait_for_selector(".cn-patchplan", timeout=5000)
        pp = page.locator(".cn-patchplan").inner_text()
        for want in ("Perbaikan data", "Isi tim deal lama dari pemiliknya", "pipeline/isi_tim", "sejak 2.0.0", "6 diubah di kopi-senja", "Siap"):
            if want not in pp:
                fail(f"{width} packages plan data patch: missing {want!r} in {pp[:300]!r}")
        summ = page.locator(".cn-patchplan summary").first
        summ.focus()
        page.keyboard.press("Enter")
        if "update deal DEAL-00001" not in page.locator(".cn-patchplan").inner_text():
            fail(f"{width} packages plan data patch: Enter on the summary did not show the steps")
        if page.evaluate("document.documentElement.scrollWidth > window.innerWidth + 1"):
            fail(f"{width} packages plan: the page scrolls sideways")
        page.locator(".cn-pkgplan").get_by_role("button", name="Buka di Ubah").first.click()
        page.wait_for_selector(".rk-dialog", timeout=5000)
        try:
            page.wait_for_function("document.querySelector('.rk-dialog select') && document.querySelector('.rk-dialog select').value === 'custom/deal.rk'", timeout=5000)
        except Exception:
            fail(f"{width} packages plan: Buka di Ubah did not select custom/deal.rk")
        page.locator(".rk-dialog").get_by_role("button", name="Batal").click()
        page.wait_for_selector(".rk-dialog", state="detached", timeout=5000)
        # Hapus data: the owner types the unit name; the button stays disabled until it matches
        page.goto(BASE + "?demo=1#/packages")
        page.wait_for_selector(".rk-table tbody tr", timeout=15000)
        page.locator("tr", has_text="campaigns").get_by_role("button", name="Hapus data", exact=True).click()
        page.wait_for_selector(".rk-dialog", timeout=5000)
        dlg_txt = page.locator(".rk-dialog").inner_text()
        if "Cadangan diambil dulu" not in dlg_txt or "rangka purge" not in dlg_txt:
            fail(f"{width} packages purge dialog: {dlg_txt[:300]!r}")
        go = page.locator(".rk-dialog").get_by_role("button", name="Usulkan penghapusan")
        if not go.is_disabled():
            fail(f"{width} packages purge: confirm enabled before the name is typed")
        page.locator(".rk-dialog input").first.fill("campaign")
        if not go.is_disabled():
            fail(f"{width} packages purge: confirm enabled for a partial name")
        page.locator(".rk-dialog input").first.fill("campaigns")
        if go.is_disabled():
            fail(f"{width} packages purge: confirm still disabled after the full name")
        go.click()
        page.wait_for_function("location.hash.indexOf('#/changesets/cs_') === 0", timeout=5000)
        page.wait_for_selector(".cn-pkgplan", timeout=5000)
        # apply is the operator's: the Console says which command to run
        page.locator("[data-action=approve]").click()
        page.locator(".rk-dialog .rk-btn-primary").last.click()
        page.wait_for_function("document.querySelector('.rk-pagehead .rk-chip').textContent.toLowerCase().includes('disetujui')", timeout=5000)
        if "rangka purge --changeset cs_" not in page.locator(".cn-main").inner_text():
            fail(f"{width} packages purge change set: no operator command shown")
        page.locator("[data-action=apply]").click()
        page.locator(".rk-dialog .rk-btn-primary, .rk-dialog .rk-btn-danger-solid").last.click()
        page.wait_for_function("[...document.querySelectorAll('.rk-toast')].some(function (t) { return t.innerText.includes('Console tidak menerapkannya'); })", timeout=5000)
        if page.locator(".rk-pagehead .rk-chip").first.inner_text().strip().lower() != "disetujui":
            fail(f"{width} packages purge: status after apply is {page.locator('.rk-pagehead .rk-chip').first.inner_text()!r}, want Disetujui")
        # request-only: refresh and purge are disabled and the reason is shown
        page.goto(BASE + "?demo=1&request_only=1#/packages")
        page.wait_for_selector(".rk-table tbody tr", timeout=15000)
        page.wait_for_function("document.querySelector('.cn-main').innerText.includes('request-only')", timeout=5000)
        if "tidak mengambil dari jaringan" not in page.locator(".cn-main").inner_text():
            fail(f"{width} packages request-only: reason not shown")
        if not page.get_by_role("button", name="Muat ulang indeks", exact=True).is_disabled():
            fail(f"{width} packages request-only: Muat ulang indeks is enabled")
        if not page.locator("tr", has_text="campaigns").get_by_role("button", name="Hapus data", exact=True).is_disabled():
            fail(f"{width} packages request-only: Hapus data is enabled")
        if errs:
            fail(f"{width} packages: console errors {errs[:3]}")
        ctx.close()

    # Katalog: source column and the "Versi baru tersedia" badge (0004 §9)
    ctx, page, errs = new_page(browser, 1440, "light")
    page.goto(BASE + "?demo=1#/catalogue")
    page.wait_for_selector(".rk-table tbody tr", timeout=15000)
    page.wait_for_function("document.querySelector('.cn-main').innerText.includes('Versi baru tersedia')", timeout=5000)
    heads = page.locator(".rk-table thead").first.inner_text()
    if "Sumber" not in heads:
        fail(f"catalogue: no Sumber column in {heads!r}")
    prow = page.locator(".rk-table tbody tr", has_text="pipeline").first
    if "Versi baru tersedia" not in prow.inner_text() or "index" not in prow.inner_text():
        fail(f"catalogue: pipeline row has no badge or source: {prow.inner_text()!r}")
    if "Versi baru tersedia" in page.locator(".rk-table tbody tr", has_text="crm").first.inner_text():
        fail("catalogue: crm has a new-version badge")
    if errs:
        fail(f"catalogue badge: console errors {errs[:3]}")
    ctx.close()

    # 1e. Pemetaan data (contract 0081): the WhatsApp drawer links its mapping; the HubSpot mapping shows its value map,
    #     previews the last event without saving, and an edited value map is proposed as a change set to mappings/<name>.rk
    for width in (1440, 390):
        ctx, page, errs = new_page(browser, width, "light")
        page.goto(BASE + "?demo=1#/connectors")
        page.wait_for_selector(".rk-table tbody tr", timeout=15000)
        page.locator(".rk-table tbody tr", has_text="whatsapp_business").first.click()
        try:
            page.locator(".rk-drawer a[href='#/mappings/whatsapp_lead']").click(timeout=5000)
            page.wait_for_function("(() => { const t = document.querySelector('.rk-pagehead h1'); return !!t && t.innerText.includes('Chat WhatsApp jadi lead'); })()", timeout=5000)
        except Exception as e:
            fail(f"{width} mappings: the connector drawer does not link its mapping ({str(e)[:200]})")
        page.goto(BASE + "?demo=1#/connectors")
        page.wait_for_selector(".rk-table tbody tr", timeout=15000)
        page.locator(".rk-pagehead").get_by_role("button", name="Pemetaan data").click()  # Konektor's header opens the list
        page.wait_for_function("location.hash === '#/mappings'", timeout=5000)
        page.wait_for_selector(".rk-table tbody tr", timeout=15000)
        page.locator(".rk-table tbody tr", has_text="hubspot_deal").first.click()
        page.wait_for_selector(".cn-map-row", timeout=5000)
        txt = page.locator(".cn-main").inner_text()
        for want in ("Peta nilai: Tahap", "closedwon", "Menang", "Dicocokkan lewat", "deal_name"):
            if want not in txt:
                fail(f"{width} mapping detail: {want!r} not shown")
        page.get_by_role("button", name="Coba", exact=True).click()
        page.wait_for_selector(".cn-map-verdict", timeout=5000)
        out = page.locator(".cn-main").inner_text()
        if "Membuat data baru" not in out or "Negosiasi" not in out or "Tidak ada yang disimpan" not in out:
            fail(f"{width} mapping preview: {out[-400:]!r}")
        page.get_by_role("button", name="Ubah pemetaan").click()
        page.get_by_label("Jadi Tahap (3)").select_option("won")
        page.get_by_role("button", name="Coba pemetaan yang diubah").click()
        try:
            page.wait_for_function("(() => { const v = document.querySelector('.cn-map-verdict'); const t = v && v.parentElement.querySelector('table'); return !!t && t.innerText.includes('Menang'); })()", timeout=5000)
        except Exception:
            fail(f"{width} mapping preview after edit: {page.locator('.cn-map-verdict').locator('..').inner_text()!r}")
        if width < 1280:
            small = page.evaluate(SMALL_JS)
            if small:
                fail(f"{width} mapping editor: tap targets under 44px {small[:6]}")
        ov = page.evaluate(OVERFLOW_JS)
        if ov["doc"] > ov["W"] + 1 or ov["out"]:
            fail(f"{width} mapping editor: overflow {ov}")
        page.get_by_role("button", name="Usulkan perubahan").click()
        page.wait_for_selector(".rk-dialog .cn-diff tr.ins", timeout=5000)
        dlg = page.locator(".rk-dialog").inner_text()
        if "contractsent: won" not in dlg:
            fail(f"{width} mapping propose: the diff does not show the new value")
        # review M2: the description and the file's header comment survive the rewrite
        if "description: {id: 'Deal yang berubah di HubSpot" not in dlg or "# HubSpot deal_modified ke peluang" not in dlg:
            fail(f"{width} mapping propose: the description or the header comment is dropped: {dlg[:600]!r}")
        page.locator(".rk-dialog .rk-btn-primary").click()
        page.wait_for_function("location.hash.indexOf('#/changesets/cs_') === 0", timeout=5000)
        page.wait_for_selector(".cn-diff tr.ins", timeout=5000)
        if "mappings/hubspot_deal.rk" not in page.locator(".cn-main").inner_text():
            fail(f"{width} mapping propose: the change set does not write mappings/hubspot_deal.rk")
        if args.shots:
            page.screenshot(path=os.path.join(args.shots, f"mapping-changeset-{width}.png"))
        if errs:
            fail(f"{width} mappings: console errors {errs[:3]}")
        ctx.close()

    # 1f. back from the vendor (contract 0090 §4): the result opens the connector, says what happened, and leaves the
    #     address bar
    ctx, page, errs = new_page(browser, 390, "light")
    page.goto(BASE + "?demo=1&oauth=error&code=consent_denied&connector=moka#/connectors")
    page.wait_for_selector(".rk-drawer", timeout=15000)
    page.wait_for_function("document.body.innerText.includes('Persetujuan dibatalkan di halaman penyedia.')", timeout=5000)
    if "oauth=" in page.evaluate("location.href") or "Moka" not in page.locator(".rk-drawer").inner_text():
        fail(f"consent return: {page.evaluate('location.href')}")
    if errs:
        fail(f"consent return: console errors {errs[:3]}")
    ctx.close()

    # 1d. Webhook keluar (contract 0092): create one (the secret shows once), send a test, open a delivery, turn it off;
    #     a declared one activates with its secret; a non-owner gets the owner-only notice; at both widths
    for width in (1440, 390):
        ctx, page, errs = new_page(browser, width, "light")
        page.goto(BASE + "?demo=1#/webhooks")
        page.wait_for_selector(".rk-table tbody tr", timeout=15000)
        txt = page.locator(".cn-main").inner_text()
        if "Gudang pusat" not in txt or "Belum diaktifkan" not in txt:
            fail(f"{width} webhooks: list {txt[:200]!r}")
        page.get_by_role("button", name="Buat webhook").first.click()
        page.wait_for_selector(".rk-drawer form", timeout=5000)
        dw = page.locator(".rk-drawer")
        dw.get_by_label("Nama").fill("Gudang uji")
        dw.get_by_label("Alamat penerima").fill("http://10.0.0.5/x")
        dw.locator(".rk-select-btn").first.click()
        page.locator(".rk-pop-search input").fill("Faktur penjualan diajukan")
        page.locator(".rk-pop .rk-opt").first.click()
        page.keyboard.press("Escape")
        dw.get_by_role("button", name="Buat webhook").click()
        page.wait_for_selector(".rk-field-error", timeout=5000)  # http and an IP address are refused at the field
        dw.get_by_label("Alamat penerima").fill("https://hook.contoh.id/rangka?token=abc")
        dw.get_by_role("button", name="Buat webhook").click()
        page.wait_for_selector(".cn-secret code", timeout=5000)
        secret = page.locator(".cn-secret code").inner_text()
        if not secret.startswith("whsec_"):
            fail(f"{width} webhooks: secret {secret!r}")
        if "token=abc" in page.locator(".rk-drawer").inner_text():
            fail(f"{width} webhooks: URL query shown in the clear")
        # Salin: "Tersalin" only when the clipboard took it; else the text is selected and the person copies it (L6)
        page.get_by_role("button", name="Salin").click()
        page.wait_for_function("document.querySelector('.rk-drawer').innerText.match(/Tersalin|salin manual/)", timeout=5000)
        if "salin manual" in page.locator(".rk-drawer").inner_text() and page.evaluate("String(window.getSelection())") != secret:
            fail(f"{width} webhooks: copy failed and the secret is not selected")
        page.get_by_role("button", name="Kirim uji").click()
        page.wait_for_function("document.querySelector('.rk-drawer').innerText.includes('Terkirim')", timeout=8000)
        page.locator(".rk-drawer .rk-table tbody tr").first.click()
        page.wait_for_function("document.querySelector('.rk-drawer').innerText.includes('webhook:test')", timeout=5000)
        page.get_by_role("button", name="Matikan").click()
        page.wait_for_function("document.querySelector('.rk-drawer').innerText.includes('Nyalakan')", timeout=5000)
        # close and reopen: the secret is never shown again
        page.get_by_role("button", name="Tutup").first.click()
        page.locator(".rk-table tbody tr", has_text="Gudang uji").first.click()
        page.wait_for_selector(".rk-drawer", timeout=5000)
        if page.locator(".cn-secret code").count():
            fail(f"{width} webhooks: the secret shows twice")
        page.get_by_role("button", name="Tutup").first.click()
        # a declaration changed since activation: it says so and sends again only after Konfirmasi ulang (H1)
        page.locator(".rk-table tbody tr", has_text="Laporan harian").first.click()
        page.wait_for_selector(".rk-drawer .rk-alert:has-text('berubah sejak diaktifkan')", timeout=5000)
        # a stale view is refused (re-review 18.9): confirm and activate carry the declaration_hash the page showed
        r = page.evaluate("""async () => { const a = RangkaConsole.api;
          const c = await a.confirmWebhook('site.laporan_harian', 'stale').then(() => 'ok', e => e.status + ' ' + e.code);
          const s = await a.rotateWebhookSecret('site.data_harian').then(() => 'ok', e => e.status + ' ' + e.code); return c + '|' + s; }""")
        if r != "409 declaration_changed|409 declaration_changed":
            fail(f"{width} webhooks: stale confirm/activate gave {r}")
        page.get_by_role("button", name="Konfirmasi ulang").click()
        page.wait_for_function("!document.querySelector('.rk-drawer').innerText.includes('berubah sejak diaktifkan')", timeout=5000)
        page.get_by_role("button", name="Tutup").first.click()
        page.locator(".rk-table tbody tr", has_text="Gudang data harian").first.click()
        page.get_by_role("button", name="Aktifkan (buat rahasia)").click()
        page.get_by_role("alertdialog").get_by_role("button", name="Buat rahasia").click()
        page.wait_for_selector(".cn-secret code", timeout=5000)
        if page.locator(".rk-drawer").get_by_role("button", name="Hapus").count():
            fail(f"{width} webhooks: a declared webhook offers Hapus")
        ov = page.evaluate(OVERFLOW_JS)
        if ov["doc"] > ov["W"] + 1 or ov["out"]:
            fail(f"{width} webhooks drawer: overflow {ov}")
        if args.shots:
            page.screenshot(path=os.path.join(args.shots, f"webhooks-{width}.png"))
        if errs:
            fail(f"{width} webhooks: console errors {errs[:3]}")
        ctx.close()
    ctx, page, errs = new_page(browser, 1440, "light")  # only the owner: a sales manager sees why, and no Buat webhook
    page.goto(BASE + "?demo=1#/webhooks")
    page.wait_for_selector(".rk-table tbody tr", timeout=15000)
    page.locator(".cn-demo-note .rk-seg button", has_text="Manajer sales").click()
    page.wait_for_selector(".rk-alert:has-text('Hanya pemilik usaha')", timeout=5000)
    if page.get_by_role("button", name="Buat webhook").count():
        fail("webhooks: Buat webhook offered to a sales manager")
    if errs:
        fail(f"webhooks non-owner: console errors {errs[:3]}")
    ctx.close()

    # 1e. Log galat and Monitor job (contract 0131): open groups by source, a group's occurrences link to their job,
    #     Tandai selesai; the monitor filters by state, a dead-lettered job is replayed after a confirmation; a
    #     non-owner gets the owner-only notice on the error log; at both widths
    for width in (1440, 390):
        ctx, page, errs = new_page(browser, width, "light")
        page.goto(BASE + "?demo=1#/errors")
        page.wait_for_function("document.querySelector('.cn-main') && document.querySelector('.cn-main').innerText.includes('Nomor WhatsApp wajib diisi')", timeout=15000)
        txt = page.locator(".cn-main").inner_text()
        if "Nomor WhatsApp wajib diisi" not in txt or "connection reset" in txt:
            fail(f"{width} errors: open list {txt[:300]!r}")
        page.locator(".rk-table tbody tr", has_text="Nomor WhatsApp wajib diisi").first.click()
        page.wait_for_selector(".rk-drawer .rk-table tbody tr", timeout=5000)
        if "whatsapp_to_lead" not in page.locator(".rk-drawer").inner_text():
            fail(f"{width} errors: drawer {page.locator('.rk-drawer').inner_text()[:200]!r}")
        page.locator(".rk-drawer").get_by_role("button", name="Tandai selesai").click()
        page.wait_for_selector(".rk-drawer button:has-text('Buka lagi')", timeout=5000)
        ov = page.evaluate(OVERFLOW_JS)
        if ov["doc"] > ov["W"] + 1 or ov["out"]:
            fail(f"{width} errors drawer: overflow {ov}")
        page.get_by_role("button", name="Tutup").first.click()
        page.wait_for_function("!document.querySelector('.cn-main').innerText.includes('Nomor WhatsApp wajib diisi')", timeout=5000)
        # a request id typed in the search finds its group
        g = page.evaluate("RangkaConsole.api.errors({state: 'open'}).then(r => r.data[r.data.length - 1])")
        rid = g["last_request_id"]
        page.get_by_label("Cari pesan, flow, rute atau request id").fill(rid)
        page.get_by_role("search").get_by_role("button", name="Cari").click()
        page.wait_for_selector(".cn-note:has-text('request id')", timeout=5000)
        page.wait_for_function("(m) => { const rows = [...document.querySelectorAll('.cn-main .rk-table tbody tr')]; return rows.length === 1 && rows[0].innerText.includes(m); }", arg=g["message"][:30], timeout=5000)
        if args.shots:
            page.screenshot(path=os.path.join(args.shots, f"errors-{width}.png"))
        # the monitor: filter by Dibuang, open the dead-lettered job, replay it
        page.goto(BASE + "?demo=1#/jobs")
        page.wait_for_selector(".cn-count", timeout=15000)
        page.locator(".cn-count", has_text="Dibuang").first.click()
        page.wait_for_function("document.querySelectorAll('.rk-table tbody tr').length === 1", timeout=5000)
        page.locator(".rk-table tbody tr").first.click()
        page.wait_for_selector(".rk-drawer .rk-alert:has-text('dead letter')", timeout=5000)
        page.locator(".rk-drawer").get_by_role("button", name="Ulangi job").click()
        page.get_by_role("alertdialog").get_by_role("button", name="Ulangi").click()
        try:
            page.wait_for_function("location.hash === '#/jobs/1291' && document.querySelector('.rk-drawer').innerText.includes('Job #1284')", timeout=5000)
        except Exception:
            fail(f"{width} jobs: replay did not open the new job ({page.url})")
        ov = page.evaluate(OVERFLOW_JS)
        if ov["doc"] > ov["W"] + 1 or ov["out"]:
            fail(f"{width} jobs drawer: overflow {ov}")
        r = page.evaluate("RangkaConsole.api.replayJob(1285).then(() => 'ok', e => e.status + ' ' + e.code)")
        if r != "409 job_not_dead":
            fail(f"{width} jobs: replaying a retryable job gave {r}")
        if args.shots:
            page.screenshot(path=os.path.join(args.shots, f"jobs-{width}.png"))
        if errs:
            fail(f"{width} errors/jobs: console errors {errs[:3]}")
        ctx.close()
    ctx, page, errs = new_page(browser, 1440, "light")  # the error log is the owner's
    page.goto(BASE + "?demo=1#/errors")
    page.wait_for_selector(".cn-count", timeout=15000)
    page.locator(".cn-demo-note .rk-seg button", has_text="Manajer sales").click()
    page.locator(".cn-main").get_by_role("button", name="Muat ulang").click()
    page.wait_for_selector(".rk-alert:has-text('Hanya pemilik usaha')", timeout=5000)
    if errs:
        fail(f"errors non-owner: console errors {errs[:3]}")
    ctx.close()

    # 1e2. Profil permintaan (contract 0155): the start card and the past recording; a recording's routes, heaviest
    #      statements and requests; a request's drawer groups its repeated statements (the N+1 sign); start and stop
    #      a recording; a non-owner gets the owner-only notice; at both widths
    for width in (1440, 390):
        ctx, page, errs = new_page(browser, width, "light")
        page.goto(BASE + "?demo=1#/profiler")
        page.wait_for_selector(".cn-main .rk-table tbody tr", timeout=15000)
        txt = page.locator(".cn-main").inner_text()
        for want in ("Rekam permintaan", "Nilai data tidak pernah dicatat", "Dihentikan", "ceo@saga.co.id"):
            if want not in txt:
                fail(f"{width} profiler: list lacks {want!r}: {txt[:300]!r}")
        page.locator(".cn-main .rk-table tbody tr").first.click()
        page.wait_for_function("location.hash === '#/profiler/1' && document.querySelector('.cn-main').innerText.includes('Pernyataan SQL terberat')", timeout=5000)
        txt = page.locator(".cn-main").inner_text()
        for want in ("GET /api/v1/reports/{name}", "from m_customer where org_id = $1", "Paling lambat"):
            if want not in txt:
                fail(f"{width} profiler: recording lacks {want!r}")
        ov = page.evaluate(OVERFLOW_JS)
        if ov["doc"] > ov["W"] + 1 or ov["out"]:
            fail(f"{width} profiler recording: overflow {ov}")
        # the list request with one customer and one item lookup per row
        page.locator(".rk-card:has(.cn-prof-filters) .rk-table tbody tr", has_text="GET /api/v1/r/{model}").first.click()
        page.wait_for_selector(".rk-drawer:has-text('Pernyataan berulang')", timeout=5000)
        dtxt = page.locator(".rk-drawer").inner_text()
        if "dipanggil 24×" not in dtxt or "Semua pernyataan (51)" not in dtxt or "terlama" not in dtxt:
            fail(f"{width} profiler: drawer {dtxt[:400]!r}")
        ov = page.evaluate(OVERFLOW_JS)
        if ov["doc"] > ov["W"] + 1 or ov["out"]:
            fail(f"{width} profiler drawer: overflow {ov}")
        if args.shots:
            page.screenshot(path=os.path.join(args.shots, f"profiler-request-{width}.png"))
        page.get_by_role("button", name="Tutup").first.click()
        page.wait_for_function("location.hash === '#/profiler/1'", timeout=5000)
        page.wait_for_selector(".rk-drawer", state="detached", timeout=5000)
        page.wait_for_timeout(300)
        # filter by route
        page.locator(".cn-prof-filters select").select_option("GET /api/v1/meta")
        try:
            page.wait_for_function("(() => { const rows = [...document.querySelectorAll('.rk-card:has(.cn-prof-filters) .rk-table tbody tr')]; return rows.length === 5 && rows.every(r => r.innerText.includes('/api/v1/meta')); })()", timeout=5000)
        except Exception:
            fail(f"{width} profiler: route filter {page.locator('.rk-card:has(.cn-prof-filters)').inner_text()[:400]!r}")
        # start a recording, then stop it
        page.goto(BASE + "?demo=1#/profiler")
        page.wait_for_selector(".cn-prof-start", timeout=15000)
        page.get_by_label("Lama merekam").select_option("15")
        page.get_by_role("button", name="Mulai merekam").click()
        page.wait_for_function("location.hash === '#/profiler/2' && document.querySelector('.cn-main').innerText.includes('Sedang merekam')", timeout=5000)
        if "15 menit lagi" not in page.locator(".cn-main").inner_text() and "14 menit lagi" not in page.locator(".cn-main").inner_text():
            fail(f"{width} profiler: running card {page.locator('.cn-main').inner_text()[:300]!r}")
        if args.shots:
            page.screenshot(path=os.path.join(args.shots, f"profiler-running-{width}.png"))
        page.get_by_role("button", name="Hentikan").click()
        page.wait_for_function("!document.querySelector('.cn-main').innerText.includes('Sedang merekam') && !!document.querySelector('.cn-main button:not([disabled])')", timeout=5000)
        r = page.evaluate("RangkaConsole.api.profiles().then(r => r.data[0].state + ' ' + r.data[0].stop_reason + ' ' + (r.running === null))")
        if r != "ended stopped true":
            fail(f"{width} profiler: after stop {r}")
        # delete the stopped one
        page.get_by_role("button", name="Hapus").click()
        page.get_by_role("alertdialog").get_by_role("button", name="Hapus").click()
        page.wait_for_function("location.hash === '#/profiler'", timeout=5000)
        if errs:
            fail(f"{width} profiler: console errors {errs[:3]}")
        ctx.close()
    ctx, page, errs = new_page(browser, 1440, "light")  # the profiler is the owner's
    page.goto(BASE + "?demo=1#/profiler")
    page.wait_for_selector(".cn-prof-start", timeout=15000)
    page.locator(".cn-demo-note .rk-seg button", has_text="Manajer sales").click()
    page.locator(".cn-main").get_by_role("button", name="Muat ulang").click()
    page.wait_for_selector(".rk-alert:has-text('Hanya pemilik usaha')", timeout=5000)
    if errs:
        fail(f"profiler non-owner: console errors {errs[:3]}")
    ctx.close()

    # 1f. Skrip (contract 0108): the list with each script's state and last run; a script's drawer has its code and run
    #     log; the owner switches one off after a confirmation (then the drawer says a change set turns it on again);
    #     a sales manager gets the owner and head-office notice; at both widths
    for width in (1440, 390):
        ctx, page, errs = new_page(browser, width, "light")
        page.goto(BASE + "?demo=1#/scripts")
        page.wait_for_function("document.querySelector('.cn-main') && document.querySelector('.cn-main').innerText.includes('Rekap penjualan untuk kasir')", timeout=15000)
        txt = page.locator(".cn-main").inner_text()
        for want in ("Tanggal kirim sesudah tanggal pesan", "Rekap penjualan untuk kasir", "Dimatikan", "1 skrip dimatikan", "Validasi"):
            if want not in txt:
                fail(f"{width} scripts: missing {want!r} in {txt[:300]!r}")
        page.locator(".rk-table tbody tr", has_text="Tanggal kirim sesudah tanggal pesan").first.click()
        page.wait_for_selector(".rk-drawer .rk-table tbody tr", timeout=5000)
        dtxt = page.locator(".rk-drawer").inner_text()
        for want in ("function validate", "Kena batas", "script_limit cpu", "baris 2", "juga di formulir", "Matikan skrip"):
            if want not in dtxt:
                fail(f"{width} scripts drawer: missing {want!r} in {dtxt[:400]!r}")
        page.locator(".rk-drawer").get_by_role("button", name="Matikan skrip").click()
        page.get_by_role("alertdialog").get_by_role("button", name="Matikan").click()
        page.wait_for_selector(".rk-drawer .cn-note:has-text('change set yang mengubah berkas skrip ini')", timeout=5000)
        ov = page.evaluate(OVERFLOW_JS)
        if ov["doc"] > ov["W"] + 1 or ov["out"]:
            fail(f"{width} scripts drawer: overflow {ov}")
        if args.shots:
            page.screenshot(path=os.path.join(args.shots, f"scripts-{width}.png"))
        page.get_by_role("button", name="Tutup").first.click()
        page.wait_for_selector(".rk-alert:has-text('2 skrip dimatikan')", timeout=5000)
        if errs:
            fail(f"{width} scripts: console errors {errs[:3]}")
        ctx.close()
    ctx, page, errs = new_page(browser, 1440, "light")  # scripts are the owner's and head office's
    page.goto(BASE + "?demo=1#/scripts")
    page.wait_for_function("document.querySelector('.cn-main') && document.querySelector('.cn-main').innerText.includes('Rekap penjualan untuk kasir')", timeout=15000)
    page.locator(".cn-demo-note .rk-seg button", has_text="Manajer sales").click()
    page.locator(".cn-main").get_by_role("button", name="Muat ulang").click()
    page.wait_for_selector(".rk-alert:has-text('Hanya pemilik atau kantor pusat')", timeout=5000)
    if errs:
        fail(f"scripts non-owner: console errors {errs[:3]}")
    ctx.close()

    # 2. no ?demo=1: the static server has no kernel, so the adapter falls back to demo
    ctx, page, errs = new_page(browser, 1440, "light")
    page.goto(BASE + "#/ringkasan")
    page.wait_for_selector(".rk-pagehead h1", timeout=15000)
    if "mode demo" not in page.locator(".cn-mode").inner_text().lower():
        fail("fallback: no Mode demo lozenge")
    real_errs = [e for e in errs if "404" not in e and "Failed to load resource" not in e]
    if real_errs:
        fail(f"fallback: console errors {real_errs}")
    ctx.close()

    # 3. change-set lifecycle in demo mode
    ctx, page, errs = new_page(browser, 1440, "light")
    page.goto(BASE + "?demo=1#/changesets/cs_ai7k2p9q")
    page.wait_for_selector("[data-action=validate]")

    def status_text():
        return page.locator(".rk-pagehead .rk-chip").first.inner_text().strip().lower()

    def act(action, confirm=None, expect=None):
        btn = page.locator(f"[data-action={action}]")
        try:
            page.wait_for_selector(f"[data-action={action}]:not([disabled])", timeout=3000)
        except Exception:
            pass
        if btn.is_disabled():
            fail(f"lifecycle: {action} disabled at status {status_text()}")
            return
        btn.click()
        if confirm:
            page.locator(".rk-dialog .rk-btn-primary, .rk-dialog .rk-btn-danger-solid").last.click()
        page.wait_for_function("(e) => document.querySelector('.rk-pagehead .rk-chip').textContent.toLowerCase() === e", arg=expect, timeout=5000)
        print("  ", action, "->", status_text())

    print("lifecycle cs_ai7k2p9q:", status_text())
    for a in ("approve", "apply", "revert"):
        if not page.locator(f"[data-action={a}]").is_disabled():
            fail(f"lifecycle: {a} enabled while proposed")
    act("validate", expect="tervalidasi")
    if not page.locator(".cn-findings li").count():
        fail("lifecycle: no validation findings shown")
    act("preview", expect="dipratinjau")
    if not page.locator(".cn-diff tr.ins").count():
        fail("lifecycle: preview diff missing")
    if "CREATE INDEX" not in page.locator(".rk-card").filter(has_text="Migrasi").first.inner_text():
        fail("lifecycle: preview SQL missing")
    if args.shots:
        page.screenshot(path=os.path.join(args.shots, "flow-previewed.png"), full_page=True)
    act("approve", confirm=True, expect="disetujui")
    act("apply", confirm=True, expect="diterapkan")
    page.evaluate("location.hash = '#/apps/model/sales_invoice'")
    page.wait_for_timeout(700)
    main = page.locator(".cn-main").inner_text()
    if "x_po_number" not in main or "Lapisan perusahaan" not in main:
        fail("lifecycle: applied overlay field x_po_number not shown as Lapisan perusahaan")
    page.evaluate("location.hash = '#/changesets/cs_ai7k2p9q'")
    page.wait_for_selector("[data-action=revert]:not([disabled])")
    act("revert", confirm=True, expect="dikembalikan")
    page.evaluate("location.hash = '#/apps/model/sales_invoice'")
    page.wait_for_timeout(500)
    if "x_po_number" in page.locator(".cn-main").inner_text():
        fail("lifecycle: x_po_number still there after revert")
    page.evaluate("location.hash = '#/changesets/cs_ai7k2p9q'")
    page.wait_for_timeout(600)
    if page.locator(".cn-timeline li").count() < 6:
        fail("lifecycle: history should have 6 entries")
    if args.shots:
        page.screenshot(path=os.path.join(args.shots, "flow-reverted.png"), full_page=True)

    # 4. high risk needs the owner
    page.locator(".cn-demo-note .rk-seg button", has_text="Manajer sales").click()
    page.evaluate("location.hash = '#/changesets/cs_sy9q4w2e'")
    page.wait_for_selector("[data-action=approve]")
    page.wait_for_timeout(500)
    if not page.locator("[data-action=approve]").is_disabled():
        fail("owner rule: approve enabled for sales_manager on high risk")
    if not page.locator(".rk-alert", has_text="tidak bisa menyetujui").count():
        fail("owner rule: no explanation shown")
    if args.shots:
        page.screenshot(path=os.path.join(args.shots, "owner-rule.png"), full_page=True)
    page.locator(".cn-demo-note .rk-seg button", has_text="Pemilik").click()
    page.wait_for_timeout(500)
    if page.locator("[data-action=approve]").is_disabled():
        fail("owner rule: approve still disabled for owner")

    # 4b. contract rules straight through the adapter (demo backend mirrors the kernel)
    page.locator(".cn-demo-note .rk-seg button", has_text="Manajer sales").click()
    page.wait_for_timeout(300)
    r = page.evaluate("""() => RangkaConsole.api.changesetAction('cs_sy9q4w2e', 'approve').then(() => 'ok', e => e.status + ' ' + e.code)""")
    if r != "403 owner_required":
        fail("owner rule: expected 403 owner_required, got " + r)
    page.locator(".cn-demo-note .rk-seg button", has_text="Pemilik").click()
    page.wait_for_timeout(300)
    r = page.evaluate("""async () => { const a = RangkaConsole.api; const cs = await a.proposeChangeset({title: 'Uji', ops: [{op: 'replace', path: 'themes/kopi_senja.rk', content: '# x'}]});
      await a.changesetAction(cs.id, 'validate'); return a.changesetAction(cs.id, 'approve').then(() => 'ok', e => e.status + ' ' + e.code); }""")
    if not r.startswith("409"):
        fail("approve from validated should be refused, got " + r)
    r = page.evaluate("""() => RangkaConsole.api.audit({kind: 'connector', limit: 50}).then(l => l.length && l.every(x => x.kind.indexOf('connector.') === 0))""")
    if not r:
        fail("audit ?kind=connector filter")
    r = page.evaluate("""() => RangkaConsole.api.proposeChangeset({title: 'x', ops: []}).then(() => 'ok', e => e.status + ' ' + (e.errors || []).length)""")
    if not r.startswith("422"):
        fail("propose without ops should be 422 with errors, got " + r)

    # 5. command menu
    page.keyboard.press("Control+k")
    page.wait_for_selector(".rk-cmd input")
    page.keyboard.type("Peluang")
    page.keyboard.press("Enter")
    page.wait_for_timeout(500)
    if "#/apps/model/deal" not in page.url:
        fail("cmdk: did not open the deal model (" + page.url + ")")

    # 6. theme via the switcher menu
    page.locator(".rk-side-switch").click()
    page.locator(".cn-switch-menu .rk-mi", has_text="Gelap").click()
    if page.evaluate("document.documentElement.getAttribute('data-theme')") != "dark":
        fail("theme: dark not applied")
    if page.locator(".cn-switch-menu").count():
        fail("switcher: menu still open after a pick")
    page.locator(".rk-side-switch").click()
    page.locator(".cn-switch-menu .rk-mi", has_text="Terang").click()

    # 7. propose a change from the switcher menu
    page.locator(".rk-side-switch").click()
    page.locator(".cn-switch-menu .rk-mi", has_text="Usulkan perubahan").click()
    page.wait_for_selector("#cn-editor")
    page.wait_for_function("document.querySelector('#cn-editor').value.length > 10")
    page.locator(".rk-dialog input").first.fill("Coba warna aksen")
    page.locator("#cn-editor").fill(page.locator("#cn-editor").input_value().replace("radius: standard", "radius: round"))
    page.locator(".rk-dialog .rk-btn-primary").click()
    page.wait_for_function("location.hash.indexOf('#/changesets/cs_') === 0", timeout=5000)
    page.wait_for_selector(".cn-diff tr.ins")
    if "diusulkan" != status_text():
        fail("propose: new change set not proposed")
    if errs:
        fail(f"interactions: console errors {errs[:3]}")
    ctx.close()

    # 8. sidebar: pinned entries, switcher, ⌘K from the search row, collapse kept across a reload
    ctx, page, errs = new_page(browser, 1280, "light")
    page.goto(BASE + "?demo=1#/ringkasan")
    page.wait_for_selector(".rk-pagehead h1", timeout=15000)
    if page.locator(".rk-topnav").count():
        fail("sidebar: TopNav still rendered")
    pinned = page.eval_on_selector_all(".rk-side nav > .rk-navgroup:first-child .rk-navlink", "els => els.map(e => e.textContent)")
    if [p_.rstrip("0123456789") for p_ in pinned] != ["Ringkasan", "Change set", "Audit log"]:
        fail(f"sidebar: pinned {pinned}")
    heads = page.eval_on_selector_all(".rk-side nav .rk-navgroup > p", "els => els.map(e => e.textContent)")
    if heads != ["Lapis 0–2 · Kernel dan sistem", "Lapis 3 · Integrasi", "Lapis 4 · Organisasi", "Lapis 5 · Aplikasi", "Lapis 6 · Presentasi"]:
        fail(f"sidebar: groups {heads}")
    sw = page.locator(".rk-side-switch").inner_text()
    if "Rangka Console" not in sw or "kopi-senja" not in sw:
        fail(f"sidebar: switcher text {sw!r}")
    if page.locator('.rk-side [aria-current=page]').inner_text() != "Ringkasan":
        fail("sidebar: Ringkasan not current")
    page.locator(".rk-side-search").click()
    page.wait_for_selector(".rk-cmd input")
    page.keyboard.press("Escape")
    page.locator(".rk-side-collapse button").click()
    if not page.locator(".rk-side.collapsed").count():
        fail("sidebar: did not collapse")
    page.reload()
    page.wait_for_selector(".rk-pagehead h1", timeout=15000)
    if not page.locator(".rk-side.collapsed").count():
        fail("sidebar: collapse not kept after reload")
    if args.shots:
        page.screenshot(path=os.path.join(args.shots, "1280-collapsed.png"))
    page.locator(".rk-side-collapse button").click()
    if errs:
        fail(f"sidebar: console errors {errs[:3]}")
    ctx.close()

    # 8b. tablet portrait: the sidebar is the icon rail; unfolding floats it over the page, picking a screen folds it
    ctx, page, errs = new_page(browser, 768, "light")
    page.goto(BASE + "?demo=1#/ringkasan")
    page.wait_for_selector(".rk-pagehead h1", timeout=15000)
    side = page.locator(".rk-side")
    if not side.is_visible() or "collapsed" not in (side.get_attribute("class") or "") or side.bounding_box()["width"] > 64:
        fail(f"tablet: sidebar is not the icon rail ({side.get_attribute('class')}, {side.bounding_box()})")
    page.get_by_role("button", name="Tampilkan menu").click()
    if "rk-side-float" not in (side.get_attribute("class") or "") or side.bounding_box()["width"] < 200 or not page.locator(".cn-rail-scrim").is_visible():
        fail("tablet: unfolding the rail does not float the full sidebar")
    page.locator(".rk-side .rk-navlink", has_text="Audit log").click()
    page.wait_for_function("location.hash === '#/audit'", timeout=3000)
    if "collapsed" not in (side.get_attribute("class") or "") or page.locator(".cn-rail-scrim").count():
        fail("tablet: picking a screen leaves the sidebar unfolded")
    if errs:
        fail(f"tablet rail: console errors {errs[:3]}")
    ctx.close()

    # 9. phone: the 48px bar opens the sidebar as a drawer; picking a screen closes it
    ctx, page, errs = new_page(browser, 390, "light")
    page.goto(BASE + "?demo=1#/ringkasan")
    page.wait_for_selector(".rk-pagehead h1", timeout=15000)
    if page.locator(".rk-side").is_visible():
        fail("phone: sidebar visible before opening the drawer")
    page.locator(".cn-mhead .cn-menu-btn").click()
    if not page.locator(".rk-side").is_visible() or page.locator(".rk-side-collapse").count():
        fail("phone: drawer not open, or it offers collapse")
    page.locator(".rk-side .rk-navlink", has_text="Audit log").click()
    page.wait_for_function("location.hash === '#/audit'", timeout=3000)
    if page.locator(".cn-nav-open").count():
        fail("phone: drawer still open after navigating")
    if errs:
        fail(f"phone: console errors {errs[:3]}")
    ctx.close()

    # 10. Zafdoz (contract 0020): a mocked kernel reporting features.ai gets the ask bar (⌘J), the drawer and the sidebar button;
    # demo mode never shows Zafdoz
    ctx, page, errs = new_page(browser, 1440, "light")
    page.goto(BASE + "?demo=1#/changesets")
    page.wait_for_selector(".rk-pagehead h1", timeout=15000)
    fx = page.evaluate("async () => { const a = window.RangkaConsole.api; return { meta: await a.meta(), status: await a.status(), cs: await a.changesets() }; }")
    page.keyboard.press("ControlOrMeta+j")
    page.wait_for_timeout(200)
    if page.locator(".rk-askbar").count() or page.locator(".cn-ask").count() or "Tanya Zafdoz" in page.locator(".rk-side").inner_text():
        fail("raka: shown in demo mode")
    page.locator(".rk-side-search").click()
    page.wait_for_selector(".rk-cmd input")
    page.keyboard.type("halo")
    if page.get_by_text("Tanya Zafdoz").count():
        fail("raka: ⌘K offers Tanya Zafdoz in demo mode")
    ctx.close()

    CHAT_FRAMES = [("tool", {"name": "rangka_list", "summary": "Membaca 20 faktur…"}), ("text", {"delta": "Ada 3 faktur jatuh tempo. "}),
                   ("text", {"delta": "Aku juga menyusun usulan field Nomor PO."}),
                   ("changeset", {"id": "cs_ai7k2p9q", "title": "Tambah field Nomor PO", "risk": "low", "status": "previewed"}), ("done", {})]

    def mock_kernel(page, ai_on, sent):
        def js(route, body):
            route.fulfill(status=200, content_type="application/json", body=json.dumps(body))
        meta = dict(fx["meta"], features=dict(fx["meta"].get("features") or {}, ai=ai_on))
        page.route(re.compile(r".*/auth/me$"), lambda r: js(r, {"id": "u1", "email": "ceo@saga.co.id", "name": "Pemilik", "org": "o1", "roles": ["owner"]}))
        page.route(re.compile(r".*/api/v1/system/status$"), lambda r: js(r, fx["status"]))
        page.route(re.compile(r".*/api/v1/meta$"), lambda r: js(r, meta))
        page.route(re.compile(r".*/api/v1/changesets$"), lambda r: js(r, {"data": fx["cs"]}))
        page.route(re.compile(r".*/api/v1/events.*"), lambda r: r.abort())

        def chat(route):
            sent.append(json.loads(route.request.post_data or "{}"))
            route.fulfill(status=200, content_type="text/event-stream", body="".join(f"event: {t}\ndata: {json.dumps(d)}\n\n" for t, d in CHAT_FRAMES))
        page.route(re.compile(r".*/api/v1/ai/chat$"), chat)

    for width in (1440, 390):
        ctx, page, errs = new_page(browser, width, "light")
        sent = []
        mock_kernel(page, True, sent)
        page.goto(BASE + "#/changesets")
        page.wait_for_selector(".rk-pagehead h1", timeout=15000)
        if width == 390:
            page.locator(".cn-mhead .cn-menu-btn").click()
            page.locator(".rk-side .cn-ask").wait_for(timeout=3000)
            page.locator(".rk-side .cn-ask").click()
            if page.locator(".cn-nav-open").count():
                fail("raka 390: the nav drawer stays open after Tanya Zafdoz")
        else:
            if not page.locator(".rk-side .cn-ask").count():
                fail("raka 1440: no Tanya Zafdoz in the sidebar")
            page.keyboard.press("ControlOrMeta+j")
        bar = page.get_by_role("dialog", name="Tanya Zafdoz")
        bar.wait_for(timeout=5000)
        chip = bar.locator(".rk-askbar-chip").inner_text()
        if "Change set" not in chip:
            fail(f"raka {width}: ask bar context {chip!r}")
        box = bar.get_by_role("textbox", name="Tanya Zafdoz")
        box.fill("berapa faktur jatuh tempo?")
        box.press("Enter")
        drawer = page.get_by_role("complementary", name="Percakapan dengan Zafdoz")
        drawer.get_by_text("Aku juga menyusun usulan field Nomor PO.", exact=False).wait_for(timeout=10000)
        if drawer.get_by_text("Membaca 20 faktur…").count() != 1:
            fail(f"raka {width}: no activity line")
        if drawer.get_by_text("Tambah field Nomor PO").count() != 1:
            fail(f"raka {width}: no change set card")
        if not sent or sent[0]["message"] != "berapa faktur jatuh tempo?" or sent[0].get("context", {}).get("route") != "#/changesets":
            fail(f"raka {width}: request body {sent[:1]}")
        if width == 1440:
            if page.locator("html").get_attribute("data-raka") != "dock":
                fail("raka 1440: not docked")
            cb = page.locator(".cn-shell").bounding_box()
            if cb["x"] + cb["width"] > 1440 - 400 + 1:
                fail(f"raka 1440: the console runs under the dock, right edge {cb['x'] + cb['width']}")
            ov = page.evaluate("() => [document.scrollingElement.scrollHeight, innerHeight]")
            if ov[0] > ov[1]:
                fail(f"raka 1440: the console scrolls vertically under the dock, scrollHeight {ov[0]} > {ov[1]}")
            sb = page.locator(".cn-shell > .rk-side").bounding_box()
            if sb["y"] < 0 or sb["y"] + sb["height"] > 900 + 1:
                fail(f"raka 1440: the console sidebar leaves the window under the dock, {sb}")
            drawer.get_by_role("button", name="Perbesar").click()
            page.wait_for_function("() => document.documentElement.dataset.raka === 'full'", timeout=3000)
            page.keyboard.press("Escape")
            page.wait_for_function("() => document.documentElement.dataset.raka === 'dock'", timeout=3000)
        else:
            if drawer.get_by_role("button", name="Perbesar").count() or page.locator("html").get_attribute("data-raka"):
                fail("raka 390: Perbesar or data-raka on a phone")
        ov = page.evaluate("() => document.documentElement.scrollWidth <= window.innerWidth + 1")
        if not ov:
            fail(f"raka {width}: horizontal page scroll with the drawer open")
        drawer.get_by_role("button", name="Lihat pratinjau").click()
        page.wait_for_function("location.hash === '#/changesets/cs_ai7k2p9q'", timeout=3000)
        if args.shots:
            page.screenshot(path=os.path.join(args.shots, f"raka-{width}.png"))
        if errs:
            fail(f"raka {width}: console errors {errs[:3]}")
        keys = page.evaluate("() => Object.keys(sessionStorage).filter(k => k.startsWith('rk.console.ai'))")
        if keys != ["rk.console.ai.ceo@saga.co.id"]:
            fail(f"raka {width}: history keys {keys}")
        if width == 1440:  # Keluar removes the conversation
            page.route(re.compile(r".*/auth/logout$"), lambda r: r.fulfill(status=200, content_type="application/json", body="{}"))
            page.evaluate("() => sessionStorage.setItem('rk.ai.o1.ceo@saga.co.id', '[]')")
            page.locator(".rk-side-switch").click()
            page.get_by_role("menuitem", name="Keluar").click()
            page.wait_for_function("() => !Object.keys(sessionStorage).some(k => k.startsWith('rk.console.ai') || k.startsWith('rk.ai.'))", timeout=5000)
        ctx.close()
        if width == 1440:  # ⌘K offers Tanya Zafdoz and prefills the ask bar with the query
            ctx, page, errs = new_page(browser, 1440, "light")
            mock_kernel(page, True, [])
            page.goto(BASE + "#/changesets")
            page.wait_for_selector(".rk-pagehead h1", timeout=15000)
            page.keyboard.press("ControlOrMeta+k")
            page.wait_for_selector(".rk-cmd input")
            page.mouse.move(1, 1)
            page.keyboard.type("stok menipis")
            page.get_by_role("dialog", name="Menu perintah").get_by_role("group", name="Tanya Zafdoz").locator(".rk-cmd-item").click()
            val = page.get_by_role("dialog", name="Tanya Zafdoz").get_by_role("textbox", name="Tanya Zafdoz").input_value()
            if val != "stok menipis":
                fail(f"raka ⌘K: ask bar prefilled with {val!r}")
            ctx.close()

    # a kernel without features.ai: no Zafdoz either
    ctx, page, errs = new_page(browser, 1440, "light")
    mock_kernel(page, False, [])
    page.goto(BASE + "#/changesets")
    page.wait_for_selector(".rk-pagehead h1", timeout=15000)
    page.keyboard.press("ControlOrMeta+j")
    page.wait_for_timeout(200)
    if page.locator(".rk-askbar").count() or page.locator(".cn-ask").count():
        fail("raka: shown without features.ai")
    ctx.close()
    browser.close()

httpd.shutdown()
print("\n%d failures" % len(failures))
sys.exit(1 if failures else 0)
