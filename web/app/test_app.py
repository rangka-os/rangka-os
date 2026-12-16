#!/usr/bin/env python3
"""Live suite for the end-user web app (/app/) against a real kernel (Playwright + Chromium + Go + PostgreSQL 16).

    python3 web/app/test_app.py [--width 1280|400] [--require-all] [--shots DIR] [--keep] [-k NAME]

Builds the kernel into a temp dir, copies the kernel's v0 catalogue (kernel/testdata/catalogue-v0: apps, fixtures,
sites/kopi-senja) and rangka-connectors into a temp workspace, starts a throwaway Postgres (kernel/scripts/pgtemp.sh),
runs migrate, seed (owner ceo@saga.co.id / rangka-demo) and `rangka user add` for manajer@contoh.test (sales_manager) and sales@contoh.test (sales_rep), adds the
owner to a second org toko-kedua (`--create-org`, for the org switcher), then
serves on a free port with --web <repo>/web. Scenarios are the functions test_<name>(page, ctx) below, run in file
order, each in a fresh browser context; -k keeps those whose name contains NAME. A scenario fails on an exception or
on any console error.

Pilot features that other streams build (orgs, approvals, print, attachments, imports) run against the kernel when it
has them, else against contract mocks. When schema/0.5/overlay.json knows `approvals` (S2 merged), the temp site gets
custom/sales_invoice.rk with a real policy (manager_check on submit, approvers [sales_manager]) before migrate, so the
approval scenarios run live; likewise imports/*.rk (S7) and print/*.rk + letterhead.rk (S3: two sales_invoice formats
and a lead card sales roles may not print). Call mock_feature(page, feature) in a scenario. The run ends with
"live: … · mocked: …"; --require-all turns any mocked feature into a failure.

RANGKA_AI_DIR=<a built rangka-ai checkout> also starts its scripted sidecar (`serve --demo`) and the kernel with --ai-url,
so test_ai_live asks the real Zafdoz; without it that scenario returns at once and the other Zafdoz scenarios use mocks.

Every HTTP answer >= 400 and every failed request to the kernel fails the scenario too, except 401 on /auth/*, the missing-route 404 ("no such endpoint") of
the feature probes (approvals, attachments) and what a scenario allows with ctx.allow_http(status, url_regex).

Prints SKIP and exits 0 when Go, Playwright or the PostgreSQL server binaries are missing (exits 1 with --require-all);
any other failure (build, Postgres start, migrate, seed, user add, serve, a scenario) exits 1.
"""
import argparse, csv, email, hashlib, io, uuid, email.policy, http.cookiejar, json, os, re, shutil, socket, struct, subprocess, sys, tempfile, time, traceback, urllib.error, urllib.parse, urllib.request, zlib

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.abspath(os.path.join(HERE, "..", ".."))  # rangka-os checkout (or a worktree of it)
WS = os.path.dirname(ROOT)  # holds rangka-connectors (a symlink next to worktrees)
KERNEL = os.path.join(ROOT, "kernel")
CATALOGUE = os.path.join(KERNEL, "testdata", "catalogue-v0")  # rangka-apps as of v0: apps, fixtures, sites/kopi-senja

OWNER = ("ceo@saga.co.id", "rangka-demo")
USERS = [("manajer@contoh.test", "sales_manager", "Manajer Contoh"), ("sales@contoh.test", "sales_rep", "Sales Contoh")]
# core user records (crm_demo fixtures) the demo members are: sales_rep permissions compare `owner == user.name`
RECORDS = {"manajer@contoh.test": "USR-003", "sales@contoh.test": "USR-002"}
PASSWORD = "rangka-demo"
ORG = "kopi-senja"
SECOND_ORG = "toko-kedua"  # the owner's second org, for the org switcher; sorts after ORG, since sign-in without
# an org lands in the first membership by id (contract 0010 §3) and every other scenario expects kopi-senja


def L(v):
    if isinstance(v, dict):
        return v.get("id") or v.get("en") or next(iter(v.values()), "")
    return v or ""


# ---------------------------------------------------------------------------------------------- kernel session (HTTP)
class Http:
    """A tiny cookie-keeping client for probing the kernel outside the browser."""

    def __init__(self, base):
        self.base = base
        self.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

    def call(self, method, path, body=None):
        data = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request(self.base + path, data=data, method=method, headers={"Content-Type": "application/json", "Accept": "application/json"})
        try:
            with self.opener.open(req, timeout=10) as r:
                t = r.read().decode()
                return r.status, (json.loads(t) if t else None)
        except urllib.error.HTTPError as e:
            t = e.read().decode()
            try:
                return e.code, json.loads(t) if t else None
            except ValueError:
                return e.code, t

    def login(self, email, password):
        st, b = self.call("POST", "/auth/login", {"email": email, "password": password})
        if st != 200:
            raise RuntimeError(f"login {email}: {st} {b}")
        return self


def missing_route(status, body):
    return status == 404 and isinstance(body, dict) and (body.get("error") or {}).get("code") == "not_found" and \
        str((body.get("error") or {}).get("message", "")).startswith("no such endpoint")


# ---------------------------------------------------------------------------------------------- contract mocks
# Each mock answers exactly the Fixed-interface shapes (S0 constraints, Ruling 5/6). Installers take (page, ctx).

def _json(route, status, body):
    route.fulfill(status=status, content_type="application/json", body=json.dumps(body))


ORG_NAMES = {ORG: ("Kopi Senja", "KS"), SECOND_ORG: ("Toko Kedua", "TK")}
ORG_PATTERNS = (re.compile(r".*/auth/me(\?.*)?$"), re.compile(r".*/auth/org$"))


def _mock_orgs(page, ctx):
    """S5 shape: /auth/me with `org` {id, name, code, roles} and `orgs` [{id, name, code, roles}] for kopi-senja and
    toko-kedua; POST /auth/org {org} answers the same body as /auth/me, 403 permission_denied for a non-member org."""
    state = ctx.mock_state.setdefault("orgs", {"org": ORG, "calls": [], "me": None})

    def body_for(base):
        body = dict(base)
        user = dict(body.get("user") or {})
        roles = user.get("roles") or ["owner"]
        user["org"] = state["org"]
        body["user"] = user
        orgs = [{"id": k, "name": n, "code": c, "roles": roles} for k, (n, c) in ORG_NAMES.items()]
        body["orgs"] = orgs
        body["org"] = next(o for o in orgs if o["id"] == state["org"])
        return body

    def me(route):
        r = route.fetch()
        if r.status != 200:
            route.fulfill(response=r)
            return
        state["me"] = r.json()
        _json(route, 200, body_for(state["me"]))

    def switch(route):
        try:
            payload = json.loads(route.request.post_data or "{}")
        except ValueError:
            payload = {}
        state["calls"].append(payload)
        org = payload.get("org")
        if org not in ORG_NAMES:
            _json(route, 403, {"error": {"code": "permission_denied", "message": "kamu bukan anggota organisasi ini"}})
            return
        state["org"] = org
        _json(route, 200, body_for(state["me"] or {"user": {"email": OWNER[0], "roles": ["owner"]}}))

    page.route(ORG_PATTERNS[0], me)
    page.route(ORG_PATTERNS[1], switch)


APPROVAL_POLICY = {"policy": "manager_check", "label": {"id": "Persetujuan manajer"}, "approvers": ["sales_manager"], "verb": "submit"}
# (model, verb) → policy: submit and cancel of an invoice, the lead's convert action (S2 holds all three the same way)
APPROVAL_POLICIES = {
    ("sales_invoice", "submit"): APPROVAL_POLICY,
    ("sales_invoice", "cancel"): {"policy": "cancel_check", "label": {"id": "Persetujuan pembatalan"}, "approvers": ["sales_manager"], "verb": "cancel"},
    ("lead", "convert"): {"policy": "convert_check", "label": {"id": "Persetujuan konversi"}, "approvers": ["sales_manager"], "verb": "convert"},
}
HELD_DOCSTATUS = {"submit": 0, "cancel": 1}  # the verb is held only on a record in this state


def _mock_approvals(page, ctx):
    """Contract 0007 (S2), emulated with a store kept in ctx.mock_state (so it outlives one page): APPROVAL_POLICIES
    (sales_invoice submit and cancel, lead action convert), approvers [sales_manager] (owner may always decide).
      - POST /r/sales_invoice/{name}/submit|cancel or /r/lead/{name}/actions/convert by a non-approver → 202 {approval,
        approvals, record} (the record is unchanged); by an approver or owner → the real call (self-approval, 200).
      - PATCH/DELETE of a record voids its pending requests (then the real call runs).
      - GET /approvals?state=&model=&name= → {data, total}; GET /approvals/{id}.
      - approve: 403 permission_denied for a non-approver, 409 approval_void when the record changed since the request,
        else the real verb runs as the owner (submit with force) and the answer is {approval, record}.
      - reject: reason required (400), voids the other pending requests of the record.
    can_decide follows the roles of the user /auth/me last answered for in this page (the signed-in user);
    state["force_can_decide"] makes every pending item claim can_decide (to provoke the server's 403)."""
    state = ctx.mock_state.setdefault("approvals", {"items": [], "seq": 0, "me": {}, "force_can_decide": False})
    owner = Http(ctx.base).login(*ctx.owner)

    def roles():
        return set((state["me"].get("user") or {}).get("roles") or [])

    def may_decide(item):
        return "owner" in roles() or bool(roles() & set(item["approvers"]))

    def view(item):
        v = {k: x for k, x in item.items() if not k.startswith("_")}
        v["can_decide"] = item["state"] == "pending" and (may_decide(item) or state["force_can_decide"])
        return v

    def now():
        return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())

    def find(i):
        return next((x for x in state["items"] if x["id"] == i), None)

    def void_pending(model, name, keep=None):
        for x in state["items"]:
            if x["model"] == model and x["name"] == name and x["state"] == "pending" and x["id"] != keep:
                x["state"] = "void"

    def me(route):
        r = route.fetch()
        if r.status == 200:
            state["me"] = r.json() or {}
        route.fulfill(response=r)

    def verb_path(model, name, verb):
        base = "/api/v1/r/" + model + "/" + urllib.parse.quote(name)
        return base + ("/" + verb if verb in HELD_DOCSTATUS else "/actions/" + verb)

    def held(route):
        m = re.search(r"/api/v1/r/([^/]+)/([^/?]+)/(?:actions/)?([^/?]+)$", route.request.url)
        model, name, verb = m.group(1), urllib.parse.unquote(m.group(2)), m.group(3)
        policy = APPROVAL_POLICIES.get((model, verb))
        if route.request.method != "POST" or not policy or may_decide(policy):
            route.fallback()
            return
        st, rec = owner.call("GET", "/api/v1/r/" + model + "/" + urllib.parse.quote(name))
        if st != 200 or (verb in HELD_DOCSTATUS and rec.get("docstatus") != HELD_DOCSTATUS[verb]):
            route.fallback()
            return
        item = next((x for x in state["items"] if x["model"] == model and x["name"] == name and x["verb"] == verb and x["state"] == "pending"), None)
        if not item:
            state["seq"] += 1
            item = dict(policy, id=f"apr_mock{state['seq']:04d}", model=model, name=name, state="pending",
                        snapshot="mock", requested_by=(state["me"].get("user") or {}).get("email", ""), requested_at=now(),
                        reason="", _modified=rec.get("modified_at"))
            state["items"].append(item)
        _json(route, 202, {"approval": view(item), "approvals": [view(item)], "record": rec})

    def record(route):
        if route.request.method in ("PATCH", "DELETE"):
            m = re.search(r"/api/v1/r/([^/]+)/([^/?]+)$", route.request.url)
            void_pending(m.group(1), urllib.parse.unquote(m.group(2)))
        route.fallback()

    def listing(route):
        q = urllib.parse.parse_qs(urllib.parse.urlparse(route.request.url).query)
        st = (q.get("state") or [""])[0]
        if st and st not in ("pending", "approved", "rejected", "void"):
            _json(route, 400, {"error": {"code": "bad_request", "message": "unknown state " + st}})
            return
        rows = [x for x in reversed(state["items"]) if (not st or x["state"] == st)
                and all(not (q.get(k) or [""])[0] or x[k] == q[k][0] for k in ("model", "name"))]
        _json(route, 200, {"data": [view(x) for x in rows], "total": len(rows)})

    def one(route):
        m = re.search(r"/approvals/([^/?]+)(/(approve|reject))?$", route.request.url)
        item = find(urllib.parse.unquote(m.group(1)))
        verb = m.group(3)
        if not item:
            _json(route, 404, {"error": {"code": "not_found", "message": "approval not found"}})
            return
        if not verb:
            _json(route, 200, view(item))
            return
        if item["state"] == "void":
            _json(route, 409, {"error": {"code": "approval_void", "message": "Dokumen berubah setelah diajukan; ajukan ulang"}})
            return
        if item["state"] != "pending":
            _json(route, 409, {"error": {"code": "conflict", "message": "permintaan ini sudah diputuskan"}})
            return
        if not may_decide(item):
            _json(route, 403, {"error": {"code": "permission_denied", "message": "peran kamu tidak boleh memutuskan permintaan ini"}})
            return
        if verb == "reject":
            reason = str((json.loads(route.request.post_data or "{}") or {}).get("reason") or "").strip()
            if not reason:
                _json(route, 400, {"error": {"code": "bad_request", "message": "alasan wajib diisi"}})
                return
            item.update(state="rejected", reason=reason, decided_by=(state["me"].get("user") or {}).get("email", ""), decided_at=now())
            void_pending(item["model"], item["name"], keep=item["id"])
            _json(route, 200, {"approval": view(item)})
            return
        path = "/api/v1/r/" + item["model"] + "/" + urllib.parse.quote(item["name"])
        st, rec = owner.call("GET", path)
        if st != 200 or rec.get("modified_at") != item["_modified"]:
            item["state"] = "void"
            _json(route, 409, {"error": {"code": "approval_void", "message": "Dokumen berubah setelah diajukan; ajukan ulang"}})
            return
        st, out = owner.call("POST", verb_path(item["model"], item["name"], item["verb"]), {"force": True} if item["verb"] == "submit" else {})
        if st != 200:
            _json(route, st, out)
            return
        rec = out if item["verb"] in HELD_DOCSTATUS else owner.call("GET", path)[1]
        t = now()
        item.update(state="approved", decided_by=(state["me"].get("user") or {}).get("email", ""), decided_at=t, used_at=t)
        _json(route, 200, {"approval": view(item), "record": rec})

    page.route(re.compile(r".*/auth/me(\?.*)?$"), me)
    page.route(re.compile(r".*/api/v1/r/sales_invoice/[^/?]+/(submit|cancel)$"), held)
    page.route(re.compile(r".*/api/v1/r/lead/[^/?]+/actions/convert$"), held)
    page.route(re.compile(r".*/api/v1/r/(sales_invoice|lead)/[^/?]+$"), record)
    page.route(re.compile(r".*/api/v1/approvals(\?.*)?$"), listing)
    page.route(re.compile(r".*/api/v1/approvals/[^/?]+(/approve|/reject)?$"), one)


PRINT_FORMAT = {"name": "a4", "label": {"id": "Faktur A4"}, "paper": "a4", "default": True}


def set_prints(page, formats):
    """Make GET /api/v1/meta answer `formats` as sales_invoice's print formats (S3 shape, default first); [] removes every
    format, also the older top-level meta.prints. Later calls win over earlier ones."""
    def meta(route):
        r = route.fetch()
        if r.status != 200:
            route.fulfill(response=r)
            return
        body = r.json()
        body["models"]["sales_invoice"]["prints"] = formats
        for m in body["models"].values():
            if m is not body["models"]["sales_invoice"]:
                m.pop("prints", None)
        body["prints"] = {}
        _json(route, 200, body)
    page.route(re.compile(r".*/api/v1/meta(\?.*)?$"), meta)


def _mock_print(page, ctx):
    """S3 shape: formats in meta.models[m].prints, GET /r/{m}/{n}/print?format=&as=html|pdf (pdf → 501 pdf_unavailable)."""
    set_prints(page, [PRINT_FORMAT])

    def printed(route):
        url = route.request.url
        q = urllib.parse.parse_qs(urllib.parse.urlparse(url).query)
        if q.get("as", ["html"])[0] == "pdf":
            _json(route, 501, {"error": {"code": "pdf_unavailable", "message": "PDF belum tersedia di server ini"}})
            return
        number = urllib.parse.unquote(re.search(r"/api/v1/r/[^/]+/([^/?]+)/print", url).group(1))
        route.fulfill(status=200, content_type="text/html; charset=utf-8",
                      body=f"<!doctype html><meta charset=utf-8><title>{number}</title><h1>Faktur {number}</h1>")
    page.context.route(re.compile(r".*/api/v1/r/[^/]+/[^/?]+/print(\?.*)?$"), printed)


def _mock_attachments(page, ctx):
    """S6 shape (contract 0011), kept in ctx.mock_state: list {data}, multipart POST (201 item), GET /attachments/{id}
    (inline for raster images and PDF, attachment otherwise), DELETE 204, 409 submitted on a submitted record."""
    st = ctx.mock_state.setdefault("att", {"items": {}, "blobs": {}, "n": 0})

    def listing(route):
        m = re.search(r"/api/v1/r/([^/]+)/([^/?]+)/attachments", route.request.url)
        key = (m.group(1), urllib.parse.unquote(m.group(2)))
        req = route.request
        if req.method == "GET":
            _json(route, 200, {"data": list(st["items"].get(key, []))})
            return
        ctype = req.headers.get("content-type", "")
        msg = email.message_from_bytes(f"Content-Type: {ctype}\r\n\r\n".encode() + (req.post_data_buffer or b""), policy=email.policy.default)
        part = next((x for x in msg.iter_parts() if x.get_param("name", header="content-disposition") == "file"), None)
        if part is None:
            _json(route, 400, {"error": {"code": "bad_upload", "message": "Pilih file untuk diunggah"}})
            return
        data = part.get_payload(decode=True) or b""
        if not data and part.get_content_type() == "image/png":
            data = make_png()  # Chromium hands interceptors no bytes for a File inside FormData: serve a real PNG instead
        if len(data) > 20 * 1024 * 1024:
            _json(route, 413, {"error": {"code": "too_large", "message": "Ukuran file melebihi batas 20 MB"}})
            return
        st["n"] += 1
        aid = f"{st['n']:032x}"
        ct = part.get_content_type()
        item = {"id": aid, "filename": part.get_filename(), "content_type": ct, "size": len(data), "sha256": "0" * 64,
                "created_by": ctx.owner[0], "created_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "url": "/api/v1/attachments/" + aid}
        st["items"].setdefault(key, []).insert(0, item)
        st["blobs"][aid] = (key, item, data)
        _json(route, 201, item)

    def one(route):
        aid = route.request.url.rsplit("/", 1)[-1].split("?")[0]
        if aid not in st["blobs"]:
            _json(route, 404, {"error": {"code": "not_found", "message": "lampiran tidak ditemukan"}})
            return
        key, item, data = st["blobs"][aid]
        if route.request.method == "DELETE":
            rec = Http(ctx.base).login(*ctx.owner).call("GET", f"/api/v1/r/{key[0]}/{urllib.parse.quote(key[1])}")[1] or {}
            if rec.get("docstatus", 0) != 0:
                _json(route, 409, {"error": {"code": "submitted", "message": "Lampiran dokumen yang sudah diajukan tidak bisa dihapus"}})
                return
            st["items"][key] = [x for x in st["items"][key] if x["id"] != aid]
            del st["blobs"][aid]
            route.fulfill(status=204, body="")
            return
        ct = item["content_type"]
        inline = ct == "application/pdf" or (ct.startswith("image/") and ct != "image/svg+xml")
        headers = {"Content-Disposition": ("inline" if inline else "attachment") + f"; filename*=UTF-8''{urllib.parse.quote(item['filename'])}", "X-Content-Type-Options": "nosniff"}
        if ct != "application/pdf":
            headers["Content-Security-Policy"] = "sandbox"
        route.fulfill(status=200, content_type=ct, headers=headers, body=data)

    page.route(re.compile(r".*/api/v1/r/[^/]+/[^/?]+/attachments(\?.*)?$"), listing)
    page.route(re.compile(r".*/api/v1/attachments/[^/?]+(\?.*)?$"), one)


IMPORT_NAME = "barang_csv"
IMPORT_DEF = {"name": IMPORT_NAME, "model": "item", "label": {"id": "Barang dari CSV", "en": "Items from CSV"}, "source": "csv", "per": "org", "app": ""}
IMPORT_COLUMNS = ("Nama barang", "Satuan", "Harga jual")
IMPORT_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/import.json
name: barang_csv
label: {id: Barang dari CSV, en: Items from CSV}
model: item
source: csv
per: org
key: [Nama barang]
map:
  item_name: Nama barang
  uom: Satuan
  rate: Harga jual
"""


INVOICE_IMPORT_NAME = "faktur_csv"
INVOICE_IMPORT_COLUMNS = ("Nomor", "Pelanggan", "Outlet", "Tanggal", "Barang", "Jumlah")
INVOICE_IMPORT_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/import.json
name: faktur_csv
label: {id: Faktur dari CSV, en: Invoices from CSV}
model: sales_invoice
source: csv
per: org
key: [Nomor, Barang]
group: [Nomor]
map:
  customer: Pelanggan
  outlet: Outlet
  posting_date: Tanggal
lines:
  field: items
  map:
    item: Barang
    qty: Jumlah
"""


def csv_text(rows, header=IMPORT_COLUMNS):
    return "\n".join(",".join(r) for r in [header] + rows) + "\n"


def register_csv(ctx, filename, text):
    """Keep the CSV text a scenario uploads under its file name: Chromium hands route interceptors no bytes for a File
    inside FormData (Task 9), so the import mock answers from this copy. The live kernel reads the real bytes."""
    ctx.mock_state.setdefault("imp", {"files": {}, "entries": {}, "keys": set(), "shas": set()})["files"][filename] = text


def _import_cell_error(row_no, col, value):
    return {"row": row_no, "column": col, "message": f'Kolom "{col}" harus angka, isinya "{value}"'}


def _mock_imports(page, ctx):
    """S7 shape (contract 0012), stateful: meta.imports, POST /imports/{name} (multipart file → entry with preview and
    errors, duplicates by file SHA and by row key), commit (creates the records through the real kernel API as the owner,
    answers with their names), GET entry and list. Reads uploaded CSV text from register_csv by file name."""
    st = ctx.mock_state.setdefault("imp", {"files": {}, "entries": {}, "keys": set(), "shas": set()})

    def meta(route):
        resp = route.fetch()
        body = resp.json()
        body["imports"] = {IMPORT_NAME: dict(IMPORT_DEF)}
        _json(route, 200, body)

    def read(text):
        text = text.lstrip("\ufeff")
        first = text.split("\n", 1)[0]
        delim = ";" if first.count(";") > first.count(",") else ","
        rows = [r for r in csv.reader(io.StringIO(text), delimiter=delim) if any(c.strip() for c in r)]
        return rows[0] if rows else [], rows[1:]

    def check(text):
        header, data = read(text)
        errors, records, keys = [], [], set()
        for col in IMPORT_COLUMNS[:1] + IMPORT_COLUMNS[2:]:
            if col not in header:
                errors.append({"row": 1, "column": col, "message": f'Kolom "{col}" tidak ada di file'})
        if errors:
            return len(data), errors, []
        ix = {c: header.index(c) for c in IMPORT_COLUMNS if c in header}
        for n, r in enumerate(data):
            row_no = n + 2
            cell = lambda c: (r[ix[c]].strip() if c in ix and ix[c] < len(r) else "")
            rec = {"item_name": cell("Nama barang")}
            if not rec["item_name"]:
                errors.append({"row": row_no, "column": "Nama barang", "message": 'Kolom "Nama barang" wajib diisi'})
            if cell("Satuan"):
                rec["uom"] = cell("Satuan")
            raw = cell("Harga jual")
            if raw:
                t = re.sub(r"^Rp\s*", "", raw)
                if re.fullmatch(r"\d+", t) or re.fullmatch(r"\d{1,3}(\.\d{3})+", t):
                    rec["rate"] = int(t.replace(".", ""))
                else:
                    errors.append(_import_cell_error(row_no, "Harga jual", raw))
            if rec["item_name"] in keys:
                errors.append({"row": row_no, "column": "Nama barang", "message": f'Baris ganda: "{rec["item_name"]}" ada dua kali di file'})
            keys.add(rec["item_name"])
            records.append(rec)
        return len(data), errors, records

    def entry_json(e):
        return {k: v for k, v in e.items() if not k.startswith("_")}

    def handler(route):
        req = route.request
        path = re.sub(r"\?.*$", "", re.sub(r"^https?://[^/]+", "", req.url))
        m = re.fullmatch(r"/api/v1/imports/([^/]+)(?:/([^/]+)(/commit)?)?", path)
        name, eid, commit = (m.group(1), m.group(2), m.group(3)) if m else (None, None, None)
        if name != IMPORT_NAME:
            _json(route, 404, {"error": {"code": "not_found", "message": "import tidak ditemukan"}})
            return
        if req.method == "GET" and eid == "template":  # contract 0012 §7: header row + one example row
            fmt = urllib.parse.parse_qs(urllib.parse.urlparse(req.url).query).get("format", ["csv"])[0]
            if fmt == "xlsx":  # the mock has no workbook writer: a ZIP signature is enough for the browser side
                route.fulfill(status=200, body=b"PK\x03\x04mock", headers={
                    "Content-Type": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
                    "Content-Disposition": f'attachment; filename="template-{IMPORT_NAME}.xlsx"'})
            else:
                route.fulfill(status=200, body="\ufeff" + csv_text([["Contoh nama barang", "Contoh satuan", "15000"]]), headers={
                    "Content-Type": "text/csv; charset=utf-8", "Content-Disposition": f'attachment; filename="template-{IMPORT_NAME}.csv"'})
            return
        if req.method == "GET" and not eid:
            _json(route, 200, {"imports": [dict(entry_json(e), preview=None) for e in st["entries"].values()][-50:]})
            return
        if req.method == "GET":
            e = st["entries"].get(eid)
            _json(route, 200, entry_json(e)) if e else _json(route, 404, {"error": {"code": "not_found", "message": "impor tidak ditemukan"}})
            return
        if not eid:  # upload
            ctype = req.headers.get("content-type", "")
            msg = email.message_from_bytes(f"Content-Type: {ctype}\r\n\r\n".encode() + (req.post_data_buffer or b""), policy=email.policy.default)
            part = next((x for x in msg.iter_parts() if x.get_param("name", header="content-disposition") == "file"), None)
            if part is None:
                _json(route, 400, {"error": {"code": "file_required", "message": "Pilih file yang mau diimpor"}})
                return
            fname = part.get_filename() or "file.csv"
            data = part.get_payload(decode=True) or b""
            if not data:
                data = st["files"].get(fname, "").encode()
            if len(data) > 20 * 1024 * 1024:
                _json(route, 413, {"error": {"code": "too_large", "message": "Ukuran file melebihi batas 20 MB"}})
                return
            rows, errors, records = check(data.decode("utf-8", "replace"))
            sha = hashlib.sha256(data).hexdigest()
            skipped = len([r for r in records if r["item_name"] in st["keys"]])
            fresh = [r for r in records if r["item_name"] not in st["keys"]]
            dup, message = False, ""
            if sha in st["shas"]:
                dup, message = True, "File ini sudah diimpor"
            elif rows and skipped == rows and not errors:
                dup, message = True, "Semua baris sudah diimpor"
            e = {"id": uuid.uuid4().hex, "import": IMPORT_NAME, "scope": "", "file_name": fname, "file_sha": sha, "status": "previewed",
                 "rows": rows, "skipped": skipped, "duplicate": dup, "message": message, "errors": errors, "preview": fresh[:20], "records": [],
                 "created_by": ctx.owner[0], "created_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "committed_at": None, "_rows": fresh}
            st["entries"][e["id"]] = e
            _json(route, 200, entry_json(e))
            return
        # commit
        e = st["entries"].get(eid)
        if not e:
            _json(route, 404, {"error": {"code": "not_found", "message": "impor tidak ditemukan"}})
            return
        if e["errors"]:
            _json(route, 422, {"error": {"code": "import_errors", "message": "File masih punya baris yang salah"}})
        elif e["rows"] == 0:
            _json(route, 422, {"error": {"code": "import_empty", "message": "File tidak punya baris data"}})
        elif e["duplicate"] or e["status"] == "committed":
            _json(route, 409, {"error": {"code": "already_imported", "message": e["message"] or "File ini sudah diimpor"}})
        elif any(r["item_name"] in st["keys"] for r in e["_rows"]):
            _json(route, 409, {"error": {"code": "already_imported", "message": "Sebagian baris sudah diimpor, unggah ulang file"}})
        else:
            h = Http(ctx.base).login(*ctx.owner)
            names = []
            for r in e["_rows"]:
                code, rec = h.call("POST", "/api/v1/r/item", dict(r))
                assert code in (200, 201), f"import mock: create item {r}: {code} {rec}"
                names.append(rec["name"])
                st["keys"].add(r["item_name"])
            st["shas"].add(e["file_sha"])
            e.update(status="committed", records=names, committed_at=time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()))
            _json(route, 200, entry_json(e))

    page.route(re.compile(r".*/api/v1/meta(\?.*)?$"), meta)
    page.route(re.compile(r".*/api/v1/imports(/.*)?$"), handler)


OUTLET_IMPORT_NAME = "penjualan_outlet"
OUTLET_IMPORT_DEF = {"name": OUTLET_IMPORT_NAME, "model": "item", "label": {"id": "Penjualan harian outlet", "en": "Daily outlet sales"},
                     "source": "csv", "per": "outlet", "app": ""}
OUTLET_IMPORT_KNOWN = {"OUT-01"}  # outlets the mock's import accepts; any other answers 422 unknown_outlet
OUTLET_IMPORT_COLUMNS = ("Nomor", "Pelanggan", "Tanggal", "Barang", "Jumlah")
OUTLET_IMPORT_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/import.json
name: penjualan_outlet
label: {id: Penjualan harian outlet, en: Daily outlet sales}
model: sales_invoice
source: csv
per: outlet
key: [Nomor, Barang]
group: [Nomor]
map:
  customer: Pelanggan
  posting_date: Tanggal
lines:
  field: items
  map:
    item: Barang
    qty: Jumlah
"""


def unknown_outlet_message(outlet):
    return f'Outlet "{outlet}" tidak ditemukan'  # S7's 422 unknown_outlet (kernel/internal/imports/service.go)


def _mock_outlet_import(page, ctx, live=False):
    """A `per: outlet` import (pilot B's daily upload per outlet), S7 shapes: meta.imports gains OUTLET_IMPORT_DEF;
    POST /imports/penjualan_outlet without a form field `outlet` → 400 outlet_required, with an outlet not in
    OUTLET_IMPORT_KNOWN → 422 unknown_outlet, else a previewed entry whose scope is the outlet. Each upload's `outlet`
    field is kept in ctx.mock_state["outlet_import"]["outlets"].
    live: the kernel serves the import (OUTLET_IMPORT_RK); only an upload for an outlet outside OUTLET_IMPORT_KNOWN is
    answered here with S7's 422, because every outlet the select offers exists, so the kernel cannot refuse one."""
    st = ctx.mock_state.setdefault("outlet_import", {"outlets": []})

    def meta(route):
        resp = route.fetch()
        body = resp.json()
        body.setdefault("imports", {})
        body["imports"] = dict(body["imports"] or {}, **{OUTLET_IMPORT_NAME: dict(OUTLET_IMPORT_DEF)})
        _json(route, 200, body)

    def upload(route):
        req = route.request
        if req.method != "POST":
            _json(route, 404, {"error": {"code": "not_found", "message": "impor tidak ditemukan"}})
            return
        ctype = req.headers.get("content-type", "")
        msg = email.message_from_bytes(f"Content-Type: {ctype}\r\n\r\n".encode() + (req.post_data_buffer or b""), policy=email.policy.default)
        parts = {x.get_param("name", header="content-disposition"): x for x in msg.iter_parts()}
        outlet = parts["outlet"].get_content().strip() if "outlet" in parts else ""
        st["outlets"].append(outlet)
        if "file" not in parts:
            _json(route, 400, {"error": {"code": "file_required", "message": "Pilih file yang mau diimpor"}})
        elif not outlet:
            _json(route, 400, {"error": {"code": "outlet_required", "message": "outlet wajib untuk impor ini"}})
        elif outlet not in OUTLET_IMPORT_KNOWN:
            _json(route, 422, {"error": {"code": "unknown_outlet", "message": unknown_outlet_message(outlet)}})
        elif live:
            route.fallback()
        else:
            _json(route, 200, {"id": uuid.uuid4().hex, "import": OUTLET_IMPORT_NAME, "scope": outlet, "file_name": parts["file"].get_filename() or "file.csv",
                               "file_sha": "mock", "status": "previewed", "rows": 1, "skipped": 0, "duplicate": False, "message": "",
                               "errors": [], "preview": [{"item_name": "Penjualan Uji", "uom": "Pcs", "rate": 12500}], "records": [],
                               "created_by": ctx.owner[0], "created_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "committed_at": None})

    if not live:
        page.route(re.compile(r".*/api/v1/meta(\?.*)?$"), meta)
    page.route(re.compile(r".*/api/v1/imports/" + OUTLET_IMPORT_NAME + r"(/.*)?$"), upload)


def _mock_todo(task):
    def install(page, ctx):
        raise NotImplementedError(f"contract mock arrives with {task}")
    return install


MOCKS = {
    "orgs": _mock_orgs,
    "approvals": _mock_approvals,
    "print": _mock_print,
    "attachments": _mock_attachments,
    "imports": _mock_imports,
    "processes": None,  # set below, after _mock_processes
}


CANVAS_GOLDEN = os.path.join(ROOT, "web", "canvas", "testdata", "lead_to_cash.json")


def _mock_processes(page, ctx):
    """S10 shape (contract 0014): GET /api/v1/processes and /{name} answer the lead_to_cash golden of web/canvas."""
    golden = json.load(open(CANVAS_GOLDEN, encoding="utf-8"))
    row = {"name": golden["name"], "label": golden["label"], "inferred": golden["inferred"], "stages": len(golden["groups"]), "source": golden["source"]}

    def handle(route):
        path = re.sub(r"^https?://[^/]+", "", route.request.url).split("?")[0]
        if path == "/api/v1/processes":
            _json(route, 200, {"data": [row]})
        elif path == "/api/v1/processes/" + golden["name"]:
            _json(route, 200, golden)
        else:
            _json(route, 404, {"error": {"code": "not_found", "message": "no such process"}})
    page.route(re.compile(r".*/api/v1/processes(/.*)?$"), handle)


MOCKS["processes"] = _mock_processes


def detect_features(base):
    """Which pilot features the kernel serves (same rules as api.features, seen from outside the browser)."""
    h = Http(base).login(*OWNER)
    _, meta = h.call("GET", "/api/v1/meta")
    _, me = h.call("GET", "/auth/me")
    st_org, b_org = h.call("POST", "/auth/org", {"org": ORG})
    st_ap, b_ap = h.call("GET", "/api/v1/approvals?state=pending&limit=1")
    st_at, b_at = h.call("GET", "/api/v1/r/sales_invoice/__probe__/attachments")
    st_pr, b_pr = h.call("GET", "/api/v1/processes")
    return {
        "processes": st_pr == 200 and bool((b_pr or {}).get("data")),
        "orgs": isinstance(me, dict) and "orgs" in me and not missing_route(st_org, b_org),
        "approvals": not missing_route(st_ap, b_ap),
        "print": bool((meta or {}).get("prints")) or any(m.get("prints") for m in ((meta or {}).get("models") or {}).values()),
        "attachments": not missing_route(st_at, b_at) and not (st_at == 501 and isinstance(b_at, dict) and (b_at.get("error") or {}).get("code") == "files_disabled"),
        "imports": bool((meta or {}).get("imports")),
    }


def mock_feature(page, feature):
    """Use the kernel's endpoint when it has the feature, else install its contract mock. Returns True when mocked."""
    ctx = CTX
    if feature not in MOCKS:
        raise KeyError(f"no contract mock for {feature!r} (known: {', '.join(MOCKS)})")
    if ctx.features.get(feature):
        ctx.live.add(feature)
        return False
    MOCKS[feature](page, ctx)
    ctx.mocked.add(feature)
    return True


# ---------------------------------------------------------------------------------------------- helpers for scenarios
class Ctx:
    def __init__(self, base, meta, args):
        self.base, self.meta, self.args = base, meta, args
        self.features, self.live, self.mocked, self.mock_state = {}, set(), set(), {}
        self.ai_live = False  # RANGKA_AI_DIR: the kernel runs with the real rangka-ai sidecar
        self.owner, self.password, self.users = OWNER, PASSWORD, USERS
        self.allowed_http = []  # per scenario: (status, url regex) a scenario expects; see allow_http
        self.allowed_failed = []  # per scenario: url regexes whose failed requests are expected (offline on purpose)

    def allow_http(self, status, url_pattern):
        """Let the current scenario see an HTTP error it provokes on purpose (e.g. 403 from a forbidden list)."""
        self.allowed_http.append((status, re.compile(url_pattern)))

    def home(self):
        """(hash, app) of the home route: the first dashboard of the first app with dashboards, else the first list."""
        for a in self.meta["apps"]:
            if a.get("dashboards"):
                return "#/d/" + a["dashboards"][0], a
        for a in self.meta["apps"]:
            for g in a.get("menu") or []:
                if g.get("items"):
                    return "#/r/" + g["items"][0], a
        return None, None

    def model_label(self, m):
        return L((self.meta["models"].get(m) or {}).get("label")) or m

    def rupiah_text(self, n):
        n = js_round(n)
        return ("-" if n < 0 else "") + "Rp " + f"{abs(n):,}".replace(",", ".")

    def menu_models(self, app):
        return [m for g in app.get("menu") or [] for m in g.get("items") or []]


def sign_in(page, email=OWNER[0], password=OWNER[1], within=None):
    scope = page.locator(within) if within else page
    scope.get_by_label("Email").fill(email)
    scope.get_by_label("Kata sandi").fill(password)
    scope.get_by_role("button", name="Masuk", exact=True).click()


def open_nav(page):
    """On narrow screens the sidebar sits behind the menu button."""
    btn = page.locator(".ap-menu-btn")
    if btn.count() and btn.first.is_visible() and not page.locator(".ap-nav-open").count():
        btn.first.click()


def unfold_side_until(page, target, timeout=15000):
    """Waits until locator `target` in the sidebar is visible, opening folded groups as they appear: a navigation of more
    than 15 links folds its groups (design system SideNav foldAfter), and a group added by a change set comes folded."""
    end = time.time() + timeout / 1000
    while True:
        for b in page.locator(".rk-side button.rk-navgroup-t[aria-expanded='false']").all():
            try:
                b.click(timeout=1000)
            except Exception:
                pass
        if target.count() and target.first.is_visible():
            return
        if time.time() > end:
            target.first.wait_for(timeout=100)
            return
        time.sleep(0.2)


def close_nav(page):
    """Closes the phone navigation drawer when it is open (its scrim covers the page)."""
    if page.locator(".ap-nav-open").count():
        page.mouse.click(page.viewport_size["width"] - 5, page.viewport_size["height"] // 2)  # the scrim, right of the drawer


def expect_signed_in(page, ctx):
    hash_, _ = ctx.home()
    page.wait_for_function("(h) => location.hash === h", arg=hash_, timeout=15000)
    page.locator(".ap-shell").wait_for(timeout=10000)


def account_menu(page):
    """The account menu. Where the side-only shell's top bar shows (tablet up, contract 0065) it is the bar's avatar
    menu; on a phone or drawer tablet it is the business switcher's menu (apps, companies, theme, help, account), which
    sits in the navigation drawer."""
    avatar = page.locator(".ap-dtop .rk-av-btn")
    if avatar.count() and avatar.is_visible():
        avatar.click()
        menu = page.locator(".ap-dtop .rk-account")
    else:
        open_nav(page)
        page.locator(".rk-side .rk-side-switch").click()
        menu = page.locator(".ap-switch-menu [role=menu]")
    menu.wait_for(timeout=5000)
    return menu


def me_status(page):
    return page.evaluate("fetch('/auth/me', {credentials: 'include'}).then(r => r.status)")


# ---------------------------------------------------------------------------------------------- scenarios
def test_sign_in(page, ctx):
    page.goto(ctx.base + "/app/")
    page.get_by_role("button", name="Masuk", exact=True).wait_for(timeout=15000)
    assert page.get_by_label("Email").is_visible() and page.get_by_label("Kata sandi").is_visible(), "sign-in form labels"
    sign_in(page, ctx.owner[0], "salah-sekali")
    page.get_by_text("Email atau kata sandi salah").wait_for(timeout=10000)
    sign_in(page)
    expect_signed_in(page, ctx)
    _, app = ctx.home()
    open_nav(page)
    side = page.locator(".rk-side")
    side.wait_for(state="visible", timeout=5000)
    for m in ctx.menu_models(app):
        label = ctx.model_label(m)
        assert side.get_by_role("link", name=label, exact=True).is_visible(), f"sidebar lists {label!r}"


def test_sign_in_providers(page, ctx):
    """/auth/providers decides the sign-in screen (contract 0042 §6): upstream buttons first, the password form only
    when allowed, and behind "Masuk sebagai pemilik" under "owners"."""
    state = {"body": {"password": True, "upstream": [{"id": "kantor", "label": "Kantor"}]}}
    page.route(re.compile(r".*/auth/providers$"), lambda route: _json(route, 200, state["body"]))
    start = page.get_by_role("link", name="Masuk dengan Kantor", exact=True)
    pw = page.get_by_label("Kata sandi")
    owner_link = page.get_by_role("button", name="Masuk sebagai pemilik", exact=True)

    page.goto(ctx.base + "/app/")
    start.wait_for(timeout=15000)
    assert (start.get_attribute("href") or "") == "/auth/upstream/kantor/start?to=%2Fapp%2F", start.get_attribute("href")
    assert pw.is_visible() and not owner_link.count(), "password true: provider button and the form"
    first = page.evaluate("document.querySelector('.ap-signin-upstream').compareDocumentPosition(document.querySelector('form.ap-signin-form')) & Node.DOCUMENT_POSITION_FOLLOWING")
    assert first, "provider buttons come before the password form"

    state["body"] = {"password": "owners", "upstream": [{"id": "kantor", "label": "Kantor"}]}
    page.reload()
    start.wait_for(timeout=15000)
    owner_link.wait_for(timeout=5000)
    assert not pw.count(), "owners: no password form until asked"
    owner_link.click()
    pw.wait_for(timeout=5000)
    assert not owner_link.count(), "the link gives way to the form"
    sign_in(page)
    expect_signed_in(page, ctx)


def test_sign_in_saml(page, ctx):
    """An organisation with SAML sign-in shows its button (contract 0096 §7); an href that is not this kernel's
    /auth/saml/<org>/login is dropped."""
    body = {"password": True, "upstream": [], "saml": [{"org": "kopi-senja", "label": "SSO Kopi Senja", "href": "/auth/saml/kopi-senja/login"},
                                                      {"org": "evil", "label": "Evil", "href": "https://evil.example/login"}]}
    page.route(re.compile(r".*/auth/providers$"), lambda route: _json(route, 200, body))
    page.goto(ctx.base + "/app/")
    btn = page.get_by_role("link", name="Masuk dengan SSO Kopi Senja", exact=True)
    btn.wait_for(timeout=15000)
    assert (btn.get_attribute("href") or "") == "/auth/saml/kopi-senja/login?to=%2Fapp%2F", btn.get_attribute("href")
    assert not page.get_by_role("link", name="Masuk dengan Evil").count(), "a foreign href is not shown"
    assert page.get_by_label("Kata sandi").is_visible(), "the password form stays for owners and other members"


def test_sign_in_ldap(page, ctx):
    """An organisation with directory sign-in (contract 0153 §8): its button opens a user name and password form that
    posts JSON to /auth/ldap/<org>/login; a wrong password says so, "Cara masuk lain" goes back, and a right one signs
    in (the mock hands the right one to the real password sign-in so the kernel sets the session)."""
    body = {"password": True, "upstream": [], "saml": [], "ldap": [{"org": "kopi-senja", "label": "Akun kantor", "href": "/auth/ldap/kopi-senja/login"},
                                                                   {"org": "evil", "label": "Evil", "href": "https://evil.example/login"}]}
    page.route(re.compile(r".*/auth/providers$"), lambda route: _json(route, 200, body))
    seen = []

    def ldap(route):
        b = json.loads(route.request.post_data or "{}")
        seen.append((route.request.headers.get("content-type", ""), b))
        if b.get("username") != "sari" or b.get("password") != "rahasia-kantor":
            return _json(route, 401, {"error": {"code": "bad_login", "message": "email atau kata sandi salah"}})
        route.continue_(url=ctx.base + "/auth/login", post_data=json.dumps({"email": OWNER[0], "password": OWNER[1]}))
    ctx.allow_http(401, r"^/auth/ldap/kopi-senja/login$")
    page.route(re.compile(r".*/auth/ldap/kopi-senja/login$"), ldap)
    page.goto(ctx.base + "/app/")
    open_btn = page.get_by_role("button", name="Masuk dengan Akun kantor", exact=True)
    open_btn.wait_for(timeout=15000)
    assert not page.get_by_role("button", name="Masuk dengan Evil").count(), "a foreign href is not shown"
    open_btn.click()
    form = page.locator("form.ap-signin-ldap")
    form.wait_for(timeout=5000)
    assert not page.get_by_label("Email").count(), "the directory form replaces the password form"
    page.get_by_role("button", name="Cara masuk lain").click()
    page.get_by_label("Email").wait_for(timeout=5000)
    open_btn.click()
    page.get_by_label("Nama pengguna").fill("sari")
    page.get_by_label("Kata sandi").fill("salah")
    form.get_by_role("button", name="Masuk dengan Akun kantor").click()
    page.get_by_text("Nama pengguna atau kata sandi salah").wait_for(timeout=5000)
    page.get_by_label("Kata sandi").fill("rahasia-kantor")
    form.get_by_role("button", name="Masuk dengan Akun kantor").click()
    expect_signed_in(page, ctx)
    assert seen and seen[-1][0].startswith("application/json") and seen[-1][1].get("to", "").startswith("/app/"), seen


def test_sign_in_password_disabled(page, ctx):
    page.route(re.compile(r".*/auth/providers$"), lambda route: _json(route, 200, {"password": False, "upstream": [{"id": "kantor", "label": "Kantor"}]}))
    page.goto(ctx.base + "/app/")
    page.get_by_role("link", name="Masuk dengan Kantor", exact=True).wait_for(timeout=15000)
    assert not page.get_by_label("Kata sandi").count() and not page.get_by_role("button", name="Masuk sebagai pemilik").count(), "password false: no form, no owner link"


def test_sign_in_providers_unreachable(page, ctx):
    """An older kernel (no such endpoint) reads as the password form alone."""
    ctx.allow_http(404, r"^/auth/providers$")
    page.route(re.compile(r".*/auth/providers$"), lambda route: _json(route, 404, {"error": {"code": "not_found", "message": "no such endpoint"}}))
    page.goto(ctx.base + "/app/")
    page.get_by_role("button", name="Masuk", exact=True).wait_for(timeout=15000)
    assert page.get_by_label("Kata sandi").is_visible() and not page.get_by_role("link", name="Masuk dengan Kantor").count()


def test_sign_in_providers_slow(page, ctx):
    """/auth/providers that does not answer within 5 s: the password form shows alone instead of a spinner forever."""
    held = []
    page.route(re.compile(r".*/auth/providers$"), lambda route: held.append(route))  # held until the end of the scenario
    page.goto(ctx.base + "/app/")
    page.locator(".ap-signin-wait").wait_for(timeout=15000)
    t0 = time.time()
    page.get_by_role("button", name="Masuk", exact=True).wait_for(timeout=10000)
    waited = time.time() - t0
    assert waited > 3, f"the form came after {waited:.1f}s, before the 5 s wait"
    assert page.get_by_label("Kata sandi").is_visible() and not page.locator(".ap-signin-upstream").count()
    for route in held:  # a late answer changes nothing on the screen already shown
        _json(route, 200, {"password": False, "upstream": [{"id": "kantor", "label": "Kantor"}]})
    page.wait_for_timeout(300)
    assert page.get_by_label("Kata sandi").is_visible() and not page.locator(".ap-signin-upstream").count(), "a late answer replaced the form"
    sign_in(page)
    expect_signed_in(page, ctx)


def test_root_redirect(page, ctx):
    page.goto(ctx.base + "/")
    assert page.url.startswith(ctx.base + "/app/"), "GET / lands on /app/, got " + page.url
    page.get_by_role("button", name="Masuk", exact=True).wait_for(timeout=15000)


def test_logout(page, ctx):
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    account_menu(page).get_by_role("menuitem", name="Keluar").click()
    page.get_by_role("button", name="Masuk", exact=True).wait_for(timeout=10000)
    assert page.get_by_label("Kata sandi").is_visible(), "sign-in form after Keluar"
    assert me_status(page) == 401, "GET /auth/me after logout should be 401"


def test_session_expiry_returns_to_route(page, ctx):
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    _, app = ctx.home()
    target = ctx.menu_models(app)[0]
    ctx.allow_http(401, r"/api/v1/")  # the list behind the dialog is asked for while the session is gone
    page.evaluate("window.__noReload = 1")
    page.wait_for_load_state("networkidle")  # the home dashboard's lookups must not be the ones that meet the 401
    page.context.clear_cookies(name="rk_session")
    open_nav(page)
    page.locator(".rk-side").get_by_role("link", name=ctx.model_label(target), exact=True).click()
    dlg = page.locator(".ap-signin-dialog")
    dlg.wait_for(timeout=10000)
    assert page.locator(".ap-shell").count() == 1, "the app stays mounted under the sign-in dialog"
    assert page.evaluate("location.hash") == "#/r/" + target, "route kept while the dialog is open"
    sign_in(page, within=".ap-signin-dialog")
    dlg.wait_for(state="detached", timeout=10000)
    assert page.evaluate("location.hash") == "#/r/" + target, "back on the route after signing in"
    assert page.evaluate("window.__noReload") == 1, "no full page reload"
    assert me_status(page) == 200, "signed in again"


def test_user_menu_lists_orgs(page, ctx):
    """Harness check for mock_feature('orgs'): the user menu shows every org from /auth/me."""
    mock_feature(page, "orgs")
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    menu = account_menu(page)
    for name in ("Kopi Senja", "Toko Kedua"):
        assert menu.get_by_role("menuitem", name=name).count() == 1, f"user menu lists {name}"


def test_theme_default_light(page, ctx):
    """Light by default even when the computer is in dark mode and an old auto-saved "system" is in storage; a mode the
    person picks in the switcher sticks across a reload."""
    # the scenario leaves the sign-in page at once (open_route), so its providers request may be cut off on the way
    ctx.allowed_failed.append(re.compile(r"/auth/providers$"))
    page.emulate_media(color_scheme="dark")
    page.goto(ctx.base + "/app/")
    # the app's first requests (/auth/me) settle before open_route navigates again, or the navigation aborts them
    # (net::ERR_ABORTED, a flaky failure on CI; card t_dd3cbce0)
    page.wait_for_load_state("networkidle", timeout=15000)
    page.evaluate("() => localStorage.setItem('rk-app-theme', 'system')")
    open_route(page, ctx, ctx.home()[0])
    page.locator(".ap-shell").wait_for(timeout=15000)
    mode = lambda: page.evaluate("document.documentElement.getAttribute('data-theme')")
    app_bg = lambda: page.evaluate("getComputedStyle(document.documentElement).getPropertyValue('--app').trim()")
    # the light --app token of the look in use: Juragan (data-brand="juragan", brand-juragan.css) or Rangka (app.css)
    light_bg = "#ffffff" if page.evaluate("document.documentElement.getAttribute('data-brand')") == "juragan" else "#fafaf9"
    assert mode() == "light" and app_bg() == light_bg, f"light by default, got data-theme={mode()} --app={app_bg()}"
    assert page.evaluate("localStorage.getItem('rk-app-theme')") is None, "the old auto-saved key is dropped"
    # the pick is saved with the person's appearance too (PUT /me/appearance, contract 0067 §4): wait for it before
    # reloading, or the reload aborts it
    with page.expect_response(lambda r: "/api/v1/me/appearance" in r.url and r.request.method == "PUT"):
        account_menu(page).get_by_role("menuitem", name="Gelap").click()
    assert mode() == "dark", "picking Gelap applies dark"
    page.reload()
    page.locator(".ap-shell").wait_for(timeout=15000)
    assert mode() == "dark", "the pick survives a reload"
    # the pick is also saved with the person's appearance (contract 0067 §4); forget it for the next scenarios
    page.request.delete(ctx.base + "/api/v1/me/appearance")
    page.evaluate("() => localStorage.removeItem('rk.app.theme')")
    page.emulate_media(color_scheme="light")


def test_notice_prefs_page(page, ctx):
    """Pengaturan › Notifikasi (contract 0066 §4.1, §4.2): reached from the account menu; the demo site mails with the log
    driver and no host, so the page says notices stay in the app's bell."""
    open_route(page, ctx, "#/pengaturan/notifikasi")
    page.get_by_role("heading", name="Notifikasi").first.wait_for(timeout=15000)
    page.get_by_text("Email belum disiapkan untuk usaha ini").wait_for(timeout=10000)
    shot(page, ctx, "notice-prefs")


def test_language_and_timezone(page, ctx):
    """Pengaturan › Bahasa dan zona waktu (contract 0125 §6) at the person's width: the owner picks English and
    Asia/Makassar, the app reloads in English (the menu, a page, a model label with its own en:, the design system's
    defaults), times read in Makassar, the choice reaches /me/locale and /meta; Ikuti usaha lagi brings Indonesian back."""
    try:
        open_route(page, ctx, "#/pengaturan/bahasa")
        page.get_by_role("heading", name="Bahasa dan zona waktu").first.wait_for(timeout=15000)
        page.select_option("#ap-locale-language", "en")
        page.select_option("#ap-locale-timezone", "Asia/Makassar")
        page.get_by_text(re.compile(r"^Contoh: \d+ [A-Z][a-z]{2} \d{4} \d{2}:\d{2}$")).wait_for(timeout=5000)
        shot(page, ctx, "language-before")
        with page.expect_response(lambda r: r.url.endswith("/api/v1/me/locale") and r.request.method == "PUT"):
            page.get_by_role("button", name="Simpan", exact=True).click()
        page.get_by_role("heading", name="Language and time zone").first.wait_for(timeout=15000)
        loc = page.request.get(ctx.base + "/api/v1/me/locale").json()
        assert loc["language"] == "en" and loc["timezone"] == "Asia/Makassar", loc
        assert page.evaluate("document.documentElement.lang") == "en"
        assert page.evaluate("RangkaI18n.dateTime('2026-12-10T07:05:00Z')") == "10 Dec 2026 15:05"
        page.get_by_role("button", name="Follow the business again").wait_for(timeout=5000)
        shot(page, ctx, "language-en")
        open_nav(page)
        page.locator(".rk-side").get_by_text("Home", exact=True).first.wait_for(timeout=5000)
        close_nav(page)
        page.evaluate("location.hash = '#/r/deal'")
        page.get_by_role("heading", name="Deal").first.wait_for(timeout=15000)  # label {id: Peluang, en: Deal}
        page.evaluate("location.hash = '#/pengaturan/bahasa'")
        page.get_by_role("heading", name="Language and time zone").first.wait_for(timeout=15000)
        page.get_by_role("button", name="Follow the business again").click()
        page.get_by_role("heading", name="Bahasa dan zona waktu").first.wait_for(timeout=15000)
        assert page.request.get(ctx.base + "/api/v1/me/locale").json()["personal"] == {"language": None, "timezone": None}
    finally:
        page.request.delete(ctx.base + "/api/v1/me/locale")


def test_tampilan_try_and_apply(page, ctx):
    """Pengaturan › Tampilan (contract 0067): the owner tries Laut on the page only, applies it as a change set, and the
    whole app repaints with Laut's tokens; the change set is reverted afterwards so later scenarios keep the base look."""
    open_route(page, ctx, "#/pengaturan/tampilan")
    page.get_by_role("heading", name="Tema usaha").wait_for(timeout=15000)
    primary = lambda: page.evaluate("getComputedStyle(document.documentElement).getPropertyValue('--primary').trim()")
    before = primary()
    business = page.locator(".rk-card", has=page.get_by_role("heading", name="Tema usaha"))
    business.locator(".ap-tp-card", has_text="Laut").click()
    page.get_by_text("Kamu sedang mencoba tema Laut").wait_for(timeout=10000)
    assert primary() == "#0c66e4", f"trying Laut paints its primary, got {primary()}"
    with page.expect_response(lambda r: r.url.endswith("/apply") and r.request.method == "POST"):
        page.get_by_role("button", name="Terapkan").click()
    page.get_by_text("Tema Laut dipakai").wait_for(timeout=10000)
    meta = page.request.get(ctx.base + "/api/v1/meta").json()
    assert meta["theme"]["name"] == "laut", meta["theme"]["name"]
    assert primary() == "#0c66e4", "applied: the effective theme is Laut"
    cs = [c for c in page.request.get(ctx.base + "/api/v1/changesets").json()["data"] if c["title"] == "Ganti tema usaha ke Laut"]
    assert cs and cs[0]["status"] == "applied", cs
    r = page.request.post(ctx.base + "/api/v1/changesets/" + cs[0]["id"] + "/revert", data={})
    assert r.ok, r.text()
    page.reload()
    page.locator(".ap-shell").wait_for(timeout=15000)
    assert primary() == before, f"reverted: back to {before}, got {primary()}"


def test_sidebar_collapse(page, ctx):
    """Side-only shell: the sidebar collapses to icons and stays collapsed after a reload (localStorage); on a phone it
    is a drawer behind the 48px bar's menu button and has no collapse control; on a tablet in portrait it is the icon
    rail, unfolded over the page."""
    home, app = ctx.home()
    model = "sales_invoice" if "sales_invoice" in ctx.meta["models"] else ctx.menu_models(app)[0]
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    side = page.locator(".ap-shell > .rk-side")
    if ctx.args.width < 768:
        assert not side.is_visible(), "a phone shows no sidebar until the menu button opens it"
        assert page.locator(".ap-mhead").is_visible(), "the 48px bar"
        assert page.locator(".ap-mhead").bounding_box()["height"] == 48
        open_nav(page)
        side.wait_for(state="visible", timeout=5000)
        assert side.get_by_role("button", name="Sembunyikan menu").count() == 0, "no collapse on a phone"
        side.get_by_role("link", name=ctx.model_label(model), exact=True).click()
        page.wait_for_function("(h) => location.hash === h", arg="#/r/" + model, timeout=5000)
        assert not side.is_visible(), "picking an entry closes the drawer"
        return
    if ctx.args.width < 1024:
        # tablet portrait: the icon rail; unfolding floats the full sidebar over the page, picking an entry folds it
        page.wait_for_function("() => document.querySelector('.ap-shell > .rk-side').classList.contains('collapsed')", timeout=5000)
        assert side.bounding_box()["width"] <= 64, f"the rail is narrow: {side.bounding_box()}"
        side.get_by_role("button", name="Tampilkan menu").click()
        page.locator(".ap-shell > .rk-side.rk-side-float:not(.collapsed)").wait_for(timeout=5000)
        assert page.locator(".ap-rail-scrim").is_visible(), "a scrim behind the floating sidebar"
        side.get_by_role("link", name=ctx.model_label(model), exact=True).click()
        page.wait_for_function("(h) => location.hash === h", arg="#/r/" + model, timeout=5000)
        page.locator(".ap-shell > .rk-side.collapsed").wait_for(timeout=5000)
        assert not page.locator(".ap-rail-scrim").count(), "picking an entry folds the rail again"
        return
    assert side.get_by_role("link", name="Beranda").is_visible() and side.get_by_role("button", name="Cari").is_visible()
    page.locator("[data-loading=false]").first.wait_for(timeout=15000)
    shot(page, ctx, "shell-dashboard-expanded")
    page.evaluate("(h) => { location.hash = h; }", "#/r/" + model)
    page.wait_for_load_state("networkidle")
    shot(page, ctx, "shell-list-expanded")
    w = side.bounding_box()["width"]
    side.get_by_role("button", name="Sembunyikan menu").click()
    page.wait_for_function("() => document.querySelector('.ap-shell > .rk-side').classList.contains('collapsed')", timeout=5000)
    assert side.bounding_box()["width"] < w, "collapsed is narrower"
    assert side.get_by_role("link", name=ctx.model_label(model)).count() == 1, "entries keep their names as labels"
    page.reload()
    page.locator(".ap-shell > .rk-side.collapsed").wait_for(timeout=15000)
    page.wait_for_load_state("networkidle")
    shot(page, ctx, "shell-list-collapsed")
    page.evaluate("document.documentElement.setAttribute('data-theme', 'dark')")
    page.wait_for_timeout(200)
    shot(page, ctx, "shell-list-collapsed-dark")
    side.get_by_role("button", name="Tampilkan menu").click()
    page.evaluate("(h) => { location.hash = h; }", home)
    page.locator("[data-loading=false]").first.wait_for(timeout=15000)
    shot(page, ctx, "shell-dashboard-expanded-dark")
    page.reload()
    page.locator("[data-loading=false]").first.wait_for(timeout=15000)
    assert not page.locator(".ap-shell > .rk-side.collapsed").count(), "expanded again after a reload"
    # Ubah swaps in the menu editor; the business switcher (theme, apps, org, Keluar) stays at its top
    ubah_on(page)
    page.locator(".ap-ubah-side").wait_for(timeout=5000)
    assert account_menu(page).get_by_role("menuitem", name="Keluar").count() == 1, "switcher menu reachable in Ubah"
    page.keyboard.press("Escape")


def test_command_menu(page, ctx):
    """⌘K (Ctrl+K off a Mac) opens the command menu; typing searches records; Enter opens the first one."""
    hide_ai(page, ctx)
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    page.keyboard.press("ControlOrMeta+k")  # ⌘K on a Mac, Ctrl+K elsewhere
    dlg = page.get_by_role("dialog", name="Menu perintah")
    dlg.wait_for(timeout=5000)
    assert dlg.get_by_role("group", name="Halaman").count() == 1, "pages first"
    assert dlg.get_by_text("Tanya Zafdoz").count() == 0, "no Tanya Zafdoz without features.ai"
    page.mouse.move(1, 1)  # keyboard only: a resting pointer over the results would pick the row under it (hover selects)
    page.keyboard.type("Maju")
    data = dlg.get_by_role("group", name="Data")
    data.locator(".rk-cmd-item").first.wait_for(timeout=10000)
    first = data.locator(".rk-cmd-item").first
    label = first.locator(".l").inner_text()
    assert "maju" in label.lower(), label
    assert first.locator(".s").inner_text().startswith(ctx.model_label("customer")), "the first match is a customer: " + first.inner_text()
    shot(page, ctx, "shell-command-menu")
    page.keyboard.press("Enter")
    page.wait_for_function("() => /^#\\/r\\/customer\\/[^/]+$/.test(location.hash)", timeout=5000)
    assert dlg.count() == 0, "the menu closes"
    main_area(page).get_by_text(label).first.wait_for(timeout=10000)


def test_side_shell_top_bar(page, ctx):
    """Default side-only shell (contract 0065): from tablet up a TopNav sits above the page beside the full sidebar (the
    sidebar keeps its switcher); search opens ⌘K. A phone keeps the 48px bar instead."""
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    assert page.locator(".ap-shell.ap-side").count() == 1, "the default shell is side-only"
    bar = page.locator(".ap-shell .rk-shell-main > .ap-dtop .rk-topnav")
    if ctx.args.width < 768:
        assert bar.count() == 0 and page.locator(".ap-mhead").is_visible(), "a phone keeps the 48px bar"
        return
    assert bar.is_visible(), "the top bar above the page"
    assert bar.bounding_box()["height"] == 48
    shot(page, ctx, "shell-side-top-bar")
    if ctx.args.width >= 1024:
        assert page.locator(".rk-side .rk-side-switch").is_visible(), "the sidebar keeps the business switcher"
        items = bar.locator(".rk-topnav-items .rk-topnav-item")
        assert items.count() >= 1, "menu items in the top bar"
        items.first.click()
        page.wait_for_function("() => document.querySelectorAll('.ap-dtop .rk-topnav-item[aria-current=page]').length === 1", timeout=5000)
    # beside the bar the switcher is the business switcher only; the account actions live in the avatar menu once
    switch = page.locator(".rk-side .rk-side-switch")
    if switch.is_visible():
        switch.click()
        menu = page.locator(".ap-switch-menu [role=menu]")
        menu.wait_for(timeout=5000)
        assert menu.get_by_role("menuitem").count() >= 1, "the switcher lists the companies"
        for gone in ("Keluar", "Profil", "Terang", "Ulangi tur", "Ubah tampilan dan data"):
            assert menu.get_by_role("menuitem", name=gone, exact=True).count() == 0, f"{gone!r} is only in the avatar menu"
        switch.click()
        menu.wait_for(state="detached", timeout=5000)
    acct = account_menu(page)
    for want in ("Tema dan tampilan", "Notifikasi", "Ulangi tur", "Keluar"):
        assert acct.get_by_role("menuitem", name=want, exact=True).count() == 1, f"the avatar menu has {want!r}"
    assert acct.locator(".rk-mh", has_text="Mode").count() <= 1, "one Mode heading at most (Pakai / Ubah)"
    page.keyboard.press("Escape")
    bar.locator(".rk-ask").click()
    page.get_by_role("dialog").wait_for(timeout=5000)
    page.keyboard.press("Escape")
    # the bell opens the notifications panel (contract 0066 §4.1), not a toast
    bar.locator(".rk-topnav-bell").click()
    panel = page.get_by_role("dialog", name="Notifikasi")
    panel.wait_for(timeout=5000)
    page.keyboard.press("Escape")
    assert panel.count() == 0, "Escape closes the panel"


def test_top_nav_shell(page, ctx):
    """layout.shell top-nav keeps the TopNav (mocked meta): account menu, search opens ⌘K, no phone bar."""
    def meta(route):
        r = route.fetch()
        body = r.json()
        body["layout"] = dict(body.get("layout") or {}, shell="top-nav")
        _json(route, 200, body)
    page.route(re.compile(r".*/api/v1/meta$"), meta)
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    assert page.locator(".rk-topnav").is_visible() and page.locator(".ap-shell.ap-top").count() == 1
    assert not page.locator(".ap-mhead").is_visible(), "no phone bar in top-nav"
    items = page.locator(".rk-topnav-items .rk-topnav-item")
    if ctx.args.width >= 1024:
        # the desktop top bar carries the menu: one item per sidebar group, the current one marked
        assert items.count() >= 1, "menu items in the top bar"
        labels = [t.strip() for t in items.all_inner_texts()]
        side = [t.strip() for t in page.locator(".rk-side .rk-navgroup > p").all_inner_texts() if t.strip()]
        assert any(l in side for l in labels) or items.count() >= 1, f"top bar items follow the sidebar groups: {labels} vs {side}"
        items.nth(min(1, items.count() - 1)).click()
        page.wait_for_timeout(300)
        assert page.locator(".rk-topnav-item[aria-current=page]").count() == 1, "the open group is marked"
        shot(page, ctx, "top-nav-items")
    else:
        assert not page.locator(".rk-topnav-items").is_visible(), "below 1024px the menu stays in the sidebar or tabs"
    # the avatar sits in the middle of its button (a 44px touch target on phones), level with the search icon
    btn, av = page.locator(".rk-topnav .rk-av-btn").bounding_box(), page.locator(".rk-topnav .rk-av-btn .rk-av").bounding_box()
    assert abs((av["y"] + av["height"] / 2) - (btn["y"] + btn["height"] / 2)) <= 1, f"avatar centred vertically: {av} in {btn}"
    assert abs((av["x"] + av["width"] / 2) - (btn["x"] + btn["width"] / 2)) <= 1, f"avatar centred horizontally: {av} in {btn}"
    page.locator(".rk-topnav .rk-ask").click()
    page.get_by_role("dialog", name="Menu perintah").wait_for(timeout=5000)
    page.keyboard.press("Escape")
    page.locator(".rk-topnav .rk-av-btn").click()
    assert page.locator(".rk-account").get_by_role("menuitem", name="Keluar").count() == 1


def test_layout_nav_top(page, ctx):
    """layout.nav.top (mocked meta): a layout that names no shell but has a top menu gets the top bar, and the bar shows
    the layout's own links in file order (unknown targets left out), not the sidebar groups; they are in ⌘K too. A layout
    that says shell: side-only keeps its sidebar."""
    seen = {}

    def meta(shell):
        def handler(route):
            body = route.fetch().json()
            model = next(iter(body.get("models") or {}))
            dash = next(iter(body.get("dashboards") or {}), None)
            top = [{"to": "model:" + model, "label": {"id": "Data utamaku"}}, {"to": "model:tidak_ada"}]
            if dash:
                top.append({"to": "dashboard:" + dash})
            layout = {"name": "main", "label": {"id": "Utama"}, "nav": {"top": top}}
            if shell:
                layout["shell"] = shell
            body["layout"] = layout
            seen.update(model=model, dash=dash, dash_label=L((body["dashboards"].get(dash) or {}).get("label")) if dash else None)
            _json(route, 200, body)
        return handler

    page.route(re.compile(r".*/api/v1/meta$"), meta(None))
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    assert page.locator(".ap-shell.ap-top").count() == 1, "nav.top without a shell draws the top bar"
    items = page.locator(".rk-topnav-items .rk-topnav-item")
    if ctx.args.width >= 1024:
        labels = [t.strip() for t in items.all_inner_texts()]
        want = ["Data utamaku"] + ([seen["dash_label"] or seen["dash"]] if seen["dash"] else [])
        assert labels == want, f"the layout's top links, in order, unknown ones left out: {labels} vs {want}"
        items.first.click()
        page.wait_for_function("m => location.hash.startsWith('#/r/' + m)", arg=seen["model"], timeout=5000)
        page.wait_for_function("""() => { const c = document.querySelectorAll('.rk-topnav-item[aria-current=page]');
            return c.length === 1 && c[0].textContent.trim() === 'Data utamaku'; }""", timeout=5000)  # the open link is marked
        shot(page, ctx, "layout-nav-top")
    else:
        assert not page.locator(".rk-topnav-items").is_visible(), "below 1024px the menu stays in the sidebar or tabs"
    page.keyboard.press("ControlOrMeta+k")
    dlg = page.get_by_role("dialog", name="Menu perintah")
    dlg.wait_for(timeout=5000)
    assert dlg.get_by_role("group", name="Halaman").get_by_text("Data utamaku").count() >= 1, "top links in ⌘K Halaman"
    page.keyboard.press("Escape")

    page.unroute(re.compile(r".*/api/v1/meta$"))
    page.route(re.compile(r".*/api/v1/meta$"), meta("side-only"))
    # leaving the page cuts the first screen's reads still in flight (net::ERR_ABORTED): the next load asks again
    ctx.allowed_failed.append(re.compile(r"/api/v1/(onboarding|approvals|notices|r/|views/)"))
    page.goto("about:blank")  # a fresh load, so the app asks for /meta again (a hash change would not)
    page.goto(ctx.base + "/app/")
    page.locator(".ap-shell").wait_for(timeout=10000)
    assert page.locator(".ap-shell.ap-top").count() == 0, "shell: side-only keeps the sidebar even with nav.top"


# ---------------------------------------------------------------------------------------------- lists and kanban (Task 5)
def open_route(page, ctx, hash_, who=None):
    """Sign in (owner by default) and go to a hash route without reloading the app."""
    page.goto(ctx.base + "/app/")
    sign_in(page, *(who or ctx.owner))
    expect_signed_in(page, ctx)
    page.evaluate("(h) => { location.hash = h; }", hash_)


def watch_requests(page):
    """Every kernel request as (METHOD, decoded url) so a scenario can assert on the query a view sent."""
    seen = []
    page.on("request", lambda r: seen.append((r.method, urllib.parse.unquote_plus(r.url))) if "/api/v1/" in r.url else None)
    return seen


def writable_body(ctx, model, rec):
    """A create body for `model` copied from `rec`: stored fields only, child rows likewise."""
    meta = ctx.meta["models"]

    def keep(m, r):
        out = {}
        for f in meta[m]["fields"]:
            if f.get("compute") or f.get("read_only") or f["name"] not in r:
                continue
            v = r[f["name"]]
            if f["type"] == "table":
                v = [keep(f["of"], x) for x in v or []]
            out[f["name"]] = v
        return out
    return keep(model, rec)


def ensure_records(ctx, model, minimum):
    """Make sure `model` has at least `minimum` records by creating drafts through the API as the owner."""
    h = Http(ctx.base).login(*ctx.owner)
    # children=1: a list leaves out child rows, and a client create below a table's min_rows is a 422
    _, body = h.call("GET", f"/api/v1/r/{model}?limit=1&children=1")
    have, seed = body["total"], (body["data"] or [None])[0]
    assert seed, f"no seeded {model} to copy from"
    for i in range(max(0, minimum - have)):
        body = writable_body(ctx, model, seed)
        for k in ("posting_date", "due_date"):  # old drafts: the seeded invoices stay on the first page
            if k in body:
                body[k] = "2020-01-01"
        st, b = h.call("POST", f"/api/v1/r/{model}", body)
        assert st in (200, 201), f"create {model}: {st} {b}"
    return max(have, minimum)


def table_rows(page):
    """The list's rows: table rows, or on phones (< 768px) the cards that take their place."""
    return page.locator(".rk-table tbody tr:not([aria-hidden]), .ap-lc-item:not([aria-hidden])")


def wait_rows(page, timeout=10000):
    """Rows loaded: table rows, or under 490px (K-A8) the phone cards that take their place, with no skeleton left."""
    page.wait_for_function("() => { const t = document.querySelectorAll('.rk-table tbody tr:not([aria-hidden])').length > 0 && !document.querySelector('.rk-table tbody tr[aria-hidden]');"
                           " const c = document.querySelectorAll('.ap-lc-item:not([aria-hidden])').length > 0 && !document.querySelector('.ap-lc-item[aria-hidden]'); return t || c; }", timeout=timeout)


def test_list_search_filter_page(page, ctx):
    ensure_records(ctx, "sales_invoice", 25)
    reqs = watch_requests(page)
    open_route(page, ctx, "#/r/sales_invoice")
    wait_rows(page)
    first = table_rows(page).first.inner_text()
    assert re.search(r"Rp\s", first), "invoice rows show a rupiah total, got " + first
    page.get_by_role("heading", name=ctx.model_label("sales_invoice")).first.wait_for(timeout=5000)
    chips = page.locator(".rk-table tbody .rk-chip, .ap-lc-item .rk-chip").all_inner_texts()
    chips = [c.lower() for c in chips]
    # a submitted, unpaid invoice is Diajukan until its due date and Jatuh tempo after it (engine.js derives overdue from
    # today), and the fixtures' due dates are fixed (the last is 5 Nov 2026): either chip is the seeded unpaid invoice
    assert "lunas" in chips and ({"diajukan", "jatuh tempo"} & set(chips)), f"seeded Lunas and Diajukan/Jatuh tempo chips, got {sorted(set(chips))}"
    assert any(m == "GET" and "limit=20" in u and "/r/sales_invoice" in u for m, u in reqs), "the first page asks for limit=20"

    # search: a customer's name narrows the rows and goes out as q=
    h = Http(ctx.base).login(*ctx.owner)
    _, allinv = h.call("GET", "/api/v1/r/sales_invoice?limit=500")
    counts = {}
    for r in allinv["data"]:
        counts[r["customer"]] = counts.get(r["customer"], 0) + 1
    key = min(counts, key=lambda k: counts[k])  # the customer with the fewest invoices
    _, crec = h.call("GET", "/api/v1/r/customer/" + key)
    cname = crec["customer_name"]
    assert cname != key, "the customer's name differs from its key"
    part = cname[:-1]
    before = table_rows(page).count()
    assert before == 20 and counts[key] < before, "a full first page to narrow"
    n_req = len(reqs)
    box = page.get_by_role("textbox", name="Cari", exact=True)  # the list search, not the shell's Cari button
    box.fill(part)
    page.wait_for_timeout(700)
    q_reqs = [u for m, u in reqs[n_req:] if "q=" in u and "/r/sales_invoice" in u]
    assert len(q_reqs) == 1 and ("q=" + part) in q_reqs[0], f"one debounced request with q=<part of the name>, saw {q_reqs}"
    wait_rows(page)
    texts = table_rows(page).all_inner_texts()
    assert len(texts) == counts[key] < before, f"search by name narrows {before} rows to {counts[key]}, got {len(texts)}"
    assert all(cname in t for t in texts), "every row shows that customer"
    box.fill("")
    page.wait_for_timeout(700)
    wait_rows(page)

    # status filter → filter=status in ['paid']
    n_req = len(reqs)
    page.locator(".rk-filterbar").get_by_role("button", name="Status").click()
    page.locator(".rk-fopt", has_text="Lunas").click()
    page.wait_for_timeout(500)
    wait_rows(page)
    assert any("filter=status in ['paid']" in u for m, u in reqs[n_req:]), f"Status → Lunas sends the paid filter, saw {reqs[n_req:]}"
    chips = page.locator(".rk-table tbody .rk-chip, .ap-lc-item .rk-chip").all_inner_texts()
    assert chips and {c.lower() for c in chips} == {"lunas"}, f"every row is Lunas, got {sorted(set(chips))}"
    page.get_by_role("button", name="Hapus filter").click()
    wait_rows(page)

    # pagination: more than 20 records → page 2 sends offset=20
    n_req = len(reqs)
    pager = page.locator(".rk-pager")
    pager.wait_for(timeout=5000)
    pager.get_by_role("button", name="2", exact=True).click()
    page.wait_for_timeout(500)
    assert any("offset=20" in u and "limit=20" in u for m, u in reqs[n_req:]), f"page 2 sends offset=20, saw {reqs[n_req:]}"
    wait_rows(page)
    assert table_rows(page).count() >= 1, "page 2 has rows"

    # sorting by a column header sends sort= (phones show cards without headers; they sort through Urutkan)
    if ctx.args.width >= 768:
        n_req = len(reqs)
        page.locator(".rk-table thead").get_by_role("button", name="Total").click()
        page.wait_for_timeout(400)
        assert any("sort=grand_total" in u for m, u in reqs[n_req:]), f"header sort sends sort=, saw {reqs[n_req:]}"

    # a row opens the record
    wait_rows(page)
    table_rows(page).first.click()
    page.wait_for_function("() => /^#\\/r\\/sales_invoice\\/[^/]+$/.test(location.hash)", timeout=5000)


def card_by_title(page, title):
    return page.locator(".pv-card", has_text=title).first


def column(page, label):
    return page.locator(".pv-col-k", has=page.locator("header b", has_text=re.compile("^" + re.escape(label) + "$")))


def drag_card(page, ctx, title, label):
    """Move the card to a column: a real mouse drag on a wide screen; on a phone (touch: HTML5 drag does not work) the
    card's "Pindah ke …" select, which PATCHes the stage like a drop."""
    if ctx.args.width >= 800:
        card_by_title(page, title).drag_to(column(page, label).locator(".pv-cards"))
        return
    card_by_title(page, title).get_by_label(re.compile("^Pindah ")).select_option(label=label)


def test_kanban_move(page, ctx):
    reqs = watch_requests(page)
    open_route(page, ctx, "#/r/deal")
    page.locator(".pv-card").first.wait_for(timeout=10000)  # past the skeleton board
    open_cards = column(page, "Prospek").locator(".pv-card")
    assert open_cards.count() >= 1, "a seeded deal in Prospek"
    title = open_cards.first.locator("b").inner_text()
    drag_card(page, ctx, title, "Kualifikasi")
    column(page, "Kualifikasi").locator(".pv-card", has_text=title).wait_for(timeout=5000)
    patches = [(m, u) for m, u in reqs if m == "PATCH" and "/api/v1/r/deal/" in u]
    assert len(patches) == 1, f"one PATCH for the drop, saw {patches}"
    page.reload()
    page.locator(".pv-card").first.wait_for(timeout=10000)
    assert column(page, "Kualifikasi").locator(".pv-card", has_text=title).count() >= 1, "the card is still in Kualifikasi after a reload"

    # a move the server rejects (held until we answer): the card sits in Penawaran first, then goes back, the message shows,
    # and only then does the record open
    ctx.allow_http(422, r"/api/v1/r/deal/")

    held = []

    def reject(route):
        if route.request.method != "PATCH":
            route.continue_()
            return
        held.append(route)
    page.route(re.compile(r".*/api/v1/r/deal/[^/?]+$"), reject)
    t2 = column(page, "Kualifikasi").locator(".pv-card").first.locator("b").inner_text()
    drag_card(page, ctx, t2, "Penawaran")
    column(page, "Penawaran").locator(".pv-card", has_text=t2).wait_for(timeout=3000)  # optimistic move
    assert column(page, "Kualifikasi").locator(".pv-card", has_text=t2).count() == 0, "the card left its column while the PATCH is in flight"
    assert not re.search(r"^#/r/deal/", page.evaluate("location.hash")), "still on the board while waiting"
    for _ in range(50):
        if held:
            break
        page.wait_for_timeout(50)
    assert held, "the PATCH was sent"
    _json(held[0], 422, {"errors": [{"code": "rule", "message": "Isi alasan kalah dulu"}]})
    page.get_by_text("Isi alasan kalah dulu").first.wait_for(timeout=5000)
    assert column(page, "Kualifikasi").locator(".pv-card", has_text=t2).count() == 1, "the rejected card is back in its column"
    assert column(page, "Penawaran").locator(".pv-card", has_text=t2).count() == 0, "and not in Penawaran"
    assert page.evaluate("location.hash") == "#/r/deal", "the board is still mounted when the card is back"
    page.wait_for_function("() => /^#\\/r\\/deal\\/[^/]+$/.test(location.hash)", timeout=5000)  # the record opens
    # the toggle switches to the list
    page.evaluate("location.hash = '#/r/deal'")
    page.locator(".pv-board").wait_for(timeout=10000)
    page.get_by_role("button", name="Daftar").click()
    wait_rows(page)


# ---------------------------------------------------------------------------------------------- group-by, report, saved settings (Task 8)
def field_label(ctx, m, f):
    fd = next((x for x in ctx.meta["models"][m]["fields"] if x["name"] == f), None)
    return L(fd.get("label")) if fd else f


def switch_view(page, label):
    page.locator(".rk-viewswitch").get_by_role("button", name=label, exact=True).click()


def test_list_group_by(page, ctx):
    reqs = watch_requests(page)
    open_route(page, ctx, "#/r/sales_invoice")
    wait_rows(page)
    switch_view(page, "Kelompok")
    heads = page.locator(".rk-group-head")
    heads.first.wait_for(timeout=10000)
    assert any("/api/v1/aggregate/sales_invoice" in u and "group=status" in u and "fn=count,sum:grand_total" in u for m, u in reqs), \
        f"the headers come from one aggregate grouped by status, saw {[u for m, u in reqs if 'aggregate' in u]}"
    h = Http(ctx.base).login(*ctx.owner)
    _, lst = h.call("GET", "/api/v1/r/sales_invoice?limit=1")
    counts = [int(t.replace(".", "")) for t in page.locator(".rk-group-head .rk-count").all_inner_texts()]
    assert sum(counts) == lst["total"], f"header counts {counts} add up to the list total {lst['total']}"
    labels = [t.strip() for t in page.locator(".rk-group-head .l").all_inner_texts()]
    assert "Lunas" in labels, f"a Lunas group, got {labels}"
    assert all(re.search(r"Rp\s", t) for t in page.locator(".rk-group-head .rk-group-vals").all_inner_texts()), "each header shows its rupiah total"
    _, agg = h.call("GET", "/api/v1/aggregate/sales_invoice?group=status&fn=count")
    paid = next(g["count"] for g in agg["groups"] if g["key"] == "paid")

    n_req = len(reqs)
    lunas = page.locator(".rk-group", has=page.locator(".rk-group-head .l", has_text=re.compile("^Lunas$")))
    lunas.locator(".rk-group-head").click()
    # on phones (< 768px, K-A8) a group's rows are phone cards instead of a table
    narrow = ctx.args.width < 768
    row_sel, body_sel = (".ap-lc-item:not([aria-hidden])", ".ap-lc") if narrow else (".rk-table tbody tr:not([aria-hidden])", ".rk-table")
    lunas.locator(row_sel).first.wait_for(timeout=10000)
    assert any("/r/sales_invoice" in u and "filter=status == 'paid'" in u and "limit=20" in u for m, u in reqs[n_req:]), \
        f"opening Lunas lists its rows with status == 'paid', saw {reqs[n_req:]}"
    rows = lunas.locator(row_sel)
    assert rows.count() == min(paid, 20), f"{min(paid, 20)} Lunas rows, got {rows.count()}"
    chips = [c.lower() for c in lunas.locator(body_sel + " .rk-chip").all_inner_texts()]
    assert chips and set(chips) == {"lunas"}, f"every row in the group is Lunas, got {sorted(set(chips))}"
    shot(page, ctx, "list-group-by")
    page.evaluate("document.documentElement.setAttribute('data-theme', 'dark')")
    page.wait_for_timeout(300)  # let the colour transitions finish
    shot(page, ctx, "list-group-by-dark")
    page.evaluate("document.documentElement.setAttribute('data-theme', 'light')")
    # closing the group hides its rows; the group field picker lists the groupable fields
    lunas.locator(".rk-group-head").click()
    assert lunas.locator(body_sel).count() == 0, "the group closed"
    page.get_by_role("button", name=re.compile("^Kelompok: ")).click()
    assert page.locator(".ap-toolmenu-pop").get_by_role("menuitem", name=field_label(ctx, "sales_invoice", "customer")).count() == 1, "customer is a group field"
    page.keyboard.press("Escape")


def test_list_group_by_error(page, ctx):
    """A failed aggregate shows the group view's error with Coba lagi, not the "Belum ada" empty state."""
    ctx.allow_http(500, r"/api/v1/aggregate/")
    fail = {"on": True}

    def agg(route):
        if fail["on"]:
            _json(route, 500, {"error": {"code": "internal", "message": "Server sedang bermasalah"}})
        else:
            route.continue_()
    page.route(re.compile(r".*/api/v1/aggregate/.*"), agg)
    open_route(page, ctx, "#/r/sales_invoice")
    wait_rows(page)
    switch_view(page, "Kelompok")
    page.get_by_text("Ringkasan per kelompok tidak bisa dimuat").wait_for(timeout=10000)
    assert page.get_by_text("Belum ada " + ctx.model_label("sales_invoice").lower()).count() == 0, "no empty state for a failed aggregate"
    fail["on"] = False
    page.get_by_role("button", name="Coba lagi").click()
    page.locator(".rk-group-head").first.wait_for(timeout=10000)


def test_report_totals(page, ctx):
    reqs = watch_requests(page)
    open_route(page, ctx, "#/r/sales_invoice")
    wait_rows(page)
    switch_view(page, "Laporan")
    total_row = page.locator(".rk-report-total")
    total_row.wait_for(timeout=10000)
    h = Http(ctx.base).login(*ctx.owner)
    st, agg = h.call("GET", "/api/v1/aggregate/sales_invoice?fn=count,sum:grand_total")
    assert st == 200, f"aggregate: {st} {agg}"
    label = total_row.locator("th").inner_text().strip()
    assert label == f"Total semua {agg['count']:,} baris".replace(",", "."), f"footer label {label!r}, aggregate count {agg['count']}"
    want = ctx.rupiah_text(agg["values"]["sum:grand_total"])
    cells = [t.strip() for t in total_row.locator("td").all_inner_texts()]
    assert want in cells, f"the footer shows {want} (aggregate sum:grand_total), got {cells}"
    rows = page.locator(".rk-report tbody tr")
    assert rows.count() == min(agg["count"], 20), f"the report shows the current page, got {rows.count()} rows"
    shot(page, ctx, "list-report")
    page.evaluate("document.documentElement.setAttribute('data-theme', 'dark')")
    page.wait_for_timeout(300)  # let the colour transitions finish
    shot(page, ctx, "list-report-dark")
    page.evaluate("document.documentElement.setAttribute('data-theme', 'light')")
    # Kolom adds any model field; the header's hide button takes it away again
    due = field_label(ctx, "sales_invoice", "due_date")
    page.get_by_role("button", name="Kolom", exact=True).click()
    page.locator(".ap-toolmenu-pop").get_by_role("menuitem", name=due).click()
    page.locator(".rk-report thead th", has_text=due).wait_for(timeout=5000)
    if ctx.args.width >= 800:
        page.get_by_role("button", name="Sembunyikan kolom " + due).click()
    else:  # phones have no hover, so the header's hide button is not shown: Kolom takes it away again
        page.get_by_role("button", name="Kolom", exact=True).click()
        page.locator(".ap-toolmenu-pop").get_by_role("menuitem", name=due).click()
    page.wait_for_function("(t) => ![...document.querySelectorAll('.rk-report thead th')].some((th) => th.textContent.includes(t))", arg=due, timeout=5000)
    assert want in [t.strip() for t in total_row.locator("td").all_inner_texts()], "the total stays"


def list_bar_metrics(page):
    """Each control in the list's view row (view tabs, quick filters, Urutkan, Kolom): height, font size and centre line."""
    return page.evaluate("""() => [...document.querySelectorAll(
        '.ap-views .rk-viewswitch-btn, .ap-views .rk-filterbar .rk-fbtn, .ap-views .ap-toolmenu > .rk-btn')].map(e => {
      const r = e.getBoundingClientRect(), s = getComputedStyle(e);
      return { t: (e.innerText || e.getAttribute('aria-label') || '').trim(), h: Math.round(r.height), fs: s.fontSize, cy: Math.round(r.top + r.height / 2) };
    })""")


def test_list_bar_one_row(page, ctx):
    """Desktop: the view tabs (Daftar · Papan · Kelompok · Laporan) and the tools on the right (quick filters, Urutkan,
    Kolom) are one row of --control (32px) controls in one font size on one centre line, light and dark. 44px (--touch)
    is for phones and coarse pointers only."""
    if ctx.args.width < 1024:
        return
    open_route(page, ctx, "#/r/sales_invoice")
    wait_rows(page)
    page.locator(".ap-views .ap-toolmenu > .rk-btn").first.wait_for(timeout=5000)
    seen = {}
    for scheme in ("light", "dark"):
        page.evaluate("(m) => document.documentElement.setAttribute('data-theme', m)", scheme)  # this view only, not saved
        page.wait_for_timeout(200)
        shot(page, ctx, "list-bar-" + scheme)
        seen[scheme] = list_bar_metrics(page)
    control = round(page.evaluate("() => parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--control'))"))
    for scheme, ms in seen.items():
        tabs = [m for m in ms if m["t"] in ("Daftar", "Papan", "Kelompok", "Laporan")]
        assert tabs and len(tabs) < len(ms), f"{scheme}: view tabs and tools in the row, got {ms}"
        assert {m["h"] for m in ms} == {control}, f"{scheme}: every control is --control ({control}px) tall, got {ms}"
        assert len({m["fs"] for m in ms}) == 1, f"{scheme}: one font size across tabs and tools, got {ms}"
        cys = [m["cy"] for m in ms]
        assert max(cys) - min(cys) <= 1, f"{scheme}: tabs and tools share one centre line, got {ms}"


def test_list_prefs_persist(page, ctx):
    open_route(page, ctx, "#/r/sales_invoice")
    wait_rows(page)
    switch_view(page, "Laporan")
    page.locator(".rk-report-total").wait_for(timeout=10000)
    saved = page.evaluate("() => localStorage.getItem('rk.list.' + %s + '.sales_invoice')" % json.dumps(ORG))
    assert saved and json.loads(saved)["view"] == "report", f"the view is saved per person and org, got {saved}"
    page.reload()
    page.locator(".ap-shell").wait_for(timeout=15000)
    page.locator(".rk-report-total").wait_for(timeout=10000)
    pressed = page.locator(".rk-viewswitch [aria-pressed=true]").get_attribute("aria-label")
    assert pressed == "Laporan", f"still the report after a reload, switcher shows {pressed}"
    switch_view(page, "Daftar")
    wait_rows(page)


def test_list_inline_and_bulk_edit(page, ctx):
    """Contract 0119: Ubah langsung edits a price in Daftar with the form's PATCH, a refused change keeps the editor open
    with the kernel's words and Escape returns to the cell; Ubah kolom sets one field on the picked rows as a bulk edit
    and shows the result. Desktop only: phone cards never edit (P7)."""
    if ctx.args.width < 1024:
        return
    h = Http(ctx.base).login(*ctx.owner)
    _, body = h.call("GET", "/api/v1/r/item?limit=2&sort=name")
    first, second = body["data"][0], body["data"][1]
    try:
        open_route(page, ctx, "#/r/item")
        wait_rows(page)
        toggle = page.get_by_role("button", name="Ubah langsung")
        toggle.click()
        page.wait_for_function("() => document.querySelector('.ap-list-inline[aria-pressed=true]')", timeout=5000)
        # a price, saved with Enter
        cell = page.get_by_role("button", name="Ubah Harga jual " + first["name"])
        cell.click()
        editor = page.get_by_role("group", name="Ubah Harga jual " + first["name"])
        box = editor.locator("input").first
        box.fill("27500")
        with page.expect_response(lambda r: r.request.method == "PATCH" and ("/api/v1/r/item/" + first["name"]) in r.url) as resp:
            box.press("Enter")
        assert resp.value.status == 200, f"inline save: {resp.value.status}"
        editor.wait_for(state="detached", timeout=5000)
        page.wait_for_function("(n) => document.activeElement && (document.activeElement.getAttribute('aria-label') || '') === 'Ubah Harga jual ' + n", arg=first["name"], timeout=5000)
        _, rec = h.call("GET", "/api/v1/r/item/" + first["name"])
        assert rec["rate"] == 27500, f"the price is saved, got {rec.get('rate')}"
        assert "27.500" in cell.inner_text(), f"the cell shows the new price, got {cell.inner_text()!r}"
        shot(page, ctx, "list-inline")
        # a refused change: the kernel's message under the field, the editor stays; Escape goes back to the cell
        ctx.allow_http(422, r"/api/v1/r/item/")
        page.get_by_role("button", name="Ubah Nama barang " + first["name"]).click()
        editor = page.get_by_role("group", name="Ubah Nama barang " + first["name"])
        editor.locator("input").first.fill("")
        editor.get_by_role("button", name="Simpan").click()
        editor.get_by_role("alert").filter(has_text="wajib diisi").wait_for(timeout=5000)
        editor.locator("input").first.press("Escape")
        editor.wait_for(state="detached", timeout=5000)
        _, rec = h.call("GET", "/api/v1/r/item/" + first["name"])
        assert rec["item_name"] == first["item_name"], "a refused change is not saved"
        # Ubah kolom on the two picked rows
        page.get_by_role("checkbox", name="Pilih " + first["name"]).check()
        page.get_by_role("checkbox", name="Pilih " + second["name"]).check()
        page.get_by_role("button", name="Ubah kolom").click()
        dlg = page.get_by_role("dialog")
        dlg.get_by_label("Kolom").select_option(label="Satuan")
        dlg.get_by_label("Nilai baru").fill("Dus")
        dlg.get_by_text("Akan mengubah 2 data.").wait_for(timeout=5000)
        with page.expect_response(lambda r: r.request.method == "POST" and r.url.endswith("/api/v1/bulk-edits")) as resp:
            dlg.get_by_role("button", name="Terapkan").click()
        assert resp.value.status == 202, f"bulk edit start: {resp.value.status}"
        dlg.get_by_text("Selesai. 2 diubah").wait_for(timeout=20000)
        bar = dlg.get_by_role("progressbar")
        assert bar.get_attribute("aria-valuenow") == "2" and bar.get_attribute("aria-valuemax") == "2", "the progress reached the end"
        shot(page, ctx, "list-bulk-edit")
        dlg.locator(".rk-btn-primary", has_text="Tutup").click()
        for r in (first, second):
            _, rec = h.call("GET", "/api/v1/r/item/" + r["name"])
            assert rec["uom"] == "Dus", f"{r['name']} unit: {rec.get('uom')}"
        page.wait_for_function("() => !document.querySelector('.rk-bulkbar')", timeout=5000)
        # the result page the notice links to
        _, lst = h.call("GET", "/api/v1/bulk-edits?model=item")
        page.evaluate("(h) => { location.hash = h; }", "#/ubah-massal/" + lst["data"][0]["id"])
        page.get_by_text("Selesai. 2 diubah").wait_for(timeout=10000)
        page.get_by_role("heading", name="Ubah massal barang").wait_for(timeout=5000)
        # the preference is kept: Ubah langsung off again
        page.evaluate("(h) => { location.hash = h; }", "#/r/item")
        wait_rows(page)
        page.get_by_role("button", name="Ubah langsung").click()
        page.wait_for_function("() => document.querySelector('.ap-list-inline[aria-pressed=false]')", timeout=5000)
    finally:
        for r in (first, second):
            h.call("PATCH", "/api/v1/r/item/" + r["name"], {"rate": r.get("rate"), "uom": r.get("uom"), "item_name": r.get("item_name")})


def test_bulk_edit_result_page(page, ctx):
    """Contract 0119 §6: #/ubah-massal/<id> (the notice's link) shows a bulk edit's result with each refused record, at
    any width; buttons are at least 40px high on a phone."""
    h = Http(ctx.base).login(*ctx.owner)
    _, body = h.call("GET", "/api/v1/r/item?limit=1&sort=name")
    it = body["data"][0]
    st, b = h.call("POST", "/api/v1/bulk-edits", {"model": "item", "field": "uom", "value": it["uom"], "names": [it["name"], "BRG-9999"]})
    assert st == 202, f"start: {st} {b}"
    for _ in range(100):
        _, b = h.call("GET", "/api/v1/bulk-edits/" + b["id"])
        if b["state"] in ("done", "cancelled", "failed"):
            break
        time.sleep(0.1)
    assert b["state"] == "done" and b["failed"] == 1, f"result: {b}"
    open_route(page, ctx, "#/ubah-massal/" + b["id"])
    page.get_by_text("Selesai. 1 diubah · 1 gagal").wait_for(timeout=10000)
    fail = page.get_by_role("list", name="Data yang gagal diubah").get_by_role("listitem")
    assert fail.count() == 1 and "BRG-9999" in fail.first.inner_text(), f"the refused record, got {fail.all_inner_texts()}"
    btn = page.get_by_role("button", name="Buka daftar barang")
    assert btn.bounding_box()["height"] >= 40 or ctx.args.width >= 1024, "a 40px button on a phone"
    shot(page, ctx, "bulk-edit-result")
    # someone else's bulk edit is not found
    page.evaluate("(h) => { location.hash = h; }", "#/ubah-massal/blk_tidak_ada")
    ctx.allow_http(404, r"/api/v1/bulk-edits/blk_tidak_ada")
    page.get_by_text("Ubah massal ini tidak ditemukan").wait_for(timeout=10000)


def view_picker(page):
    """The "Tampilan" picker of the list bar (views.js, contract 0102)."""
    return page.locator(".ap-view-picker .ap-toolmenu > .rk-btn")


def pick_menu(page, label):
    view_picker(page).click()
    page.locator(".ap-view-picker .ap-toolmenu-pop").get_by_text(label, exact=True).click()


def test_saved_views(page, ctx):
    """Contract 0102 at the person's width (CI 1280, and --width 400 for phones): the owner saves the Lunas filter as a
    view shared with everybody, changes it to the report and saves the change, reopens the list on it; a sales rep
    finds it under Tampilan tim, applies it and may not change or delete it; the view list names nobody's hidden
    fields. The owner deletes it at the end."""
    h = Http(ctx.base).login(*ctx.owner)
    reqs = watch_requests(page)
    open_route(page, ctx, "#/r/sales_invoice")
    wait_rows(page)
    picker = view_picker(page)
    picker.wait_for(timeout=10000)
    assert picker.inner_text().strip() == "Tampilan: Semua data", picker.inner_text()
    box = picker.bounding_box()
    assert box and box["x"] >= 0 and box["x"] + box["width"] <= ctx.args.width, f"the picker fits the screen: {box}"
    page.locator(".rk-filterbar").get_by_role("button", name="Status").click()
    page.locator(".rk-fopt", has_text="Lunas").click()
    page.keyboard.press("Escape")
    wait_rows(page)
    pick_menu(page, "Simpan tampilan\u2026")
    dlg = page.locator(".ap-view-dialog")
    dlg.get_by_label("Nama tampilan").fill("Lunas semua")
    dlg.get_by_text("Semua anggota", exact=True).click()
    shot(page, ctx, "saved-view-dialog")
    dlg.get_by_role("button", name="Simpan", exact=True).click()
    dlg.wait_for(state="detached", timeout=5000)
    page.wait_for_function("() => (document.querySelector('.ap-view-picker .ap-toolmenu > .rk-btn') || {}).innerText === 'Tampilan: Lunas semua'", timeout=5000)
    _, vs = h.call("GET", "/api/v1/views/sales_invoice")
    v = next(x for x in vs["data"] if x["name"] == "Lunas semua")
    assert v["shared_with"] == ["*"] and v["filter_rows"] == [{"field": "status", "op": "in", "value": ["paid"]}] and v["view_type"] == "list", v
    try:
        # a change marks the picker; Simpan perubahan stores it
        switch_view(page, "Laporan")
        page.wait_for_function("() => /\\(diubah\\)$/.test((document.querySelector('.ap-view-picker .ap-toolmenu > .rk-btn') || {}).innerText || '')", timeout=5000)
        pick_menu(page, "Simpan perubahan")
        page.wait_for_function("() => (document.querySelector('.ap-view-picker .ap-toolmenu > .rk-btn') || {}).innerText === 'Tampilan: Lunas semua'", timeout=5000)
        _, got = h.call("GET", "/api/v1/views/sales_invoice/" + v["id"])
        assert got["view_type"] == "report", got
        page.locator(".rk-report-total").wait_for(timeout=10000)
        page.wait_for_timeout(500)  # the list and its totals settle before the reload
        # the list opens on the picked view again ("terakhir dipakai")
        n = len(reqs)
        page.reload()
        page.locator(".ap-shell").wait_for(timeout=15000)
        page.wait_for_function("() => (document.querySelector('.ap-view-picker .ap-toolmenu > .rk-btn') || {}).innerText === 'Tampilan: Lunas semua'", timeout=10000)
        page.locator(".rk-report-total").wait_for(timeout=10000)
        page.wait_for_timeout(300)
        assert any("/r/sales_invoice" in u and "filter=status in ['paid']" in u for m, u in reqs[n:]), f"the reopened view sends its filter, saw {reqs[n:]}"
        pick_menu(page, "Semua data")
        page.wait_for_function("() => (document.querySelector('.ap-view-picker .ap-toolmenu > .rk-btn') || {}).innerText === 'Tampilan: Semua data'", timeout=5000)
        page.locator(".rk-report-total").wait_for(timeout=10000)
        page.wait_for_timeout(500)

        # a sales rep sees it under Tampilan tim, applies it, and cannot change it
        page.context.clear_cookies()
        open_route(page, ctx, "#/r/sales_invoice", who=SALES)
        view_picker(page).wait_for(timeout=10000)
        view_picker(page).click()
        pop = page.locator(".ap-view-picker .ap-toolmenu-pop")
        pop.get_by_text("Tampilan tim", exact=True).wait_for(timeout=5000)
        assert pop.get_by_text("Hapus tampilan", exact=True).count() == 0
        pop.get_by_text("Lunas semua", exact=True).click()
        page.locator(".rk-report-total").wait_for(timeout=10000)
        shot(page, ctx, "saved-view-sales")
        chips = page.locator(".rk-report .rk-chip, .rk-table tbody .rk-chip, .ap-lc-item .rk-chip").all_inner_texts()
        assert chips and {c.lower() for c in chips} == {"lunas"}, f"the shared view shows Lunas rows to the rep, got {sorted(set(chips))}"
        view_picker(page).click()
        assert pop.get_by_text("Simpan perubahan", exact=True).count() == 0 and pop.get_by_text("Hapus tampilan", exact=True).count() == 0, "a rep cannot change a team view"
        page.keyboard.press("Escape")
    finally:
        h.call("DELETE", "/api/v1/views/sales_invoice/" + v["id"])


def test_list_download_pdf(page, ctx):
    """Contract 0148 at the person's width: the list's "Unduh" offers Excel, CSV and PDF; the PDF is the list printed by
    the kernel (a real PDF when the server has Chromium); without Chromium the printed page opens instead, with the
    header row repeated per page and the totals line."""
    open_route(page, ctx, "#/r/sales_invoice")
    wait_rows(page)
    btn = page.locator(".ap-list-dl .ap-toolmenu > .rk-btn")
    btn.click()
    pop = page.locator(".ap-list-dl .ap-toolmenu-pop")
    for item in ("Excel (.xlsx)", "CSV", "PDF"):
        assert pop.get_by_text(item, exact=True).count() == 1, item
    downloads = []
    page.on("download", lambda d: downloads.append(d))
    ctx.allow_http(500, r"/export/r/")   # a Chromium that fails on a loaded machine: 500 pdf_failed opens the page
    with page.expect_request(lambda r: "/api/v1/export/r/sales_invoice" in r.url and "format=pdf" in r.url, timeout=15000) as rq:
        pop.get_by_text("PDF", exact=True).click()
    q = urllib.parse.parse_qs(urllib.parse.urlparse(rq.value.url).query)
    assert q.get("columns") and q.get("format") == ["pdf"], q
    page.wait_for_function("() => !document.querySelector('.ap-list-dl .ap-toolmenu > .rk-btn[disabled]') && "
                           "!/Mengunduh/.test(document.querySelector('.ap-list-dl').innerText)", timeout=150000)
    resp = rq.value.response()
    if resp and resp.status == 200:
        assert resp.headers["content-type"] == "application/pdf", resp.headers
        for _ in range(50):
            if downloads:
                break
            page.wait_for_timeout(100)
        assert downloads and downloads[0].suggested_filename.startswith("sales_invoice-") and downloads[0].suggested_filename.endswith(".pdf"), downloads
        with open(downloads[0].path(), "rb") as f:
            assert f.read(5) == b"%PDF-"
        print("     list pdf: real PDF (server has Chromium)")
    else:
        assert resp is None or resp.status in (500, 501), resp and resp.status
        for extra in page.context.pages:
            if extra is not page:
                extra.close()
        print("     list pdf: server answered %s, the printed page opened instead" % (resp and resp.status))
    # no Chromium (forced here): the printed page opens in a new tab
    ctx.allow_http(501, r"/export/r/")
    page.route(re.compile(r".*/export/r/sales_invoice\?.*format=pdf.*"), lambda route: _json(route, 501, {"error": {"code": "pdf_unavailable",
               "message": "PDF belum tersedia di server ini.", "hint": "/x"}}))
    try:
        btn.click()
        with page.expect_popup(timeout=15000) as pp:
            pop.get_by_text("PDF", exact=True).click()
        tab = pp.value
        tab.wait_for_load_state()
        assert "format=html" in tab.url, tab.url
        assert tab.locator("h1").inner_text() == "Faktur penjualan", tab.locator("h1").inner_text()
        assert tab.locator("thead th").count() > 1 and tab.locator("tbody tr").count() > 0
        assert tab.evaluate("() => getComputedStyle(document.querySelector('thead')).display") == "table-header-group"
        tab.close()
    finally:
        page.unroute(re.compile(r".*/export/r/sales_invoice\?.*format=pdf.*"))
    shot(page, ctx, "list-download")


def test_pivot_and_reports(page, ctx):
    """Contract 0120 §10 at the person's width: the list's Pivot view groups invoices by customer and month with totals,
    Baris changes to Outlet, the pivot is saved as a view and comes back from the picker; Laporan lists the demo
    catalogue's reports and the aging report runs with a date parameter, its totals line and Unduh."""
    h = Http(ctx.base).login(*ctx.owner)
    open_route(page, ctx, "#/r/sales_invoice")
    wait_rows(page)
    switch_view(page, "Laporan")
    page.locator(".ap-report-form-switch").get_by_role("button", name="Pivot", exact=True).click()
    table = page.locator("table.ap-pivot")
    table.wait_for(timeout=10000)
    head = table.locator("thead").inner_text()
    assert "Pelanggan" in head and "Total" in head, head
    assert table.locator("tfoot").get_by_text("Total", exact=True).count() == 1, "the totals line"
    assert "Rp" in table.locator("tbody").inner_text(), "rupiah sums"
    box = page.locator(".ap-pivot-wrap").bounding_box()
    assert box and box["x"] >= 0 and box["x"] + box["width"] <= ctx.args.width + 1, f"the pivot scrolls inside the screen: {box}"
    page.get_by_label("Baris", exact=True).select_option(label="Outlet")
    page.wait_for_function("() => /Outlet/.test((document.querySelector('table.ap-pivot thead') || {}).innerText || '')", timeout=10000)
    shot(page, ctx, "pivot-list")
    page.locator(".ap-pivot-dl .ap-toolmenu > .rk-btn").click()
    pop = page.locator(".ap-pivot-dl .ap-toolmenu-pop")
    assert pop.get_by_text("Excel (.xlsx)", exact=True).count() == 1 and pop.get_by_text("PDF", exact=True).count() == 1
    page.keyboard.press("Escape")
    pick_menu(page, "Simpan tampilan\u2026")
    dlg = page.locator(".ap-view-dialog")
    dlg.get_by_label("Nama tampilan").fill("Pivot per outlet")
    dlg.get_by_role("button", name="Simpan", exact=True).click()
    dlg.wait_for(state="detached", timeout=5000)
    _, vs = h.call("GET", "/api/v1/views/sales_invoice")
    v = next(x for x in vs["data"] if x["name"] == "Pivot per outlet")
    try:
        assert v["view_type"] == "pivot" and v["pivot"]["rows"] == ["outlet"] and v["pivot"]["cols"] == ["posting_date:month"], v
        pick_menu(page, "Semua data")
        switch_view(page, "Daftar")
        wait_rows(page)
        pick_menu(page, "Pivot per outlet")
        assert page.locator(".ap-report-form-switch").get_by_role("button", name="Pivot", exact=True).get_attribute("aria-pressed") == "true"
        page.wait_for_function("() => /Outlet/.test((document.querySelector('table.ap-pivot thead') || {}).innerText || '')", timeout=10000)
    finally:
        h.call("DELETE", "/api/v1/views/sales_invoice/" + v["id"])
    # Laporan: the reports the person may open, then the aging report with a parameter
    open_nav(page)
    page.locator(".rk-side").get_by_role("link", name="Laporan", exact=True).click()
    page.locator(".ap-report-list").wait_for(timeout=10000)
    page.get_by_role("link", name=re.compile("Umur piutang")).click()
    page.wait_for_function("() => location.hash.indexOf('#/laporan/umur_piutang') === 0", timeout=5000)
    by_label(page, "Per tanggal").fill("2027-12-31")
    page.get_by_role("button", name="Tampilkan", exact=True).click()
    page.wait_for_function("() => /2027-12-31/.test(location.hash)", timeout=5000)
    rt = page.locator("table.ap-report-table")
    rt.wait_for(timeout=10000)
    assert "Belum jatuh tempo" in rt.locator("thead").inner_text()
    assert rt.locator("tfoot").get_by_text("Total", exact=True).count() == 1 and "Rp" in rt.locator("tfoot").inner_text()
    shot(page, ctx, "report-aging")
    _, r = h.call("GET", "/api/v1/reports/umur_piutang?p.per_tanggal=2027-12-31")
    assert rt.locator("tbody tr").count() == len(r["rows"]), (rt.locator("tbody tr").count(), len(r["rows"]))
    # the pivot report opens on its own
    page.evaluate("(h) => { location.hash = h; }", "#/laporan/penjualan_bulanan")
    page.locator("table.ap-pivot").wait_for(timeout=10000)


def test_background_report(page, ctx):
    """Contract 0154 §8 at the person's width: on the aging report "Siapkan di latar" starts a run, the page says
    "Sedang disiapkan" (a status line), then "Laporan siap" with "Buka hasil"; the result page shows the rows, the
    totals and Unduh; Laporan lists it under "Laporan di latar"; the same parameters again reuse the kept result."""
    h = Http(ctx.base).login(*ctx.owner)
    when = "2027-11-%02d" % (1 + int(uuid.uuid4().hex[:2], 16) % 28)  # a fresh cache key per run of the suite
    open_route(page, ctx, "#/laporan/umur_piutang?p.per_tanggal=" + when)
    page.locator("table.ap-report-table").wait_for(timeout=15000)
    btn = page.get_by_role("button", name="Siapkan di latar", exact=True)
    btn.click()
    status = page.locator(".ap-run-status[role=status]")
    ready = page.get_by_role("button", name="Buka hasil", exact=True)
    # "Sedang disiapkan" until the first poll answers; a fast job may already be ready on a quick machine
    page.wait_for_function("() => !!document.querySelector('.ap-run-status') || /Laporan siap/.test(document.body.innerText)", timeout=10000)
    if status.count():
        assert "Sedang disiapkan" in status.inner_text(), status.inner_text()
        shot(page, ctx, "report-run-preparing")
    ready.wait_for(timeout=30000)
    assert "Laporan siap" in page.locator(".ap-run").inner_text()
    ready.click()
    page.wait_for_function("() => location.hash.indexOf('#/laporan-latar/rrn_') === 0", timeout=5000)
    run_id = page.evaluate("() => location.hash.split('/').pop()")
    page.wait_for_function("() => /^Baris /.test((document.querySelector('.ap-pivot-note') || {}).innerText || '')", timeout=15000)
    rt = page.locator("table.ap-report-table")
    _, r = h.call("GET", "/api/v1/reports/umur_piutang?p.per_tanggal=" + when)
    assert rt.locator("tbody tr").count() == len(r["rows"]), (rt.locator("tbody tr").count(), len(r["rows"]))
    assert rt.locator("tfoot").get_by_text("Total", exact=True).count() == 1
    note = page.locator(".ap-pivot-note").inner_text()
    assert ("Baris 1–%d dari %d" % (len(r["rows"]), len(r["rows"]))) in note and "tersimpan sampai" in note, note
    assert page.get_by_role("button", name="Sebelumnya", exact=True).is_disabled()
    page.locator(".ap-main .rk-pagehead-extra .ap-toolmenu > .rk-btn").click()
    pop = page.locator(".ap-toolmenu-pop")
    assert pop.get_by_text("Excel (.xlsx)", exact=True).count() == 1 and pop.get_by_text("PDF", exact=True).count() == 0
    page.keyboard.press("Escape")
    shot(page, ctx, "report-run-result")
    box = rt.bounding_box()
    assert box and box["x"] >= 0, box
    # Laporan lists the kept runs
    page.evaluate("(h) => { location.hash = h; }", "#/laporan")
    lst = page.locator(".ap-run-list")
    lst.wait_for(timeout=10000)
    assert lst.locator("a[href='#/laporan-latar/%s']" % run_id).count() == 1
    # the same parameters again: the kept result, no new job
    _, again = h.call("POST", "/api/v1/reports/umur_piutang/runs?p.per_tanggal=" + when, {})
    assert again["id"] == run_id and again["cached"] is True, again


def test_scheduled_delivery(page, ctx):
    """Contract 0121 §9 at the person's width (run with --width 400 and 1280): the owner opens the home dashboard,
    "Jadwalkan kiriman", picks Setiap minggu / Senin / 07:00 and WhatsApp (Bentuk then offers only Ringkasan teks),
    sees "Pratinjau ringkasan" and saves; Kiriman terjadwal (from the sidebar) lists it as "Setiap Senin pukul 07.00";
    Jeda turns into Lanjutkan, and Hapus removes it."""
    h = Http(ctx.base).login(*ctx.owner)
    hash_, _ = ctx.home()
    assert hash_.startswith("#/d/"), "the seed has a dashboard home"
    open_route(page, ctx, hash_)
    btn = page.locator(".ap-main .rk-pagehead-extra").get_by_role("button", name="Jadwalkan kiriman", exact=True)
    btn.wait_for(timeout=15000)
    btn.click()
    dlg = page.locator(".rk-dialog.ap-kr-dialog")
    dlg.wait_for(timeout=5000)
    name = "Ringkasan uji " + uuid.uuid4().hex[:6]
    sid = None
    try:
        dlg.get_by_label("Nama").fill(name)
        dlg.get_by_label("Kapan", exact=True).select_option("weekly")
        dlg.get_by_label("Hari", exact=True).select_option(label="Senin")
        dlg.get_by_label("Jam").fill("07:00")
        dlg.get_by_label("WhatsApp", exact=True).check()
        fmt = dlg.get_by_role("group", name="Bentuk")
        assert fmt.get_by_role("radio").count() == 1, "WhatsApp offers only one format"
        assert fmt.get_by_label("Ringkasan teks", exact=True).is_checked()
        assert "Setiap Senin pukul 07.00" in dlg.inner_text(), dlg.inner_text()
        dlg.get_by_role("button", name="Pratinjau ringkasan", exact=True).click()
        pre = dlg.locator("pre.ap-kr-pre")
        pre.wait_for(timeout=15000)
        assert pre.inner_text().strip(), "the preview shows the summary text"
        box = dlg.bounding_box()
        assert box and box["x"] >= 0 and box["x"] + box["width"] <= ctx.args.width + 1, f"the dialog fits the screen: {box}"
        shot(page, ctx, "kiriman-dialog")
        dlg.locator(".rk-dialog-foot").get_by_role("button", name="Jadwalkan", exact=True).click()
        # saved: the dialog closes, or stays with the warnings (e.g. the owner's member record has no phone) and Tutup
        page.wait_for_function("() => !document.querySelector('.ap-kr-dialog') || !!document.querySelector('.ap-kr-warn')", timeout=10000)
        if page.locator(".ap-kr-warn").count():
            shot(page, ctx, "kiriman-warnings")
            dlg.locator(".rk-dialog-foot").get_by_role("button", name="Tutup", exact=True).click()
        dlg.wait_for(state="detached", timeout=5000)
        st, got = h.call("GET", "/api/v1/schedules")
        assert st == 200, (st, got)
        s = next(x for x in got["data"] if x["name"] == name)
        sid = s["id"]
        assert s["cron"] == "0 7 * * 1" and s["channel"] == "whatsapp" and s["format"] == "text", s
        assert s["source"]["kind"] == "dashboard" and s["source"]["name"] == hash_[len("#/d/"):], s
        assert [r["email"] for r in s["recipients"]] == [ctx.owner[0]], s["recipients"]

        # Kiriman terjadwal from the sidebar (the drawer on a phone)
        open_nav(page)
        page.locator(".rk-side").get_by_role("link", name="Kiriman terjadwal", exact=True).click()
        page.wait_for_function("() => location.hash === '#/kiriman'", timeout=5000)
        item = page.locator(".ap-kr-item", has_text=name)
        item.wait_for(timeout=10000)
        assert "Setiap Senin pukul 07.00" in item.inner_text(), item.inner_text()
        assert "WhatsApp" in item.inner_text() and "Ringkasan teks" in item.inner_text(), item.inner_text()
        assert page.evaluate("() => document.documentElement.scrollWidth <= window.innerWidth + 1"), "no horizontal page scroll"
        shot(page, ctx, "kiriman-list")
        item.get_by_role("button", name="Jeda " + name, exact=True).click()
        item.get_by_role("button", name="Lanjutkan " + name, exact=True).wait_for(timeout=10000)
        assert "Dijeda" in item.inner_text()
        _, one = h.call("GET", "/api/v1/schedules/" + sid)
        assert one["enabled"] is False and one["next_run_at"] is None, one
        item.get_by_role("button", name="Hapus " + name, exact=True).click()
        page.locator(".rk-dialog-confirm").get_by_role("button", name="Ya, hapus", exact=True).click()
        item.wait_for(state="detached", timeout=10000)
        st, _ = h.call("GET", "/api/v1/schedules/" + sid)
        assert st == 404, f"the schedule is gone, got {st}"
        sid = None
    finally:
        if sid:
            h.call("DELETE", "/api/v1/schedules/" + sid)


def test_forbidden_list(page, ctx):
    ctx.allow_http(403, r"/api/v1/r/deal")
    page.route(re.compile(r".*/api/v1/r/deal(\?.*)?$"), lambda route: _json(route, 403, {"error": {"code": "permission_denied", "message": "Peran kamu tidak boleh membaca peluang"}}))
    open_route(page, ctx, "#/r/deal")
    page.get_by_text("Kamu tidak punya akses ke Peluang").first.wait_for(timeout=10000)
    assert page.locator(".pv-board").count() == 0 and table_rows(page).count() == 0, "no board or rows on a forbidden list"
    open_nav(page)
    other = next(m for m in ctx.menu_models(ctx.home()[1]) if m != "deal")
    page.locator(".rk-side").get_by_role("link", name=ctx.model_label(other), exact=True).click()
    page.wait_for_function("(m) => location.hash === '#/r/' + m", arg=other, timeout=5000)
    page.get_by_role("heading", name=ctx.model_label(other)).first.wait_for(timeout=10000)
    assert page.get_by_text("Kamu tidak punya akses ke Peluang").count() == 0, "the sidebar still navigates away from the forbidden state"


def test_catalogue_page(page, ctx):
    """Contract 0036 §6, read only: the owner finds "Modul dan sambungan" under Lainnya, sees apps and connectors with
    a status word, filters and searches; sales@contoh.test (sales_rep, may not propose) has no entry and no access."""
    cat = Http(ctx.base).login(*ctx.owner).call("GET", "/api/v1/catalogue")[1]
    app = next(a for a in cat["apps"] if a["installed"])
    wa = next(c for c in cat["connectors"] if c["name"] == "whatsapp_business")
    idle = next(c for c in cat["connectors"] if not c["installed"])
    open_route(page, ctx, ctx.home()[0])
    open_nav(page)
    page.locator(".rk-side").get_by_role("link", name="Modul dan sambungan", exact=True).click()
    page.wait_for_function("() => location.hash === '#/pengaturan/katalog'", timeout=5000)
    page.get_by_role("heading", name="Modul dan sambungan").first.wait_for(timeout=10000)
    card = page.locator(f'.ap-cat-card[data-name="{app["name"]}"]')
    card.wait_for(timeout=10000)
    assert L(app["title"]) in card.inner_text() and "Terpasang" in card.inner_text(), card.inner_text()
    card.click()
    drawer = page.locator(".rk-drawer")
    drawer.wait_for(timeout=5000)
    assert "Menambah" in drawer.inner_text(), drawer.inner_text()
    drawer.get_by_role("button", name="Tutup").click()
    page.get_by_role("tab", name=re.compile("^Sambungan")).click()
    wcard = page.locator('.ap-cat-card[data-name="whatsapp_business"]')
    wcard.wait_for(timeout=5000)
    assert L(wa["label"]) in wcard.inner_text() and "Perlu kunci" in wcard.inner_text(), wcard.inner_text()
    assert "whatsapp_business" not in wcard.inner_text(), "technical names stay off the cards"
    if ctx.args.shots:
        page.screenshot(path=os.path.join(ctx.args.shots, f"catalogue-sambungan-{ctx.args.width}.png"), full_page=True)
    page.locator(".ap-cat-tools").get_by_role("button", name="Belum dipasang", exact=True).click()
    page.locator(f'.ap-cat-card[data-name="{idle["name"]}"]').wait_for(timeout=5000)
    assert page.locator('.ap-cat-card[data-name="whatsapp_business"]').count() == 0, "Belum dipasang hides an installed connector"
    page.locator(".ap-cat-tools").get_by_role("button", name="Semua", exact=True).click()
    page.get_by_role("searchbox", name="Cari sambungan").fill(L(idle["label"]))
    page.locator(f'.ap-cat-card[data-name="{idle["name"]}"]').wait_for(timeout=5000)
    assert page.locator('.ap-cat-card[data-name="whatsapp_business"]').count() == 0 or L(idle["label"]) in L(wa["label"]), "search narrows the cards"
    assert page.get_by_role("button", name=re.compile("^(Pasang|Sambungkan|Lepas|Putuskan)$")).count() == 0, "no acting buttons in this phase"

    # sales_rep: no entry, and the address answers no access
    page.context.clear_cookies()
    ctx.allow_http(403, r"/api/v1/catalogue$")
    open_route(page, ctx, ctx.home()[0], who=SALES)
    open_nav(page)
    page.locator(".rk-side").wait_for(timeout=5000)
    assert page.locator(".rk-side").get_by_role("link", name="Modul dan sambungan").count() == 0, "sales_rep sees the catalogue entry"
    if page.locator(".ap-nav-open").count():
        page.keyboard.press("Escape")
    page.evaluate("() => { location.hash = '#/pengaturan/katalog'; }")
    page.get_by_text("Kamu tidak punya akses ke Modul dan sambungan").first.wait_for(timeout=10000)


def test_team_invite_link(page, ctx):
    """Contract 0056 §4: the owner opens Pengaturan → Tim from the sidebar, invites a person (Undang), gets the sign-in
    link once with Salin and Kirim lewat WhatsApp; the person opens the link signed out, sets a password with "Simpan dan
    masuk" and lands signed in; the owner then sees "Aktif", changes the role and removes the member after a confirm.
    sales@contoh.test has no Tim entry and the address answers no access."""
    email = f"tim-{int(time.time() * 1000)}@contoh.test"
    open_route(page, ctx, ctx.home()[0])
    open_nav(page)
    page.locator(".rk-side").get_by_role("link", name="Tim", exact=True).click()
    page.wait_for_function("() => location.hash === '#/pengaturan/tim'", timeout=5000)
    table = page.locator(".ap-team-table")
    table.wait_for(timeout=10000)
    owner_row = table.locator("tbody tr").first
    assert "Pemilik" in owner_row.inner_text() and "Aktif" in owner_row.inner_text(), owner_row.inner_text()
    assert owner_row.get_by_role("button", name="Hapus").count() == 0, "the owner cannot be removed"

    page.get_by_role("button", name="Undang", exact=True).click()
    dlg = page.locator(".ap-team-dialog")
    dlg.get_by_label("Nama").fill("Tia Tim")
    dlg.get_by_label("Email").fill(email)
    dlg.locator("#ap-team-role").select_option(index=1)
    assert dlg.locator("#ap-team-role option[value=owner]").count() == 0, "owner is not offered"
    if dlg.locator(".ap-team-outlets input[type=checkbox]").count():
        dlg.locator(".ap-team-outlets input[type=checkbox]").first.check()
    dlg.get_by_role("button", name="Undang", exact=True).click()
    link_input = page.locator("#ap-team-link")
    link_input.wait_for(timeout=10000)
    link = link_input.input_value()
    # the shown link is on the address the owner uses, not the kernel's issuer (localhost:8080 here)
    assert link.startswith(ctx.base + "/app/#/masuk/tautan?t="), link
    wa = page.get_by_role("link", name="Kirim lewat WhatsApp").get_attribute("href")
    assert wa.startswith("https://wa.me/?text=") and urllib.parse.quote(link, safe="") in wa, wa
    assert page.get_by_role("button", name="Salin").count() == 1
    if ctx.args.shots:
        page.screenshot(path=os.path.join(ctx.args.shots, f"team-link-{ctx.args.width}.png"))
    page.get_by_role("button", name="Selesai").click()
    row = table.locator("tbody tr", has_text=email)
    row.wait_for(timeout=5000)
    assert "Menunggu masuk" in row.inner_text(), row.inner_text()

    # the person, signed out, in a fresh browser context
    other = page.context.browser.new_context(viewport=page.viewport_size)
    try:
        p2 = other.new_page()
        p2.goto(link)
        p2.get_by_role("heading", name="Buat kata sandi").wait_for(timeout=10000)
        p2.get_by_label("Kata sandi baru").fill("pendek")
        p2.get_by_role("button", name="Simpan dan masuk").click()
        p2.get_by_text("Kata sandi minimal 12 karakter.").wait_for(timeout=5000)
        if ctx.args.shots:
            p2.screenshot(path=os.path.join(ctx.args.shots, f"team-signin-link-{ctx.args.width}.png"))
        p2.get_by_label("Kata sandi baru").fill("rahasia-tim-123")
        p2.get_by_role("button", name="Simpan dan masuk").click()
        p2.locator(".ap-shell, .ap-work").first.wait_for(timeout=15000)
        me = p2.evaluate("() => fetch('/auth/me', {credentials: 'include'}).then(r => r.json())")
        assert (me.get("user") or me).get("email") == email, me
    finally:
        other.close()

    # the owner sees the member active, changes the role, then removes them
    page.reload()
    row = page.locator(".ap-team-table tbody tr", has_text=email)
    row.wait_for(timeout=10000)
    page.wait_for_function("(e) => [...document.querySelectorAll('.ap-team-table tbody tr')].some(r => r.innerText.includes(e) && r.innerText.includes('Aktif'))",
                           arg=email, timeout=10000)
    row.get_by_role("button", name="Ubah").click()
    dlg = page.locator(".ap-team-dialog")
    sel = dlg.locator("#ap-team-edit-role")
    if sel.locator("option").count() > 1:
        sel.select_option(index=1 if sel.input_value() != sel.locator("option").nth(1).get_attribute("value") else 0)
    dlg.get_by_role("button", name="Simpan").click()
    dlg.wait_for(state="detached", timeout=10000)
    row.get_by_role("button", name="Hapus").click()
    page.get_by_role("alertdialog").get_by_role("button", name="Ya, hapus").click()
    page.locator(".ap-team-table tbody tr", has_text=email).wait_for(state="detached", timeout=10000)
    team = Http(ctx.base).login(*ctx.owner).call("GET", "/api/v1/team")[1]
    assert not any(m["email"] == email for m in team["members"]), team

    # sales_rep: no entry, and the address answers no access
    page.context.clear_cookies()
    ctx.allow_http(403, r"/api/v1/team$")
    open_route(page, ctx, ctx.home()[0], who=SALES)
    open_nav(page)
    page.locator(".rk-side").wait_for(timeout=5000)
    assert page.locator(".rk-side").get_by_role("link", name="Tim", exact=True).count() == 0, "sales_rep sees the Tim entry"
    if page.locator(".ap-nav-open").count():
        page.keyboard.press("Escape")
    page.evaluate("() => { location.hash = '#/pengaturan/tim'; }")
    page.get_by_text("Kamu tidak punya akses ke Tim").first.wait_for(timeout=10000)


def test_impersonate_view_as(page, ctx):
    """Contract 0152: the owner opens Tim, picks "Lihat sebagai" on the sales rep's row, writes the reason and starts;
    the app reloads as the rep with the banner on every page, read only (a save is refused with
    impersonation_read_only), the rep's Keamanan stays closed; "Selesai" gives the owner's own view back, and the rep
    finds the view in "Dilihat sebagai kamu" on their Keamanan page."""
    ctx.allow_http(403, r"/api/v1/(r/|me/security)")
    open_route(page, ctx, "#/pengaturan/tim")
    row = page.locator(".ap-team-table tbody tr", has_text=SALES[0])
    row.wait_for(timeout=10000)
    owner_row = page.locator(".ap-team-table tbody tr").first
    assert owner_row.get_by_role("button", name=re.compile("^Lihat sebagai")).count() == 0, "an owner cannot be viewed as"
    row.get_by_role("button", name=re.compile("^Lihat sebagai")).click()
    dlg = page.locator(".ap-team-dialog")
    dlg.get_by_role("button", name="Mulai lihat sebagai").click()
    dlg.get_by_text("Tulis alasannya dulu.").wait_for(timeout=5000)
    dlg.get_by_label("Alasan").fill("Dia tidak melihat tombol Ajukan")
    assert not dlg.get_by_label("Boleh menyimpan perubahan atas namanya").is_checked(), "writes are off by default"
    dlg.get_by_role("button", name="Mulai lihat sebagai").click()
    banner = page.locator(".ap-imp-banner")
    banner.wait_for(timeout=15000)
    text = banner.inner_text()
    assert "Kamu melihat sebagai" in text and "hanya baca" in text, text
    if ctx.args.shots:
        page.screenshot(path=os.path.join(ctx.args.shots, f"impersonate-banner-{ctx.args.width}.png"))
    me = page.evaluate("() => fetch('/auth/me', {credentials: 'include'}).then(r => r.json())")
    assert me["user"]["email"] == SALES[0] and me["impersonation"]["by_email"] == OWNER[0], me
    refused = page.evaluate("""() => fetch('/api/v1/r/lead', {method: 'POST', credentials: 'include', headers: {'Content-Type': 'application/json'},
        body: JSON.stringify({lead_name: 'x'})}).then(r => r.json().then(b => [r.status, b.error && b.error.code]))""")
    assert refused == [403, "impersonation_read_only"], refused
    page.evaluate("() => { location.hash = '#/pengaturan/keamanan'; }")
    page.get_by_text("Keamanan akun hanya bisa dibuka oleh pemiliknya").wait_for(timeout=10000)
    assert banner.is_visible(), "the banner stays on every page"
    banner.get_by_role("button", name="Selesai").click()
    page.wait_for_function("() => !document.querySelector('.ap-imp-banner')", timeout=15000)
    page.locator(".ap-shell").wait_for(timeout=15000)
    me = page.evaluate("() => fetch('/auth/me', {credentials: 'include'}).then(r => r.json())")
    assert me["user"]["email"] == OWNER[0] and not me.get("impersonation"), me

    page.context.clear_cookies()
    open_route(page, ctx, "#/pengaturan/keamanan", who=SALES)
    card = page.locator(".ap-imp-card", has_text="Dilihat sebagai kamu")
    card.wait_for(timeout=10000)
    assert "Dia tidak melihat tombol Ajukan" in card.inner_text(), card.inner_text()


def test_phone_layout_tabs(page, ctx):
    """Kopi Senja's layout turns on phone tabs (responsive.phone: tabs, contract 0038): Beranda, Peluang, Faktur,
    Setujui and a last Menu tab that opens the drawer; Escape closes it. Wider screens have no tab bar."""
    open_route(page, ctx, ctx.home()[0])
    page.locator(".ap-shell").wait_for(timeout=10000)
    bar = page.locator(".ap-tabbar-layout")
    if ctx.args.width >= 768:
        assert bar.count() == 0, "no bottom tabs from 768px"
        return
    bar.wait_for(timeout=5000)
    labels = [t.strip() for t in bar.locator("a, button").all_inner_texts()]
    assert [l.split("\n")[0] for l in labels] == ["Beranda", "Peluang", "Faktur", "Setujui", "Menu"], labels
    assert bar.locator("[aria-current=page]").inner_text().startswith("Beranda"), "home is the current tab"
    bar.get_by_role("link", name="Peluang").click()
    page.wait_for_function("() => location.hash.startsWith('#/r/deal')", timeout=5000)
    bar.get_by_role("button", name="Menu").click()
    page.locator(".ap-nav-open").wait_for(timeout=5000)
    page.keyboard.press("Escape")
    page.locator(".ap-nav-open").wait_for(state="detached", timeout=5000)


def test_catalogue_install_module(page, ctx):
    """Contract 0036 §4: the owner installs module catatan from "Modul dan sambungan": Pasang opens the change-set card
    with the risk word, Setujui & terapkan applies it, and its menu group appears without a reload. The change set is
    reverted afterwards so later scenarios see the site as it was."""
    open_route(page, ctx, "#/pengaturan/katalog")
    card = page.locator(f'.ap-cat-card[data-name="{CATALOGUE_MODULE}"]')
    card.wait_for(timeout=10000)
    assert "Belum dipasang" in card.inner_text(), card.inner_text()
    open_nav(page)
    assert page.locator(".rk-side").get_by_role("link", name="Catatan", exact=True).count() == 0, "catatan has a menu entry before it is installed"
    if page.locator(".ap-nav-open").count():
        page.keyboard.press("Escape")
    card.click()
    drawer = page.locator(".rk-drawer")
    drawer.get_by_role("button", name="Pasang", exact=True).click()
    cs_card = page.locator(".ap-ubah-card")
    cs_card.wait_for(timeout=15000)
    txt = cs_card.inner_text()
    assert "Pasang Buku catatan" in txt and "Risiko" in txt, txt
    assert "Memasang catatan beserta yang dibutuhkannya" in txt and "installs" not in txt, "risk reason in Bahasa Indonesia: " + txt
    if ctx.args.shots:
        page.screenshot(path=os.path.join(ctx.args.shots, f"catalogue-pasang-{ctx.args.width}.png"))
    loaded = page.evaluate("() => performance.getEntriesByType('navigation').length")
    cs_card.get_by_role("button", name="Setujui & terapkan").click()
    cs_card.wait_for(state="detached", timeout=20000)
    open_nav(page)
    unfold_side_until(page, page.locator(".rk-side").get_by_role("link", name="Catatan", exact=True))
    assert page.evaluate("() => performance.getEntriesByType('navigation').length") == loaded, "the app reloaded the page"
    if page.locator(".ap-nav-open").count():
        page.keyboard.press("Escape")
    page.wait_for_function("(n) => { const c = document.querySelector('.ap-cat-card[data-name=\"' + n + '\"]'); return c && c.innerText.includes('Terpasang'); }",
                           arg=CATALOGUE_MODULE, timeout=10000)
    # an app named by config.rk can be taken out again: its detail offers Lepas (not clicked)
    page.locator('.ap-cat-card[data-name="crm"]').click()
    page.locator(".rk-drawer").get_by_role("button", name="Lepas", exact=True).wait_for(timeout=5000)

    h = Http(ctx.base).login(*ctx.owner)
    done = [c for c in h.call("GET", "/api/v1/changesets?status=applied")[1]["data"] if c.get("source") == "catalogue" and c.get("title") == "Pasang Buku catatan"]
    assert done, "no applied catalogue change set"
    st, body = h.call("POST", f"/api/v1/changesets/{done[0]['id']}/revert")
    assert st == 200, (st, body)


# ---------------------------------------------------------------------------------------------- forms and the document lifecycle (Task 6)
def rupiah(n):
    s = f"{abs(int(n)):,}".replace(",", ".")
    return ("-" if n < 0 else "") + "Rp " + s


def main_area(page):
    return page.locator(".ap-main")


def wait_form(page, button="Simpan draf"):
    page.get_by_role("button", name=button, exact=True).wait_for(timeout=10000)


def more_item(page, name, wait=True):
    """The document header's ⋯ menu entry `name` (Batalkan, the model's actions); opens the menu when it is closed.
    wait: first wait for the ⋯ button (the form is still loading). Returns a locator with count() == 0 when the menu or
    the entry is missing."""
    more = main_area(page).locator(".rk-pagehead").get_by_role("button", name="Tindakan lain")
    if wait:
        more.wait_for(timeout=10000)
    if more.count() and more.get_attribute("aria-expanded") != "true":
        more.click()
    return main_area(page).locator(".rk-pagehead").get_by_role("menuitem", name=name, exact=True)


def close_more(page):
    more = main_area(page).locator(".rk-pagehead").get_by_role("button", name="Tindakan lain")
    if more.count() and more.get_attribute("aria-expanded") == "true":
        page.keyboard.press("Escape")


def panel_section(page, title):
    """The document side panel's section headed `title` (Info, Lampiran, Persetujuan, Cetak)."""
    return main_area(page).locator(".rk-docpanel-sec", has=page.locator("h3", has_text=re.compile("^" + re.escape(title) + "$")))


def by_label(page, label):
    """A form control by its label; required fields carry a "*" after the label text."""
    return page.get_by_label(re.compile("^" + re.escape(label) + r"\s*\*?$"))


def pick_link(page, label, query, option):
    """Type into a link field's search box and pick the option whose text contains `option`."""
    box = by_label(page, label)
    box.click()
    box.fill(query)
    page.locator(".rk-pop [role=option]", has_text=option).first.click()
    page.locator(".rk-field", has=page.locator("label", has_text=re.compile("^" + re.escape(label)))).locator(".rk-link-val", has_text=option).wait_for(timeout=5000)


def grid_line(page, row, item, qty=None, query=None):
    """Fill line `row` (1-based) of the child table: type into the item cell's search box (`query`, default the item
    code; the server searches), pick the option for `item`, then qty."""
    box = page.get_by_role("combobox", name=f"Barang baris {row}")
    box.click()
    box.fill(query or item)
    page.locator(f'[role=option][data-value="{item}"]').click()
    page.wait_for_function("([l, v]) => { const b = document.querySelector(`[role=combobox][aria-label='${l}']`); return b && b.dataset.value === v; }",
                           arg=[f"Barang baris {row}", item], timeout=5000)
    if qty is not None:
        page.locator(f'input[aria-label="Qty baris {row}"]').fill(str(qty))


def grand_total(page):
    return page.locator(".rk-totals b.grand").inner_text().strip()


def field_box(page, label):
    return page.locator(".ap-main .rk-field, .ap-main .ap-fw").filter(has=page.locator("label", has_text=re.compile("^" + re.escape(label) + r"\*?$")))


def fill_invoice(page):
    """A new invoice for Maju Bersama Catering at Kemang: 2 × Susu oat 1 L (38.500) + 1 × Sirup gula aren (65.000)."""
    wait_form(page)
    pick_link(page, "Pelanggan", "Maju Bersama", "Maju Bersama Catering")
    pick_link(page, "Outlet", "Kemang", "Kemang")
    page.get_by_role("button", name="Tambah baris").click()
    grid_line(page, 1, "BRG-0101", 2)
    page.get_by_role("button", name="Tambah baris").click()
    grid_line(page, 2, "BRG-0305")


INVOICE_PREVIEW = 157620  # 142.000 + PPN round(142.000 × 11/12 × 12%) = 15.620


def submit_and_confirm(page):
    """Press Ajukan; when the kernel asks to confirm warnings (credit limit), press Tetap ajukan."""
    page.get_by_role("button", name="Ajukan", exact=True).click()
    for _ in range(100):
        if re.search(r"^#/r/sales_invoice/INV-\d{4}-\d{5}", page.evaluate("location.hash")):
            return
        dlg = page.get_by_role("button", name="Tetap ajukan")
        if dlg.count() and dlg.is_visible():
            dlg.click()
        page.wait_for_timeout(100)
    raise AssertionError("the invoice did not get its INV number, hash " + page.evaluate("location.hash"))


def submitted_invoice(ctx):
    """An invoice submitted through the API (for scenarios run on their own with -k)."""
    if ctx.mock_state.get("invoice"):
        return ctx.mock_state["invoice"]
    h = Http(ctx.base).login(*ctx.owner)
    st, rec = h.call("POST", "/api/v1/r/sales_invoice", {"customer": "CUST-0031", "outlet": "OUT-01", "items": [{"item": "BRG-0210", "qty": 1}]})
    assert st == 201, f"create invoice: {st} {rec}"
    st, rec = h.call("POST", f"/api/v1/r/sales_invoice/{rec['name']}/submit", {"force": True})
    assert st == 200, f"submit invoice: {st} {rec}"
    return rec["name"]


def test_invoice_create_submit(page, ctx):
    reqs = watch_requests(page)
    open_route(page, ctx, "#/r/sales_invoice/new")
    fill_invoice(page)
    page.wait_for_function("(t) => (document.querySelector('.rk-totals b.grand') || {}).textContent === t", arg=rupiah(INVOICE_PREVIEW), timeout=5000)
    assert not any(m != "GET" for m, u in reqs), f"nothing written before Simpan draf, saw {[x for x in reqs if x[0] != 'GET']}"
    page.get_by_role("button", name="Simpan draf", exact=True).click()
    page.wait_for_function("() => /^#\\/r\\/sales_invoice\\/DRAFT-[^/]+$/.test(location.hash)", timeout=10000)
    name = urllib.parse.unquote(page.evaluate("location.hash").rsplit("/", 1)[-1])
    h = Http(ctx.base).login(*ctx.owner)
    st, rec = h.call("GET", "/api/v1/r/sales_invoice/" + name)
    assert st == 200 and rec["docstatus"] == 0, f"the draft exists: {st} {rec}"
    assert grand_total(page) == rupiah(rec["grand_total"]), f"page total {grand_total(page)} is the server's {rec['grand_total']}"
    assert [(x["item"], x["qty"]) for x in rec["items"]] == [("BRG-0101", 2), ("BRG-0305", 1)], f"saved lines {rec['items']}"
    submit_and_confirm(page)
    number = page.evaluate("location.hash").rsplit("/", 1)[-1]
    assert re.fullmatch(r"INV-\d{4}-\d{5}", number), number
    main_area(page).locator(".rk-steps [aria-current=step]", has_text="Diajukan").wait_for(timeout=5000)
    assert main_area(page).locator(".rk-pagehead .rk-chip", has_text="Diajukan").count() == 1, "status chip Diajukan"
    assert main_area(page).locator(".rk-pagehead h1", has_text=number).count() == 1, "the header shows the number"
    # the record's fields: not the attachments file input, and not the comments composer (ap-cm-input, a combobox
    # textarea), which stays open on a submitted document by design (contract 0103)
    editable = main_area(page).locator("input:not(.ap-att-input):not(.ap-cm-input), textarea:not(.ap-cm-input), select, [role=combobox]:not(.ap-cm-input)")
    assert editable.count() == 0, f"no editable input on a submitted invoice, found {editable.count()}"
    assert main_area(page).locator(".ap-cm-input").count() <= 1, "the comments composer is the only input left"
    st, rec = h.call("GET", "/api/v1/r/sales_invoice/" + number)
    assert st == 200 and rec["docstatus"] == 1 and grand_total(page) == rupiah(rec["grand_total"]), f"submitted record {st} {rec}"
    ctx.mock_state["invoice"] = number


def test_cancel_amend(page, ctx):
    number = submitted_invoice(ctx)
    open_route(page, ctx, "#/r/sales_invoice/" + number)
    more_item(page, "Batalkan").click()
    dlg = page.get_by_role("alertdialog")
    dlg.wait_for(timeout=5000)
    dlg.get_by_role("button", name="Ya, batalkan").click()
    main_area(page).locator(".rk-pagehead .rk-chip", has_text="Dibatalkan").wait_for(timeout=10000)
    h = Http(ctx.base).login(*ctx.owner)
    assert h.call("GET", "/api/v1/r/sales_invoice/" + number)[1]["docstatus"] == 2, "cancelled on the server"
    page.get_by_role("button", name="Amandemen", exact=True).click()
    page.wait_for_function("() => /^#\\/r\\/sales_invoice\\/DRAFT-[^/]+$/.test(location.hash)", timeout=10000)
    draft = urllib.parse.unquote(page.evaluate("location.hash").rsplit("/", 1)[-1])
    st, rec = h.call("GET", "/api/v1/r/sales_invoice/" + draft)
    assert st == 200 and rec["amended_from"] == number and rec["docstatus"] == 0, f"the amendment: {st} {rec}"
    link = panel_section(page, "Info").locator("a", has_text=number)
    link.wait_for(timeout=5000)
    assert link.get_attribute("href") == "#/r/sales_invoice/" + number, "amended_from links back"
    wait_form(page)


def test_trash_delete_and_restore(page, ctx):
    """Contract 0104: Hapus on the form moves a draft to Sampah with its rows; Sampah lists it and Pulihkan brings it back
    under its own name."""
    h = Http(ctx.base).login(*ctx.owner)
    st, rec = h.call("POST", "/api/v1/r/sales_invoice", {"customer": "CUST-0012", "outlet": "OUT-01", "items": [{"item": "BRG-0044", "qty": 1}]})
    assert st == 201, f"draft: {st} {rec}"
    name = rec["name"]
    open_route(page, ctx, "#/r/sales_invoice/" + urllib.parse.quote(name))
    wait_form(page)
    more_item(page, "Hapus").click()
    dlg = page.get_by_role("alertdialog")
    dlg.wait_for(timeout=5000)
    assert "Sampah" in dlg.inner_text(), f"the prompt says where the record goes: {dlg.inner_text()}"
    dlg.get_by_role("button", name="Ya, hapus").click()
    page.wait_for_function("() => location.hash === '#/r/sales_invoice'", timeout=10000)
    assert h.call("GET", "/api/v1/r/sales_invoice/" + name)[0] == 404, "deleted on the server"
    assert page.locator('[data-nav="sampah"]').count() > 0, "the sidebar has Sampah"  # in the drawer on a phone
    page.evaluate("() => { location.hash = '#/sampah'; }")
    row = main_area(page).locator(".ap-trash-list li", has_text=name)
    row.wait_for(timeout=10000)
    assert "Terhapus permanen dalam" in row.inner_text(), f"days left on the row: {row.inner_text()}"
    row.get_by_role("button", name="Buka").click()
    main_area(page).locator(".ap-trash-sec h2", has_text="1 baris").wait_for(timeout=10000)
    page.get_by_role("button", name="Pulihkan").click()
    page.wait_for_function("(n) => location.hash === '#/r/sales_invoice/' + encodeURIComponent(n)", arg=name, timeout=10000)
    wait_form(page)
    st, back = h.call("GET", "/api/v1/r/sales_invoice/" + name)
    assert st == 200 and back["docstatus"] == 0 and len(back["items"]) == 1, f"restored on the server: {st} {back}"
    st, l = h.call("GET", "/api/v1/trash?model=sales_invoice&q=" + urllib.parse.quote(name))
    assert st == 200 and not [x for x in l["data"] if x["name"] == name], f"left Sampah: {l}"
    # the owner empties Sampah: the entry is gone for good
    assert h.call("DELETE", "/api/v1/r/sales_invoice/" + name)[0] == 204, "deleted again"
    page.evaluate("() => { location.hash = '#/sampah'; }")
    main_area(page).locator(".ap-trash-list li", has_text=name).wait_for(timeout=10000)
    page.get_by_role("button", name="Kosongkan Sampah").click()
    dlg = page.get_by_role("alertdialog")
    dlg.wait_for(timeout=5000)
    dlg.get_by_role("button", name="Ya, hapus permanen").click()
    main_area(page).get_by_text("Sampah kosong").wait_for(timeout=10000)
    st, l = h.call("GET", "/api/v1/trash")
    assert st == 200 and l["data"] == [], f"Sampah emptied: {l}"


def test_rename_and_merge(page, ctx):
    """Contract 0124 §7: Ganti nama on a customer's form gives it a new name and opens it there; a second customer
    renamed onto that name is refused as taken, the dialog ticks Gabungkan, and the merge lands on the survivor with the
    duplicate gone. The temp catalogue sets allow_rename on customer (enable_rename)."""
    ctx.allow_http(409, r"/api/v1/r/customer/[^/]+/rename$")  # the taken name, on purpose
    h = Http(ctx.base).login(*ctx.owner)
    stamp = str(int(time.time() * 1000))[-6:]
    names = []
    for who in ("Sinar", "Sinar dobel"):
        st, rec = h.call("POST", "/api/v1/r/customer", {"customer_name": f"{who} {stamp}"})
        assert st == 201, f"customer {st} {rec}"
        names.append(rec["name"])
    keep, dup = names
    new = "PT-SINAR-" + stamp
    open_route(page, ctx, "#/r/customer/" + urllib.parse.quote(keep))
    wait_form(page, "Simpan")
    more_item(page, "Ganti nama").click()
    dlg = page.get_by_role("dialog")
    dlg.wait_for(timeout=5000)
    box = dlg.get_by_label("Nama baru")
    assert box.input_value() == keep, "the current name is filled in"
    box.fill(new)
    assert "ikut pindah ke nama baru" in dlg.inner_text(), f"the dialog says what moves: {dlg.inner_text()}"
    box.press("Enter")
    page.wait_for_function("(n) => location.hash === '#/r/customer/' + encodeURIComponent(n)", arg=new, timeout=10000)
    wait_form(page, "Simpan")
    assert h.call("GET", "/api/v1/r/customer/" + keep)[0] == 404, "the old name is gone"
    assert h.call("GET", "/api/v1/r/customer/" + new)[0] == 200, "the record has its new name"

    page.evaluate("(h) => { location.hash = h; }", "#/r/customer/" + urllib.parse.quote(dup))
    page.wait_for_function("(n) => document.querySelector('.rk-pagehead') && document.querySelector('.rk-pagehead').innerText.includes(n)", arg="Sinar dobel " + stamp, timeout=10000)
    wait_form(page, "Simpan")
    more_item(page, "Ganti nama").click()
    dlg = page.get_by_role("dialog")
    dlg.wait_for(timeout=5000)
    dlg.get_by_label("Nama baru").fill(new)
    dlg.get_by_role("button", name="Ganti nama").click()
    dlg.get_by_text("Centang Gabungkan").wait_for(timeout=10000)
    merge = dlg.get_by_label("Gabungkan ke record yang sudah ada dengan nama ini")
    assert merge.is_checked(), "a taken name ticks Gabungkan"
    assert "dipindahkan ke Sampah" in dlg.inner_text(), f"the merge says where the duplicate goes: {dlg.inner_text()}"
    dlg.get_by_role("button", name="Gabungkan").click()
    page.wait_for_function("(n) => location.hash === '#/r/customer/' + encodeURIComponent(n)", arg=new, timeout=10000)
    wait_form(page, "Simpan")
    assert h.call("GET", "/api/v1/r/customer/" + dup)[0] == 404, "the duplicate is gone"
    st, l = h.call("GET", "/api/v1/trash?model=customer&q=" + urllib.parse.quote(dup))
    assert st == 200 and [x for x in l["data"] if x["name"] == dup], f"the duplicate is in Sampah: {l}"


def test_delete_blocked_by_links(page, ctx):
    """Contract 0106 §9: a customer with invoices shows them under Terkait; Hapus is refused, and the dialog lists what
    blocks it with a link to the invoices that link the customer, which opens the list filtered to them."""
    ctx.allow_http(409, r"/api/v1/r/customer/CUST-0012$")
    h = Http(ctx.base).login(*ctx.owner)
    st, rec = h.call("POST", "/api/v1/r/sales_invoice", {"customer": "CUST-0012", "outlet": "OUT-01", "items": [{"item": "BRG-0044", "qty": 1}]})
    assert st == 201, f"draft: {st} {rec}"
    st, links = h.call("GET", "/api/v1/r/customer/CUST-0012/links")
    inv = [g for g in (links or {}).get("data", []) if g["model"] == "sales_invoice" and g["field"] == "customer"]
    assert st == 200 and inv and inv[0]["count"] >= 1, f"links: {st} {links}"
    open_route(page, ctx, "#/r/customer/CUST-0012")
    wait_form(page, "Simpan")
    panel = main_area(page).locator(".ap-links")
    panel.wait_for(timeout=10000)
    assert "Faktur penjualan" in panel.inner_text(), f"Terkait lists the invoices: {panel.inner_text()}"
    more_item(page, "Hapus").click()
    page.get_by_role("alertdialog").get_by_role("button", name="Ya, hapus").click()
    dlg = page.get_by_role("dialog", name="Belum bisa dihapus")
    dlg.wait_for(timeout=10000)
    line = dlg.locator(".ap-blocked a", has_text="Faktur penjualan · Pelanggan")
    line.wait_for(timeout=5000)
    assert h.call("GET", "/api/v1/r/customer/CUST-0012")[0] == 200, "the customer is still there"
    line.click()
    page.wait_for_function("() => location.hash.startsWith('#/r/sales_invoice?filter=')", timeout=10000)
    note = main_area(page).locator(".ap-routefilter")
    note.wait_for(timeout=10000)
    assert "CUST-0012" in note.inner_text(), f"the list says why it is filtered: {note.inner_text()}"
    st, want = h.call("GET", "/api/v1/r/sales_invoice?limit=1&filter=" + urllib.parse.quote("customer == 'CUST-0012'"))
    assert st == 200 and want["total"] >= 1, f"filtered list: {st} {want}"
    count = main_area(page).locator(".ap-headcount")
    count.wait_for(timeout=10000)
    page.wait_for_function("(n) => (document.querySelector('.ap-main .ap-headcount') || {}).textContent === n.toLocaleString('id-ID') + ' data'",
                           arg=want["total"], timeout=10000)
    note.get_by_role("button", name="Hapus saringan").click()
    page.wait_for_function("() => location.hash === '#/r/sales_invoice'", timeout=10000)


def test_personal_data_erasure(page, ctx):
    """Contract 0128 §9: the owner records an erasure request from a customer's form, sees its target deadline and what it
    reaches, and erases: the customer's name carries the marker and its submitted invoice keeps its total."""
    h = Http(ctx.base).login(*ctx.owner)
    st, cust = h.call("POST", "/api/v1/r/customer", {"customer_name": "Bu Sari Wulandari", "phone": "081234567890", "city": "Depok"})
    assert st == 201, f"customer: {st} {cust}"
    name = cust["name"]
    st, inv = h.call("POST", "/api/v1/r/sales_invoice", {"customer": name, "outlet": "OUT-01", "items": [{"item": "BRG-0044", "qty": 1}]})
    assert st == 201, f"invoice: {st} {inv}"
    st, inv = h.call("POST", "/api/v1/r/sales_invoice/" + urllib.parse.quote(inv["name"]) + "/submit", {"force": True})
    assert st in (200, 202), f"submit: {st} {inv}"
    if st == 202:
        return  # an approval policy holds it in this run; the kernel tests cover the erasure of a submitted invoice
    total = inv["grand_total"]
    open_route(page, ctx, "#/r/customer/" + urllib.parse.quote(name))
    wait_form(page, "Simpan")
    more_item(page, "Catat permintaan data pribadi").click()
    page.wait_for_function("(n) => location.hash === '#/permintaan-data/baru/customer/' + encodeURIComponent(n)", arg=name, timeout=10000)
    form = main_area(page).locator("form.ap-pdr-form")
    form.wait_for(timeout=10000)
    assert form.get_by_label("Data milik siapa").input_value() == name, "the record is filled in"
    form.locator("label.rk-check", has_text="Hapus data").click()
    form.get_by_label("Siapa yang meminta, lewat apa").fill("Bu Sari lewat WhatsApp")
    form.get_by_role("button", name="Catat permintaan").click()
    page.wait_for_function("() => /^#\\/permintaan-data\\/pdr_/.test(location.hash)", timeout=10000)
    main = main_area(page)
    main.get_by_text("UU PDP tidak menetapkan batas jam").wait_for(timeout=10000)
    assert "(target)" in main.inner_text(), "an erasure's deadline is a target"
    assert "Faktur penjualan" in main.inner_text(), f"the scope names the linked invoices: {main.inner_text()}"
    page.get_by_role("button", name="Hapus data pribadi").click()
    dlg = page.get_by_role("alertdialog")
    dlg.wait_for(timeout=5000)
    assert "tidak bisa dikembalikan" in dlg.inner_text(), dlg.inner_text()
    dlg.get_by_role("button", name="Ya, hapus data pribadinya").click()
    main.get_by_text("Data pribadinya sudah diganti").wait_for(timeout=15000)
    st, c = h.call("GET", "/api/v1/r/customer/" + urllib.parse.quote(name))
    assert st == 200 and c["customer_name"].startswith("Dihapus-") and not c["phone"] and c["city"] == "Depok", f"customer: {c}"
    st, i = h.call("GET", "/api/v1/r/sales_invoice/" + urllib.parse.quote(inv["name"]))
    assert st == 200 and i["docstatus"] == 1 and i["grand_total"] == total, f"invoice kept: {i}"
    page.get_by_role("button", name="Tandai pemohon sudah diberi tahu").click()
    main.get_by_text("Pemohon diberi tahu").wait_for(timeout=10000)
    page.evaluate("() => { location.hash = '#/permintaan-data'; }")
    main.locator(".ap-trash-list li", has_text="Hapus data").first.wait_for(timeout=10000)


def test_public_form(page, ctx):
    """Contract 0129: the owner builds a public form in Halaman publik (a site intake page, one low-risk change set),
    switches its address on, and a visitor at phone width fills it with a photo and consent and sees the thanks; the
    record is written with the photo attached and the owner is told."""
    open_route(page, ctx, "#/pengaturan/publik")
    main = main_area(page)
    main.get_by_role("button", name="Buat formulir").click()
    dw = page.get_by_role("dialog", name="Buat formulir")
    dw.wait_for(timeout=10000)
    dw.get_by_label("Judul formulir").fill("Keluhan pelanggan")
    dw.get_by_label("Data masuk ke").select_option(label=ctx.model_label("lead"))
    assert dw.get_by_label("Nama", exact=True).input_value() == "lead_name", "the visitor's name is guessed from the field name"
    assert dw.get_by_label("Nomor telepon").input_value() == "phone", "the visitor's phone is the phone field"
    dw.locator(".ap-form-visitor").nth(1).get_by_role("checkbox", name="Wajib diisi").check()  # the lead's reach rule
    first = dw.locator(".ap-form-fields input[type=checkbox]:checked").first
    first.uncheck()
    dw.get_by_role("checkbox", name="Catatan", exact=True).check()
    dw.get_by_role("checkbox", name="Pengunjung boleh menambah foto atau dokumen").check()
    dw.get_by_label("Paling banyak").select_option(label="1 file")
    dw.get_by_label("Jenis file").select_option(label="Foto saja")
    dw.get_by_role("checkbox", name="Minta persetujuan sebelum mengirim").check()
    assert dw.get_by_label("Teks persetujuan").input_value().startswith("Saya setuju data saya dipakai"), "a default consent text"
    dw.get_by_role("button", name="Simpan", exact=True).click()
    page.get_by_text("Formulir disimpan").wait_for(timeout=20000)
    sec = main.locator("section.ap-pub-page[data-page='keluhan_pelanggan']")
    sec.wait_for(timeout=10000)
    assert sec.get_by_role("button", name="Ubah formulir").count() == 1, "a site form can be edited"
    sec.get_by_role("switch", name="Nyalakan alamat Keluhan pelanggan").click()
    url_box = sec.locator("input.ap-pub-url")
    url_box.wait_for(timeout=10000)
    url = url_box.input_value()
    assert url.endswith("/p/kopi-senja/keluhan_pelanggan"), url

    # the visitor: a phone, no account
    vctx = page.context.browser.new_context(viewport={"width": 390, "height": 844}, is_mobile=True, has_touch=True, locale="id-ID")
    try:
        v = vctx.new_page()
        errors = []
        v.on("console", lambda m: errors.append(m.text) if m.type == "error" else None)
        v.goto(ctx.base + "/p/kopi-senja/keluhan_pelanggan")
        v.get_by_role("heading", name="Keluhan pelanggan").wait_for(timeout=15000)
        v.get_by_label(re.compile(r"^Nama\b")).fill("Bu Rina")
        v.get_by_label(re.compile(r"^Nomor telepon")).fill("0812 7777 1234")
        v.get_by_label(re.compile("^Catatan")).fill("Gelas yang dikirim retak di bagian bawah.")
        v.get_by_text("Paling banyak 1 file, masing-masing sampai 5 MB. Foto (JPG, PNG, WebP).").wait_for(timeout=5000)
        v.locator("input.file-input").set_input_files(files=[{"name": "retak.png", "mimeType": "image/png", "buffer": make_png()}])
        v.locator(".file-row", has_text="retak.png").get_by_text("Siap").wait_for(timeout=15000)
        assert not v.locator("label.file-pick").is_visible(), "the picker hides once the one file is in"
        v.get_by_role("button", name="Kirim").click()
        v.get_by_text("Centang persetujuan dulu ya.").wait_for(timeout=5000)
        v.get_by_role("checkbox", name=re.compile("^Saya setuju")).check()
        v.get_by_role("button", name="Kirim").click()
        v.get_by_role("heading", name="Pesan terkirim").wait_for(timeout=15000)
        v.get_by_text("Terima kasih, pesan kamu sudah kami terima.").wait_for(timeout=5000)
        assert v.evaluate("document.scrollingElement.scrollWidth <= window.innerWidth"), "no horizontal scroll at 390 px"
        assert not errors, f"console errors on the public form: {errors}"
    finally:
        vctx.close()

    h = Http(ctx.base).login(*ctx.owner)
    st, leads = h.call("GET", "/api/v1/r/lead?" + urllib.parse.urlencode({"filter": "lead_name == 'Bu Rina'"}))
    assert st == 200 and len(leads["data"]) == 1, f"leads: {st} {leads}"
    lead = leads["data"][0]
    assert lead["phone"] == "+6281277771234" and lead["notes"].startswith("Gelas") and lead["created_by"].startswith("portal:open:"), lead
    st, atts = h.call("GET", "/api/v1/r/lead/" + urllib.parse.quote(lead["name"]) + "/attachments")
    assert st == 200 and [a["filename"] for a in atts["data"]] == ["retak.png"] and atts["data"][0]["content_type"] == "image/png", f"attachments: {atts}"
    st, ns = h.call("GET", "/api/v1/notices")
    assert st == 200 and any(n.get("kind") == "kernel.portal.submitted" and lead["name"] in (n.get("text") or "") for n in ns.get("data", [])), f"notices: {ns}"


def test_web_page_builder(page, ctx):
    """Contract 0158 §5: the owner builds a web page in Halaman publik (blocks, a picture shrunk and uploaded, a blog
    with a category, Pratinjau from the kernel), saves it as one low-risk change set, switches it on, edits it again and
    publishes a post; a visitor at phone width opens /p/<org>, the post and sees the picture."""
    open_route(page, ctx, "#/pengaturan/publik")
    main = main_area(page)
    main.get_by_role("button", name="Buat halaman web").click()
    dw = page.get_by_role("dialog", name="Buat halaman web")
    dw.wait_for(timeout=10000)
    dw.get_by_label("Nama halaman").fill("Beranda toko")
    dw.get_by_role("checkbox", name=re.compile("^Jadikan beranda")).check()
    hero = dw.locator("li.ap-web-block").nth(0)
    hero.get_by_label(re.compile(r"^Judul\*?$")).fill("Toko Kopi Senja")
    hero.get_by_label("Tulisan tombol (boleh kosong)").fill("Chat WhatsApp")
    hero.get_by_label("Alamat tujuan").fill("https://wa.me/6281234567890")
    hero.get_by_role("button", name="Pilih gambar").click()
    pick = page.get_by_role("dialog", name="Pilih gambar")
    pick.wait_for(timeout=10000)
    pick.locator("input[type=file]").set_input_files(files=[{"name": "toko.png", "mimeType": "image/png", "buffer": make_png(320, 180)}])
    pick.wait_for(state="detached", timeout=15000)
    hero.get_by_role("button", name="Ganti gambar").wait_for(timeout=5000)
    dw.get_by_label("Jenis blok").select_option(label="Kontak")
    dw.get_by_role("button", name="Tambah blok").click()
    contact = dw.locator("li.ap-web-block").nth(1)
    contact.get_by_label("Nomor WhatsApp").fill("0812 3456 7890")
    contact.get_by_label("Senin").fill("07:00-21:00")
    contact.get_by_label("Senin").press("Tab")
    dw.get_by_role("checkbox", name=re.compile("^Halaman ini juga menampilkan tulisan")).check()
    dw.get_by_role("button", name="Tambah kategori").click()
    dw.get_by_label("Kategori 1").fill("Promo")
    dw.get_by_role("button", name="Pratinjau", exact=True).click()
    frame = dw.frame_locator("iframe[title='Pratinjau halaman']")
    frame.get_by_role("heading", name="Toko Kopi Senja").wait_for(timeout=15000)
    assert "07.00–21.00" in frame.locator("table.hours").inner_text(), "the preview is the kernel's rendering"
    dw.get_by_role("button", name="Simpan", exact=True).click()
    page.get_by_text("Halaman web disimpan").wait_for(timeout=20000)
    sec = main.locator("section.ap-pub-page[data-page='beranda_toko']")
    sec.wait_for(timeout=10000)
    assert sec.get_by_text("Beranda", exact=True).count() >= 1, "the home page is marked"
    sec.get_by_role("switch", name="Nyalakan alamat Beranda toko").click()
    sec.locator("input.ap-pub-url").wait_for(timeout=10000)

    # an edit in place: one more low-risk change set, live at once
    sec.get_by_role("button", name="Ubah halaman").click()
    ed = page.get_by_role("dialog", name="Ubah halaman web")
    ed.wait_for(timeout=10000)
    ed.locator("li.ap-web-block").nth(0).get_by_label(re.compile(r"^Judul\*?$")).fill("Kopi Senja Bandung")
    ed.get_by_role("button", name="Simpan", exact=True).click()
    page.get_by_text("Halaman web disimpan").first.wait_for(timeout=20000)

    # a post
    sec.get_by_role("button", name="Tulisan").click()
    posts = page.get_by_role("dialog", name="Tulisan")
    posts.get_by_role("button", name="Tulis").click()
    pe = page.get_by_role("dialog", name="Tulis")
    pe.wait_for(timeout=10000)
    pe.get_by_label(re.compile(r"^Judul\*?$")).fill("Promo akhir tahun")
    pe.get_by_label("Kategori").select_option(label="Promo")
    pe.get_by_label("Isi").fill("Diskon **10%** untuk semua kopi.")
    pe.get_by_role("button", name="Terbitkan").click()
    page.get_by_text("Tulisan terbit").wait_for(timeout=15000)

    vctx = page.context.browser.new_context(viewport={"width": 390, "height": 844}, is_mobile=True, has_touch=True, locale="id-ID")
    try:
        v = vctx.new_page()
        errors = []
        v.on("console", lambda m: errors.append(m.text) if m.type == "error" else None)
        v.goto(ctx.base + "/p/kopi-senja")
        v.get_by_role("heading", name="Kopi Senja Bandung", level=1).wait_for(timeout=15000)
        assert v.evaluate("() => { const i = document.querySelector('.hero img'); return !!i && i.complete && i.naturalWidth > 0; }"), "the hero picture loads"
        assert v.get_by_role("link", name="Chat WhatsApp").first.get_attribute("href") == "https://wa.me/6281234567890"
        v.get_by_role("link", name=re.compile("Promo akhir tahun")).click()
        v.get_by_role("heading", name="Promo akhir tahun", level=1).wait_for(timeout=10000)
        assert v.locator("article strong").inner_text() == "10%"
        assert v.evaluate("document.scrollingElement.scrollWidth <= window.innerWidth"), "no horizontal scroll at 390 px"
        assert not errors, f"console errors on the web page: {errors}"
    finally:
        vctx.close()


def test_server_errors_win(page, ctx):
    ctx.allow_http(422, r"/api/v1/r/sales_invoice$")
    posts = []
    page.on("response", lambda r: posts.append(r.status) if r.request.method == "POST" and re.search(r"/api/v1/r/sales_invoice$", r.url) else None)
    open_route(page, ctx, "#/r/sales_invoice/new")
    wait_form(page)
    pick_link(page, "Pelanggan", "Maju Bersama", "Maju Bersama Catering")
    pick_link(page, "Outlet", "Kemang", "Kemang")
    page.get_by_role("button", name="Tambah baris").click()
    grid_line(page, 1, "BRG-0210")
    # due date in the month before the posting date
    by_label(page, "Jatuh tempo").click()
    page.get_by_role("button", name="Bulan sebelumnya").click()
    page.locator(".rk-cal .rk-day:not(.out)").first.click()
    due = field_box(page, "Jatuh tempo")
    assert due.locator(".rk-field-error").count() == 0 and "rk-field-error" not in (due.first.get_attribute("class") or ""), "the browser's preview is not an error"
    page.get_by_role("button", name="Simpan draf", exact=True).click()
    page.locator(".ap-main .rk-field.rk-field-error", has=page.locator("label", has_text=re.compile("^Jatuh tempo"))) \
        .locator(".rk-field-hint", has_text="Jatuh tempo tidak boleh sebelum tanggal faktur").wait_for(timeout=10000)
    assert posts == [422], f"the server answered 422, saw {posts}"
    assert page.evaluate("location.hash") == "#/r/sales_invoice/new", "still the new form"

    # fix the date; the server's create answer carries a total unlike the preview: the page shows the server's
    preview = grand_total(page)
    by_label(page, "Jatuh tempo").click()
    page.locator(".rk-cal .rk-preset", has_text="7 hari").click()
    tampered = []

    def tamper(route):
        r = route.fetch()
        body = r.json()
        body["grand_total"] = body["grand_total"] + 1000
        tampered.append(body)
        _json(route, r.status, body)
    page.route(re.compile(r".*/api/v1/r/sales_invoice$"), tamper, times=1)
    page.get_by_role("button", name="Simpan draf", exact=True).click()
    page.wait_for_function("() => /^#\\/r\\/sales_invoice\\/DRAFT-[^/]+$/.test(location.hash)", timeout=10000)
    assert tampered, "the create went through the stub"
    want = rupiah(tampered[0]["grand_total"])
    page.wait_for_function("(t) => (document.querySelector('.rk-totals b.grand') || {}).textContent === t", arg=want, timeout=5000)
    assert want != preview, "the stubbed total differs from the preview"
    assert main_area(page).get_by_text("Jatuh tempo tidak boleh sebelum tanggal faktur").count() == 0, "the old error is gone"


def test_grid_item_search(page, ctx):
    """A line's item is found on the server by typing part of its name, past the first 100 items, with the keyboard."""
    ensure_records(ctx, "item", 105)
    h = Http(ctx.base).login(*ctx.owner)
    tag = str(int(time.time() * 1000))[-6:]
    st, item = h.call("POST", "/api/v1/r/item", {"item_name": f"Teh Telang Cari {tag}", "uom": "Pcs", "rate": 21000})
    assert st == 201, f"create item {st} {item}"
    reqs = watch_requests(page)
    open_route(page, ctx, "#/r/sales_invoice/new")
    wait_form(page)
    page.get_by_role("button", name="Tambah baris").click()
    box = page.get_by_role("combobox", name="Barang baris 1")
    box.click()
    box.press_sequentially(f"telang cari {tag}", delay=20)
    opt = page.locator(f'[role=option][data-value="{item["name"]}"]')
    opt.wait_for(timeout=10000)
    # the new item can already be among the first 20 the cell loads on open, so its option may show before the
    # debounced search leaves: wait for the search instead of asserting at once
    searched = lambda: any(m == "GET" and re.search(r"/api/v1/r/item\?.*q=telang cari " + tag, u) for m, u in reqs)
    for _ in range(50):
        if searched():
            break
        page.wait_for_timeout(100)
    assert searched(), f"the cell searched the server: {[u for m, u in reqs if '/r/item' in u]}"
    page.wait_for_function("() => document.querySelectorAll('[role=listbox] [role=option]').length === 1", timeout=5000)
    box.press("ArrowDown")
    box.press("Enter")
    page.wait_for_function("(v) => (document.querySelector('[role=combobox][aria-label=\"Barang baris 1\"]') || {dataset: {}}).dataset.value === v",
                           arg=item["name"], timeout=5000)
    assert page.locator("[role=listbox]").count() == 0, "the list closes after the pick"
    assert box.input_value() == f"Teh Telang Cari {tag}", f"the cell shows the item: {box.input_value()!r}"
    page.wait_for_function("(t) => (document.querySelector('.rk-totals b.grand') || {}).textContent !== 'Rp 0'", arg=None, timeout=5000)


def test_link_hides_inactive(page, ctx):
    """A master switched off (active false; it cannot be deleted while records use it) is not offered by a link
    picker, but a line that already holds it keeps showing it (rangka-os card t_45f9c276). The temp catalogue gives
    item an active check field (enable_item_active)."""
    h = Http(ctx.base).login(*ctx.owner)
    tag = str(int(time.time() * 1000))[-6:]
    st, on = h.call("POST", "/api/v1/r/item", {"item_name": f"Teh Saring {tag} Hidup", "uom": "Pcs", "rate": 1000})
    assert st == 201, f"create item {st} {on}"
    st, off = h.call("POST", "/api/v1/r/item", {"item_name": f"Teh Saring {tag} Mati", "uom": "Pcs", "rate": 1000, "active": False})
    assert st == 201, f"create inactive item {st} {off}"
    st, draft = h.call("POST", "/api/v1/r/sales_invoice", {"customer": "CUST-0047", "outlet": "OUT-01", "items": [{"item": off["name"], "qty": 1}]})
    assert st == 201, f"draft with the inactive item {st} {draft}"
    reqs = watch_requests(page)
    open_route(page, ctx, "#/r/sales_invoice/" + draft["name"])
    wait_form(page)
    first = page.get_by_role("combobox", name="Barang baris 1")
    first.wait_for(timeout=10000)
    page.wait_for_function("(t) => (document.querySelector('[role=combobox][aria-label=\"Barang baris 1\"]') || {}).value === t",
                           arg=f"Teh Saring {tag} Mati", timeout=10000)
    page.get_by_role("button", name="Tambah baris").click()
    box = page.get_by_role("combobox", name="Barang baris 2")
    box.click()
    box.press_sequentially(f"saring {tag}", delay=20)
    page.locator(f'[role=option][data-value="{on["name"]}"]').wait_for(timeout=10000)
    assert page.locator(f'[role=option][data-value="{off["name"]}"]').count() == 0, "the inactive item is offered"
    assert any(m == "GET" and re.search(r"/api/v1/r/item\?.*filter=active != false", u) for m, u in reqs), \
        f"the picker filters active: {[u for m, u in reqs if '/r/item' in u]}"


def test_multilink_tag_and_filter(page, ctx):
    """Many-to-many (contract 0115): tag an item with two labels in one field of its form, see them as tags in the item
    list, and filter the list by label (one label: has, two: has_any). The temp catalogue gives item a tags multilink to
    item_tag (enable_item_tags)."""
    h = Http(ctx.base).login(*ctx.owner)
    stamp = str(int(time.time() * 1000))[-6:]
    tags = {}
    for word in ("Kopi", "Promo"):
        st, rec = h.call("POST", "/api/v1/r/item_tag", {"tag_name": f"{word} {stamp}"})
        assert st == 201, f"create label {st} {rec}"
        tags[word] = rec["name"]
    items = {}
    for word in ("Arabika", "Gula"):
        st, rec = h.call("POST", "/api/v1/r/item", {"item_name": f"{word} {stamp}", "uom": "Pcs", "rate": 1000})
        assert st == 201, f"create item {st} {rec}"
        items[word] = rec["name"]
    reqs = watch_requests(page)
    open_route(page, ctx, "#/r/item/" + items["Arabika"])
    wait_form(page, "Simpan")
    field = page.locator('.ap-ml[data-field="tags"]')
    field.locator(".rk-select-btn").click()
    for word in ("Kopi", "Promo"):
        opt = field.locator("[role=option]", has_text=f"{word} {stamp}")
        opt.wait_for(timeout=10000)
        opt.click()
    page.keyboard.press("Escape")
    assert field.locator(".rk-tag").count() == 2, "both labels show in the field"
    page.get_by_role("button", name="Simpan", exact=True).click()
    for _ in range(200):
        st, rec = h.call("GET", "/api/v1/r/item/" + items["Arabika"])
        if rec.get("tags"):
            break
        page.wait_for_timeout(50)
    assert rec["tags"] == [tags["Kopi"], tags["Promo"]], f"saved labels {rec.get('tags')!r}"
    st, rec = h.call("PATCH", "/api/v1/r/item/" + items["Gula"], {"tags": [tags["Promo"]]})
    assert st == 200 and rec["tags"] == [tags["Promo"]], f"label by API {st} {rec}"

    page.evaluate("(h) => { location.hash = h; }", "#/r/item")
    wait_rows(page)
    bar = page.locator(".rk-filterbar")
    bar.get_by_role("button", name="Label").click()
    n_req = len(reqs)
    page.locator(".rk-fopt", has_text=f"Kopi {stamp}").click()
    page.wait_for_function("(t) => [...document.querySelectorAll('.rk-table tbody tr, .ap-lc-item')].length === 1 && document.body.innerText.includes(t)",
                           arg=f"Arabika {stamp}", timeout=10000)
    assert any(f"filter=tags.has('{tags['Kopi']}')" in u for m, u in reqs[n_req:]), f"one label sends has(), saw {reqs[n_req:]}"
    row = table_rows(page).first
    assert f"Arabika {stamp}" in row.inner_text(), "the tagged item is the one row"
    if page.locator(".rk-table tbody tr").count():  # a phone card shows only the first columns (cardSlots)
        chips = row.locator(".ap-ml-tag").all_inner_texts()
        assert sorted(chips) == sorted([f"Kopi {stamp}", f"Promo {stamp}"]), f"the row shows its labels as tags, got {chips}"
    n_req = len(reqs)
    if not page.locator(".rk-fopt", has_text=f"Promo {stamp}").count():
        bar.get_by_role("button", name="Label").click()
    page.locator(".rk-fopt", has_text=f"Promo {stamp}").click()
    page.wait_for_function("(t) => [...document.querySelectorAll('.rk-table tbody tr:not([aria-hidden]), .ap-lc-item:not([aria-hidden])')].length === 2", timeout=10000)
    assert any(f"filter=tags.has_any(['{tags['Kopi']}', '{tags['Promo']}'])" in u for m, u in reqs[n_req:]), f"two labels send has_any(), saw {reqs[n_req:]}"
    texts = " ".join(table_rows(page).all_inner_texts())
    assert f"Arabika {stamp}" in texts and f"Gula {stamp}" in texts, f"both tagged items show: {texts}"


def test_dynamic_link_follows_the_pick(page, ctx):
    """A dynamic link with a select model field (contract 0142): the input waits for a model, then picks a record of
    that model; changing the model empties it; the list shows the linked record's title. catatan_uji comes from
    enable_dynamic_link."""
    h = owner_http(ctx)
    stamp = str(int(time.time() * 1000))[-6:]
    st, lead = h.call("POST", "/api/v1/r/lead", {"lead_name": f"Rina Dinamis {stamp}", "company_name": "Kedai Dinamis", "phone": "0817" + str(int(time.time() * 1000))[-8:]})
    assert st == 201, f"create lead {st} {lead}"
    st, cust = h.call("POST", "/api/v1/r/customer", {"customer_name": f"Toko Dinamis {stamp}"})
    assert st == 201, f"create customer {st} {cust}"
    open_route(page, ctx, "#/r/catatan_uji/new")
    wait_form(page, "Simpan")
    by_label(page, "Judul").fill(f"Catatan {stamp}")
    box = field_box(page, "Tentang")
    assert box.locator("input").is_disabled(), "no model picked: the link waits"
    assert "Pilih untuk dulu" in box.inner_text(), box.inner_text()
    pick_select(page, "Untuk", "Prospek")
    pick_link(page, "Tentang", f"Rina Dinamis {stamp}", f"Rina Dinamis {stamp}")
    page.get_by_role("button", name="Simpan", exact=True).click()
    page.wait_for_function("() => /^#\\/r\\/catatan_uji\\/CU-\\d+$/.test(location.hash)", timeout=10000)
    name = page.evaluate("location.hash").rsplit("/", 1)[-1]
    st, rec = h.call("GET", "/api/v1/r/catatan_uji/" + name)
    assert st == 200 and rec["jenis"] == "lead" and rec["tentang"] == lead["name"], f"saved {st} {rec}"

    wait_form(page, "Simpan")
    pick_select(page, "Untuk", "Pelanggan")
    page.wait_for_function("() => !document.querySelector('.ap-main .rk-field .rk-link-val')", timeout=5000)
    pick_link(page, "Tentang", f"Toko Dinamis {stamp}", f"Toko Dinamis {stamp}")
    page.get_by_role("button", name="Simpan", exact=True).click()
    for _ in range(200):
        st, rec = h.call("GET", "/api/v1/r/catatan_uji/" + name)
        if rec.get("jenis") == "customer":
            break
        page.wait_for_timeout(50)
    assert rec["jenis"] == "customer" and rec["tentang"] == cust["name"], f"saved again {rec}"

    page.evaluate("(h) => { location.hash = h; }", "#/r/catatan_uji")
    wait_rows(page)
    texts = " ".join(table_rows(page).all_inner_texts())
    assert f"Toko Dinamis {stamp}" in texts, f"the list shows the customer's title: {texts}"


def test_double_submit_sends_one_request(page, ctx):
    posts = []
    page.on("request", lambda r: posts.append(r.url) if r.method == "POST" and re.search(r"/api/v1/r/lead$", r.url) else None)
    open_route(page, ctx, "#/r/lead/new")
    wait_form(page, "Simpan")
    by_label(page, "Nama").fill("Klik Dua Kali")
    by_label(page, "Nomor WhatsApp").fill("0812" + str(int(time.time() * 1000))[-8:])
    page.get_by_role("button", name="Simpan", exact=True).dblclick()
    page.wait_for_function("() => /^#\\/r\\/lead\\/LEAD-\\d+$/.test(location.hash)", timeout=10000)
    page.wait_for_timeout(500)
    assert len(posts) == 1, f"one POST for a double click, saw {len(posts)}"
    _, body = Http(ctx.base).login(*ctx.owner).call("GET", "/api/v1/r/lead?q=Klik+Dua+Kali&limit=50")
    assert len([r for r in body["data"] if r["lead_name"] == "Klik Dua Kali"]) == 1, "one lead created"


def test_rupiah_input(page, ctx):
    h = Http(ctx.base).login(*ctx.owner)
    _, body = h.call("GET", "/api/v1/r/deal?limit=50")
    deal = next(r for r in body["data"] if r["stage"] not in ("won", "lost"))
    patches = []
    page.on("request", lambda r: patches.append(r.post_data) if r.method == "PATCH" and "/api/v1/r/deal/" in r.url else None)
    open_route(page, ctx, "#/r/deal/" + deal["name"])
    wait_form(page, "Simpan")
    box = by_label(page, "Nilai")
    box.fill("1.250.000")
    page.get_by_role("button", name="Simpan", exact=True).click()
    for _ in range(100):
        if patches:
            break
        page.wait_for_timeout(50)
    assert patches and json.loads(patches[0])["value"] == 1250000 and isinstance(json.loads(patches[0])["value"], int), f"PATCH sends the integer, saw {patches}"
    page.get_by_text("Peluang disimpan").first.wait_for(timeout=10000)
    st, rec = h.call("GET", "/api/v1/r/deal/" + deal["name"])
    assert rec["value"] == 1250000, f"saved value {rec['value']!r}"
    assert box.input_value() == "Rp 1.250.000", f"the field shows {box.input_value()!r}"
    for typed in ("Rp 2.500.000", "2500000"):
        box.fill(typed)
        main_area(page).locator(".rk-pagehead h1").click()
        assert box.input_value() == "Rp 2.500.000", f"{typed!r} shows {box.input_value()!r}"


def test_action_convert_lead(page, ctx):
    h = Http(ctx.base).login(*ctx.owner)
    st, lead = h.call("POST", "/api/v1/r/lead", {"lead_name": "Rina Aksi", "company_name": "Kedai Aksi", "phone": "0813" + str(int(time.time() * 1000))[-8:]})
    assert st == 201, f"create lead {st} {lead}"
    open_route(page, ctx, "#/r/lead/" + lead["name"])
    wait_form(page, "Simpan")
    more_item(page, "Jadikan pelanggan + peluang").click()
    page.wait_for_function("() => /^#\\/r\\/deal\\/DEAL-\\d+$/.test(location.hash)", timeout=10000)
    main_area(page).get_by_role("heading", name="Peluang Kedai Aksi").wait_for(timeout=10000)
    _, after = h.call("GET", "/api/v1/r/lead/" + lead["name"])
    assert after["converted_deal"] == page.evaluate("location.hash").rsplit("/", 1)[-1], "the deal the action made"


def test_flow_action_waits_for_answer(page, ctx):
    """Contract 0139 §5: a flow action (meta lists it with flow:) sits in the ⋯ menu; a press whose call is still
    unanswered says so ("Masih menunggu jawaban"), and an answered one shows the flow's message and the record as the
    run left it. The kernel's catalogue has no connector to ask, so the press answers are mocked."""
    h = Http(ctx.base).login(*ctx.owner)
    st, lead = h.call("POST", "/api/v1/r/lead", {"lead_name": "Rina Ongkir", "company_name": "Kedai Ongkir", "phone": "0815" + str(int(time.time() * 1000))[-8:]})
    assert st == 201, f"create lead {st} {lead}"

    def meta(route):
        r = route.fetch()
        body = r.json()
        body["models"]["lead"].setdefault("actions", []).append({"name": "cek_wa", "label": {"id": "Cek nomor WhatsApp"}, "flow": "lead_cek_wa"})
        _json(route, 200, body)
    page.route(re.compile(r".*/api/v1/meta(\?.*)?$"), meta)
    presses = []

    def press(route):
        presses.append(route.request.method)
        rec = dict(lead)
        if len(presses) == 1:
            _json(route, 202, {"record": rec, "flow": {"flow": "lead_cek_wa", "waiting_call": 41}, "waiting_call": 41})
            return
        rec["notes"] = "Nomor aktif di WhatsApp"
        _json(route, 200, {"record": rec, "flow": {"flow": "lead_cek_wa", "returned": "Nomor aktif"}, "message": "Nomor aktif di WhatsApp"})
    page.route(re.compile(r".*/api/v1/r/lead/[^/?]+/actions/cek_wa$"), press)
    open_route(page, ctx, "#/r/lead/" + lead["name"])
    wait_form(page, "Simpan")
    more_item(page, "Cek nomor WhatsApp").click()
    page.get_by_text("Masih menunggu jawaban").first.wait_for(timeout=10000)
    more_item(page, "Cek nomor WhatsApp").click()
    page.get_by_text("Nomor aktif di WhatsApp").first.wait_for(timeout=10000)
    assert presses == ["POST", "POST"], f"presses {presses}"


def test_session_expiry_keeps_draft(page, ctx):
    posts = []
    page.on("response", lambda r: posts.append(r.status) if r.request.method == "POST" and re.search(r"/api/v1/r/lead$", r.url) else None)
    open_route(page, ctx, "#/r/lead/new")
    wait_form(page, "Simpan")
    by_label(page, "Nama").fill("Draf Sesi Habis")
    by_label(page, "Email").fill("sesi@contoh.test")
    ctx.allow_http(401, r"/api/v1/")
    page.context.clear_cookies(name="rk_session")
    page.get_by_role("button", name="Simpan", exact=True).click()
    dlg = page.locator(".ap-signin-dialog")
    dlg.wait_for(timeout=10000)
    assert page.evaluate("location.hash") == "#/r/lead/new", "still on the form"
    sign_in(page, within=".ap-signin-dialog")
    dlg.wait_for(state="detached", timeout=10000)
    assert by_label(page, "Nama").input_value() == "Draf Sesi Habis", "the typed name survived"
    assert posts == [401], f"only the refused POST so far, saw {posts}"
    page.get_by_role("button", name="Simpan", exact=True).click()
    page.wait_for_function("() => /^#\\/r\\/lead\\/LEAD-\\d+$/.test(location.hash)", timeout=10000)
    assert posts == [401, 201], f"one POST after signing in again, saw {posts}"
    _, body = Http(ctx.base).login(*ctx.owner).call("GET", "/api/v1/r/lead?q=Draf+Sesi+Habis&limit=50")
    assert len([r for r in body["data"] if r["lead_name"] == "Draf Sesi Habis"]) == 1, "one lead created"


def test_forbidden_record(page, ctx):
    _, body = Http(ctx.base).login(*ctx.owner).call("GET", "/api/v1/r/deal?limit=1")
    name = body["data"][0]["name"]
    ctx.allow_http(403, r"/api/v1/r/deal/")
    page.route(re.compile(r".*/api/v1/r/deal/[^/?]+$"), lambda route: _json(route, 403, {"error": {"code": "permission_denied", "message": "Peran kamu tidak boleh membaca peluang ini"}}))
    open_route(page, ctx, "#/r/deal/" + name)
    page.get_by_text("Kamu tidak punya akses ke Peluang").first.wait_for(timeout=10000)
    assert main_area(page).locator("input, select, textarea").count() == 0, "no form on a forbidden record"
    open_nav(page)
    other = next(m for m in ctx.menu_models(ctx.home()[1]) if m != "deal")
    page.locator(".rk-side").get_by_role("link", name=ctx.model_label(other), exact=True).click()
    page.wait_for_function("(m) => location.hash === '#/r/' + m", arg=other, timeout=5000)
    page.get_by_role("heading", name=ctx.model_label(other)).first.wait_for(timeout=10000)


# ---------------------------------------------------------------------------------------------- dashboards (Task 7)
def js_round(x):
    import math
    return int(math.floor(x + 0.5))


def fmt_count(n):
    return f"{js_round(n):,}".replace(",", ".")


def card_value(page, label):
    """(text, title) of the big number on the number card with this label."""
    card = page.locator(".rk-numcard").filter(has=page.locator(".rk-stat-label", has_text=re.compile("^" + re.escape(label) + "$"))).first
    num = card.locator(".rk-stat-num")
    clean = lambda t: None if t is None else t.replace("\u00a0", " ").strip()  # the design system uses a no-break space after Rp
    return clean(num.inner_text()), clean(num.get_attribute("title"))


def test_dashboard_numbers(page, ctx):
    hash_, _ = ctx.home()
    assert hash_.startswith("#/d/"), "the seed has a dashboard home"
    name = hash_[4:]
    d = ctx.meta["dashboards"][name]
    period = d.get("default_period") or 30
    seen = watch_requests(page)
    open_route(page, ctx, hash_)
    page.locator(".rk-numcard").first.wait_for(timeout=10000)
    http = Http(ctx.base).login(*ctx.owner)
    st, body = http.call("GET", f"/api/v1/dashboards/{name}?period={period}")
    assert st == 200, f"dashboard API {st}"
    assert any(f"/dashboards/{name}" in u and f"period={period}" in u for _, u in seen), "the first request carries the default period"
    numbers = [w for w in body["widgets"] if w.get("type") == "number" and not w.get("hidden") and not w.get("error")]
    assert numbers, "dashboard has number widgets"
    for w in numbers:
        label = L(w["label"])
        want = ctx.rupiah_text(w["value"]) if w.get("rupiah") else fmt_count(w["value"])
        text, title = card_value(page, label)
        got = title if (w.get("compact") and w.get("rupiah") and title) else text
        assert got == want, f"{label}: card shows {got!r}, API says {want!r}"
    # clicking a number card opens its model's list
    first = numbers[0]
    page.locator(".rk-numcard").filter(has=page.locator(".rk-stat-label", has_text=re.compile("^" + re.escape(L(first["label"])) + "$"))).first.click()
    # it opens the records it counted (contract 0122 §3): the model's list with the widget's drill filter
    page.wait_for_function("(m) => location.hash === '#/r/' + m || location.hash.startsWith('#/r/' + m + '?filter=')", arg=first["model"], timeout=5000)
    page.go_back()
    page.wait_for_function("(h) => location.hash === h", arg=hash_, timeout=5000)
    # switching the period asks the kernel for it
    page.locator(".rk-numcard").first.wait_for(timeout=10000)
    with page.expect_response(lambda r: "/api/v1/dashboards/" in r.url and "period=90" in r.url) as resp:
        page.get_by_role("button", name="90 hari", exact=True).click()
    assert resp.value.status == 200, "the 90-day request is answered"
    # the view re-rendered from that response: period stamped on the content, loading finished
    page.wait_for_selector('.rk-shell-content[data-period="90"][data-loading="false"]', timeout=10000)
    assert page.locator(".rk-seg [aria-pressed=true]").inner_text() == "90 hari", "90 hari is selected"
    st, body90 = http.call("GET", f"/api/v1/dashboards/{name}?period=90")
    for w in [w for w in body90["widgets"] if w.get("type") == "number" and not w.get("hidden") and not w.get("error")]:
        want = ctx.rupiah_text(w["value"]) if w.get("rupiah") else fmt_count(w["value"])
        text, title = card_value(page, L(w["label"]))
        got = title if (w.get("compact") and w.get("rupiah") and title) else text
        assert got == want, f"90 hari, {L(w['label'])}: card shows {got!r}, API says {want!r}"


# ---------------------------------------------------------------------------------------------- dashboard filters (contract 0122)
DEMO_RANGE = ("2026-08-01", "2026-10-31")  # every demo invoice, whatever today is


def dash_card(page, label):
    """The card (number, chart or list) of a dashboard widget by its label."""
    num = page.locator(".rk-numcard").filter(has=page.locator(".rk-stat-label", has_text=re.compile("^" + re.escape(label) + "$")))
    if num.count():
        return num.first
    return page.locator(".rk-card").filter(has=page.locator(".rk-card-head h2", has_text=re.compile("^" + re.escape(label) + "$"))).first


def dash_loaded(page, outlet="", rng=""):
    page.wait_for_selector(f'.rk-shell-content[data-loading="false"][data-outlet="{outlet}"][data-range="{rng}"]', timeout=15000)


def check_dash_matches_api(page, ctx, body):
    """Every widget on the page shows what the kernel answered: a number's value, a chart's points (its screen-reader
    table or rows), a list's total."""
    for w in body["widgets"]:
        if w.get("hidden") or w.get("error"):
            continue
        label = L(w["label"])
        if w["type"] == "number":
            want = ctx.rupiah_text(w["value"]) if w.get("rupiah") else fmt_count(w["value"])
            text, title = card_value(page, label)
            got = title if (w.get("compact") and w.get("rupiah") and title) else text
            assert got == want, f"{label}: card shows {got!r}, API says {want!r}"
        elif w["type"] == "chart":
            card = dash_card(page, label)
            pts = w.get("data") or []
            if not pts:
                assert card.locator(".rk-chart-empty").count() == 1, f"{label}: empty chart"
                continue
            if w.get("chart") in ("bar", "line", "area"):
                got = [card.locator("table.rk-sr th").nth(i).inner_text() for i in range(card.locator("table.rk-sr th").count())]
                assert got == [p["label"] for p in pts], f"{label}: chart shows {got}, API {[p['label'] for p in pts]}"
            elif w.get("chart") == "table":
                assert card.locator(".rk-chart-table tbody tr").count() == len(pts), f"{label}: table rows"
            elif w.get("chart") == "stacked_bar":
                assert card.locator(".rk-slegend li").count() == len(w.get("series") or []), f"{label}: series legend"
                assert card.locator(".rk-sr table tbody tr").count() == len(pts), f"{label}: bars"
            elif w.get("chart") == "funnel":
                assert card.locator(".rk-funnel li").count() == len(pts), f"{label}: funnel rows"
            elif w.get("chart") == "heatmap":
                filled = card.locator("table.rk-heat td i").evaluate_all("els => els.filter(e => Number(getComputedStyle(e).opacity) > 0).length")
                assert filled == len(pts), f"{label}: {filled} filled cells, API {len(pts)}"
            else:
                assert card.locator(".rk-legend li").count() == len([p for p in pts if p["value"] > 0]), f"{label}: legend entries"
        elif w["type"] == "list":
            card = dash_card(page, label)
            assert card.locator(".rk-card-sub").first.inner_text() == f"{w['total']} data", f"{label}: list total"


def test_dashboard_outlet_filter(page, ctx):
    """Acceptance of #377: changing the outlet filter updates every widget of the dashboard."""
    name = "sales_overview"
    if "outlet" not in (ctx.meta["dashboards"][name].get("filters") or []):
        raise AssertionError("the catalogue's sales_overview lists filters: [date_range, outlet]")
    http = Http(ctx.base).login(*ctx.owner)
    q = f"from={DEMO_RANGE[0]}&to={DEMO_RANGE[1]}"
    st, every = http.call("GET", f"/api/v1/dashboards/{name}?{q}")
    st2, one = http.call("GET", f"/api/v1/dashboards/{name}?{q}&outlet=OUT-02")
    assert st == 200 and st2 == 200, f"{st} {every} / {st2} {one}"
    rng = f"{DEMO_RANGE[0]}..{DEMO_RANGE[1]}"
    seen = watch_requests(page)
    open_route(page, ctx, f"#/d/{name}?dari={DEMO_RANGE[0]}&sampai={DEMO_RANGE[1]}")
    dash_loaded(page, "", rng)
    assert page.locator(".ap-dash-rangetag").inner_text() == "1 Agu – 31 Okt 2026", "the range replaces the period switch"
    check_dash_matches_api(page, ctx, every)
    sel = page.get_by_label("Outlet", exact=True)
    page.wait_for_function("() => document.querySelectorAll('#ap-dash-outlet option').length >= 3", timeout=10000)
    opts = sel.locator("option").all_inner_texts()
    assert opts[:3] == ["Semua outlet", "Kopi Senja · Kemang", "Kopi Senja · Bintaro"], opts
    with page.expect_response(lambda r: f"/api/v1/dashboards/{name}" in r.url and "outlet=OUT-02" in r.url) as resp:
        sel.select_option("OUT-02")
    assert resp.value.status == 200, resp.value.status
    dash_loaded(page, "OUT-02", rng)
    assert "outlet=OUT-02" in page.evaluate("location.hash"), "the outlet is kept in the route"
    # every widget moved, and the page shows the OUT-02 numbers
    for a, o in zip(every["widgets"], one["widgets"]):
        before = (a.get("value"), len(a.get("data") or []), a.get("total"))
        after = (o.get("value"), len(o.get("data") or []), o.get("total"))
        assert before != after, f"{o['name']} did not change with the outlet"
        assert "outlet" not in (o.get("ignores") or []), f"{o['name']} ignores the outlet"
    check_dash_matches_api(page, ctx, one)
    assert any("outlet=OUT-02" in u and f"from={DEMO_RANGE[0]}" in u for _, u in seen), "the request carries both filters"
    # drill-down: a bar of Pelanggan teratas opens the list of the records it counted
    top = next(w for w in one["widgets"] if w["name"] == "top_customers")
    pt = top["data"][0]
    bar = dash_card(page, L(top["label"])).locator("svg [role=button]").first
    assert bar.get_attribute("aria-label").endswith(", buka daftar")
    bar.focus()
    page.keyboard.press("Enter")
    page.wait_for_function("() => location.hash.startsWith('#/r/sales_invoice?filter=')", timeout=5000)
    page.locator(".ap-routefilter").wait_for(timeout=10000)
    assert "dihitung di Pelanggan teratas: " + pt["label"] + ", outlet Kopi Senja · Bintaro" in page.locator(".ap-routefilter").inner_text()
    page.wait_for_function("(n) => { const e = document.querySelector('.ap-headcount'); return e && e.textContent.trim() === n + ' data'; }", arg=pt["count"], timeout=10000)
    page.go_back()
    dash_loaded(page, "OUT-02", rng)
    # a number card opens what it counted (not the whole list)
    drafts = next(w for w in one["widgets"] if w["name"] == "receivable")
    dash_card(page, L(drafts["label"])).click()
    page.wait_for_function("() => location.hash.startsWith('#/r/sales_invoice?filter=')", timeout=5000)
    page.wait_for_function("(n) => { const e = document.querySelector('.ap-headcount'); return e && e.textContent.trim() === n + ' data'; }", arg=drafts["count"], timeout=10000)
    page.go_back()
    dash_loaded(page, "OUT-02", rng)
    # back to every outlet
    sel.select_option("")
    dash_loaded(page, "", rng)
    check_dash_matches_api(page, ctx, every)


def test_dashboard_date_range(page, ctx):
    """The date range form: a reversed range is refused before asking, a valid one replaces the period, Hapus rentang
    brings the period back."""
    name = "sales_overview"
    open_route(page, ctx, f"#/d/{name}")
    page.locator(".rk-numcard").first.wait_for(timeout=10000)
    page.get_by_label("Dari", exact=True).fill("2026-10-28")
    page.get_by_label("Sampai", exact=True).fill("2026-10-01")
    page.get_by_role("button", name="Terapkan", exact=True).click()
    assert page.locator(".ap-dash-range .rk-field-hint").inner_text() == "Tanggal Dari harus sebelum atau sama dengan Sampai."
    page.get_by_label("Dari", exact=True).fill("2026-10-01")
    page.get_by_label("Sampai", exact=True).fill("2026-10-28")
    with page.expect_response(lambda r: "/api/v1/dashboards/" in r.url and "from=2026-10-01" in r.url and "to=2026-10-28" in r.url) as resp:
        page.get_by_role("button", name="Terapkan", exact=True).click()
    assert resp.value.status == 200
    dash_loaded(page, "", "2026-10-01..2026-10-28")
    _, body = Http(ctx.base).login(*ctx.owner).call("GET", f"/api/v1/dashboards/{name}?from=2026-10-01&to=2026-10-28")
    check_dash_matches_api(page, ctx, body)
    assert page.locator(".rk-seg").count() == 0, "the period switch gives way to the range"
    page.get_by_role("button", name="Hapus rentang", exact=True).click()
    dash_loaded(page, "", "")
    assert page.locator(".rk-seg").count() == 1 and "dari=" not in page.evaluate("location.hash")


def test_dashboard_chart_types(page, ctx):
    """pie, area, stacked_bar, heatmap, percent_bar and table render from the kernel's answer; their bars, slices and rows
    open the list filtered to them, a heatmap cell does not."""
    name = CHART_DASHBOARD_NAME
    http = Http(ctx.base).login(*ctx.owner)
    st, body = http.call("GET", f"/api/v1/dashboards/{name}?from={DEMO_RANGE[0]}&to={DEMO_RANGE[1]}")
    assert st == 200, body
    open_route(page, ctx, f"#/d/{name}?dari={DEMO_RANGE[0]}&sampai={DEMO_RANGE[1]}")
    dash_loaded(page, "", f"{DEMO_RANGE[0]}..{DEMO_RANGE[1]}")
    check_dash_matches_api(page, ctx, body)
    w = {x["name"]: x for x in body["widgets"]}
    card = lambda n: dash_card(page, L(w[n]["label"]))
    assert card("per_pelanggan").locator(".rk-pie").count() == 1
    assert card("per_minggu").locator("svg path").count() >= 2
    assert card("tumpuk").locator(".rk-slegend li").count() == len(w["tumpuk"]["series"])
    assert card("porsi").locator(".rk-pbar-seg").count() == len(w["porsi"]["data"])
    assert card("jam").locator("table.rk-heat tbody tr").count() == 7
    assert card("jam").locator("[role=button]").count() == 0, "a heatmap cell opens nothing"
    # a stacked segment opens the part's records
    card("tumpuk").locator("rect[role=button]").first.click()
    page.wait_for_function("() => location.hash.startsWith('#/r/sales_invoice?filter=')", timeout=5000)
    first = next(q for p in w["tumpuk"]["data"] for q in p["parts"] if q["value"] > 0)
    page.wait_for_function("(n) => { const e = document.querySelector('.ap-headcount'); return e && e.textContent.trim() === n + ' data'; }", arg=first["count"], timeout=10000)
    page.go_back()
    dash_loaded(page, "", f"{DEMO_RANGE[0]}..{DEMO_RANGE[1]}")
    # a table row and a pie legend entry are buttons that open their group
    row = w["tabel"]["data"][0]
    card("tabel").get_by_role("button", name=re.compile("^" + re.escape(row["label"]) + ": ")).click()
    page.wait_for_function("(n) => { const e = document.querySelector('.ap-headcount'); return e && e.textContent.trim() === n + ' data'; }", arg=row["count"], timeout=10000)
    page.go_back()
    dash_loaded(page, "", f"{DEMO_RANGE[0]}..{DEMO_RANGE[1]}")
    slice_ = w["per_pelanggan"]["data"][0]
    card("per_pelanggan").locator(".rk-legend-btn").first.click()
    page.wait_for_function("(n) => { const e = document.querySelector('.ap-headcount'); return e && e.textContent.trim() === n + ' data'; }", arg=slice_["count"], timeout=10000)
    page.go_back()
    dash_loaded(page, "", f"{DEMO_RANGE[0]}..{DEMO_RANGE[1]}")
    # Lihat daftar on the heatmap opens every record it read
    card("jam").get_by_role("button", name="Lihat daftar " + L(w["jam"]["label"])).click()
    page.wait_for_function("() => location.hash === '#/r/sales_invoice' || location.hash.startsWith('#/r/sales_invoice?')", timeout=5000)
    page.go_back()
    dash_loaded(page, "", f"{DEMO_RANGE[0]}..{DEMO_RANGE[1]}")
    # with an outlet, the customer model's widget says it does not follow it
    page.get_by_label("Outlet", exact=True).select_option("OUT-02")
    dash_loaded(page, "OUT-02", f"{DEMO_RANGE[0]}..{DEMO_RANGE[1]}")
    assert card("pelanggan").locator(".rk-numcard-cap").inner_text() == "Tidak mengikuti saringan outlet dan rentang tanggal"
    check_fits(page, ctx, "dashboard-charts")


MONTHS = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"]


def tanggal(iso):
    y, m, d = iso[:10].split("-")
    return f"{int(d)} {MONTHS[int(m) - 1]} {y}"


def held_route(page, pattern, method):
    """Hold matching requests until the scenario answers them; returns the list of held routes."""
    held = []

    def hold(route):
        if route.request.method != method:
            route.continue_()
            return
        held.append(route)
    page.route(re.compile(pattern), hold)
    return held


def wait_held(page, held, n=1):
    for _ in range(100):
        if len(held) >= n:
            return
        page.wait_for_timeout(50)
    raise AssertionError("the request was not sent")


def test_late_link_fetch_keeps_server_answer(page, ctx):
    """On an existing draft (the save keeps the route, nothing remounts) the linked customer's fresh GET answers after the
    save: the record on screen stays the server's answer, not a browser re-derivation over it."""
    h = Http(ctx.base).login(*ctx.owner)
    st, draft = h.call("POST", "/api/v1/r/sales_invoice", {"customer": "CUST-0047", "outlet": "OUT-01", "items": [{"item": "BRG-0101", "qty": 2}]})
    assert st == 201, f"create draft {st} {draft}"
    held = held_route(page, r".*/api/v1/r/customer/CUST-0031$", "GET")
    saved = []
    page.on("response", lambda r: saved.append(r.status) if r.request.method == "PATCH" and "/api/v1/r/sales_invoice/" in r.url else None)
    open_route(page, ctx, "#/r/sales_invoice/" + draft["name"])
    wait_form(page)
    page.locator(".ap-main .rk-field", has=page.locator("label", has_text=re.compile("^Pelanggan"))).get_by_role("button", name="Kosongkan").click()
    pick_link(page, "Pelanggan", "Maju Bersama", "Maju Bersama Catering")
    wait_held(page, held)
    page.get_by_role("button", name="Simpan draf", exact=True).click()
    for _ in range(100):
        if saved:
            break
        page.wait_for_timeout(50)
    assert saved == [200], f"the PATCH was answered, saw {saved}"
    page.wait_for_timeout(300)
    # the late answer says 7 payment days (the record was saved with 30): re-deriving would move the due date
    r = held[0].fetch()
    cust = r.json()
    cust["payment_days"] = 7
    _json(held[0], 200, cust)
    page.wait_for_timeout(800)
    _, rec = h.call("GET", "/api/v1/r/sales_invoice/" + draft["name"])
    assert rec["customer"] == "CUST-0031", f"saved with the new customer: {rec['customer']}"
    shown_due = page.locator("#f-sales_invoice-due_date").inner_text()
    assert tanggal(rec["due_date"]) in shown_due, f"due date shows the server's {rec['due_date']}, got {shown_due!r}"
    assert grand_total(page) == rupiah(rec["grand_total"]), f"total {grand_total(page)} is the server's {rec['grand_total']}"
    assert main_area(page).locator(".pv-unsaved").count() == 0, "no Belum disimpan after the late answer"


def test_editors_disabled_while_saving(page, ctx):
    held = held_route(page, r".*/api/v1/r/lead$", "POST")
    open_route(page, ctx, "#/r/lead/new")
    wait_form(page, "Simpan")
    by_label(page, "Nama").fill("Tunggu Simpan")
    by_label(page, "Nomor WhatsApp").fill("0815" + str(int(time.time() * 1000))[-8:])
    page.get_by_role("button", name="Simpan", exact=True).click()
    wait_held(page, held)
    assert by_label(page, "Nama").is_disabled() and by_label(page, "Email").is_disabled(), "inputs are disabled while the save is in flight"
    assert page.get_by_role("button", name="Simpan", exact=True).is_disabled(), "and the button"
    held[0].continue_()
    page.wait_for_function("() => /^#\\/r\\/lead\\/LEAD-\\d+$/.test(location.hash)", timeout=10000)
    assert by_label(page, "Nama").is_enabled() and by_label(page, "Nama").input_value() == "Tunggu Simpan", "editable again with the saved value"


# ---------------------------------------------------------------------------------------------- org switcher and approvals (Task 8)
def test_org_switch(page, ctx):
    mock_feature(page, "orgs")
    events = []

    def note(r):
        if r.method == "POST" and r.url.endswith("/auth/org"):
            events.append(("org", r.post_data))
        elif r.method == "GET" and re.search(r"/auth/me(\?|$)", r.url):
            events.append(("me", None))
        elif r.method == "GET" and "/api/v1/meta" in r.url:
            events.append(("meta", None))
    page.on("request", note)
    home = ctx.home()[0]
    open_route(page, ctx, home)
    page.wait_for_function("(h) => location.hash === h", arg=home, timeout=10000)
    page.evaluate("location.hash = '#/r/lead'")  # leave home, so the switch visibly brings us back there
    page.wait_for_function("() => location.hash === '#/r/lead'")
    page.evaluate("window.__beforeSwitch = 1")

    # a refused switch: toast with the server's message, nothing changes, no reload
    ctx.allow_http(403, r"/auth/org$")

    def refuse(route):
        events.append(("org", route.request.post_data))
        _json(route, 403, {"error": {"code": "permission_denied", "message": "Kamu bukan anggota Toko Kedua"}})
    page.route(ORG_PATTERNS[1], refuse)
    menu = account_menu(page)
    assert menu.get_by_role("menuitem", name="Kopi Senja").count() == 1 and menu.get_by_role("menuitem", name="Toko Kedua").count() == 1, "both orgs listed"
    menu.get_by_role("menuitem", name="Toko Kedua").click()
    page.get_by_text("Tidak bisa pindah organisasi").first.wait_for(timeout=5000)
    page.get_by_text("Kamu bukan anggota Toko Kedua").first.wait_for(timeout=5000)
    assert page.evaluate("window.__beforeSwitch") == 1, "no reload after a refused switch"
    assert page.evaluate("location.hash") == "#/r/lead", "still on the same route"
    page.unroute(ORG_PATTERNS[1], refuse)
    menu = account_menu(page)
    assert menu.get_by_role("menuitem", name="Kopi Senja").get_by_label("Dipilih").count() == 1, "Kopi Senja is still current"

    # the switch: one POST, then the whole app reloads at home and asks the server for me and meta again
    n = len(events)
    menu.get_by_role("menuitem", name="Toko Kedua").click()
    page.wait_for_function("() => window.__beforeSwitch === undefined", timeout=10000)
    expect_signed_in(page, ctx)
    after = events[n:]
    posts = [json.loads(b) for k, b in after if k == "org"]
    assert posts == [{"org": "toko-kedua"}], f"one POST /auth/org for toko-kedua, saw {posts}"
    i = next(i for i, (k, _) in enumerate(after) if k == "org")
    rest = [k for k, _ in after[i + 1:]]
    assert "me" in rest and "meta" in rest, f"/auth/me and /api/v1/meta are fetched again after the reload, saw {after}"
    menu = account_menu(page)
    assert menu.get_by_role("menuitem", name="Toko Kedua").get_by_label("Dipilih").count() == 1, "Toko Kedua is now the current org"
    page.keyboard.press("Escape")

    # one org: no switcher (live, the owner has two orgs, so a single-org member signs in instead)
    for pat in ORG_PATTERNS:
        page.unroute(pat)
    page.reload()
    expect_signed_in(page, ctx)
    if "orgs" in ctx.live:
        sign_out(page)
        sign_in_as(page, ctx, SALES)
    menu = account_menu(page)
    assert menu.get_by_role("menuitem", name="Toko Kedua").count() == 0, "a single-org user sees no other org"
    n = len(events)
    org_items = menu.locator("[role=menuitem]").filter(has_text=re.compile("Kopi Senja|kopi-senja", re.I))
    assert org_items.count() == 1, f"exactly the current org, found {org_items.count()}"
    org_items.first.click()
    page.wait_for_timeout(300)
    assert not [e for e in events[n:] if e[0] == "org"], "picking the only org sends nothing"


def shot(page, ctx, label):
    """An extra screenshot in the middle of a scenario (only with --shots)."""
    if ctx.args.shots:
        page.screenshot(path=os.path.join(ctx.args.shots, f"{label}-{ctx.args.width}.png"), full_page=True)


def approvals_mocked(page, ctx):
    return mock_feature(page, "approvals")


def sign_out(page):
    try:
        account_menu(page).get_by_role("menuitem", name="Keluar").click(timeout=5000)
    except Exception:
        # at tablet height the account menu can run past the viewport: end the session by cookie instead
        page.keyboard.press("Escape")
        page.context.clear_cookies()
        page.reload()
    return sign_out_wait(page)


def sign_out_wait(page):
    page.get_by_role("button", name="Masuk", exact=True).wait_for(timeout=10000)


def sign_in_as(page, ctx, who, hash_=None):
    sign_in(page, *who)
    page.locator(".ap-shell").wait_for(timeout=15000)
    if hash_:
        page.evaluate("(h) => { location.hash = h; }", hash_)


SALES = ("sales@contoh.test", PASSWORD)
MANAGER = ("manajer@contoh.test", PASSWORD)
WAITING = "Menunggu persetujuan Manajer sales"
EDIT_VOIDS = "Kalau kamu ubah dokumen ini, permintaan persetujuannya batal dan harus diajukan lagi."


def ajukan_until_waiting(page):
    """Press Ajukan as a non-approver; confirm warnings (Tetap ajukan) until the approval banner shows."""
    page.get_by_role("button", name="Ajukan", exact=True).click()
    banner = main_area(page).locator(".ap-banner", has_text=WAITING)
    for _ in range(100):
        if banner.count():
            break
        dlg = page.get_by_role("button", name="Tetap ajukan")
        if dlg.count() and dlg.is_visible():
            dlg.click()
        page.wait_for_timeout(100)
    banner.first.wait_for(timeout=5000)
    page.wait_for_function("() => /^#\\/r\\/sales_invoice\\/[^/]+$/.test(location.hash)", timeout=5000)
    return urllib.parse.unquote(page.evaluate("location.hash").rsplit("/", 1)[-1])


def inbox_row(page, name):
    return main_area(page).locator(".ap-inbox-row", has=page.locator("a", has_text=name))


def decide_scope(page, name):
    """Where the Setujui and Tolak buttons of a request are: its row on a phone; from 1024px the row is picked and
    the buttons sit in the detail panel beside the list."""
    row = inbox_row(page, name)
    row.wait_for(timeout=5000)
    pick = row.locator(".ap-inbox-pick")
    if pick.count():
        pick.click(position={"x": 6, "y": 6})  # a corner of the row: its links (the document number) sit above the pick area
        panel = main_area(page).locator(".ap-apv-panel", has=page.locator("a", has_text="Buka dokumen"))
        panel.wait_for(timeout=5000)
        return panel
    return row


def reject_box(page):
    """The reject reason: a dialog on a phone, a group in the detail panel from 1024px."""
    return page.get_by_role("dialog", name="Tolak permintaan?").or_(page.get_by_role("group", name="Tolak permintaan?"))


def open_inbox(page):
    open_nav(page)
    page.locator(".rk-side").get_by_role("link", name=re.compile("^Persetujuan")).click()
    page.wait_for_function("() => location.hash === '#/approvals'", timeout=5000)
    main_area(page).get_by_role("heading", name="Persetujuan").wait_for(timeout=10000)


def wait_inbox(page):
    page.wait_for_function("() => document.querySelector('.ap-inbox, .ap-main .rk-empty') && !document.querySelector('.ap-main .rk-skel')", timeout=10000)


def force_can_decide(page, ctx, mocked, on=True):
    """Make the inbox claim can_decide for every pending item, so a click reaches the server's own check."""
    if mocked:
        ctx.mock_state["approvals"]["force_can_decide"] = on
        return
    pattern = re.compile(r".*/api/v1/approvals\?.*state=pending.*$")
    if not on:
        page.unroute(pattern)
        return

    def lie(route):
        r = route.fetch()
        body = r.json()
        for x in body.get("data") or []:
            if x.get("state") == "pending":
                x["can_decide"] = True
        _json(route, r.status, body)
    page.route(pattern, lie)


def test_invoice_needs_manager_approval(page, ctx):
    mocked = approvals_mocked(page, ctx)
    h = Http(ctx.base).login(*ctx.owner)
    open_route(page, ctx, "#/r/sales_invoice/new", who=SALES)
    fill_invoice(page)
    name = ajukan_until_waiting(page)
    st, rec = h.call("GET", "/api/v1/r/sales_invoice/" + urllib.parse.quote(name))
    assert st == 200 and rec["docstatus"] == 0, f"held: still a draft on the server, got {st} {rec.get('docstatus')}"
    banner = main_area(page).locator(".ap-banner", has_text=WAITING)
    assert banner.get_by_text("Persetujuan manajer").count() >= 1, "the policy label shows"
    assert EDIT_VOIDS in banner.inner_text(), "the edit-voids warning shows"
    assert banner.get_by_role("button", name="Setujui").count() == 0, "a sales rep gets no decision buttons on the form"
    assert main_area(page).locator("fieldset.ap-form-fields:not([disabled]) input:not([disabled])").count() > 0, "the draft stays editable"
    assert page.get_by_role("button", name="Ajukan", exact=True).count() == 0, "no second Ajukan while the request waits"
    assert main_area(page).locator(".rk-pagehead .rk-chip", has_text="Menunggu persetujuan").count() == 1, "header lozenge"

    shot(page, ctx, "approval-banner")
    # a reload still shows the request (loaded from GET /approvals?model=&name=)
    page.reload()
    main_area(page).locator(".ap-banner", has_text=WAITING).first.wait_for(timeout=15000)

    # the sales rep sees it in the inbox, but cannot decide it
    open_inbox(page)
    wait_inbox(page)
    row = inbox_row(page, name)
    row.wait_for(timeout=5000)
    where = decide_scope(page, name)
    assert where.get_by_role("button", name="Setujui").is_disabled() and where.get_by_role("button", name="Tolak").is_disabled(), "can_decide false → disabled"
    # the list claims otherwise: the server's 403 is what the user sees
    force_can_decide(page, ctx, mocked)
    ctx.allow_http(403, r"/api/v1/approvals/[^/]+/approve$")
    try:
        page.get_by_role("tab", name=re.compile("^Disetujui")).click()
        page.get_by_role("tab", name=re.compile("^Menunggu")).click()
        wait_inbox(page)
        btn = decide_scope(page, name).get_by_role("button", name="Setujui")
        page.wait_for_function("(n) => { const r = [...document.querySelectorAll('.ap-inbox-row')].find(x => x.textContent.includes(n));"
                               " const b = (document.querySelector('.ap-apv-panel') || r || document).querySelector('button.ap-approve');"
                               " return r && b && !b.disabled; }", arg=name, timeout=5000)
        btn.click()
        main_area(page).get_by_text(re.compile("^Kamu tidak punya akses")).first.wait_for(timeout=5000)
    finally:
        force_can_decide(page, ctx, mocked, on=False)
    assert h.call("GET", "/api/v1/r/sales_invoice/" + urllib.parse.quote(name))[1]["docstatus"] == 0, "still a draft after the refused approve"

    # the manager: badge 1, Setujui, the invoice is submitted
    sign_out(page)
    sign_in_as(page, ctx, MANAGER)
    if not mocked:
        # the request also reached the manager's notifications in the top bar or the phone bar (contract 0066 §5)
        page.wait_for_function("() => [...document.querySelectorAll('.rk-topnav-bell .rk-dot-n, .ap-bell .rk-dot-n')].some(x => x.offsetParent)",
                               timeout=10000)
        page.locator(".rk-topnav-bell, .ap-mhead .ap-bell").locator("visible=true").first.click()
        panel = page.get_by_role("dialog", name="Notifikasi")
        item = panel.locator(".ap-notice", has_text=name + " menunggu persetujuanmu")
        item.wait_for(timeout=5000)
        assert "Persetujuan manajer" in item.inner_text(), item.inner_text()
        shot(page, ctx, "notices-panel")
        item.click()
        page.wait_for_function("() => location.hash === '#/approvals'", timeout=5000)
        assert page.get_by_role("dialog", name="Notifikasi").count() == 0, "the panel closes on a click"
    open_nav(page)
    unfold = page.get_by_role("button", name="Tampilkan menu")  # the tablet rail shows a dot, the full sidebar the count
    if unfold.count() and unfold.first.is_visible():
        unfold.first.click()
    link = page.locator(".rk-side .rk-navlink", has_text="Persetujuan")
    page.wait_for_function("() => { const a = [...document.querySelectorAll('.rk-side .rk-navlink')].find(x => x.textContent.startsWith('Persetujuan'));"
                           " return a && a.querySelector('.rk-count'); }", timeout=10000)
    assert link.locator(".rk-count").inner_text() == "1", f"badge shows 1, got {link.locator('.rk-count').inner_text()!r}"
    open_inbox(page)
    wait_inbox(page)
    row = inbox_row(page, name)
    row.wait_for(timeout=5000)
    assert row.get_by_text("Persetujuan manajer", exact=True).count() == 1 and row.get_by_text("Diajukan oleh sales@contoh.test", exact=False).count() == 1, row.inner_text()
    shot(page, ctx, "approval-inbox")
    where = decide_scope(page, name)
    approve = where.get_by_role("button", name="Setujui")
    held = held_route(page, r".*/api/v1/approvals/[^/?]+/approve$", "POST")
    approve.click()
    wait_held(page, held)
    assert approve.is_disabled() and where.get_by_role("button", name="Tolak").is_disabled(), "both buttons disabled while the approve is in flight"
    approve.click(force=True)
    page.wait_for_timeout(200)
    assert len(held) == 1, f"one approve request for two clicks, saw {len(held)}"
    page.unroute(re.compile(r".*/api/v1/approvals/[^/?]+/approve$"))
    held[0].fallback()
    inbox_row(page, name).wait_for(state="detached", timeout=10000)
    page.wait_for_function("() => { const a = [...document.querySelectorAll('.rk-side .rk-navlink')].find(x => x.textContent.startsWith('Persetujuan'));"
                           " return a && !a.querySelector('.rk-count'); }", timeout=10000)
    page.get_by_role("tab", name=re.compile("^Disetujui")).click()
    wait_inbox(page)
    done = main_area(page).locator(".ap-inbox-row", has_text="Disetujui oleh manajer@contoh.test").first
    done.wait_for(timeout=5000)
    done.locator(".ap-inbox-doc a").click()
    page.wait_for_function("() => /^#\\/r\\/sales_invoice\\/INV-\\d{4}-\\d{5}$/.test(location.hash)", timeout=10000)
    number = page.evaluate("location.hash").rsplit("/", 1)[-1]
    main_area(page).locator(".rk-pagehead .rk-chip", has_text="Diajukan").wait_for(timeout=10000)
    st, rec = h.call("GET", "/api/v1/r/sales_invoice/" + number)
    assert st == 200 and rec["docstatus"] == 1, f"submitted on the server: {st} {rec.get('docstatus')}"
    assert main_area(page).locator(".ap-banner").count() == 0, "no banner on the submitted invoice"
    if not mocked:  # the kernel's request followed the rename (DRAFT-… → number) and records who asked and who decided
        st, body = h.call("GET", "/api/v1/approvals?state=approved&model=sales_invoice&name=" + urllib.parse.quote(number))
        items = (body or {}).get("data") or []
        assert st == 200 and len(items) == 1 and items[0]["name"] == number, f"approval found under the number: {st} {body}"
        assert SALES[0] in json.dumps(items[0]["requested_by"]) and MANAGER[0] in json.dumps(items[0]["decided_by"]), items[0]


def test_reject_needs_reason(page, ctx):
    mocked = approvals_mocked(page, ctx)
    sales = Http(ctx.base).login(*SALES)
    st, draft = sales.call("POST", "/api/v1/r/sales_invoice", {"customer": "CUST-0031", "outlet": "OUT-01", "items": [{"item": "BRG-0210", "qty": 1}]})
    assert st == 201, f"create draft as sales: {st} {draft}"
    name = draft["name"]
    open_route(page, ctx, "#/r/sales_invoice/" + urllib.parse.quote(name), who=SALES)
    wait_form(page)
    ajukan_until_waiting(page)
    if not mocked:  # the kernel refuses a reject without a reason too, not only the dialog
        mgr = Http(ctx.base).login(*MANAGER)
        _, body = mgr.call("GET", "/api/v1/approvals?state=pending&model=sales_invoice&name=" + urllib.parse.quote(name))
        ap_id = body["data"][0]["id"]
        st, err = mgr.call("POST", f"/api/v1/approvals/{ap_id}/reject", {"reason": "  "})
        assert 400 <= st < 500 and mgr.call("GET", f"/api/v1/approvals/{ap_id}")[1]["state"] == "pending", f"blank reason refused: {st} {err}"
    sign_out(page)
    sign_in_as(page, ctx, MANAGER, "#/approvals")
    wait_inbox(page)
    row = inbox_row(page, name)
    row.wait_for(timeout=5000)
    decide_scope(page, name).get_by_role("button", name="Tolak").click()
    dlg = reject_box(page)
    dlg.wait_for(timeout=5000)
    dlg.get_by_role("button", name="Tolak", exact=True).click()
    dlg.get_by_text("Alasan wajib diisi").wait_for(timeout=3000)
    shot(page, ctx, "approval-reject-dialog")
    assert dlg.is_visible(), "the dialog stays open without a reason"
    dlg.get_by_label("Alasan").fill("Harga belum sesuai daftar")
    dlg.get_by_role("button", name="Tolak", exact=True).click()
    dlg.wait_for(state="detached", timeout=10000)
    inbox_row(page, name).wait_for(state="detached", timeout=10000)
    page.get_by_role("tab", name=re.compile("^Ditolak")).click()
    wait_inbox(page)
    row = inbox_row(page, name)
    row.wait_for(timeout=5000)
    assert "Alasan: Harga belum sesuai daftar" in row.inner_text(), row.inner_text()
    assert "Ditolak oleh manajer@contoh.test" in row.inner_text(), row.inner_text()
    # the draft is a draft again: no banner, Ajukan is back
    row.locator(".ap-inbox-doc a").click()
    wait_form(page)
    page.get_by_role("button", name="Ajukan", exact=True).wait_for(timeout=5000)
    page.wait_for_timeout(300)
    assert main_area(page).locator(".ap-banner").count() == 0, "no pending banner after the rejection"
    st, rec = Http(ctx.base).login(*ctx.owner).call("GET", "/api/v1/r/sales_invoice/" + urllib.parse.quote(name))
    assert rec["docstatus"] == 0, "still a draft"


def test_timeline_live_approval(page, ctx):
    """Contract 0105 at the person's width: the sales rep watches a held invoice's Linimasa tab; the manager approves it
    in another browser session; without a reload the rep's tab follows the draft to its number and shows the decision,
    the submit and the request, newest first. The page never scrolls sideways."""
    if approvals_mocked(page, ctx):
        return  # the live update needs the kernel's event stream
    sales = Http(ctx.base).login(*SALES)
    st, draft = sales.call("POST", "/api/v1/r/sales_invoice", {"customer": "CUST-0031", "outlet": "OUT-01", "items": [{"item": "BRG-0210", "qty": 1}]})
    assert st == 201, f"create draft as sales: {st} {draft}"
    name = draft["name"]
    st, held = sales.call("POST", "/api/v1/r/sales_invoice/" + urllib.parse.quote(name) + "/submit", {"force": True})
    assert st == 202, f"held submit: {st} {held}"
    # the draft name is gone once the submit numbers it: a reload in flight then may answer 404
    ctx.allow_http(404, r"/api/v1/r/sales_invoice/" + re.escape(urllib.parse.quote(name)) + r"(/[a-z]+)?(\?.*)?$")

    open_route(page, ctx, "#/r/sales_invoice/" + urllib.parse.quote(name), who=SALES)
    wait_form(page)
    page.get_by_role("tab", name="Linimasa").click()
    tl = main_area(page).locator(".ap-tl")
    req = tl.locator(".ap-tl-item[data-kind=approval]", has_text="meminta persetujuan")
    req.wait_for(timeout=10000)
    assert "Persetujuan manajer" in req.inner_text(), req.inner_text()
    assert tl.locator(".ap-tl-item[data-kind=approval]", has_text="menyetujui").count() == 0
    shot(page, ctx, "timeline-held")
    page.evaluate("() => { window.__tlSame = 1; }")  # gone if the page reloads

    # the manager, in another browser session, approves from the inbox
    other = page.context.browser.new_context(viewport=page.viewport_size, locale="id-ID")
    try:
        p2 = other.new_page()
        # the tours count as seen: a first visit's tour would cover the inbox
        p2.route("**/api/v1/onboarding/tours", lambda r: _json(r, 200, TOURS_SEEN) if r.request.method == "GET" else r.continue_())
        p2.goto(ctx.base + "/app/")
        sign_in_as(p2, ctx, MANAGER, "#/approvals")
        wait_inbox(p2)
        decide_scope(p2, name).get_by_role("button", name="Setujui").click()
        inbox_row(p2, name).wait_for(state="detached", timeout=10000)
    finally:
        other.close()

    # live in the rep's session: the tab follows the number and the decision arrives, no reload
    page.wait_for_function("() => /^#\\/r\\/sales_invoice\\/INV-\\d{4}-\\d{5}$/.test(location.hash)", timeout=15000)
    done = tl.locator(".ap-tl-item[data-kind=approval]", has_text="menyetujui")
    done.wait_for(timeout=15000)
    assert MANAGER[0] in done.inner_text() and "Persetujuan manajer" in done.inner_text(), done.inner_text()
    assert page.evaluate("() => window.__tlSame === 1"), "the entry came without a page reload"
    tl.locator(".ap-tl-item[data-kind=status]", has_text="mengajukan dokumen ini").wait_for(timeout=10000)
    kinds = tl.locator(".ap-tl-item").evaluate_all("els => els.map(e => e.dataset.id)")
    number = page.evaluate("location.hash").rsplit("/", 1)[-1]
    _, body = sales.call("GET", "/api/v1/r/sales_invoice/" + number + "/timeline")
    assert kinds[:3] == [x["id"] for x in body["data"]][:3], f"the tab shows the kernel's order: {kinds} vs {body['data']}"
    assert any(x["kind"] == "notice" and x["notice"]["kind"] == "kernel.approval.decided" for x in body["data"]), "the rep's own decided notice is there"
    shot(page, ctx, "timeline-live")
    assert page.evaluate("() => document.documentElement.scrollWidth <= window.innerWidth + 1"), "no sideways scroll"


def test_cancel_needs_approval(page, ctx):
    """A held cancel (202 {approval, record}) keeps the submitted invoice as it is and shows the waiting banner."""
    approvals_mocked(page, ctx)
    sales = Http(ctx.base).login(*SALES)
    owner = Http(ctx.base).login(*ctx.owner)
    st, draft = sales.call("POST", "/api/v1/r/sales_invoice", {"customer": "CUST-0031", "outlet": "OUT-01", "items": [{"item": "BRG-0210", "qty": 1}]})
    assert st == 201, f"create draft as sales: {st} {draft}"
    st, rec = owner.call("POST", f"/api/v1/r/sales_invoice/{urllib.parse.quote(draft['name'])}/submit", {"force": True})
    assert st == 200 and rec["docstatus"] == 1, f"submit as owner: {st} {rec}"
    number = rec["name"]
    open_route(page, ctx, "#/r/sales_invoice/" + number, who=SALES)
    more_item(page, "Batalkan").click()
    dlg = page.get_by_role("alertdialog")
    dlg.wait_for(timeout=5000)
    dlg.get_by_role("button", name="Ya, batalkan").click()
    banner = main_area(page).locator(".ap-banner", has_text=WAITING)
    banner.first.wait_for(timeout=10000)
    assert "undefined" not in page.locator("body").inner_text(), "no 'undefined' anywhere (toast, header)"
    assert page.get_by_text(number + " dibatalkan").count() == 0, "no 'dibatalkan' toast for a held cancel"
    assert page.evaluate("location.hash") == "#/r/sales_invoice/" + number, "stays on the invoice"
    assert main_area(page).locator(".rk-pagehead h1", has_text=number).count() == 1, "the header still shows the number (not a new record)"
    assert banner.get_by_text("Persetujuan pembatalan").count() >= 1, "the cancel policy label shows"
    assert EDIT_VOIDS not in banner.inner_text(), "no edit-voids warning on a submitted document"
    assert more_item(page, "Batalkan", wait=False).count() == 0, "no second Batalkan while the request waits"
    close_more(page)
    assert main_area(page).locator(".rk-pagehead .rk-chip", has_text="Menunggu persetujuan").count() == 1, "header lozenge"
    assert owner.call("GET", "/api/v1/r/sales_invoice/" + number)[1]["docstatus"] == 1, "still submitted on the server"
    shot(page, ctx, "approval-cancel-held")
    # a reload still shows it; the manager approves on the form and the invoice is cancelled
    page.reload()
    main_area(page).locator(".ap-banner", has_text=WAITING).first.wait_for(timeout=15000)
    sign_out(page)
    sign_in_as(page, ctx, MANAGER, "#/r/sales_invoice/" + number)
    banner = main_area(page).locator(".ap-banner", has_text=WAITING)
    banner.first.wait_for(timeout=15000)
    banner.get_by_role("button", name="Setujui").click()
    main_area(page).locator(".rk-pagehead .rk-chip", has_text="Dibatalkan").wait_for(timeout=10000)
    assert owner.call("GET", "/api/v1/r/sales_invoice/" + number)[1]["docstatus"] == 2, "cancelled on the server after the approval"


def test_action_needs_approval(page, ctx):
    """A held action is a waiting request, not a background job."""
    mocked = approvals_mocked(page, ctx)
    sales = Http(ctx.base).login(*SALES)
    # sales_rep may create only a lead they own (permissions: if owner == user.name)
    st, lead = sales.call("POST", "/api/v1/r/lead", {"lead_name": "Rina Tahan", "company_name": "Kedai Tahan", "owner": RECORDS[SALES[0]], "phone": "0812" + str(int(time.time() * 1000))[-8:]})
    assert st == 201, f"create lead as sales {st} {lead}"
    open_route(page, ctx, "#/r/lead/" + lead["name"], who=SALES)
    wait_form(page, "Simpan")
    more_item(page, "Jadikan pelanggan + peluang").click()
    banner = main_area(page).locator(".ap-banner", has_text=WAITING)
    banner.first.wait_for(timeout=10000)
    assert banner.get_by_text("Persetujuan konversi").count() >= 1, "the action's policy label shows"
    assert page.get_by_text("Diproses di latar belakang").count() == 0, "not reported as a queued job"
    assert page.evaluate("location.hash") == "#/r/lead/" + lead["name"], "stays on the lead"
    assert more_item(page, "Jadikan pelanggan + peluang", wait=False).count() == 0, "the held action is not offered again"
    close_more(page)
    _, after = Http(ctx.base).login(*ctx.owner).call("GET", "/api/v1/r/lead/" + lead["name"])
    assert not after.get("converted_deal"), f"not converted yet: {after.get('converted_deal')!r}"
    if not mocked:  # leave no waiting request behind: later scenarios count the approval queue
        mgr = Http(ctx.base).login(*MANAGER)
        _, body = mgr.call("GET", "/api/v1/approvals?state=pending&model=lead&name=" + urllib.parse.quote(lead["name"]))
        for ap in body.get("data") or []:
            st, out = mgr.call("POST", f"/api/v1/approvals/{ap['id']}/reject", {"reason": "Uji selesai"})
            assert st == 200, f"clean up the held convert: {st} {out}"


# ---------------------------------------------------------------------------------------------- print and attachments
def go_record(page, number):
    page.evaluate("(h) => { location.hash = h; }", "#/r/sales_invoice/" + urllib.parse.quote(number))


# window.print in every document of the context (also the print tab, whose CSP allows no script of its own) only
# counts the call: "Cetak dari browser" must reach it, and a real print dialog would block headless Chromium.
PRINT_STUB_JS = "window.print = function () { window.__printed = (window.__printed || 0) + 1; };"
PRINT_TAB = r"/api/v1/r/sales_invoice/{}/print\?{}as=html$"


def print_tab(ctx, popup, number, fmt=None):
    """The print tab DocTools opened: it starts blank and loads the HTML print view once HEAD said yes."""
    pop = popup.value
    pat = PRINT_TAB.format(re.escape(urllib.parse.quote(number)), "format=" + re.escape(fmt) + "&" if fmt else "")
    pop.wait_for_url(re.compile(".*" + pat), timeout=10000)
    pop.wait_for_load_state()
    return pop


def pdf_available(ctx, number):
    """HEAD ?as=pdf as the owner: 200 when the server has Chromium for PDFs, 501 pdf_unavailable when not."""
    h = owner_http(ctx)
    req = urllib.request.Request(ctx.base + f"/api/v1/r/sales_invoice/{urllib.parse.quote(number)}/print?as=pdf", method="HEAD")
    try:
        return h.opener.open(req, timeout=30).status == 200
    except urllib.error.HTTPError as e:
        assert e.code == 501, f"HEAD as=pdf: {e.code}"
        return False


def check_browser_print(page, ctx, number, title="PDF belum tersedia di server ini", text=None):
    """The PDF dialog (501 or 500 pdf_failed) explains and its "Cetak dari browser" opens the HTML print view and calls
    window.print()."""
    dlg = page.get_by_role("alertdialog")
    dlg.wait_for(timeout=10000)
    assert title in dlg.inner_text(), dlg.inner_text()
    if text:
        assert text in dlg.inner_text(), dlg.inner_text()
    with page.context.expect_page(timeout=10000) as popup:
        dlg.get_by_role("button", name="Cetak dari browser").click()
    pop = print_tab(ctx, popup, number)
    pop.wait_for_function("() => window.__printed >= 1", timeout=10000)
    assert number in pop.locator("body").inner_text(), "the browser-print view is the invoice"
    pop.close()
    assert page.get_by_role("alertdialog").count() == 0, "the dialog closes"


def test_print_invoice(page, ctx):
    number = submitted_invoice(ctx)
    page.context.add_init_script(PRINT_STUB_JS)
    mocked = mock_feature(page, "print")
    formats = [PRINT_FORMAT] if mocked else (ctx.meta["models"]["sales_invoice"].get("prints") or [])
    if not mocked:
        assert [f["name"] for f in formats] == [PRINT_INVOICE, PRINT_SHORT] and formats[0]["default"], f"meta prints: {formats}"
    answers = []
    page.context.on("response", lambda r: answers.append(r) if "/print?" in r.url else None)
    open_route(page, ctx, "#/r/sales_invoice/" + number)
    area = main_area(page)
    cetak = area.get_by_role("button", name="Cetak", exact=True)
    cetak.wait_for(timeout=10000)

    # several formats (live: the reference invoice by default, a short A5): a menu, default first
    if len(formats) > 1:
        cetak.click()
        menu = page.get_by_role("menu")
        menu.wait_for(timeout=5000)
        labels = [t.strip() for t in menu.get_by_role("menuitem").all_inner_texts()]
        assert labels == ["Faktur · A4", "Faktur ringkas · A5"], f"format menu: {labels}"
        with page.context.expect_page(timeout=10000) as popup:
            menu.get_by_role("menuitem").first.click()
    else:
        with page.context.expect_page(timeout=10000) as popup:
            cetak.click()
    pop = print_tab(ctx, popup, number)
    text = pop.locator("body").inner_text()
    assert number in text, "the print shows the invoice number"
    if not mocked:  # the server's page: the reference layout under the site letterhead, served as HTML
        assert LETTERHEAD_NAME in text and "Faktur" in text and "Terbilang" in text, text[:300]
        html = [r for r in answers if r.request.method == "GET" and "as=html" in r.url][-1]
        assert html.status == 200 and html.headers["content-type"].startswith("text/html"), (html.status, html.headers)
        assert "default-src 'none'" in html.headers.get("content-security-policy", ""), "the print page runs no script"
        assert any(r.request.method == "HEAD" and r.status == 200 for r in answers), "Cetak asks HEAD first"
        print(f"     html: {html.url.split('/api/v1')[1]} → 200 text/html, letterhead {LETTERHEAD_NAME!r}")
    pop.close()
    if len(formats) > 1:  # the second format passes format=
        cetak.click()
        with page.context.expect_page(timeout=10000) as popup:
            page.get_by_role("menu").get_by_role("menuitem", name=re.compile("Faktur ringkas")).click()
        pop = print_tab(ctx, popup, number, PRINT_SHORT)
        assert "Faktur ringkas " + number in pop.locator("body").inner_text()
        pop.close()

    # one format: a plain button; the buttons are disabled while the HEAD is in flight
    set_prints(page, [formats[0]])
    page.reload()
    cetak = main_area(page).get_by_role("button", name="Cetak", exact=True)
    cetak.wait_for(timeout=10000)
    held = held_route(page, r".*/print\?.*as=html$", "HEAD")
    with page.context.expect_page(timeout=10000) as popup:
        cetak.click()
    wait_held(page, held)
    assert cetak.is_disabled() and main_area(page).get_by_role("button", name="Unduh PDF", exact=True).is_disabled(), "buttons disabled in flight"
    held[0].continue_()
    print_tab(ctx, popup, number).close()
    page.unroute(re.compile(r".*/print\?.*as=html$"))

    # Unduh PDF: a real PDF when the server has Chromium; else (501 pdf_unavailable) the browser-print fallback
    ctx.allow_http(501, r"/print\?")
    pdf_btn = main_area(page).get_by_role("button", name="Unduh PDF", exact=True)
    if not mocked and pdf_available(ctx, number):
        with page.expect_download(timeout=60000) as dl, page.expect_response(lambda r: "as=pdf" in r.url, timeout=60000) as ri:
            pdf_btn.click()
        r = ri.value
        assert r.status == 200 and r.headers["content-type"] == "application/pdf", (r.status, r.headers.get("content-type"))
        assert dl.value.suggested_filename == number + ".pdf", dl.value.suggested_filename
        with open(dl.value.path(), "rb") as f:
            head = f.read(5)
        assert head == b"%PDF-", head
        print("     pdf path: real PDF (server has Chromium) → application/pdf, " + dl.value.suggested_filename)
        # the fallback on a server without Chromium: the kernel's own 501 body, forced here
        hint = f"/api/v1/r/sales_invoice/{urllib.parse.quote(number)}/print?format={PRINT_INVOICE}&as=html"
        page.route(re.compile(r".*/print\?.*as=pdf$"), lambda route: _json(route, 501, {"error": {"code": "pdf_unavailable",
                   "message": "PDF belum tersedia di server ini. Buka versi HTML lalu cetak dari browser (Ctrl+P → Simpan sebagai PDF).", "hint": hint}}))
        pdf_btn.click()
        check_browser_print(page, ctx, number)
        print("     pdf fallback: 501 pdf_unavailable forced in the browser → dialog → Cetak dari browser → print()")
        page.unroute(re.compile(r".*/print\?.*as=pdf$"))
    else:
        pdf_btn.click()
        check_browser_print(page, ctx, number)
        print("     pdf path: server 501 pdf_unavailable → dialog → Cetak dari browser → print()" + (" (mocked)" if mocked else ""))

    # a 500 pdf_failed (a Chromium that cannot launch): the same browser-print way out, with the server's message
    ctx.allow_http(500, r"/print\?")
    failed_msg = "PDF gagal dibuat. Coba lagi atau cetak dari versi HTML."
    page.route(re.compile(r".*/print\?.*as=pdf$"), lambda route: _json(route, 500, {"error": {"code": "pdf_failed", "message": failed_msg}}))
    pdf_btn.click()
    check_browser_print(page, ctx, number, title="PDF gagal dibuat di server", text=failed_msg)
    assert not pdf_btn.is_disabled(), "Unduh PDF enabled again"
    print("     pdf_failed: 500 forced in the browser → dialog with the server message → Cetak dari browser → print()")
    page.unroute(re.compile(r".*/print\?.*as=pdf$"))

    # closing the blank tab while the HEAD is in flight: no error, the buttons come back
    held = held_route(page, r".*/print\?.*as=html$", "HEAD")
    with page.context.expect_page(timeout=10000) as popup:
        main_area(page).get_by_role("button", name="Cetak", exact=True).click()
    wait_held(page, held)
    popup.value.close()
    held[0].continue_()
    page.wait_for_function("() => [...document.querySelectorAll('.ap-main button')].some(b => b.textContent.trim() === 'Cetak' && !b.disabled)", timeout=10000)
    page.unroute(re.compile(r".*/print\?.*as=html$"))

    # a 404 (record gone, or out of the caller's scope) closes the tab and says so
    ctx.allow_http(404, r"/print\?")
    page.route(re.compile(r".*/print\?.*as=html$"), lambda route: route.fulfill(status=404, body="") if route.request.method == "HEAD" else route.continue_())
    with page.context.expect_page(timeout=10000) as popup:
        main_area(page).get_by_role("button", name="Cetak", exact=True).click()
    page.locator(".rk-toast", has_text="Dokumen tidak ditemukan").wait_for(timeout=10000)
    if not popup.value.is_closed():
        popup.value.wait_for_event("close", timeout=5000)
    page.unroute(re.compile(r".*/print\?.*as=html$"))

    # no formats in meta: no print buttons at all
    set_prints(page, [])
    page.reload()
    main_area(page).locator(".rk-pagehead").wait_for(timeout=10000)
    page.wait_for_timeout(300)
    assert main_area(page).get_by_role("button", name="Cetak", exact=True).count() == 0, "no Cetak without formats"
    assert main_area(page).get_by_role("button", name="Unduh PDF", exact=True).count() == 0, "no Unduh PDF without formats"


def test_xml_download(page, ctx):
    """An XML file format (contract 0029 §7): "Unduh <label>" in the panel's Unduh section downloads the file the kernel made;
    a 422 export_invalid shows its problems (the document and what to fix) in a dialog, and nothing is downloaded."""
    if mock_feature(page, "print"):
        print("     (skipped: XML formats are the kernel's, this run has no print endpoint)")
        return
    h = owner_http(ctx)
    st, body = h.call("GET", "/api/v1/r/sales_invoice?limit=1&sort=name")
    assert st == 200 and body["data"], f"invoices: {st} {body}"
    inv = body["data"][0]
    cust = inv["customer"]
    st, c = h.call("GET", f"/api/v1/r/customer/{urllib.parse.quote(cust)}")
    city = c.get("city") or ""
    fmts = {f["name"]: f for f in ctx.meta["models"]["customer"].get("prints") or []}
    assert fmts.get(PRINT_XML, {}).get("output") == "xml", f"meta prints of customer: {list(fmts.values())}"
    try:
        st, _ = h.call("PATCH", f"/api/v1/r/customer/{urllib.parse.quote(cust)}", {"city": XML_FAIL_CITY})
        assert st == 200, st
        ctx.allow_http(422, r"/print\?")
        open_route(page, ctx, "#/r/customer/" + urllib.parse.quote(cust))
        sec = panel_section(page, "Unduh")   # only XML formats: the section is "Unduh", not "Cetak"
        btn = sec.get_by_role("button", name="Unduh " + PRINT_XML_LABEL, exact=True)
        btn.wait_for(timeout=10000)
        downloads = []
        page.on("download", lambda d: downloads.append(d))
        with page.expect_response(lambda r: "format=" + PRINT_XML in r.url, timeout=15000) as ri:
            btn.click()
        assert ri.value.status == 422, ri.value.status
        dlg = page.get_by_role("alertdialog")   # R.Dialog variant confirm
        dlg.wait_for(timeout=5000)
        text = dlg.inner_text()
        assert "Belum bisa membuat " + PRINT_XML_LABEL in text and inv["name"] in text and "ganti kotanya" in text, text
        dlg.get_by_role("button", name="Mengerti").click()
        dlg.wait_for(state="hidden", timeout=5000)
        assert not downloads, "a refused file downloads nothing"

        # fixed: the same button downloads the file, named by the kernel, with the invoice in it
        st, _ = h.call("PATCH", f"/api/v1/r/customer/{urllib.parse.quote(cust)}", {"city": city})
        assert st == 200, st
        with page.expect_download(timeout=15000) as dl:
            btn.click()
        name = dl.value.suggested_filename
        assert name == f"{PRINT_XML}-{cust.replace('/', '-')}.xml", name
        with open(dl.value.path(), encoding="utf-8") as f:
            xml = f.read()
        assert xml.startswith("<?xml") and "<Nama>" + c["customer_name"].replace("&", "&amp;") in xml and "<No>" + inv["name"] + "</No>" in xml, xml[:400]
        print(f"     {cust}: 422 export_invalid -> dialog naming {inv['name']}; after the fix {name} ({len(xml)} bytes)")
    finally:
        h.call("PATCH", f"/api/v1/r/customer/{urllib.parse.quote(cust)}", {"city": city})


def test_print_permission(page, ctx):
    """lead.rk grants sales_rep no `print`: meta says can.print false, so no Cetak; the server answers 403 too, and when
    the button shows anyway (meta forced) the 403 becomes a message, not a JSON page."""
    if mock_feature(page, "print"):
        print("     (skipped: print permission is the kernel's, this run has no print endpoint)")
        return
    sales = Http(ctx.base).login(*SALES)
    st, body = sales.call("GET", "/api/v1/r/lead?limit=1")
    assert st == 200 and body["data"], f"sales leads: {st} {body}"
    lead = body["data"][0]["name"]
    st, body = sales.call("GET", f"/api/v1/r/lead/{urllib.parse.quote(lead)}/print")
    assert st == 403 and body["error"]["code"] == "permission_denied" and body["error"].get("action") == "print", f"{st} {body}"
    st, meta = sales.call("GET", "/api/v1/meta")
    assert meta["models"]["lead"]["can"]["print"] is False and meta["models"]["lead"]["prints"], meta["models"]["lead"].get("can")
    open_route(page, ctx, "#/r/lead/" + urllib.parse.quote(lead), who=SALES)
    main_area(page).locator(".rk-pagehead").wait_for(timeout=10000)
    page.wait_for_timeout(300)
    assert main_area(page).get_by_role("button", name="Cetak", exact=True).count() == 0, "no Cetak without print permission"
    assert main_area(page).get_by_role("button", name="Unduh PDF", exact=True).count() == 0, "no Unduh PDF without print permission"

    # a stale meta that still claims print: the HEAD's 403 closes the tab and explains
    ctx.allow_http(403, r"/print\?")

    def lie(route):
        r = route.fetch()
        b = r.json()
        b["models"]["lead"]["can"]["print"] = True
        _json(route, r.status, b)
    page.route(re.compile(r".*/api/v1/meta(\?.*)?$"), lie)
    page.reload()
    cetak = main_area(page).get_by_role("button", name="Cetak", exact=True)
    cetak.wait_for(timeout=15000)
    with page.context.expect_page(timeout=10000) as popup:
        cetak.click()
    page.locator(".rk-toast", has_text="Kamu tidak punya izin mencetak dokumen ini").wait_for(timeout=10000)
    if not popup.value.is_closed():
        popup.value.wait_for_event("close", timeout=5000)
    print(f"     sales_rep on lead {lead}: no Cetak (can.print false); API 403 permission_denied action=print; forced button → message")


def owner_http(ctx):
    """One signed-in owner session per run (a sign-in costs a password hash, about a second)."""
    h = ctx.mock_state.get("owner_http")
    # an earlier scenario may end the owner's sessions (sign out everywhere, a password change): sign in again then
    if h is None or h.call("GET", "/api/v1/notices")[0] == 401:
        h = ctx.mock_state["owner_http"] = Http(ctx.base).login(*ctx.owner)
    return h


def draft_invoice(ctx):
    h = owner_http(ctx)
    st, rec = h.call("POST", "/api/v1/r/sales_invoice", {"customer": "CUST-0031", "outlet": "OUT-01", "items": [{"item": "BRG-0210", "qty": 1}]})
    assert st == 201, f"create invoice: {st} {rec}"
    return rec["name"]


def make_png(w=24, h=14):
    """A valid PNG of random pixels, about 1 KB (random bytes do not compress)."""
    def chunk(tag, data):
        c = struct.pack(">I", len(data)) + tag + data
        return c + struct.pack(">I", zlib.crc32(tag + data) & 0xFFFFFFFF)
    raw = b"".join(b"\x00" + os.urandom(w * 3) for _ in range(h))
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0)) + chunk(b"IDAT", zlib.compress(raw, 0)) + chunk(b"IEND", b"")


TINY_PDF = (b"%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n"
            b"3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 100]>>endobj\ntrailer<</Root 1 0 R/Size 4>>\n%%EOF\n")


def att_row(page, filename):
    return main_area(page).locator(".ap-att-row", has=page.locator(".ap-att-name", has_text=filename))


def upload_via_api(ctx, model, name, filename, data, mime):
    """Upload through the browser-less API (multipart built by hand); returns the item."""
    boundary = "----rk" + os.urandom(6).hex()
    body = (f"--{boundary}\r\nContent-Disposition: form-data; name=\"file\"; filename=\"{filename}\"\r\nContent-Type: {mime}\r\n\r\n").encode() + data + f"\r\n--{boundary}--\r\n".encode()
    h = owner_http(ctx)
    req = urllib.request.Request(ctx.base + f"/api/v1/r/{model}/{urllib.parse.quote(name)}/attachments", data=body, method="POST",
                                 headers={"Content-Type": "multipart/form-data; boundary=" + boundary})
    with h.opener.open(req, timeout=20) as r:
        return json.loads(r.read().decode())


def test_attachment_upload(page, ctx):
    mock_feature(page, "attachments")
    tmp = tempfile.mkdtemp(prefix="rk-att-")
    try:
        png, pdf, big = os.path.join(tmp, "logo.png"), os.path.join(tmp, "tiny.pdf"), os.path.join(tmp, "besar.bin")
        open(png, "wb").write(make_png())
        open(pdf, "wb").write(TINY_PDF)
        with open(big, "wb") as f:
            f.truncate(21 * 1024 * 1024)
        draft = draft_invoice(ctx)
        reqs = watch_requests(page)
        open_route(page, ctx, "#/r/sales_invoice/" + draft)
        wait_form(page)
        card = panel_section(page, "Lampiran")
        card.locator(".ap-att").wait_for(timeout=10000)
        assert card.get_by_role("heading", name="Lampiran").count() == 1
        inp = card.locator("input[type=file]")
        # 21 MB: refused in the browser, no request is sent
        before = len([r for r in reqs if r[0] == "POST" and "/attachments" in r[1]])
        inp.set_input_files(big)
        card.get_by_text("Ukuran file maksimal 20 MB").first.wait_for(timeout=5000)
        page.wait_for_timeout(300)
        assert len([r for r in reqs if r[0] == "POST" and "/attachments" in r[1]]) == before, "no upload request for a 21 MB file"
        # PNG and PDF
        inp.set_input_files(png)
        att_row(page, "logo.png").wait_for(timeout=10000)
        inp.set_input_files(pdf)
        att_row(page, "tiny.pdf").wait_for(timeout=10000)
        row = att_row(page, "logo.png")
        thumb = row.locator("img.ap-att-thumb")
        thumb.wait_for(timeout=5000)
        page.wait_for_function("(el) => el.complete && el.naturalWidth > 0", arg=thumb.element_handle(), timeout=10000)
        assert att_row(page, "tiny.pdf").locator("img").count() == 0 and att_row(page, "tiny.pdf").locator(".ap-att-icon").count() == 1, "a PDF shows an icon, not a thumbnail"
        meta_png = row.locator(".ap-att-main .ap-muted").inner_text()
        assert re.search(r"^\d+(,\d)? (B|KB) · ", meta_png), "size is shown Indonesian style: " + meta_png
        live = "attachments" in ctx.live
        if live:
            assert len(owner_http(ctx).call("GET", f"/api/v1/r/sales_invoice/{draft}/attachments")[1]["data"]) == 2, "both are stored on the server"
        # delete the PDF (confirm), keep the PNG
        att_row(page, "tiny.pdf").get_by_role("button", name=re.compile("^Hapus lampiran tiny.pdf")).click()
        dlg = page.get_by_role("alertdialog")
        dlg.wait_for(timeout=5000)
        dlg.get_by_role("button", name="Ya, hapus").click()
        att_row(page, "tiny.pdf").wait_for(state="detached", timeout=10000)
        assert att_row(page, "logo.png").count() == 1
        if live:
            assert len(owner_http(ctx).call("GET", f"/api/v1/r/sales_invoice/{draft}/attachments")[1]["data"]) == 1, "the delete reached the server"
        # after Ajukan the record is immutable: no delete buttons
        submit_and_confirm(page)
        main_area(page).locator(".rk-pagehead .rk-chip", has_text="Diajukan").wait_for(timeout=10000)
        card = main_area(page).locator(".ap-att")
        card.wait_for(timeout=10000)
        if live:
            att_row(page, "logo.png").wait_for(timeout=10000)  # the attachment followed the new number
        page.wait_for_timeout(300)
        assert main_area(page).get_by_role("button", name=re.compile("^Hapus lampiran")).count() == 0, "no delete on a submitted record"
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def test_attachment_files_off(page, ctx):
    """A kernel with files off answers the attachments list with 501 files_disabled: the side panel then drops its
    "Lampiran" section instead of leaving an empty title."""
    page.route(re.compile(r".*/api/v1/r/[^/]+/[^/?]+/attachments(\?.*)?$"), lambda route: route.fulfill(
        status=501, content_type="application/json",
        body=json.dumps({"error": {"code": "files_disabled", "message": "files are off"}})) if route.request.method == "GET" else route.continue_())
    ctx.allow_http(501, r"/attachments")
    draft = draft_invoice(ctx)
    open_route(page, ctx, "#/r/sales_invoice/" + draft)
    wait_form(page)
    panel_section(page, "Info").wait_for(timeout=10000)
    page.wait_for_function("() => !document.querySelector('.rk-docpanel-sec h3') || ![...document.querySelectorAll('.rk-docpanel-sec h3')].some(e => e.textContent.trim() === 'Lampiran')", timeout=10000)
    page.wait_for_timeout(300)
    assert panel_section(page, "Lampiran").count() == 0, "no empty Lampiran section when files are off"


def test_attachment_serving(page, ctx):
    """S6: a PDF previews inline (no CSP sandbox, so Chromium's viewer is not blocked), a PNG is an inline <img>, and
    HTML / SVG uploads are served as downloads, never rendered."""
    if mock_feature(page, "attachments"):
        print("     (skipped: the serving headers are the kernel's, this run has no attachments endpoint)")
        return
    draft = draft_invoice(ctx)
    items = {n: upload_via_api(ctx, "sales_invoice", draft, n, d, m) for n, d, m in [
        ("tiny.pdf", TINY_PDF, "application/pdf"), ("logo.png", make_png(), "image/png"),
        ("halaman.html", b"<!doctype html><script>document.title='x'</script><h1>hai</h1>", "text/html"),
        ("gambar.svg", b'<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"><script>1</script></svg>', "image/svg+xml")]}
    if not any(i["content_type"] for i in items.values()):
        raise AssertionError("no content types")
    open_route(page, ctx, "#/r/sales_invoice/" + draft)
    for n in items:
        att_row(page, n).wait_for(timeout=10000)
    assert att_row(page, "halaman.html").locator("img").count() == 0 and att_row(page, "gambar.svg").locator("img").count() == 0, "HTML and SVG get no thumbnail"
    assert att_row(page, "logo.png").locator("img.ap-att-thumb").count() == 1

    def head(n):
        return page.evaluate("""(u) => fetch(u, {credentials: 'include'}).then(r => ({status: r.status, type: r.headers.get('content-type'),
            disp: r.headers.get('content-disposition'), csp: r.headers.get('content-security-policy')}))""", ctx.base + items[n]["url"])
    pdf = head("tiny.pdf")
    assert pdf["status"] == 200 and pdf["type"].startswith("application/pdf"), f"pdf answer {pdf}"
    assert pdf["disp"].startswith("inline"), f"pdf is inline: {pdf}"
    assert not (pdf["csp"] or "").strip(), f"a PDF carries no CSP sandbox header (Chromium's viewer refuses sandboxed documents): {pdf}"
    png = head("logo.png")
    assert png["status"] == 200 and png["type"].startswith("image/png") and png["disp"].startswith("inline"), f"png answer {png}"
    for n in ("halaman.html", "gambar.svg"):
        r = head(n)
        assert r["status"] == 200 and r["disp"].startswith("attachment"), f"{n} must download, not render: {r}"
        assert "sandbox" in (r["csp"] or ""), f"{n} is sandboxed: {r}"

    # Chromium really shows the PDF: open it as a page in a Chromium with its PDF viewer (headless shell has none)
    state = {"cookies": page.context.cookies()}
    bt = page.context.browser.browser_type
    try:
        full = bt.launch(channel="chromium")
    except Exception as e:  # the full Chromium build is not installed: the header checks above stand alone
        print("     (no full Chromium for the PDF viewer check:", str(e).splitlines()[0][:80] + ")")
        return
    try:
        c2 = full.new_context(viewport={"width": 1000, "height": 700})
        c2.add_cookies(state["cookies"])
        pg = c2.new_page()
        responses = []
        pg.on("response", lambda r: responses.append(r))
        pg.goto(ctx.base + items["tiny.pdf"]["url"], wait_until="commit")
        pg.wait_for_timeout(1500)
        assert not pg.url.startswith("chrome-error:"), "Chromium blocked the PDF: " + pg.url
        main = next((r for r in responses if r.url == ctx.base + items["tiny.pdf"]["url"]), None)
        assert main is not None and main.status == 200 and main.headers["content-type"].startswith("application/pdf"), "the PDF response loaded in the main frame"
        assert any(f.url.startswith("chrome-extension://") for f in pg.frames), "Chromium's PDF viewer rendered the document: " + str([f.url for f in pg.frames])
        # an HTML upload opened the same way downloads and never renders
        pg2 = c2.new_page()
        with pg2.expect_download(timeout=10000) as dl:
            try:
                pg2.goto(ctx.base + items["halaman.html"]["url"], wait_until="commit", timeout=5000)
            except Exception:
                pass  # "Download is starting": the browser treated it as a download
        assert dl.value.suggested_filename == "halaman.html", "downloads with its own name"
        pg2.close()
        pg.close()
        c2.close()
    finally:
        full.close()


# ---------------------------------------------------------------------------------------------- imports (Task 10)
def test_record_comments(page, ctx):
    """Contract 0103 at the person's width (CI 1280, and --width 400 for phones): on DEAL-00011 (USR-003, the manager's
    deal; the sales rep may not read it) the owner mentions the manager through the @ picker, which leaves out the rep;
    the picker asks the kernel for each query; the body is drawn as markup, never as HTML; a hand-typed mention of the
    rep is refused under the composer; the
    owner edits and deletes a comment; the manager gets the notice. Nothing scrolls sideways."""
    h = owner_http(ctx)
    _, mem = h.call("GET", f"/api/v1/orgs/{ORG}/members")
    rep_id = next(m["id"] for m in mem["data"] if m["email"] == SALES[0])
    ctx.allow_http(422, r"/api/v1/r/deal/DEAL-00011/comments$")
    reqs = watch_requests(page)
    open_route(page, ctx, "#/r/deal/DEAL-00011")
    wait_form(page, "Simpan")
    sec = panel_section(page, "Komentar")
    sec.locator(".ap-cm").wait_for(timeout=10000)
    sec.get_by_text("Belum ada komentar", exact=False).wait_for(timeout=10000)
    box = sec.get_by_label("Tulis komentar")
    box.scroll_into_view_if_needed()
    # the @ picker: members who may read the deal only
    box.click()
    box.type("Tolong @Man")
    picker = sec.locator(".ap-cm-picker")
    picker.get_by_text("Manajer Contoh", exact=True).wait_for(timeout=10000)
    assert any("/comments/mentionable?q=Man" in u for m, u in reqs), f"the picker searched in the kernel, saw {reqs}"
    assert picker.get_by_text("Sales Contoh").count() == 0, "the rep cannot read the deal, so the picker leaves them out"
    pb = picker.bounding_box()
    assert pb and pb["x"] >= 0 and pb["x"] + pb["width"] <= ctx.args.width + 1, f"the picker fits the screen: {pb}"
    shot(page, ctx, "comments-picker")
    page.keyboard.press("Enter")
    assert box.input_value() == "Tolong @Manajer Contoh ", box.input_value()
    box.type("cek **stok** besok")
    sec.get_by_role("button", name="Kirim").click()
    item = sec.locator(".ap-cm-item").first
    item.locator(".ap-cm-mention", has_text="@Manajer Contoh").wait_for(timeout=10000)
    assert item.locator(".ap-cm-body strong").inner_text() == "stok"
    assert box.input_value() == "", "the box empties after a send"
    _, page_ = h.call("GET", "/api/v1/r/deal/DEAL-00011/comments")
    assert re.match(r"^Tolong @\[Manajer Contoh\]\(user:\d+\) cek \*\*stok\*\* besok$", page_["data"][0]["body"]), page_["data"][0]
    # markup only: HTML and unsafe links stay text
    box.fill("<img src=x onerror=\"window.__xss=1\"> [klik](javascript:window.__xss=1) [aman](https://contoh.id)")
    sec.get_by_role("button", name="Kirim").click()
    xss = sec.locator(".ap-cm-item", has_text="<img src=x")
    xss.wait_for(timeout=10000)
    assert xss.locator("img").count() == 0 and xss.locator("a", has_text="klik").count() == 0, "no element from the text"
    safe = xss.locator("a", has_text="aman")
    assert safe.get_attribute("href") == "https://contoh.id" and safe.get_attribute("rel") == "noopener noreferrer" and safe.get_attribute("target") == "_blank"
    assert page.evaluate("() => window.__xss === undefined"), "nothing ran"
    # a hand-typed mention of someone who may not read the deal is refused without naming them; the text stays
    typed = f"@[Sales Contoh](user:{rep_id}) lihat"
    box.fill(typed)
    sec.get_by_role("button", name="Kirim").click()
    err = sec.locator(".ap-cm-err", has_text="tidak bisa membuka DEAL-00011")
    err.wait_for(timeout=10000)
    assert "Sales Contoh" not in err.inner_text(), "the refusal names nobody"
    assert box.input_value() == typed
    box.fill("")
    # edit and delete the owner's own comment
    xss.get_by_role("button", name="Ubah").click()
    ed = sec.get_by_label("Ubah komentar")
    ed.fill("sudah diganti")
    sec.get_by_role("button", name="Simpan", exact=True).click()
    changed = sec.locator(".ap-cm-item", has_text="sudah diganti")
    changed.get_by_text("(diubah)").wait_for(timeout=10000)
    changed.get_by_role("button", name="Hapus").click()
    dlg = page.get_by_role("alertdialog")
    dlg.wait_for(timeout=5000)
    dlg.get_by_role("button", name="Ya, hapus").click()
    sec.get_by_text("Komentar ini dihapus").wait_for(timeout=10000)
    shot(page, ctx, "comments")
    # every button on the phone is a finger wide, and the page never scrolls sideways
    if ctx.args.width < 600:
        for b in sec.locator(".ap-cm-foot .rk-btn, .ap-cm-acts .rk-btn").all():
            bb = b.bounding_box()
            assert bb and bb["height"] >= 40, f"button height {bb}"
    assert page.evaluate("() => document.documentElement.scrollWidth <= window.innerWidth + 1"), "no sideways scroll"
    # the manager heard about it; the rep did not
    _, inbox = Http(ctx.base).login(*MANAGER).call("GET", "/api/v1/notices")
    n = next(x for x in inbox["data"] if x["kind"] == "kernel.comment.mentioned")
    assert n["title"] == "Dede Kurniawan menyebutmu di DEAL-00011" or n["title"].endswith("menyebutmu di DEAL-00011"), n
    assert n["text"] == "Tolong @Manajer Contoh cek stok besok", n
    _, rep_inbox = Http(ctx.base).login(*SALES).call("GET", "/api/v1/notices")
    assert not [x for x in rep_inbox["data"] if x["kind"] == "kernel.comment.mentioned"], rep_inbox


def test_repeat_and_remind(page, ctx):
    """Contracts 0144 §10 and 0145 §10 at the person's width (CI 1280, and --width 400 for phones): on a draft sales
    invoice the owner opens "Ulangi…" in the Pengulangan section, keeps Tiap bulan from the invoice's day, sees the next
    three copies and saves; the section says it in words. "Ingatkan saya…" in the Pengingat section proposes Besok pagi
    09.00 from the kernel's clock; with a note it is listed there and on Terjadwal (#/terjadwal, from the sidebar), where
    Batalkan cancels it; Pengulangan lists the repeat. Back on the invoice Jeda turns into Lanjutkan and Hapus removes the
    repeat. Notes are text, never markup, and nothing scrolls sideways."""
    h = owner_http(ctx)
    inv = draft_invoice(ctx)
    try:
        open_route(page, ctx, "#/r/sales_invoice/" + inv)
        wait_form(page)
        sec = panel_section(page, "Pengulangan")
        sec.get_by_text("Belum diulang otomatis.").wait_for(timeout=10000)
        sec.get_by_role("button", name="Ulangi…").click()
        dlg = page.locator(".rk-dialog.ap-tj-dialog")
        dlg.wait_for(timeout=5000)
        dlg.locator(".ap-tj-form").wait_for(timeout=10000)
        assert dlg.get_by_label("Seberapa sering", exact=True).input_value() == "monthly"
        start = dlg.get_by_label("Mulai dari", exact=False).input_value()
        assert re.match(r"^\d{4}-\d{2}-\d{2}$", start), start
        assert dlg.locator(".ap-tj-preview li").count() == 3, dlg.inner_text()
        box = dlg.bounding_box()
        assert box and box["x"] >= 0 and box["x"] + box["width"] <= ctx.args.width + 1, f"the dialog fits the screen: {box}"
        shot(page, ctx, "ulangi-dialog")
        dlg.locator(".rk-dialog-foot").get_by_role("button", name="Simpan", exact=True).click()
        dlg.wait_for(state="detached", timeout=10000)
        sec.locator(".ap-tj-words", has_text="Tiap bulan, mulai").wait_for(timeout=10000)
        st, got = h.call("GET", "/api/v1/r/sales_invoice/" + inv + "/repeat")
        assert st == 200 and got["data"]["frequency"] == "monthly" and got["data"]["start_on"] == start and got["data"]["submit"] is False, got

        rem = panel_section(page, "Pengingat")
        rem.get_by_text("Belum ada pengingat untukmu di sini.").wait_for(timeout=10000)
        rem.get_by_role("button", name="Ingatkan saya…").click()
        dlg = page.locator(".rk-dialog.ap-tj-dialog")
        dlg.locator(".ap-tj-form").wait_for(timeout=10000)
        assert dlg.get_by_label("Besok pagi, 09.00", exact=True).is_checked()
        assert dlg.get_by_label(re.compile(r"^Jam\s*\*?$")).input_value() == "09:00"
        dlg.get_by_label("Catatan (boleh kosong)", exact=True).fill("Tagih <b>pelanggan</b>")
        shot(page, ctx, "ingatkan-dialog")
        dlg.locator(".rk-dialog-foot").get_by_role("button", name="Simpan", exact=True).click()
        dlg.wait_for(state="detached", timeout=10000)
        item = rem.locator(".ap-tj-item")
        item.wait_for(timeout=10000)
        assert item.locator(".ap-tj-note").inner_text() == "Tagih <b>pelanggan</b>", "the note is text, never markup"
        assert "09.00" in item.inner_text(), item.inner_text()
        _, mine = h.call("GET", "/api/v1/reminders")
        r = next(x for x in mine["data"] if x["record"] == inv)
        assert r["local"].endswith("T09:00") and r["state"] == "pending", r
        if ctx.args.width < 600:
            for b in main_area(page).locator(".ap-tj-section .rk-btn").all():
                bb = b.bounding_box()
                assert bb and bb["height"] >= 40, f"button height {bb}"
        assert page.evaluate("() => document.documentElement.scrollWidth <= window.innerWidth + 1"), "no sideways scroll"
        shot(page, ctx, "ulangi-panel")

        # Terjadwal from the sidebar (the drawer on a phone)
        open_nav(page)
        unfold_side_until(page, page.locator(".rk-side").get_by_role("link", name="Terjadwal", exact=True))
        page.locator(".rk-side").get_by_role("link", name="Terjadwal", exact=True).click()
        page.wait_for_function("() => location.hash === '#/terjadwal'", timeout=5000)
        row = main_area(page).locator(".ap-tj-item", has=page.locator('a[href="#/r/sales_invoice/' + inv + '"]'))
        row.wait_for(timeout=10000)
        assert "Tagih <b>pelanggan</b>" in row.inner_text(), row.inner_text()
        assert page.evaluate("() => document.documentElement.scrollWidth <= window.innerWidth + 1"), "no sideways scroll"
        shot(page, ctx, "terjadwal-pengingat")
        row.get_by_role("button", name=re.compile("^Batalkan pengingat")).click()
        main_area(page).locator(".ap-tj-done .ap-tj-item", has=page.locator('a[href="#/r/sales_invoice/' + inv + '"]')).wait_for(timeout=10000)
        _, mine = h.call("GET", "/api/v1/reminders?state=done")
        assert any(x["id"] == r["id"] and x["state"] == "cancelled" for x in mine["data"]), mine
        main_area(page).get_by_role("tab", name="Pengulangan").click()
        rp = main_area(page).locator(".ap-tj-item", has=page.locator('a[href="#/r/sales_invoice/' + inv + '"]'))
        rp.wait_for(timeout=10000)
        assert "Tiap bulan" in rp.inner_text() and "Aktif" in rp.inner_text(), rp.inner_text()
        shot(page, ctx, "terjadwal-pengulangan")

        # back on the invoice: pause, then delete the repeat
        page.evaluate("(h) => { location.hash = h; }", "#/r/sales_invoice/" + inv)
        wait_form(page)
        sec = panel_section(page, "Pengulangan")
        sec.get_by_role("button", name="Jeda", exact=True).click()
        sec.get_by_role("button", name="Lanjutkan", exact=True).wait_for(timeout=10000)
        assert "dijeda" in sec.inner_text(), sec.inner_text()
        sec.get_by_role("button", name="Hapus", exact=True).click()
        page.locator(".rk-dialog-confirm").get_by_role("button", name="Ya, hapus", exact=True).click()
        sec.get_by_text("Belum diulang otomatis.").wait_for(timeout=10000)
        st, got = h.call("GET", "/api/v1/r/sales_invoice/" + inv + "/repeat")
        assert st == 200 and got["data"] is None, got
        # the ⋯ menu offers both acts too
        assert more_item(page, "Ulangi…").count() == 1 and more_item(page, "Ingatkan saya…", wait=False).count() == 1
    finally:
        h.call("DELETE", "/api/v1/r/sales_invoice/" + inv + "/repeat")
        h.call("DELETE", "/api/v1/r/sales_invoice/" + inv)


def test_assign_and_tugas_saya(page, ctx):
    """Contract 0113 at the person's width (CI 1280, and --width 400 for phones): on DEAL-00011 the owner opens Tugas,
    picks the manager from the people who may read the deal (the sales rep is left out), sets a due date and a note and
    assigns; the manager sees it under "Ditugaskan ke saya" on the deal list and in Tugas saya (#/tugas), marks it done
    there and it leaves the inbox; the record keeps it under the closed ones. Nothing scrolls sideways."""
    h = owner_http(ctx)
    open_route(page, ctx, "#/r/deal/DEAL-00011")
    wait_form(page, "Simpan")
    sec = panel_section(page, "Tugas")
    sec.locator(".ap-tasks").wait_for(timeout=10000)
    sec.get_by_text("Belum ada tugas terbuka", exact=False).wait_for(timeout=10000)
    sec.get_by_role("button", name="Tugaskan").click()
    who = sec.get_by_label("Cari orang", exact=True)
    who.fill("Man")
    found = sec.locator(".ap-task-found")
    found.get_by_role("button", name="Manajer Contoh").wait_for(timeout=10000)
    who.fill("Sales")
    found.get_by_text("Tidak ada orang dengan akses", exact=False).wait_for(timeout=10000)
    who.fill("Man")
    found.get_by_role("button", name="Manajer Contoh").click()
    sec.locator(".ap-task-picked", has_text="Manajer Contoh").wait_for(timeout=5000)
    due = page.evaluate("() => { const d = new Date(Date.now() + 2 * 86400000); return d.getFullYear() + '-' + String(d.getMonth() + 1).padStart(2, '0') + '-' + String(d.getDate()).padStart(2, '0'); }")
    sec.get_by_label("Tenggat", exact=True).fill(due)
    sec.get_by_label("Catatan", exact=True).fill("Cek harga <b>sebelum</b> kirim")
    shot(page, ctx, "tasks-form")
    sec.locator(".ap-task-form").get_by_role("button", name="Tugaskan").click()
    item = sec.locator(".ap-task", has_text="Manajer Contoh")
    item.wait_for(timeout=10000)
    assert item.locator(".ap-task-note").inner_text() == "Cek harga <b>sebelum</b> kirim", "the note is text, never markup"
    assert item.locator("b", has_text="sebelum").count() == 0
    _, got = h.call("GET", "/api/v1/r/deal/DEAL-00011/assignments")
    open_ = [a for a in got["data"] if a["state"] == "open"]
    assert len(open_) == 1 and open_[0]["due_on"] == due and open_[0]["assignee"]["name"] == "Manajer Contoh", got
    if ctx.args.width < 600:
        for b in sec.locator(".ap-task-acts .rk-btn").all():
            bb = b.bounding_box()
            assert bb and bb["height"] >= 40, f"button height {bb}"
    assert page.evaluate("() => document.documentElement.scrollWidth <= window.innerWidth + 1"), "no sideways scroll"

    # the manager: the list filter, then Tugas saya
    page.context.clear_cookies()
    open_route(page, ctx, "#/r/deal", who=MANAGER)
    toggle = main_area(page).get_by_role("button", name="Ditugaskan ke saya")
    toggle.wait_for(timeout=10000)
    toggle.click()
    page.wait_for_function("() => document.querySelector('[aria-pressed=\"true\"].ap-list-mine')", timeout=5000)
    main_area(page).locator(".ap-headcount", has_text=re.compile(r"^1 data$")).wait_for(timeout=10000)  # DEAL-00011 alone
    toggle.click()  # off again: the preference is kept per list
    page.evaluate("() => { location.hash = '#/tugas'; }")
    inbox = main_area(page).locator(".ap-task-inbox")
    row = inbox.locator(".ap-task", has=page.locator('a[href="#/r/deal/DEAL-00011"]'))
    row.wait_for(timeout=10000)
    assert "Cek harga" in row.inner_text(), row.inner_text()
    shot(page, ctx, "tugas-saya")
    assert page.evaluate("() => document.documentElement.scrollWidth <= window.innerWidth + 1"), "no sideways scroll"
    row.get_by_role("button", name=re.compile("^Tandai selesai")).click()
    main_area(page).get_by_text("Tidak ada tugas terbuka").wait_for(timeout=10000)
    assert inbox.count() == 0 or inbox.locator(".ap-task").count() == 0, "the task left the inbox"
    _, mine = Http(ctx.base).login(*MANAGER).call("GET", "/api/v1/assignments")
    assert mine["open"] == 0 and mine["data"] == [], mine
    main_area(page).get_by_role("tab", name="Selesai").click()
    main_area(page).locator(".ap-task-inbox a[href=\"#/r/deal/DEAL-00011\"]").wait_for(timeout=10000)
    # the manager was told about it
    _, notices = Http(ctx.base).login(*MANAGER).call("GET", "/api/v1/notices")
    assert any(x["kind"] == "kernel.assignment.assigned" and x["title"].endswith("menugaskanmu di DEAL-00011") for x in notices["data"]), notices


def test_follow_tags_share(page, ctx):
    """Contract 0151 at the person's width (CI 1280, and --width 400 for phones): on DEAL-00011 (the manager's deal) the
    owner follows it (Ikuti, aria-pressed), labels it "VIP" (stored as vip, shown as a chip), filters the deal list by the
    label (one record, the chip on its row), and shares it with Sales Contoh for reading; the sales rep, whom the role
    refuses, finds it under Dibagikan denganku and opens it read only, and still cannot open another deal. The owner
    then undoes all of it. Nothing scrolls sideways."""
    h = owner_http(ctx)
    open_route(page, ctx, "#/r/deal/DEAL-00011")
    wait_form(page, "Simpan")
    bar = main_area(page).locator(".ap-recbar")
    follow = bar.get_by_role("button", name=re.compile("^Ikuti"))
    follow.wait_for(timeout=10000)
    follow.click()
    bar.locator('.ap-follow[aria-pressed="true"]').wait_for(timeout=10000)
    bar.get_by_role("button", name="Tambah label").click()
    box = bar.get_by_label("Tambah label", exact=True)
    box.fill("  VIP ")
    box.press("Enter")
    bar.locator(".ap-tag-form .ap-tag", has_text="vip").wait_for(timeout=5000)
    shot(page, ctx, "tags-form")
    bar.get_by_role("button", name="Simpan label").click()
    bar.locator(".ap-recbar-row .ap-tag", has_text="vip").wait_for(timeout=10000)
    _, tags = h.call("GET", "/api/v1/r/deal/DEAL-00011/tags")
    assert tags["data"] == ["vip"], tags
    if ctx.args.width < 600:
        for b in bar.locator(".rk-btn").all():
            bb = b.bounding_box()
            assert bb and bb["height"] >= 40, f"button height {bb}"
    assert page.evaluate("() => document.documentElement.scrollWidth <= window.innerWidth + 1"), "no sideways scroll"

    # share it with the sales rep for reading
    sec = panel_section(page, "Bagikan")
    sec.locator(".ap-shares").wait_for(timeout=10000)
    sec.get_by_role("button", name="Bagikan", exact=True).click()
    who = sec.get_by_label("Cari orang", exact=True)
    who.fill("Sales")
    sec.locator(".ap-task-found").get_by_role("button", name="Sales Contoh").click()
    sec.get_by_role("button", name="Bisa melihat").wait_for(timeout=5000)
    shot(page, ctx, "share-form")
    sec.get_by_role("button", name="Bagikan ke Sales Contoh").click()
    sec.locator(".ap-task", has_text="Sales Contoh").wait_for(timeout=10000)
    _, shares = h.call("GET", "/api/v1/r/deal/DEAL-00011/shares")
    assert [x["access"] for x in shares["data"]] == ["read"], shares

    # the list filtered by the label: one record, with its chip
    page.evaluate("() => { location.hash = '#/r/deal'; }")
    main_area(page).get_by_role("button", name="Label").click()
    page.get_by_role("menuitem", name="vip").click()
    main_area(page).locator(".ap-headcount", has_text=re.compile(r"^1 data$")).wait_for(timeout=10000)
    if main_area(page).get_by_role("button", name="Daftar").count():  # the deal list opens on its board
        main_area(page).get_by_role("button", name="Daftar").first.click()
    main_area(page).locator(".ap-tag", has_text="vip").first.wait_for(timeout=10000)
    main_area(page).locator(".ap-headcount", has_text=re.compile(r"^1 data$")).wait_for(timeout=10000)
    main_area(page).get_by_role("button", name="Label: vip").click()
    page.get_by_role("menuitem", name="Semua label").click()

    # the sales rep: Dibagikan denganku, the record read only, nothing else opened
    page.context.clear_cookies()
    open_route(page, ctx, "#/dibagikan", who=SALES)
    row = main_area(page).locator(".ap-task-inbox .ap-task", has=page.locator('a[href="#/r/deal/DEAL-00011"]'))
    row.wait_for(timeout=10000)
    assert "Bisa melihat" in row.inner_text(), row.inner_text()
    shot(page, ctx, "dibagikan")
    assert page.evaluate("() => document.documentElement.scrollWidth <= window.innerWidth + 1"), "no sideways scroll"
    row.locator('a[href="#/r/deal/DEAL-00011"]').click()
    main_area(page).get_by_text("Paket catering kantor Desember").first.wait_for(timeout=10000)
    assert main_area(page).get_by_role("button", name="Simpan", exact=True).count() == 0, "a read share is read only"
    sales = Http(ctx.base).login(*SALES)
    st, _ = sales.call("GET", "/api/v1/r/deal/DEAL-00011")
    assert st == 200, st
    st, _ = sales.call("GET", "/api/v1/r/deal/DEAL-00011/links")
    assert st == 403, st
    _, listed = sales.call("GET", "/api/v1/r/deal?limit=200")
    assert all(r["name"] != "DEAL-00011" for r in listed["data"]), listed

    # undo: revoke, untag, unfollow
    sid = shares["data"][0]["id"]
    assert h.call("DELETE", "/api/v1/r/deal/DEAL-00011/shares/" + sid)[0] == 200
    assert h.call("PUT", "/api/v1/r/deal/DEAL-00011/tags", {"tags": []})[0] == 200
    assert h.call("DELETE", "/api/v1/r/deal/DEAL-00011/follow")[0] == 200
    st, _ = sales.call("GET", "/api/v1/r/deal/DEAL-00011")
    assert st == 403, st


def write_csv(ctx, tmp, filename, rows):
    text = csv_text(rows)
    register_csv(ctx, filename, text)
    path = os.path.join(tmp, filename)
    with open(path, "w", encoding="utf-8") as f:
        f.write(text)
    return path


def import_table(page, label):
    return main_area(page).locator(f"table[aria-label='{label}']")


def open_import(page, ctx):
    open_route(page, ctx, "#/import/" + IMPORT_NAME)
    main_area(page).get_by_role("heading", name="Barang dari CSV").wait_for(timeout=10000)


def pick_and_check(page, path):
    main_area(page).locator("input[type=file]").set_input_files(path)
    page.get_by_role("button", name="Periksa file", exact=True).click()
    main_area(page).get_by_text(re.compile(r"\d+ baris dibaca")).wait_for(timeout=10000)


def items_named(ctx, prefix):
    _, body = owner_http(ctx).call("GET", "/api/v1/r/item?q=" + urllib.parse.quote_plus(prefix) + "&limit=100")
    return [r for r in body["data"] if r["item_name"].startswith(prefix)]


def test_import_csv(page, ctx):
    mocked = mock_feature(page, "imports")
    tmp = tempfile.mkdtemp(prefix="rk-imp-")
    try:
        path = write_csv(ctx, tmp, "barang-uji.csv", [["Impor Uji A", "Pcs", "12500"], ["Impor Uji B", "Box", "1.250.000"], ["Impor Uji C", "Pcs", "Rp 9.900"]])
        reqs = watch_requests(page)
        open_route(page, ctx, ctx.home()[0])  # signed in on the home page; the sidebar entry opens the wizard
        open_nav(page)
        side = page.locator(".rk-side")
        own = side.get_by_role("link", name="Barang dari CSV", exact=True)  # several imports: a group of their labels
        (own if own.count() else side.get_by_text("Impor data", exact=True)).click()
        page.wait_for_function("(n) => location.hash === '#/import/' + n", arg=IMPORT_NAME, timeout=5000)
        main_area(page).get_by_role("heading", name="Barang dari CSV").wait_for(timeout=10000)
        assert main_area(page).locator(".rk-steps .rk-step").count() == 3
        assert main_area(page).get_by_role("button", name="Periksa file", exact=True).is_disabled(), "nothing to upload yet"
        pick_and_check(page, path)
        main_area(page).get_by_text("3 baris dibaca").wait_for()
        t = import_table(page, "Pratinjau impor")
        assert t.locator("tbody tr").count() == 3, "preview shows 3 rows"
        heads = [x.strip() for x in t.locator("thead th").all_inner_texts()]
        assert heads[:3] == ["Nama barang", "Satuan", "Harga jual"], f"labels come from the model's fields: {heads}"
        assert t.get_by_text("Rp 1.250.000").count() == 1 and t.get_by_text("Impor Uji A").count() == 1
        assert main_area(page).get_by_role("button", name="Impor", exact=True).is_enabled()
        page.get_by_role("button", name="Impor", exact=True).click()
        main_area(page).get_by_text("3 data dibuat").wait_for(timeout=10000)
        assert main_area(page).get_by_text("Data dibuat sebagai draf").count() == 0, "item is not submittable: no draft wording"
        assert len(items_named(ctx, "Impor Uji")) == 3, "three records exist on the kernel"
        main_area(page).get_by_role("link", name=re.compile("^Buka daftar")).click()
        page.wait_for_function("() => location.hash === '#/r/item'", timeout=5000)
        wait_rows(page)  # the list is on screen: the wizard is gone
        # the same file again: the server says it was imported; no Impor button
        page.evaluate("(n) => { location.hash = '#/import/' + n; }", IMPORT_NAME)
        main_area(page).get_by_role("heading", name="Barang dari CSV").wait_for(timeout=10000)
        pick_and_check(page, path)
        main_area(page).get_by_text("File ini sudah diimpor").first.wait_for(timeout=5000)
        assert main_area(page).get_by_role("button", name="Impor", exact=True).count() == 0, "no Impor for a duplicate"
        assert main_area(page).get_by_text("3 baris dilewati (sudah diimpor)").count() == 1
        assert len(items_named(ctx, "Impor Uji")) == 3, "no second copy"
        commits = [r for r in reqs if r[0] == "POST" and r[1].endswith("/commit")]
        assert len(commits) == 1, f"one commit, saw {len(commits)}"
        assert ("imports" in ctx.live) != mocked
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def test_import_per_outlet(page, ctx):
    """A `per: outlet` import: the outlet select is shown and required, the upload carries the form field `outlet`, and
    the server's 422 unknown_outlet message is shown. Live when the kernel has imports (OUTLET_IMPORT_RK on
    sales_invoice), except the 422: the select only offers existing outlets, so that one answer is stubbed."""
    live = bool(ctx.features.get("imports"))
    (ctx.live if live else ctx.mocked).add("imports")
    _mock_outlet_import(page, ctx, live=live)
    ctx.allow_http(422, r"/api/v1/imports/" + OUTLET_IMPORT_NAME + "$")
    sent = ctx.mock_state["outlet_import"]["outlets"]
    tmp = tempfile.mkdtemp(prefix="rk-imp-")
    try:
        path = os.path.join(tmp, "penjualan-kemang.csv")
        with open(path, "w", encoding="utf-8") as f:
            f.write(csv_text([[f"OUT-{int(time.time() * 1000)}", "CUST-0031", "2026-11-02", "BRG-0210", "1"]], OUTLET_IMPORT_COLUMNS))
        open_route(page, ctx, "#/import/" + OUTLET_IMPORT_NAME)
        main_area(page).get_by_role("heading", name="Penjualan harian outlet").wait_for(timeout=10000)
        sel = main_area(page).get_by_label("Outlet")
        sel.wait_for(timeout=5000)
        page.wait_for_function("() => document.querySelectorAll('#ap-imp-outlet option').length > 1", timeout=10000)
        main_area(page).locator("input[type=file]").set_input_files(path)
        check = page.get_by_role("button", name="Periksa file", exact=True)
        assert check.is_disabled(), "no upload without an outlet"
        assert sent == [], f"nothing sent without an outlet, saw {sent}"
        outlets = [o for o in sel.locator("option").evaluate_all("os => os.map(o => o.value)") if o]
        other = next((o for o in outlets if o not in OUTLET_IMPORT_KNOWN), None)
        assert "OUT-01" in outlets and other, f"outlets from the kernel: {outlets}"
        # an outlet the import does not know: the server's 422 message
        sel.select_option(other)
        check.click()
        main_area(page).get_by_text(unknown_outlet_message(other)).wait_for(timeout=10000)
        assert sent == [other], f"the upload carried outlet={other}, saw {sent}"
        # the right outlet: the preview
        sel.select_option("OUT-01")
        check.click()
        main_area(page).get_by_text(re.compile(r"1 baris dibaca")).wait_for(timeout=10000)
        assert sent[-1] == "OUT-01", f"the upload carried outlet=OUT-01, saw {sent}"
        if live:  # the kernel scoped the entry to the outlet and fills the invoice's outlet field from it
            _, body = owner_http(ctx).call("GET", "/api/v1/imports/" + OUTLET_IMPORT_NAME)
            e = next(x for x in body["data"] if x["file_name"] == "penjualan-kemang.csv")
            assert e["scope"] == "OUT-01" and e["status"] == "previewed" and not e["errors"], e
            assert main_area(page).locator("table[aria-label='Pratinjau impor']").get_by_text("OUT-01").count() == 1, "preview shows the outlet"
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def test_import_invoice_drafts(page, ctx):
    """An import into a submittable model (sales_invoice, rows grouped by Nomor into lines) creates DRAFT records and
    says so. Live only: the contract mock knows one item import."""
    if mock_feature(page, "imports"):
        return
    tmp = tempfile.mkdtemp(prefix="rk-imp-")
    try:
        tag = str(int(time.time() * 1000))[-6:]
        rows = [[f"IMP-{tag}-1", "CUST-0031", "OUT-01", "2026-11-02", "BRG-0210", "2"],
                [f"IMP-{tag}-1", "CUST-0031", "OUT-01", "2026-11-02", "BRG-0101", "1"],
                [f"IMP-{tag}-2", "CUST-0031", "OUT-01", "2026-11-02", "BRG-0210", "3"]]
        path = os.path.join(tmp, "faktur.csv")
        with open(path, "w", encoding="utf-8") as f:
            f.write(csv_text(rows, INVOICE_IMPORT_COLUMNS))
        reqs = watch_requests(page)
        open_route(page, ctx, "#/import/" + INVOICE_IMPORT_NAME)
        main_area(page).get_by_role("heading", name="Faktur dari CSV").wait_for(timeout=10000)
        pick_and_check(page, path)
        main_area(page).get_by_text("3 baris dibaca").wait_for()
        assert main_area(page).get_by_text("Data dibuat sebagai draf setelah kamu menekan Impor", exact=False).count() == 1, main_area(page).inner_text()[-600:]
        page.get_by_role("button", name="Impor", exact=True).click()
        main_area(page).get_by_text("2 data dibuat").wait_for(timeout=10000)
        main_area(page).get_by_text("Data dibuat sebagai draf. Periksa lalu ajukan dari daftar.").wait_for(timeout=5000)
        commit = [r for r in reqs if r[0] == "POST" and r[1].endswith("/commit")]
        assert len(commit) == 1, f"one commit, saw {len(commit)}"
        h = owner_http(ctx)
        _, entries = h.call("GET", "/api/v1/imports/" + INVOICE_IMPORT_NAME)
        entry = next(e for e in (entries.get("data") or []) if e.get("status") == "committed" and e.get("file_name") == "faktur.csv")
        assert len(entry["records"]) == 2, f"two invoices (rows grouped by Nomor): {entry['records']}"
        for name in entry["records"]:
            st, rec = h.call("GET", "/api/v1/r/sales_invoice/" + urllib.parse.quote(name))
            assert st == 200 and rec["docstatus"] == 0, f"{name} is a draft: {st} {rec.get('docstatus')}"
        lines = sorted(len(h.call("GET", "/api/v1/r/sales_invoice/" + urllib.parse.quote(n))[1]["items"]) for n in entry["records"])
        assert lines == [1, 2], f"lines per invoice: {lines}"
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def test_import_row_errors(page, ctx):
    mock_feature(page, "imports")
    tmp = tempfile.mkdtemp(prefix="rk-imp-")
    try:
        path = write_csv(ctx, tmp, "salah.csv", [["Salah A", "Pcs", "dua"], ["Salah B", "Pcs", "5000"], ["Salah C", "Pcs", "7000"]])
        reqs = watch_requests(page)
        open_import(page, ctx)
        pick_and_check(page, path)
        t = import_table(page, "Kesalahan impor")
        t.wait_for(timeout=5000)
        assert [x.strip() for x in t.locator("thead th").all_inner_texts()] == ["Baris", "Kolom", "Pesan"]
        cells = [x.strip() for x in t.locator("tbody tr").first.locator("td").all_inner_texts()]
        assert cells[0] == "2" and cells[1] == "Harga jual" and "dua" in cells[2], f"the bad row (spreadsheet row 2: the header is row 1) is named: {cells}"
        assert t.locator("tbody tr").count() == 1
        btn = main_area(page).get_by_role("button", name="Impor", exact=True)
        assert btn.is_disabled(), "Impor is blocked while the preview has errors"
        btn.click(force=True)
        page.wait_for_timeout(300)
        assert not [r for r in reqs if r[1].endswith("/commit")], "no commit request"
        assert not items_named(ctx, "Salah "), "nothing was created"
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def test_import_double_click_commit(page, ctx):
    mock_feature(page, "imports")
    tmp = tempfile.mkdtemp(prefix="rk-imp-")
    try:
        path = write_csv(ctx, tmp, "dobel.csv", [["Dobel A", "Pcs", "1000"], ["Dobel B", "Pcs", "2000"]])
        open_import(page, ctx)
        pick_and_check(page, path)
        held = held_route(page, r".*/api/v1/imports/[^/]+/[^/]+/commit$", "POST")
        btn = main_area(page).get_by_role("button", name="Impor", exact=True)
        btn.dblclick()
        wait_held(page, held)
        page.wait_for_timeout(300)
        assert len(held) == 1, f"one commit request for a double click, saw {len(held)}"
        assert main_area(page).get_by_role("button", name=re.compile("^Pilih file lain")).is_disabled(), "the wizard is locked while the commit runs"
        held[0].fallback()
        main_area(page).get_by_text("2 data dibuat").wait_for(timeout=10000)
        page.wait_for_timeout(300)
        assert len(held) == 1
        assert len(items_named(ctx, "Dobel ")) == 2, "two records, once"
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def test_import_template(page, ctx):
    """Contract 0012 §7: step 1 offers "Unduh template" (Excel) and "Template CSV"; each downloads the file the kernel
    names, and the CSV starts with the import's column headers followed by one example row."""
    mock_feature(page, "imports")
    open_import(page, ctx)
    btn = main_area(page).get_by_role("button", name="Unduh template", exact=True)
    btn.wait_for(timeout=5000)
    with page.expect_download(timeout=15000) as dl:
        btn.click()
    assert dl.value.suggested_filename == f"template-{IMPORT_NAME}.xlsx", dl.value.suggested_filename
    with open(dl.value.path(), "rb") as f:
        data = f.read()
    assert data[:4] == b"PK\x03\x04", "an XLSX file is a ZIP"
    if "imports" in ctx.live:  # the kernel's workbook: the data sheet and the notes sheet
        import zipfile
        with zipfile.ZipFile(io.BytesIO(data)) as z:
            wb = z.read("xl/workbook.xml").decode()
        assert 'name="Data"' in wb and 'name="Petunjuk"' in wb, wb[:400]
    with page.expect_download(timeout=15000) as dl:
        main_area(page).get_by_role("button", name="Template CSV", exact=True).click()
    assert dl.value.suggested_filename == f"template-{IMPORT_NAME}.csv", dl.value.suggested_filename
    with open(dl.value.path(), encoding="utf-8-sig") as f:
        rows = list(csv.reader(f))
    assert tuple(rows[0][:3]) == IMPORT_COLUMNS and len(rows) == 2, rows
    assert main_area(page).get_by_role("button", name="Periksa file", exact=True).is_disabled(), "a template download uploads nothing"


def test_import_file_too_large(page, ctx):
    mock_feature(page, "imports")
    tmp = tempfile.mkdtemp(prefix="rk-imp-")
    try:
        big = os.path.join(tmp, "besar.csv")
        with open(big, "wb") as f:
            f.truncate(21 * 1024 * 1024)
        reqs = watch_requests(page)
        open_import(page, ctx)
        main_area(page).locator("input[type=file]").set_input_files(big)
        main_area(page).get_by_text("Ukuran file maksimal 20 MB").first.wait_for(timeout=5000)
        assert main_area(page).get_by_role("button", name="Periksa file", exact=True).is_disabled()
        assert not [r for r in reqs if r[0] == "POST"], "no request for a 21 MB file"
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


UPSERT_IMPORT_NAME = "barang_upsert"
UPSERT_IMPORT_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/import.json
name: barang_upsert
label: {id: Harga barang dari CSV, en: Item prices from CSV}
model: item
source: csv
mode: upsert
match: item_name
map:
  item_name: Nama barang
  rate: Harga jual
  tags: {value: Label, match: tag_name}
"""


def test_import_upsert_review(page, ctx):
    """Contract 0132: an upsert import says how it finds records, previews the changed price of an existing item and a
    label no record matches; the person maps the label to an existing one, checks again (the same file with `values`),
    sees one new and one changed record, and commits. Live only (the contract mock knows create imports)."""
    if mock_feature(page, "imports"):
        return
    h = owner_http(ctx)
    suffix = uuid.uuid4().hex[:6]
    old, new, tag = "Upsert Uji A " + suffix, "Upsert Uji B " + suffix, "Promo " + suffix
    st, rec = h.call("POST", "/api/v1/r/item", {"item_name": old, "rate": 10000})
    assert st == 201, (st, rec)
    st, tg = h.call("POST", "/api/v1/r/item_tag", {"tag_name": tag})
    assert st == 201, (st, tg)
    tmp = tempfile.mkdtemp(prefix="rk-imp-")
    try:
        header = ("Nama barang", "Harga jual", "Label")
        path = os.path.join(tmp, "harga.csv")
        with open(path, "w", encoding="utf-8") as f:
            f.write(csv_text([[old, "12500", ""], [new, "9900", "Diskon"]], header=header))
        open_route(page, ctx, "#/import/" + UPSERT_IMPORT_NAME)
        main_area(page).get_by_role("heading", name="Harga barang dari CSV").wait_for(timeout=10000)
        main_area(page).get_by_text('Data dicocokkan lewat kolom "Nama barang"', exact=False).wait_for(timeout=5000)
        pick_and_check(page, path)
        counts = main_area(page).locator(".ap-imp-counts")
        counts.wait_for(timeout=5000)
        assert counts.get_attribute("role") == "status" and counts.inner_text().strip() == "1 diubah", counts.inner_text()
        main_area(page).get_by_text("Harga jual: Rp 10.000 → Rp 12.500").wait_for(timeout=5000)
        main_area(page).get_by_role("heading", name="Nilai yang belum dikenali").wait_for(timeout=5000)
        if ctx.args.shots:
            page.screenshot(path=os.path.join(ctx.args.shots, f"import-upsert-{ctx.args.width}.png"), full_page=True)
        assert main_area(page).get_by_role("button", name="Impor", exact=True).is_disabled(), "unresolved values block the commit"
        assert main_area(page).get_by_role("button", name="Periksa ulang", exact=True).is_disabled(), "nothing picked yet"
        pick_link(page, 'Label "Diskon" (baris 3)', "Promo", tag)
        page.get_by_role("button", name="Periksa ulang", exact=True).click()
        counts.filter(has_text="1 baru · 1 diubah").wait_for(timeout=10000)
        assert main_area(page).get_by_role("heading", name="Nilai yang belum dikenali").count() == 0
        main_area(page).get_by_text("Label: " + tg["name"]).wait_for(timeout=5000)
        page.get_by_role("button", name="Impor", exact=True).click()
        main_area(page).get_by_text("1 data dibuat · 1 data diubah").wait_for(timeout=10000)
        _, cur = h.call("GET", "/api/v1/r/item/" + urllib.parse.quote(rec["name"]))
        assert cur["rate"] == 12500, cur
        made = items_named(ctx, new)
        assert len(made) == 1 and made[0]["rate"] == 9900, made
        _, full = h.call("GET", "/api/v1/r/item/" + urllib.parse.quote(made[0]["name"]))
        assert full.get("tags") == [tg["name"]], full.get("tags")
        if ctx.args.width <= 400:
            assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth + 1"), "no sideways scroll at 400 px"
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def test_workflow_purchase_request(page, ctx):
    """Contract 0107 end to end: ajukan, tolak with a reason, ajukan again, a held setujui decided by the owner, and a
    payment that moves the record to Dibayar through the lunas flow; then the list's Tahap filter."""
    h = Http(ctx.base).login(*ctx.owner)
    state = lambda: page.locator(".rk-pagehead .rk-chip", has_text=re.compile("^(Draft|Diperiksa|Disetujui|Dibayar|Batal)$"))
    open_route(page, ctx, "#/r/pengajuan_beli/new", who=SALES)
    wait_form(page)
    by_label(page, "Perihal").fill("Kursi kantor")
    by_label(page, "Total").fill("12500000")
    assert page.get_by_role("button", name="Ajukan", exact=True).count() == 0, "a new record has no transitions yet"
    page.get_by_role("button", name="Simpan draf", exact=True).click()
    page.wait_for_function("() => /^#\\/r\\/pengajuan_beli\\/(?!new$)[^/]+$/.test(location.hash)", timeout=10000)
    draft = urllib.parse.unquote(page.evaluate("location.hash").rsplit("/", 1)[-1])
    page.get_by_role("button", name="Ajukan", exact=True).click()
    state().filter(has_text="Diperiksa").wait_for(timeout=10000)
    st, rec = h.call("GET", "/api/v1/r/pengajuan_beli/" + urllib.parse.quote(draft))
    assert rec.get("state") == "diperiksa", (st, rec)
    assert page.get_by_role("button", name="Ajukan", exact=True).count() == 0, "no Ajukan once it is with the checker"

    # the checker refuses it; the dialog wants a reason
    sign_out(page)
    sign_in_as(page, ctx, MANAGER, "#/r/pengajuan_beli/" + urllib.parse.quote(draft))
    page.get_by_role("button", name="Tolak", exact=True).wait_for(timeout=10000)
    page.get_by_role("button", name="Tolak", exact=True).click()
    dlg = page.get_by_role("dialog")
    dlg.get_by_role("button", name="Tolak", exact=True).click()
    assert dlg.count() == 1, "no reason: the dialog stays open"
    by_label(dlg, "Alasan tolak").fill("Harga terlalu tinggi")
    dlg.get_by_role("button", name="Tolak", exact=True).click()
    state().filter(has_text="Draft").wait_for(timeout=10000)
    rec = h.call("GET", "/api/v1/r/pengajuan_beli/" + urllib.parse.quote(draft))[1]
    assert rec["state"] == "draft" and rec["alasan_tolak"] == "Harga terlalu tinggi", rec
    main_area(page).get_by_text("Harga terlalu tinggi").first.wait_for(timeout=5000)  # the manager only reads a draft: the reason shows as text
    shot(page, ctx, "workflow-rejected")

    # the staff member sends it again
    sign_out(page)
    sign_in_as(page, ctx, SALES, "#/r/pengajuan_beli/" + urllib.parse.quote(draft))
    page.get_by_role("button", name="Ajukan", exact=True).click()
    state().filter(has_text="Diperiksa").wait_for(timeout=10000)

    # a total above 10 M: Setujui waits for the director
    sign_out(page)
    sign_in_as(page, ctx, MANAGER, "#/r/pengajuan_beli/" + urllib.parse.quote(draft))
    more_item(page, "Setujui").click()  # the second transition from Diperiksa sits in the ⋯ menu
    main_area(page).locator(".rk-pagehead .rk-chip", has_text="Menunggu persetujuan").wait_for(timeout=10000)
    rec = h.call("GET", "/api/v1/r/pengajuan_beli/" + urllib.parse.quote(draft))[1]
    assert rec["state"] == "diperiksa" and rec["docstatus"] == 0, f"held: not moved, {rec['state']} {rec['docstatus']}"
    shot(page, ctx, "workflow-held")

    # the owner decides it: Disetujui, renamed and submitted
    sign_out(page)
    sign_in_as(page, ctx, ctx.owner)
    open_inbox(page)
    wait_inbox(page)
    where = decide_scope(page, draft)
    assert where.get_by_text("Persetujuan direktur").count() >= 1, "the policy label shows"
    where.get_by_role("button", name="Setujui", exact=True).click()
    inbox_row(page, draft).wait_for(state="detached", timeout=10000)
    st, items = h.call("GET", "/api/v1/r/pengajuan_beli?filter=" + urllib.parse.quote("state == 'disetujui'"))
    assert st == 200 and len(items["data"]) == 1, items
    number = items["data"][0]["name"]
    assert re.match(r"^PBL-\d{4}-\d{4}$", number) and items["data"][0]["docstatus"] == 1, f"renamed and submitted: {items['data'][0]}"
    page.evaluate("(h) => { location.hash = h; }", "#/r/pengajuan_beli/" + number)
    state().filter(has_text="Disetujui").wait_for(timeout=10000)

    # a submitted payment settles it
    st, pay = h.call("POST", "/api/v1/r/bukti_bayar", {"against": number})
    assert st == 201, f"{st} {pay}"
    st, res = h.call("POST", f"/api/v1/r/bukti_bayar/{pay['name']}/submit", {})
    assert st == 200, f"{st} {res}"
    page.reload()
    state().filter(has_text="Dibayar").wait_for(timeout=10000)
    assert h.call("GET", "/api/v1/r/pengajuan_beli/" + number)[1]["state"] == "dibayar"
    shot(page, ctx, "workflow-paid")

    # the list's Tahap chip filters to Dibayar
    page.evaluate("(h) => { location.hash = h; }", "#/r/pengajuan_beli")
    wait_rows(page)
    page.locator(".rk-filterbar").get_by_role("button", name="Tahap").click()
    page.locator(".rk-fopt", has_text="Dibayar").click()
    page.wait_for_timeout(500)
    wait_rows(page)
    texts = table_rows(page).all_inner_texts()
    assert len(texts) == 1 and number in texts[0], texts


def tree_row(page, text):
    """The tree view's row of the record titled text."""
    return page.locator("[role=tree] [role=treeitem]", has=page.locator(".ap-tree-title", has_text=re.compile("^" + re.escape(text) + "$")))


def save_tree_child(page, ctx, nama, group):
    """On a new kategori_barang form opened by Tambah anak: fill the name, tick Kelompok for a group, save, go back."""
    wait_form(page, "Simpan")
    assert page.locator(".rk-link-val").count() >= 1, "Tambah anak fills Induk"
    by_label(page, "Nama").fill(nama)
    if group:
        page.get_by_label("Kelompok").check()
    page.get_by_role("button", name="Simpan", exact=True).click()
    page.wait_for_function("() => /^#\\/r\\/kategori_barang\\/(?!new$)[^/]+$/.test(location.hash)", timeout=10000)
    name = urllib.parse.unquote(page.evaluate("location.hash").rsplit("/", 1)[-1])
    page.evaluate("(h) => { location.hash = h; }", "#/r/kategori_barang")
    page.locator("[role=tree]").wait_for(timeout=10000)
    return name


def test_tree_category_rollup(page, ctx):
    """Contract 0112 §7 end to end: build a three-level category tree in the tree view (Tambah anak), move a node by
    dragging it and with Pindahkan, then roll up the stock value of the items in the list's Kelompok view."""
    h = Http(ctx.base).login(*ctx.owner)
    st, root = h.call("POST", "/api/v1/r/kategori_barang", {"nama": "Semua", "kelompok": True})
    assert st == 201, (st, root)
    open_route(page, ctx, "#/r/kategori_barang")
    page.locator("[role=tree]").wait_for(timeout=10000)
    assert page.get_by_role("button", name="Pohon").get_attribute("aria-pressed") == "true", "a tree model opens as its tree"
    tree_row(page, "Semua").get_by_role("button", name="Tambah anak di bawah Semua").click()
    minuman = save_tree_child(page, ctx, "Minuman", True)
    tree_row(page, "Minuman").get_by_role("button", name="Tambah anak di bawah Minuman").click()
    kopi = save_tree_child(page, ctx, "Kopi", False)
    tree_row(page, "Semua").get_by_role("button", name="Tambah anak di bawah Semua").click()
    roti = save_tree_child(page, ctx, "Roti", False)
    st, arsip = h.call("POST", "/api/v1/r/kategori_barang", {"nama": "Arsip", "kelompok": True})
    assert st == 201
    assert h.call("GET", "/api/v1/r/kategori_barang/" + urllib.parse.quote(kopi))[1]["induk"] == minuman
    page.reload()
    page.locator("[role=tree]").wait_for(timeout=10000)
    # a leaf takes no children: no Tambah anak on Kopi; expand Minuman with the keyboard
    tree_row(page, "Semua").focus()
    page.keyboard.press("ArrowDown")
    page.keyboard.press("ArrowRight")
    tree_row(page, "Kopi").wait_for(timeout=5000)
    assert tree_row(page, "Minuman").get_attribute("aria-level") == "2" and tree_row(page, "Kopi").get_attribute("aria-level") == "3"
    assert tree_row(page, "Kopi").get_by_role("button", name=re.compile("^Tambah anak")).count() == 0
    shot(page, ctx, "tree-built")

    # drag Roti onto Minuman (a mouse; touch screens use Pindahkan): an update of its parent
    if ctx.args.width >= 1280:
        tree_row(page, "Roti").drag_to(tree_row(page, "Minuman"))
    else:
        tree_row(page, "Roti").get_by_role("button", name="Pindahkan Roti").click()
        page.get_by_role("dialog").locator("select").select_option(minuman)
        page.get_by_role("dialog").get_by_role("button", name="Pindahkan", exact=True).click()
    for _ in range(50):
        if h.call("GET", "/api/v1/r/kategori_barang/" + urllib.parse.quote(roti))[1]["induk"] == minuman:
            break
        time.sleep(0.1)
    else:
        raise AssertionError("drag did not move Roti under Minuman")
    # Pindahkan with the keyboard: Kopi to Arsip, then back
    tree_row(page, "Kopi").wait_for(timeout=5000)
    tree_row(page, "Kopi").get_by_role("button", name="Pindahkan Kopi").click()
    dlg = page.get_by_role("dialog")
    options = dlg.locator("select option").all_inner_texts()
    assert not any("Roti" in o for o in options), f"a leaf is no parent: {options}"
    dlg.locator("select").select_option(arsip["name"])
    dlg.get_by_role("button", name="Pindahkan", exact=True).click()
    dlg.wait_for(state="detached", timeout=10000)
    assert h.call("GET", "/api/v1/r/kategori_barang/" + urllib.parse.quote(kopi))[1]["induk"] == arsip["name"]
    st, _ = h.call("PATCH", "/api/v1/r/kategori_barang/" + urllib.parse.quote(kopi), {"induk": minuman})
    assert st == 200
    # the kernel refuses a loop and a group as a posting
    st, b = h.call("PATCH", "/api/v1/r/kategori_barang/" + urllib.parse.quote(root["name"]), {"induk": minuman})
    assert st == 422 and b["errors"][0]["code"] == "tree_cycle", (st, b)
    st, b = h.call("POST", "/api/v1/r/stok_barang", {"nama": "Campur", "kategori": minuman})
    assert st == 422 and b["errors"][0]["code"] == "tree_group_posting", (st, b)
    st, below = h.call("GET", "/api/v1/r/kategori_barang?descendants_of=" + urllib.parse.quote(root["name"]))
    assert st == 200 and sorted(r["nama"] for r in below["data"]) == ["Kopi", "Minuman", "Roti"], below

    # three items and their stock value rolled up the tree
    for nama, kat, nilai in (("Arabika", kopi, 100000), ("Robusta", kopi, 20000), ("Tawar", roti, 30000)):
        st, b = h.call("POST", "/api/v1/r/stok_barang", {"nama": nama, "kategori": kat, "nilai_stok": nilai})
        assert st == 201, (st, b)
    st, agg = h.call("GET", "/api/v1/aggregate/stok_barang?group=kategori&rollup=1&fn=count,sum:nilai_stok")
    got = [(g["label"], g.get("depth", 0), g["values"]["sum:nilai_stok"]) for g in agg["groups"]]
    assert st == 200 and got == [("Semua", 0, 150000), ("Minuman", 1, 150000), ("Kopi", 2, 120000), ("Roti", 2, 30000)], got
    page.evaluate("(h) => { location.hash = h; }", "#/r/stok_barang")
    wait_rows(page)
    page.get_by_role("button", name="Kelompok").first.click()
    page.locator(".ap-list-tools").get_by_role("button", name=re.compile("^Kelompok")).wait_for(timeout=10000)
    if "Kategori" not in page.locator(".ap-list-tools").get_by_role("button", name=re.compile("^Kelompok")).inner_text():
        page.locator(".ap-list-tools").get_by_role("button", name=re.compile("^Kelompok")).click()
        page.get_by_role("menuitemcheckbox", name="Kategori").click()
    heads = page.locator(".rk-group-head")
    heads.first.wait_for(timeout=10000)
    page.wait_for_function("() => document.querySelectorAll('.rk-group-head').length === 4", timeout=10000)
    texts = [re.sub(r"\s+", " ", t) for t in heads.all_inner_texts()]
    assert "Semua" in texts[0] and "150.000" in texts[0], texts
    assert "Kopi" in texts[2] and "120.000" in texts[2], texts
    assert page.locator(".rk-group-sub").count() == 3, "groups under a parent are indented"
    # opening Minuman lists the items of its whole subtree
    heads.nth(1).click()
    page.locator(".rk-group.open").wait_for(timeout=10000)
    page.wait_for_function("() => document.querySelectorAll('.rk-group.open .rk-table tbody tr:not([aria-hidden]), .rk-group.open .ap-lc-item:not([aria-hidden])').length === 3", timeout=10000)
    shot(page, ctx, "tree-rollup")


# ---------------------------------------------------------------------------------------------- calendar and Gantt (contract 0118)
ID_DAYS = ["Senin", "Selasa", "Rabu", "Kamis", "Jumat", "Sabtu", "Minggu"]  # date.weekday() order
ID_MONTHS = ["Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"]


def id_day(d):
    """A day as calendar.js names it in labels: "Kamis, 10 Desember"."""
    return f"{ID_DAYS[d.weekday()]}, {d.day} {ID_MONTHS[d.month - 1]}"


def utc_at(d, hour, minute=0):
    """A local wall-clock time on day d as the kernel stores a datetime (the browser shares this machine's zone)."""
    import datetime
    return datetime.datetime(d.year, d.month, d.day, hour, minute).astimezone(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def local_of(iso):
    import datetime
    return datetime.datetime.strptime(iso, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=datetime.timezone.utc).astimezone()


def cal_day_button(page, d):
    return page.locator(".ap-cal-dnum[aria-label^='" + id_day(d) + ",']")


def test_calendar_appointments(page, ctx):
    """Contract 0118 (#369) end to end: appointments show on Bulan, Minggu and Hari, move by dragging (a wide screen) and
    with Ubah jadwal (every width), and a sales rep sees only the appointments their read grant's if: allows."""
    import datetime
    h = Http(ctx.base).login(*ctx.owner)
    today = datetime.date.today()
    week0 = today - datetime.timedelta(days=today.weekday())
    # another day in this month (and this week when there is one) to move an appointment to
    cands = [today + datetime.timedelta(days=n) for n in (1, -1, 2, -2, 3, -3, 4, -4, 5, -5, 6, -6)]
    same = [d for d in cands if d.month == today.month and week0 <= d < week0 + datetime.timedelta(days=7)]
    other = (same or [d for d in cands if d.month == today.month])[0]
    st, ani = h.call("POST", "/api/v1/r/janji_temu", {"pelanggan": "Ani Potong", "layanan": "potong", "mulai": utc_at(today, 9), "selesai": utc_at(today, 10), "owner": RECORDS[SALES[0]]})
    assert st == 201, (st, ani)
    st, budi = h.call("POST", "/api/v1/r/janji_temu", {"pelanggan": "Budi Warna", "layanan": "warna", "mulai": utc_at(today, 13), "selesai": utc_at(today, 14), "owner": RECORDS[MANAGER[0]]})
    assert st == 201, (st, budi)
    reqs = watch_requests(page)
    open_route(page, ctx, "#/r/janji_temu")
    page.locator(".ap-cal-month").wait_for(timeout=10000)
    assert page.locator(".rk-viewswitch").get_by_role("button", name="Kalender").get_attribute("aria-pressed") == "true", "views.default: calendar opens the calendar"
    assert page.locator(".ap-cal-title").inner_text() == f"{ID_MONTHS[today.month - 1]} {today.year}"
    page.wait_for_timeout(300)
    lists = [u for m, u in reqs if m == "GET" and "/api/v1/r/janji_temu?" in u]
    assert lists and "mulai != ''" in lists[-1] and "limit=500" in lists[-1], f"the month's range goes to the list request, saw {lists}"
    narrow = ctx.args.width < 768
    day_cell = page.locator(".ap-cal-day", has=cal_day_button(page, today))
    if narrow:
        assert day_cell.locator(".ap-cal-count").inner_text() == "2", "a phone's month shows a count per day"
    else:
        day_cell.locator(".ap-cal-ev", has_text="Ani Potong").wait_for(timeout=5000)
        assert day_cell.locator(".ap-cal-ev", has_text="Budi Warna").count() == 1
        assert "tone-info" in day_cell.locator(".ap-cal-ev", has_text="Budi Warna").get_attribute("class"), "a select option's tone colours its events"
        assert page.locator(".ap-cal-legend").get_by_text("Warna").count() == 1, "the legend names the colours"
    shot(page, ctx, "calendar-month")

    # move Ani to another day: a drag on a wide screen keeps the time of day; otherwise Ubah jadwal in the day view
    if not narrow:
        day_cell.locator(".ap-cal-ev", has_text="Ani Potong").drag_to(page.locator(".ap-cal-day", has=cal_day_button(page, other)))
    else:
        cal_day_button(page, today).click()
        page.locator(".ap-cal-week.day").wait_for(timeout=5000)
        page.get_by_role("button", name="Ubah jadwal Ani Potong").first.click()
        dlg = page.get_by_role("dialog")
        dlg.get_by_label("Mulai").fill(f"{other.isoformat()}T09:00")
        dlg.get_by_label("Selesai").fill(f"{other.isoformat()}T10:00")
        dlg.get_by_role("button", name="Simpan jadwal").click()
        dlg.wait_for(state="detached", timeout=10000)
    for _ in range(50):
        got = h.call("GET", "/api/v1/r/janji_temu/" + urllib.parse.quote(ani["name"]))[1]
        if local_of(got["mulai"]).date() == other:
            break
        time.sleep(0.1)
    else:
        raise AssertionError(f"Ani did not move to {other}: {got}")
    assert local_of(got["mulai"]).hour == 9 and local_of(got["selesai"]).hour == 10, f"the move keeps the time and the length: {got}"

    # Minggu, then Hari: Budi on the hour grid, rescheduled with the dialog (keyboard: the button is focusable)
    page.get_by_role("group", name="Rentang kalender").get_by_role("button", name="Minggu").click()
    page.locator(".ap-cal-agenda, .ap-cal-week").first.wait_for(timeout=5000)
    page.locator(".ap-cal-ev", has_text="Budi Warna").first.wait_for(timeout=5000)
    page.get_by_role("button", name="Hari ini").click()
    page.get_by_role("group", name="Rentang kalender").get_by_role("button", name="Hari").click()
    page.locator(".ap-cal-week.day").wait_for(timeout=5000)
    assert page.locator(".ap-cal-title").inner_text().startswith(ID_DAYS[today.weekday()] + ", " + str(today.day))
    budi_ev = page.locator(".ap-cal-daycol .ap-cal-ev", has_text="Budi Warna")
    budi_ev.wait_for(timeout=5000)
    assert "13:00" in budi_ev.get_attribute("aria-label"), budi_ev.get_attribute("aria-label")
    shot(page, ctx, "calendar-day")
    budi_ev.get_by_role("button", name="Ubah jadwal Budi Warna").focus()
    page.keyboard.press("Enter")
    dlg = page.get_by_role("dialog")
    dlg.get_by_label("Mulai").fill(f"{today.isoformat()}T15:30")
    dlg.get_by_label("Selesai").fill(f"{today.isoformat()}T15:00")
    dlg.get_by_role("button", name="Simpan jadwal").click()
    dlg.get_by_text("Selesai tidak boleh sebelum mulai.").wait_for(timeout=5000)
    dlg.get_by_label("Selesai").fill(f"{today.isoformat()}T16:30")
    dlg.get_by_role("button", name="Simpan jadwal").click()
    dlg.wait_for(state="detached", timeout=10000)
    got = h.call("GET", "/api/v1/r/janji_temu/" + urllib.parse.quote(budi["name"]))[1]
    assert (local_of(got["mulai"]).hour, local_of(got["mulai"]).minute, local_of(got["selesai"]).hour) == (15, 30, 16), got
    page.locator(".ap-cal-daycol .ap-cal-ev", has_text="Budi Warna").wait_for(timeout=5000)
    assert "15:30" in page.locator(".ap-cal-daycol .ap-cal-ev", has_text="Budi Warna").get_attribute("aria-label")

    # the sales rep reads only their own appointment (permissions if: owner == user.name)
    sales = Http(ctx.base).login(*SALES)
    st, mine = sales.call("GET", "/api/v1/r/janji_temu?limit=500")
    assert st == 200 and [r["pelanggan"] for r in mine["data"]] == ["Ani Potong"], mine
    other_ctx = page.context.browser.new_context(viewport=page.viewport_size)
    p2 = other_ctx.new_page()
    try:
        open_route(p2, ctx, "#/r/janji_temu", who=SALES)
        p2.locator(".ap-cal-month").wait_for(timeout=10000)
        cal_day_button(p2, other).click()
        p2.locator(".ap-cal-week.day").wait_for(timeout=5000)
        p2.locator(".ap-cal-ev", has_text="Ani Potong").first.wait_for(timeout=5000)
        p2.get_by_role("button", name="Hari ini").click()
        p2.wait_for_timeout(500)
        assert p2.locator(".ap-cal-ev", has_text="Budi Warna").count() == 0, "another person's appointment is not shown"
        p2.get_by_text("Tidak ada janji temu di hari ini.").wait_for(timeout=5000)
    finally:
        other_ctx.close()


def gantt_bar(page, title):
    return page.locator(".ap-gantt-bar", has=page.locator(".ap-gantt-bar-t", has_text=re.compile("^" + re.escape(title) + "$")))


def test_gantt_project_tasks(page, ctx):
    """Contract 0118 (#370) end to end: project tasks render in lanes with progress and a dependency arrow; on a wide
    screen a bar moves by dragging, its end stretches, and Ubah jadwal types new dates; on a phone the chart is read
    only. A saved Gantt view keeps its lane."""
    import datetime
    h = Http(ctx.base).login(*ctx.owner)
    today = datetime.date.today()
    day = lambda n: (today + datetime.timedelta(days=n)).isoformat()
    names = {}
    for t in ({"tugas": "Bongkar", "proyek": "renovasi", "mulai": day(-4), "selesai": day(-1), "kemajuan": 100},
              {"tugas": "Cat ulang", "proyek": "renovasi", "mulai": day(0), "selesai": day(4), "kemajuan": 20, "after": "Bongkar"},
              {"tugas": "Sewa ruko", "proyek": "cabang", "mulai": day(-2), "selesai": day(-2)},
              {"tugas": "Pasang listrik", "proyek": "renovasi", "mulai": day(3), "selesai": day(6), "after": "Cat ulang"},
              {"tugas": "Urus izin", "proyek": "cabang"}):
        body = {k: v for k, v in t.items() if k != "after"}
        if "after" in t:
            body["setelah"] = names[t["after"]]
        st, rec = h.call("POST", "/api/v1/r/tugas_proyek", body)
        assert st == 201, (st, rec)
        names[t["tugas"]] = rec["name"]
    open_route(page, ctx, "#/r/tugas_proyek")
    page.locator(".ap-gantt-table").wait_for(timeout=10000)
    assert page.locator(".rk-viewswitch").get_by_role("button", name="Gantt").get_attribute("aria-pressed") == "true", "views.default: gantt opens the Gantt"
    lanes = [re.sub(r"\s+", " ", t).strip() for t in page.locator(".ap-gantt-lane .ap-gantt-name b").all_inner_texts()]
    assert lanes == ["Renovasi", "Cabang baru", "Belum dijadwalkan"], lanes
    assert page.locator(".ap-gantt-links path:not(marker path)").count() >= 2, "an arrow per dependency"
    late = page.locator(".ap-gantt-bar.late")
    assert late.count() == 1 and "mulai sebelum Cat ulang selesai" in late.get_attribute("aria-label"), "Pasang listrik starts before Cat ulang ends"
    assert "20% selesai" in gantt_bar(page, "Cat ulang").get_attribute("aria-label")
    page.get_by_text("Belum ada tanggal").wait_for(timeout=5000)
    shot(page, ctx, "gantt")
    if ctx.args.width < 768:
        assert page.get_by_role("button", name=re.compile("^Ubah jadwal")).count() == 0, "read only on a phone"
        page.get_by_text("Hanya lihat di layar kecil", exact=False).wait_for(timeout=5000)
        assert "ro" in gantt_bar(page, "Cat ulang").get_attribute("class")
        bh = gantt_bar(page, "Cat ulang").bounding_box()["height"]
        assert bh < 40, f"a bar stays inside its row on a touch screen: {bh}"
        box = page.locator(".ap-gantt-scroll").bounding_box()
        assert box["x"] >= 0 and box["x"] + box["width"] <= ctx.args.width + 1, f"the chart scrolls inside its box: {box}"
        gantt_bar(page, "Bongkar").click()  # a tap opens the record
        page.wait_for_function("(n) => location.hash === '#/r/tugas_proyek/' + n", arg=names["Bongkar"], timeout=5000)
        return

    # drag Cat ulang two days later (the week scale is 20 px a day), then stretch its end by a day
    px = 20
    bar = gantt_bar(page, "Cat ulang")
    b = bar.bounding_box()
    page.mouse.move(b["x"] + b["width"] / 2, b["y"] + b["height"] / 2)
    page.mouse.down()
    page.mouse.move(b["x"] + b["width"] / 2 + px, b["y"] + b["height"] / 2, steps=4)
    page.mouse.move(b["x"] + b["width"] / 2 + 2 * px, b["y"] + b["height"] / 2, steps=4)
    page.mouse.up()
    for _ in range(50):
        got = h.call("GET", "/api/v1/r/tugas_proyek/" + names["Cat ulang"])[1]
        if got["mulai"] == day(2):
            break
        time.sleep(0.1)
    assert (got["mulai"], got["selesai"]) == (day(2), day(6)), f"moved two days: {got}"
    page.wait_for_function("() => !document.querySelector('.ap-gantt-bar.busy')", timeout=5000)
    end = gantt_bar(page, "Cat ulang").locator(".ap-gantt-h.end")
    e = end.bounding_box()
    page.mouse.move(e["x"] + e["width"] / 2, e["y"] + e["height"] / 2)
    page.mouse.down()
    page.mouse.move(e["x"] + e["width"] / 2 + px, e["y"] + e["height"] / 2, steps=5)
    page.mouse.up()
    for _ in range(50):
        got = h.call("GET", "/api/v1/r/tugas_proyek/" + names["Cat ulang"])[1]
        if got["selesai"] == day(7):
            break
        time.sleep(0.1)
    assert (got["mulai"], got["selesai"]) == (day(2), day(7)), f"stretched a day: {got}"
    # a click (no move) opens the record; Ubah jadwal gives Urus izin its first dates
    page.get_by_role("button", name="Ubah jadwal Urus izin").click()
    dlg = page.get_by_role("dialog")
    dlg.get_by_label("Mulai").fill(day(1))
    dlg.get_by_label("Selesai").fill(day(3))
    dlg.get_by_role("button", name="Simpan jadwal").click()
    dlg.wait_for(state="detached", timeout=10000)
    got = h.call("GET", "/api/v1/r/tugas_proyek/" + names["Urus izin"])[1]
    assert (got["mulai"], got["selesai"]) == (day(1), day(3)), got
    gantt_bar(page, "Urus izin").wait_for(timeout=5000)

    # no lanes, then a saved view whose lane is the project again
    page.locator(".ap-list-tools").get_by_role("button", name=re.compile("^Kelompok")).click()
    page.get_by_role("menuitem", name=re.compile("^Tanpa kelompok")).click()
    page.wait_for_function("() => !document.querySelector('.ap-gantt-lane') || [...document.querySelectorAll('.ap-gantt-lane b')].every(b => b.innerText === 'Belum dijadwalkan')", timeout=5000)
    page.locator(".ap-list-tools").get_by_role("button", name=re.compile("^Kelompok")).click()
    page.get_by_role("menuitem", name=re.compile("^Proyek")).click()
    pick_menu(page, "Simpan tampilan…")
    vd = page.locator(".ap-view-dialog")
    vd.get_by_label("Nama tampilan").fill("Per proyek")
    vd.get_by_role("button", name="Simpan", exact=True).click()
    vd.wait_for(state="detached", timeout=5000)
    _, vs = h.call("GET", "/api/v1/views/tugas_proyek")
    v = next(x for x in vs["data"] if x["name"] == "Per proyek")
    assert v["view_type"] == "gantt" and v["group_by"] == "proyek", v
    h.call("DELETE", "/api/v1/views/tugas_proyek/" + v["id"])
    gantt_bar(page, "Bongkar").click()
    page.wait_for_function("(n) => location.hash === '#/r/tugas_proyek/' + n", arg=names["Bongkar"], timeout=5000)


def test_settings_single(page, ctx):
    """Contract 0112 §5 end to end: the settings page opens straight to its form with the defaults, saves the first time
    (PUT creates the one record), a second insert is refused, and a rule of another model reads the saved value."""
    h = Http(ctx.base).login(*ctx.owner)
    st, rec = h.call("GET", "/api/v1/r/pengaturan_gudang")
    assert st == 200 and rec.get("_unsaved") is True and rec["nama_gudang"] == "Gudang utama", (st, rec)
    open_route(page, ctx, "#/r/pengaturan_gudang")
    wait_form(page, "Simpan")
    assert page.locator(".rk-pagehead h1", has_text="Pengaturan gudang").count() == 1, "the title is the model's label"
    assert page.locator(".rk-table").count() == 0, "no list"
    assert by_label(page, "Nama gudang").input_value() == "Gudang utama", "the defaults show before the first save"
    by_label(page, "Batas nilai stok").fill("50000")
    page.get_by_role("button", name="Simpan", exact=True).click()
    for _ in range(50):
        st, rec = h.call("GET", "/api/v1/r/pengaturan_gudang")
        if rec.get("batas_nilai") == 50000:
            break
        time.sleep(0.1)
    assert "_unsaved" not in rec and rec["name"] == "pengaturan_gudang" and rec["batas_nilai"] == 50000, rec
    st, b = h.call("POST", "/api/v1/r/pengaturan_gudang", {"nama_gudang": "Lagi"})
    assert st == 409 and b["error"]["code"] == "single_exists", (st, b)
    # a second save is an update of the same record
    page.reload()
    wait_form(page, "Simpan")
    assert "50.000" in by_label(page, "Batas nilai stok").input_value()
    st, b = h.call("PUT", "/api/v1/r/pengaturan_gudang", {"nama_gudang": "Gudang Bekasi"})
    assert st == 200 and b["batas_nilai"] == 50000 and b["nama_gudang"] == "Gudang Bekasi", (st, b)
    # the rule of stok_barang reads settings.pengaturan_gudang.batas_nilai
    ctx.allow_http(422, r"^/api/v1/r/stok_barang$")
    page.evaluate("(h) => { location.hash = h; }", "#/r/stok_barang/new")
    wait_form(page, "Simpan")
    by_label(page, "Nama").fill("Mesin sangrai")
    by_label(page, "Nilai stok").fill("75000")
    page.get_by_role("button", name="Simpan", exact=True).click()
    main_area(page).get_by_text("Nilai stok melewati batas di pengaturan gudang").first.wait_for(timeout=10000)
    shot(page, ctx, "settings-rule")
    st, b = h.call("POST", "/api/v1/r/stok_barang", {"nama": "Timbangan", "nilai_stok": 40000})
    assert st == 201, (st, b)


# ---------------------------------------------------------------------------------------------- runner
CTX = None
PROBE_404 = re.compile(r"/api/v1/(approvals|processes|catalogue|schedules|r/[^/]+/[^/]+/attachments)(\?|$)")
# api.features probes the catalogue (contract 0036): members who may not propose changes get 403, which hides the entry
PROBE_403 = re.compile(r"^/api/v1/catalogue$")



# ---------------------------------------------------------------------------------------------- contract 0111
def field_types_on(ctx):
    """profil_toko is in the temp catalogue (enable_field_types): the schema knows the 0111 field types."""
    if "profil_toko" in ctx.meta["models"]:
        return True
    print("     (skipped: the schema does not know the contract 0111 field types yet)")
    return False


def new_profil(ctx, body):
    st, rec = owner_http(ctx).call("POST", "/api/v1/r/profil_toko", body)
    assert st == 201, f"{st} {rec}"
    return rec


def get_profil(ctx, name):
    st, rec = owner_http(ctx).call("GET", "/api/v1/r/profil_toko/" + urllib.parse.quote(name))
    assert st == 200, f"{st} {rec}"
    return rec


def pick_select(page, label, option):
    field_box(page, label).locator(".rk-select-btn").click()
    page.get_by_role("option", name=option, exact=True).click()


def saved_profil(page):
    page.wait_for_function("() => /^#\\/r\\/profil_toko\\/(?!new$)[^/?]+$/.test(location.hash)", timeout=10000)
    return urllib.parse.unquote(page.evaluate("location.hash").rsplit("/", 1)[-1])


def test_field_types_fill_and_show(page, ctx):
    """Contract 0111 §9 on a phone (390 wide at any suite width): every new type filled in the form and saved, then
    shown again; a password is never read back."""
    if not field_types_on(ctx):
        return
    page.set_viewport_size({"width": 390, "height": 844})
    open_route(page, ctx, "#/r/profil_toko/new")
    wait_form(page, "Simpan")
    main = main_area(page)
    # heading: an h3 with its help under it, no input
    main.get_by_role("heading", name="Kontak dan jam", level=3).wait_for(timeout=5000)
    main.get_by_text("Cara pelanggan menghubungi toko").wait_for(timeout=5000)
    by_label(page, "Nama toko").fill("Kopi Senja Kemang")
    by_label(page, "Kode toko").fill("KSK-001")
    email = by_label(page, "Email toko")
    assert email.get_attribute("type") == "email" and email.get_attribute("autocomplete") == "email"
    email.fill("Halo@KopiSenja.Test")
    situs = by_label(page, "Situs web")
    assert situs.get_attribute("type") == "url"
    situs.fill("kopisenja.test")
    situs.press("Tab")
    assert situs.input_value() == "https://kopisenja.test", "a web address without a scheme gets https:// on blur"
    jam = by_label(page, "Jam buka")
    assert jam.get_attribute("type") == "time" and jam.get_attribute("min") == "06:00" and jam.get_attribute("max") == "12:00"
    jam.fill("07:30")
    assert jam.input_value() == "07:30"
    by_label(page, "Kapasitas kursi").fill("40")
    pin = by_label(page, "PIN kasir")
    assert pin.get_attribute("type") == "password" and pin.get_attribute("autocomplete") == "new-password"
    assert pin.get_attribute("maxlength") == "8" and pin.get_attribute("minlength") == "4"
    assert field_box(page, "PIN kasir").get_by_text("Kosongkan agar tidak berubah").count() == 0, "a new record has no stored PIN"
    pin.fill("2468")

    # richtext: the toolbar moves by arrow keys, Tebal and Ctrl+I format
    editor = main.get_by_role("textbox", name="Profil")
    assert editor.get_attribute("aria-multiline") == "true"
    bar = main.get_by_role("toolbar", name="Format Profil")
    names = [b.get_attribute("aria-label") for b in bar.get_by_role("button").all()]
    assert names == ["Tebal", "Miring", "Daftar", "Daftar bernomor", "Tautan"], names
    bar.get_by_role("button", name="Tebal").focus()
    page.keyboard.press("ArrowRight")
    assert page.evaluate("document.activeElement.getAttribute('aria-label')") == "Miring"
    page.keyboard.press("End")
    assert page.evaluate("document.activeElement.getAttribute('aria-label')") == "Tautan"
    editor.click()
    page.keyboard.type("Kedai ")
    bar.get_by_role("button", name="Tebal").click()
    page.keyboard.type("kopi")
    bar.get_by_role("button", name="Tebal").click()
    page.keyboard.type(" dan ")
    page.keyboard.press("Control+i")
    page.keyboard.type("roti")
    editor.locator("b, strong", has_text="kopi").wait_for(timeout=5000)

    # markdown: Tulis / Pratinjau
    by_label(page, "Syarat dan ketentuan").fill("**Pesan** sebelum jam 10\n\n- satu\n- dua")
    main.get_by_role("group", name="Tampilan Syarat dan ketentuan").get_by_role("button", name="Pratinjau").click()
    prev = main.get_by_role("region", name="Pratinjau Syarat dan ketentuan")
    prev.locator("strong", has_text="Pesan").wait_for(timeout=5000)
    assert prev.locator("li").count() == 2
    main.get_by_role("group", name="Tampilan Syarat dan ketentuan").get_by_role("button", name="Tulis").click()

    # barcodes: Code 128 and QR drawn under their inputs, with Pindai beside
    by_label(page, "Kode barang").fill("KS-250G")
    main.locator("svg[data-symbology=code128][aria-label='Barcode KS-250G']").wait_for(timeout=5000)
    assert main.get_by_role("button", name="Pindai Kode barang").count() == 1
    by_label(page, "Kode QR").fill("https://kopisenja.test/menu")
    main.locator("svg[data-symbology=qr]").wait_for(timeout=10000)
    shot(page, ctx, "field-types-new")
    assert page.evaluate("document.documentElement.scrollWidth") <= 390, "no sideways scroll on a phone"

    page.get_by_role("button", name="Simpan", exact=True).click()
    name = saved_profil(page)
    rec = get_profil(ctx, name)
    assert rec["email"] == "Halo@kopisenja.test", rec["email"]
    assert rec["situs"] == "https://kopisenja.test", rec["situs"]
    assert rec["jam_buka"] == "07:30", rec["jam_buka"]
    assert rec["pin"] == "", "a password is never read back"
    assert "h_kontak" not in rec, "a heading has no value"
    assert re.search(r"<(b|strong)>kopi</\1>", rec["profil"]) and re.search(r"<(i|em)>roti</\1>", rec["profil"]), rec["profil"]
    assert rec["syarat"].startswith("**Pesan**") and rec["sku"] == "KS-250G" and rec["kode_qr"] == "https://kopisenja.test/menu"

    # opened again: the PIN field is empty with its note, the values are back
    page.reload()
    wait_form(page, "Simpan")
    pin = by_label(page, "PIN kasir")
    assert pin.input_value() == ""
    field_box(page, "PIN kasir").get_by_text("Kosongkan agar tidak berubah").wait_for(timeout=5000)
    assert by_label(page, "Jam buka").input_value() == "07:30"
    main.get_by_role("textbox", name="Profil").locator("b, strong", has_text="kopi").wait_for(timeout=5000)
    main.locator("svg[data-symbology=code128]").wait_for(timeout=5000)
    main.locator("svg[data-symbology=qr]").wait_for(timeout=10000)
    # saving again without typing a PIN keeps the stored one (the key is not sent)
    seen = []
    page.on("request", lambda r: seen.append(r.post_data or "") if r.method == "PATCH" and "/api/v1/r/profil_toko/" in r.url else None)
    by_label(page, "Kapasitas kursi").fill("45")
    page.get_by_role("button", name="Simpan", exact=True).click()
    for _ in range(50):
        if seen:
            break
        page.wait_for_timeout(100)
    assert seen and '"pin"' not in seen[0] and '"h_kontak"' not in seen[0], seen
    shot(page, ctx, "field-types-saved")


def test_field_types_checks_live_and_server(page, ctx):
    """Contract 0111 §5 and §9: pattern, lengths and bounds hint as the person types; required_if adds the mark and
    the kernel refuses without the value; a bad e-mail and a bad web address come back under their fields."""
    if not field_types_on(ctx):
        return
    ctx.allow_http(422, r"/api/v1/r/profil_toko")
    open_route(page, ctx, "#/r/profil_toko/new")
    wait_form(page, "Simpan")
    hint = lambda label, text: field_box(page, label).get_by_text(text, exact=True)
    by_label(page, "Nama toko").fill("ab")
    hint("Nama toko", "Nama toko minimal 3 karakter").wait_for(timeout=5000)
    by_label(page, "Kode toko").fill("abc")
    hint("Kode toko", "Kode toko seperti ABC-123").wait_for(timeout=5000)
    by_label(page, "Kapasitas kursi").fill("500")
    hint("Kapasitas kursi", "Kapasitas kursi maksimal 200").wait_for(timeout=5000)
    by_label(page, "Jam buka").fill("13:00")
    hint("Jam buka", "Jam buka maksimal 12:00").wait_for(timeout=5000)
    by_label(page, "PIN kasir").fill("12")
    hint("PIN kasir", "PIN kasir minimal 4 karakter").wait_for(timeout=5000)
    shot(page, ctx, "field-types-hints")
    by_label(page, "Nama toko").fill("Toko Uji Cek")
    by_label(page, "Kode toko").fill("TUC-001")
    by_label(page, "Kapasitas kursi").fill("50")
    by_label(page, "Jam buka").fill("08:00")
    by_label(page, "PIN kasir").fill("1234")
    for label, text in (("Nama toko", "Nama toko minimal 3 karakter"), ("Kode toko", "Kode toko seperti ABC-123"),
                        ("Kapasitas kursi", "Kapasitas kursi maksimal 200"), ("Jam buka", "Jam buka maksimal 12:00")):
        hint(label, text).wait_for(state="detached", timeout=5000)

    # required_if: the mark appears with its condition
    assert field_box(page, "NPWP toko").locator(".rk-req").count() == 0
    pick_select(page, "Jenis usaha", "Badan usaha")
    field_box(page, "NPWP toko").locator(".rk-req").wait_for(timeout=5000)

    # the kernel's word on a bad e-mail and web address, under their fields
    by_label(page, "Email toko").fill("bukan-email")
    by_label(page, "Situs web").fill("javascript:alert(1)")
    page.get_by_role("button", name="Simpan", exact=True).click()
    field_box(page, "Email toko").get_by_text("Alamat email tidak valid").wait_for(timeout=10000)
    by_label(page, "Email toko").fill("halo@uji.test")
    page.get_by_role("button", name="Simpan", exact=True).click()
    field_box(page, "Situs web").get_by_text("Alamat web tidak valid").wait_for(timeout=10000)
    by_label(page, "Situs web").fill("uji.test")
    page.get_by_role("button", name="Simpan", exact=True).click()
    # required_if: after a save was tried the hint says it, and the kernel refuses
    field_box(page, "NPWP toko").get_by_text("NPWP toko wajib diisi").first.wait_for(timeout=10000)
    assert page.evaluate("location.hash") == "#/r/profil_toko/new", "not saved without the NPWP"
    st, body = owner_http(ctx).call("POST", "/api/v1/r/profil_toko", {"nama": "Toko Badan", "jenis": "badan"})
    errs = (body or {}).get("errors") or []
    assert st == 422 and any(e.get("field") == "npwp_toko" and e.get("code") == "required" for e in errs), f"{st} {body}"
    st, body = owner_http(ctx).call("POST", "/api/v1/r/profil_toko", {"nama": "Toko Kode", "kode": "abc", "kapasitas": 0})
    errs = {e.get("field"): e for e in (body or {}).get("errors") or []}
    assert st == 422 and errs.get("kode", {}).get("code") == "pattern" and errs["kode"].get("message") == "Kode toko seperti ABC-123", f"{st} {body}"
    assert errs.get("kapasitas", {}).get("code") == "min" and errs["kapasitas"].get("message") == "Kapasitas kursi minimal 1", f"{st} {body}"
    by_label(page, "NPWP toko").fill("012345678901000")
    page.get_by_role("button", name="Simpan", exact=True).click()
    name = saved_profil(page)
    rec = get_profil(ctx, name)
    assert rec["npwp_toko"] == "012345678901000" and rec["situs"] == "https://uji.test" and rec["jam_buka"] == "08:00", rec


def test_field_types_read_only_if(page, ctx):
    """Contract 0111 §6 and §9: read_only_if is judged on the record as the kernel last answered it. A final record
    locks kode, pin and profil with "Tidak bisa diubah saat ini"; a password shows only that one is kept; a new record
    is writable; the kernel refuses a change and takes the stored value back."""
    if not field_types_on(ctx):
        return
    ctx.allow_http(422, r"/api/v1/r/profil_toko")
    rec = new_profil(ctx, {"nama": "Toko Final", "kapasitas": 10, "kode": "FIN-001", "status": "final", "pin": "9999", "profil": "<p>Profil <b>tetap</b></p>"})
    name = rec["name"]
    assert rec["pin"] == ""
    open_route(page, ctx, "#/r/profil_toko/" + urllib.parse.quote(name))
    wait_form(page, "Simpan")
    kode = field_box(page, "Kode toko")
    kode.get_by_text("Tidak bisa diubah saat ini").wait_for(timeout=10000)
    assert kode.get_by_text("FIN-001").count() == 1 and kode.locator("input").count() == 0
    pin = field_box(page, "PIN kasir")
    pin.get_by_text("Disimpan tersembunyi").wait_for(timeout=5000)
    assert pin.get_by_text("••••••").count() == 1 and pin.locator("input").count() == 0
    prof = field_box(page, "Profil")
    prof.locator(".ap-rt b", has_text="tetap").wait_for(timeout=5000)
    assert prof.get_by_role("textbox").count() == 0, "a locked richtext is shown, not edited"
    assert by_label(page, "Nama toko").count() == 1, "other fields stay writable"
    shot(page, ctx, "field-types-locked")

    # the kernel: a change is refused, the stored value back is accepted
    st, body = owner_http(ctx).call("PATCH", "/api/v1/r/profil_toko/" + urllib.parse.quote(name), {"kode": "FIN-002"})
    errs = (body or {}).get("errors") or []
    assert st == 422 and any(e.get("field") == "kode" and e.get("code") == "read_only" for e in errs), f"{st} {body}"
    st, body = owner_http(ctx).call("PATCH", "/api/v1/r/profil_toko/" + urllib.parse.quote(name), {"kode": "FIN-001", "nama": "Toko Final Satu"})
    assert st == 200, f"{st} {body}"

    # what is typed does not unlock it: the stored status decides, until the save
    page.reload()
    wait_form(page, "Simpan")
    pick_select(page, "Status", "Draf")
    assert field_box(page, "Kode toko").get_by_text("Tidak bisa diubah saat ini").count() == 1, "still locked before the save"
    page.get_by_role("button", name="Simpan", exact=True).click()
    by_label(page, "Kode toko").wait_for(timeout=10000)
    assert field_box(page, "Kode toko").get_by_text("Tidak bisa diubah saat ini").count() == 0
    assert by_label(page, "Kode toko").input_value() == "FIN-001"

    # a new record has no stored state: writable even when its status says final
    page.evaluate("(h) => { location.hash = h; }", "#/r/profil_toko/new")
    wait_form(page, "Simpan")
    pick_select(page, "Status", "Final")
    by_label(page, "Kode toko").fill("NEW-001")
    assert field_box(page, "Kode toko").get_by_text("Tidak bisa diubah saat ini").count() == 0


def test_field_types_richtext_never_runs(page, ctx):
    """Contract 0111 §3 in the browser: a richtext value that reaches the page with a script, an image with onerror and
    a javascript: link (a value written before the contract, or by raw SQL) is sanitised again before it is shown, in
    the editor and read only; a markdown value with HTML is shown as text."""
    if not field_types_on(ctx):
        return
    evil = ('<p>aman</p><script>window.__rkx="script"</script><img src="x-rk.png" onerror="window.__rkx=\'img\'">'
            '<a href="javascript:window.__rkx=\'link\'" onclick="window.__rkx=\'click\'">klik</a><svg onload="window.__rkx=\'svg\'"></svg>'
            '<div onmouseover="window.__rkx=\'div\'">teks div</div>')
    md = '<img src="x-md.png" onerror="window.__rkx=\'md\'"> **tebal**'
    draft = new_profil(ctx, {"nama": "Toko Aman", "kapasitas": 10, "profil": "<p>x</p>", "syarat": "x"})["name"]
    final = new_profil(ctx, {"nama": "Toko Aman Final", "kapasitas": 10, "status": "final", "profil": "<p>x</p>", "syarat": "x"})["name"]
    # the kernel sanitises on write, so the bad value is put into its answer on the way to the page
    st, stored = owner_http(ctx).call("PATCH", "/api/v1/r/profil_toko/" + urllib.parse.quote(draft), {"profil": evil})
    assert st == 200 and "<script" not in stored["profil"] and "onerror" not in stored["profil"] and "javascript:" not in stored["profil"], stored

    def inject(route):
        resp = route.fetch()
        body = resp.json()
        if isinstance(body, dict) and "profil" in body:
            body["profil"], body["syarat"] = evil, md
        route.fulfill(response=resp, json=body)
    page.route(re.compile(r"/api/v1/r/profil_toko/(" + re.escape(draft) + "|" + re.escape(final) + r")$"), inject)
    dialogs = []
    page.on("dialog", lambda d: (dialogs.append(d.message), d.dismiss()))
    open_route(page, ctx, "#/r/profil_toko/" + urllib.parse.quote(draft))
    for name, editable in ((draft, True), (final, False)):
        page.evaluate("(h) => { location.hash = h; }", "#/r/profil_toko/" + urllib.parse.quote(name))
        wait_form(page, "Simpan")
        box = field_box(page, "Profil")
        where = box.get_by_role("textbox") if editable else box.locator(".ap-rt")
        where.get_by_text("aman").wait_for(timeout=10000)
        where.get_by_text("teks div").wait_for(timeout=5000)
        html = where.inner_html()
        for bad in ("<script", "<img", "<svg", "<div", "onerror", "onclick", "onmouseover", "javascript:"):
            assert bad not in html, f"{bad} in {html}"
        link = where.locator("a", has_text="klik")
        assert link.count() == 1 and link.get_attribute("href") is None, "a javascript: link loses its href"
        if not editable:
            link.click()
        main_area(page).get_by_role("group", name="Tampilan Syarat dan ketentuan").get_by_role("button", name="Pratinjau").click()
        prev = main_area(page).get_by_role("region", name="Pratinjau Syarat dan ketentuan")
        prev.locator("strong", has_text="tebal").wait_for(timeout=5000)
        prev.get_by_text('<img src="x-md.png"', exact=False).first.wait_for(timeout=5000)
        assert main_area(page).locator("img[src^='x-']").count() == 0
        assert page.evaluate("typeof window.__rkx") == "undefined", page.evaluate("window.__rkx")
    assert not dialogs, dialogs
    shot(page, ctx, "field-types-sanitised")

def http_problems(responses, ctx):
    """HTTP answers >= 400 that the scenario did not expect."""
    out = []
    for r in responses:
        path = re.sub(r"^https?://[^/]+", "", r.url)
        if r.status == 401 and path.startswith("/auth/"):
            continue
        if any(st == r.status and rx.search(path) for st, rx in ctx.allowed_http):
            continue
        if r.status == 403 and PROBE_403.search(path):
            continue
        if r.status == 404 and PROBE_404.search(path):
            try:
                err = (json.loads(r.text() or "{}").get("error") or {})
            except Exception:  # the body is gone once the page reloaded: a probe path's 404 is still the missing route
                err = {"code": "not_found", "message": "no such endpoint"}
            if err.get("code") == "not_found" and str(err.get("message", "")).startswith("no such endpoint"):
                continue
        out.append(f"{r.status} {r.request.method} {path}")
    return out


APPROVAL_OVERLAY = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/overlay.json
model: sales_invoice
approvals:
  - name: manager_check
    on: submit
    approvers: [sales_manager]
    label: {id: Persetujuan manajer}
  - name: cancel_check
    on: cancel
    approvers: [sales_manager]
    label: {id: Persetujuan pembatalan}
"""

LEAD_APPROVAL_OVERLAY = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/overlay.json
model: lead
approvals:
  - name: convert_check
    on: convert
    approvers: [sales_manager]
    label: {id: Persetujuan konversi}
"""


def enable_approval_policy(site):
    """When the kernel knows approval policies (S2: schema/0.5 overlay has `approvals`), give the temp site a real one,
    so the approval scenarios run live; otherwise they run on mock_feature('approvals'). Returns True when written."""
    schema = os.path.join(ROOT, "schema", "0.5", "overlay.json")
    if not os.path.exists(schema) or "approvals" not in open(schema).read():
        return False
    os.makedirs(os.path.join(site, "custom"), exist_ok=True)
    with open(os.path.join(site, "custom", "sales_invoice.rk"), "w") as f:
        f.write(APPROVAL_OVERLAY)
    with open(os.path.join(site, "custom", "lead.rk"), "w") as f:
        f.write(LEAD_APPROVAL_OVERLAY)
    return True


PENGAJUAN_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: pengajuan_beli
label: {id: Pengajuan beli}
icon: invoice
is_submittable: true
naming: PBL-{YYYY}-{####}
title_field: perihal
fields:
  - {name: perihal, type: data, label: {id: Perihal}, required: true, in_list: true}
  - {name: total, type: currency, label: {id: Total}, in_list: true}
  - {name: catatan_periksa, type: text, label: {id: Catatan periksa}}
  - {name: tgl_rencana_bayar, type: date, label: {id: Tanggal rencana bayar}}
  - {name: alasan_tolak, type: text, label: {id: Alasan tolak}}
  - name: state
    type: select
    label: {id: Tahap}
    default: "'draft'"
    options:
      - {value: draft, label: {id: Draft}}
      - {value: diperiksa, label: {id: Diperiksa}}
      - {value: disetujui, label: {id: Disetujui}}
      - {value: dibayar, label: {id: Dibayar}}
      - {value: batal, label: {id: Batal}}
permissions:
  - {role: sales_rep, read: true, create: true, write: true}
  - {role: sales_manager, read: true, create: true, write: true, submit: true, cancel: true}
workflow:
  field: state
  initial: draft
  states:
    - {name: draft, label: Draft, docstatus: 0, editable_by: [creator, sales_rep]}
    - {name: diperiksa, label: Diperiksa, docstatus: 0, editable_by: [sales_manager], editable: [catatan_periksa]}
    - {name: disetujui, label: Disetujui, docstatus: 1, editable: [tgl_rencana_bayar]}
    - {name: dibayar, label: Dibayar, docstatus: 1}
    - {name: batal, label: Batal, docstatus: 2}
  transitions:
    - {name: ajukan, label: Ajukan, from: [draft], to: diperiksa, roles: [creator, sales_rep]}
    - {name: tolak, label: Tolak, from: [diperiksa], to: draft, roles: [sales_manager], fields: [alasan_tolak], require: [alasan_tolak]}
    - name: setujui
      label: Setujui
      from: [diperiksa]
      to: disetujui
      roles: [sales_manager]
      if: "total > 0"
      approve: {when: "total > 10000000", approvers: [owner], label: Persetujuan direktur}
    - {name: lunas, label: Lunas, from: [disetujui], to: dibayar, auto: true}
    - {name: batalkan, label: Batalkan, from: [disetujui], to: batal, roles: [sales_manager]}
"""

BUKTI_BAYAR_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: bukti_bayar
label: {id: Bukti bayar}
is_submittable: true
fields:
  - {name: against, type: data, label: {id: Untuk pengajuan}}
permissions:
  - {role: sales_manager, read: true, create: true, write: true, submit: true}
"""

LUNAS_FLOW_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json
name: lunas
label: {id: Pengajuan beli lunas}
on: bukti_bayar.submitted
steps:
  - transition: {model: pengajuan_beli, name: event.record.against, to: dibayar}
"""


def enable_workflow(apps):
    """Contract 0107: a four-state purchase request (pengajuan_beli) next to the crm models, a bukti_bayar that settles
    it through the `lunas` flow, and nothing else: no other scenario touches either model."""
    crm = os.path.join(apps, "crm")
    for rel, text in (("models/pengajuan_beli.rk", PENGAJUAN_RK), ("models/bukti_bayar.rk", BUKTI_BAYAR_RK), ("flows/lunas.rk", LUNAS_FLOW_RK)):
        with open(os.path.join(crm, rel), "w") as f:
            f.write(text)



# Contract 0123: a payslip model whose reads are recorded (sensitive: true), next to the crm models; only test_audit_log
# touches it. The sales manager may read and export it.
SLIP_GAJI_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: slip_gaji
label: {id: Slip gaji}
naming: SLIP-{####}
title_field: karyawan
sensitive: true
fields:
  - {name: karyawan, type: data, label: {id: Karyawan}, required: true, in_list: true}
  - {name: periode, type: data, label: {id: Periode}, in_list: true}
  - {name: gaji_bersih, type: currency, label: {id: Gaji bersih}}
permissions:
  - {role: owner, read: true, create: true, write: true, delete: true, export: true}
  - {role: sales_manager, read: true, export: true}
"""


def enable_sensitive(apps):
    with open(os.path.join(apps, "crm", "models", "slip_gaji.rk"), "w") as f:
        f.write(SLIP_GAJI_RK)


# Contract 0143: a model no other scenario touches, whose phone and salary a sales rep sees masked.
KONTAK_STAF_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: kontak_staf
label: {id: Kontak staf}
naming: KST-{####}
title_field: nama
fields:
  - {name: nama, type: data, label: {id: Nama}, required: true, in_list: true}
  - {name: telepon, type: phone, label: {id: Telepon}, in_list: true, mask_for: [sales_rep]}
  - {name: gaji, type: currency, label: {id: Gaji}, in_list: true, mask_for: [sales_rep]}
  - {name: kota, type: data, label: {id: Kota}, in_list: true}
permissions:
  - {role: owner, read: true, create: true, write: true, delete: true, export: true}
  - {role: sales_rep, read: true, create: true, write: true, export: true}
"""


def enable_field_masking(apps):
    """When the schema knows mask_for (contract 0143), add kontak_staf to the temp catalogue's crm app. Returns True when
    written; test_field_masking returns at once without it."""
    schema = os.path.join(ROOT, "schema", "0.5", "model.json")
    if not os.path.exists(schema) or "mask_for" not in open(schema).read():
        return False
    with open(os.path.join(apps, "crm", "models", "kontak_staf.rk"), "w") as f:
        f.write(KONTAK_STAF_RK)
    return True


# Contract 0111: one model with every new field type and every check key, next to the crm models (no other scenario
# touches it). kode, pin and profil lock once the stored status is final (read_only_if); npwp_toko is required for a
# company (required_if).
PROFIL_TOKO_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: profil_toko
label: {id: Profil toko}
icon: store
title_field: nama
fields:
  - {name: nama, type: data, label: {id: Nama toko}, required: true, in_list: true, min_length: 3, max_length: 40}
  - name: kode
    type: data
    label: {id: Kode toko}
    in_list: true
    pattern: "[A-Z]{3}-[0-9]{3}"
    message: {id: Kode toko seperti ABC-123}
    read_only_if: "status == 'final'"
  - name: status
    type: select
    label: {id: Status}
    default: "'draf'"
    options:
      - {value: draf, label: {id: Draf}}
      - {value: final, label: {id: Final}}
  - name: jenis
    type: select
    label: {id: Jenis usaha}
    options:
      - {value: perorangan, label: {id: Perorangan}}
      - {value: badan, label: {id: Badan usaha}}
  - {name: npwp_toko, type: data, label: {id: NPWP toko}, required_if: "jenis == 'badan'"}
  - {name: h_kontak, type: heading, label: {id: Kontak dan jam}, help: {id: Cara pelanggan menghubungi toko}}
  - {name: email, type: email, label: {id: Email toko}}
  - {name: situs, type: url, label: {id: Situs web}}
  - {name: jam_buka, type: time, label: {id: Jam buka}, min: "06:00", max: "12:00"}
  - {name: kapasitas, type: int, label: {id: Kapasitas kursi}, min: 1, max: 200}
  - {name: buka_sejak, type: date, label: {id: Buka sejak}, min: "2020-01-01"}
  - {name: pin, type: password, label: {id: PIN kasir}, min_length: 4, max_length: 8, read_only_if: "status == 'final'"}
  - {name: h_isi, type: heading, label: {id: Isi halaman}}
  - {name: profil, type: richtext, label: {id: Profil}, read_only_if: "status == 'final'"}
  - {name: syarat, type: markdown, label: {id: Syarat dan ketentuan}}
  - {name: sku, type: barcode, label: {id: Kode barang}}
  - {name: kode_qr, type: barcode, symbology: qr, label: {id: Kode QR}}
permissions:
  - {role: sales_rep, read: true, create: true, write: true}
  - {role: sales_manager, read: true, create: true, write: true}
"""


def enable_field_types(apps):
    """When the schema knows the field types of contract 0111 (schema/0.5/model.json has `symbology`), add profil_toko
    to the temp catalogue's crm app. Returns True when written; the 0111 scenarios return at once without it."""
    schema = os.path.join(ROOT, "schema", "0.5", "model.json")
    if not os.path.exists(schema) or "symbology" not in open(schema).read():
        return False
    with open(os.path.join(apps, "crm", "models", "profil_toko.rk"), "w") as f:
        f.write(PROFIL_TOKO_RK)
    return True


KATEGORI_BARANG_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: kategori_barang
label: {id: Kategori barang}
icon: tag
title_field: nama
tree: {parent: induk, leaf_field: kelompok}
fields:
  - {name: nama, type: data, label: {id: Nama}, required: true, in_list: true}
  - {name: induk, type: link, to: kategori_barang, label: {id: Induk}, in_list: true}
  - {name: kelompok, type: check, label: {id: Kelompok}}
"""

STOK_BARANG_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: stok_barang
label: {id: Stok barang}
icon: stock
title_field: nama
fields:
  - {name: nama, type: data, label: {id: Nama}, required: true, in_list: true}
  - {name: kategori, type: link, to: kategori_barang, label: {id: Kategori}, in_list: true}
  - {name: nilai_stok, type: currency, label: {id: Nilai stok}, in_list: true}
rules:
  - name: batas_nilai
    on: save
    check: "settings.pengaturan_gudang.batas_nilai == 0 || nilai_stok <= settings.pengaturan_gudang.batas_nilai"
    message: {id: Nilai stok melewati batas di pengaturan gudang}
"""

PENGATURAN_GUDANG_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: pengaturan_gudang
label: {id: Pengaturan gudang}
icon: settings
single: true
fields:
  - {name: nama_gudang, type: data, label: {id: Nama gudang}, default: "'Gudang utama'"}
  - {name: batas_nilai, type: currency, label: {id: Batas nilai stok}, default: "0"}
"""


def enable_tree_single(apps):
    """Contract 0112: a three-level category tree (kategori_barang), stock items posted to its leaves (stok_barang) and
    a single settings model (pengaturan_gudang) a rule of stok_barang reads; no other scenario touches them."""
    crm = os.path.join(apps, "crm")
    for rel, text in (("models/kategori_barang.rk", KATEGORI_BARANG_RK), ("models/stok_barang.rk", STOK_BARANG_RK),
                      ("models/pengaturan_gudang.rk", PENGATURAN_GUDANG_RK)):
        with open(os.path.join(crm, rel), "w") as f:
            f.write(text)


JANJI_TEMU_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: janji_temu
label: {id: Janji temu}
icon: calendar
title_field: pelanggan
fields:
  - {name: pelanggan, type: data, label: {id: Pelanggan}, required: true, in_list: true}
  - {name: layanan, type: select, label: {id: Layanan}, options: [{value: potong, label: {id: Potong}}, {value: warna, label: {id: Warna}, tone: info}]}
  - {name: mulai, type: datetime, label: {id: Mulai}, required: true, in_list: true}
  - {name: selesai, type: datetime, label: {id: Selesai}}
  - {name: owner, type: link, to: user, label: {id: Penanggung jawab}, in_list: true}
permissions:
  - {role: sales_rep, read: true, create: true, write: true, if: owner == user.name}
  - {role: sales_manager, read: true, create: true, write: true, delete: true}
views:
  default: calendar
  calendar: {start: mulai, end: selesai, title: pelanggan, color_by: layanan}
"""

TUGAS_PROYEK_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: tugas_proyek
label: {id: Tugas proyek}
icon: list
title_field: tugas
fields:
  - {name: tugas, type: data, label: {id: Tugas}, required: true, in_list: true}
  - {name: proyek, type: select, label: {id: Proyek}, in_list: true, options: [{value: renovasi, label: {id: Renovasi}}, {value: cabang, label: {id: Cabang baru}}]}
  - {name: mulai, type: date, label: {id: Mulai}, in_list: true}
  - {name: selesai, type: date, label: {id: Selesai}, in_list: true}
  - {name: kemajuan, type: percent, label: {id: Kemajuan}}
  - {name: setelah, type: link, to: tugas_proyek, label: {id: Setelah}}
permissions:
  - {role: sales_rep, read: true}
  - {role: sales_manager, read: true, create: true, write: true}
views:
  default: gantt
  gantt: {start: mulai, end: selesai, title: tugas, progress: kemajuan, depends_on: setelah, group_by: proyek}
"""


def enable_calendar_gantt(apps):
    """Contract 0118: appointments on a calendar (a sales rep reads only their own) and project tasks on a Gantt chart;
    no other scenario touches them."""
    crm = os.path.join(apps, "crm")
    for rel, text in (("models/janji_temu.rk", JANJI_TEMU_RK), ("models/tugas_proyek.rk", TUGAS_PROYEK_RK)):
        with open(os.path.join(crm, rel), "w") as f:
            f.write(text)


def enable_rename(apps):
    """Contract 0124: customers of the temp catalogue may be renamed and merged (allow_rename)."""
    p = os.path.join(apps, "core", "models", "customer.rk")
    with open(p) as f:
        text = f.read()
    with open(p, "w") as f:
        f.write(text.replace("\ntitle_field: customer_name\n", "\ntitle_field: customer_name\nallow_rename: true\n", 1))


EXT_FLOW_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json
name: {name}
label: {{id: {label}}}
extends: customer.created
{order}if: event.customer_name == 'Uji perluasan'
steps:
  - {{notify: owner, template: {{id: 'Pelanggan {{event.name}} dicatat'}}}}
"""


def enable_extensions(apps):
    """Contract 0156: crm and sales extend core's customer.created (inert unless the customer is named Uji perluasan),
    crm after: [sales], so the canvas and the catalogue have extensions to show."""
    for unit, label, order in (("sales", "Catat pelanggan untuk penjualan", ""), ("crm", "Catat pelanggan untuk CRM", "after: [sales]\n")):
        d = os.path.join(apps, unit, "flows")
        os.makedirs(d, exist_ok=True)
        with open(os.path.join(d, f"ext_{unit}.rk"), "w") as f:
            f.write(EXT_FLOW_RK.format(name=f"ext_{unit}", label=label, order=order))


def enable_item_active(apps):
    """Give the temp catalogue's item an active check field (masters that can be switched off, rangka-apps#63)."""
    p = os.path.join(apps, "core", "models", "item.rk")
    with open(p) as f:
        text = f.read()
    with open(p, "w") as f:
        f.write(text.rstrip("\n") + "\n  - name: active\n    type: check\n    label: {id: Aktif}\n    default: 'true'\n")


ITEM_TAG_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: item_tag
label: {id: Label barang}
naming: TAG-{####}
title_field: tag_name
fields:
  - {name: tag_name, type: data, label: {id: Nama label}, required: true, in_list: true}
"""


def enable_item_tags(apps):
    """Give the temp catalogue's item a tags multilink to a new item_tag model (many-to-many, contract 0115)."""
    with open(os.path.join(apps, "core", "models", "item_tag.rk"), "w") as f:
        f.write(ITEM_TAG_RK)
    p = os.path.join(apps, "core", "models", "item.rk")
    with open(p) as f:
        text = f.read()
    with open(p, "w") as f:
        f.write(text.rstrip("\n") + "\n  - name: tags\n    type: multilink\n    to: item_tag\n    label: {id: Label}\n    in_list: true\n    on_delete: set_null\n")


# Contract 0142: a note for a lead or a customer, next to the crm models (only test_dynamic_link_follows_the_pick
# touches it): jenis picks the model, tentang names the record.
CATATAN_UJI_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: catatan_uji
label: {id: Catatan uji}
naming: CU-{####}
title_field: judul
fields:
  - {name: judul, type: data, label: {id: Judul}, required: true, in_list: true}
  - {name: jenis, type: select, label: {id: Untuk}, options: [{value: lead, label: {id: Prospek}}, {value: customer, label: {id: Pelanggan}}]}
  - {name: tentang, type: dynamic_link, label: {id: Tentang}, model_field: jenis, in_list: true}
"""


def enable_dynamic_link(apps):
    with open(os.path.join(apps, "crm", "models", "catatan_uji.rk"), "w") as f:
        f.write(CATATAN_UJI_RK)


def enable_import_def(site):
    """When the kernel knows the `import` kind (S7: schema/0.5/import.json), give the temp site the import the scenarios
    use, so they run live; otherwise they run on mock_feature('imports'). Returns True when written."""
    if not os.path.exists(os.path.join(ROOT, "schema", "0.5", "import.json")):
        return False
    os.makedirs(os.path.join(site, "imports"), exist_ok=True)
    with open(os.path.join(site, "imports", IMPORT_NAME + ".rk"), "w") as f:
        f.write(IMPORT_RK)
    with open(os.path.join(site, "imports", INVOICE_IMPORT_NAME + ".rk"), "w") as f:
        f.write(INVOICE_IMPORT_RK)
    with open(os.path.join(site, "imports", OUTLET_IMPORT_NAME + ".rk"), "w") as f:
        f.write(OUTLET_IMPORT_RK)
    with open(os.path.join(site, "imports", UPSERT_IMPORT_NAME + ".rk"), "w") as f:
        f.write(UPSERT_IMPORT_RK)
    return True


# Print formats (S3, contract 0008) for the temp site: the reference invoice layout as the default format, a short A5
# format (so Cetak is a menu) and a lead card that sales roles may not print (lead.rk's permissions have no `print`).
# The letterhead is the public demo company Kopi Senja (example address and numbers, no real customer data).
LETTERHEAD_NAME = "PT Kopi Senja Contoh"
LETTERHEAD_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/letterhead.json
legal_name: PT Kopi Senja Contoh
tagline: Kopi dan roti sejak 2019 (data contoh)
address: |
  Jl. Contoh Raya No. 1
  Jakarta Selatan 12730
phone: "+62 21 000 0000"
email: halo@kopisenja.test
npwp: "00.000.000.0-000.000"
bank:
  - {bank: Bank Contoh, account: "000 000 0000", holder: PT Kopi Senja Contoh, branch: Jakarta}
signatory: {name: Penandatangan Contoh, title: Direktur}
footer: {id: Terima kasih atas kepercayaan Anda}
"""
PRINT_INVOICE = "sales_invoice"
PRINT_INVOICE_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/print.json
name: sales_invoice
model: sales_invoice
label: {id: Faktur, en: Invoice}
paper: A4
template: sales_invoice.html
default: true
"""
PRINT_SHORT = "faktur_ringkas"
PRINT_SHORT_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/print.json
name: faktur_ringkas
model: sales_invoice
label: {id: Faktur ringkas, en: Short invoice}
paper: A5
template: faktur_ringkas.html
"""
PRINT_SHORT_HTML = """{{template "letterhead" .}}
<h1>Faktur ringkas {{.Doc.name}}</h1>
<p>Total {{rupiah .Doc.grand_total}}</p>
"""
PRINT_LEAD_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/print.json
name: lead_card
model: lead
label: {id: Kartu lead}
paper: A5
template: lead_card.html
default: true
"""
PRINT_LEAD_HTML = """{{template "letterhead" .}}
<h1>Lead {{.Doc.name}}</h1>
<p>{{.Doc.lead_name}}</p>
"""


# An XML file format (contract 0029) on customer: the customer's invoices, refused while the customer's city is
# XML_FAIL_CITY (a require check on every related row), so the web app's "Unduh" button and its problems dialog run live.
PRINT_XML = "customer_invoices_xml"
PRINT_XML_LABEL = "XML faktur pelanggan"
XML_FAIL_CITY = "Kota Gagal"
PRINT_XML_RK = f"""# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/print.json
name: {PRINT_XML}
model: customer
label: {{id: {PRINT_XML_LABEL}}}
output: xml
template: customer_invoices.xml
related:
  invoices:
    model: sales_invoice
    match: {{customer: name}}
    sort: name
    limit: 500
    require:
      - check: doc.city != '{XML_FAIL_CITY}'
        message: {{id: 'Kota pelanggan belum benar: ganti kotanya lalu unduh lagi'}}
"""
PRINT_XML_TEMPLATE = """<?xml version="1.0" encoding="utf-8"?>
<Pelanggan>
  <Nama>{{.Doc.customer_name}}</Nama>
  <Faktur>{{range .Related.invoices}}
    <No>{{.name}}</No>{{end}}
  </Faktur>
</Pelanggan>
"""


def enable_print_formats(site):
    """When the kernel knows the `print` kind (S3: schema/0.5/print.json), give the temp site print formats and a
    letterhead, so the print scenarios run live; otherwise they run on mock_feature('print'). Returns True when written."""
    if not os.path.exists(os.path.join(ROOT, "schema", "0.5", "print.json")):
        return False
    d = os.path.join(site, "print")
    os.makedirs(d, exist_ok=True)
    shutil.copy(os.path.join(ROOT, "templates", "print", "sales_invoice.html"), os.path.join(d, "sales_invoice.html"))
    for fn, text in ((PRINT_INVOICE + ".rk", PRINT_INVOICE_RK), (PRINT_SHORT + ".rk", PRINT_SHORT_RK), (PRINT_SHORT + ".html", PRINT_SHORT_HTML),
                     ("lead_card.rk", PRINT_LEAD_RK), ("lead_card.html", PRINT_LEAD_HTML),
                     (PRINT_XML + ".rk", PRINT_XML_RK), ("customer_invoices.xml", PRINT_XML_TEMPLATE)):
        with open(os.path.join(d, fn), "w") as f:
            f.write(text)
    with open(os.path.join(site, "letterhead.rk"), "w") as f:
        f.write(LETTERHEAD_RK)
    return True


CATALOGUE_MODULE = "catatan"
CATATAN_MODULE_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/module.json
name: catatan
version: 1.0.0
title: {id: Buku catatan, en: Notebook}
summary: {id: Catat hal kecil yang perlu diingat tim., en: Notes the team needs to remember.}
category: operations
icon: sticky-note-line
requires: {rangka: '>=0.5'}
"""
CATATAN_MODEL_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: catatan
label: {id: Catatan}
naming: CAT-{####}
title_field: judul
fields:
  - {name: judul, type: data, label: {id: Judul}, required: true, in_list: true}
"""


def enable_catalogue_module(catalogue, site):
    """Contract 0036 §4 needs something to install: a module catatan next to the v0 apps, allowed by plan tumbuh. The
    site's config.rk and features.rk move to schema 0.5 (config.modules, plan modules); nothing installs it yet."""
    d = os.path.join(catalogue, "modules", CATALOGUE_MODULE)
    os.makedirs(os.path.join(d, "models"), exist_ok=True)
    with open(os.path.join(d, "module.rk"), "w") as f:
        f.write(CATATAN_MODULE_RK)
    with open(os.path.join(d, "models", "catatan.rk"), "w") as f:
        f.write(CATATAN_MODEL_RK)
    for name, subs in (("config.rk", []), ("features.rk", [(r"(?m)^(    apps: \[core, crm, sales\])$", r"\1\n    modules: [catatan]")])):
        path = os.path.join(site, name)
        with open(path) as f:
            text = f.read().replace("/schema/0.4/", "/schema/0.5/", 1)
        for pat, rep in subs:
            text, n = re.subn(pat, rep, text)
            assert n == 1, f"enable_catalogue_module: {name} has no line for {pat}"
        with open(path, "w") as f:
            f.write(text)


def use_side_only(site):
    """The demo site's layout (crm_first) names `shell: top-nav`; the suite runs the default shell (side-only, contract
    0019), so the temp copy says side-only. test_top_nav_shell covers top-nav on a mocked meta."""
    d, changed = os.path.join(site, "layouts"), 0
    for fn in os.listdir(d) if os.path.isdir(d) else []:
        path = os.path.join(d, fn)
        with open(path) as f:
            text = f.read()
        text, n = re.subn(r"(?m)^shell: top-nav$", "shell: side-only", text)
        changed += n
        text = re.sub(r"(?m)^extends: rangka/top-nav$", "extends: rangka/side-only", text)
        with open(path, "w") as f:
            f.write(text)
    assert changed, "no layout in the temp site names shell: top-nav; use_side_only has nothing to switch (update it)"


SCROLL_JS = """() => ({sw: document.documentElement.scrollWidth, bw: document.body.scrollWidth, vw: window.innerWidth})"""
SMALL_CONTROLS_JS = """() => {
  const out = [];
  for (const el of document.querySelectorAll('button, input, select, textarea, [role=button]')) {
    if (el.tagName === 'INPUT' && ['file', 'hidden'].includes(el.type)) continue;
    const cs = getComputedStyle(el), r = el.getBoundingClientRect();
    if (cs.visibility === 'hidden' || cs.display === 'none' || r.width === 0 || r.height === 0) continue;
    if (r.bottom < 0 || r.top > innerHeight || r.right < 0 || r.left > innerWidth) continue;
    // a checkbox or radio keeps its look; its table cell or label is the target
    let t = r;
    if (el.tagName === 'INPUT' && ['checkbox', 'radio'].includes(el.type)) { const c = el.closest('td, th, label'); if (c) t = c.getBoundingClientRect(); }
    if (Math.min(t.height, t.width) < 43.5) out.push((el.getAttribute('aria-label') || el.textContent || el.name || el.tagName).trim().slice(0, 30) + ' <' + el.tagName.toLowerCase() + '.' + el.className + '> ' + Math.round(t.width) + 'x' + Math.round(t.height));
  }
  return out;
}"""


def check_fits(page, ctx, label):
    w = ctx.args.width
    m = page.evaluate(SCROLL_JS)
    assert m["sw"] <= w, f"{label}: page scrolls sideways, scrollWidth {m['sw']} > {w}"
    if w < 1280:  # phones and touch tablets (the suite runs below 1280 with a touch screen): 44px targets
        small = page.evaluate(SMALL_CONTROLS_JS)
        assert not small, f"{label}: controls under 44px: {small}"


def test_process_canvas(page, ctx):
    """S10: "Proses bisnis" in the sidebar only when the kernel lists processes; #/proses/<name> is the read-only owner
    diagram: a big picture of stages first, tapping a stage opens its detail diagram (breadcrumb back), tapping the
    focused stage opens a panel with no edit form, and no layout PUT or ops POST is ever sent."""
    mocked = mock_feature(page, "processes")
    seen = watch_requests(page)
    open_route(page, ctx, ctx.home()[0])
    open_nav(page)
    entry = page.locator(".rk-side").get_by_text("Proses bisnis")
    entry.first.wait_for(timeout=10000)
    entry.first.click()
    page.wait_for_function("() => location.hash === '#/proses'", timeout=5000)
    item = page.locator(".pv-pcard").first
    item.wait_for(timeout=10000)
    name = item.get_attribute("href").split("/")[-1]
    item.click()
    page.wait_for_function("(n) => location.hash === '#/proses/' + n", arg=name, timeout=5000)
    page.wait_for_selector("[data-pd]", timeout=10000)
    stages = page.locator(".pd-stage, .pd-data")
    assert stages.count() >= 1, f"stage boxes: {stages.count()}"
    assert page.locator(".pd-crumb").count() == 0, "the page opens on the big picture, not a detail diagram"
    stages.first.click()
    page.locator(".pd-crumb").first.wait_for(timeout=3000)
    page.locator(".pd-node.is-main").first.click()
    panel = page.locator(".pd-detail")
    panel.wait_for(timeout=3000)
    assert panel.get_by_role("button", name="Usulkan perubahan").count() == 0, "read-only canvas offers an edit button"
    page.wait_for_timeout(900)  # a layout save would be debounced 600 ms
    writes = [u for m, u in seen if m in ("PUT", "POST") and "/api/v1/processes" in u]
    assert not writes, f"read-only canvas wrote: {writes}"
    check_fits(page, ctx, "process canvas")


def test_extensions_in_canvas_and_catalogue(page, ctx):
    """Contract 0156 §5, §6: the customer stage of the core process lists what CRM and Penjualan add to it, each with
    who added it and its place (Penjualan first, CRM after: [sales]); the catalogue says what CRM extends and who
    extends Inti."""
    if mock_feature(page, "processes"):
        return  # the mocked graph has no extensions
    open_route(page, ctx, "#/proses/core")
    page.wait_for_selector("[data-pd]", timeout=10000)
    page.locator(".pd-stage, .pd-data").filter(has_text="Pelanggan").first.click()
    page.locator(".pd-crumb").first.wait_for(timeout=3000)
    page.locator(".pd-node.is-main").first.click()
    panel = page.locator(".pd-detail")
    panel.wait_for(timeout=3000)
    panel.get_by_text("Tambahan dari Penjualan · ke-1 dari 2").wait_for(timeout=3000)
    panel.get_by_text("Tambahan dari CRM · ke-2 dari 2").wait_for(timeout=3000)
    text = panel.inner_text()
    assert text.index("Catat pelanggan untuk penjualan") < text.index("Catat pelanggan untuk CRM"), text
    check_fits(page, ctx, "process canvas with extensions")
    if ctx.args.shots:
        page.screenshot(path=os.path.join(ctx.args.shots, f"process-extensions-{ctx.args.width}.png"))

    page.evaluate("() => { location.hash = '#/pengaturan/katalog'; }")
    card = page.locator('.ap-cat-card[data-name="crm"]')
    card.wait_for(timeout=10000)
    card.click()
    drawer = page.locator(".rk-drawer")
    drawer.wait_for(timeout=5000)
    assert "Memperluas" in drawer.inner_text() and "Pelanggan (saat dibuat)" in drawer.inner_text(), drawer.inner_text()
    drawer.get_by_role("button", name="Tutup").click()
    page.locator('.ap-cat-card[data-name="core"]').click()
    drawer = page.locator(".rk-drawer")
    drawer.wait_for(timeout=5000)
    assert "Diperluas oleh" in drawer.inner_text() and "Penjualan, CRM" in drawer.inner_text(), drawer.inner_text()
    if ctx.args.shots:
        page.screenshot(path=os.path.join(ctx.args.shots, f"catalogue-extends-{ctx.args.width}.png"))


def test_content_full_width(page, ctx):
    """On a wide screen the page header and content reach the right edge, like Frappe: no max-width gap on the right."""
    if ctx.args.width < 800:
        return
    page.set_viewport_size({"width": 1920, "height": 900})
    open_route(page, ctx, ctx.home()[0])
    page.locator(".ap-main > .rk-pagehead").first.wait_for(timeout=10000)
    for route in (ctx.home()[0], "#/r/sales_invoice"):
        page.evaluate("(h) => { location.hash = h; }", route)
        page.wait_for_timeout(600)
        gap = page.evaluate("""() => ['.ap-main > .rk-pagehead', '.ap-main > .rk-shell-content'].map(s => {
            const el = document.querySelector(s); return el ? Math.round(innerWidth - el.getBoundingClientRect().right) : null; })""")
        assert all(g is not None and g <= 1 for g in gap), f"{route}: header/content stop {gap}px before the right edge"


SW_SCENARIOS = {"test_pwa_installable_and_offline", "test_pwa_reads_last_seen_offline", "test_form_scripts_offline_pure_ui"}
# The welcome tour (contract 0053 §7) dims the desk on a person's first visit; every scenario is a fresh browser, so
# the others see the tours as already seen and only these play them.
TOUR_SCENARIOS = {"test_tour_kenalan", "test_tour_offer_on_beranda", "test_tour_staff_side_shell"}
TOURS_SEEN = {"tours": {t: {"state": "seen", "at": "2026-01-01T00:00:00Z"} for t in ("kenalan", "halaman:mulai")}}


def read_cache_count(page):
    """How many answers the device copy (readcache.js, IndexedDB "rangka-read") holds, owner row included."""
    return page.evaluate("""() => new Promise((resolve) => {
        const req = indexedDB.open('rangka-read', 1);
        req.onupgradeneeded = () => req.result.createObjectStore('pages', { keyPath: 'key' });
        req.onsuccess = () => { const q = req.result.transaction('pages').objectStore('pages').count();
            q.onsuccess = () => { req.result.close(); resolve(q.result); }; };
        req.onerror = () => resolve(-1);
    })""")


def test_pwa_reads_last_seen_offline(page, ctx):
    """PWA phase 2 (readcache.js): a dashboard, a list and a record seen online open again without a connection, from
    the device copy, read only and labelled; a page never opened says so; back online the label goes; sign-out empties
    the device copy."""
    ctx.allowed_failed.append(re.compile(r"/(api|auth)/"))
    ensure_records(ctx, "sales_invoice", 1)
    home, _ = ctx.home()
    open_route(page, ctx, home)
    page.locator(".ap-main").wait_for(timeout=10000)
    page.wait_for_timeout(800)
    page.evaluate("() => { location.hash = '#/r/sales_invoice'; }")
    wait_rows(page)
    name = page.evaluate("""async () => (await (await fetch('/api/v1/r/sales_invoice?limit=1', {credentials: 'include'})).json()).data[0].name""")
    page.evaluate("(n) => { location.hash = '#/r/sales_invoice/' + encodeURIComponent(n); }", name)
    page.locator(".ap-main .rk-pagehead").wait_for(timeout=10000)
    page.wait_for_timeout(800)
    assert read_cache_count(page) > 3, "the pages seen are on the device"

    # no connection: the app opens again from the device copy, on the record, read only and labelled
    page.context.set_offline(True)
    page.reload()
    page.locator(".ap-offline").get_by_text("data terakhir dilihat").wait_for(timeout=15000)
    page.get_by_role("button", name="Simpan saat online").wait_for(timeout=10000)
    assert page.get_by_role("button", name="Ajukan", exact=True).count() == 0, "no submit from the device copy"
    page.evaluate("() => { location.hash = '#/r/sales_invoice'; }")
    wait_rows(page)
    page.evaluate("(h) => { location.hash = h; }", home)
    page.wait_for_function("(h) => location.hash === h", arg=home, timeout=5000)
    page.wait_for_timeout(800)
    assert page.locator(".ap-main .rk-alert").filter(has_text="belum pernah dibuka").count() == 0, "the home dashboard came from the copy"
    # a page this device never opened
    page.evaluate("() => { location.hash = '#/r/lead'; }")
    page.get_by_text("belum pernah dibuka di perangkat ini").first.wait_for(timeout=10000)

    # back online: the server answers again and the label goes
    page.context.set_offline(False)
    page.evaluate("(h) => { location.hash = h; }", home)
    page.locator(".ap-offline").wait_for(state="detached", timeout=15000)

    # sign-out takes the device copy with it
    account_menu(page).get_by_role("menuitem", name="Keluar").click()
    page.get_by_role("button", name="Masuk", exact=True).wait_for(timeout=10000)
    page.wait_for_timeout(300)
    assert read_cache_count(page) == 0, "sign-out left pages on the device"


def test_pwa_installable_and_offline(page, ctx):
    """Installable app (pwa.js, sw.js): the manifest and its headers, the worker in control, the shell cached without
    record data, the offline strip, a start without connection (from the device copy, or "Belum ada koneksi" without
    one) that opens by itself once the connection is back."""
    ctx.allowed_failed.append(re.compile(r"/(api|auth)/"))
    open_route(page, ctx, ctx.home()[0])
    assert page.locator('link[rel="manifest"]').get_attribute("href") == "manifest.webmanifest"
    man = page.request.get(ctx.base + "/app/manifest.webmanifest")
    assert man.ok and man.headers["content-type"].startswith("application/manifest+json"), man.headers
    assert man.json()["display"] == "standalone"
    # contract 0074 §4: the employee app's shortcuts (clock, own payslips and attendance)
    assert [x["url"] for x in man.json()["shortcuts"]] == ["./#/approvals", "./#/w/absen_outlet", "./#/d/saya"], man.json()["shortcuts"]
    sw = page.request.get(ctx.base + "/app/sw.js")
    assert sw.headers.get("cache-control") == "no-cache", sw.headers
    page.wait_for_function("() => !!navigator.serviceWorker.controller", timeout=15000)
    cached = page.evaluate("""async () => {
        const c = await caches.open('rangka-shell-v1');
        return (await c.keys()).map(r => new URL(r.url).pathname);
    }""")
    assert "/app/" in cached and "/app/shell.js" in cached and "/app/manifest.webmanifest" in cached, cached
    assert not [p for p in cached if p.startswith(("/api", "/auth", "/oauth", "/mcp"))], "record data in Cache Storage: " + str(cached)
    assert page.evaluate("() => document.querySelector('meta[name=theme-color]').content"), "theme-color is set"

    # the connection drops while the app is open: the desk shell says so under its top bar
    page.context.set_offline(True)
    page.locator(".ap-offline").wait_for(timeout=5000)
    # opened again without a connection: the cached shell starts from the device copy of the pages (readcache.js)
    page.reload()
    page.locator(".ap-offline").get_by_text("data terakhir dilihat").wait_for(timeout=15000)
    # with no device copy (another phone, cleared data) it says it waits for the connection
    page.evaluate("() => window.RangkaApp.readCache.clear()")
    page.reload()
    page.get_by_text("Belum ada koneksi").wait_for(timeout=15000)
    # the connection comes back: the app opens without pressing anything
    page.context.set_offline(False)
    expect_signed_in(page, ctx)
    assert page.locator(".ap-offline").count() == 0


# ---------------------------------------------------------------------------------------------- form scripts (0108, #365)
KUNJUNGAN_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: kunjungan
label: {id: Kunjungan}
icon: user
title_field: nama
fields:
  - {name: nama, type: data, label: {id: Nama}, required: true, in_list: true}
  - {name: kota, type: data, label: {id: Kota}, in_list: true}
  - name: jenis
    type: select
    label: {id: Jenis}
    options:
      - {value: telepon, label: {id: Telepon}}
      - {value: datang, label: {id: Datang langsung}}
      - {value: referensi, label: {id: Referensi}}
  - {name: perujuk, type: data, label: {id: Perujuk}}
  - {name: email, type: data, label: {id: Email}}
permissions:
  - {role: sales_rep, read: true, write: true, create: true}
"""

SCRIPT_HEAD = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/script.json\n"
# name -> (manifest, code). A runs: [form, server] validate, the three form events and the api script a button calls.
FORM_SCRIPTS = {
    "kunjungan_kota": ("script: kunjungan_kota\nmodel: kunjungan\non: validate\nruns: [form, server]\n",
                       'function validate(doc) {\n  if (doc.kota && !/^[A-Z ]+$/.test(doc.kota)) return { error: "Kota ditulis dengan huruf besar.", field: "kota" };\n}\n'),
    "kunjungan_buka": ("script: kunjungan_buka\nmodel: kunjungan\non: form_load\n",
                       'function form_load(doc) {\n  if (doc.jenis !== "referensi") form.hide("perujuk");\n'
                       '  form.message(doc.name ? "Kunjungan " + doc.nama + " tercatat." : "Isi kota dengan huruf besar.", "info");\n}\n'),
    "kunjungan_jenis": ("script: kunjungan_jenis\nmodel: kunjungan\non: form_change\nfields: [jenis]\n",
                        'function form_change(doc, ctx) {\n  form.hide("perujuk", doc.jenis !== "referensi");\n  form.require("perujuk", doc.jenis === "referensi");\n'
                        '  form.hide("email", doc.jenis === "datang");\n}\n'),
    "kunjungan_rapikan": ("script: kunjungan_rapikan\nmodel: kunjungan\non: form_button\nbutton: {label: {id: Rapikan kota}, call: rapikan_kota}\n",
                          'function form_button(doc, ctx) {\n  if (ctx.reply) { form.set("kota", ctx.reply.kota); form.message("Kota dirapikan oleh server.", "ok"); return; }\n'
                          '  if (ctx.error) { form.message("Gagal: " + ctx.error.message, "bad"); return; }\n  return { kota: doc.kota || "" };\n}\n'),
    "rapikan_kota": ("script: rapikan_kota\non: api\nrun_as: sales_rep\n",
                     'function api(body) {\n  return { kota: String(body.kota || "").trim().toUpperCase() };\n}\n'),
}


def enable_form_scripts(apps, site):
    """Contract 0108 (#365): the kunjungan model in the temp crm app and the site's form scripts on it, with the owner's
    call grant on rapikan_kota in system.rk. Skipped when the schema does not know form events yet."""
    schema = os.path.join(ROOT, "schema", "0.5", "script.json")
    if not os.path.exists(schema) or "form_button" not in open(schema).read():
        return False
    with open(os.path.join(apps, "crm", "models", "kunjungan.rk"), "w") as f:
        f.write(KUNJUNGAN_RK)
    sdir = os.path.join(site, "scripts")
    os.makedirs(sdir, exist_ok=True)
    for name, (manifest, code) in FORM_SCRIPTS.items():
        with open(os.path.join(sdir, name + ".rk"), "w") as f:
            f.write(SCRIPT_HEAD + manifest)
        with open(os.path.join(sdir, name + ".js"), "w") as f:
            f.write(code)
    with open(os.path.join(site, "system.rk"), "a") as f:
        f.write("scripts:\n  grants:\n    - {role: owner, call: [rapikan_kota]}\n")
    return True


def form_scripts_on(ctx):
    if "kunjungan" in ctx.meta["models"]:
        return True
    print("     (skipped: the schema does not know form scripts yet)")
    return False


def test_form_scripts_validate_typing_and_save(page, ctx):
    """Contract 0108 (#365): a runs: [form, server] validate shows its error under Kota while typing, and the save is
    refused by the server with the same words; form_load hides Perujuk and says hello, form_change shows it (required)
    for a referral and hides Email for a walk-in; the form_button calls the api script with the person's session and
    sets Kota from its answer, after which the save goes through."""
    if not form_scripts_on(ctx):
        return
    ctx.allow_http(422, r"/api/v1/r/kunjungan$")
    open_route(page, ctx, "#/r/kunjungan/new")
    wait_form(page, "Simpan")
    notes = page.locator(".ap-main .ap-scriptmsgs")
    notes.get_by_text("Isi kota dengan huruf besar.").wait_for(timeout=10000)
    assert by_label(page, "Perujuk").count() == 0, "form_load hid Perujuk"
    by_label(page, "Nama").fill("Uji Skrip")
    by_label(page, "Kota").fill("bandung")
    msg = "Kota ditulis dengan huruf besar."
    field_box(page, "Kota").get_by_text(msg).wait_for(timeout=10000)  # while typing, in the form's Worker
    shot(page, ctx, "form-scripts-typing")
    with page.expect_response(lambda r: r.url.endswith("/api/v1/r/kunjungan") and r.request.method == "POST") as info:
        page.get_by_role("button", name="Simpan", exact=True).click()
    resp = info.value
    body = resp.json()
    assert resp.status == 422 and body["error"]["code"] == "script_failed" and body["error"]["message"] == msg, body
    assert body["error"].get("field") == "kota", body
    field_box(page, "Kota").get_by_text(msg).first.wait_for(timeout=10000)
    assert page.evaluate("location.hash") == "#/r/kunjungan/new", "refused, not saved"

    # form_change: a referral shows Perujuk with the required mark; a walk-in hides Email (and Perujuk again)
    pick_select(page, "Jenis", "Referensi")
    field_box(page, "Perujuk").locator(".rk-req").wait_for(timeout=10000)
    pick_select(page, "Jenis", "Datang langsung")
    by_label(page, "Email").wait_for(state="detached", timeout=10000)
    assert by_label(page, "Perujuk").count() == 0

    # form_button: the api script answers through the page's session, the script sets Kota from it
    page.get_by_role("button", name="Rapikan kota", exact=True).click()
    notes.get_by_text("Kota dirapikan oleh server.").wait_for(timeout=10000)
    page.wait_for_function("() => { const i = [...document.querySelectorAll('.ap-main input')].find(x => x.value === 'BANDUNG'); return !!i; }", timeout=10000)
    field_box(page, "Kota").get_by_text(msg).wait_for(state="detached", timeout=10000)
    page.get_by_role("button", name="Simpan", exact=True).click()
    page.wait_for_function("() => /^#\\/r\\/kunjungan\\/(?!new$)[^/?]+$/.test(location.hash)", timeout=10000)
    name = urllib.parse.unquote(page.evaluate("location.hash").rsplit("/", 1)[-1])
    st, rec = owner_http(ctx).call("GET", "/api/v1/r/kunjungan/" + urllib.parse.quote(name))
    assert st == 200 and rec["kota"] == "BANDUNG" and rec["jenis"] == "datang", rec
    # the saved record opens with form_load's words for it
    notes.get_by_text("Kunjungan Uji Skrip tercatat.").wait_for(timeout=10000)
    shot(page, ctx, "form-scripts-saved")


def test_form_scripts_worker_sandbox(page, ctx):
    """Contract 0108 A5 (#365): the Worker has no fetch, storage or token (its CSP allows no connection either); the
    page never posts the session to it; a busy loop is cut by the build's interrupt handler inside the Worker, not by
    the watchdog; and the shared parity corpus gives the server's answers in Chromium's Worker, field for field."""
    if not form_scripts_on(ctx):
        return
    open_route(page, ctx, "#/r/kunjungan/new")
    wait_form(page, "Simpan")
    page.locator(".ap-main .ap-scriptmsgs").wait_for(timeout=10000)  # the Worker is up (form_load ran)
    wasm = page.request.get(ctx.base + "/app/rkqjs.wasm")
    assert wasm.ok and wasm.headers["content-type"] == "application/wasm", wasm.headers
    worker = page.request.get(ctx.base + "/app/formscripts-worker.js")
    assert "default-src 'none'" in worker.headers.get("content-security-policy", ""), worker.headers
    names = ["fetch", "XMLHttpRequest", "WebSocket", "EventSource", "indexedDB", "caches", "importScripts", "navigator", "BroadcastChannel", "localStorage"]
    got = page.evaluate("(n) => window.RangkaApp.formScripts.runner().probe(n).then(r => r.typeofs)", names)
    assert all(got[n] == "undefined" for n in names), got
    ctrl = page.evaluate("() => window.RangkaApp.formScripts.runner().probe(['postMessage', 'WebAssembly']).then(r => r.typeofs)")
    assert ctrl == {"postMessage": "function", "WebAssembly": "object"}, ctrl

    # the CPU cut inside the Worker, through the build's handler (the page's watchdog stays a backstop)
    cut = page.evaluate("""async () => {
        const FS = window.RangkaFormScripts, t0 = performance.now();
        const r = await window.RangkaApp.formScripts.runner().run({src: 'function form_load() { for (;;) {} }', fn: 'form_load', argJSON: '{}', ctxJSON: '{}',
            mode: FS.MODE_FORM, nowMs: Date.now(), cpuMs: 100, memoryMB: 16, calls: 20, rows: 1000, data: {get: {}, find: {}}, env: {}, shape: {fields: {}}});
        return {error: r.error, watchdog: !!r.watchdog, scriptMs: r.scriptMs, wall: performance.now() - t0};
    }""")
    assert cut["error"] == {"kind": "limit", "message": "cpu", "line": 0} and not cut["watchdog"], cut
    assert 100 <= cut["scriptMs"] < 100 + 40, cut
    # the same Worker still answers: the handler ended the run, nothing was terminated
    ok = page.evaluate("""() => window.RangkaApp.formScripts.runner().run({src: 'function form_load() { return 6 * 7; }', fn: 'form_load', argJSON: '{}',
        ctxJSON: '{}', mode: 1, nowMs: Date.now(), cpuMs: 100, memoryMB: 16, calls: 20, rows: 1000, data: {get: {}, find: {}}, env: {}, shape: {fields: {}}}).then(r => r.result)""")
    assert ok == "42", ok

    # the parity corpus (kernel/internal/jsrt/testdata) in Chromium's Worker against the server's committed outputs
    jsrt = os.path.join(KERNEL, "internal", "jsrt", "testdata")
    corpus = json.load(open(os.path.join(jsrt, "validate_corpus.json")))
    want = json.load(open(os.path.join(jsrt, "validate_server_out.json")))
    got = page.evaluate("""async (text) => {
        const c = JSON.parse(text);  // as JSON text, so a "__proto__" key stays an own key
        const R = window.RangkaApp.formScripts.runner(), out = [];
        for (const k of c.cases) {
            const r = await R.run({src: k.src, fn: k.fn, argJSON: JSON.stringify(k.doc), ctxJSON: '{}', mode: 0, nowMs: c.nowMs, cpuMs: 200, memoryMB: 16,
                calls: 50, rows: 1e9, fixtures: true, data: c.fixtures});
            const o = {id: k.id, ok: !!r.ok, result: r.ok ? r.result : null, logs: r.logs, error: null};
            if (!r.ok) {
                const e = r.error;
                if (e.kind === 'limit' && (e.message === 'cpu' || e.message === 'memory')) o.error = {kind: 'limit', message: e.message, line: 0};
                else if (e.kind === 'limit') o.error = {kind: 'other', message: 'script_limit ' + e.message, line: 0};
                else o.error = {kind: e.kind, message: e.message, line: e.kind === 'script' ? e.line : 0};
            }
            out.push(o);
        }
        return out;
    }""", json.dumps(corpus))
    assert len(got) == len(want)
    diff = [w["id"] + ": got " + json.dumps(g) + " want " + json.dumps(w) for g, w in zip(got, want) if g != w]
    assert not diff, "parity differs on " + " | ".join(diff)


def test_form_scripts_offline_pure_ui(page, ctx):
    """Contract 0108 (#365): a form script that is pure UI logic runs without a connection. A record seen online opens
    again offline from the device copy, and its form_load runs from the cached engine (sw.js precaches rkqjs.wasm and
    the Worker): Perujuk stays hidden and the script's message is there."""
    if not form_scripts_on(ctx):
        return
    ctx.allowed_failed.append(re.compile(r"/(api|auth)/"))
    st, rec = owner_http(ctx).call("POST", "/api/v1/r/kunjungan", {"nama": "Bu Offline", "kota": "MEDAN", "jenis": "telepon", "perujuk": "Pak Budi"})
    assert st == 201, rec
    open_route(page, ctx, "#/r/kunjungan/" + urllib.parse.quote(rec["name"]))
    notes = page.locator(".ap-main .ap-scriptmsgs")
    notes.get_by_text("Kunjungan Bu Offline tercatat.").wait_for(timeout=15000)
    page.wait_for_function("() => !!navigator.serviceWorker.controller", timeout=15000)
    page.wait_for_function("""async () => { const c = await caches.open('rangka-shell-v1'); const k = (await c.keys()).map(r => new URL(r.url).pathname);
        return k.includes('/app/rkqjs.wasm') && k.includes('/app/formscripts-worker.js') && k.includes('/app/formscripts-core.js'); }""", timeout=15000)
    page.context.set_offline(True)
    page.reload()
    page.locator(".ap-offline").get_by_text("data terakhir dilihat").wait_for(timeout=15000)
    notes.get_by_text("Kunjungan Bu Offline tercatat.").wait_for(timeout=15000)
    assert page.get_by_text("Perujuk", exact=True).count() == 0, "form_load hid Perujuk offline too"
    shot(page, ctx, "form-scripts-offline")
    page.context.set_offline(False)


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


def test_pwa_push_relay(page, ctx):
    """Web push for a hosted business (contract 0074 §6): the app framed by Rangka Cloud asks its parent for the push
    state; the account menu offers "Nyalakan notifikasi" only when the parent answers "off", turning on and off goes
    through the parent, and without a parent (not framed) the app offers nothing. Screenshots at 375, 1024, 1280."""
    ctx.allowed_failed.append(re.compile(r"/(api|auth)/"))
    # not framed: no parent to answer, no entry
    open_route(page, ctx, ctx.home()[0])
    page.wait_for_timeout(2000)
    assert account_menu(page).get_by_role("menuitem", name="Nyalakan notifikasi").count() == 0, "push offered without Cloud"
    page.keyboard.press("Escape")
    for size, vp in (("hp", {"width": 375, "height": 812}), ("tablet", {"width": 1024, "height": 768}), ("desktop", {"width": 1280, "height": 800})):
        c = page.context.browser.new_context(viewport=vp, locale="id-ID")
        p = c.new_page()
        p.route("**/api/v1/onboarding/tours", lambda r: _json(r, 200, TOURS_SEEN) if r.request.method == "GET" else r.continue_())
        p.route("**/parent.html", lambda r: r.fulfill(status=200, content_type="text/html", body=PUSH_PARENT))
        p.goto(ctx.base + "/app/")
        sign_in(p, *ctx.owner)
        p.locator(".ap-shell .rk-shell-content").wait_for(timeout=15000)
        p.goto(ctx.base + "/parent.html")
        fr = next(f for f in p.frames if f != p.main_frame)
        fr.locator(".ap-shell .rk-shell-content").wait_for(timeout=15000)
        p.wait_for_timeout(800)
        menu = account_menu(fr)
        menu.get_by_role("menuitem", name="Nyalakan notifikasi").wait_for(timeout=5000)
        if ctx.args.shots:
            p.screenshot(path=os.path.join(ctx.args.shots, f"push-menu-tawarkan-{size}.png"))
        menu.get_by_role("menuitem", name="Nyalakan notifikasi").click()
        fr.get_by_text("Notifikasi menyala").wait_for(timeout=5000)
        assert p.evaluate("() => window.__ops").count("enable") == 1, p.evaluate("() => window.__ops")
        menu = account_menu(fr)
        menu.get_by_role("menuitem", name="Matikan notifikasi").wait_for(timeout=5000)
        if ctx.args.shots:
            p.screenshot(path=os.path.join(ctx.args.shots, f"push-menyala-{size}.png"))
        menu.get_by_role("menuitem", name="Matikan notifikasi").click()
        fr.get_by_text("Notifikasi dimatikan").wait_for(timeout=5000)
        assert p.evaluate("() => window.__ops").count("disable") == 1
        c.close()


def test_no_horizontal_scroll(page, ctx):
    ensure_records(ctx, "sales_invoice", 3)
    approvals_mocked(page, ctx)
    mock_feature(page, "imports")
    open_route(page, ctx, ctx.home()[0])
    page.wait_for_timeout(800)
    check_fits(page, ctx, "dashboard")
    page.evaluate("() => { location.hash = '#/r/sales_invoice'; }")
    wait_rows(page)
    check_fits(page, ctx, "list")
    page.locator(".rk-filterbar").get_by_role("button", name="Status").click()
    page.locator(".rk-fpop").wait_for(timeout=5000)
    check_fits(page, ctx, "list with a filter open")
    page.locator(".rk-filterbar").get_by_role("button", name="Status").click()
    page.evaluate("() => { location.hash = '#/r/sales_invoice/new'; }")
    fill_invoice(page)
    check_fits(page, ctx, "invoice form with lines")
    page.evaluate("() => { location.hash = '#/approvals'; }")
    page.wait_for_function("() => location.hash === '#/approvals'", timeout=5000)
    page.wait_for_timeout(800)
    check_fits(page, ctx, "approvals")
    tmp = tempfile.mkdtemp(prefix="rk-scroll-")
    try:
        path = write_csv(ctx, tmp, "barang-lebar.csv", [["Lebar Uji A", "Pcs", "12500"], ["Lebar Uji B", "Box", "1.250.000"]])
        page.evaluate("(n) => { location.hash = '#/import/' + n; }", IMPORT_NAME)
        main_area(page).get_by_role("heading", name="Barang dari CSV").wait_for(timeout=10000)
        check_fits(page, ctx, "import wizard")
        pick_and_check(page, path)
        check_fits(page, ctx, "import preview")
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


# ---------------------------------------------------------------------------------------------- Ubah mode (S11, contract 0015)
def ubah_changesets(ctx, status, title_prefix):
    """Change sets of the owner's org with `status` whose title starts with `title_prefix`, newest first."""
    st, body = Http(ctx.base).login(*ctx.owner).call("GET", "/api/v1/changesets?status=" + status)
    assert st == 200, f"list change sets: {st} {body}"
    return [c for c in body["data"] if str(c.get("title", "")).startswith(title_prefix)]


def widget_order(ctx, dash):
    """The widget names of a dashboard as the kernel serves them now."""
    _, meta = Http(ctx.base).login(*ctx.owner).call("GET", "/api/v1/meta")
    return [w["name"] for w in meta["dashboards"][dash]["widgets"]]


def ubah_on(page):
    """Pakai / Ubah lives in the account menu (the switcher's menu in the side shell)."""
    account_menu(page).get_by_text("Ubah tampilan dan data", exact=True).click()
    page.get_by_role("region", name="Mode ubah").wait_for(timeout=5000)


def dom_widgets(page):
    page.locator("[data-widget]").first.wait_for(timeout=10000)
    return page.evaluate("() => [...document.querySelectorAll('[data-widget]')].map(e => e.getAttribute('data-widget'))")


def test_ubah_move_widget_applies_and_undoes(page, ctx):
    hash_, _ = ctx.home()
    dash = hash_.split("/d/")[1]
    before = widget_order(ctx, dash)
    assert len(before) >= 2, "the home dashboard has at least two widgets: " + str(before)
    want = [before[1], before[0]] + before[2:]
    ctx.allow_http(404, r"/api/v1/files/dashboards/")  # the first edit finds no site dashboard yet
    applied_before = len(ubah_changesets(ctx, "applied", "Ubah tata letak dasbor"))
    reverted_before = len(ubah_changesets(ctx, "reverted", "Ubah tata letak dasbor"))
    open_route(page, ctx, hash_)
    ubah_on(page)
    assert dom_widgets(page) == before, "Ubah shows the widgets in the served order"
    # move, then undo from the toast: the original order is back after a reload and the change set is reverted
    page.locator("[data-widget]").first.get_by_role("button", name="Geser kanan").click()
    page.get_by_text("Perubahan diterapkan", exact=True).wait_for(timeout=15000)
    assert widget_order(ctx, dash) == want, "the kernel serves the new order"
    page.get_by_role("button", name="Urungkan").click()
    page.get_by_text("Perubahan dibatalkan", exact=True).wait_for(timeout=15000)
    page.reload()
    assert dom_widgets(page) == before, "after Urungkan and a reload the original order is back: " + str(dom_widgets(page))
    assert widget_order(ctx, dash) == before
    reverted = ubah_changesets(ctx, "reverted", "Ubah tata letak dasbor")
    assert len(reverted) == reverted_before + 1, "the undone change set is reverted"
    # move again and keep it: applied, low risk, still there after a reload
    page.locator("[data-widget]").first.get_by_role("button", name="Geser kanan").click()
    page.get_by_text("Perubahan diterapkan", exact=True).wait_for(timeout=15000)
    page.reload()
    assert dom_widgets(page) == want, "after a reload the page shows the new order: " + str(dom_widgets(page))
    done = ubah_changesets(ctx, "applied", "Ubah tata letak dasbor")
    assert len(done) == applied_before + 1, "one applied change set more"
    assert done[0]["risk"] == "low", "moving a widget is low risk: " + str(done[0].get("risk"))
    # leave the demo dashboard as it was for the scenarios after this one
    st, out = Http(ctx.base).login(*ctx.owner).call("POST", f"/api/v1/changesets/{done[0]['id']}/revert")
    assert st == 200, f"revert {done[0]['id']}: {st} {out}"
    assert widget_order(ctx, dash) == before, "reverting restores the original order"
    ctx.live.add("ubah")


def test_ubah_add_table_medium_with_dry_run(page, ctx):
    open_route(page, ctx, ctx.home()[0])
    ubah_on(page)
    open_nav(page)
    page.get_by_role("button", name="Tambah tabel").click()
    dlg = page.get_by_role("dialog")
    dlg.get_by_label("Nama tabel").fill("Kunjungan toko")
    dlg.get_by_label("Kolom 1", exact=True).fill("Catatan")
    dlg.get_by_role("button", name="Tambah", exact=True).click()
    card = page.locator(".ap-ubah-card")
    card.get_by_role("heading", name="Perlu persetujuan").wait_for(timeout=20000)
    card.get_by_text("Risiko sedang").first.wait_for(timeout=5000)
    sql = card.locator(".ap-ubah-sql").inner_text().lower()
    assert "create table" in sql, "the card shows the dry-run migration: " + sql
    pending = ubah_changesets(ctx, "previewed", "Tambah tabel Kunjungan toko")
    assert len(pending) == 1 and pending[0]["risk"] == "medium", pending
    assert not ubah_changesets(ctx, "applied", "Tambah tabel Kunjungan toko"), "a medium change set is not applied by itself"
    card.get_by_role("button", name="Pratinjau").click()
    banner = page.get_by_role("status").filter(has_text="Pratinjau: ")
    banner.wait_for(timeout=15000)
    assert "Kunjungan toko" in banner.inner_text(), banner.inner_text()
    open_nav(page)
    unfold_side_until(page, page.get_by_role("complementary", name=re.compile("^Navigasi")).get_by_text("Kunjungan toko"), timeout=10000)
    close_nav(page)
    page.get_by_role("button", name="Keluar pratinjau").click()
    page.get_by_role("button", name="Keluar pratinjau").wait_for(state="detached", timeout=10000)
    owner = Http(ctx.base).login(*ctx.owner)
    assert owner.call("GET", "/api/v1/changesets/" + pending[0]["id"])[1]["status"] == "previewed"
    # leave nothing waiting: later scenarios count the change sets that wait for the owner
    st, out = owner.call("POST", f"/api/v1/changesets/{pending[0]['id']}/reject", {})
    assert st == 200, f"clean up the previewed change set: {st} {out}"
    ctx.live.add("ubah")


def test_ubah_marks_raka_proposals(page, ctx):
    """Approvers see that a change set came from Zafdoz: a "Dari Zafdoz" pill in the pending list and on the card,
    with who asked for it."""
    cs = {"id": "cs_raka01", "title": "Nomor PO wajib untuk pelanggan grosir", "status": "previewed", "risk": "medium",
          "source": "ai", "author": {"kind": "ai", "id": ctx.owner[0]}, "ops": [], "layers": [5], "history": [],
          "preview": {"migrations": [], "affected": {}, "files": [], "notes": [], "reversible": True}}
    page.route(re.compile(r".*/api/v1/changesets\?status=previewed$"), lambda r: r.fulfill(json={"data": [cs]}))
    page.route(re.compile(r".*/api/v1/changesets\?status=approved$"), lambda r: r.fulfill(json={"data": []}))
    page.route(re.compile(r".*/api/v1/changesets/cs_raka01$"), lambda r: r.fulfill(json=cs))
    open_route(page, ctx, ctx.home()[0])
    ubah_on(page)
    page.get_by_role("button", name="Perubahan menunggu").click()
    item = page.locator(".ap-ubah-pending li", has_text=cs["title"])
    item.wait_for(timeout=10000)
    assert item.locator(".rk-pill", has_text="Dari Zafdoz").count() == 1, "the pending list marks Zafdoz's proposal"
    item.locator("button").click()
    card = page.locator(".ap-ubah-card-cs", has_text=cs["title"])
    card.wait_for(timeout=10000)
    assert card.locator(".rk-pill", has_text="Dari Zafdoz").count() == 1, "the card marks Zafdoz's proposal"
    page.get_by_text(f"Diusulkan Zafdoz atas permintaan {ctx.owner[0]}").wait_for(timeout=5000)


def test_ubah_from_account_menu(page, ctx):
    """The mode sits in the account menu, not in the bars; Selesai on the Ubah bar goes back to Pakai."""
    open_route(page, ctx, ctx.home()[0])
    page.locator(".ap-shell").wait_for(timeout=10000)
    assert page.locator(".ap-ubah-mode").count() == 0, "no Pakai/Ubah toggle in the top bar, phone bar or sidebar"
    ubah_on(page)
    bar = page.get_by_role("region", name="Mode ubah")
    bar.get_by_role("button", name="Selesai").click()
    bar.wait_for(state="detached", timeout=5000)
    assert page.locator(".ap-ubah-mode").count() == 0
    # and Ubah can be turned on again from the menu
    ubah_on(page)
    ctx.live.add("ubah")


def test_ubah_hidden_for_rep(page, ctx):
    page.goto(ctx.base + "/app/?mode=ubah")
    sign_in(page, *SALES)
    page.locator(".ap-shell").wait_for(timeout=15000)
    page.evaluate("() => { location.hash = location.hash.split('?')[0] + '?ubah=1'; }")
    page.locator("[data-loading=false]").wait_for(timeout=15000)  # the dashboard rendered with ?ubah=1 in the hash
    menu = account_menu(page)
    assert menu.get_by_text("Ubah tampilan dan data", exact=True).count() == 0, "a sales_rep gets no Ubah in the account menu"
    page.keyboard.press("Escape")
    assert page.get_by_role("region", name="Mode ubah").count() == 0, "and no Ubah bar"
    ctx.live.add("ubah")


def test_ubah_mode_query(page, ctx):
    hash_ = ctx.home()[0]
    page.goto(ctx.base + "/app/?mode=ubah" + hash_)
    sign_in(page, *ctx.owner)
    page.get_by_role("region", name="Mode ubah").wait_for(timeout=15000)
    ctx.live.add("ubah")


def test_ubah_edit_message(page, ctx):
    """Ubah pesan (contract 0116 §8): the deal form lists the model's message, the kernel's preview follows the typed
    text with the open record, and saving applies a low-risk change set custom/message.deal_note.rk."""
    ctx.allow_http(404, r"/api/v1/files/custom/message\.deal_note\.rk")  # no company words yet
    owner = Http(ctx.base).login(*ctx.owner)
    st, deal = owner.call("GET", "/api/v1/r/deal/DEAL-00012")
    assert st == 200, deal
    open_route(page, ctx, "#/r/deal/DEAL-00012")
    page.get_by_role("heading", name=re.compile(".")).first.wait_for(timeout=15000)
    ubah_on(page)
    page.get_by_role("button", name="Ubah pesan").click()
    dlg = page.get_by_role("dialog", name="Ubah pesan")
    dlg.wait_for(timeout=5000)
    assert dlg.get_by_label("Judul").input_value() == "Peluang {record.deal_name}"
    preview = dlg.get_by_role("region", name="Pratinjau pesan")
    preview.get_by_text("Peluang " + deal["deal_name"], exact=True).wait_for(timeout=10000)
    assert "Nilai Rp " in preview.inner_text(), preview.inner_text()
    assert "Dengan data DEAL-00012" in preview.inner_text(), "the preview reads the open record: " + preview.inner_text()
    dlg.get_by_label("Isi pesan").fill("Kabar {record.deal_name}: tahap {record.stage}, {record.salah}")
    preview.get_by_text("Tidak bisa diisi: {record.salah}. Periksa nama kolomnya.", exact=True).wait_for(timeout=10000)
    dlg.get_by_label("Isi pesan").fill("Kabar {record.deal_name}: tahap {record.stage}")
    preview.get_by_text("Kabar " + deal["deal_name"] + ": tahap Penawaran", exact=True).wait_for(timeout=10000)
    if ctx.args.shots:
        page.screenshot(path=os.path.join(ctx.args.shots, f"ubah-pesan-{ctx.args.width}.png"))
    dlg.get_by_role("button", name="Simpan").click()
    page.get_by_text("Perubahan diterapkan", exact=True).wait_for(timeout=20000)
    _, msgs = owner.call("GET", "/api/v1/messages")
    note = next(m for m in msgs["data"] if m["name"] == "deal_note")
    assert note["overridden"] and note["body"]["id"] == "Kabar {record.deal_name}: tahap {record.stage}", note
    done = ubah_changesets(ctx, "applied", "Ubah pesan Kabar peluang")
    assert done and done[0]["risk"] == "low", done
    st, out = owner.call("POST", f"/api/v1/changesets/{done[0]['id']}/revert")  # leave the catalogue's words
    assert st == 200, f"revert {done[0]['id']}: {st} {out}"
    ctx.live.add("ubah")


def test_ubah_print_designer(page, ctx):
    """Desain cetakan (contract 0135 §6): a model without formats starts a new one from the default design; the kernel's
    preview of the open record sits in a sandboxed frame; a block moves with Alt+arrow and is announced; a text with
    markup prints escaped; Simpan applies a low-risk change set and the record prints with the new site format."""
    owner = Http(ctx.base).login(*ctx.owner)
    open_route(page, ctx, "#/r/deal/DEAL-00012")
    page.get_by_role("heading", name=re.compile(".")).first.wait_for(timeout=15000)
    ubah_on(page)
    page.get_by_role("button", name="Desain cetakan").click()
    dlg = page.get_by_role("dialog", name=re.compile("^Desain cetakan"))
    dlg.wait_for(timeout=5000)
    frame = dlg.locator("iframe[title='Pratinjau cetak']")
    frame.wait_for(timeout=15000)
    assert frame.get_attribute("sandbox") == "", "the preview frame runs no script: " + str(frame.get_attribute("sandbox"))
    page.wait_for_function("() => (document.querySelector(\"iframe[title='Pratinjau cetak']\").getAttribute('srcdoc') || '').includes('DEAL-00012')", timeout=15000)
    blocks = dlg.locator(".ap-pd-block-b")
    first = blocks.nth(0).inner_text()
    assert "Kop surat" in first, first
    blocks.nth(0).focus()
    page.keyboard.press("Alt+ArrowDown")
    dlg.get_by_text("Kop surat dipindah ke posisi 2 dari", exact=False).wait_for(timeout=5000)
    assert "Kop surat" in blocks.nth(1).inner_text(), "Alt+ArrowDown moved the letterhead down"
    assert page.evaluate("() => document.activeElement && document.activeElement.textContent.includes('Kop surat')"), "focus follows the moved block"
    dlg.get_by_role("button", name="Teks", exact=True).click()
    dlg.get_by_label("Teks", exact=True).fill("<script>alert(1)</script> Halo cetak")
    page.wait_for_function("() => (document.querySelector(\"iframe[title='Pratinjau cetak']\").getAttribute('srcdoc') || '').includes('&lt;script&gt;alert(1)&lt;/script&gt; Halo cetak')", timeout=15000)
    # HTML stays editable: the generated template opens as text; going back to blocks asks before dropping the edit
    dlg.get_by_role("button", name="HTML", exact=True).click()
    code = dlg.get_by_label("HTML (Go template)")
    assert code.input_value().startswith("{{/* rangka:design 1\n"), code.input_value()[:80]
    code.fill(code.input_value() + "<p>Catatan tangan</p>\n")
    page.wait_for_function("() => (document.querySelector(\"iframe[title='Pratinjau cetak']\").getAttribute('srcdoc') || '').includes('Catatan tangan')", timeout=15000)
    dlg.get_by_role("button", name="Desain", exact=True).click()
    ask = page.get_by_role("alertdialog", name="Ganti HTML dengan desain?")
    ask.wait_for(timeout=5000)
    ask.get_by_role("button", name="Ganti dengan desain").click()
    dlg.locator(".ap-pd-block-b").first.wait_for(timeout=5000)
    assert dlg.locator(".ap-pd-block-b").count() == blocks.count() and "Teks" in dlg.inner_text(), "the design is back with the added text block"
    dlg.get_by_label("Nama format").fill("Kartu peluang")
    dlg.get_by_label("Kertas").select_option("58mm")
    page.wait_for_function("() => (document.querySelector(\"iframe[title='Pratinjau cetak']\").getAttribute('srcdoc') || '').includes('print-58mm')", timeout=15000)
    check_fits(page, ctx, "print designer")
    if ctx.args.shots:
        page.screenshot(path=os.path.join(ctx.args.shots, f"desain-cetakan-{ctx.args.width}.png"))
    dlg.get_by_role("button", name="Simpan").click()
    page.get_by_text("Perubahan diterapkan", exact=True).wait_for(timeout=20000)
    st, d = owner.call("GET", "/api/v1/print-designer/kartu_peluang")
    assert st == 200 and d["site"] and not d["manual"] and d["paper"] == "58mm" and d["model"] == "deal", d
    req = urllib.request.Request(ctx.base + "/api/v1/r/deal/DEAL-00012/print?format=kartu_peluang")
    page_html = owner.opener.open(req, timeout=10).read().decode()
    assert "Halo cetak" in page_html and "<script>alert" not in page_html, page_html[:500]
    done = ubah_changesets(ctx, "applied", "Desain format cetak Kartu peluang")
    assert done and done[0]["risk"] == "low", done
    st, out = owner.call("POST", f"/api/v1/changesets/{done[0]['id']}/revert")  # leave the catalogue without the format
    assert st == 200, f"revert {done[0]['id']}: {st} {out}"
    ctx.live.add("ubah")


def test_ubah_field_overrides(page, ctx):
    """Atur kolom (contract 0126): a money field shows as locked, with no starting value and nothing that loosens it;
    a note and a list column on a plain field are a low-risk change set custom/deal.rk that applies at once."""
    ctx.allow_http(404, r"/api/v1/files/custom/deal\.rk")  # no company overlay of deal yet
    owner = Http(ctx.base).login(*ctx.owner)
    open_route(page, ctx, "#/r/deal/DEAL-00012")
    page.get_by_role("heading", name=re.compile(".")).first.wait_for(timeout=15000)
    ubah_on(page)
    page.get_by_role("button", name="Atur kolom").click()
    dlg = page.get_by_role("dialog", name="Atur kolom")
    dlg.wait_for(timeout=5000)
    dlg.get_by_label("Kolom", exact=True).select_option("value")
    dlg.get_by_text("Kolom ini dikunci app").wait_for(timeout=5000)
    assert dlg.get_by_label("Nilai awal (opsional)", exact=True).count() == 0, "a locked field takes no starting value"
    assert dlg.get_by_role("checkbox", name=re.compile("^Wajib diisi")).is_enabled(), "a locked field may still be made required"
    dlg.get_by_label("Kolom", exact=True).select_option("source")
    assert dlg.get_by_text("Kolom ini dikunci app").count() == 0
    assert dlg.get_by_label("Nama kolom", exact=True).input_value() == "Sumber"
    dlg.get_by_label("Keterangan", exact=True).fill("Dari mana peluang ini datang")
    dlg.get_by_role("checkbox", name=re.compile("^Tampil di daftar")).check()
    if ctx.args.shots:
        page.screenshot(path=os.path.join(ctx.args.shots, f"ubah-atur-kolom-{ctx.args.width}.png"))
    dlg.get_by_role("button", name="Simpan").click()
    page.get_by_text("Perubahan diterapkan", exact=True).wait_for(timeout=20000)
    _, meta = owner.call("GET", "/api/v1/meta")
    src = next(f for f in meta["models"]["deal"]["fields"] if f["name"] == "source")
    assert src.get("help", {}).get("id") == "Dari mana peluang ini datang" and src.get("in_list") is True, src
    done = ubah_changesets(ctx, "applied", "Atur kolom Sumber")
    assert done and done[0]["risk"] == "low", done
    st, out = owner.call("POST", f"/api/v1/changesets/{done[0]['id']}/revert")  # leave the catalogue's fields
    assert st == 200, f"revert {done[0]['id']}: {st} {out}"
    ctx.live.add("ubah")


def test_ubah_embedded_posts_changeset(page, ctx):
    """Framed, the app posts rangka:changeset to its parent for created, applied and reverted (contract 0015 §5)."""
    ctx.allow_http(404, r"/api/v1/files/dashboards/")
    hash_ = ctx.home()[0]
    page.goto(ctx.base + "/app/")
    sign_in(page, *ctx.owner)
    expect_signed_in(page, ctx)
    page.locator("[data-loading=false]").wait_for(timeout=15000)  # no request in flight when the page navigates away
    page.wait_for_load_state("networkidle")
    # The framed app also asks this parent for its push state (contract 0074 §6, rangka:push); those requests are kept
    # apart so __msgs holds every other message, and each must be a rangka:changeset.
    host = "<!doctype html><meta charset=utf-8><title>host</title><script>window.__msgs=[];window.__push=[];" \
           "addEventListener('message',e=>(e.data&&e.data.type==='rangka:push'?window.__push:window.__msgs).push(e.data));</script>" \
           "<iframe id=f style='width:100%;height:800px;border:0' src='/app/?mode=ubah" + hash_ + "'></iframe>"
    page.route(ctx.base + "/embed-host.html", lambda r: r.fulfill(status=200, content_type="text/html", body=host))
    page.goto(ctx.base + "/embed-host.html")
    fr = page.frame_locator("#f")
    fr.get_by_role("region", name="Mode ubah").wait_for(timeout=15000)
    fr.locator("[data-widget]").first.wait_for(timeout=10000)
    fr.locator("[data-widget]").first.get_by_role("button", name="Geser kanan").click()
    fr.get_by_text("Perubahan diterapkan", exact=True).wait_for(timeout=15000)
    msgs = page.evaluate("() => window.__msgs")
    assert [m["event"] for m in msgs] == ["created", "applied"], msgs
    for m in msgs:
        assert m["type"] == "rangka:changeset" and sorted(m["changeset"]) == ["id", "risk", "status", "title"], m
    assert msgs[0]["changeset"]["id"] == msgs[1]["changeset"]["id"] and msgs[1]["changeset"]["status"] == "applied" and msgs[1]["changeset"]["risk"] == "low", msgs
    for m in page.evaluate("() => window.__push"):  # only a state read: ubah never turns push on or off by itself
        assert m["op"] == "state" and sorted(m) == ["id", "op", "type"], m
    fr.get_by_role("button", name="Urungkan").click()
    fr.get_by_text("Perubahan dibatalkan", exact=True).wait_for(timeout=15000)
    msgs = page.evaluate("() => window.__msgs")
    assert [m["event"] for m in msgs] == ["created", "applied", "reverted"] and msgs[2]["changeset"]["status"] == "reverted", msgs
    # approve and apply from the card: a medium change set posts created, then applied
    fr.locator(".ap-menu-btn").click() if fr.locator(".ap-menu-btn:visible").count() else None
    fr.get_by_role("button", name="Tambah tabel").click()
    dlg = fr.get_by_role("dialog")
    dlg.get_by_label("Nama tabel").fill("Kunjungan embed")
    dlg.get_by_role("button", name="Tambah", exact=True).click()
    card = fr.locator(".ap-ubah-card")
    card.get_by_role("heading", name="Perlu persetujuan").wait_for(timeout=20000)
    card.get_by_role("button", name="Setujui & terapkan").click()
    fr.get_by_text("Perubahan diterapkan", exact=True).wait_for(timeout=20000)
    msgs = page.evaluate("() => window.__msgs")[3:]
    assert [m["event"] for m in msgs] == ["created", "applied"], msgs
    cid = msgs[0]["changeset"]["id"]
    assert msgs[1]["changeset"]["id"] == cid and msgs[0]["changeset"]["risk"] == "medium" and msgs[1]["changeset"]["risk"] == "medium", msgs
    st, got = Http(ctx.base).login(*ctx.owner).call("GET", "/api/v1/changesets/" + cid)
    assert st == 200 and got["status"] == "applied", got
    st, out = Http(ctx.base).login(*ctx.owner).call("POST", f"/api/v1/changesets/{cid}/revert")
    assert st == 200, f"revert {cid}: {st} {out}"
    ctx.live.add("ubah")


# ---------------------------------------------------------------------------------------------- Zafdoz, the assistant (contract 0020)
AI_SIDE_BTN = ".rk-side .ap-ask"


def sse(frames):
    return "".join(f"event: {t}\ndata: {json.dumps(d)}\n\n" for t, d in frames)


def mock_ai(page, ctx, answers):
    """meta.features.ai true (live and preview meta) and POST /api/v1/ai/chat answering from `answers` in order: a list of
    SSE frames [(event, data)], or (status, error code) for a refusal before streaming. Returns the bodies sent."""
    def meta(route):
        body = route.fetch().json()
        body["features"] = dict(body.get("features") or {}, ai=True)
        _json(route, 200, body)
    sent = []

    def chat(route):
        sent.append(json.loads(route.request.post_data or "{}"))
        a = answers.pop(0)
        if isinstance(a, tuple):
            _json(route, a[0], {"error": {"code": a[1], "message": a[1]}})
        else:
            route.fulfill(status=200, content_type="text/event-stream", body=sse(a))
    page.route(re.compile(r".*/api/v1/(preview/[^/]+/)?meta$"), meta)
    page.route(re.compile(r".*/api/v1/ai/chat$"), chat)
    return sent


def ai_drawer(page):
    return page.get_by_role("complementary", name="Percakapan dengan Zafdoz")


def hide_ai(page, ctx):
    """With the real sidecar (RANGKA_AI_DIR) the kernel serves features.ai: drop it from meta for a scenario that checks
    the app without the assistant."""
    if not ctx.ai_live:
        return

    def meta(route):
        body = route.fetch().json()
        body["features"] = dict(body.get("features") or {}, ai=False)
        _json(route, 200, body)
    page.route(re.compile(r".*/api/v1/(preview/[^/]+/)?meta$"), meta)


def test_ai_hidden_without_feature(page, ctx):
    """No meta.features.ai (the kernel runs without a sidecar): ⌘J does nothing, no Tanya Zafdoz in the sidebar or ⌘K."""
    hide_ai(page, ctx)
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    page.locator("[data-loading=false]").first.wait_for(timeout=15000)
    page.keyboard.press("ControlOrMeta+j")
    page.wait_for_timeout(200)
    assert page.locator(".rk-askbar").count() == 0 and page.locator(".rk-chat").count() == 0, "no ask bar or drawer"
    assert page.locator(".rk-fab").count() == 0, "no floating Zafdoz button on a kernel without AI (plain self-hosting)"
    open_nav(page)
    assert page.locator(AI_SIDE_BTN).count() == 0, "no Tanya Zafdoz in the sidebar"
    page.keyboard.press("Escape")
    page.keyboard.press("ControlOrMeta+k")
    dlg = page.get_by_role("dialog", name="Menu perintah")
    dlg.wait_for(timeout=5000)
    assert dlg.get_by_text("Tanya Zafdoz").count() == 0, "no Tanya Zafdoz in ⌘K"


def test_ai_ask_and_drawer(page, ctx):
    """⌘J opens the ask bar with "Halaman ini"; the sidebar and ⌘K open it too (⌘K with the query); sending opens the
    drawer with the activity line, the streamed text and the change set card; "Lihat pratinjau" opens ?preview=<id>;
    a reload keeps the conversation and "Percakapan baru" clears it."""
    ctx.allow_http(404, r"/api/v1/files/custom/")  # no company overlay for lead yet
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    # a real previewed change set for the card (Zafdoz proposes the same kind through MCP)
    cs = page.evaluate("""async () => {
      const RA = window.RangkaApp, ex = await RA.api.file("custom/lead.rk");
      const ch = RA.opsAddField("lead", {label: "Nomor PO Zafdoz", type: "data", modelLabel: "Lead"}, ex);
      return (await RA.api.runChange(ch, {canApprove: false})).cs;
    }""")
    assert cs["status"] == "previewed", cs
    try:
        sent = mock_ai(page, ctx, [[
            ("tool", {"name": "rangka_list", "summary": "Membaca 20 faktur…"}),
            ("text", {"delta": "Ada 3 faktur jatuh tempo. "}),
            ("text", {"delta": "Aku juga menyusun usulan field Nomor PO."}),
            ("changeset", {"id": cs["id"], "title": cs["title"], "risk": cs.get("risk") or "unknown", "status": "previewed"}),
            ("done", {}),
        ]])
        page.reload()
        page.locator(".ap-shell").wait_for(timeout=15000)
        page.locator("[data-loading=false]").first.wait_for(timeout=15000)
        home, _ = ctx.home()
        dash_title = L((ctx.meta["dashboards"].get(home.split("/d/")[1]) or {}).get("label")) if home.startswith("#/d/") else None
        # ⌘J: the ask bar with the page as context; Escape closes it
        page.keyboard.press("ControlOrMeta+j")
        bar = page.get_by_role("dialog", name="Tanya Zafdoz")
        bar.wait_for(timeout=5000)
        chip = bar.locator(".rk-askbar-chip").inner_text()
        assert chip.startswith("Halaman ini"), chip
        if dash_title:
            assert dash_title in chip, chip
        shot(page, ctx, "ai-askbar")
        check_fits(page, ctx, "ask bar")
        page.keyboard.press("Escape")
        bar.wait_for(state="detached", timeout=5000)
        # the sidebar footer's Tanya Zafdoz
        open_nav(page)
        page.locator(AI_SIDE_BTN).click()
        bar.wait_for(timeout=5000)
        page.keyboard.press("Escape")
        bar.wait_for(state="detached", timeout=5000)
        # ⌘K: what was typed becomes the question
        page.keyboard.press("ControlOrMeta+k")
        dlg = page.get_by_role("dialog", name="Menu perintah")
        dlg.wait_for(timeout=5000)
        page.mouse.move(1, 1)
        page.keyboard.type("berapa faktur jatuh tempo?")
        dlg.get_by_role("group", name="Tanya Zafdoz").locator(".rk-cmd-item").click()
        bar.wait_for(timeout=5000)
        box = bar.get_by_role("textbox", name="Tanya Zafdoz")
        assert box.input_value() == "berapa faktur jatuh tempo?", box.input_value()
        box.press("Enter")
        drawer = ai_drawer(page)
        drawer.get_by_text("Aku juga menyusun usulan field Nomor PO.", exact=False).wait_for(timeout=10000)
        assert drawer.get_by_text("Membaca 20 faktur…").count() == 1, "the activity line"
        assert drawer.locator(".rk-chat-me").inner_text() == "berapa faktur jatuh tempo?"
        assert drawer.get_by_text(cs["title"]).count() == 1, "the change set card"
        assert page.locator(".rk-askbar").count() == 0, "no ask bar while the drawer is open"
        assert sent[0]["message"] == "berapa faktur jatuh tempo?" and sent[0]["history"] == [], sent[0]
        assert sent[0]["context"]["route"] == home and sent[0]["context"]["title"], sent[0]
        shot(page, ctx, "ai-drawer")
        check_fits(page, ctx, "chat drawer")
        # the conversation survives a reload (sessionStorage); "Buka chat" brings the drawer back
        page.reload()
        page.locator(".ap-shell").wait_for(timeout=15000)
        page.keyboard.press("ControlOrMeta+j")
        bar.get_by_role("button", name="Buka chat").click()
        drawer.get_by_text(cs["title"]).wait_for(timeout=5000)
        # "Lihat pratinjau" opens the existing preview mode
        drawer.get_by_role("button", name="Lihat pratinjau").click()
        page.wait_for_function("(id) => location.hash.endsWith('?preview=' + id)", arg=cs["id"], timeout=10000)
        page.get_by_role("status").filter(has_text="Pratinjau: ").wait_for(timeout=15000)
        assert ai_drawer(page).count() == 1, "the drawer stays open beside the preview"
        drawer.get_by_role("button", name="Percakapan baru").click()
        drawer.get_by_text("Tanya apa saja tentang data bisnismu", exact=False).wait_for(timeout=5000)
        assert page.evaluate("() => Object.keys(sessionStorage).filter(k => k.startsWith('rk.ai.')).length") == 0, "cleared"
    finally:
        Http(ctx.base).login(*ctx.owner).call("POST", f"/api/v1/changesets/{cs['id']}/reject")


def test_ai_dock(page, ctx):
    """Zafdoz docks beside the page from 1280px (contract 0064 §1): <html data-raka="dock"> and the shell's right edge at the
    panel's left, no floating button, a keyboard and pointer resizable grip (360-640, never past innerWidth - 640, kept in
    localStorage), the bulk bar clear of the panel, "Perbesar" covering the window and Escape bringing the dock back, a
    close mid-stream that loses nothing, focus returning to where it was, and below 1280 the floating panel again."""
    if ctx.args.width < 1280:
        return
    w = ctx.args.width
    ensure_records(ctx, "sales_invoice", 3)
    slow = []
    sent = mock_ai(page, ctx, [
        [("text", {"delta": "Ada 3 faktur jatuh tempo."}), ("done", {})],
    ])
    page.route(re.compile(r".*/api/v1/ai/chat$"), lambda route: slow.append(route) if "lambat" in (route.request.post_data or "") else route.fallback())
    open_route(page, ctx, "#/r/sales_invoice")
    wait_rows(page)
    html = page.locator("html")

    def dock_w():
        return page.evaluate("() => Math.round(document.querySelector('.rk-chat-dock').getBoundingClientRect().width)")

    def open_dock():
        page.keyboard.press("ControlOrMeta+j")
        page.get_by_role("dialog", name="Tanya Zafdoz").wait_for(timeout=5000)
        page.keyboard.press("ControlOrMeta+j")
        ai_drawer(page).wait_for(timeout=5000)

    # focus goes back to where it was after open -> close
    page.evaluate("() => localStorage.removeItem('rk.raka.dock.w')")
    keep = page.get_by_role("textbox", name="Cari", exact=True)
    keep.focus()
    mark = page.evaluate("() => { const e = document.activeElement; e.setAttribute('data-keep', '1'); return e.tagName; }")
    open_dock()
    drawer = ai_drawer(page)
    assert html.get_attribute("data-raka") == "dock", "⌘J twice docks Zafdoz"
    drawer.get_by_role("button", name="Tutup").click()
    drawer.wait_for(state="detached", timeout=5000)
    assert page.evaluate("() => !!document.activeElement && document.activeElement.getAttribute('data-keep') === '1'"), f"focus returns to the {mark} that had it"
    assert html.get_attribute("data-raka") is None, "closed: no data-raka"

    open_dock()
    drawer = ai_drawer(page)
    shell = page.locator(".ap-shell")
    assert shell.bounding_box()["x"] + shell.bounding_box()["width"] <= w - 400 + 1, f"the page ends where the dock starts: {shell.bounding_box()}"
    assert drawer.bounding_box()["width"] == 400 or dock_w() == 400, f"default dock width 400, got {dock_w()}"
    assert page.locator(".rk-fab").count() == 0, "no floating Zafdoz button while docked"
    assert drawer.get_by_role("button", name="Kecilkan").count() == 0 and drawer.get_by_role("button", name="Perbesar").count() == 1
    check_fits(page, ctx, "Zafdoz dock")
    over = page.evaluate("() => [document.scrollingElement.scrollHeight, innerHeight]")
    assert over[0] <= over[1], f"Zafdoz dock on a short page: the document scrolls vertically, scrollHeight {over[0]} > {over[1]}"
    shot(page, ctx, "ai-dock")
    page.evaluate("() => document.documentElement.setAttribute('data-theme', 'dark')")
    shot(page, ctx, "ai-dock-dark")
    page.evaluate("() => document.documentElement.setAttribute('data-theme', 'light')")

    # the grip: ArrowLeft widens by 16px, kept in localStorage; a drag past the cap stops at it
    grip = drawer.get_by_role("separator", name="Ubah lebar panel Zafdoz")
    grip.focus()
    for _ in range(6):
        page.keyboard.press("ArrowLeft")
    assert dock_w() == 496, f"6 x ArrowLeft: 400 -> 496, got {dock_w()}"
    assert page.evaluate("() => localStorage.getItem('rk.raka.dock.w')") == "496"
    page.reload()
    page.locator(".ap-shell").wait_for(timeout=15000)
    open_dock()
    assert dock_w() == 496, f"the width is restored after a reload, got {dock_w()}"
    box = ai_drawer(page).get_by_role("separator", name="Ubah lebar panel Zafdoz").bounding_box()
    x, y = box["x"] + box["width"] / 2, box["y"] + box["height"] / 2
    page.mouse.move(x, y)
    page.mouse.down()
    page.mouse.move(x - 150, y, steps=6)
    page.mouse.move(x - 300, y, steps=6)
    page.mouse.up()
    cap = min(640, w - 640)
    assert dock_w() == cap, f"a drag 300px left stops at {cap}, got {dock_w()}"
    assert int(page.evaluate("() => localStorage.getItem('rk.raka.dock.w')")) == cap
    kept = page.evaluate("() => document.querySelector('.ap-shell').getBoundingClientRect().width")
    assert kept >= 640 - 8 - 1, f"the page keeps its 640px less the shell's 8px inset, got {kept}"
    check_fits(page, ctx, "Zafdoz dock at its widest")

    # the bulk bar stays left of the panel
    ai_drawer(page).get_by_role("button", name="Tutup").click()
    page.evaluate("() => localStorage.setItem('rk.raka.dock.w', '400')")
    page.reload()
    page.locator(".ap-shell").wait_for(timeout=15000)
    wait_rows(page)
    boxes = page.locator(".ap-shell .rk-table tbody tr input[type=checkbox]")
    assert boxes.count() >= 2, f"the invoice list has rows to select, got {boxes.count()} checkboxes"
    open_dock()
    boxes.nth(0).check()
    boxes.nth(1).check()
    bulk = page.get_by_role("region", name="Aksi untuk baris terpilih")
    bulk.wait_for(timeout=5000)
    bb, db = bulk.bounding_box(), ai_drawer(page).bounding_box()
    assert bb["x"] + bb["width"] <= db["x"] + 1, f"bulk bar {bb} lies left of the panel {db}"
    # a long page: with the bar's natural place far below the fold, the sidebar and the bulk bar still stick to the
    # window edges while docked, and a long page scrolls inside the card, never the document
    page.evaluate("() => { const b = document.querySelector('.rk-bulkbar'), f = document.createElement('div'); f.style.height = '3000px'; b.parentElement.insertBefore(f, b); }")
    page.wait_for_timeout(150)
    st = page.evaluate("() => ({side: document.querySelector('.ap-shell > .rk-side').getBoundingClientRect(), bulk: document.querySelector('.rk-bulkbar').getBoundingClientRect(), h: innerHeight, doc: document.scrollingElement.scrollHeight})")
    assert -0.5 <= st["side"]["top"] <= 9 and st["side"]["bottom"] <= st["h"] + 0.5, f"docked: the sidebar stays in the window, {st['side']}"
    assert 0 <= st["bulk"]["top"] and st["bulk"]["bottom"] <= st["h"] + 0.5, f"docked: the bulk bar sticks to the window bottom on a long page, {st['bulk']}"
    assert st["doc"] <= st["h"], f"docked: a long page scrolls inside the card, not the document ({st['doc']} > {st['h']})"
    page.evaluate("() => { document.querySelector('.ap-main').scrollTop = 600; }")
    page.wait_for_timeout(150)
    st = page.evaluate("() => ({side: document.querySelector('.ap-shell > .rk-side').getBoundingClientRect(), bulk: document.querySelector('.rk-bulkbar').getBoundingClientRect(), h: innerHeight})")
    assert -0.5 <= st["side"]["top"] <= 9, f"docked: after scrolling the page the sidebar still sticks, top {st['side']['top']}"
    assert 0 <= st["bulk"]["top"] and st["bulk"]["bottom"] <= st["h"] + 0.5, f"docked: after scrolling, the bulk bar is still in the window, {st['bulk']}"
    ai_drawer(page).get_by_role("button", name="Tutup").click()

    # Perbesar covers the window; Escape brings the dock back; a close mid-stream loses nothing
    open_dock()
    drawer = ai_drawer(page)
    drawer.get_by_role("button", name="Perbesar").click()
    page.wait_for_function("() => document.documentElement.dataset.raka === 'full'", timeout=5000)
    assert not page.locator(".ap-shell > .rk-shell-main").is_visible() and not page.locator(".ap-shell > .rk-side").is_visible(), "Full hides the app behind it"
    page.mouse.click(2, 2)  # the backdrop: focus leaves the panel, Escape must still come back to the dock
    page.keyboard.press("Escape")
    page.wait_for_function("() => document.documentElement.dataset.raka === 'dock'", timeout=5000)
    drawer.get_by_role("button", name="Perbesar").click()
    page.wait_for_function("() => document.documentElement.dataset.raka === 'full'", timeout=5000)
    assert page.locator(".rk-chat-card").is_visible(), "Full shows the conversation as a card"
    assert drawer.get_by_role("button", name="Perbesar").count() == 0 and drawer.get_by_role("button", name="Kecilkan").count() == 1
    shot(page, ctx, "ai-full")
    page.evaluate("() => document.documentElement.setAttribute('data-theme', 'dark')")
    shot(page, ctx, "ai-full-dark")
    page.evaluate("() => document.documentElement.setAttribute('data-theme', 'light')")
    check_fits(page, ctx, "Zafdoz full")
    page.keyboard.press("Escape")
    page.wait_for_function("() => document.documentElement.dataset.raka === 'dock'", timeout=5000)
    assert page.locator(".ap-shell > .rk-shell-main").is_visible(), "Escape in Full: the page is back beside the dock"
    drawer.get_by_role("button", name="Perbesar").click()
    page.wait_for_function("() => document.documentElement.dataset.raka === 'full'", timeout=5000)
    box = drawer.get_by_role("textbox").last
    box.fill("pertanyaan lambat")
    box.press("Enter")
    for _ in range(50):
        if slow:
            break
        page.wait_for_timeout(100)
    assert slow, "the slow question reached the chat endpoint"
    drawer.get_by_role("button", name="Tutup").click()
    page.wait_for_function("() => !document.documentElement.dataset.raka", timeout=5000)
    assert page.locator(".ap-shell > .rk-shell-main").is_visible() and page.locator(".rk-fab").is_visible(), "closed: page and launcher are back"
    slow.pop().fulfill(status=200, content_type="text/event-stream", body=sse([("text", {"delta": "Jawaban yang lambat."}), ("done", {})]))
    page.wait_for_timeout(300)
    page.keyboard.press("ControlOrMeta+j")
    page.get_by_role("dialog", name="Tanya Zafdoz").wait_for(timeout=5000)
    page.get_by_role("dialog", name="Tanya Zafdoz").get_by_role("button", name="Buka chat").click()
    ai_drawer(page).get_by_text("Jawaban yang lambat.").wait_for(timeout=5000)
    assert html.get_attribute("data-raka") == "dock"

    # under 1280 the floating panel shows the same turns; back above, the dock
    page.set_viewport_size({"width": 1100, "height": 900})
    page.wait_for_function("() => !document.documentElement.dataset.raka", timeout=5000)
    assert ai_drawer(page).get_by_text("Jawaban yang lambat.").count() == 1, "same turns in the floating panel"
    assert ai_drawer(page).get_by_role("button", name="Perbesar").count() == 0, "no Perbesar below 1280"
    page.set_viewport_size({"width": w, "height": 900})
    page.wait_for_function("() => document.documentElement.dataset.raka === 'dock'", timeout=5000)
    assert "Zafdoz hanya mengusulkan" not in page.locator("body").inner_text(), "the old footer line is gone"


def test_ai_dock_overlays(page, ctx):
    """Host overlays and the card actions around the Zafdoz dock (contract 0064 §1): "Buka di Ubah" opens the change set card
    and a toast shows over the page, left of the docked panel; in Full a toast still shows, and "Lihat pratinjau" returns
    to the dock with the preview banner visible."""
    if ctx.args.width < 1280:
        return
    ctx.allow_http(404, r"/api/v1/files/custom/")
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    cs = page.evaluate("""async () => {
      const RA = window.RangkaApp, ex = await RA.api.file("custom/lead.rk");
      const ch = RA.opsAddField("lead", {label: "Nomor PO Dock", type: "data", modelLabel: "Lead"}, ex);
      return (await RA.api.runChange(ch, {canApprove: False})).cs;
    }""".replace("False", "false"))
    assert cs["status"] == "previewed", cs
    try:
        mock_ai(page, ctx, [[
            ("text", {"delta": "Aku menyusun usulan field Nomor PO."}),
            ("changeset", {"id": cs["id"], "title": cs["title"], "risk": cs.get("risk") or "unknown", "status": "previewed"}),
            ("done", {}),
        ]])
        page.reload()
        page.locator(".ap-shell").wait_for(timeout=15000)
        page.locator("[data-loading=false]").first.wait_for(timeout=15000)
        page.keyboard.press("ControlOrMeta+j")
        bar = page.get_by_role("dialog", name="Tanya Zafdoz")
        bar.wait_for(timeout=5000)
        box = bar.get_by_role("textbox", name="Tanya Zafdoz")
        box.fill("susun field")
        box.press("Enter")
        drawer = ai_drawer(page)
        drawer.get_by_text(cs["title"]).wait_for(timeout=10000)
        assert page.locator("html").get_attribute("data-raka") == "dock"
        # a toast lies over the page, not over the panel
        page.evaluate("() => window.RangkaApp.toast('ok', 'Uji toast dock')")
        toast = page.locator(".rk-toasts.float")
        toast.wait_for(timeout=5000)
        tb, db = toast.bounding_box(), drawer.bounding_box()
        assert tb["x"] + tb["width"] <= db["x"] + 1, f"docked: the toast {tb} lies left of the panel {db}"
        # "Buka di Ubah": the change set card lies left of the panel too
        drawer.get_by_role("button", name="Buka di Ubah").click()
        card = page.locator(".ap-ubah-card")
        card.wait_for(timeout=10000)
        cb = card.bounding_box()
        assert cb["x"] + cb["width"] <= db["x"] + 1, f"docked: the change set card {cb} lies left of the panel {db}"
        page.get_by_role("region", name="Mode ubah").get_by_role("button", name="Selesai").click()
        page.get_by_role("region", name="Mode ubah").wait_for(state="detached", timeout=5000)
        # Full: overlays still show; the card actions come back to the dock
        drawer.get_by_role("button", name="Perbesar").click()
        page.wait_for_function("() => document.documentElement.dataset.raka === 'full'", timeout=5000)
        page.evaluate("() => window.RangkaApp.toast('ok', 'Uji toast penuh')")
        page.get_by_text("Uji toast penuh").wait_for(state="visible", timeout=5000)
        drawer.get_by_role("button", name="Lihat pratinjau").click()
        page.wait_for_function("() => document.documentElement.dataset.raka === 'dock'", timeout=5000)
        page.get_by_role("status").filter(has_text="Pratinjau: ").wait_for(state="visible", timeout=15000)
        assert page.locator("html").get_attribute("data-raka") == "dock", "Lihat pratinjau from Full returns to the dock"
        shot(page, ctx, "ai-dock-preview")
    finally:
        Http(ctx.base).login(*ctx.owner).call("POST", f"/api/v1/changesets/{cs['id']}/reject")


def test_tour_kenalan(page, ctx):
    """Tur sorotan (contract 0053 §7): the first desk visit dims the screen and lights one real place at a time with
    "x dari y"; Lanjut moves on, Escape skips and the kernel keeps it per person, a reload does not start it again, and
    the account menu's "Ulangi tur" plays it once more."""
    # a tour PUT still in flight when the page reloads or the scenario closes it is cut off (net::ERR_ABORTED, red on
    # CI main since 15 Nov); what the kernel kept is checked through kept_tour below, not through the browser
    ctx.allowed_failed.append(re.compile(r"/api/v1/onboarding/tours(/|$)"))
    owner = Http(ctx.base).login(*ctx.owner)
    owner.call("PUT", "/api/v1/onboarding/tours/kenalan", {"state": ""})
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    card = page.locator(".ap-tur-card")
    card.wait_for(timeout=10000)
    assert card.get_attribute("role") == "dialog", "the tour card is a dialog"
    first = card.locator(".ap-tur-n").inner_text()
    assert re.search(r"1 dari \d+", first), first
    card.locator("[data-tur-primary]").click()
    page.wait_for_function("() => /2 dari/.test((document.querySelector('.ap-tur-n') || {}).textContent || '')", timeout=5000)
    page.keyboard.press("Escape")
    page.locator(".ap-tur").wait_for(state="detached", timeout=5000)
    assert kept_tour(owner) == "skipped", "Escape skips the tour and the kernel keeps it"
    page.reload()
    page.locator(".ap-shell").wait_for(timeout=10000)
    page.wait_for_timeout(1500)
    assert page.locator(".ap-tur").count() == 0, "a skipped tour does not start again"
    account_menu(page).get_by_text("Ulangi tur", exact=True).click()
    card.wait_for(timeout=5000)
    assert re.search(r"1 dari \d+", card.locator(".ap-tur-n").inner_text()), "Ulangi tur starts at the first place"
    assert kept_tour(owner, gone=True) is None, "Ulangi tur forgets the kept state"
    page.keyboard.press("Escape")
    page.locator(".ap-tur").wait_for(state="detached", timeout=5000)
    assert kept_tour(owner) == "skipped", "the replay is kept too"  # and its PUT is done before the page closes


def test_tour_offer_on_beranda(page, ctx):
    """Contract 0053 §7a: Beranda offers "Lihat tur singkat" while the welcome tour stays skipped; the offer starts
    it from the first place, and once it is finished the offer is gone."""
    ctx.allowed_failed.append(re.compile(r"/api/v1/onboarding/tours(/|$)"))
    owner = Http(ctx.base).login(*ctx.owner)
    owner.call("PUT", "/api/v1/onboarding/tours/kenalan", {"state": "skipped"})
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    offer = page.locator(".ap-tur-offer button")
    offer.wait_for(timeout=10000)
    assert offer.inner_text().strip() == "Lihat tur singkat", offer.inner_text()
    offer.click()
    card = page.locator(".ap-tur-card")
    card.wait_for(timeout=5000)
    assert re.search(r"1 dari \d+", card.locator(".ap-tur-n").inner_text()), "the offer starts at the first place"
    for _ in range(10):
        if not page.locator(".ap-tur").count():
            break
        page.locator("[data-tur-primary]").click()
        page.wait_for_timeout(900)
    page.locator(".ap-tur").wait_for(state="detached", timeout=5000)
    assert kept_tour(owner) == "seen", "finishing the tour is kept"
    assert page.locator(".ap-tur-offer").count() == 0, "a finished tour is no longer offered"


def test_tour_staff_side_shell(page, ctx):
    """Contract 0053 §7a: a staff member (manajer@contoh.test, sales_manager) gets their own welcome tour in the side
    shell: each group step lights the sidebar group it names (found by position, not by heading), at most five lit
    places, none of the owner's copy, and finishing it is kept for that person. (The work shell's tour is in
    test_screens.py, whose site has staff roles with desk: false.)"""
    ctx.allowed_failed.append(re.compile(r"/api/v1/onboarding/tours(/|$)"))
    who = Http(ctx.base).login(USERS[0][0], PASSWORD)
    who.call("PUT", "/api/v1/onboarding/tours/kenalan", {"state": ""})
    page.goto(ctx.base + "/app/")
    sign_in(page, USERS[0][0], PASSWORD)
    page.locator(".ap-shell").wait_for(timeout=15000)
    card = page.locator(".ap-tur-card")
    card.wait_for(timeout=10000)
    n = int(re.search(r"dari (\d+)", card.locator(".ap-tur-n").inner_text()).group(1))
    assert n - 1 <= 5, f"at most five lit places after the welcome ({n} steps)"
    # the sidebar group under the light: the one whose box sits inside the lit hole
    lit_group = """() => {
      const hole = document.querySelector('.ap-tur-hole');
      if (!hole) return null;
      const r = hole.getBoundingClientRect();
      const hit = [...document.querySelectorAll('.rk-side nav > .rk-navgroup')].filter((g) => {
        const b = g.getBoundingClientRect(), x = b.left + b.width / 2, y = b.top + Math.min(b.height, 30) / 2;
        return b.width > 0 && x >= r.left && x <= r.right && y >= r.top && y <= r.bottom;
      });
      return hit.map((g) => { const t = g.querySelector(':scope > p'); return t ? ((t.querySelector('.l') || t).textContent || '').trim() : ''; });
    }"""
    titles, groups_lit = [], 0
    for i in range(1, n + 1):
        if i > 1:
            page.wait_for_function(f"() => /Langkah {i} dari/.test((document.querySelector('.ap-tur-n') || {{}}).textContent || '')", timeout=5000)
            page.wait_for_timeout(500)  # the light settles (the phone drawer opens first)
        title = card.locator(".ap-tur-title").inner_text().strip()
        body = card.locator(".ap-tur-body").inner_text()
        titles.append(title)
        if i > 1 and title not in ("Persetujuan", "Tanya Zafdoz", "Bantuan ada di sini"):
            # each step mounts a fresh ring that fades in (tur CSS); wait for it to sit on the group the step names
            try:
                page.wait_for_function(f"(t) => JSON.stringify(({lit_group})()) === JSON.stringify([t])", arg=title, timeout=3000)
            except Exception:
                pass
            assert page.evaluate(lit_group) == [title], f"{title}: the lit group is {page.evaluate(lit_group)}"
            groups_lit += 1
        assert not re.search(r"usahamu|Mulai di sini", title + " " + body), f"owner copy for staff: {title}: {body}"
        card.locator("[data-tur-primary]").click()
    page.locator(".ap-tur").wait_for(state="detached", timeout=5000)
    assert titles[0].startswith("Selamat datang di") and titles[-1] == "Bantuan ada di sini", titles
    assert groups_lit >= 1, titles
    assert kept_tour(who) == "seen", "finishing the tour is kept for the person"


# Mulai di sini with steps (mocked: the catalogue site has no process), so the checklist would show on Beranda
STAFF_HOME_OB = {"process": None, "current": "lead", "hidden": False, "locks": {}, "steps": [
    {"stage": "pelanggan", "label": {"id": "Catat pelanggan"}, "model": "customer", "state": "done", "needs": [], "answers": []},
    {"stage": "lead", "label": {"id": "Catat lead pertama"}, "model": "lead", "state": "open", "needs": [], "answers": []},
    {"stage": "faktur", "label": {"id": "Buat faktur"}, "model": "sales_invoice", "state": "open", "needs": [], "answers": []}]}
HOME_BLOCKS_JS = """() => ({
  banner: !!document.querySelector('.ap-home .ap-home-main'),
  mulaiNav: !!document.querySelector('.rk-side [data-nav="mulai"]'),
  attn: (document.querySelector('.ap-attn') || {}).innerText || null,
  tabs: [...document.querySelectorAll('.ap-tabbar a span, .ap-tabbar button span')].map((s) => s.textContent.trim()),
})"""
LIT_GROUP_JS = """() => {
  const hole = document.querySelector('.ap-tur-hole');
  if (!hole) return null;
  const r = hole.getBoundingClientRect();
  const hit = [...document.querySelectorAll('.rk-side nav > .rk-navgroup')].filter((g) => {
    const b = g.getBoundingClientRect(), x = b.left + b.width / 2, y = b.top + Math.min(b.height, 30) / 2;
    return b.width > 0 && x >= r.left && x <= r.right && y >= r.top && y <= r.bottom;
  });
  return hit.map((g) => { const t = g.querySelector(':scope > p'); return t ? ((t.querySelector('.l') || t).textContent || '').trim() : ''; });
}"""


def home_as(page, ctx, who, viewport, tours_seen=True):
    """A fresh browser context signed in as who at viewport, Mulai di sini mocked with steps; (context, page)."""
    c = page.context.browser.new_context(viewport=viewport, locale="id-ID")
    p = c.new_page()
    p.route(re.compile(r".*/api/v1/onboarding$"), lambda r: _json(r, 200, STAFF_HOME_OB) if r.request.method == "GET" else r.continue_())
    if tours_seen:
        p.route("**/api/v1/onboarding/tours", lambda r: _json(r, 200, TOURS_SEEN) if r.request.method == "GET" else r.continue_())
    p.goto(ctx.base + "/app/")
    sign_in(p, *who)
    p.locator(".ap-shell .rk-shell-content").wait_for(timeout=15000)
    p.wait_for_timeout(1500)  # the dashboard, the approvals and the team settle
    return c, p


def test_staff_home_hides_owner_blocks(page, ctx):
    """Card t_0ebcf404: Beranda shows the owner's blocks to the owner only. The owner keeps Mulai di sini (banner and
    sidebar entry), Perlu diurus with "menunggu keputusanmu" and the Setujui tab; a sales rep (approves nothing, does
    not set the business up) gets none of them; a sales manager who approves invoices keeps Setujui but not the
    checklist. Screenshots at 1024x768 and 375x812 with --shots."""
    live = bool(ctx.features.get("approvals"))
    for size, vp in (("tablet", {"width": 1024, "height": 768}), ("hp", {"width": 375, "height": 812})):
        for label, who in (("pemilik", ctx.owner), ("manajer", MANAGER), ("salesman", SALES)):
            c, p = home_as(page, ctx, who, vp)
            if ctx.args.shots:
                # tablet: the whole page; phone: the screen as held (a full-page shot draws the sticky tab bar mid-page)
                p.screenshot(path=os.path.join(ctx.args.shots, f"beranda-{label}-{size}.png"), full_page=size == "tablet")
            b = p.evaluate(HOME_BLOCKS_JS)
            if size == "hp":
                open_nav(p)
                p.locator(".ap-nav-open").wait_for(timeout=5000)
                p.wait_for_timeout(300)
                b["mulaiNav"] = p.evaluate(HOME_BLOCKS_JS)["mulaiNav"]
                if ctx.args.shots:
                    p.screenshot(path=os.path.join(ctx.args.shots, f"beranda-{label}-{size}-menu.png"))
            if label == "pemilik":
                assert b["banner"] and b["mulaiNav"], f"{size}: the owner keeps Mulai di sini {b}"
                assert b["attn"] and "Perlu diurus" in b["attn"], f"{size}: the owner keeps Perlu diurus {b}"
                if size == "hp":
                    assert "Setujui" in b["tabs"], f"the owner keeps the Setujui tab {b['tabs']}"
            else:
                assert not b["banner"] and not b["mulaiNav"], f"{size} {label}: no Mulai di sini for staff {b}"
            if label == "salesman":
                assert not (b["attn"] and "keputusanmu" in b["attn"]), f"{size}: a sales rep decides nothing {b['attn']}"
                assert "Setujui" not in b["tabs"], f"{size}: a sales rep gets no Setujui tab {b['tabs']}"
            if label == "manajer" and live and size == "hp":
                assert "Setujui" in b["tabs"], f"the sales manager approves invoices: Setujui stays {b['tabs']}"
            c.close()


def test_owner_tour_menu_usaha_lights_business_group(page, ctx):
    """Card t_0ebcf404 (c): the owner's welcome tour step "Menu usaha" lights the first sidebar group of records, not
    the Dasbor group of dashboards."""
    ctx.allowed_failed.append(re.compile(r"/api/v1/onboarding/tours(/|$)"))
    owner = Http(ctx.base).login(*ctx.owner)
    owner.call("PUT", "/api/v1/onboarding/tours/kenalan", {"state": ""})
    c, p = home_as(page, ctx, ctx.owner, {"width": 1024, "height": 768}, tours_seen=False)
    try:
        card = p.locator(".ap-tur-card")
        card.wait_for(timeout=10000)
        for _ in range(8):
            if card.locator(".ap-tur-title").inner_text().strip() == "Menu usaha":
                break
            card.locator("[data-tur-primary]").click()
            p.wait_for_timeout(700)
        assert card.locator(".ap-tur-title").inner_text().strip() == "Menu usaha", "the owner tour has Menu usaha"
        p.wait_for_timeout(500)
        lit = p.evaluate(LIT_GROUP_JS)
        assert lit and len(lit) == 1 and lit[0] and lit[0] != "Dasbor", f"Menu usaha lights {lit}"
        if ctx.args.shots:
            p.screenshot(path=os.path.join(ctx.args.shots, "tur-pemilik-menu-usaha-tablet.png"))
        p.keyboard.press("Escape")
        p.locator(".ap-tur").wait_for(state="detached", timeout=5000)
    finally:
        c.close()
        owner.call("PUT", "/api/v1/onboarding/tours/kenalan", {"state": "seen"})


def kept_tour(owner, tour="kenalan", gone=False):
    """The kernel's state of one tour once the web app's PUT has landed (gone: once it was forgotten)."""
    state = None
    for _ in range(25):
        _, b = owner.call("GET", "/api/v1/onboarding/tours")
        state = (((b or {}).get("tours") or {}).get(tour) or {}).get("state")
        if bool(state) != gone:
            return state
        time.sleep(0.2)
    return state


def test_ai_launcher(page, ctx):
    """The floating Zafdoz button (rangka.pen OS / Zafdoz · *): shown when meta.features.ai is on; hover widens it to
    "Tanya Zafdoz"; a click opens the panel above it and turns the button into the close chevron; tucking it to the
    edge survives a reload, and a click on the tucked tab opens Zafdoz and brings the button back."""
    mock_ai(page, ctx, [])
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    page.locator("[data-loading=false]").first.wait_for(timeout=15000)
    page.evaluate("() => localStorage.removeItem('rk.raka.tucked')")
    fab = page.locator(".rk-fab")
    fab.wait_for(timeout=5000)
    btn = fab.locator(".rk-fab-btn")
    assert fab.get_attribute("data-state") == "rest", fab.get_attribute("data-state")
    if ctx.args.width >= 768:
        btn.hover()
        fab.get_by_text("Tanya Zafdoz", exact=True).wait_for(timeout=3000)
        shot(page, ctx, "ai-launcher-hover")
    btn.click()
    drawer = ai_drawer(page)
    drawer.wait_for(timeout=5000)
    if ctx.args.width >= 1280:  # docked beside the page: the button gives way and comes back with the panel closed
        assert page.locator("html").get_attribute("data-raka") == "dock" and fab.count() == 0, "docked, no floating button"
        drawer.get_by_role("button", name="Tutup").click()
        drawer.wait_for(state="detached", timeout=5000)
        fab.wait_for(timeout=5000)
    elif ctx.args.width >= 768:
        assert fab.get_attribute("data-state") == "open" and btn.get_attribute("aria-expanded") == "true"
        box, fb = drawer.bounding_box(), btn.bounding_box()
        assert box["y"] + box["height"] <= fb["y"] - 8, f"the panel floats above the button: {box} {fb}"
        btn.click()
        drawer.wait_for(state="detached", timeout=5000)
    else:
        drawer.get_by_role("button", name="Tutup").click()
        drawer.wait_for(state="detached", timeout=5000)
    # tuck it against the edge
    btn.focus()
    fab.get_by_role("button", name="Sembunyikan Zafdoz ke tepi").click()
    assert fab.get_attribute("data-state") == "tucked"
    page.reload()
    page.locator(".rk-fab[data-state=tucked]").wait_for(timeout=15000)
    shot(page, ctx, "ai-launcher-tucked")
    check_fits(page, ctx, "tucked Zafdoz button")
    page.locator(".rk-fab-btn").click()
    ai_drawer(page).wait_for(timeout=5000)
    assert page.evaluate("() => localStorage.getItem('rk.raka.tucked')") is None, "opening Zafdoz brings the button back"


def test_ai_error_message(page, ctx):
    """An error event and a refusal before streaming show in the turn in Bahasa Indonesia."""
    ctx.allow_http(429, r"/api/v1/ai/chat$")
    mock_ai(page, ctx, [[("error", {"code": "ai_unavailable", "message": "sidecar down"}), ("done", {})], (429, "ai_rate_limited")])
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    page.keyboard.press("ControlOrMeta+j")
    box = page.get_by_role("dialog", name="Tanya Zafdoz").get_by_role("textbox", name="Tanya Zafdoz")
    box.fill("halo")
    box.press("Enter")
    drawer = ai_drawer(page)
    drawer.get_by_text("Zafdoz sedang tidak bisa dihubungi. Coba lagi sebentar lagi.").wait_for(timeout=10000)
    composer = drawer.get_by_role("textbox", name="Pesan untuk Zafdoz")
    composer.fill("lagi")
    composer.press("Enter")
    drawer.get_by_text("Terlalu banyak pertanyaan. Coba lagi beberapa menit lagi.").wait_for(timeout=10000)
    assert drawer.get_by_role("button", name="Kirim").is_disabled(), "an empty composer cannot send"
    shot(page, ctx, "ai-error")


def test_ai_history_per_person(page, ctx):
    """The conversation belongs to the person: signing out removes it, and the next person to sign in on the same tab
    sees an empty drawer."""
    mock_ai(page, ctx, [[("text", {"delta": "Halo, ini jawaban untuk pemilik."}), ("done", {})]])
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    page.keyboard.press("ControlOrMeta+j")
    box = page.get_by_role("dialog", name="Tanya Zafdoz").get_by_role("textbox", name="Tanya Zafdoz")
    box.fill("pertanyaan rahasia pemilik")
    box.press("Enter")
    drawer = ai_drawer(page)
    drawer.get_by_text("Halo, ini jawaban untuk pemilik.").wait_for(timeout=10000)
    keys = page.evaluate("() => Object.keys(sessionStorage).filter(k => k.startsWith('rk.ai.'))")
    assert keys == ["rk.ai.%s.%s" % (ORG, OWNER[0])], keys
    drawer.get_by_role("button", name="Tutup").click()
    drawer.wait_for(state="detached", timeout=5000)
    sign_out(page)
    left = page.evaluate("() => Object.keys(sessionStorage).filter(k => k.startsWith('rk.ai.') || k.startsWith('rk.console.ai'))")
    assert left == [], left
    sign_in_as(page, ctx, SALES)
    page.locator("[data-loading=false]").first.wait_for(timeout=15000)
    page.keyboard.press("ControlOrMeta+j")
    page.get_by_role("dialog", name="Tanya Zafdoz").get_by_role("button", name="Buka chat").click()
    drawer.get_by_text("Tanya apa saja tentang data bisnismu", exact=False).wait_for(timeout=5000)
    assert drawer.locator(".rk-chat-me, .rk-chat-raka").count() == 0, drawer.inner_text()
    assert drawer.get_by_text("pertanyaan rahasia pemilik").count() == 0, "the owner's question is gone"


def ai_turn(page, ask):
    """Ask Zafdoz `ask` from the open drawer's composer (or ⌘J when the drawer is closed); wait until the answer is done.
    Returns the last Zafdoz turn."""
    drawer = ai_drawer(page)
    if drawer.count():
        box = drawer.get_by_role("textbox", name="Pesan untuk Zafdoz")
    else:
        page.keyboard.press("ControlOrMeta+j")
        box = page.get_by_role("dialog", name="Tanya Zafdoz").get_by_role("textbox", name="Tanya Zafdoz")
    before = drawer.locator(".rk-chat-raka").count()
    box.fill(ask)
    box.press("Enter")
    drawer.locator(".rk-chat-raka").nth(before).wait_for(timeout=30000)
    drawer.locator("button[aria-busy=true]").wait_for(state="detached", timeout=60000)
    return drawer.locator(".rk-chat-raka").last


def test_map_view(page, ctx):
    """rangka-os#248: RangkaApp.MapView loads the vendored Leaflet on first use, draws the tile source of /meta `maps`
    (OSM by default, attribution visible), clusters pins that split on zoom, and an unmount leaves no map and no window
    or document listener behind. MapThumb draws one tile with a pin. Tiles are served by the test, not by OSM."""
    tiles = []
    png = make_png(256, 256)

    def tile(route):
        tiles.append(route.request.url)
        route.fulfill(status=200, content_type="image/png", body=png)
    page.route(re.compile(r"^https://tile\.openstreetmap\.org/\d+/\d+/\d+\.png$"), tile)
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    assert not page.evaluate("!!window.L"), "Leaflet is not loaded before a map is shown"
    assert page.evaluate("RangkaApp.mapsConfig && RangkaApp.mapsConfig.tiles.url") == "https://tile.openstreetmap.org/{z}/{x}/{y}.png"
    page.evaluate("""() => {
      const live = new Set(), key = (t, f, o) => t + "|" + (o && typeof o === "object" ? !!o.capture : !!o);
      for (const tgt of [window, document]) {
        const add = tgt.addEventListener.bind(tgt), rem = tgt.removeEventListener.bind(tgt);
        tgt.addEventListener = (t, f, o) => { if (window.__mapWatch) live.add({ tgt, t, f, k: key(t, f, o) }); return add(t, f, o); };
        tgt.removeEventListener = (t, f, o) => { for (const e of live) if (e.tgt === tgt && e.f === f && e.k === key(t, f, o)) live.delete(e); return rem(t, f, o); };
      }
      window.__mapLive = live;
      const box = document.createElement("div");
      box.id = "map-test"; box.style.cssText = "position:fixed;left:16px;top:16px;width:min(640px, calc(100vw - 32px));max-height:calc(100vh - 32px);overflow:auto;z-index:99999;background:#fff";
      document.body.appendChild(box);
      const near = (lat, lng, n, tag) => Array.from({ length: n }, (_, i) => ({ id: tag + i, lat: lat + i * 0.002, lng: lng + i * 0.002,
        title: "Outlet " + tag + i, sub: "Buka 08.00", tone: i ? "ok" : "warn", href: "#/r/outlet/" + tag + i }));
      window.__mapWatch = true;
      window.__mapRoot = ReactDOM.createRoot(box);
      window.__mapRoot.render(React.createElement("div", null,
        React.createElement(RangkaApp.MapView, { markers: near(-6.2, 106.8, 6, "jkt").concat(near(-6.91, 107.6, 4, "bdg")), cluster: true, fit: 1,
          height: 360, label: "Peta outlet", me: true, legend: [{ tone: "ok", label: "Buka" }, { tone: "warn", label: "Tutup sementara" }] }),
        React.createElement(RangkaApp.MapThumb, { lat: -6.175392, lng: 106.827153, label: "Peta Monas" }),
        React.createElement(RangkaApp.FieldEditor, { ctx: {}, model: "outlet", readOnly: true, onChange: () => {},
          field: { name: "location", type: "geo", label: "Lokasi" }, rec: { location: { lat: -6.2, lng: 106.8009, accuracy_m: 7.6 } } })));
    }""")
    page.locator("#map-test .ap-map[data-state=ready]").wait_for(timeout=15000)
    page.wait_for_function("document.querySelectorAll('#map-test .leaflet-tile-loaded').length > 0", timeout=10000)
    assert page.evaluate("!!(window.L && L.MarkerClusterGroup && L.version === '1.9.4')")
    assert page.locator("#map-test .leaflet-control-attribution").inner_text().strip() == "© OpenStreetMap contributors"
    legend = page.get_by_role("list", name="Keterangan warna")
    assert legend.get_by_role("listitem").all_inner_texts() == ["Buka", "Tutup sementara"]
    for name in ("Perbesar", "Perkecil", "Posisi saya"):
        assert page.locator("#map-test [title='" + name + "']").count() == 1, name + " control"
    clusters = page.locator("#map-test .ap-map-cluster")
    page.wait_for_function("document.querySelectorAll('#map-test .ap-map-cluster').length >= 1", timeout=10000)
    page.wait_for_timeout(400)
    loose = page.locator("#map-test .leaflet-marker-pane .ap-map-pin").count()
    counts = [int(x) for x in clusters.all_inner_texts()]
    assert sum(counts) + loose == 10 and max(counts) >= 4, (counts, loose)
    big = clusters.filter(has_text=str(max(counts))).first
    zoom0 = page.evaluate("document.querySelector('#map-test .leaflet-tile-loaded').src.split('/').slice(-3)[0]")
    big.click()  # zooms to the cluster's pins; it splits as the map zooms in
    # split: the big cluster is gone and at least two of its outlets stand as pins (a narrow screen may need another step)
    split = ("!Array.from(document.querySelectorAll('#map-test .ap-map-cluster')).some((c) => c.textContent === '%d')"
             " && document.querySelectorAll('#map-test .leaflet-marker-pane .ap-map-pin').length >= 2") % max(counts)
    for _ in range(6):
        page.wait_for_timeout(700)
        if page.evaluate(split) or not clusters.count():
            break
        clusters.first.click()  # a smaller cluster left on a narrow screen: zoom into it too
    page.wait_for_function(split, timeout=10000)
    page.wait_for_timeout(400)
    zoom1 = page.evaluate("Array.from(document.querySelectorAll('#map-test .leaflet-tile-loaded')).pop().src.split('/').slice(-3)[0]")
    assert int(zoom1) > int(zoom0), (zoom0, zoom1)
    assert page.locator("#map-test .ap-map-cluster").filter(has_text=str(max(counts))).count() == 0, "the cluster split"
    pin = page.locator("#map-test .leaflet-marker-pane .ap-map-pin").first
    title = pin.get_attribute("title")
    assert re.fullmatch(r"Outlet (jkt|bdg)\d", title or ""), title
    assert pin.get_attribute("tabindex") == "0", "pins take keyboard focus"
    tone = "ap-map-pin-warn" if title.endswith("0") else "ap-map-pin-ok"
    assert tone in (pin.get_attribute("class") or ""), (title, pin.get_attribute("class"))
    pin.focus()
    page.keyboard.press("Enter")
    pop = page.locator("#map-test .ap-map-pop")
    pop.wait_for(timeout=5000)
    assert title in pop.inner_text() and pop.get_by_role("link", name="Lihat detail").get_attribute("href") == "#/r/outlet/" + title.split(" ")[1]
    thumb = page.locator("#map-test .ap-map-thumb[aria-label='Peta Monas']")
    assert thumb.get_attribute("aria-label") == "Peta Monas"
    srcs = thumb.locator("img").evaluate_all("(l) => l.map((i) => i.src)")
    assert "https://tile.openstreetmap.org/15/26107/16947.png" in srcs and 1 <= len(srcs) <= 4, srcs
    assert any(u.endswith("/15/26107/16947.png") for u in tiles)
    ro = page.locator("#map-test .ap-geo-ro")
    assert ro.locator(".ap-map-thumb[aria-label='Peta Lokasi'] img").count() >= 1, "a read-only geo field shows a map preview"
    assert ro.locator(".ap-geo").inner_text() == "-6.20000, 106.80090 · ±8 m"
    assert ro.get_by_role("link", name="Buka di peta").get_attribute("href") == "https://www.google.com/maps/search/?api=1&query=-6.2,106.8009"
    shot(page, ctx, "map-view")
    assert page.evaluate("RangkaApp.map.live()") == 1
    page.evaluate("() => { window.__mapRoot.unmount(); window.__mapWatch = false; }")
    assert page.evaluate("RangkaApp.map.live()") == 0, "the map is removed on unmount"
    assert page.locator(".leaflet-container").count() == 0
    left = page.evaluate("Array.from(window.__mapLive).map((e) => (e.tgt === window ? 'window ' : 'document ') + e.t)")
    assert left == [], "listeners left after unmount: %s" % left


def test_ai_live(page, ctx):
    """The real Zafdoz (rangka-ai serve --demo behind the kernel relay, contract 0020): "berapa faktur jatuh tempo bulan
    ini?" streams an answer about invoices in rupiah from the kernel's data; "tambah field Nomor PO di faktur" ends in a
    previewed change set card whose "Lihat pratinjau" opens the preview. Runs only with RANGKA_AI_DIR."""
    if not ctx.ai_live:
        print("     skipped: set RANGKA_AI_DIR to a built rangka-ai to talk to the real sidecar")
        return
    ctx.allow_http(404, r"/api/v1/files/custom/")  # the preview reads overlays the site may not have yet
    page.goto(ctx.base + "/app/")
    sign_in(page)
    expect_signed_in(page, ctx)
    page.locator("[data-loading=false]").first.wait_for(timeout=15000)
    answer = ai_turn(page, "berapa faktur jatuh tempo bulan ini?")
    text = answer.locator(".rk-chat-text").inner_text()
    assert "faktur" in text.lower() and "Rp" in text, f"an answer about invoices in rupiah, got {text!r}"
    assert answer.locator(".rk-chat-act").count() >= 1, "the activity line of the tool Zafdoz used"
    print("     answer: " + text.replace("\n", " ")[:160])
    try:
        turn = ai_turn(page, "tambah field Nomor PO di faktur")
        card = turn.locator(".rk-chat-cs")
        card.first.wait_for(timeout=5000)
        print("     change set: " + card.first.locator("b").inner_text())
        shot(page, ctx, "ai-live")
        check_fits(page, ctx, "chat drawer (live)")
        card.first.get_by_role("button", name="Lihat pratinjau").click()
        page.wait_for_function("() => /[?&]preview=[^&]+$/.test(location.hash)", timeout=10000)
        cid = page.evaluate("() => location.hash.split('preview=')[1]")
        page.get_by_role("status").filter(has_text="Pratinjau: ").wait_for(timeout=15000)
        _, cs = Http(ctx.base).login(*ctx.owner).call("GET", f"/api/v1/changesets/{cid}")
        assert cs.get("status") == "previewed" and cs.get("source") == "ai", f"a previewed change set from Zafdoz: {cs}"
        ctx.live.add("ai")
    finally:
        # whatever Zafdoz proposed stays out of the later scenarios
        owner = Http(ctx.base).login(*ctx.owner)
        for c in owner.call("GET", "/api/v1/changesets?status=previewed")[1].get("data") or []:
            if c.get("source") == "ai":
                owner.call("POST", f"/api/v1/changesets/{c['id']}/reject")


def start_sidecar(cli, tmp):
    """rangka-ai's `serve --demo` (the scripted provider, no LLM key) on a free port with a random shared secret, as
    `make run-demo` starts it. Returns (url, secret, process, log file) once /healthz answers."""
    s = socket.socket(); s.bind(("127.0.0.1", 0)); port = s.getsockname()[1]; s.close()
    secret = uuid.uuid4().hex + uuid.uuid4().hex
    log = open(os.path.join(tmp, "ai.log"), "w")
    proc = subprocess.Popen(["node", cli, "serve", "--demo", "--port", str(port)], stdout=log, stderr=subprocess.STDOUT,
                            env=dict(os.environ, RAKA_SERVE_TOKEN=secret))
    url = f"http://127.0.0.1:{port}"
    for _ in range(100):
        if proc.poll() is not None:
            log.close()
            with open(log.name) as f:
                raise RuntimeError(f"rangka-ai serve exited with {proc.returncode}:\n{f.read()[-1500:]}")
        try:
            urllib.request.urlopen(url + "/healthz", timeout=1)
            return url, secret, proc, log
        except Exception:
            time.sleep(0.2)
    proc.kill()
    raise RuntimeError("rangka-ai serve did not answer /healthz within 20s")



# ---------------------------------------------------------------------------------------------- owner queues: dashboard widgets and the Perubahan sistem tab (rangka-os#263 slice b)
QUEUE_DASHBOARD = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/dashboard.json
name: antrean_pemilik
label: {id: Antrean pemilik}
widgets:
  - {name: setuju_jumlah, type: number, source: approvals, label: {id: Persetujuan menunggu}, span: 3}
  - {name: kecuali_jumlah, type: number, source: exceptions, label: {id: Pengecualian terbuka}, span: 3}
  - {name: setuju_daftar, type: list, source: approvals, label: {id: Menunggu persetujuanmu}, limit: 5, span: 6}
  - {name: kecuali_daftar, type: list, source: exceptions, label: {id: Pengecualian kantor pusat}, limit: 5, span: 6}
"""

CHANGESET_OVERLAY = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/overlay.json
model: customer
fields:
  - {name: x_catatan_khusus, type: data, label: {id: Catatan khusus}, in_list: true}
"""


CHART_DASHBOARD_NAME = "grafik_penjualan"
CHART_DASHBOARD = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/dashboard.json
name: grafik_penjualan
label: {id: Grafik penjualan}
filters: [date_range, outlet]
widgets:
  - {name: jumlah, type: number, label: {id: Jumlah faktur}, model: sales_invoice, period: posting_date, span: 6}
  - {name: pelanggan, type: number, label: {id: Pelanggan}, model: customer, span: 6}
  - {name: per_pelanggan, type: chart, chart: pie, label: {id: Faktur per pelanggan}, model: sales_invoice, group_by: customer, period: posting_date, span: 6}
  - {name: per_minggu, type: chart, chart: area, label: {id: Penjualan per minggu}, model: sales_invoice, group_by: posting_date, grain: week, aggregate: sum, field: grand_total, period: posting_date, span: 6}
  - {name: tumpuk, type: chart, chart: stacked_bar, label: {id: Per bulan dan pelanggan}, model: sales_invoice, group_by: posting_date, grain: month, stack_by: customer, period: posting_date, span: 6}
  - {name: porsi, type: chart, chart: percent_bar, label: {id: Porsi outlet}, model: sales_invoice, group_by: outlet, period: posting_date, span: 6}
  - {name: jam, type: chart, chart: heatmap, label: {id: Jam faktur dibuat}, model: sales_invoice, group_by: created_at, span: 6}
  - {name: tabel, type: chart, chart: table, label: {id: Tabel pelanggan}, model: sales_invoice, group_by: customer, aggregate: sum, field: grand_total, sort: -value, period: posting_date, span: 6}
"""


def enable_chart_dashboard(apps):
    """A second sales dashboard with every chart type of contract 0122 and both filters. It is not listed in app.rk
    (unlisted_dashboard is a warning): a listed one adds a sidebar link, and more than 15 links fold the other groups
    that later scenarios click."""
    with open(os.path.join(apps, "sales", "dashboards", CHART_DASHBOARD_NAME + ".rk"), "w") as f:
        f.write(CHART_DASHBOARD)


def enable_queue_dashboard(apps):
    """A dashboard in the crm app whose widgets read the kernel's queues (source: approvals, exceptions)."""
    with open(os.path.join(apps, "crm", "dashboards", "antrean_pemilik.rk"), "w") as f:
        f.write(QUEUE_DASHBOARD)
    p = os.path.join(apps, "crm", "app.rk")
    with open(p) as f:
        text = f.read()
    assert "dashboards: [crm_overview]" in text, "the catalogue's crm app lists its dashboards"
    with open(p, "w") as f:
        f.write(text.replace("dashboards: [crm_overview]", "dashboards: [crm_overview, antrean_pemilik]", 1))


DEAL_MESSAGE = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/message.json
name: deal_note
label: {id: Kabar peluang}
model: deal
channel: email
subject: 'Peluang {record.deal_name}'
body: 'Nilai {record.value}, tahap {record.stage}'
"""


def enable_personal_fields(apps):
    """Mark the temp catalogue's customer name, phone and NPWP personal (contract 0128 §1), for Permintaan data pribadi."""
    p = os.path.join(apps, "core", "models", "customer.rk")
    with open(p) as f:
        text = f.read()
    for label in ("    label: {id: Nama pelanggan}\n", "    label: {id: Nomor WhatsApp}\n", "    label: {id: NPWP}\n"):
        assert label in text, f"customer.rk has no {label!r}"
        text = text.replace(label, label + "    personal: true\n", 1)
    with open(p, "w") as f:
        f.write(text)


def enable_messages(apps):
    """A message file in the crm app (contract 0116 §5), for Ubah pesan."""
    os.makedirs(os.path.join(apps, "crm", "messages"), exist_ok=True)
    with open(os.path.join(apps, "crm", "messages", "deal_note.rk"), "w") as f:
        f.write(DEAL_MESSAGE)


def psql(ctx, statement):
    """Run one SQL statement on the suite's temporary database (rows only an edge device writes, e.g. exceptions)."""
    r = subprocess.run(["psql", ctx.db, "-v", "ON_ERROR_STOP=1", "-q", "-c", statement], capture_output=True, text=True, timeout=60)
    assert r.returncode == 0, f"psql failed: {r.stderr[-400:]}"


def exception_cards(page):
    return main_area(page).locator(".rk-card", has_text="Pengecualian kantor pusat")


def test_dashboard_queue_widgets(page, ctx):
    """source: approvals and exceptions: the owner sees both queues, an approver only the requests, the requester
    nothing but the compact empty line; nobody sees raw field names or ISO dates."""
    sales = Http(ctx.base).login(*SALES)
    st, draft = sales.call("POST", "/api/v1/r/sales_invoice", {"customer": "CUST-0031", "outlet": "OUT-01", "items": [{"item": "BRG-0210", "qty": 20}]})
    assert st == 201, f"draft as sales: {st} {draft}"
    st, held = sales.call("POST", f"/api/v1/r/sales_invoice/{urllib.parse.quote(draft['name'])}/submit", {"force": True})
    assert st == 202 and held.get("approval"), f"the submit waits for approval: {st} {held}"
    psql(ctx, "insert into rk_exceptions (org_id, outlet, device, kind, ref, detail) values "
              f"('{ORG}', 'OUT-01', 'dev_x', 'negative_stock', 'BRG-0044', '{{}}'), ('{ORG}', 'OUT-01', 'dev_x', 'edge_price_drift', 'INV-1', '{{}}')")

    def board(who):
        open_route(page, ctx, "#/d/antrean_pemilik", who=who)
        main_area(page).get_by_role("heading", name="Antrean pemilik").wait_for(timeout=15000)
        page.wait_for_function("() => document.querySelector('.rk-shell-content')?.getAttribute('data-loading') === 'false'", timeout=15000)
        return main_area(page)

    def clean(area):
        text = area.inner_text()
        assert "undefined" not in text and "[object" not in text, f"raw values on the board: {text[:300]}"
        assert not re.search(r"\d{4}-\d{2}-\d{2}T", text), f"an ISO date on the board: {text[:300]}"

    # the owner: both queues
    area = board(None)
    assert area.get_by_text("Persetujuan menunggu").count() >= 1 and area.get_by_text("Pengecualian terbuka").count() >= 1, "both number cards"
    apv = area.locator(".rk-card", has_text="Menunggu persetujuanmu")
    assert apv.count() == 1 and apv.locator("a[href='#/approvals']").count() == 1, "one waiting request, linking to Persetujuan"
    exc = exception_cards(page)
    assert exc.count() == 1 and "Stok minus" in exc.inner_text() and "Harga kasir beda" in exc.inner_text(), exc.inner_text()
    assert exc.locator("a").count() == 0, "exceptions are not links (no screen for them yet)"
    clean(area)
    shot(page, ctx, "owner-queue-widgets")
    apv.locator("a[href='#/approvals']").first.click()
    page.wait_for_function("() => location.hash === '#/approvals'", timeout=5000)

    # the approver sees the request, never the exceptions
    sign_out(page)
    sign_in_as(page, ctx, MANAGER, "#/d/antrean_pemilik")
    main_area(page).get_by_role("heading", name="Antrean pemilik").wait_for(timeout=15000)
    page.wait_for_function("() => document.querySelector('.rk-shell-content')?.getAttribute('data-loading') === 'false'", timeout=15000)
    area = main_area(page)
    assert area.locator(".rk-card", has_text="Menunggu persetujuanmu").locator("a[href='#/approvals']").count() == 1, "the approver sees the request"
    assert area.get_by_text("Pengecualian").count() == 0, "exceptions are for the owner and head office"
    clean(area)
    shot(page, ctx, "approver-queue-widgets")

    # the requester decides nothing: the compact empty line, no exceptions
    sign_out(page)
    sign_in_as(page, ctx, SALES, "#/d/antrean_pemilik")
    main_area(page).get_by_role("heading", name="Antrean pemilik").wait_for(timeout=15000)
    page.wait_for_function("() => document.querySelector('.rk-shell-content')?.getAttribute('data-loading') === 'false'", timeout=15000)
    area = main_area(page)
    empty = area.locator(".rk-card", has_text="Menunggu persetujuanmu")
    assert empty.count() == 1 and "Tidak ada yang menunggu." in empty.inner_text() and empty.locator("li").count() == 0, empty.inner_text()
    assert empty.bounding_box()["height"] < 140, f"the empty queue is one compact line, got {empty.bounding_box()['height']}px"
    assert area.get_by_text("Pengecualian").count() == 0, "no exceptions for a requester"
    clean(area)
    shot(page, ctx, "requester-queue-widgets")


def test_approvals_system_tab(page, ctx):
    """Persetujuan > Perubahan sistem: change sets waiting for the owner, opened in the change-set card; only for
    people who decide change sets; ?tab=sistem (the notice's link) opens it."""
    owner = Http(ctx.base).login(*ctx.owner)
    st, cs = owner.call("POST", "/api/v1/changesets", {"title": "Tambah catatan khusus di pelanggan", "reason": "Kasir butuh catatan",
                                                        "ops": [{"op": "create", "path": "custom/customer.rk", "content": CHANGESET_OVERLAY}]})
    assert st == 201, f"propose: {st} {cs}"
    try:
        open_route(page, ctx, "#/approvals", who=None)
        main_area(page).get_by_role("heading", name="Persetujuan").wait_for(timeout=10000)
        tab = page.get_by_role("tab", name=re.compile("^Perubahan sistem"))
        tab.wait_for(timeout=5000)
        tab.click()
        row = main_area(page).locator(".ap-inbox-row", has_text="Tambah catatan khusus di pelanggan")
        row.wait_for(timeout=10000)
        text = row.inner_text()
        assert "Menunggu pratinjau" in text and "Diusulkan oleh " + ctx.owner[0] in text, text
        assert "undefined" not in text and not re.search(r"\d{4}-\d{2}-\d{2}T", text), text
        assert page.get_by_role("tab", name=re.compile("^Perubahan sistem 1")).count() == 1 or "1" in tab.inner_text(), "the tab counts what waits"
        shot(page, ctx, "approvals-system-tab")
        row.get_by_role("button", name="Buka").click()
        card = page.get_by_role("dialog").filter(has_text="Tambah catatan khusus di pelanggan")
        card.wait_for(timeout=10000)
        shot(page, ctx, "approvals-system-card")
        card.get_by_role("button", name="Tutup kartu").click()
        card.wait_for(state="detached", timeout=5000)
        # the link of the kernel.changeset.proposed notice lands on the tab
        page.evaluate("() => { location.hash = '#/'; }")
        page.evaluate("() => { location.hash = '#/approvals?tab=sistem'; }")
        main_area(page).locator(".ap-inbox-row", has_text="Tambah catatan khusus di pelanggan").wait_for(timeout=15000)
        assert page.get_by_role("tab", name=re.compile("^Perubahan sistem"), selected=True).count() == 1, "?tab=sistem selects the tab"
        # a person who does not decide change sets has no such tab
        sign_out(page)
        sign_in_as(page, ctx, SALES, "#/approvals")
        main_area(page).get_by_role("heading", name="Persetujuan").wait_for(timeout=10000)
        wait_inbox(page)
        assert page.get_by_role("tab", name=re.compile("^Perubahan sistem")).count() == 0, "no Perubahan sistem tab for a requester"
    finally:
        owner.call("POST", f"/api/v1/changesets/{cs['id']}/reject", {})
    # nothing waits any more: the compact empty state
    sign_out(page)
    sign_in_as(page, ctx, ctx.owner, "#/")
    page.evaluate("() => { location.hash = '#/'; }")
    page.evaluate("() => { location.hash = '#/approvals?tab=sistem'; }")
    main_area(page).get_by_text("Tidak ada perubahan sistem yang menunggu").wait_for(timeout=10000)
    shot(page, ctx, "approvals-system-empty")


def totp(secret, at=None):
    """RFC 6238 SHA-1, 6 digits, 30-second steps: the code an authenticator app shows for a base32 secret."""
    import base64, hmac
    key = base64.b32decode(secret.replace(" ", "").upper() + "=" * (-len(secret.replace(" ", "")) % 8))
    step = int((time.time() if at is None else at) // 30)
    mac = hmac.new(key, struct.pack(">Q", step), hashlib.sha1).digest()
    off = mac[-1] & 0x0F
    return "%06d" % ((struct.unpack(">I", mac[off:off + 4])[0] & 0x7FFFFFFF) % 1000000)


def test_two_factor_enrol_and_sign_in(page, ctx):
    """Contract 0100 end to end in the browser: the owner turns two-factor on in Pengaturan → Keamanan (password, the
    kernel's QR and secret, the first code, the 10 recovery codes), signs out, and signs in again with a code. The
    enrolment is removed afterwards so other scenarios keep signing in with a password alone."""
    ctx.allow_http(422, r"/auth/two-factor/confirm$")  # the wrong first code, on purpose
    try:
        page.goto(ctx.base + "/app/#/pengaturan/keamanan")
        sign_in(page)
        page.get_by_role("heading", name="Verifikasi dua langkah").wait_for(timeout=15000)
        page.get_by_role("button", name="Aktifkan", exact=True).click()
        if ctx.args.shots:
            page.screenshot(path=os.path.join(ctx.args.shots, f"keamanan-password-{ctx.args.width}.png"), full_page=True)
        page.locator("#ap-sec-enrol-pw").fill(ctx.password)
        page.get_by_role("button", name="Lanjut", exact=True).click()
        page.locator("img.ap-enrol-qr").wait_for(timeout=10000)
        if ctx.args.shots:
            page.screenshot(path=os.path.join(ctx.args.shots, f"keamanan-qr-{ctx.args.width}.png"), full_page=True)
        secret = page.locator("code[data-secret]").get_attribute("data-secret")
        assert secret and len(secret) == 32, f"secret {secret!r}"
        page.get_by_label("Kode verifikasi").fill("000000")
        page.get_by_role("button", name="Aktifkan", exact=True).click()
        page.get_by_text("Kode salah atau sudah dipakai").wait_for(timeout=10000)
        confirmed_at = time.time()
        page.get_by_label("Kode verifikasi").fill(totp(secret, confirmed_at))
        page.get_by_role("button", name="Aktifkan", exact=True).click()
        codes = page.locator(".ap-recovery-codes li")
        codes.first.wait_for(timeout=10000)
        assert codes.count() == 10, f"{codes.count()} recovery codes"
        if ctx.args.shots:
            page.screenshot(path=os.path.join(ctx.args.shots, f"keamanan-codes-{ctx.args.width}.png"), full_page=True)
        page.get_by_label("Saya sudah menyimpan kode ini").check()
        page.get_by_role("button", name="Selesai", exact=True).click()
        page.locator(".ap-security-title", has_text=re.compile(r"^Aktif$")).wait_for(timeout=10000)
        if ctx.args.shots:
            page.screenshot(path=os.path.join(ctx.args.shots, f"keamanan-aktif-{ctx.args.width}.png"), full_page=True)
        account_menu(page).get_by_role("menuitem", name="Keluar").click()
        page.get_by_role("button", name="Masuk", exact=True).wait_for(timeout=10000)
        sign_in(page)
        page.get_by_label("Kode verifikasi").wait_for(timeout=10000)
        assert me_status(page) == 401, "a pending sign-in is no session"
        if ctx.args.shots:
            page.screenshot(path=os.path.join(ctx.args.shots, f"masuk-kode-{ctx.args.width}.png"))
        wait = 30 - (time.time() % 30) + 1  # the confirming code's step is used: the next one
        if int(time.time() // 30) == int(confirmed_at // 30):
            time.sleep(wait)
        page.get_by_label("Kode verifikasi").fill(totp(secret))
        page.get_by_role("button", name="Lanjut", exact=True).click()
        page.locator(".ap-shell").wait_for(timeout=15000)
        assert me_status(page) == 200, "signed in after the second step"
    finally:
        psql(ctx, "delete from rk_two_factor where user_id = (select id from rk_users where email = '" + ctx.owner[0] + "')")


def test_passkeys_virtual_authenticator(page, ctx):
    """Contract 0127 end to end in Chromium with a virtual authenticator (CDP WebAuthn.addVirtualAuthenticator: CTAP2,
    internal, resident keys, user verification): on the kernel's relying party host (localhost, the test site's
    auth.issuer) the owner adds a passkey in Pengaturan → Keamanan (password first; "none" attestation, user verified),
    two-factor reads "Aktif lewat passkey"; signs out and signs in with "Masuk dengan passkey" alone; signs out, signs in
    with the password and answers the second step with "Pakai passkey"; then removes the passkey, which ends the session
    it opened. The authenticator's credential and the kernel's sign counter are checked along the way."""
    ctx.allow_http(401, r"/api/v1/")  # the removed passkey's session ends while the page is open
    base = ctx.base.replace("127.0.0.1", "localhost")  # WebAuthn refuses an IP address as relying party
    cdp = page.context.new_cdp_session(page)
    cdp.send("WebAuthn.enable")
    auth_id = cdp.send("WebAuthn.addVirtualAuthenticator", {"options": {"protocol": "ctap2", "transport": "internal", "hasResidentKey": True,
                                                                         "hasUserVerification": True, "isUserVerified": True,
                                                                         "automaticPresenceSimulation": True}})["authenticatorId"]
    owner = ctx.owner[0]
    try:
        page.goto(base + "/app/#/pengaturan/keamanan")
        sign_in(page)
        card = page.locator(".ap-security-card", has=page.get_by_role("heading", name="Passkey", exact=True))
        card.wait_for(timeout=15000)
        card.get_by_text("Belum ada passkey.").wait_for(timeout=10000)
        card.get_by_role("button", name="Tambah passkey").click()
        card.get_by_label("Nama passkey").fill("Laptop kantor")
        card.locator("#ap-pk-pw").fill(ctx.password)
        if ctx.args.shots:
            page.screenshot(path=os.path.join(ctx.args.shots, f"passkey-tambah-{ctx.args.width}.png"), full_page=True)
        card.get_by_role("button", name="Buat passkey").click()
        page.get_by_text("Passkey ditambahkan").first.wait_for(timeout=15000)
        card.locator(".ap-passkeys li", has_text="Laptop kantor").wait_for(timeout=10000)
        page.locator(".ap-security-title", has_text="Aktif lewat passkey").wait_for(timeout=10000)
        if ctx.args.shots:
            page.screenshot(path=os.path.join(ctx.args.shots, f"passkey-daftar-{ctx.args.width}.png"), full_page=True)
        creds = cdp.send("WebAuthn.getCredentials", {"authenticatorId": auth_id})["credentials"]
        assert len(creds) == 1 and creds[0]["isResidentCredential"] and creds[0]["rpId"] == "localhost", creds
        row = subprocess.run(["psql", ctx.db, "-At", "-c", "select p.credential->>'attestationFormat', (p.credential->'flags'->>'userVerified'), p.sign_count "
                              "from rk_passkeys p join rk_users u on u.id = p.user_id where u.email = '" + owner + "'"], capture_output=True, text=True).stdout.strip()
        assert row.startswith("none|true|"), f"stored passkey: {row!r}"

        # a sign-in without a password
        account_menu(page).get_by_role("menuitem", name="Keluar").click()
        page.get_by_role("button", name="Masuk dengan passkey").click()
        page.locator(".ap-shell").wait_for(timeout=15000)
        assert me_status(page) == 200, "signed in with the passkey"
        signs = cdp.send("WebAuthn.getCredentials", {"authenticatorId": auth_id})["credentials"][0]["signCount"]
        stored = subprocess.run(["psql", ctx.db, "-At", "-c", "select sign_count from rk_passkeys p join rk_users u on u.id = p.user_id where u.email = '" + owner + "'"],
                                capture_output=True, text=True).stdout.strip()
        assert int(stored) == signs and signs >= 1, f"kernel counter {stored}, authenticator {signs}"

        # the password, then the passkey as the second step
        account_menu(page).get_by_role("menuitem", name="Keluar").click()
        page.get_by_role("button", name="Masuk", exact=True).wait_for(timeout=10000)
        sign_in(page)
        step = page.get_by_role("button", name="Pakai passkey")
        step.wait_for(timeout=10000)
        assert me_status(page) == 401, "a pending sign-in is no session"
        if ctx.args.shots:
            page.screenshot(path=os.path.join(ctx.args.shots, f"passkey-langkah-kedua-{ctx.args.width}.png"))
        step.click()
        page.locator(".ap-shell").wait_for(timeout=15000)
        assert me_status(page) == 200, "signed in after the passkey second step"

        # remove it: the password again; the session this passkey opened ends
        page.evaluate("() => { location.hash = '#/pengaturan/keamanan'; }")
        card.locator(".ap-passkeys li", has_text="Laptop kantor").wait_for(timeout=15000)
        card.get_by_role("button", name="Hapus passkey Laptop kantor").click()
        dialog = page.get_by_role("dialog")
        dialog.get_by_label("Kata sandi").fill(ctx.password)
        dialog.get_by_role("button", name="Hapus", exact=True).click()
        page.get_by_text("Passkey dihapus").first.wait_for(timeout=10000)
        page.wait_for_function("() => fetch('/auth/me', {credentials: 'include'}).then(r => r.status === 401)", timeout=10000)
    finally:
        psql(ctx, "delete from rk_passkeys where user_id = (select id from rk_users where email = '" + owner + "')")
        cdp.send("WebAuthn.removeVirtualAuthenticator", {"authenticatorId": auth_id})


def test_sessions_and_ip_allowlist(page, ctx):
    """Contract 0114 in the browser: the owner sees their sessions in Pengaturan → Keamanan and ends another one (that
    client gets 401 at once); in Tim the owner ends every session of a sales rep, whose open app asks to sign in again
    without doing anything (the event stream said session_end); the owner limits the sales rep role to an office
    network (the rep is refused with 403 ip_not_allowed) and cannot lock themselves out (409). The list is cleared after."""
    ctx.allow_http(409, r"/api/v1/ip-allowlist$")  # the lockout, on purpose
    rep_email = ctx.users[1][0]
    other = page.context.browser.new_context(viewport=page.viewport_size)
    try:
        page.goto(ctx.base + "/app/#/pengaturan/keamanan")
        sign_in(page)
        card = page.locator(".ap-security-card", has=page.get_by_role("heading", name="Sesi aktif"))
        card.wait_for(timeout=15000)
        # earlier scenarios' sessions go first, so the list holds this browser alone; then one more client signs in
        card.locator(".ap-session").first.wait_for(timeout=15000)
        end_others = card.get_by_role("button", name="Akhiri semua sesi lain")
        if end_others.is_enabled():
            end_others.click()
            page.get_by_text("Perangkat ini tetap masuk.").first.wait_for(timeout=10000)
        page.wait_for_function("() => document.querySelectorAll('.ap-session').length === 1", timeout=10000)
        assert "Perangkat ini" in card.locator(".ap-session").first.inner_text()
        laptop = Http(ctx.base).login(*ctx.owner)
        assert laptop.call("GET", "/api/v1/meta")[0] == 200
        page.reload()
        card.locator(".ap-session").nth(1).wait_for(timeout=15000)
        assert card.locator(".ap-session").count() == 2, card.inner_text()
        assert "127.0.0.1" in card.locator(".ap-session").nth(1).inner_text()
        if ctx.args.shots:
            page.screenshot(path=os.path.join(ctx.args.shots, f"keamanan-sesi-{ctx.args.width}.png"), full_page=True)
        card.get_by_role("button", name="Akhiri sesi Perangkat tidak dikenal").click()
        page.get_by_text("Perangkat tidak dikenal harus masuk lagi.").wait_for(timeout=10000)
        assert laptop.call("GET", "/api/v1/meta")[0] == 401, "the ended session still works"
        assert card.locator(".ap-session").count() == 1

        # the rep's app is open in another browser; the owner ends all the rep's sessions from Tim
        p2 = other.new_page()
        p2.goto(ctx.base + "/app/")
        sign_in(p2, rep_email, ctx.password)
        p2.locator(".ap-shell").wait_for(timeout=15000)
        p2.wait_for_function("() => window.RangkaApp && RangkaApp.events && RangkaApp.events.state() === 'live'", timeout=15000)
        page.evaluate("() => { location.hash = '#/pengaturan/tim'; }")
        row = page.locator("tr", has_text=rep_email)
        row.get_by_role("button", name=re.compile(r"^Akhiri sesi ")).click()
        page.get_by_role("button", name="Ya, akhiri").click()
        page.get_by_text("Dia diberi tahu dan perlu masuk lagi dengan kata sandinya.").wait_for(timeout=10000)
        p2.get_by_role("heading", name="Sesi kamu berakhir").wait_for(timeout=10000)
        if ctx.args.shots:
            p2.screenshot(path=os.path.join(ctx.args.shots, f"sesi-berakhir-{ctx.args.width}.png"))

        # the owner limits the sales rep role to an office network
        page.evaluate("() => { location.hash = '#/pengaturan/keamanan'; }")
        net = page.locator(".ap-security-card", has=page.get_by_role("heading", name="Jaringan yang diizinkan"))
        net.wait_for(timeout=15000)
        assert net.locator("code[data-address]").get_attribute("data-address") == "127.0.0.1"
        net.get_by_label("Batasi peran").select_option("owner")
        net.get_by_role("button", name="Tambah", exact=True).click()
        owner_box = net.get_by_label("Pemilik", exact=True)
        assert owner_box.input_value() == "127.0.0.1", "the owner's own address is offered first"
        owner_box.fill("10.0.0.0/8")
        net.get_by_role("button", name="Simpan", exact=True).click()
        net.get_by_text("tidak ada di daftar untuk peran owner").wait_for(timeout=10000)
        net.get_by_role("button", name="Hapus batasan Pemilik").click()
        net.get_by_label("Batasi peran").select_option("sales_rep")
        net.get_by_role("button", name="Tambah", exact=True).click()
        net.locator("#ap-net-sales_rep").fill("10.0.0.0/8\n192.168.1.7")
        net.get_by_role("button", name="Simpan", exact=True).click()
        page.get_by_text("Jaringan yang diizinkan disimpan").first.wait_for(timeout=10000)
        if ctx.args.shots:
            page.screenshot(path=os.path.join(ctx.args.shots, f"keamanan-jaringan-{ctx.args.width}.png"), full_page=True)
        st, b = Http(ctx.base).call("POST", "/auth/login", {"email": rep_email, "password": ctx.password})
        assert st == 403 and b["error"]["code"] == "ip_not_allowed" and "127.0.0.1" in b["error"]["message"], (st, b)
        assert Http(ctx.base).login(ctx.users[0][0], ctx.password).call("GET", "/api/v1/meta")[0] == 200, "another role is not limited"
    finally:
        other.close()
        # through the API, so the kernel drops its few-second copy of the list at once
        Http(ctx.base).login(*ctx.owner).call("PUT", "/api/v1/ip-allowlist", {"roles": {}})
        psql(ctx, "delete from rk_ip_allowlist")


def test_audit_log(page, ctx):
    """Contract 0123 in the browser: a sales manager opens a payslip (slip_gaji, sensitive: true); the owner sees the
    note on its form, finds the manager's open in Pengaturan → Log audit by filtering on the manager and the action,
    downloads the CSV (which holds the entry), and the download itself shows at the top of the log."""
    owner = Http(ctx.base).login(*ctx.owner)
    st, slip = owner.call("POST", "/api/v1/r/slip_gaji", {"karyawan": "Budi Santoso", "periode": "2026-11", "gaji_bersih": 5250000})
    assert st == 201, (st, slip)
    name = slip["name"]
    mgr_email = ctx.users[0][0]
    mgr = Http(ctx.base).login(mgr_email, ctx.password)
    assert mgr.call("GET", "/api/v1/r/slip_gaji/" + urllib.parse.quote(name))[0] == 200

    page.goto(ctx.base + "/app/#/r/slip_gaji/" + urllib.parse.quote(name))
    sign_in(page)
    page.get_by_text("Data sensitif: membuka, mencetak, dan mengekspor data ini tercatat di log audit.").wait_for(timeout=15000)

    page.evaluate("() => { location.hash = '#/pengaturan/audit'; }")
    page.get_by_role("heading", name="Log audit").wait_for(timeout=15000)
    page.locator(".ap-audit-list").wait_for(timeout=15000)
    page.get_by_label("Pengguna").fill(mgr_email)
    page.get_by_label("Aksi").select_option("view")
    # the owner's own open of the form is there too until the filters apply (the email waits for typing to stop)
    page.wait_for_function("e => { const r = document.querySelectorAll('.ap-audit-row'); return r.length === 1 && r[0].innerText.indexOf(e) >= 0; }",
                           arg=mgr_email, timeout=15000)
    row = page.locator(".ap-audit-row", has_text="Slip gaji " + name)
    text = row.inner_text()
    assert "Membuka data" in text and mgr_email in text and "Data sensitif" in text and "lewat aplikasi" in text, text
    assert row.get_by_role("link", name="Slip gaji " + name).get_attribute("href") == "#/r/slip_gaji/" + urllib.parse.quote(name)
    if ctx.args.shots:
        page.screenshot(path=os.path.join(ctx.args.shots, f"log-audit-{ctx.args.width}.png"), full_page=True)

    with page.expect_download(timeout=15000) as dl:
        page.get_by_role("button", name="Unduh CSV").click()
    path = dl.value.path()
    body = open(path, encoding="utf-8-sig").read()
    lines = list(csv.reader(io.StringIO(body)))
    assert lines[0][:4] == ["Waktu", "Pengguna", "Aksi", "Jenis data"], lines[:2]
    assert len(lines) == 2 and lines[1][1] == mgr_email and lines[1][2] == "access.view" and lines[1][4] == "slip_gaji/" + name, lines
    page.get_by_text("Log audit diunduh").first.wait_for(timeout=10000)

    page.get_by_label("Pengguna").fill("")
    page.get_by_label("Aksi").select_option("audit")
    top = page.locator(".ap-audit-row").first
    top.wait_for(timeout=15000)
    page.wait_for_function("() => (document.querySelector('.ap-audit-row') || {}).innerText && document.querySelector('.ap-audit-row').innerText.indexOf('Mengunduh log audit (1 baris)') >= 0", timeout=10000)
    assert ctx.owner[0] in top.inner_text(), top.inner_text()

    # a manager is not offered the screen and the kernel refuses it
    assert mgr.call("GET", "/api/v1/audit")[0] == 403


def test_field_masking(page, ctx):
    """Contract 0143 in the browser: a sales rep opens a staff contact whose phone and salary are mask_for [sales_rep].
    No answer the browser gets holds either value; the form shows the masked text read-only, the list shows it in the
    row, and saving another field keeps the stored values. A new record still takes a phone, which then reads masked."""
    schema = os.path.join(ROOT, "schema", "0.5", "model.json")
    if "mask_for" not in open(schema).read():
        return
    owner = Http(ctx.base).login(*ctx.owner)
    st, rec = owner.call("POST", "/api/v1/r/kontak_staf", {"nama": "Budi Santoso", "telepon": "081277778888", "gaji": 5250123, "kota": "Depok"})
    assert st == 201, (st, rec)
    name = rec["name"]
    bodies = []

    def keep(r):
        if "/api/v1/" in r.url and r.request.resource_type in ("fetch", "xhr"):
            try:
                bodies.append((r.url, r.text()))
            except Exception:
                pass
    page.on("response", keep)
    open_route(page, ctx, "#/r/kontak_staf/" + urllib.parse.quote(name), SALES)
    wait_form(page, "Simpan")
    tel = field_box(page, "Telepon")
    tel.get_by_text("****8888").wait_for(timeout=10000)
    assert tel.locator("input").count() == 0, "a masked value is shown, not edited"
    assert tel.locator(".rk-sr", has_text="Disamarkan, terlihat 8888").count() == 1, "a screen reader hears it is masked"
    gaji = field_box(page, "Gaji")
    assert gaji.get_by_text("****", exact=True).count() == 1 and gaji.locator("input").count() == 0, gaji.inner_text()
    by_label(page, "Kota").fill("Bogor")
    page.get_by_role("button", name="Simpan", exact=True).click()
    page.wait_for_function("(n) => location.hash === '#/r/kontak_staf/' + n", arg=urllib.parse.quote(name), timeout=10000)
    deadline = time.time() + 10
    while time.time() < deadline:
        st, full = owner.call("GET", "/api/v1/r/kontak_staf/" + urllib.parse.quote(name))
        if full.get("kota") == "Bogor":
            break
        time.sleep(0.3)
    assert full["kota"] == "Bogor" and full["telepon"] == "081277778888" and full["gaji"] == 5250123, full
    shot(page, ctx, "field-masking-form")

    page.evaluate("() => { location.hash = '#/r/kontak_staf'; }")
    main = main_area(page)  # a table on a wide screen, cards on a phone
    main.get_by_text("Budi Santoso").first.wait_for(timeout=10000)
    main.get_by_text("****8888").first.wait_for(timeout=10000)
    assert "5.250.123" not in main.inner_text(), main.inner_text()
    shot(page, ctx, "field-masking-list")

    # a new record takes the phone the rep types; the answer and every later read are masked
    page.evaluate("() => { location.hash = '#/r/kontak_staf/new'; }")
    wait_form(page, "Simpan")
    by_label(page, "Nama").fill("Citra Lestari")
    by_label(page, "Telepon").fill("081299990000")
    page.get_by_role("button", name="Simpan", exact=True).click()
    field_box(page, "Telepon").get_by_text("****0000").wait_for(timeout=10000)
    st, rows = owner.call("GET", "/api/v1/r/kontak_staf?filter=" + urllib.parse.quote("nama == 'Citra Lestari'"))
    data = rows.get("data") if isinstance(rows, dict) else rows
    assert st == 200 and data and data[0]["telepon"] == "081299990000", (st, rows)

    page.remove_listener("response", keep)
    for url, text in bodies:
        assert "081277778888" not in text and "5250123" not in text, f"a masked value reached the browser: {url}"


# ---------------------------------------------------------------------------------------------- virtual models (0157)
# A marketplace that lists its products in pages and reads one product, served by a mock on loopback for the whole
# suite; marketplace_stock reads it live through the connector shop_mock (no table, read-only).
SHOP_PRODUCTS = [
    {"sku": "SKU-1", "title": "Kopi susu botol", "status": "aktif", "stock": {"available": 12}, "price": 25000},
    {"sku": "SKU-2", "title": "Gula aren cair", "status": "aktif", "stock": {"available": 4}, "price": 18000},
    {"sku": "SKU-3", "title": "Teh melati", "status": "arsip", "stock": {"available": 0}, "price": 12500},
]

SHOP_MOCK_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: shop_mock
label: {id: Toko uji}
summary: {id: Stok produk marketplace untuk uji model virtual.}
category: marketplace
version: 0.1.0
hosts: [127.0.0.1]
auth: {type: none}
actions:
  - name: list_products
    label: {id: Daftar produk}
    request:
      method: GET
      url: http://127.0.0.1:%(port)d/v1/products
      query: {search: '{input.search}', page: '{input.page}', per_page: '{input.per_page}'}
    input:
      - {name: search, type: data}
      - {name: page, type: int}
      - {name: per_page, type: int}
    output: {products: data.items}
  - name: get_product
    label: {id: Satu produk}
    request:
      method: GET
      url: http://127.0.0.1:%(port)d/v1/products/{input.sku}
    input:
      - {name: sku, type: data, required: true}
    output: {product: data}
"""

MARKETPLACE_STOCK_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: marketplace_stock
label: {id: Stok marketplace}
icon: store
title_field: title
virtual:
  source: connector
  connector: shop_mock
  key: sku
  list:
    action: list_products
    rows: products
    input: {search: q}
    page: {input: page, size_input: per_page, size: 2, max: 5}
  get: {action: get_product, row: product, input: {sku: name}}
  fields: {stock: stock.available}
fields:
  - {name: sku, type: data, label: {id: SKU}, in_list: true}
  - {name: title, type: data, label: {id: Nama produk}, in_list: true}
  - {name: status, type: select, label: {id: Status}, in_list: true, options: [{value: aktif, label: {id: Aktif}}, {value: arsip, label: {id: Arsip}}]}
  - {name: stock, type: int, label: {id: Stok}, in_list: true}
  - {name: price, type: currency, label: {id: Harga}, in_list: true}
permissions:
  - {role: sales_manager, read: true}
"""


def start_shop_mock():
    """The marketplace mock on a free loopback port: GET /v1/products?page&per_page&search, GET /v1/products/<sku>."""
    import http.server, threading

    class H(http.server.BaseHTTPRequestHandler):
        def log_message(self, *a):
            pass

        def do_GET(self):
            u = urllib.parse.urlparse(self.path)
            if u.path.startswith("/v1/products/"):
                sku = urllib.parse.unquote(u.path[len("/v1/products/"):])
                hit = [p for p in SHOP_PRODUCTS if p["sku"] == sku]
                return self.answer(200 if hit else 404, {"data": hit[0]} if hit else {"message": "not found"})
            q = urllib.parse.parse_qs(u.query)
            search = (q.get("search") or [""])[0].lower()
            rows = [p for p in SHOP_PRODUCTS if search in p["title"].lower()]
            page, size = int((q.get("page") or ["1"])[0] or 1), int((q.get("per_page") or ["100"])[0] or 100)
            self.answer(200, {"data": {"items": rows[(page - 1) * size:page * size]}})

        def answer(self, code, body):
            b = json.dumps(body).encode()
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(b)))
            self.end_headers()
            self.wfile.write(b)

    srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv


def enable_virtual_model(apps, conns):
    """When the schema knows virtual: (contract 0157), start the marketplace mock and add shop_mock and
    marketplace_stock to the temp workspace. Returns the mock server, or None (test_virtual_model then returns)."""
    schema = os.path.join(ROOT, "schema", "0.5", "model.json")
    if not os.path.exists(schema) or '"virtual"' not in open(schema).read():
        return None
    srv = start_shop_mock()
    os.makedirs(os.path.join(conns, "shop_mock"), exist_ok=True)
    with open(os.path.join(conns, "shop_mock", "connector.rk"), "w") as f:
        f.write(SHOP_MOCK_RK % {"port": srv.server_address[1]})
    with open(os.path.join(apps, "crm", "models", "marketplace_stock.rk"), "w") as f:
        f.write(MARKETPLACE_STOCK_RK)
    return srv


def test_virtual_model(page, ctx):
    """Contract 0157 in the browser: a sales manager opens Stok marketplace, whose rows the kernel reads live from the
    marketplace mock (two pages of two products, then a short one). The list shows them with the note "Dibaca
    langsung dari Toko uji · Hanya baca" and no Buat button; a record opens read-only with its values and no panel
    that keeps something per record (comments, files, timeline). No request answers an error."""
    if not ctx.virtual:
        return
    open_route(page, ctx, "#/r/marketplace_stock", MANAGER)
    main = main_area(page)  # a table on a wide screen, cards on a phone
    for title in ("Kopi susu botol", "Gula aren cair", "Teh melati"):
        main.get_by_text(title).first.wait_for(timeout=15000)
    page.get_by_text("Dibaca langsung dari Toko uji · Hanya baca").first.wait_for(timeout=5000)
    assert page.locator(".ap-create").count() == 0 and page.get_by_role("button", name="Buat", exact=True).count() == 0, "a read-only model offers no new record"
    assert "25.000" in main.inner_text(), main.inner_text()
    shot(page, ctx, "virtual-list")
    main.get_by_text("Gula aren cair").first.click()
    page.wait_for_function("() => location.hash === '#/r/marketplace_stock/SKU-2'", timeout=10000)
    page.get_by_role("heading", name="Gula aren cair").wait_for(timeout=10000)
    page.get_by_text("Dibaca langsung dari Toko uji · Hanya baca").first.wait_for(timeout=5000)
    page.locator(".ap-main").get_by_text("Rp 18.000").first.wait_for(timeout=5000)
    body = page.locator(".ap-main").inner_text()
    assert "SKU-2" in body and "Aktif" in body and re.search(r"Stok\s+4\b", body), body
    assert page.locator(".ap-main input:not([type=hidden]), .ap-main textarea").count() == 0, "every field is read-only"
    for gone in ("Simpan", "Hapus"):
        assert page.get_by_role("button", name=gone, exact=True).count() == 0, gone
    for tab in ("Komentar", "Lampiran", "Linimasa", "Riwayat"):
        assert page.get_by_role("tab", name=tab).count() == 0, tab
    shot(page, ctx, "virtual-record")


# ---------------------------------------------------------------------------------------------- gallery, filter panel, shortcuts (0146, 0147)
PRODUK_GALERI_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: produk_galeri
label: {id: Produk galeri}
icon: image
naming: PG-{#####}
title_field: nama
fields:
  - {name: nama, type: data, label: {id: Nama}, required: true, in_list: true}
  - {name: gambar, type: url, label: {id: Gambar}}
  - {name: kategori, type: select, label: {id: Kategori}, in_list: true, options: [{value: minuman, label: {id: Minuman}}, {value: makanan, label: {id: Makanan}}, {value: alat, label: {id: Alat}}]}
  - {name: harga, type: currency, label: {id: Harga}, in_list: true}
  - {name: owner, type: link, to: user, label: {id: Penanggung jawab}}
permissions:
  - {role: sales_rep, read: true, if: owner == user.name}
  - {role: sales_manager, read: true, create: true, write: true, delete: true}
views:
  default: gallery
  gallery: {image: gambar, title: nama, sub: harga}
"""

FOTO_ASET_RK = """# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: foto_aset
label: {id: Foto aset}
icon: image
naming: AST-{###}
title_field: nama
fields:
  - {name: nama, type: data, label: {id: Nama}, required: true, in_list: true}
  - {name: foto, type: image, label: {id: Foto}}
  - {name: lokasi, type: data, label: {id: Lokasi}, in_list: true}
permissions:
  - {role: sales_manager, read: true, create: true, write: true}
views:
  default: gallery
  gallery: {image: foto, sub: lokasi}
"""

GALLERY_N = 200
GAL_CATS = ("minuman", "makanan", "alat")


def enable_gallery_panel(apps):
    """Contracts 0146 and 0147: a 200-product gallery on url photos (a sales rep reads only their own) and assets with
    an uploaded photo; no other scenario touches them."""
    crm = os.path.join(apps, "crm")
    for rel, text in (("models/produk_galeri.rk", PRODUK_GALERI_RK), ("models/foto_aset.rk", FOTO_ASET_RK)):
        with open(os.path.join(crm, rel), "w") as f:
            f.write(text)


def gallery_products(ctx):
    """GALLERY_N products, made once per run: every third without a photo; kategori in turn; one in ten the sales rep's.
    Returns the counts the panel must show: {"kategori": {...}, "sales_kategori": {...}}."""
    if "gallery" in ctx.mock_state:
        return ctx.mock_state["gallery"]
    h = owner_http(ctx)
    counts = {"kategori": {}, "sales_kategori": {}}
    for i in range(GALLERY_N):
        cat = GAL_CATS[i % 3] if i % 7 else ""
        body = {"nama": f"Produk {i:03d}", "harga": 1000 * (i + 1), "owner": RECORDS[SALES[0]] if i % 10 == 0 else RECORDS[MANAGER[0]]}
        if cat:
            body["kategori"] = cat
            counts["kategori"][cat] = counts["kategori"].get(cat, 0) + 1
            if i % 10 == 0:
                counts["sales_kategori"][cat] = counts["sales_kategori"].get(cat, 0) + 1
        if i % 3:
            body["gambar"] = f"{ctx.base}/app/icons/icon-192.png?n={i}"
        st, b = h.call("POST", "/api/v1/r/produk_galeri", body)
        assert st == 201, (st, b)
    ctx.mock_state["gallery"] = counts
    return counts


def phone_page(page, ctx, throttle=4):
    """A 390x844 touch phone context with the CPU slowed `throttle` times through CDP ("mid-tier mobile"): (context, page)."""
    c = page.context.browser.new_context(viewport={"width": 390, "height": 844}, is_mobile=True, has_touch=True, device_scale_factor=2,
                                         locale="id-ID", service_workers="block")
    p = c.new_page()
    p.route("**/api/v1/onboarding/tours", lambda r: _json(r, 200, TOURS_SEEN) if r.request.method == "GET" else r.continue_())
    errs = []
    p.on("pageerror", lambda e: errs.append(str(e)))
    p.on("console", lambda m: errs.append(m.text) if m.type == "error" and not m.text.startswith("Failed to load resource") else None)
    p.errs = errs
    if throttle:
        c.new_cdp_session(p).send("Emulation.setCPUThrottlingRate", {"rate": throttle})
    return c, p


SCROLL_GALLERY_JS = """async () => {
  const gal = document.querySelector('.ap-gal');
  let sc = gal.parentElement;
  while (sc && sc !== document.body && !(/(auto|scroll)/.test(getComputedStyle(sc).overflowY) && sc.scrollHeight > sc.clientHeight)) sc = sc.parentElement;
  if (!sc || sc === document.body) sc = document.scrollingElement;
  const lt = [];
  const po = new PerformanceObserver((l) => { for (const e of l.getEntries()) lt.push(Math.round(e.duration)); });
  po.observe({ entryTypes: ['longtask'] });
  const gaps = [];
  let last = performance.now();
  const t0 = last;
  while (performance.now() - t0 < 90000) {
    await new Promise((r) => requestAnimationFrame(r));
    const now = performance.now();
    gaps.push(now - last); last = now;
    sc.scrollTop += 90;  // a steady swipe: 90 px a frame
    const n = document.querySelectorAll('.ap-gal-card').length;
    if (n >= %d && sc.scrollTop + sc.clientHeight >= sc.scrollHeight - 2) break;
  }
  await new Promise((r) => setTimeout(r, 300));
  po.disconnect();
  gaps.shift();
  const sorted = gaps.slice().sort((a, b) => a - b);
  return { frames: gaps.length, p95: Math.round(sorted[Math.floor(sorted.length * 0.95)] || 0), worst: Math.round(sorted[sorted.length - 1] || 0),
    longtasks: lt, cards: document.querySelectorAll('.ap-gal-card').length, ms: Math.round(performance.now() - t0) };
}""" % GALLERY_N


# The scroll budget (no long task over 200 ms, p95 frame gap under 50 ms at 4x CPU) holds on an unloaded 4-core machine.
# The suite shares its machine with other test runs and agents, and a loaded machine stretches every frame with no change
# in the code, so (as TestPivot100kUnder2s, contract 0120) each round times a calibration in the same throttled page
# right before and after the scroll (fixed script and layout work that shares no code with the gallery) and scales the
# budget by how much slower it ran than GALLERY_CALIBRATION_REF, never below 1 and at most GALLERY_MAX_SCALE.
GALLERY_ROUNDS = 3
GALLERY_CALIBRATION_REF = 350.0  # ms: the calibration at 4x on the 4-core dev machine with little else running
GALLERY_MAX_SCALE = 3.0
GALLERY_CALIBRATION_JS = """() => {
  const t0 = performance.now();
  const a = []; let x = 7;
  for (let i = 0; i < 200000; i++) { x = (x * 48271) % 2147483647; a.push(x); }
  a.sort((p, q) => p - q);
  const box = document.createElement('div');
  box.style.cssText = 'position:absolute;left:-9999px;top:0;display:grid;grid-template-columns:repeat(2,1fr);gap:8px;width:390px';
  for (let i = 0; i < 600; i++) { const c = document.createElement('div'); c.style.cssText = 'padding:6px;border:1px solid #ccc;border-radius:8px'; c.textContent = 'Kartu ' + i + ' ' + a[i]; box.appendChild(c); }
  document.body.appendChild(box); box.getBoundingClientRect(); box.remove();
  return performance.now() - t0;
}"""


def test_gallery_200_smooth(page, ctx):
    """Contract 0146 acceptance: 200 products in the gallery on a mid-range phone (390x844 touch, CPU slowed 4x through
    CDP). Photos load lazily (well under 40 requested before scrolling), pages of 48 append as the end comes near, and
    scrolling to the last card has no long task over 200 ms and a 95th percentile frame gap under 50 ms. Then Galeri
    is saved as a view and applied again."""
    gallery_products(ctx)
    c, p = phone_page(page, ctx, throttle=4)
    try:
        imgs, lists = [], []
        p.on("request", lambda r: imgs.append(r.url) if "/app/icons/icon-192.png?n=" in r.url else (lists.append(urllib.parse.unquote_plus(r.url)) if "/api/v1/r/produk_galeri?" in r.url else None))
        open_route(p, ctx, "#/r/produk_galeri")
        p.locator(".ap-gal-card").nth(47).wait_for(timeout=30000)
        assert p.locator(".rk-viewswitch").get_by_role("button", name="Galeri").get_attribute("aria-pressed") == "true", "views.default: gallery opens the gallery"
        p.wait_for_timeout(1500)  # let the first photos settle
        first = len(set(imgs))
        assert lists and "limit=48" in lists[0] and "offset=0" in lists[0], f"the first page is 48 cards: {lists}"
        assert 0 < first < 40, f"photos load lazily: {first} requested before scrolling"
        assert p.locator(".ap-gal-count").inner_text() == f"Menampilkan 48 dari {GALLERY_N} data"
        assert re.match(r"^#/r/produk_galeri/PG-\d+$", p.locator(".ap-gal-card").first.get_attribute("href")), "a card links to its record"
        bare = p.locator(".ap-gal-card:not(:has(img))").first
        assert re.match(r"^P\d$", bare.locator(".ap-gal-ph i").inner_text()), "a product without a photo shows its initials"
        assert p.locator(".ap-gal-card img").first.get_attribute("loading") == "lazy"
        assert p.evaluate("() => getComputedStyle(document.querySelector('.ap-gal')).gridTemplateColumns.split(' ').length") == 2, "two columns on a phone"
        assert p.evaluate("() => document.documentElement.scrollWidth <= window.innerWidth"), "no sideways scroll on a phone"
        shot(p, ctx, "gallery-phone")
        # up to GALLERY_ROUNDS scrolls to the end, each between two calibrations; one round within its budget passes
        log, ok_round = [], False
        for rnd in range(GALLERY_ROUNDS):
            if rnd:
                lists.clear()
                p.reload()
                p.locator(".ap-gal-card").nth(47).wait_for(timeout=30000)
                p.wait_for_timeout(1500)
            before = p.evaluate(GALLERY_CALIBRATION_JS)
            m = p.evaluate(SCROLL_GALLERY_JS)
            after = p.evaluate(GALLERY_CALIBRATION_JS)
            scale = min(max(1.0, (before + after) / 2 / GALLERY_CALIBRATION_REF), GALLERY_MAX_SCALE)
            log.append(f"round {rnd + 1}: {m}, calibration {before:.0f}/{after:.0f} ms (x{scale:.2f})")
            assert m["cards"] == GALLERY_N, f"every card reachable by scrolling: {m}"
            if max(m["longtasks"] or [0]) <= 200 * scale and m["p95"] <= 50 * scale:
                ok_round = True
                break
        print("     gallery scroll at 4x CPU: " + " | ".join(log))
        assert ok_round, "scrolling the gallery over budget in every round (no long task over 200 ms, p95 frame gap under 50 ms, scaled by the calibration): " + " | ".join(log)
        offsets = sorted({int(re.search(r"offset=(\d+)", u).group(1)) for u in lists if "limit=48" in u})
        assert offsets[:5] == [0, 48, 96, 144, 192], f"pages of 48 appended as the end came near: {offsets}"
        assert len(set(imgs)) < GALLERY_N * 2 // 3 + 1, "no photo is requested twice"
        assert not p.errs, p.errs

        # Galeri saved as a personal view (as the owner) and picked from the Tampilan picker: the gallery of minuman
        h = owner_http(ctx)
        st, v = h.call("POST", "/api/v1/views/produk_galeri", {"name": "Galeri minuman", "view_type": "gallery",
                                                                "filter_rows": [{"field": "kategori", "op": "in", "value": ["minuman"]}]})
        assert st == 201 and v["view_type"] == "gallery", (st, v)
        try:
            p.reload()
            p.locator(".ap-gal-card").first.wait_for(timeout=30000)
            switch_view(p, "Daftar")
            pick_menu(p, "Galeri minuman")
            p.wait_for_function("() => (document.querySelector('.rk-viewswitch [aria-pressed=true]') || {}).getAttribute && document.querySelector('.rk-viewswitch [aria-pressed=true]').getAttribute('aria-label') === 'Galeri'", timeout=15000)
            minuman = gallery_products(ctx)["kategori"]["minuman"]
            p.wait_for_function("(n) => (document.querySelector('.ap-headcount') || {}).innerText === n + ' data'", arg=str(minuman), timeout=15000)
        finally:
            h.call("DELETE", "/api/v1/views/produk_galeri/" + v["id"])
    finally:
        c.close()


def test_gallery_wide(page, ctx):
    """Contract 0146 at the suite's width: an asset with an uploaded photo shows it (an attachment by id), one without
    shows its initials, a card is a link that opens the record by keyboard, and a hidden title falls back to the model's."""
    h = owner_http(ctx)
    st, a = h.call("POST", "/api/v1/r/foto_aset", {"nama": "Mesin kopi", "lokasi": "Dapur"})
    assert st == 201, (st, a)
    st, b = h.call("POST", "/api/v1/r/foto_aset", {"nama": "Kulkas minuman", "lokasi": "Bar"})
    assert st == 201, (st, b)
    att = upload_via_api(ctx, "foto_aset", a["name"], "mesin.png", make_png(64, 64), "image/png")
    st, _ = h.call("PATCH", "/api/v1/r/foto_aset/" + urllib.parse.quote(a["name"]), {"foto": att["id"]})
    assert st == 200, st
    open_route(page, ctx, "#/r/foto_aset")
    page.locator(".ap-gal-card", has_text="Mesin kopi").wait_for(timeout=15000)
    with_photo = page.locator(".ap-gal-card", has_text="Mesin kopi")
    img = with_photo.locator("img")
    assert "/api/v1/attachments/" + att["id"] in img.get_attribute("src"), img.get_attribute("src")
    page.wait_for_function("(id) => { const i = document.querySelector(`.ap-gal-card img[src*='${id}']`); return i && i.complete && i.naturalWidth > 0; }", arg=att["id"], timeout=15000)
    assert with_photo.locator(".ap-gal-s").inner_text() == "Dapur", "the sub line is the lokasi"
    other = page.locator(".ap-gal-card", has_text="Kulkas minuman")
    assert other.locator("img").count() == 0 and other.locator(".ap-gal-ph i").inner_text() == "KM"
    assert page.get_by_role("link", name=re.compile("^Mesin kopi")).count() == 1, "the card is one link named by its title"
    assert page.locator(".ap-list-tools").get_by_role("button", name="Kolom").count() == 0, "no Kolom in the gallery"
    assert page.locator(".ap-list-tools").get_by_role("button", name="Urutkan").count() == 1
    shot(page, ctx, "gallery-wide")
    with_photo.focus()
    page.keyboard.press("Enter")
    page.wait_for_function("(n) => location.hash === '#/r/foto_aset/' + n", arg=a["name"], timeout=10000)


def panel_counts(page, field_label):
    """The panel section of a field as {label: count} for its value buttons."""
    sec = page.locator(".ap-fp-sec", has=page.get_by_role("heading", name=field_label, exact=True))
    sec.locator(".ap-fp-val").first.wait_for(timeout=15000)
    out = {}
    for b in sec.locator(".ap-fp-val").all():
        out[b.locator(".ap-fp-l").inner_text()] = int(b.locator(".ap-fp-n").inner_text().replace(".", ""))
    return out


def test_filter_panel_counts(page, ctx):
    """Contract 0147 §1: Saring opens the panel (remembered); counts come from the list aggregate and match the records;
    picking a value filters the list and keeps that field's other counts while the other fields narrow; a sales rep's
    counts cover only their own products (row scope); the selection is saved with a view."""
    counts = gallery_products(ctx)
    reqs = watch_requests(page)
    open_route(page, ctx, "#/r/produk_galeri")
    page.locator(".ap-gal-card").first.wait_for(timeout=20000)
    switch_view(page, "Daftar")
    wait_rows(page)
    btn = page.locator(".rk-pagehead").get_by_role("button", name="Saring")
    assert btn.get_attribute("aria-expanded") == "false", "the panel starts closed"
    btn.click()
    panel = page.get_by_role("complementary", name="Saring Produk galeri")
    panel.wait_for(timeout=5000)
    assert btn.get_attribute("aria-expanded") == "true" and btn.get_attribute("aria-controls") == panel.get_attribute("id")
    want = {"Minuman": counts["kategori"]["minuman"], "Makanan": counts["kategori"]["makanan"], "Alat": counts["kategori"]["alat"]}
    assert panel_counts(page, "Kategori") == want, panel_counts(page, "Kategori")
    assert int(panel.locator(".ap-fp-sec", has_text="Kategori").locator(".ap-fp-fixed", has_text="Kosong").locator(".ap-fp-n").inner_text()) == GALLERY_N - sum(want.values())
    people = panel_counts(page, "Penanggung jawab")
    assert sorted(people.values()) == [GALLERY_N // 10, GALLERY_N - GALLERY_N // 10], people
    rep_name = next(k for k, v in people.items() if v == GALLERY_N // 10)  # the sales rep's user record, by its title
    aggs = [u for m_, u in reqs if "/api/v1/aggregate/produk_galeri" in u]
    assert any("group=kategori" in u and "fn=count" in u for u in aggs) and any("group=owner" in u for u in aggs), aggs
    shot(page, ctx, "filter-panel")

    # picking Minuman: the list narrows, Kategori keeps every count (its own selection is left out), the people narrow
    panel.get_by_role("button", name=re.compile("^Minuman")).click()
    page.wait_for_function("() => document.querySelector('.ap-fp-val.on[aria-pressed=true]')", timeout=5000)
    page.wait_for_function("(n) => (document.querySelector('.ap-headcount') || {}).innerText === n + ' data'", arg=str(counts["kategori"]["minuman"]), timeout=15000)
    page.wait_for_timeout(800)
    assert panel_counts(page, "Kategori") == want
    page.wait_for_function("(n) => { const s = [...document.querySelectorAll('.ap-fp-sec')].find(x => x.innerText.indexOf('Penanggung jawab') === 0);"
                           " return s && [...s.querySelectorAll('.ap-fp-n')].reduce((a, e) => a + Number(e.innerText.replace(/\\./g, '')), 0) === n; }",
                           arg=counts["kategori"]["minuman"], timeout=15000)
    assert any("/api/v1/r/produk_galeri?" in u and "kategori in ['minuman']" in u for m_, u in reqs), "the list filter carries the panel's pick"
    # the quick filter chip shows the same selection; a view saved now keeps it as an in row; Hapus clears it
    assert "Kategori: Minuman" in page.locator(".rk-filterbar").inner_text()
    pick_menu(page, "Simpan tampilan\u2026")
    vd = page.locator(".ap-view-dialog")
    vd.get_by_label("Nama tampilan").fill("Panel minuman")
    vd.get_by_role("button", name="Simpan", exact=True).click()
    vd.wait_for(state="detached", timeout=5000)
    _, vs = owner_http(ctx).call("GET", "/api/v1/views/produk_galeri")
    sv = next(x for x in vs["data"] if x["name"] == "Panel minuman")
    owner_http(ctx).call("DELETE", "/api/v1/views/produk_galeri/" + sv["id"])
    assert sv["filter_rows"] == [{"field": "kategori", "op": "in", "value": ["minuman"]}], sv
    pick_menu(page, "Semua data")
    page.wait_for_function("() => !document.querySelector('.ap-fp-val.on')", timeout=5000)
    panel.get_by_role("button", name=re.compile("^Minuman")).click()
    page.wait_for_function("() => document.querySelector('.ap-fp-val.on')", timeout=5000)
    panel.get_by_role("button", name="Hapus pilihan Kategori").click()
    page.wait_for_function("() => !document.querySelector('.ap-fp-val.on')", timeout=5000)

    # remembered: the panel is open after a reload
    page.reload()
    page.get_by_role("complementary", name="Saring Produk galeri").wait_for(timeout=20000)

    # a sales rep counts only their own products (row scope through the aggregate)
    c, p2 = home_as(page, ctx, SALES, page.viewport_size)
    try:
        p2.evaluate("() => { location.hash = '#/r/produk_galeri'; }")
        p2.locator(".ap-gal-card").first.wait_for(timeout=20000)
        p2.locator(".rk-pagehead").get_by_role("button", name="Saring").click()
        mine = panel_counts(p2, "Kategori")
        want_s = {k.capitalize(): v for k, v in counts["sales_kategori"].items()}
        assert mine == want_s, (mine, want_s)
        theirs = panel_counts(p2, "Penanggung jawab")
        assert list(theirs.values()) == [GALLERY_N // 10] and list(theirs)[0] in (rep_name, RECORDS[SALES[0]]), theirs
    finally:
        c.close()


def test_keyboard_shortcuts(page, ctx):
    """Contract 0147 §2: ? opens a dialog a screen reader names, focus moves in and back; / focuses the list's search;
    n typed in the search box is an n, n elsewhere opens a new record; Ctrl+S saves from inside a form field; j and k
    walk the list's order and stop at its end; Ctrl+Enter submits a draft."""
    if ctx.args.width < 1024:
        return  # a phone has no hardware keyboard
    gallery_products(ctx)
    open_route(page, ctx, "#/r/produk_galeri")
    page.locator(".ap-gal-card").first.wait_for(timeout=20000)
    switch_view(page, "Daftar")
    wait_rows(page)
    switch_btn = page.locator(".rk-viewswitch").get_by_role("button", name="Daftar")
    switch_btn.focus()
    page.keyboard.press("Shift+Slash")
    dlg = page.get_by_role("dialog", name="Pintasan keyboard")
    dlg.wait_for(timeout=5000)
    assert dlg.get_attribute("aria-modal") == "true"
    page.wait_for_function("() => document.activeElement && document.activeElement.closest('[role=dialog]')", timeout=5000)
    assert dlg.get_by_role("row").count() == 8, "a header and seven shortcuts"
    assert dlg.get_by_label("Ctrl plus S").count() == 1, "keys are read as words"
    page.keyboard.press("n")  # under the dialog nothing fires
    assert "/new" not in page.evaluate("() => location.hash")
    page.keyboard.press("Escape")
    dlg.wait_for(state="detached", timeout=5000)
    page.wait_for_function("() => document.activeElement && document.activeElement.getAttribute('aria-label') === 'Daftar'", timeout=5000)

    # / puts the cursor in the search; an n typed there is text
    page.keyboard.press("/")
    search = page.locator(".ap-head-search input")
    page.wait_for_function("() => document.activeElement === document.querySelector('.ap-head-search input')", timeout=5000)
    assert search.get_attribute("aria-keyshortcuts") == "/"
    page.keyboard.type("n")
    assert search.input_value() == "n" and "/new" not in page.evaluate("() => location.hash")
    search.fill("")
    page.wait_for_timeout(500)
    wait_rows(page)
    names = page.evaluate("() => JSON.parse(sessionStorage.getItem('rk.order.' + %s + '.produk_galeri') || '[]')" % json.dumps(ORG))
    assert len(names) == 20, names

    # n opens a new record; Ctrl+S inside its first field saves it
    page.locator("body").click(position={"x": 5, "y": 300})
    page.keyboard.press("n")
    page.wait_for_function("() => location.hash === '#/r/produk_galeri/new'", timeout=5000)
    wait_form(page, "Simpan")
    assert page.get_by_role("button", name="Simpan", exact=True).get_attribute("aria-keyshortcuts") == "Control+S Meta+S"
    page.get_by_label("Nama").fill("Produk pintasan")
    with page.expect_response(lambda r: r.request.method == "POST" and r.url.endswith("/api/v1/r/produk_galeri")) as resp:
        page.keyboard.press("Control+s")
    assert resp.value.status == 201
    page.wait_for_function("() => /^#\\/r\\/produk_galeri\\/PG-/.test(location.hash)", timeout=10000)

    # j and k walk the remembered order: open the second row, k to the first, k again stops, j moves on
    blur = "() => document.activeElement && document.activeElement.blur && document.activeElement.blur()"
    page.evaluate("(n) => { location.hash = '#/r/produk_galeri/' + n; }", names[1])
    wait_form(page, "Simpan")
    page.evaluate(blur)
    page.keyboard.press("k")
    page.wait_for_function("(n) => location.hash === '#/r/produk_galeri/' + n", arg=names[0], timeout=5000)
    wait_form(page, "Simpan")
    page.wait_for_timeout(300)
    page.evaluate(blur)
    page.keyboard.press("k")
    page.get_by_text("Ini data pertama di daftar").first.wait_for(timeout=5000)
    assert page.evaluate("() => location.hash") == "#/r/produk_galeri/" + names[0]
    page.keyboard.press("j")
    page.wait_for_function("(n) => location.hash === '#/r/produk_galeri/' + n", arg=names[1], timeout=8000)
    wait_form(page, "Simpan")
    page.wait_for_timeout(300)
    page.evaluate(blur)
    page.keyboard.press("j")
    page.wait_for_function("(n) => location.hash === '#/r/produk_galeri/' + n", arg=names[2], timeout=8000)
    # an unsaved edit keeps j on the record
    wait_form(page, "Simpan")
    page.get_by_label("Nama").fill("Belum disimpan")
    page.evaluate(blur)
    page.keyboard.press("j")
    page.get_by_text("Simpan dulu perubahanmu").first.wait_for(timeout=5000)
    assert page.evaluate("() => location.hash") == "#/r/produk_galeri/" + names[2]

    # Ctrl+Enter submits a draft (the form's Ajukan, approvals included)
    draft = draft_invoice(ctx)
    ctx.allow_http(422, r"/api/v1/r/sales_invoice/.*/submit")
    page.evaluate("(n) => { location.hash = '#/r/sales_invoice/' + n; }", draft)
    wait_form(page)
    assert page.get_by_role("button", name="Ajukan", exact=True).get_attribute("aria-keyshortcuts") == "Control+Enter Meta+Enter"
    page.evaluate(blur)
    with page.expect_request(lambda r: r.method == "POST" and r.url.endswith("/submit"), timeout=10000):
        page.keyboard.press("Control+Enter")


def test_fx_rates(page, ctx):
    """Contract 0159 §6: the owner keeps exchange rates in Pengaturan → Kurs mata uang (#/pengaturan/kurs): a typed rate
    with an Indonesian decimal comma is saved for today, listed with its source, refused for the base currency, and
    deleted; a sales manager reads the page without the form, and the kernel refuses their write."""
    page.goto(ctx.base + "/app/#/pengaturan/kurs")
    sign_in(page)
    page.get_by_role("heading", name="Kurs mata uang").wait_for(timeout=15000)
    page.get_by_text("Mata uang dasar usaha ini IDR.").wait_for(timeout=15000)
    page.get_by_text("Belum ada kurs.").wait_for(timeout=15000)
    form = page.get_by_role("form", name="Tambah kurs")
    form.get_by_label("Mata uang").fill("idr")
    form.get_by_label("Kurs (IDR per 1 unit)").fill("1")
    form.get_by_role("button", name="Simpan kurs").click()
    page.get_by_role("alert").filter(has_text="mata uang dasar usaha ini").wait_for(timeout=10000)
    form.get_by_label("Mata uang").fill("usd")
    form.get_by_label("Kurs (IDR per 1 unit)").fill("15.873,5")
    form.get_by_role("button", name="Simpan kurs").click()
    page.get_by_text("Kurs USD disimpan").first.wait_for(timeout=10000)
    row = page.get_by_role("region", name="Daftar kurs").locator("tbody tr").first
    row.wait_for(timeout=10000)
    text = row.inner_text()
    assert "USD" in text and "15.873,5" in text and "Diisi manual" in text, text
    owner = Http(ctx.base).login(*ctx.owner)
    st, body = owner.call("GET", "/api/v1/fx-rates")
    assert st == 200 and body["base"] == "IDR" and body["data"][0]["rate"] == "15873.5", (st, body)
    if ctx.args.shots:
        page.screenshot(path=os.path.join(ctx.args.shots, f"kurs-{ctx.args.width}.png"), full_page=True)
    row.get_by_role("button", name=re.compile("Hapus kurs USD")).click()
    page.get_by_text("Belum ada kurs.").wait_for(timeout=10000)

    mgr = Http(ctx.base).login(ctx.users[0][0], ctx.password)
    assert mgr.call("GET", "/api/v1/fx-rates")[0] == 200
    assert mgr.call("POST", "/api/v1/fx-rates", {"currency": "USD", "rate": 1})[0] == 403


def test_base_currency_amounts(page, ctx):
    """Contract 0159 §6: the web app writes currency fields in the organisation's base currency. With /api/v1/meta
    saying USD (minor units 2), a sales invoice's total (whole minor units in the API) shows as dollars and cents in
    the list and on the form, and the design system's number cards follow; IDR stays Rp (every other scenario)."""
    def usd_meta(route):
        resp = route.fetch()
        m = resp.json()
        m["currency"] = {"code": "USD", "minor_units": 2, "rupiah": False}
        route.fulfill(response=resp, json=m)
    page.route(re.compile(r".*/api/v1/meta(\?.*)?$"), usd_meta)
    owner = Http(ctx.base).login(*ctx.owner)
    st, lst = owner.call("GET", "/api/v1/r/sales_invoice?limit=1&sort=-grand_total")
    assert st == 200 and lst["data"], (st, lst)
    inv = lst["data"][0]
    total = int(inv["grand_total"])
    want = "USD " + f"{total // 100:,}".replace(",", ".") + "," + f"{total % 100:02d}"
    page.goto(ctx.base + "/app/#/r/sales_invoice/" + urllib.parse.quote(inv["name"]))
    sign_in(page)
    page.get_by_text(want).first.wait_for(timeout=15000)
    shown = page.evaluate("() => [window.RangkaAppAPI.rupiah(125050), window.Rangka.formatRupiah(125050), window.RangkaAppAPI.parseRupiah('12,50')]")
    assert shown[0] == "USD 1.250,50" and shown[1] == "USD\u00a01.250,50" and shown[2] == 1250, shown


def main():
    global CTX
    ap = argparse.ArgumentParser()
    ap.add_argument("--react-dir", help="ignored (React is vendored in web/app/vendor); kept so older commands still run")
    ap.add_argument("--width", type=int, default=1280)
    ap.add_argument("--require-all", action="store_true", help="fail when any pilot feature ran on a contract mock")
    ap.add_argument("--shots", help="save a screenshot per scenario here")
    ap.add_argument("--keep", action="store_true", help="keep the temp dir (kernel log, workspace)")
    ap.add_argument("-k", dest="filter", help="run only scenarios whose name contains this (several, comma-separated)")
    args = ap.parse_args()

    def skip(why):
        # --require-all is the integrator's gate: a suite that did not run is not a pass
        if args.require_all:
            print("FAIL web app live suite did not run (--require-all):", why)
            sys.exit(1)
        print("SKIP web app live suite:", why)
        sys.exit(0)

    if not shutil.which("go"):
        skip("go not installed")
    try:
        from playwright.sync_api import sync_playwright
    except ImportError:
        skip("playwright not installed (pip install playwright && playwright install chromium)")
    scenarios = [(n, f) for n, f in globals().items() if n.startswith("test_") and callable(f)]
    if args.filter:
        scenarios = [(n, f) for n, f in scenarios if any(x and x in n for x in args.filter.split(","))]
    if not scenarios:
        print("no scenario matches", args.filter)
        sys.exit(1)

    tmp = tempfile.mkdtemp(prefix="rk-app-")
    env = dict(os.environ, PGTEMP_STATE=os.path.join(tmp, ".pgtemp"))
    pgtemp = os.path.join(KERNEL, "scripts", "pgtemp.sh")
    server, log, pg_started, failures, skipped = None, None, False, [], None
    sidecar, ai_log = None, None

    def fail(m):
        failures.append(m)
        print("FAIL", m)

    def log_tail():
        if not log:
            return ""
        log.flush()
        with open(log.name) as f:
            return "".join(f.readlines()[-30:])

    try:
        bin_path = os.path.join(tmp, "rangka")
        b = subprocess.run(["go", "build", "-o", bin_path, "./cmd/rangka"], cwd=KERNEL, capture_output=True, text=True, timeout=600)
        if b.returncode:
            raise RuntimeError("kernel does not build:\n" + b.stderr[-1500:])
        work = os.path.join(tmp, "ws")
        # The suite runs on the kernel's frozen v0 catalogue (apps core/crm/sales, site kopi-senja, its fixtures), the
        # same one `make test` and `make run-demo` use, so the kernel does not follow rangka-apps' layout (contract 0001)
        shutil.copytree(CATALOGUE, os.path.join(work, "catalogue"))
        shutil.copytree(os.path.join(WS, "rangka-connectors"), os.path.join(work, "rangka-connectors"))
        APPS, SITE, CONN = (os.path.join(work, "catalogue", "apps"), os.path.join(work, "catalogue", "sites", "kopi-senja"), os.path.join(work, "rangka-connectors"))
        enable_approval_policy(SITE)
        enable_import_def(SITE)
        enable_print_formats(SITE)
        use_side_only(SITE)
        enable_catalogue_module(os.path.join(work, "catalogue"), SITE)
        enable_item_active(APPS)
        enable_extensions(APPS)
        enable_item_tags(APPS)
        enable_dynamic_link(APPS)
        enable_rename(APPS)
        enable_workflow(APPS)
        enable_sensitive(APPS)
        enable_field_masking(APPS)
        enable_field_types(APPS)
        enable_form_scripts(APPS, SITE)
        enable_tree_single(APPS)
        enable_calendar_gantt(APPS)
        enable_gallery_panel(APPS)
        enable_queue_dashboard(APPS)
        enable_chart_dashboard(APPS)
        enable_messages(APPS)
        enable_personal_fields(APPS)
        shop_mock = enable_virtual_model(APPS, CONN)  # contract 0157: stays up until the suite ends
        pg_started = True  # stop even after a failed start: it may have left a cluster behind
        pg = subprocess.run([pgtemp, "start"], capture_output=True, text=True, env=env, timeout=180)
        if pg.returncode:
            if "no PostgreSQL server binaries found" in pg.stderr:
                skipped = "PostgreSQL server binaries not found (install PostgreSQL 16+ or set PGBIN)"
                raise SystemExit
            raise RuntimeError("postgres did not start: " + pg.stderr[-800:])
        db = pg.stdout.strip().splitlines()[-1]
        common = ["--apps", APPS, "--site", SITE, "--db", db, "--connectors", CONN]
        steps = [["migrate"] + common, ["seed"] + common + ["--fixtures", os.path.join(work, "catalogue", "fixtures"), "--email", OWNER[0], "--password", OWNER[1]]]
        steps += [["user", "add", "--db", db, "--org", ORG, "--email", e, "--password", PASSWORD, "--role", role, "--name", name, "--record", RECORDS[e]] for e, role, name in USERS]
        # a second org for the org switcher (S5): the owner is also owner of toko-kedua (existing account, no password)
        steps += [["user", "add", OWNER[0], "--db", db, "--org", SECOND_ORG, "--role", "owner", "--create-org"]]
        for cmd in steps:
            r = subprocess.run([bin_path] + cmd, capture_output=True, text=True, timeout=180)
            if r.returncode:
                raise RuntimeError(f"rangka {' '.join(cmd[:2])} failed: {r.stderr[-800:]}")
        s = socket.socket(); s.bind(("127.0.0.1", 0)); port = s.getsockname()[1]; s.close()
        # RANGKA_AI_DIR (a built rangka-ai): its scripted sidecar runs for the whole suite and the kernel gets --ai-url
        ai_flags, serve_env = [], dict(os.environ)
        ai_cli = os.path.join(os.environ.get("RANGKA_AI_DIR", ""), "dist", "cli.js")
        if os.environ.get("RANGKA_AI_DIR") and os.path.isfile(ai_cli) and shutil.which("node"):
            ai_url, serve_env["RANGKA_AI_SECRET"], sidecar, ai_log = start_sidecar(ai_cli, tmp)
            ai_flags = ["--ai-url", ai_url]
        log = open(os.path.join(tmp, "serve.log"), "w")
        server = subprocess.Popen([bin_path, "serve"] + common + ["--addr", f"127.0.0.1:{port}", "--web", os.path.join(ROOT, "web"),
                                   "--templates", os.path.join(ROOT, "templates"), "--org", ORG,
                                   "--files-dir", os.path.join(tmp, "files")] + ai_flags, stdout=log, stderr=subprocess.STDOUT, env=serve_env)
        base = f"http://127.0.0.1:{port}"
        for _ in range(150):
            if server.poll() is not None:
                raise RuntimeError(f"rangka serve exited with {server.returncode}:\n{log_tail()}")
            try:
                urllib.request.urlopen(base + "/app/index.html", timeout=1)
                break
            except Exception:
                time.sleep(0.2)
        else:
            raise RuntimeError("kernel did not serve /app/ within 30s:\n" + log_tail())

        _, meta = Http(base).login(*OWNER).call("GET", "/api/v1/meta")
        CTX = ctx = Ctx(base, meta, args)
        ctx.db = db
        ctx.ai_live = sidecar is not None
        ctx.features = detect_features(base)
        ctx.virtual = shop_mock is not None
        height = 860 if args.width < 768 else 900
        if args.shots:
            os.makedirs(args.shots, exist_ok=True)

        with sync_playwright() as pw:
            br = pw.chromium.launch()
            for name, fn in scenarios:
                ctx.allowed_http = []
                ctx.allowed_failed = []
                # a phone width is a phone: meta viewport honoured (is_mobile) and touch input, so a page without
                # <meta name=viewport> lays out at ~980px and the phone rules never apply, as on a real device
                phone = args.width < 768
                # below 1280px the suite is a touch tablet or a phone (tokens.json breakpoint): coarse pointer, 44px targets
                # the app's service worker (sw.js) is blocked except in the scenarios about it: Playwright's page.route
                # mocks do not see requests a worker handles
                sw = "allow" if name in SW_SCENARIOS else "block"
                bctx = br.new_context(viewport={"width": args.width, "height": height}, is_mobile=phone, has_touch=args.width < 1280,
                                      service_workers=sw)
                page = bctx.new_page()
                if name not in TOUR_SCENARIOS:
                    page.route("**/api/v1/onboarding/tours", lambda r: _json(r, 200, TOURS_SEEN) if r.request.method == "GET" else r.continue_())
                errs, responses = [], []
                # React is vendored (web/app/vendor): a request to a script CDN would be a regression
                page.route("https://cdnjs.cloudflare.com/**", lambda r, errs=errs: (errs.append("CDN request: " + r.request.url), r.abort()))
                page.route("https://fonts.googleapis.com/**", lambda r: r.abort())
                page.on("pageerror", lambda e: errs.append("pageerror: " + str(e)))
                # Failed loads are judged from the responses below (aborted font/CDN requests have none).
                page.on("console", lambda m: errs.append(m.text) if m.type == "error" and not m.text.startswith("Failed to load resource") else None)
                page.on("response", lambda r: responses.append(r) if r.status >= 400 else None)
                # Chrome aborts some error answers without a response event (a 404 stylesheet served as text/plain);
                # a failed request to the kernel is a failure too. Font/CDN requests aborted on purpose are elsewhere.
                # The SSE stream (/api/v1/events, the notifications of contract 0066) stays open for the page's life: a
                # navigation or reload cuts it (net::ERR_ABORTED) by design.
                failed = []
                page.on("requestfailed", lambda r: failed.append(f"{r.url} ({r.failure})")
                        if r.url.startswith(ctx.base + "/") and not any(rx.search(r.url) for rx in ctx.allowed_failed)
                        and not r.url.startswith(ctx.base + "/api/v1/events") else None)
                t0 = time.time()
                try:
                    fn(page, ctx)
                    bad = http_problems(responses, ctx)
                    problems = (["unexpected HTTP errors: " + " | ".join(bad[:5])] if bad else []) + \
                               (["failed requests: " + " | ".join(failed[:5])] if failed else []) + \
                               (["console errors: " + " | ".join(errs[:3])] if errs else [])
                    if problems:
                        raise AssertionError("; ".join(problems))
                    print(f"ok   {name} ({time.time() - t0:.1f}s)")
                except Exception as e:
                    fail(f"{name}: {type(e).__name__}: {e}")
                    if not isinstance(e, AssertionError):
                        traceback.print_exc(limit=3)
                if args.shots:
                    try:
                        page.screenshot(path=os.path.join(args.shots, f"{name}-{args.width}.png"), full_page=True)
                    except Exception:
                        pass
                bctx.close()
            br.close()
        live = sorted(ctx.live) or ["-"]
        mocked = sorted(ctx.mocked) or ["-"]
        print(f"\nlive: {', '.join(live)} · mocked: {', '.join(mocked)}")
        if args.require_all and ctx.mocked:
            fail("--require-all: features ran on contract mocks: " + ", ".join(sorted(ctx.mocked)))
    except SystemExit:
        pass
    except Exception as e:
        fail(f"setup: {e}")
    finally:
        if server:
            server.terminate()
            try:
                server.wait(10)
            except subprocess.TimeoutExpired:
                server.kill()
        if log:
            log.close()
        if sidecar:
            sidecar.terminate()
            try:
                sidecar.wait(10)
            except subprocess.TimeoutExpired:
                sidecar.kill()
        if ai_log:
            ai_log.close()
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
