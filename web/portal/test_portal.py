#!/usr/bin/env python3
"""End-to-end suite for the customer portal pages at phone width (contract 0130 §8, rangka-os#388; web pages, 0158).

    python3 web/portal/test_portal.py [--width 390] [--shots DIR] [--keep] [-k NAME]

Builds the kernel into a temp dir, starts a throwaway Postgres (kernel/scripts/pgtemp.sh) and, for each scenario, a
database and a kernel serving one fixture site with --web <repo>/web: kernel/testdata/open-portal (catalogue),
order-page (order_page), booking-portal (booking) and web-pages (a web page and its blog). The owner (ceo@saga.co.id / rangka-demo) makes the records and
switches the page on over HTTP; then a visitor without cookies uses the page in Chromium at 390 x 844 with touch.

A scenario fails on an exception, a console error, an HTTP answer >= 400 or a failed request the scenario did not
expect, a horizontal scroll at that width, or a visible tap target smaller than 24 x 24 px (WCAG 2.5.8).

Prints SKIP and exits 0 when Go, Playwright or the PostgreSQL server binaries are missing; exits 1 on any failure.
"""
import argparse, http.cookiejar, json, os, re, shutil, socket, subprocess, sys, tempfile, time, traceback, urllib.error, urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.abspath(os.path.join(HERE, "..", ".."))
KERNEL = os.path.join(ROOT, "kernel")
TESTDATA = os.path.join(KERNEL, "testdata")
OWNER = ("ceo@saga.co.id", "rangka-demo")
ORG = "kopi-senja"


class Http:
    """A cookie-keeping client for the owner's setup calls."""

    def __init__(self, base):
        self.base = base
        self.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

    def call(self, method, path, body=None, want=None):
        data = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request(self.base + path, data=data, method=method, headers={"Content-Type": "application/json"})
        try:
            with self.opener.open(req, timeout=15) as r:
                status, text = r.status, r.read().decode()
        except urllib.error.HTTPError as e:
            status, text = e.code, e.read().decode()
        out = json.loads(text) if text else None
        if want is not None and status != want:
            raise AssertionError(f"{method} {path} = {status}, want {want}: {text[:300]}")
        return out

    def make(self, model, body):
        return self.call("POST", "/api/v1/r/" + model, body, 201)["name"]


class Kernel:
    """One kernel serving one fixture site on its own database."""

    def __init__(self, bin_path, cluster_url, tmp, fixture, name=None):
        name = name or fixture  # two scenarios may serve one fixture: each gets its own copy and database
        self.dir = os.path.join(tmp, name)
        shutil.copytree(os.path.join(TESTDATA, fixture), self.dir)
        # the owner signs in with a password alone, as in the kernel's tests (owners need two-factor by default)
        with open(os.path.join(self.dir, "site", "system.rk"), "w") as f:
            f.write("db: {driver: postgres, url: '${DATABASE_URL}'}\nauth:\n  two_factor: optional\n")
        db = "portal_e2e_" + name.replace("-", "_") + "_" + str(os.getpid())
        r = subprocess.run(["psql", cluster_url, "-v", "ON_ERROR_STOP=1", "-q", "-c", f"create database {db}"], capture_output=True, text=True, timeout=60)
        if r.returncode:
            raise RuntimeError("create database: " + r.stderr[-500:])
        self.db = re.sub(r"/[^/?]+(\?|$)", "/" + db + r"\1", cluster_url, count=1)
        common = ["--apps", os.path.join(self.dir, "apps"), "--site", os.path.join(self.dir, "site"), "--db", self.db]
        for cmd in (["migrate"] + common, ["seed"] + common + ["--org", ORG, "--email", OWNER[0], "--password", OWNER[1]]):
            r = subprocess.run([bin_path] + cmd, capture_output=True, text=True, timeout=180)
            if r.returncode:
                raise RuntimeError(f"rangka {cmd[0]} ({fixture}): {r.stderr[-800:]}")
        s = socket.socket(); s.bind(("127.0.0.1", 0)); port = s.getsockname()[1]; s.close()
        self.log = open(os.path.join(tmp, name + ".log"), "w")
        self.proc = subprocess.Popen([bin_path, "serve"] + common + ["--addr", f"127.0.0.1:{port}", "--web", os.path.join(ROOT, "web"),
                                     "--templates", os.path.join(ROOT, "templates"), "--org", ORG, "--files-dir", os.path.join(tmp, name + "-files")],
                                    stdout=self.log, stderr=subprocess.STDOUT)
        self.base = f"http://127.0.0.1:{port}"
        for _ in range(150):
            if self.proc.poll() is not None:
                raise RuntimeError(f"rangka serve ({fixture}) exited: {self.tail()}")
            try:
                urllib.request.urlopen(self.base + "/portal/portal.css", timeout=1)
                break
            except Exception:
                time.sleep(0.2)
        else:
            raise RuntimeError(f"rangka serve ({fixture}) did not answer: {self.tail()}")
        self.owner = Http(self.base)
        self.owner.call("POST", "/auth/login", {"email": OWNER[0], "password": OWNER[1]}, 200)

    def tail(self):
        self.log.flush()
        with open(self.log.name) as f:
            return "".join(f.readlines()[-20:])

    def stop(self):
        self.proc.terminate()
        try:
            self.proc.wait(10)
        except subprocess.TimeoutExpired:
            self.proc.kill()
        self.log.close()


