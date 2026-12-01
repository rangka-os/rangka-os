#!/usr/bin/env python3
"""0108 spike, task 3: run the Go harness's qjs.wasm in a Chromium Web Worker and measure it.

    python3 web/spike/test_scripts_spike.py [--cold-runs 7] [--warm-runs 60] [--results FILE]

Serves web/spike/ plus qjs.wasm (gzip -9, as a CDN would) and the shared corpus from a throwaway local server
started here and stopped at the end. For CPU throttling 1x and 4x (CDP Emulation.setCPUThrottlingRate; Chromium refuses it on worker targets, so 4x runs
the same code on the throttled page thread, and a calibration loop shows what it did) it measures:
  - first run: new browser context, new Worker, fetch + compile + first validate;
  - typical validate: 10 field reads + 1 rk.get, fresh instance each run, p50/p95 over --warm-runs.
At 1x it also runs the 20-case corpus, writes kernel/internal/scriptspike/testdata/out_browser.json and compares it
with out_go.json (written by `go test ./internal/scriptspike -run TestParityCorpus`).
Prints SKIP and exits 0 when Playwright is missing.
"""
import argparse, functools, gzip, http.server, json, os, statistics, sys, threading, time

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.abspath(os.path.join(HERE, "..", ".."))
PKG = os.path.join(ROOT, "kernel", "internal", "scriptspike")
WASM = os.path.join(PKG, "qjs.wasm")
CORPUS = os.path.join(PKG, "testdata", "validate_corpus.json")


class Handler(http.server.BaseHTTPRequestHandler):
    files = {}  # path -> (bytes, content type, content encoding or None)

    def do_GET(self):
        path = self.path.split("?")[0]
        if path == "/":
            path = "/scripts.html"
        ent = self.files.get(path)
        if ent is None:
            self.send_error(404)
            return
        body, ctype, enc = ent
        self.send_response(200)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        if enc:
            self.send_header("Content-Encoding", enc)
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *a):
        pass


def start_server():
    rd = lambda p: open(p, "rb").read()
    Handler.files = {
        "/scripts.html": (rd(os.path.join(HERE, "scripts.html")), "text/html; charset=utf-8", None),
        "/worker.js": (rd(os.path.join(HERE, "worker.js")), "text/javascript", None),
        "/validate_corpus.json": (rd(CORPUS), "application/json", None),
        "/qjs.wasm": (gzip.compress(rd(WASM), 9), "application/wasm", "gzip"),
    }
    srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv


def pct(xs, p):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(round(p / 100 * (len(xs) - 1))))]


