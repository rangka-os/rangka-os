#!/usr/bin/env python3
"""Performance of the demo web page (contract 0158, rangka-os#389 acceptance: Lighthouse performance >= 90).

    python3 web/portal/perf_web.py [--runs 3] [--min 90] [--out FILE] [--keep]

Builds the kernel, makes a database in $RANGKA_TEST_DATABASE_URL (or a pgtemp cluster) and serves the fixture
kernel/testdata/web-pages as test_portal.py does. The owner adds twelve menu rows, uploads a 1280 x 720 JPEG hero
picture and puts it on the home page through a change set (the way Halaman publik saves), writes three posts and
switches the pages on. Then the home page /p/kopi-senja is measured:

- with Lighthouse (its default mobile preset: Moto G Power viewport, simulated slow 4G and 4x CPU slowdown), when a
  `lighthouse` binary is found ($LIGHTHOUSE, node_modules/.bin of this workspace, or PATH), against the Chromium that
  Playwright installed; the median performance score of --runs runs is reported and must be >= --min;
- else with Playwright over the Chrome DevTools protocol at 412 x 823 under the same throttling (150 ms RTT, 1.6 Mbps
  down, 750 kbps up, CPU 4x): FCP, LCP, TBT, CLS and the bytes transferred, each against Lighthouse's mobile
  thresholds for a score of 90 (FCP <= 1.8 s, LCP <= 2.5 s, TBT <= 200 ms, CLS <= 0.1), on the median run by LCP.

Prints SKIP and exits 0 when Go, Playwright or Postgres are missing; exits 1 when the page misses the bar.
"""
import argparse, glob, json, os, shutil, statistics, subprocess, sys, tempfile, time, urllib.request, uuid

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import test_portal as tp  # noqa: E402  (Kernel, Http, ROOT, KERNEL, ORG)

PAGE = "/p/" + tp.ORG


def multipart(field, filename, data, ctype):
    boundary = uuid.uuid4().hex
    body = (f"--{boundary}\r\nContent-Disposition: form-data; name=\"{field}\"; filename=\"{filename}\"\r\n"
            f"Content-Type: {ctype}\r\n\r\n").encode() + data + f"\r\n--{boundary}--\r\n".encode()
    return body, "multipart/form-data; boundary=" + boundary


def hero_jpeg(browser):
    """A 1280 x 720 photo-like JPEG (a gradient with noise), made by Chromium so no image library is needed."""
    pg = browser.new_page(viewport={"width": 1280, "height": 720})
    pg.set_content("""<body style="margin:0"><canvas id=c width=1280 height=720></canvas><script>
      const c = document.getElementById('c').getContext('2d'), g = c.createLinearGradient(0, 0, 1280, 720);
      g.addColorStop(0, '#6b3e26'); g.addColorStop(.5, '#c98a4b'); g.addColorStop(1, '#f3e3c3'); c.fillStyle = g; c.fillRect(0, 0, 1280, 720);
      for (let i = 0; i < 9000; i++) { c.fillStyle = `rgba(${Math.random()*255|0},${Math.random()*120|0},40,.08)`; c.fillRect(Math.random()*1280, Math.random()*720, 6, 6); }
    </script></body>""")
    data = pg.screenshot(type="jpeg", quality=72)
    pg.close()
    return data


def setup(k, browser):
    o = k.owner
    rows = [("Kopi susu gula aren", 25000, "Kopi"), ("Americano", 22000, "Kopi"), ("Cappuccino", 28000, "Kopi"), ("Kopi pandan", 27000, "Kopi"),
            ("Teh tarik", 18000, "Teh"), ("Teh melati", 12000, "Teh"), ("Roti sobek", 18000, "Roti"), ("Roti bakar keju", 20000, "Roti"),
            ("Croissant", 24000, "Roti"), ("Pisang goreng", 15000, "Camilan"), ("Singkong keju", 16000, "Camilan"), ("Air mineral", 6000, "Lain")]
    for name, price, group in rows:
        o.make("barang", {"nama": name, "harga": price, "grup": group, "keterangan": "Dibuat setiap pagi."})
    body, ctype = multipart("file", "hero.jpg", hero_jpeg(browser), "image/jpeg")
    req = urllib.request.Request(k.base + "/api/v1/web/media", data=body, method="POST", headers={"Content-Type": ctype})
    with o.opener.open(req, timeout=30) as r:
        media = json.loads(r.read().decode())
    cs = o.call("POST", "/api/v1/changesets", {"title": "Ubah halaman web Beranda", "ops": [{"op": "patch", "path": "portal/beranda.rk",
                "patch": [{"op": "add", "path": "/blocks/0/image", "value": media["id"]}]}]}, 201)
    for verb in ("validate", "preview"):
        o.call("POST", f"/api/v1/changesets/{cs['id']}/{verb}", None, 200)
    o.call("POST", f"/api/v1/changesets/{cs['id']}/approve", {}, 200)
    if o.call("POST", f"/api/v1/changesets/{cs['id']}/apply", None, 200)["status"] != "applied":
        raise RuntimeError("change set not applied")
    for p in ("katalog", "kontak", "beranda", "kabar"):
        o.call("POST", f"/api/v1/portal/{p}/open", {}, 201)
    for i, title in enumerate(["Menu baru: kopi pandan", "Libur akhir tahun", "Kelas sangrai kopi"]):
        o.call("POST", "/api/v1/web/posts", {"page": "kabar", "title": title, "summary": "Kabar dari Kopi Senja.", "body": "Isi tulisan.",
                                             "category": "kabar", "status": "published", "cover": media["id"] if i == 0 else ""}, 201)
    return media