# ---------------------------------------------------------------------------------------------- checks

def phone_layout(page):
    """No horizontal scroll, and every visible control at least 24 x 24 px (a radio or check box: its label)."""
    over = page.evaluate("() => document.documentElement.scrollWidth - window.innerWidth")
    if over > 1:
        raise AssertionError(f"the page scrolls sideways by {over}px")
    small = page.evaluate("""() => [...document.querySelectorAll('button, a[href], input:not([type=hidden]), textarea, select')]
        .filter(e => !e.closest('[aria-hidden=true]') && e.offsetParent !== null)
        .map(e => [e, ((e.type === 'radio' || e.type === 'checkbox') && e.closest('label') || e).getBoundingClientRect()])
        .filter(([e, r]) => r.width > 0 && (r.height < 24 || r.width < 24))
        .map(([e, r]) => (e.textContent || e.name || e.tagName).trim().slice(0, 30) + ' ' + Math.round(r.width) + 'x' + Math.round(r.height))""")
    if small:
        raise AssertionError("tap targets under 24px: " + "; ".join(small[:5]))


# ---------------------------------------------------------------------------------------------- scenarios

def test_catalogue(page, k, ctx):
    """catalogue (0109 §3): two items, delivery, address and contact; the receipt shows the kernel's total; cancel."""
    o = k.owner
    o.make("barang", {"nama": "Kopi susu", "harga": 20000, "grup": "Minum", "keterangan": "Gula aren"})
    o.make("barang", {"nama": "Roti bakar", "harga": 15000, "grup": "Makan"})
    o.call("POST", "/api/v1/portal/katalog/open", {}, 201)
    page.goto(k.base + f"/p/{ORG}/katalog")
    page.get_by_role("button", name="Tambah Kopi susu").click()
    page.get_by_role("button", name=re.compile(r"^Tambah · ")).click()
    page.get_by_role("button", name="Tambah Roti bakar").click()
    page.get_by_role("button", name=re.compile(r"^Tambah · ")).click()
    phone_layout(page)
    page.get_by_role("button", name=re.compile("Lihat keranjang")).click()
    page.get_by_label("Nama").fill("Budi Santoso")
    page.get_by_label("Nomor telepon").fill("0812 3456 7890")
    page.get_by_label("Diantar").check()
    page.get_by_label("Alamat").fill("Jl. Melati 3, Blok M")
    page.get_by_text("Perkiraan", exact=True).wait_for()  # the kernel's estimate: 20.000 + 15.000 + 10.000 delivery
    if "45.000" not in page.locator(".sums").inner_text():
        raise AssertionError("estimate: " + page.locator(".sums").inner_text())
    phone_layout(page)
    page.get_by_role("button", name=re.compile("Kirim pesanan")).click()
    page.wait_for_url(re.compile(r"/p/kopi-senja/katalog/[A-Za-z0-9_-]{43}$"))
    page.locator(".receipt-title").wait_for()
    text = page.locator(".receipt").inner_text()
    for want in ("1× Kopi susu", "1× Roti bakar", "45.000", "Baru"):
        if want not in text:
            raise AssertionError(f"receipt lacks {want!r}: {text}")
    phone_layout(page)
    page.get_by_role("button", name="Batalkan").click()
    page.get_by_role("button", name="Ya, batalkan").click()
    page.locator(".tag", has_text="Dibatalkan").wait_for()
    orders = o.call("GET", "/api/v1/r/pesanan_web", None, 200)["data"]
    if len(orders) != 1 or orders[0]["status"] != "batal" or orders[0]["total"] != 45000:
        raise AssertionError(f"orders = {orders}")