def new_page(br, base, rate):
    ctx = br.new_context()
    page = ctx.new_page()
    errs = []
    page.on("console", lambda m: errs.append(m.text) if m.type == "error" else None)
    page.on("pageerror", lambda e: errs.append(str(e)))
    cdp = ctx.new_cdp_session(page)
    cdp.send("Emulation.setCPUThrottlingRate", {"rate": rate})
    page.goto(base + "/scripts.html")
    return ctx, page, errs


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--cold-runs", type=int, default=7)
    ap.add_argument("--warm-runs", type=int, default=60)
    ap.add_argument("--results", default=os.path.join(PKG, "testdata", "browser_results.json"))
    args = ap.parse_args()
    try:
        from playwright.sync_api import sync_playwright
    except ImportError:
        print("SKIP: playwright not installed")
        return 0

    corpus = json.load(open(CORPUS))
    srv = start_server()
    base = "http://127.0.0.1:%d" % srv.server_address[1]
    results = {"size": {}, "rates": {}}
    raw = open(WASM, "rb").read()
    results["size"] = {"raw": len(raw), "gzip9": len(gzip.compress(raw, 9))}
    failed = []
    try:
        with sync_playwright() as pw:
            br = pw.chromium.launch()
            results["chromium"] = br.version
            # CDP throttling refuses worker targets ("only supported for pages"), so the Worker is measured at 1x and
            # the same code runs on the throttled page thread for 4x. ("worker", 4) is kept as evidence: its calibration
            # loop shows the Worker was not slowed.
            for mode, rate in (("worker", 1), ("main", 1), ("main", 4), ("worker", 4)):
                r = {"cold": [], "warm_total": [], "warm_inst": [], "warm_run": []}
                # First run: every sample is a fresh context, so no HTTP, code or compile cache is shared.
                for _ in range(args.cold_runs):
                    ctx, page, errs = new_page(br, base, rate)
                    t0 = time.perf_counter()
                    boot = page.evaluate("(m) => spike.boot('qjs.wasm', m)", mode)
                    first = page.evaluate("spike.runCase('typical-ten-reads')")
                    wall = (time.perf_counter() - t0) * 1000
                    assert first["ok"], first
                    r["cold"].append({
                        "wall_ms": wall, "fetch_ms": boot["fetchMs"], "compile_ms": boot["compileMs"],
                        "first_total_ms": first["totalMs"], "first_inst_ms": first["timings"]["instantiateMs"],
                        "first_run_ms": first["timings"]["runMs"], "bytes": boot["bytes"], "errs": errs,
                    })
                    ctx.close()
                # Warm: one worker, a fresh wasm instance per run.
                ctx, page, errs = new_page(br, base, rate)
                page.evaluate("(m) => spike.boot('qjs.wasm', m)", mode)
                for i in range(args.warm_runs + 5):
                    x = page.evaluate("spike.runCase('typical-ten-reads')")
                    if i >= 5:  # drop 5 warm-up runs (JIT tier-up)
                        r["warm_total"].append(x["totalMs"])
                        r["warm_inst"].append(x["timings"]["instantiateMs"])
                        r["warm_run"].append(x["timings"]["runMs"])
                r["calibration_ms"] = page.evaluate("spike.calibrate(20000000)")["ms"]
                r["page_errors"] = errs
                if mode == "worker" and rate == 1:
                    outs = []
                    for c in corpus["cases"]:
                        x = page.evaluate("(id) => spike.runCase(id)", c["id"])
                        outs.append({"id": c["id"], "ok": x["ok"], "result": x["result"], "logs": x["logs"], "error": x["error"]})
                    out_path = os.path.join(PKG, "testdata", "out_browser.json")
                    with open(out_path, "w") as f:
                        json.dump(outs, f, indent=1, ensure_ascii=False)
                        f.write("\n")
                    # A script that never returns: the page stays live and terminate() ends the Worker.
                    results["runaway_loop"] = page.evaluate("""async () => {
                        let ticks = 0; const iv = setInterval(() => ticks++, 10);
                        spike.runCase('spec-vip-passes', {src: 'function validate(){ for(;;){} }'});  // never resolves
                        await new Promise(r => setTimeout(r, 300));
                        const t0 = performance.now(); spike.terminate(); const term = performance.now() - t0;
                        clearInterval(iv);
                        return {page_ticks_in_300ms: ticks, terminate_ms: term};
                    }""")
                ctx.close()

                med = statistics.median
                results["rates"]["%s@%dx" % (mode, rate)] = {
                    "cold_wall_ms": {"median": med(c["wall_ms"] for c in r["cold"]), "min": min(c["wall_ms"] for c in r["cold"]), "max": max(c["wall_ms"] for c in r["cold"])},
                    "cold_fetch_ms_median": med(c["fetch_ms"] for c in r["cold"]),
                    "cold_compile_ms_median": med(c["compile_ms"] for c in r["cold"]),
                    "cold_first_validate_ms_median": med(c["first_total_ms"] for c in r["cold"]),
                    "warm_validate_total_ms": {"p50": pct(r["warm_total"], 50), "p95": pct(r["warm_total"], 95)},
                    "warm_instantiate_ms_p50": pct(r["warm_inst"], 50),
                    "warm_script_ms_p50": pct(r["warm_run"], 50),
                    "calibration_ms": r["calibration_ms"],
                    "page_errors": r["page_errors"] + [e for c in r["cold"] for e in c["errs"]],
                    "cold_samples": r["cold"],
                }
            br.close()
    finally:
        srv.shutdown()

    # Parity and probe.
    go = json.load(open(os.path.join(PKG, "testdata", "out_go.json")))
    br_out = json.load(open(os.path.join(PKG, "testdata", "out_browser.json")))
    want = json.load(open(os.path.join(PKG, "testdata", "validate_want.json")))
    diffs = []
    for g, b in zip(go, br_out):
        if g != b:
            diffs.append({"id": g["id"], "go": g, "browser": b})
    results["parity"] = {"cases": len(go), "identical": len(go) - len(diffs), "diffs": diffs}
    probe = next(o for o in br_out if o["id"] == "ambient-probe")
    pr = json.loads(probe["result"])
    reach = {k: v for k, v in pr.items() if k in ("fetch", "self", "postMessage", "importScripts", "indexedDB") and v != "undefined"}
    results["probe"] = {"required_undefined": ["fetch", "self", "postMessage", "importScripts", "indexedDB"], "reachable": reach,
                        "all_values": {k: v for k, v in pr.items() if v != "undefined"}}
    json.dump(results, open(args.results, "w"), indent=1)
    print(json.dumps({k: v for k, v in results.items() if k != "rates"}, indent=1))
    for rate, r in results["rates"].items():
        print(rate, json.dumps({k: v for k, v in r.items() if k != "cold_samples"}, indent=1))
    if diffs:
        failed.append("parity: %d case(s) differ" % len(diffs))
    if reach:
        failed.append("probe: reachable %s" % reach)
    if failed:
        print("FAIL:", "; ".join(failed))
        return 1
    print("OK")
    return 0


if __name__ == "__main__":
    sys.exit(main())
