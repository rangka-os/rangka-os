#!/usr/bin/env python3
"""0108 custom build: run the Go harness's rkqjs.wasm (rangka's quickjs-ng build) in a Chromium Web Worker and measure it.

    python3 web/spike/test_scripts_spike.py [--cold-runs 7] [--warm-runs 60] [--results FILE]

Serves web/spike/ plus rkqjs.wasm (gzip -9, as a CDN would) and the shared corpus from a throwaway local server
started here and stopped at the end. For CPU throttling 1x and 4x (CDP Emulation.setCPUThrottlingRate; Chromium refuses it on worker targets, so 4x runs
the same code on the throttled page thread, and a calibration loop shows what it did) it measures:
  - first run: new browser context, new Worker, fetch + compile + first validate;
  - typical validate: 10 field reads + 1 rk.get, fresh instance each run, p50/p95 over --warm-runs.
At 1x it also runs the 20-case corpus, writes kernel/internal/scriptspike/testdata/out_browser.json and compares it
with out_go.json (written by `go test ./internal/scriptspike -run TestParityCorpus`).
Prints SKIP and exits 0 when Playwright is missing.
"""
import argparse, functools, gzip, http.server, json, os, statistics, subprocess, sys, threading, time

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.abspath(os.path.join(HERE, "..", ".."))
PKG = os.path.join(ROOT, "kernel", "internal", "scriptspike")
WASM = os.path.join(PKG, "rkqjs.wasm")
CORPUS = os.path.join(PKG, "testdata", "validate_corpus.json")
TZ = "Asia/Jakarta"  # pinned on both sides; neither engine should see it (the wasm gets no environment)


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
        "/rkqjs.wasm": (gzip.compress(rd(WASM), 9), "application/wasm", "gzip"),
    }
    srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv


def pct(xs, p):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(round(p / 100 * (len(xs) - 1))))]