def test_order_page(page, k, ctx):
    """order_page (0073 §9): a table's QR link; one item; the order waits for the cashier; cancel within 2 minutes."""
    o = k.owner
    meja = o.make("meja", {"nama": "A3"})
    o.make("menu", {"nama": "Kopi susu", "harga": 18000, "grup": "Minuman"})
    link = o.call("POST", "/api/v1/portal/pesan/links", {"record": meja}, 201)
    page.goto(k.base + link["path"])
    page.get_by_role("button", name="Tambah Kopi susu").click()
    page.get_by_role("button", name=re.compile(r"^Tambah · ")).click()
    phone_layout(page)
    page.get_by_role("button", name=re.compile("Lihat keranjang")).click()
    phone_layout(page)
    page.get_by_role("button", name=re.compile("Kirim pesanan")).click()
    page.get_by_text("Menunggu kasir").first.wait_for()
    phone_layout(page)
    orders = o.call("GET", "/api/v1/r/pesanan", None, 200)["data"]
    if len(orders) != 1 or orders[0]["total"] != 18000 or orders[0]["meja"] != meja:
        raise AssertionError(f"orders = {orders}")
    page.get_by_role("button", name="Batalkan pesanan ini").click()
    page.get_by_text("Dibatalkan").first.wait_for()
    if o.call("GET", "/api/v1/r/pesanan", None, 200)["data"][0]["status"] != "batal":
        raise AssertionError("the order is not cancelled")


def first_free_slot(page, first_day=1):
    """Picks days in order from first_day (tomorrow: always more than the 2 hours cancel_before ahead) until one has a
    free start; clicks it and returns the day's and the start's labels."""
    days = page.locator(".booking-days .chip")
    for i in range(first_day, days.count()):
        days.nth(i).click()
        page.wait_for_function("() => !document.body.textContent.includes('Memuat jam yang kosong')")
        free = page.locator(".booking-slots .slot:not([disabled])")
        if free.count():
            label = free.first.inner_text()
            free.first.click()
            return days.nth(i).inner_text(), label
    raise AssertionError("no free slot in the booking window")