def find_lighthouse():
    cands = [os.environ.get("LIGHTHOUSE", "")] + sorted(glob.glob(os.path.join(tp.ROOT, "..", "*", "node_modules", ".bin", "lighthouse")))
    cands.append(shutil.which("lighthouse") or "")
    for c in cands:
        if c and os.path.exists(c):
            return os.path.abspath(c)
    return None


def run_lighthouse(lh, chrome, url, tmp):
    out = os.path.join(tmp, f"lh-{uuid.uuid4().hex[:6]}.json")
    env = dict(os.environ, CHROME_PATH=chrome)
    r = subprocess.run([lh, url, "--only-categories=performance", "--output=json", "--output-path=" + out, "--quiet",
                        "--chrome-flags=--headless=new --no-sandbox --disable-gpu"], capture_output=True, text=True, env=env, timeout=300)
    if r.returncode or not os.path.exists(out):
        raise RuntimeError("lighthouse failed: " + (r.stderr or r.stdout)[-800:])
    with open(out) as f:
        rep = json.load(f)
    a = rep["audits"]
    num = lambda k: round(a[k]["numericValue"], 3) if k in a and a[k].get("numericValue") is not None else None
    return {"score": round(rep["categories"]["performance"]["score"] * 100), "fcp_ms": num("first-contentful-paint"),
            "lcp_ms": num("largest-contentful-paint"), "tbt_ms": num("total-blocking-time"), "cls": num("cumulative-layout-shift"),
            "si_ms": num("speed-index"), "bytes": num("total-byte-weight"), "lighthouse": rep.get("lighthouseVersion"),
            "form_factor": rep.get("configSettings", {}).get("formFactor"), "throttling": rep.get("configSettings", {}).get("throttlingMethod")}


CDP_METRICS = """() => new Promise(done => {
  const out = {lcp: 0, cls: 0, long: []};
  new PerformanceObserver(l => { for (const e of l.getEntries()) out.lcp = e.startTime; }).observe({type: 'largest-contentful-paint', buffered: true});
  new PerformanceObserver(l => { for (const e of l.getEntries()) if (!e.hadRecentInput) out.cls += e.value; }).observe({type: 'layout-shift', buffered: true});
  new PerformanceObserver(l => { for (const e of l.getEntries()) out.long.push([e.startTime, e.duration]); }).observe({type: 'longtask', buffered: true});
  setTimeout(() => {
    const fcp = (performance.getEntriesByName('first-contentful-paint')[0] || {}).startTime || 0;
    const nav = performance.getEntriesByType('navigation')[0];
    const bytes = [nav, ...performance.getEntriesByType('resource')].reduce((s, e) => s + (e.transferSize || 0), 0);
    const tbt = out.long.filter(([s]) => s >= fcp).reduce((s, [, d]) => s + Math.max(0, d - 50), 0);
    done({fcp_ms: fcp, lcp_ms: out.lcp, tbt_ms: tbt, cls: out.cls, bytes, requests: performance.getEntriesByType('resource').length + 1});
  }, 3000);
})"""