def new_page(br, base, rate):
    ctx = br.new_context(timezone_id=TZ)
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

    # Run the Go side first so out_go.json is never stale.
    go_out = os.path.join(PKG, "testdata", "out_go.json")
    if os.path.exists(go_out):
        os.remove(go_out)
    g = subprocess.run(["go", "test", "./internal/scriptspike", "-run", "TestParityCorpus|TestRealmAllowList|TestWorkerPrelude", "-count=1"],
                       cwd=os.path.join(ROOT, "kernel"), env=dict(os.environ, TZ=TZ), capture_output=True, text=True)
    print("go side:", (g.stdout + g.stderr).strip().splitlines()[-1])
    if g.returncode != 0 or not os.path.exists(go_out):
        print(g.stdout, g.stderr)
        print("FAIL: Go parity run")
        return 1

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
                    boot = page.evaluate("(m) => spike.boot('rkqjs.wasm', m)", mode)
                    first = page.evaluate("spike.runCase('typical-ten-reads')")
                    wall = (time.perf_counter() - t0) * 1000
                    assert first["ok"], first
                    r["cold"].append({
                        "wall_ms": wall, "fetch_ms": boot["fetchMs"], "compile_ms": boot["compileMs"],
                        "first_total_ms": first["totalMs"], "first_inst_ms": first["timings"]["instantiateMs"],
                        "first_run_ms": first["timings"]["runMs"], "bytes": boot["bytes"], "errs": errs,
                        # fetch + compile + first validate, as the engine times them, without the harness round trips
                        # (Worker start, postMessage, page.evaluate).
                        "first_run_engine_ms": boot["fetchMs"] + boot["compileMs"] + first["totalMs"],
                    })
                    ctx.close()
                # Warm: one worker, a fresh wasm instance per run.
                ctx, page, errs = new_page(br, base, rate)
                page.evaluate("(m) => spike.boot('rkqjs.wasm', m)", mode)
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
                    results["worker_realm_typeofs"] = page.evaluate("spike.probeWorker()")["typeofs"]
                    # Limit cuts inside the Worker, through the interrupt handler and JS_SetMemoryLimit (no terminate()).
                    cuts = {}
                    for name, src, cpu in (
                        ("busy_loop_100ms", "function validate(){ for(;;){} }", 100),
                        ("busy_loop_50ms", "function validate(){ for(;;){} }", 50),
                        ("catch_all_loop_100ms", "function validate(){ for(;;){ try { for(;;){} } catch(e){} } }", 100),
                        ("naive_indexOf_100ms", "function validate(){ const h='a'.repeat(2e6), n='a'.repeat(1e5)+'b'; return h.indexOf(n); }", 100),
                        ("alloc_loop", "function validate(){ let a=[]; for(;;) a.push('x'.repeat(1e5)); }", 5000),
                        ("deep_recursion", "function validate(){ function f(n){ return f(n+1)+1; } try { f(0); } catch(e) { return e.name + ': ' + e.message; } }", 1000),
                    ):
                        runs = []
                        for _ in range(5):
                            x = page.evaluate("(a) => spike.runCase('spec-vip-passes', {src: a[0], cpuMs: a[1]})", [src, cpu])
                            runs.append({"ok": x["ok"], "result": x["result"], "error": x["error"], "total_ms": x["totalMs"],
                                         "run_ms": (x.get("timings") or {}).get("runMs"), "mem_bytes": (x.get("timings") or {}).get("memBytes")})
                        cuts[name] = runs
                    results["cuts"] = cuts
                    # The page watchdog (A5) stays as the backstop: a Worker can still be terminated while busy.
                    results["watchdog"] = page.evaluate("""async () => {
                        let ticks = 0; const iv = setInterval(() => ticks++, 10);
                        spike.runCase('spec-vip-passes', {src: 'function validate(){ for(;;){} }', cpuMs: 1e9});  // never returns
                        await new Promise(r => setTimeout(r, 300));
                        const t0 = performance.now(); spike.terminate(); const term = performance.now() - t0;
                        clearInterval(iv);
                        return {page_ticks_in_300ms: ticks, terminate_ms: term};
                    }""")
                ctx.close()

                med = statistics.median
                results["rates"]["%s@%dx" % (mode, rate)] = {
                    "cold_wall_ms": {"median": med(c["wall_ms"] for c in r["cold"]), "min": min(c["wall_ms"] for c in r["cold"]), "max": max(c["wall_ms"] for c in r["cold"])},
                    "first_run_engine_ms": {"median": med(c["first_run_engine_ms"] for c in r["cold"]), "min": min(c["first_run_engine_ms"] for c in r["cold"]), "max": max(c["first_run_engine_ms"] for c in r["cold"])},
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
    go = json.load(open(go_out))
    br_out = json.load(open(os.path.join(PKG, "testdata", "out_browser.json")))
    ids = [c["id"] for c in corpus["cases"]]
    assert len(go) == len(br_out) == len(corpus["cases"]), (len(go), len(br_out), len(corpus["cases"]))
    assert [o["id"] for o in go] == ids and [o["id"] for o in br_out] == ids, "case ids differ in order"
    diffs = [{"id": g["id"], "go": g, "browser": b} for g, b in zip(go, br_out) if g != b]
    results["parity"] = {"cases": len(go), "identical": len(go) - len(diffs), "diffs": diffs}
    by_id = {o["id"]: o for o in br_out}
    pr = json.loads(by_id["ambient-probe"]["result"])
    must_not = ["fetch", "self", "postMessage", "importScripts", "indexedDB"]
    reach = {k: v for k, v in pr.items() if k in must_not and v != "undefined"}
    allow = set(json.load(open(os.path.join(PKG, "testdata", "realm_allowlist.json")))["names"])
    names = json.loads(by_id["realm-names"]["result"])
    unlisted = [n for n in names if n not in allow]
    ctl = results["worker_realm_typeofs"]
    control_ok = ctl.get("fetch") == "function" and ctl.get("postMessage") == "function" and ctl.get("importScripts") == "function"
    results["probe"] = {"required_undefined": must_not, "reachable": reach, "realm_global_count": len(names),
                        "unlisted_globals": unlisted, "worker_realm_typeofs": ctl, "positive_control_ok": control_ok,
                        "present_but_harmless": {k: v for k, v in pr.items() if v != "undefined"}}
    json.dump(results, open(args.results, "w"), indent=1)
    print(json.dumps({k: v for k, v in results.items() if k != "rates"}, indent=1))
    for rate, r in results["rates"].items():
        print(rate, json.dumps({k: v for k, v in r.items() if k != "cold_samples"}, indent=1))
    if diffs:
        failed.append("parity: %d case(s) differ" % len(diffs))
    if unlisted:
        failed.append("probe: unlisted globals %s" % unlisted)
    if not control_ok:
        failed.append("probe: positive control failed, Worker realm typeofs %s" % ctl)
    if reach:
        failed.append("probe: reachable %s" % reach)
    for name, runs in results.get("cuts", {}).items():
        for x in runs:
            err = x["error"] or {}
            if name.startswith(("busy", "catch", "naive")) and err.get("message") != "cpu":
                failed.append("cut %s: %s" % (name, x))
            if name == "alloc_loop" and err.get("message") != "memory":
                failed.append("cut %s: %s" % (name, x))
            if name == "deep_recursion" and not (x["ok"] and "RangeError" in (x["result"] or "")):
                failed.append("cut %s: %s" % (name, x))
    if failed:
        print("FAIL:", "; ".join(failed))
        return 1
    print("OK")
    return 0


if __name__ == "__main__":
    sys.exit(main())