def test_booking(page, k, ctx):
    """booking (0130): a service, a chair and a day; the first free hour; the receipt; the hour is taken for the next
    visitor; cancel frees it."""
    o = k.owner
    cabang = o.make("cabang", {"nama": "Blok M"})
    o.make("layanan", {"nama": "Potong rambut", "durasi": 30, "harga": 50000})
    o.make("kursi", {"nama": "Kursi A", "cabang": cabang})
    o.call("POST", "/api/v1/portal/reservasi/open", {"record": cabang}, 201)
    url = k.base + f"/p/{ORG}/reservasi/@blok-m"
    page.goto(url)
    page.get_by_label(re.compile("Potong rambut")).check()
    page.get_by_label("Kursi A").check()
    day, hour = first_free_slot(page)
    phone_layout(page)
    page.get_by_label("Nama").fill("Sari")
    page.get_by_label("Nomor telepon").fill("0813 2222 3333")
    summary = page.locator(".booking-summary").inner_text()
    if hour not in summary or "Kursi A" not in summary:
        raise AssertionError("summary: " + summary)
    page.get_by_role("button", name="Pesan jam ini").click()
    page.wait_for_url(re.compile(r"/p/kopi-senja/reservasi/[A-Za-z0-9_-]{43}$"))
    receipt = page.url
    page.locator(".receipt-title").wait_for()
    text = page.locator(".receipt").inner_text()
    for want in ("Potong rambut", "Kursi A", hour, "50.000", "Menunggu konfirmasi"):
        if want not in text:
            raise AssertionError(f"receipt lacks {want!r}: {text}")
    phone_layout(page)
    rows = o.call("GET", "/api/v1/r/reservasi", None, 200)["data"]
    if len(rows) != 1 or rows[0]["harga"] != 50000 or rows[0]["hp"] != "+6281322223333":
        raise AssertionError(f"bookings = {rows}")

    # the next visitor sees that hour taken on Kursi A
    other = ctx["browser"].new_context(viewport=page.viewport_size, is_mobile=True, has_touch=True)
    p2 = other.new_page()
    p2.goto(url)
    p2.get_by_label(re.compile("Potong rambut")).check()
    p2.get_by_label("Kursi A").check()
    p2.get_by_role("button", name=day).click()
    p2.wait_for_function("() => document.querySelector('.booking-slots')")
    taken = p2.get_by_role("button", name=f"{hour}, penuh")
    if not taken.is_disabled():
        raise AssertionError("the booked hour is still offered")
    other.close()

    # cancel from the receipt (the hour is a day or more away), and the hour is free again
    page.goto(receipt)
    page.get_by_role("button", name="Batalkan reservasi").click()
    phone_layout(page)
    page.get_by_role("button", name="Ya, batalkan").click()
    page.locator(".tag", has_text="Dibatalkan").wait_for()
    if o.call("GET", "/api/v1/r/reservasi", None, 200)["data"][0]["status"] != "batal":
        raise AssertionError("the booking is not cancelled")
    page.goto(url)
    page.get_by_label(re.compile("Potong rambut")).check()
    page.get_by_label("Kursi A").check()
    page.get_by_role("button", name=day).click()
    page.get_by_role("button", name=hour, exact=True).wait_for()
    if page.get_by_role("button", name=hour, exact=True).is_disabled():
        raise AssertionError("the cancelled hour is not free again")
    phone_layout(page)


def test_booking_consent(page, k, ctx):
    """booking beside public web forms (0130 beside 0129 §3, §4): the class page asks for consent; its phone carries
    the "Data pribadi" mark; booking without the box is stopped on the page, with it the booking is made and the
    notify role's member is told."""
    o = k.owner
    o.call("POST", "/api/v1/portal/kelas/open", {}, 201)
    url = k.base + f"/p/{ORG}/kelas"
    page.goto(url)
    first_free_slot(page, 0)
    phone = page.locator(".field-label", has_text="Nomor telepon")
    if phone.locator(".tag.personal").count() != 1:
        raise AssertionError("the phone has no Data pribadi mark")
    page.get_by_label("Nomor telepon").fill("0813 4444 5555")
    box = page.get_by_role("checkbox", name=re.compile("Saya setuju nomor HP"))
    phone_layout(page)
    page.get_by_role("button", name="Pesan jam ini").click()
    page.get_by_text("Centang persetujuan dulu ya.").wait_for()
    if box.get_attribute("aria-invalid") != "true" or o.call("GET", "/api/v1/r/kelas_daftar", None, 200)["data"]:
        raise AssertionError("a booking went without consent")
    box.check()
    page.get_by_role("button", name="Pesan jam ini").click()
    page.wait_for_url(re.compile(r"/p/kopi-senja/kelas/[A-Za-z0-9_-]{43}$"))
    page.locator(".receipt-title").wait_for()
    phone_layout(page)
    rows = o.call("GET", "/api/v1/r/kelas_daftar", None, 200)["data"]
    if len(rows) != 1 or rows[0]["hp"] != "+6281344445555":
        raise AssertionError(f"bookings = {rows}")