def run_cdp(browser, url):
    ctx = browser.new_context(viewport={"width": 412, "height": 823}, is_mobile=True, has_touch=True, device_scale_factor=1.75)
    page = ctx.new_page()
    cdp = ctx.new_cdp_session(page)
    cdp.send("Network.enable")
    cdp.send("Network.setCacheDisabled", {"cacheDisabled": True})
    cdp.send("Network.emulateNetworkConditions", {"offline": False, "latency": 150, "downloadThroughput": 1.6 * 1024 * 1024 / 8,
                                                   "uploadThroughput": 750 * 1024 / 8})
    cdp.send("Emulation.setCPUThrottlingRate", {"rate": 4})
    page.goto(url, wait_until="load")
    m = page.evaluate(CDP_METRICS)
    ctx.close()
    m["pass"] = m["fcp_ms"] <= 1800 and m["lcp_ms"] <= 2500 and m["tbt_ms"] <= 200 and m["cls"] <= 0.1
    return {k: (round(v, 3) if isinstance(v, float) else v) for k, v in m.items()}


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--runs", type=int, default=3)
    ap.add_argument("--min", type=int, default=90)
    ap.add_argument("--out", help="write the result as JSON here")
    ap.add_argument("--keep", action="store_true")
    ap.add_argument("--no-lighthouse", action="store_true", help="measure with Playwright/CDP only")
    ap.add_argument("--cluster", default=os.environ.get("RANGKA_TEST_DATABASE_URL", ""))
    args = ap.parse_args()
    if not shutil.which("go") or not shutil.which("psql"):
        print("SKIP perf: go or psql missing"); sys.exit(0)
    try:
        from playwright.sync_api import sync_playwright
    except ImportError:
        print("SKIP perf: playwright not installed"); sys.exit(0)
    tmp = tempfile.mkdtemp(prefix="rk-perf-")
    env = dict(os.environ, PGTEMP_STATE=os.path.join(tmp, ".pgtemp"))
    pgtemp = os.path.join(tp.KERNEL, "scripts", "pgtemp.sh")
    k, started, result, ok = None, False, {}, False
    try:
        bin_path = os.path.join(tmp, "rangka")
        b = subprocess.run(["go", "build", "-o", bin_path, "./cmd/rangka"], cwd=tp.KERNEL, capture_output=True, text=True, timeout=600)
        if b.returncode:
            raise RuntimeError("kernel does not build:\n" + b.stderr[-1500:])
        cluster = args.cluster
        if not cluster:
            started = True
            pg = subprocess.run([pgtemp, "start"], capture_output=True, text=True, env=env, timeout=600)
            if pg.returncode:
                raise RuntimeError("postgres did not start: " + pg.stderr[-800:])
            cluster = pg.stdout.strip().splitlines()[-1]
        with sync_playwright() as pw:
            br = pw.chromium.launch()
            k = tp.Kernel(bin_path, cluster, tmp, "web-pages", "perf_" + uuid.uuid4().hex[:6])
            setup(k, br)
            url = k.base + PAGE
            urllib.request.urlopen(url, timeout=10).read()  # warm the kernel's caches once, as a live page would be
            lh = None if args.no_lighthouse else find_lighthouse()
            if lh:
                runs = [run_lighthouse(lh, pw.chromium.executable_path, url, tmp) for _ in range(args.runs)]
                med = sorted(runs, key=lambda r: r["score"])[len(runs) // 2]
                result = {"tool": "lighthouse", "url": PAGE, "runs": runs, "median": med}
                ok = med["score"] >= args.min
                print(f"Lighthouse {med['lighthouse']} ({med['form_factor']}, {med['throttling']}): performance {med['score']} "
                      f"(runs {[r['score'] for r in runs]}); FCP {med['fcp_ms']:.0f} ms, LCP {med['lcp_ms']:.0f} ms, TBT {med['tbt_ms']:.0f} ms, "
                      f"CLS {med['cls']}, {med['bytes'] / 1024:.0f} KB")
            else:
                runs = [run_cdp(br, url) for _ in range(args.runs)]
                med = sorted(runs, key=lambda r: r["lcp_ms"])[len(runs) // 2]
                result = {"tool": "playwright-cdp", "url": PAGE, "runs": runs, "median": med}
                ok = med["pass"]
                print(f"Playwright/CDP (412x823, 150 ms RTT, 1.6 Mbps, CPU 4x): FCP {med['fcp_ms']:.0f} ms, LCP {med['lcp_ms']:.0f} ms, "
                      f"TBT {med['tbt_ms']:.0f} ms, CLS {med['cls']}, {med['bytes'] / 1024:.0f} KB in {med['requests']} requests (median of {len(runs)}; "
                      f"LCP of each run {[round(r['lcp_ms']) for r in runs]})")
            br.close()
    except Exception as e:
        print("FAIL perf:", e)
        ok = False
    finally:
        if k:
            k.stop()
        if started:
            subprocess.run([pgtemp, "stop"], env=env, capture_output=True)
        if args.keep:
            print("kept", tmp)
        else:
            shutil.rmtree(tmp, ignore_errors=True)
    if args.out and result:
        with open(args.out, "w") as f:
            json.dump(result, f, indent=2)
    print("OK" if ok else "FAILED", "web page performance")
    sys.exit(0 if ok else 1)


if __name__ == "__main__":
    main()