def test_web_page(page, k, ctx):
    """web page (contract 0158): the home page's menu, map and contact form, the blog and a post, server-rendered HTML."""
    o = k.owner
    o.make("barang", {"nama": "Kopi susu", "harga": 25000, "grup": "Kopi", "keterangan": "Gula aren", "modal": 9100})
    o.make("barang", {"nama": "Roti sobek", "harga": 18000, "grup": "Roti", "habis": True})
    for p in ("katalog", "kontak", "beranda", "kabar"):
        o.call("POST", f"/api/v1/portal/{p}/open", {}, 201)
    o.call("POST", "/api/v1/web/posts", {"page": "kabar", "title": "Menu baru: kopi pandan", "category": "promo", "status": "published",
                                         "summary": "Mulai Senin.", "body": "Kopi pandan **dingin** mulai Senin."}, 201)
    page.goto(k.base + f"/p/{ORG}")
    page.get_by_role("heading", name="Kopi Senja", level=1).wait_for()
    if page.evaluate("() => [...document.scripts].filter(s => !s.src && s.type !== 'application/ld+json').length"):
        raise AssertionError("inline script on a web page")
    menu = page.locator("#menu").inner_text()
    for want in ("Kopi susu", "Rp", "25.000", "Habis"):
        if want not in menu:
            raise AssertionError(f"menu lacks {want!r}: {menu}")
    if "9.100" in page.content():
        raise AssertionError("a hidden field is on the page")
    phone_layout(page)
    page.get_by_role("button", name="Tampilkan peta").click()
    page.locator(".leaflet-container").wait_for()
    form = page.locator("form.cform")
    form.get_by_label("Nama").fill("Rina")
    form.get_by_role("button", name="Kirim").click()  # subject and message are required: the page says so first
    form.locator(".err:not([hidden])").first.wait_for()
    form.get_by_label("Subjek").select_option("harga")
    form.get_by_label("Pesan").fill("Ada paket untuk kantor?")
    form.get_by_role("button", name="Kirim").click()
    form.get_by_text("Terima kasih, kami hubungi Anda.").wait_for()
    leads = o.call("GET", "/api/v1/r/prospek", None, 200)["data"]
    if len(leads) != 1 or leads[0]["nama"] != "Rina" or leads[0]["subjek"] != "harga":
        raise AssertionError(f"leads = {leads}")
    page.get_by_role("navigation", name="Menu").get_by_role("link", name="Kabar").click()
    page.get_by_role("link", name=re.compile("Menu baru: kopi pandan")).click()
    page.get_by_role("heading", name="Menu baru: kopi pandan", level=1).wait_for()
    if "dingin" not in page.locator("article").inner_text():
        raise AssertionError("post body missing")
    phone_layout(page)


SCENARIOS = [("catalogue", "open-portal", test_catalogue), ("order_page", "order-page", test_order_page), ("booking", "booking-portal", test_booking),
             ("booking_consent", "booking-portal", test_booking_consent), ("web_page", "web-pages", test_web_page)]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--width", type=int, default=390)
    ap.add_argument("--shots", help="save a screenshot per scenario here")
    ap.add_argument("--keep", action="store_true", help="keep the temp dir (kernel logs, sites)")
    ap.add_argument("-k", dest="filter", help="run only scenarios whose name contains this")
    ap.add_argument("--cluster", default=os.environ.get("RANGKA_TEST_DATABASE_URL", ""),
                    help="a running Postgres to make the databases in (default $RANGKA_TEST_DATABASE_URL, else a pgtemp cluster)")
    args = ap.parse_args()

    def skip(why):
        print("SKIP portal suite:", why)
        sys.exit(0)

    if not shutil.which("go"):
        skip("go not installed")
    if not shutil.which("psql"):
        skip("psql not installed")
    try:
        from playwright.sync_api import sync_playwright
    except ImportError:
        skip("playwright not installed (pip install playwright && playwright install chromium)")
    scenarios = [s for s in SCENARIOS if not args.filter or args.filter in s[0]]
    tmp = tempfile.mkdtemp(prefix="rk-portal-")
    env = dict(os.environ, PGTEMP_STATE=os.path.join(tmp, ".pgtemp"))
    pgtemp = os.path.join(KERNEL, "scripts", "pgtemp.sh")
    failures, kernels, pg_started, skipped = [], [], False, None
    try:
        bin_path = os.path.join(tmp, "rangka")
        b = subprocess.run(["go", "build", "-o", bin_path, "./cmd/rangka"], cwd=KERNEL, capture_output=True, text=True, timeout=600)
        if b.returncode:
            raise RuntimeError("kernel does not build:\n" + b.stderr[-1500:])
        cluster = args.cluster
        if not cluster:
            pg_started = True
            # stderr to a file: the postgres pg_ctl starts keeps the descriptors it inherits open
            with open(os.path.join(tmp, "pgtemp.err"), "w+") as errf:
                pg = subprocess.run([pgtemp, "start"], stdout=subprocess.PIPE, stderr=errf, text=True, env=env, timeout=600)
                errf.seek(0)
                err = errf.read()
            if pg.returncode:
                if "no PostgreSQL server binaries found" in err:
                    skipped = "PostgreSQL server binaries not found"
                    raise SystemExit
                raise RuntimeError("postgres did not start: " + err[-800:])
            cluster = pg.stdout.strip().splitlines()[-1]
        with sync_playwright() as pw:
            br = pw.chromium.launch()
            for name, fixture, fn in scenarios:
                t0 = time.time()
                bctx = None
                try:
                    k = Kernel(bin_path, cluster, tmp, fixture, name)
                    kernels.append(k)
                    bctx = br.new_context(viewport={"width": args.width, "height": 844}, is_mobile=True, has_touch=True)
                    page = bctx.new_page()
                    errs, bad, failed = [], [], []
                    page.on("pageerror", lambda e, errs=errs: errs.append("pageerror: " + str(e)))
                    page.on("console", lambda m, errs=errs: errs.append(m.text) if m.type == "error" and not m.text.startswith("Failed to load resource") else None)
                    page.on("response", lambda r, bad=bad: bad.append(f"{r.status} {r.request.method} {r.url}") if r.status >= 400 else None)
                    page.on("requestfailed", lambda r, failed=failed, k=k: failed.append(f"{r.url} ({r.failure})") if r.url.startswith(k.base) else None)
                    fn(page, k, {"browser": br})
                    problems = (["HTTP errors: " + " | ".join(bad[:5])] if bad else []) + \
                               (["failed requests: " + " | ".join(failed[:5])] if failed else []) + \
                               (["console errors: " + " | ".join(errs[:3])] if errs else [])
                    if problems:
                        raise AssertionError("; ".join(problems))
                    print(f"ok   {name} ({time.time() - t0:.1f}s)")
                except Exception as e:
                    failures.append(f"{name}: {type(e).__name__}: {e}")
                    print("FAIL", failures[-1])
                    if not isinstance(e, AssertionError):
                        traceback.print_exc(limit=3)
                if args.shots and bctx:
                    os.makedirs(args.shots, exist_ok=True)
                    try:
                        bctx.pages[0].screenshot(path=os.path.join(args.shots, f"{name}-{args.width}.png"), full_page=True)
                    except Exception:
                        pass
                if bctx:
                    bctx.close()
            br.close()
    except SystemExit:
        pass
    except Exception as e:
        failures.append(f"setup: {e}")
        print("FAIL", failures[-1])
    finally:
        for k in kernels:
            k.stop()
        if pg_started:
            subprocess.run([pgtemp, "stop"], env=env, capture_output=True)
        if args.keep:
            print("kept", tmp)
        else:
            shutil.rmtree(tmp, ignore_errors=True)
    if skipped:
        skip(skipped)
    print(f"{'OK' if not failures else 'FAILED'}: {len(scenarios)} scenario(s) at width {args.width}, {len(failures)} failure(s)")
    sys.exit(1 if failures else 0)


if __name__ == "__main__":
    main()
