#!/usr/bin/env python3
"""rangka validate: check app metadata in two passes.

Reads .rk files (strict YAML, see rkfile.py) and legacy .json.
Pass 0 (syntax): YAML errors, ambiguous values (no, 0812…), duplicate keys, tabs, anchors.
Pass 1 (shape): every app.rk and models/*.rk against the published JSON Schema.
Pass 2 (meaning): what JSON Schema cannot see across files: links point at real models, views name real fields,
expressions only reference fields that exist, computed fields have no cycles, roles and hooks exist.

Pass 3 (v0.1): flows, roles, connectors, the site (system/features/config/themes/layouts: installed apps vs plan,
theme and layout names, theme contrast with the dark derivation), company overlays (<site>/custom/<model>.rk),
print formats (print/*.rk in a module, app or the site) and letterheads (contract 0008). The kernel also parses
each print template as a Go template (template_error); this tool does not.

Modules and apps (contract 0001): modules/<m>/module.rk (default: the modules dir next to the apps dir) and
apps/<a>/app.rk with modules: {name: range}. An app.rk without modules is a 0.4 app (a module and an app in one),
still read with a deprecation warning.

Usage: rangka_validate.py <apps dir> [--site <dir>] [--connectors <dir>] [--modules <dir>] [app ...]
Prints one line per problem: file:line:col  level  code  path  message. Exit 1 when any error is found.
Reads directories only: package units pinned by <site>/rangka.lock (contract 0004) are not loaded, and a site with a lock
gets one note on stderr saying so; `rangka validate` checks them.
"""
import json, os, re, sys, difflib, ipaddress, hashlib
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rkfile
from jsonschema import Draft202012Validator
from referencing import Registry, Resource

HERE = os.path.dirname(os.path.abspath(__file__))
SCHEMA_DIR = os.path.join(HERE, "..", "schema", "0.5")
BASE = "https://rangka-os.github.io/rangka-os/schema/0.5/"
LEGACY = "https://rangka-os.github.io/rangka-os/schema/0.4/"
SYSTEM_FIELDS = {"name", "status", "created_by", "created_at", "modified_at", "company", "docstatus", "amended_from"}
# columns the kernel keeps on records but not in expressions: a field may not take the name (contract 0058 §6)
RESERVED_FIELDS = {"created_device"}
SET_ONCE_EMPTY_IS_VALUE = {"int", "float", "currency", "percent", "rating", "money", "check", "duration", "table", "multiselect", "multilink"}


def check_set_once(rep, p, i, f, child):
    """Contract 0030 §4: set_once only on top-level fields whose empty value means "not filled" (validate.go setOnceCheck)."""
    if f.get("set_once") is not True:
        return
    if child:
        rep.add("error", p, f"fields/{i}/set_once", "set_once_child", "set_once is for fields of the document itself; a table row can be removed and added again")
    elif f.get("type") in SET_ONCE_EMPTY_IS_VALUE:
        rep.add("error", p, f"fields/{i}/set_once", "set_once_type", f'set_once needs a field whose empty value means "not filled"; a {pystr(f.get("type"))} field starts at 0, false or empty')


# ---- contract 0111: field types and checks on a field (validate_fieldchecks.go, fieldchecks.go)

TEXT_CHECK_TYPES = {"data", "text", "phone", "npwp", "email", "url", "password", "barcode", "markdown"}
BOUND_TYPES = {"int": "number", "float": "number", "currency": "number", "percent": "number", "rating": "number", "money": "number",
               "date": "date", "time": "time"}
CHECK_KEYS = ["pattern", "min", "max", "min_length", "max_length", "message", "required_if", "read_only_if"]
HEADING_KEYS = {"name", "type", "label", "help", "depends_on", "hidden"}
PASSWORD_REFUSED = ["default", "compute", "unique", "index", "in_list", "in_filter", "track_changes"]
MAX_REPEAT = 1000
_REPEAT_RE = re.compile(r"\{([0-9]*)(,([0-9]*))?\}")


def _repeat_too_big(s):
    return bool(s) and (len(s) > 4 or int(s) > MAX_REPEAT)


def pattern_problem(p):
    """"" when p is inside the portable subset of regular expressions (contract 0111 §5) and compiles as ^(?:p)$;
    otherwise a short reason (fieldchecks.go PatternProblem: the same scan, the same words)."""
    n = len(p)
    in_class = class_start = prev_quant = False
    i = 0
    while i < n:
        c = p[i]
        if c == "\\":
            if i + 1 >= n:
                return "it ends with a lone backslash"
            d = p[i + 1]
            if ord(d) >= 0x80:
                return f"\\{d} is not portable: escape only ASCII punctuation"
            if d.isascii() and d.isalnum():
                if d in "dDwWsStnrfv":
                    pass
                elif d in "bB":
                    if in_class:
                        return f"\\{d} inside [...] is not portable"
                elif d == "x":
                    hexd = "0123456789abcdefABCDEF"
                    if i + 3 >= n or p[i + 2] not in hexd or p[i + 3] not in hexd:
                        return "\\x needs exactly two hex digits"
                    i += 2
                else:
                    return f"\\{d} is not portable (no back-references, \\A \\z \\Z \\G \\K \\p \\P or other escapes)"
            i += 2
            class_start = prev_quant = False
            continue
        if in_class:
            if c == "[" and i + 1 < n and p[i + 1] == ":":
                return "POSIX classes ([[:...:]]) are not portable"
            if c == "]" and not class_start:
                in_class = False
            class_start = False
            i += 1
            continue
        if c == "[":
            in_class, class_start, prev_quant = True, True, False
            i += 1
            if i < n and p[i] == "^":
                i += 1
            continue
        if c == "(":
            prev_quant = False
            if i + 1 < n and p[i + 1] == "?":
                if i + 2 >= n or p[i + 2] != ":":
                    return "(? may only start (?: (no look-around, inline flags or named groups)"
                i += 3
                continue
        elif c in "*+?":
            if c == "+" and prev_quant:
                return "possessive quantifiers (*+ ++ ?+) are not portable"
            prev_quant = not (c == "?" and prev_quant)  # a ? after a quantifier makes it lazy
            i += 1
            continue
        elif c == "{":
            m = _REPEAT_RE.match(p, i)
            if m:
                if m.group(1) == "" and m.group(2):
                    return "{,n} is not portable: write {0,n}"
                if m.group(1) != "":
                    if _repeat_too_big(m.group(1)) or _repeat_too_big(m.group(3) or ""):
                        return f"repeat counts above {MAX_REPEAT} are not portable"
                    i = m.end()
                    prev_quant = True
                    continue
        prev_quant = False
        i += 1
    import warnings
    try:
        with warnings.catch_warnings():
            warnings.simplefilter("ignore")
            re.compile("^(?:" + p + ")$")
    except (re.error, OverflowError, RecursionError):
        return "it does not compile as a regular expression"
    return ""


def parse_clock(s):
    """Seconds of a time bound "HH:MM" or "HH:MM:SS" (two digits each), or None (fieldchecks.go ParseClock)."""
    m = re.fullmatch(r"([01][0-9]|2[0-3]):([0-5][0-9])(?::([0-5][0-9]))?", s) if isinstance(s, str) else None
    if not m:
        return None
    return int(m.group(1)) * 3600 + int(m.group(2)) * 60 + int(m.group(3) or 0)


def parse_day(s):
    """Whether s is a valid date "YYYY-MM-DD" (fieldchecks.go ParseDay)."""
    import datetime
    if not isinstance(s, str) or not re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}", s):
        return False
    try:
        datetime.datetime.strptime(s, "%Y-%m-%d")
        return True
    except ValueError:
        return False


def is_number(x):
    return isinstance(x, (int, float)) and not isinstance(x, bool)


def no_value_type(t):
    """A heading holds nothing and a password only a hash: nothing may read them (contract 0111 §2, §4)."""
    return t in ("heading", "password")


def no_value_msg(ref, t):
    if t == "heading":
        return f"`{ref}` is a heading: it holds no value to read (contract 0111)"
    return f"`{ref}` is a password field: it holds a hash nobody reads back (contract 0111)"


def ftype_str(f):
    t = f.get("type") if isinstance(f, dict) else None
    return t if isinstance(t, str) else ""


def _bound_above(kind, lo, hi):
    if kind == "number":
        return is_number(lo) and is_number(hi) and lo > hi
    if kind == "date":
        return parse_day(lo) and parse_day(hi) and lo > hi
    if kind == "time":
        a, b = parse_clock(lo), parse_clock(hi)
        return a is not None and b is not None and a > b
    return False


def check_field_keys(rep, p, at, typ, f, app):
    """The contract 0111 keys of one field (at "fields/<i>", app None) or of an overlay's checks on a field (at
    "checks/<name>", app the app's field). validate_fieldchecks.go fieldCheckKeys."""
    if app is None and typ == "heading":
        for k in sorted(f):
            if k not in HEADING_KEYS:
                rep.add("error", p, f"{at}/{k}", "heading_key", f'a heading takes only name, type, label, help, depends_on and hidden; "{k}" has no meaning on it (contract 0111)')
        return
    if app is None and typ == "password":
        for k in PASSWORD_REFUSED:
            if k in f:
                rep.add("error", p, f"{at}/{k}", "password_key", f"a password field holds a hash nobody reads back, so it cannot take {k} (contract 0111)")

    def get(k):
        if k in f:
            return f[k], True
        if app is not None and k in app:
            return app[k], True
        return None, False
    bad = set()
    for k in CHECK_KEYS:
        if k not in f:
            continue
        if app is not None and k in app:
            rep.add("error", p, f"{at}/{k}", "check_redefined", f"{pystr(app.get('name'))} already sets {k}; an overlay adds checks, it never replaces one (contract 0111)")
            bad.add(k)
            continue
        msg = ""
        if k in ("pattern", "min_length", "max_length"):
            if typ not in TEXT_CHECK_TYPES:
                msg = f"{k} checks text; a {typ} field is not a text type (contract 0111)"
        elif k in ("min", "max"):
            if typ not in BOUND_TYPES:
                msg = f"{k} needs a number, date or time field; a {typ} field has no bounds (contract 0111)"
        elif k in ("required_if", "read_only_if"):
            if typ == "heading":
                msg = f"{k} needs a field with a value; a heading has none (contract 0111)"
            elif k == "read_only_if" and typ == "table":
                msg = "read_only_if is not for a table field: set it on the fields of the child model (contract 0111)"
        if msg:
            rep.add("error", p, f"{at}/{k}", "check_type", msg)
            bad.add(k)
    if "symbology" in f and typ != "barcode":
        rep.add("error", p, f"{at}/symbology", "check_type", f"symbology is for barcode fields; a {typ} field draws no barcode (contract 0111)")
    if isinstance(f.get("pattern"), str) and "pattern" not in bad:
        why = pattern_problem(f["pattern"])
        if why:
            rep.add("error", p, f"{at}/pattern", "bad_pattern", f"pattern `{f['pattern']}`: {why} (contract 0111)")
    kind = BOUND_TYPES.get(typ, "")
    valid = set()
    for k in ("min", "max"):
        if k not in f or k in bad:
            continue
        x = f[k]
        if kind == "number" and not is_number(x):
            rep.add("error", p, f"{at}/{k}", "bad_bound", f"{k} of a {typ} field must be a number (contract 0111)")
        elif kind == "date" and not parse_day(x):
            rep.add("error", p, f"{at}/{k}", "bad_bound", f'{k} of a date field must be a date "YYYY-MM-DD" (contract 0111)')
        elif kind == "time" and parse_clock(x) is None:
            rep.add("error", p, f"{at}/{k}", "bad_bound", f'{k} of a time field must be a time "HH:MM" or "HH:MM:SS" (contract 0111)')
        else:
            valid.add(k)
    if kind and valid:
        (lo, ok_lo), (hi, ok_hi) = get("min"), get("max")
        if ok_lo and ok_hi and _bound_above(kind, lo, hi):
            rep.add("error", p, f"{at}/{'max' if 'max' in f else 'min'}", "bad_bound", f"min {pystr(lo)} is above max {pystr(hi)} (contract 0111)")
    if typ in TEXT_CHECK_TYPES and "min_length" not in bad and "max_length" not in bad and ("min_length" in f or "max_length" in f):
        (lo, ok_lo), (hi, ok_hi) = get("min_length"), get("max_length")
        if ok_lo and ok_hi and is_number(lo) and is_number(hi) and lo > hi:
            rep.add("error", p, f"{at}/{'max_length' if 'max_length' in f else 'min_length'}", "bad_bound", f"min_length {pystr(lo)} is above max_length {pystr(hi)} (contract 0111)")


def check_on_delete(rep, p, i, f, model):
    """Contract 0106 §1: on_delete only on a link field; set_null never on a required field; cascade never into a document,
    a child model's rows or a ledger, and set_null never on a ledger (validate.go onDeleteCheck)."""
    if "on_delete" not in f:
        return
    od, where = f.get("on_delete"), f"fields/{i}/on_delete"
    if f.get("type") not in ("link", "multilink"):
        rep.add("error", p, where, "on_delete_not_link", f"on_delete is for link and multilink fields; a {pystr(f.get('type'))} field links nothing (contracts 0106, 0115)")
        return
    if od == "cascade" and f.get("type") == "multilink":
        rep.add("error", p, where, "on_delete_cascade_multilink", "a tag never deletes the records it is on: use restrict or set_null on a multilink field (contract 0115)")
        return
    if od == "set_null" and f.get("required") is True:
        rep.add("error", p, where, "on_delete_required", "set_null on a required field would leave the record invalid: use restrict or cascade, or drop required (contract 0106)")
    if od == "set_null" and f.get("set_once") is True:
        rep.add("error", p, where, "on_delete_set_once", "set_null on a set_once field would let the next edit point it at another record: use restrict or cascade (contract 0106)")
    if od == "cascade":
        if model.get("is_submittable") is True:
            rep.add("error", p, where, "on_delete_cascade_submittable", "documents are never deleted as a side effect: use restrict or set_null on a field of a submittable model (contract 0106)")
        elif model.get("is_child") is True:
            rep.add("error", p, where, "on_delete_cascade_child", "a table row is part of its document: use restrict or set_null on a field of a child model (contract 0106)")
    if od in ("cascade", "set_null") and model.get("append_only") is True:
        rep.add("error", p, where, "on_delete_ledger", "an append_only ledger row is never deleted or changed by hand: its links restrict (contracts 0026, 0106)")


def join_table(model, field):
    """Contract 0115 §2: the table of a multilink field's values, r_<model>__<field> (validate.go JoinTable)."""
    s = f"r_{model}__{field}"
    if len(s) <= 63:
        return s
    return s[:54] + "_" + hashlib.sha256(s.encode()).hexdigest()[:8]


def check_multilink(rep, p, i, f, mname, model, visible):
    """Contract 0115 §1: a multilink lives on a document, points at a document model, is never unique, and its join table is
    not the table of a model (validate.go multilinkCheck)."""
    if f.get("type") != "multilink":
        return
    at = f"fields/{i}"
    if model.get("is_child") is True:
        rep.add("error", p, at + "/type", "multilink_child", "a table row cannot hold a multilink: put the field on the document (contract 0115)")
    to = f.get("to")
    if isinstance(to, str) and to in visible and visible[to][2].get("is_child") is True:
        rep.add("error", p, at + "/to", "multilink_to_child", f'"{to}" is a child model: its rows belong to their document and cannot be picked (contract 0115)')
    if f.get("unique") is True:
        rep.add("error", p, at + "/unique", "multilink_unique", "a multilink holds a list: unique means nothing on it (contract 0115)")
    jt = join_table(mname, pystr(f.get("name")))
    for other in sorted(visible):
        if "r_" + other == jt:
            rep.add("error", p, at + "/name", "multilink_table_clash", f'the values of "{pystr(f.get("name"))}" live in table {jt}, which is the table of model "{other}": rename the field (contract 0115)')


def workflow_sensitive(model, fields, visible=None):
    """Contract 0107 §4: the money and stock field names of a model (workflow_sensitive.go WorkflowSensitiveIn).
    A table whose row model is not in visible counts as sensitive."""
    out = {n for n, f in fields.items() if sensitive_field(f)}
    st = model.get("stock")
    if isinstance(st, dict):
        def mark(n):
            if n in fields:
                out.add(n)

        for k in ("date", "cogs_total"):
            if isinstance(st.get(k), str):
                mark(st[k])
        for r in st.get("moves", []) if isinstance(st.get("moves"), list) else []:
            if not isinstance(r, dict):
                continue
            lines = r.get("lines") if isinstance(r.get("lines"), str) else ""
            mark(lines)

            def read(s, row):
                if s.startswith("line.") or (row and lines):
                    mark(lines)
                else:
                    mark(s)

            for k in ("in", "out"):
                if isinstance(r.get(k), str):
                    read(r[k], False)
            read(r["item"] if isinstance(r.get("item"), str) else "item", True)
            for k in ("qty", "cogs", "serials"):
                if isinstance(r.get(k), str):
                    read(r[k], True)
            lot = r.get("lot")
            if isinstance(lot, dict):
                for k in ("no", "expiry", "made", "pick"):
                    if isinstance(lot.get(k), str):
                        read(lot[k], True)
            c = r.get("cost")
            if isinstance(c, dict):
                for k in ("unit", "amount", "split"):
                    if isinstance(c.get(k), str):
                        read(c[k], True)
                if isinstance(c.get("source"), str):
                    read(c["source"], False)
    for n, f in fields.items():
        if f.get("type") != "table" or n in out:
            continue
        cm = (visible or {}).get(f.get("of"))
        if cm is None or any(sensitive_field(cf) for cf in cm[2].get("fields", []) if isinstance(cf, dict)):
            out.add(n)
    # the reverse closure never adds the workflow field: a transition changes it (engine transitionNarrow)
    wf = model.get("workflow")
    wf_field = wf.get("field") if isinstance(wf, dict) and isinstance(wf.get("field"), str) else ""
    changed = True
    while changed:
        changed = False
        for n in sorted(fields):
            c = fields[n].get("compute")
            if not isinstance(c, str):
                continue
            refs = idents(c)
            if n not in out and any(kind == "ref" and head in out for kind, head, _ in refs):
                out.add(n)
                changed = True
            if n not in out:
                continue
            # a field a money or stock compute reads moves the money when it changes
            for kind, head, _ in refs:
                if kind == "ref" and head in fields and head not in out and head != wf_field:
                    out.add(head)
                    changed = True
    return out


SINGLE_CONFLICTS = ("is_child", "is_submittable", "append_only", "tree", "workflow", "naming", "naming_on")
TREE_FUNCTIONS = {"descendant_of", "ancestor_of"}


def implicit_calendar_field(m):
    """Contract 0118 §1: the first visible (not hidden) date or datetime field in field order, or "" (validate_calgantt.go);
    none on a submittable document, whose dates are for the books."""
    if m.get("is_submittable") is True:
        return ""
    for f in m.get("fields", []) or []:
        if not isinstance(f, dict) or f.get("hidden") is True:
            continue
        if f.get("type") in ("date", "datetime"):
            return pystr(f.get("name"))
    return ""


def check_assign_rules(rep, p, rules, child, names, expr, roles):
    """assign: on a model or an overlay (contract 0150 section 5; meta.validateAssignRules)."""
    for i, r in enumerate(rules):
        if not isinstance(r, dict):
            continue
        at = f"assign/{i}"
        if child:
            rep.add("error", p, at, "assign_child", "a child model's rows are assigned with their document: put assign: on the document model (contract 0150)")
        n = pystr(r.get("name"))
        if n in names:
            rep.add("error", p, f"{at}/name", "duplicate_assign_rule", f'"{n}" is declared twice')
        else:
            names.add(n)
        if ("role" in r) == ("members" in r):
            rep.add("error", p, at, "assign_target", "an assignment rule names exactly one of role or members (contract 0150)")
        if "role" in r and pystr(r.get("role")) not in roles:
            rep.add("warn", p, f"{at}/role", "unknown_role", f'role "{pystr(r.get("role"))}" has no file in roles/ (it must exist at install)')
        for k in ("if", "unassign_if"):
            if k in r:
                expr(f"{at}/{k}", r[k])


def check_cal_gantt(rep, p, mname, m, fields):
    """Contract 0118 §3: views.calendar, views.gantt and a views.default naming them (validate_calgantt.go)."""
    views = m.get("views")
    if not isinstance(views, dict):
        return

    def field(where, v, k):
        if k not in v:
            return None
        n = pystr(v[k])
        f = fields.get(n)
        if f is None:
            rep.add("error", p, f"{where}/{k}", "unknown_field", f'"{n}" is not a field{suggest(n, fields)}')
            return None
        return f

    def dates(where, view, v):
        start, end = field(where, v, "start"), field(where, v, "end")
        for k, f in (("start", start), ("end", end)):
            if f is not None and f.get("type") not in ("date", "datetime"):
                rep.add("error", p, f"{where}/{k}", "not_date", f'"{pystr(f.get("name"))}" is {pystr(f.get("type"))}; {view} dates need a date or datetime field')
        if start is not None and end is not None and start.get("type") in ("date", "datetime") and end.get("type") in ("date", "datetime") and start.get("type") != end.get("type"):
            rep.add("error", p, f"{where}/end", "date_mismatch",
                    f'start "{pystr(start.get("name"))}" is {pystr(start.get("type"))} and end "{pystr(end.get("name"))}" is {pystr(end.get("type"))}; use two fields of one type')

    grouping = ("select", "link", "check")
    c = views.get("calendar")
    if isinstance(c, dict):
        dates("views/calendar", "calendar", c)
        field("views/calendar", c, "title")
        f = field("views/calendar", c, "color_by")
        if f is not None and f.get("type") not in grouping:
            rep.add("error", p, "views/calendar/color_by", "bad_color_by", f'colours come from a select, link or check field; "{pystr(f.get("name"))}" is {pystr(f.get("type"))}')
    g = views.get("gantt")
    if isinstance(g, dict):
        dates("views/gantt", "gantt", g)
        field("views/gantt", g, "title")
        f = field("views/gantt", g, "progress")
        if f is not None and f.get("type") not in ("int", "float", "percent"):
            rep.add("error", p, "views/gantt/progress", "not_numeric", f'"{pystr(f.get("name"))}" is {pystr(f.get("type"))}; progress needs an int, float or percent field (0 to 100)')
        f = field("views/gantt", g, "depends_on")
        if f is not None and (f.get("type") not in ("link", "multilink") or f.get("to") != mname):
            rep.add("error", p, "views/gantt/depends_on", "bad_depends_on", f'"{pystr(f.get("name"))}" must be a link or multilink field to {mname} (the tasks this one waits for)')
        f = field("views/gantt", g, "group_by")
        if f is not None and f.get("type") not in grouping:
            rep.add("error", p, "views/gantt/group_by", "bad_group_by", f'gantt lanes need a select, link or check field; "{pystr(f.get("name"))}" is {pystr(f.get("type"))}')
    d = views.get("default")
    if d == "gantt" and not isinstance(g, dict):
        rep.add("warn", p, "views/default", "no_view", "views.default is gantt but the model has no views.gantt; the list opens instead")
    elif d == "calendar" and not isinstance(c, dict) and implicit_calendar_field(m) == "":
        rep.add("warn", p, "views/default", "no_view", "views.default is calendar but the model has no views.calendar and no implicit calendar (a visible date or datetime field on a model that is not submittable); the list opens instead")


def check_gallery(rep, p, m, fields):
    """Contract 0146 §2: views.gallery and a views.default naming it (validate_gallery.go)."""
    views = m.get("views")
    if not isinstance(views, dict):
        return
    g = views.get("gallery")
    if isinstance(g, dict):
        def field(k):
            if k not in g:
                return None
            n = pystr(g[k])
            f = fields.get(n)
            if f is None:
                rep.add("error", p, f"views/gallery/{k}", "unknown_field", f'"{n}" is not a field{suggest(n, fields)}')
                return None
            return f

        f = field("image")
        if f is not None and f.get("type") not in ("image", "url"):
            rep.add("error", p, "views/gallery/image", "not_image", f'"{pystr(f.get("name"))}" is {pystr(f.get("type"))}; a gallery card\'s photo comes from an image or url field')
        for k in ("title", "sub"):
            f = field(k)
            if f is None:
                continue
            t = ftype_str(f)
            if no_value_type(t):
                rep.add("error", p, f"views/gallery/{k}", "no_value_field", no_value_msg(pystr(f.get("name")), t))
            elif t == "table":
                rep.add("error", p, f"views/gallery/{k}", "bad_card_field", f'"{pystr(f.get("name"))}" is a table field: it holds rows, not one value for a card\'s line')
    else:
        g = None
    if views.get("default") == "gallery" and g is None:
        rep.add("warn", p, "views/default", "no_view", "views.default is gallery but the model has no views.gallery; the list opens instead")


def check_tree_single(rep, p, mname, m, fields, visible):
    """Contract 0112 §1, §3, §5: a model's tree: and single: keys and its fields' allow_group (validate_tree.go)."""
    if "tree" in m:
        tm = m["tree"] if isinstance(m["tree"], dict) else None
        if m.get("is_child") is True:
            rep.add("error", p, "tree", "tree_child", "a child model is not a tree: its rows belong to their document; declare the tree on a document model")
        elif tm is not None:
            pn = pystr(tm.get("parent"))
            f = fields.get(pn)
            if f is None:
                rep.add("error", p, "tree/parent", "tree_parent", f'"{pn}" is not a field of this model; the tree parent must be a link field to {mname}')
            elif f.get("type") != "link" or f.get("to") != mname:
                rep.add("error", p, "tree/parent", "tree_parent", f'"{pn}" is not a link field to {mname}; the tree parent links a record to another record of the same model')
            if "leaf_field" in tm:
                ln = pystr(tm["leaf_field"])
                lf = fields.get(ln)
                if lf is None or lf.get("type") != "check":
                    rep.add("error", p, "tree/leaf_field", "tree_leaf_field", f'"{ln}" must be a check field of this model (true on a group, which takes no postings)')
    if m.get("single") is True:
        for k in SINGLE_CONFLICTS:
            v = m.get(k)
            if k not in m or v is None or v is False or v == "":
                continue
            rep.add("error", p, k, "single_conflict", f"a single (settings) model has one record per organisation, named after the model; drop {k}")
    for i, f in enumerate(m.get("fields", [])):
        if not isinstance(f, dict) or "allow_group" not in f:
            continue
        ok = False
        to = f.get("to")
        if isinstance(to, str) and to in visible and f.get("type") == "link":
            t = visible[to][2].get("tree")
            if isinstance(t, dict) and isinstance(t.get("leaf_field"), str) and t["leaf_field"] != "":
                ok = True
        if not ok:
            rep.add("error", p, f"fields/{i}/allow_group", "tree_allow_group", "allow_group needs a link field to a tree model with a leaf_field (contract 0112 §3)")


RENAME_CONFLICTS = ("is_child", "single", "append_only", "naming_on")
RENAME_WHY = {
    "is_child": "its rows belong to their document",
    "single": "its one record is named after the model",
    "append_only": "a ledger row is never rewritten",
    "naming_on": "a paired device keeps the names it made offline",
}


def check_rename(rep, p, m, fields):
    """Contract 0124 §1: a model's allow_rename and its fields' model_field (validate_rename.go validateRename)."""
    if m.get("allow_rename") is True:
        for k in RENAME_CONFLICTS:
            v = m.get(k)
            if k not in m or v is None or v is False or v == "" or (k == "naming_on" and v != "device"):
                continue
            rep.add("error", p, "allow_rename", "rename_not_allowed", f"allow_rename cannot be set on a model with {k}: {RENAME_WHY[k]}")
    for i, f in enumerate(m.get("fields", [])):
        if not isinstance(f, dict) or "model_field" not in f:
            continue
        where = f"fields/{i}/model_field"
        if f.get("type") != "dynamic_link":
            rep.add("error", p, where, "dynamic_model_field", "model_field is for dynamic_link fields: it names the field that holds the linked model")
            continue
        n = pystr(f["model_field"])
        t = fields.get(n)
        if t is None or t.get("type") not in ("select", "data"):
            rep.add("error", p, where, "dynamic_model_field", f'"{n}" must be a select or data field of this model that holds the name of the linked model')



def check_dynamic_link(rep, p, m, fields, visible):
    """Contract 0142 §1: a dynamic_link whose model_field is a select lists real document models, and each peek is a
    field of at least one of them (validate_dynlink.go validateDynamicLink). A data model_field stays as in 0124."""
    for i, f in enumerate(m.get("fields", [])):
        if not isinstance(f, dict) or f.get("type") != "dynamic_link" or "model_field" not in f:
            continue
        mf = pystr(f["model_field"])
        sel = fields.get(mf)
        if sel is None or sel.get("type") != "select":
            continue
        at = f"fields/{i}"
        targets = []
        for o in sel.get("options") if isinstance(sel.get("options"), list) else []:  # the schema requires one
            if not isinstance(o, dict):
                continue
            t = pystr(o.get("value"))
            if t not in visible:
                rep.add("error", p, f"{at}/model_field", "dynamic_model_option", f'option "{t}" of {mf} is not a model in this app or its dependencies{suggest(t, visible)}')
            elif visible[t][2].get("is_child") is True:
                rep.add("error", p, f"{at}/model_field", "dynamic_model_option", f'option "{t}" of {mf} is a child model: its rows belong to their document and cannot be linked')
            else:
                targets.append(t)
        if not targets:
            continue
        for pk in f.get("peek", []) if isinstance(f.get("peek"), list) else []:
            ps = pystr(pk)
            found, reported = ps in SYSTEM_FIELDS, False
            for t in targets:
                tm = visible[t][2]
                names = {pystr(x["name"]) for x in tm.get("fields", []) if isinstance(x, dict) and "name" in x} if isinstance(tm.get("fields"), list) else set()
                if ps not in names:
                    continue
                found = True
                ft = field_type_in(tm, ps)
                if not reported and no_value_type(ft):
                    reported = True
                    rep.add("error", p, f"{at}/peek", "no_value_field", no_value_msg(f"{t}.{ps}", ft))
            if not found:
                rep.add("error", p, f"{at}/peek", "unknown_field", f'"{ps}" is not a field of any model {mf} lists')

def check_settings_refs(rep, p, where, expr, fields, visible):
    """Contract 0112 §6: settings.<model>.<field> names a visible single model and one of its fields that holds a value,
    not a heading or a password (validate_tree.go settingsRefs). A field named settings wins, as at run time."""
    if "settings" in fields:
        return
    s = re.sub(r"'[^']*'", "''", expr)
    for mt in re.finditer(r"(?<![\w.])settings\s*\.\s*([A-Za-z_]\w*)(?:\s*\.\s*([A-Za-z_]\w*))?", s):
        mn = mt.group(1)
        v = visible.get(mn)
        if v is None or v[2].get("single") is not True:
            rep.add("error", p, where, "unknown_settings", f"`settings.{mn}`: {mn} is not a single (settings) model in this app or its dependencies")
            continue
        fn = mt.group(2)
        if fn is None:
            continue
        target = {x["name"] for x in v[2].get("fields", []) if isinstance(x, dict) and "name" in x} | SYSTEM_FIELDS
        if fn not in target:
            rep.add("error", p, where, "unknown_field", f'`settings.{mn}.{fn}`: {mn} has no field "{fn}"{suggest(fn, target)}')
        elif no_value_type(field_type_in(v[2], fn)):  # contract 0111 §2, §4: a heading or a password
            rep.add("error", p, where, "no_value_field", no_value_msg(f"settings.{mn}.{fn}", field_type_in(v[2], fn)))


def device_computed(mname, m, visible):
    """Contract 0058 §10: a paired device computes a naming_on: device model and the row models of its tables offline."""
    if m.get("naming_on") == "device":
        return True
    if m.get("is_child") is not True:
        return False
    for pn in sorted(visible):
        pm = visible[pn][2]
        if pm.get("naming_on") != "device":
            continue
        if any(isinstance(f, dict) and "name" in f and f.get("type") == "table" and f.get("of") == mname for f in pm.get("fields", [])):
            return True
    return False


def check_server_only(rep, p, where, expr, fields):
    """Contract 0112 §6: settings and the tree functions read the database, which a paired device computing offline does
    not have (validate_tree.go serverOnly)."""
    if not isinstance(expr, str):
        return
    for kind, head, _ in idents(expr):
        if (kind == "fn" and head in TREE_FUNCTIONS) or (kind == "ref" and head == "settings" and "settings" not in fields):
            what = f"{head}()" if kind == "fn" else "settings"
            rep.add("error", p, where, "device_server_only", f"`{what}` reads the database; a paired device computes this model offline, so use it in a rule or a flow instead")
            return


def check_workflow(rep, p, m, fields, visible=None):
    """Contract 0107 §1: the workflow: key of a model (validate_workflow.go validateWorkflow)."""
    wf = m.get("workflow")
    if not isinstance(wf, dict):
        return
    if m.get("is_child") is True:
        rep.add("error", p, "workflow", "workflow_child", "a child model has no workflow: its rows are saved with their document; declare the workflow on the document model")
        return
    submittable = m.get("is_submittable") is True
    sens = workflow_sensitive(m, fields, visible)

    def dstatus(d):
        v = d.get("docstatus")
        return v if isinstance(v, int) and not isinstance(v, bool) else 0

    by_name = {}  # state name -> docstatus (the first state of that name)
    for i, sm in enumerate(wf.get("states", [])):
        if not isinstance(sm, dict):
            continue
        n, ds = pystr(sm.get("name")), dstatus(sm)
        if n in by_name:
            rep.add("error", p, f"workflow/states/{i}/name", "workflow_duplicate", f'state "{n}" is declared twice')
        else:
            by_name[n] = ds
        if ds > 0 and not submittable:
            rep.add("error", p, f"workflow/states/{i}/docstatus", "workflow_not_submittable", f'state "{n}" has docstatus {ds}, which needs is_submittable: true on the model')
        for j, e in enumerate(sm.get("editable", [])):
            if pystr(e) not in fields:
                rep.add("error", p, f"workflow/states/{i}/editable/{j}", "workflow_unknown_field", f'"{pystr(e)}" is not a field of this model')
            elif ds == 1 and pystr(e) in sens:
                rep.add("error", p, f"workflow/states/{i}/editable/{j}", "workflow_sensitive", f'"{pystr(e)}" is a money or stock field; submitted state "{n}" may not leave it editable (contract 0107 §4)')

    fn = pystr(wf.get("field"))
    if fn not in fields:
        rep.add("error", p, "workflow/field", "workflow_field_not_select", f'"{fn}" is not a field of this model; the workflow field must be a select')
    elif pystr(fields[fn].get("type")) != "select":
        rep.add("error", p, "workflow/field", "workflow_field_not_select", f'"{fn}" is a {pystr(fields[fn].get("type"))} field; the workflow field must be a select')
    else:
        opts = {pystr(o.get("value")) for o in fields[fn].get("options", []) if isinstance(o, dict)}
        missing = sorted(n for n in by_name if n not in opts)
        extra = sorted(o for o in opts if o not in by_name)
        if missing or extra:
            msg = f'the options of "{fn}" must be exactly the state names'
            if missing:
                msg += "; missing from the options: " + ", ".join(missing)
            if extra:
                msg += "; not a state: " + ", ".join(extra)
            rep.add("error", p, "workflow/field", "workflow_options_mismatch", msg)
    if fn in fields and fields[fn].get("compute") is not None:
        rep.add("error", p, "workflow/field", "workflow_field_compute", f'"{fn}" has a compute; the workflow field changes only through a transition')

    initial = pystr(wf.get("initial"))
    if initial not in by_name:
        rep.add("error", p, "workflow/initial", "workflow_initial", f'initial "{initial}" is not a state')
    elif by_name[initial] != 0:
        rep.add("error", p, "workflow/initial", "workflow_initial", f'initial "{initial}" has docstatus {by_name[initial]}; a new record starts as a draft (docstatus 0)')
    # a new record starts in initial whatever a default says (the engine fills initial first)
    if fn in fields and pystr(fields[fn].get("type")) == "select" and fields[fn].get("default") is not None:
        d = pystr(fields[fn].get("default"))
        if d.strip("'\"") != initial:
            rep.add("error", p, "workflow/field", "workflow_field_default", f'"{fn}" has default {d}; a new record starts in initial "{initial}", so drop the default or make it \'{initial}\'')

    # the transitioned event puts from, to and transition on top of the record's fields (contract 0107 §5)
    for i, fd in enumerate(m.get("fields", [])):
        n = pystr(fd.get("name")) if isinstance(fd, dict) else ""
        if n in ("from", "to", "transition"):
            rep.add("warn", p, f"fields/{i}/name", "workflow_event_shadow", f'field "{n}" is hidden in the transitioned event by event.{n} (the transition\'s); flows read the field as event.record.{n} (contract 0107 §5)')

    has_submit_approval = any(isinstance(a, dict) and pystr(a.get("on")) == "submit" for a in m.get("approvals", []))
    has_cancel_approval = any(isinstance(a, dict) and pystr(a.get("on")) == "cancel" for a in m.get("approvals", []))
    seen = set()
    nxt = {}
    for i, tm in enumerate(wf.get("transitions", [])):
        if not isinstance(tm, dict):
            continue
        tp = f"workflow/transitions/{i}"
        tn = pystr(tm.get("name"))
        if tn in seen:
            rep.add("error", p, tp + "/name", "workflow_duplicate", f'transition "{tn}" is declared twice')
        seen.add(tn)
        to = pystr(tm.get("to"))
        to_ok = to in by_name
        to_ds = by_name.get(to, 0)
        if not to_ok:
            rep.add("error", p, tp + "/to", "workflow_unknown_state", f'"{to}" is not a state of this workflow')
        from_draft = False
        for j, fv in enumerate(tm.get("from", [])):
            frm = pystr(fv)
            if frm not in by_name:
                rep.add("error", p, f"{tp}/from/{j}", "workflow_unknown_state", f'"{frm}" is not a state of this workflow')
                continue
            from_ds = by_name[frm]
            from_draft = from_draft or from_ds == 0
            if to_ok:
                nxt.setdefault(frm, []).append(to)
                if (from_ds > 0 and to_ds == 0) or (from_ds == 2 and to_ds == 1):
                    rep.add("error", p, f"{tp}/from/{j}", "workflow_backward", f'"{tn}" goes from {frm} (docstatus {from_ds}) back to {to} (docstatus {to_ds}); a submitted or cancelled document never goes back')
                elif from_ds == 0 and to_ds == 2:
                    rep.add("error", p, f"{tp}/from/{j}", "workflow_draft_cancel", f'"{tn}" cancels the draft {frm}; a draft is deleted, not cancelled')
        submitted_from = next((pystr(fv) for fv in tm.get("from", []) if by_name.get(pystr(fv)) == 1), "")
        fields_list = set()
        for j, e in enumerate(tm.get("fields", [])):
            fields_list.add(pystr(e))
            if pystr(e) not in fields:
                rep.add("error", p, f"{tp}/fields/{j}", "workflow_unknown_field", f'"{pystr(e)}" is not a field of this model')
            elif pystr(e) in sens and submitted_from:
                rep.add("error", p, f"{tp}/fields/{j}", "workflow_sensitive", f'"{pystr(e)}" is a money or stock field; "{tn}" starts from submitted state "{submitted_from}" and may not set it (contract 0107 §4)')
        for j, e in enumerate(tm.get("require", [])):
            if pystr(e) not in fields:
                rep.add("error", p, f"{tp}/require/{j}", "workflow_unknown_field", f'"{pystr(e)}" is not a field of this model')
            if pystr(e) not in fields_list:
                rep.add("error", p, f"{tp}/require/{j}", "workflow_require_not_in_fields", f'"{pystr(e)}" must also be in the fields of "{tn}": a transition can only require what it may set')
        if not tm.get("roles") and tm.get("auto") is not True:
            rep.add("error", p, tp, "workflow_no_actor", f'"{tn}" has neither roles nor auto: true, so nobody could run it')
        if has_submit_approval and to_ok and to_ds == 1 and from_draft:
            rep.add("warn", p, tp, "workflow_approval_overlap", f'"{tn}" submits the document and the model has an approval on submit: both would hold it; use one or the other (contract 0107 §3)')
        if has_cancel_approval and to_ok and to_ds == 2 and submitted_from:
            rep.add("warn", p, tp, "workflow_approval_overlap", f'"{tn}" cancels the document and the model has an approval on cancel: both would hold it; use one or the other (contract 0107 §3)')

    if initial in by_name:
        reached = {initial}
        queue = [initial]
        while queue:
            cur = queue.pop(0)
            for to in nxt.get(cur, []):
                if to not in reached:
                    reached.add(to)
                    queue.append(to)
        for i, sm in enumerate(wf.get("states", [])):
            if isinstance(sm, dict) and pystr(sm.get("name")) not in reached:
                rep.add("error", p, f"workflow/states/{i}/name", "workflow_unreachable", f'state "{pystr(sm.get("name"))}" cannot be reached from "{initial}"')

    mm = wf.get("migrate")
    if isinstance(mm, dict):
        for k in sorted(mm, key=str):
            if k == "docstatus":
                continue
            if k in by_name:
                rep.add("error", p, f"workflow/migrate/{k}", "workflow_migrate", f'"{k}" is a current state; migrate maps only values the workflow no longer has')
            if pystr(mm[k]) not in by_name:
                rep.add("error", p, f"workflow/migrate/{k}", "workflow_migrate", f'"{pystr(mm[k])}" is not a state of this workflow')
        dm = mm.get("docstatus")
        if isinstance(dm, dict):
            for k in sorted(dm, key=str):
                if pystr(dm[k]) not in by_name:
                    rep.add("error", p, f"workflow/migrate/docstatus/{k}", "workflow_migrate", f'"{pystr(dm[k])}" is not a state of this workflow')


# Methods: the macros and what the kernel's cel eval.go method() runs (kernel meta.Methods).
METHODS = ["all", "exists", "exists_one", "map", "filter", "size", "sum", "join", "contains", "startsWith", "endsWith", "matches", "replace", "lowerAscii", "upperAscii", "trim", "emvcoTag", "emvcoValid", "split", "substring", "indexOf", "lastIndexOf", "has", "has_any"]
FUNCTIONS = {"today", "round", "duration", "size", "sum", "map", "option", "app_installed", "truncate", "now", "add_months", "days_between", "distance_m", "epoch", "timestamp", "int", "double", "string", "min", "max", "clock", "random_code", "sha256", "sha512", "sha1", "md5", "base64_encode", "base64url_encode", "base64_decode", "url_encode", "url_decode", "url_query", "edi_parse", "edi_render", "edi_segments", "edi_loops", "edi_value", "edi_ack", "descendant_of", "ancestor_of"}
GLOBALS = {"user", "org", "tax", "true", "false", "null", "event", "settings"}  # org, tax: contract 0010 §8; settings: 0112
CORE_HOOKS = {"stock.post_moves", "ledger.post_receivable", "tax.efaktur_queue"}
# documents stock.post_moves has a built-in rule for; they may not declare stock: (contract 0021)
LEGACY_STOCK = {"goods_receipt", "stock_transfer", "stock_count", "stock_adjustment", "stock_transfer_receipt", "outlet_sales"}
# legacy documents that may declare stock: instead of their Go rule (contract 0070 §7)
DECLARABLE_LEGACY = {"goods_receipt", "stock_adjustment"}


def check_valuation(rep, p, mname, m, fields, visible):
    """The valuation: block of a model (contract 0141 §1)."""
    val = m["valuation"]
    if not isinstance(val, dict) or not isinstance(val.get("move"), str) or not isinstance(val.get("value"), str):
        rep.add("error", p, "valuation", "valuation_shape", "valuation: needs move: (a field name) and value: (a field name)")
        return
    mv, vv = val["move"], val["value"]
    if m.get("is_child") is True:
        rep.add("error", p, "valuation", "valuation_child", "a child model cannot value stock moves: declare valuation: on a model of its own (contract 0141)")
    f = fields.get(mv)
    if f is None:
        rep.add("error", p, "valuation/move", "unknown_field", f'"{mv}" is not a field')
    elif f.get("type") != "link" or f.get("to") != "stock_move" or f.get("unique") is not True:
        rep.add("error", p, "valuation/move", "valuation_move", f'"{mv}" must be a unique link to stock_move: one record values one move (contract 0141)')
    f = fields.get(vv)
    if f is None:
        rep.add("error", p, "valuation/value", "unknown_field", f'"{vv}" is not a field')
    elif f.get("type") not in ("currency", "money"):
        rep.add("error", p, "valuation/value", "valuation_value", f'"{vv}" must be a currency field, signed as stock_move.value (contract 0141)')
    for n in sorted(visible):
        if n >= mname:
            break
        o = visible[n][2]
        ov = o.get("valuation")
        if o.get("is_child") is not True and isinstance(ov, dict) and isinstance(ov.get("move"), str) and ov["move"] != "" and isinstance(ov.get("value"), str) and ov["value"] != "":
            rep.add("error", p, "valuation", "valuation_twice", f"only one model may value stock moves: {n} already declares valuation: (contract 0141)")
            break


def check_stock(rep, p, mname, m, fields, visible):
    """The stock: block of a model (contract 0021 §4)."""
    st = m["stock"]
    if not m.get("is_submittable") or "stock.post_moves" not in (m.get("on_submit") or []):
        rep.add("error", p, "stock", "stock_hook", "stock: needs is_submittable: true and stock.post_moves in on_submit")
    if mname in LEGACY_STOCK and mname not in DECLARABLE_LEGACY:
        rep.add("error", p, "stock", "stock_legacy", f"{mname} has a built-in stock rule and cannot declare stock:")

    def field_kind(where, src, name, label, ok, want):
        f = src.get(name)
        if f is None:
            rep.add("error", p, where, "unknown_field", f'"{name}" is not a field{label}')
        elif not ok(f):
            rep.add("error", p, where, "bad_stock_field", f'"{name}" {want}')

    def read_only_currency(f):
        return f.get("type") in ("currency", "money") and bool(f.get("read_only"))

    def link_to(target):
        return lambda f: f.get("type") == "link" and f.get("to") == target

    def posts_stock(f):
        to = f.get("to")
        return f.get("type") == "link" and to in visible and (to in LEGACY_STOCK or isinstance(visible[to][2].get("stock"), dict))

    def number(f):
        return f.get("type") in ("int", "float", "currency", "percent")

    d = st.get("date")
    if isinstance(d, str):
        field_kind("stock/date", fields, d, "", lambda f: f.get("type") in ("date", "datetime"), "is not a date field")
    sm = visible.get("stock_move")
    reasons = None
    if sm:
        rf = {f.get("name"): f for f in sm[2].get("fields", []) if isinstance(f, dict)}.get("reason")
        if rf is not None:
            reasons = [o.get("value") for o in rf.get("options", []) if isinstance(o, dict)]
    moves = [r for r in st.get("moves", []) if isinstance(r, dict)] if isinstance(st.get("moves"), list) else []
    has_out = any("out" in r for r in moves)
    for i, r in enumerate(st.get("moves", []) if isinstance(st.get("moves"), list) else []):
        if not isinstance(r, dict):
            continue
        w = f"stock/moves/{i}"
        lines = r.get("lines")
        lf = fields.get(lines) if isinstance(lines, str) else None
        cfields, of = None, ""
        if isinstance(lines, str):
            if lf is None:
                rep.add("error", p, w + "/lines", "unknown_field", f'"{lines}" is not a field')
            elif lf.get("type") != "table":
                rep.add("error", p, w + "/lines", "not_table", f'"{lines}" is not a table field')
            elif lf.get("of") in visible:
                of = lf["of"]
                cfields = {f["name"]: f for f in visible[of][2].get("fields", []) if isinstance(f, dict) and "name" in f}
        if ("in" in r) == ("out" in r):
            rep.add("error", p, w, "stock_direction", "a move needs exactly one of in or out")
        for key in ("in", "out"):
            o = r.get(key)
            if not isinstance(o, str):
                continue
            if o.startswith("line."):
                if cfields is not None:
                    field_kind(f"{w}/{key}", cfields, o[5:], f" of {of}", link_to("outlet"), "is not a link to outlet")
            else:
                field_kind(f"{w}/{key}", fields, o, "", link_to("outlet"), "is not a link to outlet")
        if cfields is not None:
            it = r.get("item", "item")
            if isinstance(it, str):
                field_kind(f"{w}/item", cfields, it, f" of {of}", link_to("item"), "is not a link to item")
            if isinstance(r.get("qty"), str):
                field_kind(f"{w}/qty", cfields, r["qty"], f" of {of}", number, "is not a number field")
            if isinstance(r.get("cogs"), str):
                field_kind(f"{w}/cogs", cfields, r["cogs"], f" of {of}", read_only_currency, "must be a read_only currency field")
        if isinstance(r.get("if"), str):  # doc is the header, line the row (contract 0021)
            ctx = dict(fields)
            ctx["doc"] = {"name": "doc", "type": "link", "to": mname}
            if of:
                ctx["line"] = {"name": "line", "type": "link", "to": of}
            check_expr(rep, p, f"{w}/if", r["if"], m, ctx, visible)
        if r.get("explode") == "recipe" and "recipe" not in visible:
            rep.add("warn", p, f"{w}/explode", "no_recipe", "explode: recipe without a recipe model: each item consumes itself")
        if "in" in r:
            if "cogs" in r:
                rep.add("error", p, f"{w}/cogs", "stock_direction", "cogs is only for out moves")
            # an in move through the recipe brings back materials (contract 0022): cost average or {source: …}
            if "explode" in r and isinstance(r.get("cost"), dict) and "source" not in r["cost"]:
                rep.add("error", p, f"{w}/cost", "stock_explode_cost", "an in move with explode: recipe takes cost average or {source: …}")
        if "out" in r and "cost" in r:
            rep.add("error", p, f"{w}/cost", "stock_direction", "cost is only for in moves")
        c = r.get("cost")
        if isinstance(c, dict):
            for k in ("unit", "amount"):
                if isinstance(c.get(k), str) and cfields is not None:
                    field_kind(f"{w}/cost/{k}", cfields, c[k], f" of {of}", number, "is not a number field")
            if isinstance(c.get("source"), str):
                field_kind(f"{w}/cost/source", fields, c["source"], "", posts_stock, "is not a link to a document that moves stock")
            if c.get("consumed") is True:
                if not has_out:
                    rep.add("error", p, f"{w}/cost", "stock_consumed", "cost consumed needs an out move in this document")
                sp = c.get("split")
                if isinstance(sp, str) and sp != "qty" and cfields is not None:
                    field_kind(f"{w}/cost/split", cfields, sp, f" of {of}", number, "is not a number field")
        check_stock_lots(rep, p, w, r, cfields, of, visible)
        rs = r.get("reason")
        if reasons is not None and isinstance(rs, str) and rs not in reasons:
            rep.add("error", p, f"{w}/reason", "unknown_option", f'"{rs}" is not an option of stock_move.reason')
    ct = st.get("cogs_total")
    if isinstance(ct, str):
        field_kind("stock/cogs_total", fields, ct, "", read_only_currency, "must be a read_only currency field")
        if not any("cogs" in r for r in moves):
            rep.add("warn", p, "stock/cogs_total", "cogs_total_unused", "cogs_total stays 0: no out move has cogs")



def check_stock_lots(rep, p, w, r, cfields, of, visible):
    """The lot, serials and expired keys of one stock moves entry (contract 0070 §3)."""
    has_in, is_out, explode = "in" in r, "out" in r, "explode" in r

    def line_field(where, name, want, ok):
        if cfields is None:
            return
        f = cfields.get(name)
        if f is None:
            rep.add("error", p, where, "unknown_field", f'"{name}" is not a field of {of}')
        elif not ok(f):
            rep.add("error", p, where, "bad_lot_field", f'"{name}" {want}')

    def is_type(*types):
        return lambda f: f.get("type") in types

    lot = r.get("lot")
    if isinstance(lot, dict):
        if "stock_lot" not in visible:
            rep.add("warn", p, f"{w}/lot", "no_lot_model", "lot: without a stock_lot model: lots are not recorded")
        for k in ("no", "expiry", "made", "pick"):
            name = lot.get(k)
            if not isinstance(name, str):
                continue
            if k == "no":
                line_field(f"{w}/lot/no", name, "is not a data field", is_type("data"))
            elif k in ("expiry", "made"):
                line_field(f"{w}/lot/{k}", name, "is not a date field", is_type("date"))
            else:
                line_field(f"{w}/lot/pick", name, "is not a link to stock_lot", lambda f: f.get("type") == "link" and f.get("to") == "stock_lot")
        if has_in and "pick" in lot:
            rep.add("error", p, f"{w}/lot", "lot_direction", "lot.pick is only for out moves")
        if is_out and ("no" in lot or "expiry" in lot or "made" in lot):
            rep.add("error", p, f"{w}/lot", "lot_direction", "lot.no, lot.expiry and lot.made are only for in moves")
        if explode:
            rep.add("error", p, f"{w}/lot", "lot_direction", "lot and serials name the line's own item, not with explode: recipe")
    sn = r.get("serials")
    if isinstance(sn, str):
        if "serial_no" not in visible:
            rep.add("warn", p, f"{w}/serials", "no_serial_model", "serials: without a serial_no model: serials are not recorded")
        line_field(f"{w}/serials", sn, "is not a text field", is_type("text", "data"))
        if explode:
            rep.add("error", p, f"{w}/serials", "lot_direction", "lot and serials name the line's own item, not with explode: recipe")
    if "expired" in r and has_in:
        rep.add("error", p, f"{w}/expired", "lot_direction", "expired is only for out moves")


def load_schemas():
    reg = Registry()
    out = {}
    for fn in os.listdir(SCHEMA_DIR):
        s = json.load(open(os.path.join(SCHEMA_DIR, fn)))
        reg = reg.with_resource(BASE + fn, Resource.from_contents(s))
        reg = reg.with_resource(LEGACY + fn, Resource.from_contents(s))  # 0.4 app.json's references
        out[fn[:-5]] = s
    legacy = os.path.join(SCHEMA_DIR, "..", "0.4", "app.json")
    if os.path.isfile(legacy):
        out["app@0.4"] = json.load(open(legacy))
        reg = reg.with_resource(LEGACY + "app.json", Resource.from_contents(out["app@0.4"]))
    return {k: Draft202012Validator(v, registry=reg) for k, v in out.items()}


def schema_for(V, kind, data):
    """The validator of a kind: an app document without modules is a 0.4 app (contract 0001)."""
    if kind == "app" and not (isinstance(data, dict) and "modules" in data) and "app@0.4" in V:
        return V["app@0.4"]
    return V[kind]


def parse_version(s):
    m = re.fullmatch(r"([0-9]+)(?:\.([0-9]+))?(?:\.([0-9]+))?", s.strip()) if isinstance(s, str) else None
    return tuple(int(x or 0) for x in m.groups()) if m else None


def satisfies(version, rng):
    """^a.b: same major and at least a.b; >=a.b: at least a.b. Other ranges (a || b, pre-releases) are not checked."""
    v = parse_version(version)
    if v is None or not isinstance(rng, str):
        return True
    r = rng.strip()
    if r.startswith("^"):
        b = parse_version(r[1:])
        return b is None or (v[0] == b[0] and v >= b)
    if r.startswith(">="):
        b = parse_version(r[2:])
        return b is None or v >= b
    return True


def closure(apps, names):
    """names plus, transitively, each app's modules and every unit's requires (units that exist)."""
    out, todo = [], list(names)
    while todo:
        n = todo.pop(0)
        if n in apps and n not in out:
            out.append(n)
            man = apps[n]["manifest"] if isinstance(apps[n]["manifest"], dict) else {}
            todo += [k for k in (man.get("modules") or {}) if isinstance(man.get("modules"), dict)]
            todo += [k for k in (man.get("requires") or {}) if isinstance(man.get("requires"), dict)]
    return out


class Report:
    def __init__(self, root):
        self.root, self.items, self.at = root, [], {}

    def add(self, level, path, where, code, msg):
        at = self.at.get(path)
        pos = at(int(x) if x.isdigit() else x for x in where.split("/")) if at and where != "(root)" else "1:1"
        self.items.append((level, f"{os.path.relpath(path, self.root)}:{pos}", where, code, msg))

    def load(self, path):
        try:
            data, at = rkfile.load(path)
            self.at[path] = at
            return data
        except rkfile.RkError as e:
            for x in getattr(e, "all", [e]):
                self.items.append(("error", f"{os.path.relpath(path, self.root)}:{x.line}:{x.col}", "(syntax)", x.code, x.msg))
            return None

    def print(self):
        for lvl, f, w, c, m in self.items:
            print(f"{f}  {'error' if lvl == 'error' else 'warn '}  {c}  {w}  {m}")
        e = sum(1 for i in self.items if i[0] == "error")
        print(f"\n{e} error(s), {len(self.items) - e} warning(s)")
        return e


def suggest(name, choices):
    m = difflib.get_close_matches(name, list(choices), n=1)
    return f'; did you mean "{m[0]}"?' if m else ""


MACROS = r"(?:all|exists_one|exists|map|filter)"  # comprehension macros; the first argument is a loop variable


def _scan(expr):
    s = re.sub(r"'[^']*'", "''", expr)
    lam = set(re.findall(r"\." + MACROS + r"\(\s*([a-z_]\w*)\s*,", s))
    rng = {}
    for m in re.finditer(r"(?<![\w.])([A-Za-z_]\w*)\s*\.\s*" + MACROS + r"\(\s*([a-z_]\w*)\s*,", s):
        rng.setdefault(m.group(2), m.group(1))
    out, loops = [], []
    for m in re.finditer(r"(?<![\w.])([A-Za-z_]\w*)(\s*\.\s*([A-Za-z_]\w*))?(\s*\()?", s):
        head, member, call = m.group(1), m.group(3), m.group(4)
        if head == "in" and not member and not call:
            continue  # the CEL membership operator
        if call and not member:
            out.append(("fn", head, None))
        elif head not in lam:
            out.append(("ref", head, None if (member and m.group(0).rstrip().endswith("(")) else member))
        elif member and not call and head in rng:
            loops.append((head, rng[head], member))
    return out, loops


def method_names(expr):
    """Names called as methods (x.name(…)) in a CEL expression, each once in order of first use, ignoring strings."""
    s = re.sub(r'"[^"]*"', '""', re.sub(r"'[^']*'", "''", expr))
    return list(dict.fromkeys(re.findall(r"\.\s*([A-Za-z_]\w*)\s*\(", s)))


def check_methods(rep, p, where, expr):
    for n in method_names(expr):
        if n not in METHODS:
            rep.add("error", p, where, "unknown_method", f'`.{n}()` is not a CEL or Rangka method{suggest(n, METHODS)}')


def idents(expr):
    """Top-level identifiers and link.member pairs in a CEL expression (ignores strings, macro loop vars, functions)."""
    return _scan(expr)[0]


def loop_refs(expr):
    """Member reads on macro loop variables as (var, range, member): lines.all(l, l.qty > 0) → (l, lines, qty)."""
    return _scan(expr)[1]


def default_modules(root):
    d = os.path.join(os.path.dirname(os.path.normpath(root)), "modules")
    return d if os.path.isdir(d) else None


SITE_UNIT = "site"


def load_site_unit(rep, apps, site):
    """The site company module (contract 0016): <site>/models and <site>/flows as the unit "site", kind "site"."""
    models, flows = rkfile.listdir(os.path.join(site, "models")), rkfile.listdir(os.path.join(site, "flows"))
    if not models and not flows:
        return
    if SITE_UNIT in apps:
        rep.add("error", (models + flows)[0][1], "(root)", "duplicate_unit", f'"{SITE_UNIT}" is already a unit ({os.path.relpath(apps[SITE_UNIT]["app_path"], rep.root)}); the site company module is named {SITE_UNIT} (contract 0016)')
        return
    a = {"dir": site, "app_path": None, "manifest": {}, "kind": "site", "models": {}, "roles": set(), "dashboards": {}}
    for st, p in models:
        m = rep.load(p)
        if m is None:
            continue
        owners = [n for n, u in apps.items() if st in u["models"]]  # the last one wins, as in allmodels
        if owners:
            owner = owners[-1]
            rep.add("error", p, "name", "duplicate_model", f'"{st}" is already a model of {owner}; a company model needs its own name (x_…), contract 0016')
            continue
        a["models"][st] = (p, m)
    apps[SITE_UNIT] = a


def is_app(u):
    """A unit a site installs by name: an app or a 0.4 app (not a module, not the site company module)."""
    return u["kind"] in ("app", "legacy")


def validate(root, only=None, site=None, connectors=None, modules=None):
    V = load_schemas()
    rep = Report(root)
    apps = {}
    modules = modules or default_modules(root)
    units = [(m, os.path.join(modules, m), "module") for m in sorted(os.listdir(modules))] if modules and os.path.isdir(modules) else []
    units += [(a, os.path.join(root, a), "app") for a in sorted(os.listdir(root))]
    for app, d, stem in units:
        ap = rkfile.find(d, stem)
        if not ap:
            old = rkfile.find(d, "app") if stem == "module" else None
            if old:
                rep.add("warn", old, "(root)", "module_manifest_name", f"modules/{app} has app.rk, which is not read; rename to module.rk (contract 0001)")
            continue
        man = rep.load(ap) or {}
        kind = "module" if stem == "module" else "app" if isinstance(man, dict) and "modules" in man else "legacy"
        if app in apps:
            rep.add("error", ap, "name", "duplicate_unit", f'"{app}" is already a module ({os.path.relpath(apps[app]["app_path"], root)}); modules and apps share one namespace')
            continue
        a = {"dir": d, "app_path": ap, "manifest": man, "kind": kind, "models": {}, "roles": set()}
        for st, p in (rkfile.listdir(os.path.join(d, "models")) if kind != "app" else []):
            m = rep.load(p)
            if m is not None:
                a["models"][st] = (p, m)
        for st, p in rkfile.listdir(os.path.join(d, "roles")):
            a["roles"].add(st)
        a["dashboards"] = {}
        for st, p in rkfile.listdir(os.path.join(d, "dashboards")):
            db = rep.load(p)
            if db is not None:
                a["dashboards"][st] = (p, db)
        apps[app] = a
    if site:
        load_site_unit(rep, apps, site)

    # ---------- pass 1: shape
    for name, a in apps.items():
        if only and name not in only:
            continue
        p = a["app_path"]
        if a["kind"] == "legacy":
            rep.add("warn", p, "(root)", "deprecated_layout", f"0.4 app.rk: split into modules/{name}/module.rk and an app (contract 0001)")
        for e in schema_for(V, "module" if a["kind"] == "module" else "app", a["manifest"]).iter_errors(a["manifest"]) if p else ():
            rep.add("error", p, "/".join(map(str, e.absolute_path)) or "(root)", "schema", e.message)
        if a["kind"] in ("module", "app") and isinstance(a["manifest"], dict) and not a["manifest"].get("summary"):
            rep.add("warn", p, "(root)", "catalogue_summary_missing", f'{a["kind"]} "{name}" has no summary: add one sentence in plain words for the catalogue (contract 0036)')
        if a["kind"] == "app" and rkfile.listdir(os.path.join(a["dir"], "models")):
            rep.add("error", p, "models", "app_defines_model", f'app "{name}" has models/; an app defines no models, move them into a module (contract 0001)')
        for mname, (p, m) in a["models"].items():
            for e in sorted(V["model"].iter_errors(m), key=lambda e: list(map(str, e.absolute_path))):
                where = "/".join(map(str, e.absolute_path)) or "(root)"
                msg = e.message if len(e.message) < 160 else e.message[:157] + "…"
                rep.add("error", p, where, "schema", msg)
            if m.get("name") != mname:
                rep.add("error", p, "name", "name_mismatch", f'model name "{m.get("name")}" must match the file name "{mname}"')
            if a["kind"] == "site" and not mname.startswith("x_"):
                rep.add("error", p, "name", "company_model_name", f'company model "{mname}" must start with x_ (x_{mname}), so a module upgrade never brings a model of the same name (contract 0016)')
            if isinstance(m.get("naming"), dict):
                reset_needs_date(rep, p, "naming", m["naming"])
            if isinstance(m.get("naming"), str):
                naming_fields(rep, p, "naming", mname, m, m["naming"], allmodels_of(apps))
            if m.get("naming_on") == "device" and "{device.code}" not in (m["naming"] if isinstance(m.get("naming"), str) else ""):
                rep.add("error", p, "naming_on", "naming_on_device", NAMING_ON_DEVICE_MSG)
        for dname, (p, db) in a["dashboards"].items():
            for e in sorted(V["dashboard"].iter_errors(db), key=lambda e: list(map(str, e.absolute_path))):
                rep.add("error", p, "/".join(map(str, e.absolute_path)) or "(root)", "schema", e.message if len(e.message) < 160 else e.message[:157] + "…")
            if db.get("name") != dname:
                rep.add("error", p, "name", "name_mismatch", f'dashboard name "{db.get("name")}" must match the file name "{dname}"')
    tdir = os.path.join(os.path.dirname(os.path.normpath(root)), "templates")
    for tn in sorted(os.listdir(tdir)) if os.path.isdir(tdir) else []:
        tp = rkfile.find(os.path.join(tdir, tn), "template")
        if tp:
            rep.add("warn", tp, "(root)", "deprecated_template", f"template.rk becomes apps/{tn}/app.rk (contract 0001)")

    # the IDR twins of money fields are fields of their model from here on (contract 0013)
    for a in apps.values():
        for p, m in a["models"].values():
            if isinstance(m, dict) and isinstance(m.get("fields"), list):
                m["fields"] = with_twins(m["fields"])

    # ---------- pass 2: meaning (each app sees its own models + those of the apps it requires)
    allmodels = {m: (app, p, mm) for app, a in apps.items() for m, (p, mm) in a["models"].items()}
    # company overlays are part of every model other files see (links, dashboards, flows, other overlays)
    allmodels = {m: (app, p, merge_overlay(mm, site, m)) for m, (app, p, mm) in allmodels.items()}
    for name, a in apps.items():
        if only and name not in only:
            continue
        man = a["manifest"]
        reqs = set(man.get("requires", {})) | set(man.get("optional", {}))
        mods = [k for k, u in apps.items() if u["kind"] in ("module", "legacy")]  # modules and 0.4 units
        for key in ("requires", "modules") if a["kind"] != "legacy" else ():
            deps = man.get(key)
            for k in deps if isinstance(deps, dict) else {}:
                if k == "rangka" and key == "requires":
                    continue
                if k not in mods:
                    rep.add("error", a["app_path"], f"{key}/{k}", "unknown_module", f'"{k}" is not a module{suggest(k, mods)}')
                elif not satisfies(apps[k]["manifest"].get("version"), deps[k]):
                    rep.add("error", a["app_path"], f"{key}/{k}", "version_mismatch", f'"{k}" is {apps[k]["manifest"].get("version")}; this needs {deps[k]}')
        if a["kind"] == "legacy" and isinstance(man.get("requires"), dict):
            for k in man["requires"]:
                if k in apps and apps[k]["kind"] == "app":
                    rep.add("error", a["app_path"], f"requires/{k}", "requires_app", f'"{k}" is an app; a unit can require modules only (contract 0001)')
        if a["kind"] == "app":
            listed = man.get("modules") if isinstance(man.get("modules"), dict) else {}
            reqs = set(closure(apps, [k for k in listed if k in mods])) | set(man.get("optional", {}))
        if a["kind"] == "site":  # the company module sees every unit (contract 0016)
            reqs = set(apps)
        visible = {m: v for m, v in allmodels.items() if v[0] == name or v[0] in reqs}
        roles = set().union(*[apps[x]["roles"] for x in [name, *reqs] if x in apps])
        hooks = CORE_HOOKS | set(a["manifest"].get("hooks", []))
        for gi, g in enumerate(a["manifest"].get("menu", [])):
            for i, it in enumerate(g.get("items", [])):
                # a sub-menu {label, items} lists its models one level down (contract 0037)
                subs = [(f"menu/{gi}/items/{i}/items/{j}", x) for j, x in enumerate(it.get("items", []))] if isinstance(it, dict) else [(f"menu/{gi}/items/{i}", it)]
                for where, m in subs:
                    if isinstance(m, str) and m not in visible:
                        rep.add("error", a["app_path"], where, "unknown_model", f'"{m}" is not a model in this app or its dependencies{suggest(m, visible)}')
        for mname, (p, m) in a["models"].items():
            fields = {f["name"]: f for f in m.get("fields", []) if "name" in f}
            known = set(fields) | SYSTEM_FIELDS
            seen = set()
            dev_computed = device_computed(mname, m, visible)
            for i, f in enumerate(m.get("fields", [])):
                n = f.get("name")
                if n in seen:
                    rep.add("error", p, f"fields/{i}", "duplicate_field", f'"{n}" is declared twice')
                seen.add(n)
                if n in RESERVED_FIELDS:
                    rep.add("error", p, f"fields/{i}/name", "reserved_field", f'"{n}" is a system column of the kernel; pick another name')
                if "money_of" in f:
                    continue  # a generated IDR twin (contract 0013): nothing written to check
                for key in ("to", "of"):
                    t = f.get(key)
                    if t and t not in visible:
                        rep.add("error", p, f"fields/{i}/{key}", "unknown_model", f'"{t}" is not a model in this app or its dependencies{suggest(t, visible)}')
                check_set_once(rep, p, i, f, m.get("is_child") is True)
                check_on_delete(rep, p, i, f, m)
                check_field_keys(rep, p, f"fields/{i}", ftype_str(f), f, None)
                check_multilink(rep, p, i, f, mname, m, visible)
                if "track_changes" in f and f.get("type") == "table":
                    rep.add("error", p, f"fields/{i}/track_changes", "track_changes_table", "track_changes on a table field: set it on the fields of the child model (contract 0101)")
                check_personal(rep, p, i, f)
                check_mask(rep, p, i, f)
                if f.get("of") in visible and not visible[f["of"]][2].get("is_child"):
                    rep.add("error", p, f"fields/{i}/of", "not_child", f'"{f["of"]}" must set is_child: true to be used in a table field')
                for pk in f.get("peek", []):
                    tm = visible.get(f.get("to"))
                    if tm and pk not in {x["name"] for x in tm[2].get("fields", [])} | SYSTEM_FIELDS:
                        rep.add("error", p, f"fields/{i}/peek", "unknown_field", f'"{pk}" is not a field of {f["to"]}')
                    elif tm and no_value_type(field_type_in(tm[2], pk)):
                        rep.add("error", p, f"fields/{i}/peek", "no_value_field", no_value_msg(f"{f['to']}.{pk}", field_type_in(tm[2], pk)))
                if f.get("relative_to") and f["relative_to"] not in fields:
                    rep.add("error", p, f"fields/{i}/relative_to", "unknown_field", f'"{f["relative_to"]}" is not a field')
                for key in ("default", "compute", "depends_on", "required_if", "read_only_if"):
                    if key in f:
                        check_expr(rep, p, f"fields/{i}/{key}", f[key], m, with_parent(mname, m, fields, visible), visible)
                        if isinstance(f[key], str) and re.search(r"\brandom_code\s*\(", f[key]):
                            rep.add("error", p, f"fields/{i}/{key}", "flow_only_function", "`random_code()` gives a new value every time; use it in a flow's create or update, not in a field")
                        check_edi_model_call(rep, p, f"fields/{i}/{key}", f[key])
                        if key != "depends_on" and dev_computed:
                            check_server_only(rep, p, f"fields/{i}/{key}", f[key], fields)
                check_money(rep, p, mname, m, i, f, fields, visible)
            if m.get("title_field") and m["title_field"] not in fields:
                rep.add("error", p, "title_field", "unknown_field", f'"{m["title_field"]}" is not a field{suggest(m["title_field"], fields)}')
            elif m.get("title_field") and no_value_type(ftype_str(fields[m["title_field"]])):
                rep.add("error", p, "title_field", "no_value_field", no_value_msg(m["title_field"], ftype_str(fields[m["title_field"]])))
            for i, r in enumerate(m.get("rules", [])):
                check_expr(rep, p, f"rules/{i}/check", r.get("check", ""), m, fields, visible)
                check_edi_model_call(rep, p, f"rules/{i}/check", r.get("check", ""))
            for i, ac in enumerate(m.get("actions", [])):
                if "flow" not in ac and ac.get("hook") not in hooks:  # a flow action has no hook (contract 0139 §5)
                    rep.add("error", p, f"actions/{i}/hook", "unknown_hook", f'"{ac.get("hook")}" is not declared in app.rk hooks or core')
                if "if" in ac:
                    check_expr(rep, p, f"actions/{i}/if", ac["if"], m, fields, visible)
            for key in ("on_submit", "on_cancel"):
                for i, hk in enumerate(m.get(key, [])):
                    if hk not in hooks:
                        rep.add("error", p, f"{key}/{i}", "unknown_hook", f'"{hk}" is not declared in app.rk hooks or core')
            if m.get("on_submit") and not m.get("is_submittable"):
                rep.add("error", p, "on_submit", "not_submittable", "on_submit hooks need is_submittable: true")
            if m.get("append_only") is True and m.get("is_submittable") is True:
                rep.add("error", p, "append_only", "append_only_submittable", "an append_only ledger is not a document: drop is_submittable (contract 0026)")
            if m.get("append_only") is True and m.get("is_child") is True:
                rep.add("error", p, "append_only", "append_only_child", "child rows are saved through their parent: mark the ledger model itself append_only (contract 0026)")
            if "track_changes" in m and m.get("is_child") is True:
                rep.add("error", p, "track_changes", "track_changes_child", "a child model's rows are part of their document's history: set track_changes on the document model (contract 0101)")
            if "sensitive" in m and m.get("is_child") is True:
                rep.add("error", p, "sensitive", "sensitive_child", "a child model's rows are read with their document: set sensitive on the document model (contract 0123)")
            if "trash" in m and m.get("is_child") is True:
                rep.add("error", p, "trash", "trash_child", "a child model's rows go to Sampah with their document: set trash on the document model (contract 0104)")
            if isinstance(m.get("stock"), dict):
                check_stock(rep, p, mname, m, fields, visible)
            if "valuation" in m:
                check_valuation(rep, p, mname, m, fields, visible)
            for i, pr in enumerate(m.get("permissions", [])):
                if pr.get("role") == MEMBER_ROLE:
                    check_member_grant(rep, p, i, pr)
                    continue
                if pr.get("role") not in roles:
                    rep.add("warn", p, f"permissions/{i}/role", "unknown_role", f'role "{pr.get("role")}" has no file in roles/ (it must exist at install)')
            check_workflow(rep, p, m, fields, visible)
            check_tree_single(rep, p, mname, m, fields, visible)
            check_rename(rep, p, m, fields)
            check_dynamic_link(rep, p, m, fields, visible)
            approval_names = set()
            for i, am in enumerate(m.get("approvals", [])):
                if not isinstance(am, dict):
                    continue
                on = am.get("on")
                if on in ("submit", "cancel"):
                    if not m.get("is_submittable"):
                        rep.add("error", p, f"approvals/{i}/on", "not_submittable", f"approvals on {on} need is_submittable: true")
                elif on not in [ac.get("name") for ac in m.get("actions", [])]:
                    rep.add("error", p, f"approvals/{i}/on", "unknown_verb", f'"{on}" is not submit, cancel or an action of this model')
                if am.get("name") in approval_names:
                    rep.add("error", p, f"approvals/{i}/name", "duplicate_approval", f'"{am.get("name")}" is declared twice')
                approval_names.add(am.get("name"))
                if "when" in am:
                    check_expr(rep, p, f"approvals/{i}/when", am["when"], m, fields, visible)
                for j, r in enumerate(am.get("approvers", [])):
                    if r not in roles:
                        rep.add("warn", p, f"approvals/{i}/approvers/{j}", "unknown_role", f'role "{r}" has no file in roles/ (it must exist at install)')
            check_assign_rules(rep, p, m.get("assign") if isinstance(m.get("assign"), list) else [], m.get("is_child") is True, set(),
                               lambda where, e: check_expr(rep, p, where, e, m, fields, visible), roles)  # contract 0150
            views = m.get("views", {})
            for i, c in enumerate(views.get("list", {}).get("columns", [])):
                if c not in known:
                    rep.add("error", p, f"views/list/columns/{i}", "unknown_field", f'"{c}" is not a field{suggest(c, known)}')
                elif no_value_type(ftype_str(fields.get(c))):
                    rep.add("error", p, f"views/list/columns/{i}", "no_value_field", no_value_msg(c, ftype_str(fields.get(c))))
            kb = views.get("kanban")
            if kb:
                g = fields.get(kb.get("group_by"))
                if not g:
                    rep.add("error", p, "views/kanban/group_by", "unknown_field", f'"{kb.get("group_by")}" is not a field')
                elif g.get("type") != "select":
                    rep.add("error", p, "views/kanban/group_by", "bad_group_by", f'kanban columns need a select field; "{g["name"]}" is {g.get("type")}')
                for k in ["title", "sum", *kb.get("card", [])]:
                    v = kb.get(k) if k in ("title", "sum") else k
                    if v and v not in known:
                        rep.add("error", p, "views/kanban", "unknown_field", f'"{v}" is not a field{suggest(v, known)}')
                if kb.get("sum") in fields and fields[kb["sum"]].get("type") not in ("currency", "int", "float"):
                    rep.add("error", p, "views/kanban/sum", "not_numeric", f'"{kb["sum"]}" cannot be summed')
            check_cal_gantt(rep, p, mname, m, fields)
            check_gallery(rep, p, m, fields)
            placed = set()
            for i, s in enumerate(views.get("form", {}).get("layout", [])):
                names = list(s.get("fields", [])) + [n for col in s.get("columns", []) for n in col]
                for n in names:
                    if n not in fields:
                        rep.add("error", p, f"views/form/layout/{i}", "unknown_field", f'"{n}" is not a field{suggest(n, fields)}')
                    elif n in placed:
                        rep.add("warn", p, f"views/form/layout/{i}", "placed_twice", f'"{n}" appears twice in the form')
                    placed.add(n)
            check_cycles(rep, p, fields)
        listed = a["manifest"].get("dashboards", [])
        for i, dn in enumerate(listed):
            if dn not in a["dashboards"]:
                rep.add("error", a["app_path"], f"dashboards/{i}", "unknown_dashboard", f'"{dn}" has no file dashboards/{dn}.rk{suggest(dn, a["dashboards"])}')
        for dname, (p, db) in a["dashboards"].items():
            if dname not in listed:
                rep.add("warn", p, "name", "unlisted_dashboard", f'add "{dname}" to dashboards in app.rk or nobody can open it')
            check_dashboard(rep, p, db, visible, set(a["manifest"].get("optional", {})), allmodels, name)
    validate_more(rep, V, root, apps, allmodels, only, site, connectors)
    return rep


def twin_name(field):
    return field + "_idr"


def with_twins(fields):
    """fields plus, at the end, the read-only IDR twin of every money field whose twin name is not declared."""
    declared = {f.get("name") for f in fields if isinstance(f, dict) and isinstance(f.get("name"), str)}
    out = list(fields)
    for f in fields:
        n = f.get("name") if isinstance(f, dict) else None
        if not isinstance(n, str) or not n or f.get("type") != "money" or twin_name(n) in declared:
            continue
        declared.add(twin_name(n))
        tw = {"name": twin_name(n), "type": "currency", "read_only": True, "money_of": n}
        if isinstance(f.get("label"), dict):
            tw["label"] = {k: f"{x} (IDR)" for k, x in f["label"].items()}
        out.append(tw)
    return out


def resolve_doc(mname, m, fields, name, visible, child_first):
    """Field `name` on the model when it is not a child. A child resolves it on every visible model with a table
    of it (sorted by name), after first trying itself when child_first is set (currency_field; rate_field is never
    read from the child). Returns ([(model, field)], first model that lacks it or None)."""
    child = m.get("is_child")
    if name in fields and (child_first or not child):
        return [(mname, fields[name])], None
    if not child:
        return [], mname
    parents = sorted(pn for pn, v in visible.items()
                     if any(f.get("type") == "table" and f.get("of") == mname for f in v[2].get("fields", []) if "name" in f))
    if not parents:
        return [], mname
    found = []
    for pn in parents:
        pf = {f["name"]: f for f in visible[pn][2].get("fields", []) if "name" in f}
        if name not in pf:
            return [], pn
        found.append((pn, pf[name]))
    return found, None


def check_money(rep, p, mname, m, i, f, fields, visible):
    n = f.get("name")
    if f.get("type") == "money":
        cf = f.get("currency_field")
        if isinstance(cf, str):
            found, missing = resolve_doc(mname, m, fields, cf, visible, True)
            if missing:
                rep.add("error", p, f"fields/{i}/currency_field", "bad_currency_field", f'"{cf}" is not a field of {missing}')
            else:
                for _, c in found:
                    if c.get("type") not in ("select", "data", "link"):
                        rep.add("error", p, f"fields/{i}/currency_field", "bad_currency_field", f'currency field "{cf}" must be select, data or link; it is {c.get("type")}')
                        break
        rate = f.get("rate_field") if isinstance(f.get("rate_field"), str) and f.get("rate_field") else "rate"
        found, missing = resolve_doc(mname, m, fields, rate, visible, False)
        for doc, c in found:
            if not missing and c.get("type") not in ("float", "currency", "int"):
                missing = doc
        if missing:
            rep.add("error", p, f"fields/{i}", "missing_rate_field", f'money fields need a rate field "{rate}" (float, currency or int) on {missing}')
    if "money_of" not in f and isinstance(n, str) and len(n) > 4 and n.endswith("_idr"):
        mf = fields.get(n[:-4])
        if mf and mf.get("type") == "money":
            rep.add("error", p, f"fields/{i}", "twin_clash", f'"{n}" is generated for money field "{n[:-4]}"; rename it')


NUMERIC = ("currency", "int", "float", "percent")
GROUPABLE = ("select", "link", "check", "date", "data")
STACKABLE = ("select", "link", "check", "data")  # stack_by of a stacked bar (contract 0122 §1)
SHARE_CHARTS = ("donut", "pie", "percent_bar", "stacked_bar")  # charts of shares (contract 0122 §5 share_aggregate)


SOURCE_WIDGET_BANNED = ("model", "field", "filter", "group_by", "grain", "period", "aggregate", "sort", "columns", "chart", "stack_by")


def check_dashboard(rep, p, db, visible, optional, allmodels, app):
    seen = set()
    any_period = any_outlet = False  # a widget the date_range / outlet filter moves (contract 0122 §5)
    for i, w in enumerate(db.get("widgets", [])):
        at = f"widgets/{i}"
        if w.get("name") in seen:
            rep.add("error", p, f"{at}/name", "duplicate_widget", f'widget "{w.get("name")}" appears twice')
        seen.add(w.get("name"))
        if isinstance(w.get("if"), str):  # settings.<model>.<field> names a visible single model (contract 0163 §1)
            check_settings_refs(rep, p, f"{at}/if", w["if"], {}, visible)
        if w.get("source"):
            # a source widget reads the kernel's own queue, not a model (contract 0066 as built)
            for k in SOURCE_WIDGET_BANNED:
                if k in w:
                    rep.add("error", p, f"{at}/{k}", "source_conflict", f"a widget with source: {w['source']} reads the kernel's queue and takes no {k}")
            continue
        mn = w.get("model") or ""  # a widget without model: "" in the message, as the Go validator
        if mn not in visible:
            owner = allmodels.get(mn, (None,))[0]
            if owner in optional:
                if "app_installed('" + owner + "')" not in (w.get("if") or ""):
                    rep.add("error", p, f"{at}/model", "optional_model", f'"{mn}" comes from optional app "{owner}"; add  if: app_installed(\'{owner}\')')
                m = allmodels[mn][2]
            else:
                rep.add("error", p, f"{at}/model", "unknown_model", f'"{mn}" is not a model in this app or its dependencies{suggest(mn or "", visible)}')
                continue
        else:
            m = visible[mn][2]
            owner = visible[mn][0]
            if owner in optional and owner != app and "app_installed('" + owner + "')" not in (w.get("if") or ""):
                rep.add("error", p, f"{at}/model", "optional_model", f'"{mn}" comes from optional app "{owner}"; add  if: app_installed(\'{owner}\')')
        if m.get("single") is True and w.get("type") == "chart":
            rep.add("error", p, f"{at}/model", "widget_single_model", f"{mn} is a single (settings) model: it holds one record, so a chart has nothing to group; show its value in a number widget (contract 0112)")
        fields = {f["name"]: f for f in m.get("fields", []) if "name" in f}
        known = set(fields) | SYSTEM_FIELDS

        def need(key, val, kinds=None, what=""):
            if val is None:
                return None
            if val not in known:
                rep.add("error", p, f"{at}/{key}", "unknown_field", f'"{val}" is not a field of {mn}{suggest(val, known)}')
                return None
            f = fields.get(val)
            if f and no_value_type(f.get("type")):  # contract 0111 §2, §4: never an axis, a value, a column or a sort
                rep.add("error", p, f"{at}/{key}", "no_value_field", no_value_msg(val, f.get("type")))
                return None
            if kinds and f and f.get("type") not in kinds:
                rep.add("error", p, f"{at}/{key}", "bad_field_type", f'"{val}" is {f.get("type")}; {what}')
            return f
        agg = w.get("aggregate", "count")
        need("field", w.get("field"), NUMERIC if agg != "count" else None, f"{agg} needs a number field ({', '.join(NUMERIC)})")
        chart = w.get("chart") if isinstance(w.get("chart"), str) else ""
        if chart == "heatmap":
            # day of the week by hour of a datetime (contract 0122 §1)
            g = need("group_by", w.get("group_by"), None, "")
            gb = w.get("group_by")
            if gb is not None and gb in known:
                ok = (g is not None and g.get("type") == "datetime") or (g is None and gb in ("created_at", "modified_at"))
                if not ok:
                    typ = g.get("type") if g is not None else "a system field"
                    rep.add("error", p, f"{at}/group_by", "heatmap_needs_datetime", f'a heatmap groups by a datetime field (day of week by hour); "{gb}" is {typ}')
        else:
            g = need("group_by", w.get("group_by"), GROUPABLE, "group by a select, link, check, date or data field")
        if w.get("grain") and (not g or g.get("type") != "date"):
            rep.add("error", p, f"{at}/grain", "grain_without_date", "grain only applies when group_by is a date field")
        if chart != "heatmap" and g and g.get("type") == "date" and not w.get("grain"):
            rep.add("warn", p, f"{at}/grain", "missing_grain", "date grouping without grain uses one bar per day; set grain: week or month")
        if chart in ("line", "area") and g and g.get("type") != "date":
            rep.add("warn", p, f"{at}/chart", "line_without_time", f"{chart} charts read as a trend over time; group by a date field or use bar")
        need("stack_by", w.get("stack_by"), STACKABLE, "stack by a select, link, check or data field")
        if w.get("stack_by") is not None and chart != "stacked_bar":
            rep.add("warn", p, f"{at}/stack_by", "ignored", "stack_by only applies to chart: stacked_bar")
        if chart in SHARE_CHARTS and agg in ("avg", "min", "max"):
            rep.add("warn", p, f"{at}/aggregate", "share_aggregate", f"{chart} shows shares of a total; {agg} values do not add up, use count or sum")
        if isinstance(w.get("period"), str) and w.get("period"):
            any_period = True
        if mn == "outlet" or any(f.get("type") == "link" and f.get("to") == "outlet" for f in fields.values()):
            any_outlet = True
        need("period", w.get("period"), ("date", "datetime"), "period needs a date field")
        for j, c in enumerate(w.get("columns", [])):
            need(f"columns/{j}", c)
        srt = (w.get("sort") or "").lstrip("-")
        if srt and not (w.get("type") == "chart" and srt in ("value", "label")):
            need("sort", srt)
        if w.get("type") == "number" and w.get("group_by"):
            rep.add("warn", p, f"{at}/group_by", "ignored", "number widgets ignore group_by")
        if "filter" in w:
            check_expr(rep, p, f"{at}/filter", w["filter"], m, fields, visible)
    for i, fv in enumerate(db.get("filters") or [] if isinstance(db.get("filters"), list) else []):
        at = f"filters/{i}"
        if fv == "outlet":
            if "outlet" not in visible:
                rep.add("error", p, at, "no_outlet_model", "the outlet filter needs the model outlet in this app or its dependencies")
            elif not any_outlet:
                rep.add("warn", p, at, "filter_unused", "no widget follows the outlet filter: none of their models is outlet or links to it")
        elif fv == "date_range":
            if not any_period:
                rep.add("warn", p, at, "filter_unused", "no widget follows the date_range filter: give a widget period: <date field>")


def with_parent(mname, m, fields, visible):
    """fields plus the name parent for a child model's field expressions (contract 0069 §2): a pseudo-field of type
    "parent" listing the visible documents with a table of the model, sorted. A real field named parent wins."""
    if not m.get("is_child") or "parent" in fields:
        return fields
    parents = sorted(pn for pn, v in visible.items()
                     if any(f.get("type") == "table" and f.get("of") == mname for f in v[2].get("fields", []) if isinstance(f, dict) and "name" in f))
    return {**fields, "parent": {"type": "parent", "parents": parents}}


def check_expr(rep, p, where, expr, m, fields, visible):
    if expr.count("(") != expr.count(")"):
        rep.add("error", p, where, "cel_syntax", f"unbalanced parentheses in `{expr}`")
        return
    for kind, head, member in idents(expr):
        if kind == "fn":
            if head not in FUNCTIONS:
                rep.add("error", p, where, "unknown_function", f'`{head}()` is not a CEL or Rangka function{suggest(head, FUNCTIONS)}')
            continue
        if head in GLOBALS and head not in fields:  # a field wins over a global, as at run time
            continue
        if head not in fields and head not in SYSTEM_FIELDS:
            rep.add("error", p, where, "unknown_field", f'`{head}` in `{expr}` is not a field{suggest(head, fields)}')
            continue
        f = fields.get(head)
        if f and f.get("type") == "parent":
            if not member:
                continue
            for pn in f["parents"]:
                target = {x["name"] for x in visible[pn][2].get("fields", []) if isinstance(x, dict) and "name" in x} | SYSTEM_FIELDS
                if member not in target:
                    rep.add("error", p, where, "unknown_field", f'`parent.{member}`: {pn} has no field "{member}"{suggest(member, target)}')
                    break
            continue
        if f and no_value_type(ftype_str(f)):
            rep.add("error", p, where, "no_value_field", no_value_msg(head, ftype_str(f)))
            continue
        if member and f and f.get("type") == "link" and f.get("to") in visible:
            target = {x["name"] for x in visible[f["to"]][2].get("fields", [])} | SYSTEM_FIELDS
            if member not in target:
                rep.add("error", p, where, "unknown_field", f'`{head}.{member}`: {f["to"]} has no field "{member}"{suggest(member, target)}')
            elif no_value_type(field_type_in(visible[f["to"]][2], member)):
                rep.add("error", p, where, "no_value_field", no_value_msg(f"{head}.{member}", field_type_in(visible[f["to"]][2], member)))
    check_settings_refs(rep, p, where, expr, fields, visible)
    check_methods(rep, p, where, expr)
    for var, rng, member in loop_refs(expr):
        f = fields.get(rng)
        if f and f.get("type") == "table" and f.get("of") in visible:
            target = {x["name"] for x in visible[f["of"]][2].get("fields", []) if isinstance(x, dict) and "name" in x} | SYSTEM_FIELDS
            if member not in target:
                rep.add("error", p, where, "unknown_field", f'`{var}.{member}`: {f["of"]} has no field "{member}"{suggest(member, target)}')
            elif no_value_type(field_type_in(visible[f["of"]][2], member)):
                rep.add("error", p, where, "no_value_field", no_value_msg(f"{var}.{member}", field_type_in(visible[f["of"]][2], member)))
    for m_ in re.finditer(r"option\(\s*'(\w+)'", expr):
        f = fields.get(m_.group(1))
        if not f or f.get("type") != "select":
            rep.add("error", p, where, "bad_option", f'option() needs a select field; "{m_.group(1)}" is not one')


def field_type_in(m, name):
    """The type of the field name of model m ("" when it has none); the last declaration wins, as fieldMap."""
    t = ""
    for x in m.get("fields", []) if isinstance(m.get("fields"), list) else []:
        if isinstance(x, dict) and "name" in x and x["name"] == name:
            t = ftype_str(x)
    return t


def check_cycles(rep, p, fields):
    deps = {}
    for n, f in fields.items():
        if f.get("compute"):
            ds = []
            for k, h, _ in idents(f["compute"]):
                if k == "ref" and h in fields and h not in ds:
                    ds.append(h)
            deps[n] = ds
    state = {}

    def visit(n, path):
        if state.get(n) == 1:
            rep.add("error", p, f"fields/{n}/compute", "compute_cycle", " → ".join(path + [n]))
            return
        if state.get(n) == 2 or n not in deps:
            return
        state[n] = 1
        for d in deps[n]:
            visit(d, path + [n])
        state[n] = 2

    for n in deps:
        visit(n, [])



# ---------- pass 3 (v0.1): flows, roles, connectors, site, overlays

FLOW_EVENTS = ("created", "updated", "submitted", "cancelled", "deleted", "transitioned", "changed", "date")
TOKENS_JSON = os.path.join(HERE, "..", "web", "design-system", "tokens.json")
TEMPLATES_DIR = os.path.join(HERE, "..", "templates")


def schema_errors(rep, V, kind, p, data):
    for e in sorted(V[kind].iter_errors(data), key=lambda e: list(map(str, e.absolute_path))):
        rep.add("error", p, "/".join(map(str, e.absolute_path)) or "(root)", "schema", e.message if len(e.message) < 160 else e.message[:157] + "…")


def parens(rep, p, where, expr):
    if isinstance(expr, str) and expr.count("(") != expr.count(")"):
        rep.add("error", p, where, "cel_syntax", f"unbalanced parentheses in `{expr}`")
    elif isinstance(expr, str):
        check_methods(rep, p, where, expr)


def kind_of(path):
    first = open(path, encoding="utf-8").readline()
    i = first.find("$schema=")
    return first[i + 8:].strip().rsplit("/", 1)[-1][:-5] if i >= 0 else ""


def _strings(x):
    if isinstance(x, str):
        yield x
    elif isinstance(x, dict):
        for v in x.values():
            yield from _strings(v)
    elif isinstance(x, list):
        for v in x:
            yield from _strings(v)


def url_host(url):
    """The host of a request URL, as kernel meta.urlHost reads it: after the scheme, before /, ?, #, user@ and :port."""
    rest = url.split("://", 1)[1] if "://" in url else url
    for sep in "/?#":
        rest = rest.split(sep, 1)[0]
    rest = rest.rsplit("@", 1)[-1]
    if not rest.startswith("["):
        rest = rest.split(":", 1)[0]
    return rest.lower()


def url_authority(url):
    """kernel meta.URLAuthority: after the scheme, before /, ? and #, user info and port included, lower case."""
    rest = url.split("://", 1)[1] if "://" in url else url
    for sep in "/?#":
        rest = rest.split(sep, 1)[0]
    return rest.lower()


def auth_authority(url):
    """kernel meta.authAuthority: the authority is templated with {auth.<field>} placeholders only (contracts 0082, 0084)."""
    a = url_authority(url)
    return "{" in a and not any(ch in re.sub(r"\{auth\.[a-z0-9_]+\}", "x", a) for ch in "{}")


# kernel meta.plainAuthority: optional user info, a name of letters, digits, dots and hyphens, an optional numeric port
PLAIN_AUTHORITY = re.compile(r"^([^@/\\\[\]{}]*@)?[A-Za-z0-9.-]+(:[0-9]+)?$")


def token_url_host(url):
    """kernel meta.TokenURLHost: the host as url_host reads it, and whether the authority is plain."""
    rest = url.split("://", 1)[1] if "://" in url else url
    for sep in "/?#":
        rest = rest.split(sep, 1)[0]
    return url_host(url), PLAIN_AUTHORITY.fullmatch(rest) is not None


def host_private(host):
    """kernel meta.HostPrivate: an IP literal, localhost, *.localhost, *.local, *.internal, or a name without a dot."""
    h = host.strip().lower().removesuffix(".")
    h = h.removeprefix("[").removesuffix("]")
    try:
        ipaddress.ip_address(h)
        return True
    except ValueError:
        pass
    return h == "localhost" or h.endswith((".localhost", ".local", ".internal")) or "." not in h


def sensitive_field(f):
    """A money field (money: true; currency and money typed fields unless money: false) or a stock field (stock: true)."""
    if not isinstance(f, dict):
        return False
    if isinstance(f.get("money"), bool):
        if f["money"]:
            return True
    elif f.get("type") in ("currency", "money"):
        return True
    return f.get("stock") is True


def sensitive_model(fields):
    return any(sensitive_field(f) for f in (fields if isinstance(fields, list) else []))


MONEY_PORTS = ("payment.", "bank.", "tax.")


def money_declared(c):
    """Contract 0033 section 4: money: true, or a provided port under payment., bank. or tax."""
    prov = c.get("provides")
    return c.get("money") is True or (isinstance(prov, dict) and any(str(k).startswith(MONEY_PORTS) for k in prov))


def money_by_flow(connector, flows, sensitive, mapping_target=None):
    """A flow with on: <connector>.<trigger> or a call: <connector>.<action> step that creates or updates a model
    for which sensitive(model) holds. An update or delete counts when its variable was bound (find, find_all, create,
    for_each over such a variable, set from such a variable) to such a model earlier in the flow (one of an unbound
    variable fails closed and counts); a run_flow step fails closed; the doc of a record event is the on model. A map: step writes its mapping's target (mapping_target by name;
    unknown fails closed). Twin of meta.MoneyByFlow."""
    prefix = connector + "."
    for f in flows:
        on = f.get("on") if isinstance(f.get("on"), str) else ""
        touches = on.startswith(prefix)
        st = {"calls": False, "written": [], "vars": {}, "unresolved": False}

        def bind(v, m):
            if v and m:
                st["vars"].setdefault(v, set()).add(m)

        def walk(steps):
            for s in steps if isinstance(steps, list) else []:
                if not isinstance(s, dict):
                    continue
                as_ = s.get("as") if isinstance(s.get("as"), str) else ""
                if isinstance(s.get("call"), str) and s["call"].startswith(prefix):
                    st["calls"] = True
                for k in ("find", "find_all"):
                    if isinstance(s.get(k), str) and s[k]:
                        bind(as_, s[k])
                # for_each over a bare variable bound to models: as: holds records of those models; any other list
                # expression leaves as: unbound, so an update of it fails closed
                src = s.get("for_each") if isinstance(s.get("for_each"), str) else ""
                if re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", src):
                    for m in sorted(st["vars"].get(src, ())):
                        bind(as_, m)
                if isinstance(s.get("create"), str) and s["create"]:
                    st["written"].append(s["create"])
                    bind(as_, s["create"])
                if isinstance(s.get("map"), str) and s["map"]:
                    target = mapping_target(s["map"]) if mapping_target else ""
                    if not target:
                        st["unresolved"] = True
                    else:
                        st["written"].append(target)
                        bind(as_, target)
                # a delete (contract 0117 §2) writes the record its variable holds, as an update does
                for k in ("update", "delete"):
                    if isinstance(s.get(k), str) and s[k]:
                        if not st["vars"].get(s[k]):
                            st["unresolved"] = True
                        st["written"].extend(sorted(st["vars"].get(s[k], ())))
                # set: {v: w} with a bare variable w: v holds what w holds (contract 0117 §3)
                if s.get("create") is None and s.get("update") is None and isinstance(s.get("set"), dict):
                    for v in sorted(s["set"]):
                        src = s["set"][v] if isinstance(s["set"][v], str) else ""
                        if re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", src):
                            for m in sorted(st["vars"].get(src, ())):
                                bind(v, m)
                # run_flow (contract 0117 §4): the other flow's writes are not followed here, so it fails closed
                if isinstance(s.get("run_flow"), str) and s["run_flow"]:
                    st["unresolved"] = True
                # an exchange rate (contract 0159 §4) changes the base amount of every foreign document saved after it
                if s.get("fx_rate") is not None:
                    st["unresolved"] = True
                for k in ("then", "else", "do", "on_fail"):
                    walk(s.get(k))

        if "." in on and not touches:
            bind("doc", on.split(".", 1)[0])
        walk(f.get("steps"))
        if (touches or st["calls"]) and (st["unresolved"] or any(sensitive(m) for m in st["written"])):
            return True
    return False


def money_touching(connector, c, flows, sensitive, mapping_target=None):
    """Contract 0033 section 4; twin of Registry.MoneyTouching."""
    return money_declared(c) or money_by_flow(connector, flows, sensitive, mapping_target)


def check_company_connector(rep, p, cn, c, origin, dup, flows=None, allmodels=None, mapping_target=None):
    """Contracts 0033 section 2 and 0062 section 5: where a connector lives, public hosts, provenance."""
    company = cn.startswith("x_")
    if origin == "site" and not company:
        rep.add("error", p, "name", "company_connector_name", f'connector "{cn}" lives in the site, so its name must start with x_ (x_{cn}), contract 0033 §2')
    if origin == "shared" and company and not dup:
        rep.add("error", p, "name", "company_connector_name", f'connector "{cn}" starts with x_, so it belongs to the company and lives in the site, not in the shared connectors directory (contract 0033 §2)')
    if dup:
        rep.add("error", p, "name", "duplicate_connector", f'connector "{cn}" is in the shared connectors directory and in the site: keep one (contract 0033 §2)')
    if not company:
        return
    hosts = c.get("hosts") if isinstance(c.get("hosts"), list) else []
    if not hosts:
        rep.add("error", p, "(root)", "hosts_required", f'company connector "{cn}" must declare hosts: the domains it may call (contract 0033 §2)')
    for i, h in enumerate(hosts):
        if isinstance(h, str) and host_private(h) and private_network(c):
            rep.add("warn", p, f"hosts/{i}", "private_network", f'host "{h}" is on a private network: reachable only when the kernel\'s operator lists that network in RANGKA_CONNECTOR_PRIVATE_NETS, and every connection is audited (contract 0094 §3)')
        elif isinstance(h, str) and host_private(h):
            rep.add("error", p, f"hosts/{i}", "connector_host_private", f'host "{h}" is an IP address, localhost or a private name: a connector may only call public domains (contract 0033 §2)')
    exp = c.get("experimental")
    if not (isinstance(exp, dict) and isinstance(exp.get("source"), dict)):
        rep.add("warn", p, "(root)", "connector_source_missing", f'company connector "{cn}" has no experimental.source: say where the draft came from (contract 0062 §5)')
    # money_unflagged (contract 0033 section 4): a flow ties the connector to a model with money or stock fields, but money: true is missing
    if c.get("money") is not True and money_by_flow(cn, [flows[n][2] for n in sorted(flows or {})],
                                                    lambda m: m in (allmodels or {}) and sensitive_model(allmodels[m][2].get("fields")), mapping_target):
        rep.add("warn", p, "(root)", "money_unflagged", f'company connector "{cn}" is called or triggered by a flow that creates or updates a model with money or stock fields: add money: true so writes need the owner\'s confirmation (contract 0033 §4)')


def provided_by(c):
    """Contract 0063 section 2; twin of meta.ProvidedBy: experimental.provided_by until the key is released."""
    exp = c.get("experimental")
    return "host" if isinstance(exp, dict) and exp.get("provided_by") == "host" else "owner"


def check_certification(rep, p, cn, c):
    """Twin of meta.certification (contract 0079 §1): a verified connector has its date, an unofficial one its reason, a
    company connector is never verified, and the deprecated experimental.risk agrees with certification.tier."""
    cert = c.get("certification") if isinstance(c.get("certification"), dict) else None
    exp = c.get("experimental")
    risk = exp.get("risk") if isinstance(exp, dict) and isinstance(exp.get("risk"), dict) else None
    legacy = risk is not None and risk.get("level") == "unofficial"
    tier = cert.get("tier") if cert is not None and isinstance(cert.get("tier"), str) else ""
    if cert is not None and legacy and tier != "unofficial":
        rep.add("error", p, "certification/tier", "certification_conflict", f'connector "{cn}" is tier {pystr(cert.get("tier"))} but experimental.risk says unofficial: keep certification only (contract 0079 §1)')
    if cert is not None:
        if tier == "verified" and "verified_at" not in cert:
            rep.add("error", p, "certification", "certification_verified_date", f'connector "{cn}" is tier verified without verified_at: say the day the team ran it against the live vendor (contract 0079 §1)')
        elif tier != "verified":
            for k in ("verified_at", "verified_by"):
                if k in cert:
                    rep.add("error", p, "certification/" + k, "certification_verified_date", f'connector "{cn}" sets {k} but is tier {pystr(cert.get("tier"))}: only a verified connector has it (contract 0079 §1)')
        if tier == "unofficial" and cert.get("reason") is None and not (legacy and risk.get("reason") is not None):
            rep.add("error", p, "certification", "certification_reason_missing", f'connector "{cn}" is tier unofficial without a reason: say why the vendor may ban numbers or accounts (contract 0079 §1)')
        if tier == "verified" and cn.startswith("x_"):
            rep.add("error", p, "certification/tier", "certification_company", f'company connector "{cn}" cannot be tier verified: only the Rangka team verifies a catalogue connector (contract 0079 §1)')
    if tier == "unofficial":
        rep.add("warn", p, "certification/tier", "connector_unofficial", f'connector "{cn}" uses an unofficial API (certification.tier); numbers or accounts may be banned by the vendor')
    elif legacy and cert is None:
        rep.add("warn", p, "experimental/risk", "connector_unofficial", f'connector "{cn}" uses an unofficial API (experimental.risk); numbers or accounts may be banned by the vendor')
    if risk is not None:
        rep.add("warn", p, "experimental/risk", "experimental_risk_deprecated", f'connector "{cn}" uses experimental.risk: move it to certification: {{tier: unofficial, reason}} (contract 0079 §1)')


ENV_REF = re.compile(r"\{env\.([a-z_][a-z0-9_]*)\}")


def check_environments(rep, p, c):
    """Twin of meta.environments (contract 0079 §2): unique names, the same value keys everywhere, {env.x} names a
    declared key, and an action URL filled with each environment's values goes to a host in hosts:."""
    envs = c.get("environments") if isinstance(c.get("environments"), list) else []
    keys, first, seen, any_test = set(), None, set(), False
    for i, e in enumerate(envs):
        e = e if isinstance(e, dict) else {}
        n = e.get("name") if isinstance(e.get("name"), str) else ""
        if n and n in seen:
            rep.add("error", p, f"environments/{i}/name", "environment_duplicate", f'environment "{n}" is declared twice (contract 0079 §2)')
        seen.add(n)
        any_test = any_test or e.get("test") is True
        ks = sorted((e.get("values") if isinstance(e.get("values"), dict) else {}).keys())
        keys.update(ks)
        if i == 0:
            first = ks
        elif ks != first:
            rep.add("error", p, f"environments/{i}/values", "environment_values_mismatch", f'environment "{pystr(e.get("name"))}" has values [{", ".join(ks)}], the first environment has [{", ".join(first)}]: every environment declares the same keys (contract 0079 §2)')
    hosts = c.get("hosts") if isinstance(c.get("hosts"), list) else None
    if envs:
        if not any_test:
            rep.add("warn", p, "environments", "environment_no_test", "no environment is test: true, so a new install talks to the first one listed (contract 0079 §2)")
        if hosts is None:
            rep.add("error", p, "environments", "environment_host_undeclared", "a connector with environments lists every host of every environment in hosts: (contract 0079 §2)")
        if "mail" in c:
            rep.add("error", p, "environments", "environment_mail", "a mail connector cannot declare environments: its servers come from the mail: block (contract 0079 §2)")
    declared = {h.lower() for h in hosts or [] if isinstance(h, str)}
    for i, a in enumerate(c.get("actions") if isinstance(c.get("actions"), list) else []):
        req = a.get("request") if isinstance(a, dict) else None
        if not isinstance(req, dict):
            continue
        unknown = sorted({m for t in _strings(req) for m in ENV_REF.findall(t) if m not in keys})
        if unknown:
            rep.add("error", p, f"actions/{i}/request", "environment_value_unknown", f'action "{pystr(a.get("name"))}" uses {{env.{"}, {env.".join(unknown)}}}, which no environment declares (contract 0079 §2)')
            continue
        raw = req.get("url") if isinstance(req.get("url"), str) else ""
        if hosts is None or not ENV_REF.search(raw):
            continue
        for e in envs:
            e = e if isinstance(e, dict) else {}
            vals = e.get("values") if isinstance(e.get("values"), dict) else {}
            if any(not isinstance(vals.get(k), str) for k in ENV_REF.findall(raw)):
                continue  # environment_values_mismatch already says so
            host = url_host(ENV_REF.sub(lambda m: vals[m.group(1)], raw))
            if not host or "{" in host or "$" in host or host in declared:
                continue
            rep.add("error", p, f"actions/{i}/request/url", "environment_host_undeclared", f'action "{pystr(a.get("name"))}" goes to {host} in environment "{pystr(e.get("name"))}", which is not in hosts (contract 0079 §2)')


def check_host_connector(rep, p, cn, c):
    """Contract 0063 section 2: a host connector is a catalogue connector, and the host provides every auth field."""
    if provided_by(c) != "host":
        return
    if cn.startswith("x_"):
        rep.add("error", p, "experimental/provided_by", "host_connector_company", f'company connector "{cn}" cannot be provided_by: host: only a catalogue connector is served by the host (contract 0063 §2)')
    fields = (c.get("auth") or {}).get("fields") if isinstance(c.get("auth"), dict) else None
    for i, f in enumerate(fields if isinstance(fields, list) else []):
        if not isinstance(f, dict):
            continue
        if "default" in f:
            rep.add("error", p, f"auth/fields/{i}/default", "host_connector_fields", f'auth field "{pystr(f.get("name"))}" of host connector "{cn}" has a default: its value comes from the host only (contract 0063 §2)')
        if f.get("generate") is True:
            rep.add("error", p, f"auth/fields/{i}/generate", "host_connector_fields", f'auth field "{pystr(f.get("name"))}" of host connector "{cn}" is generated: its value comes from the host only (contract 0063 §2)')


def check_body_signature(rep, p, where, sg):
    """Contract 0002, refinement of 19 Nov 2026 (body-field signatures): field, concat and key come together, without
    header or lines; the hash is plain (no hmac- alg); concat uses the key, since a hash without the secret can be
    computed by anyone; a part's placeholders are {body.<path>} and {auth.<field>}. Contract 0086 §3: field with
    message (no concat) is an HMAC or public-key signature carried in the body."""
    if "field" not in sg and "concat" not in sg:
        return
    if "concat" not in sg and "message" in sg:
        for k in ("header", "lines"):
            if k in sg:
                rep.add("error", p, f"{where}/{k}", "verify_body_signature", f"a body signature (field) takes no {k} (contract 0086)")
        return
    field = sg.get("field") if isinstance(sg.get("field"), str) else ""
    key = (sg.get("key") if isinstance(sg.get("key"), str) else "").strip().removeprefix("auth.")
    parts = sg.get("concat")
    if not field or not isinstance(parts, list) or not parts or not all(isinstance(x, str) for x in parts) or not key:
        rep.add("error", p, where, "verify_body_signature", "a body signature needs field, key and either concat (a list of text parts) or message (contracts 0002, 0086)")
        return
    for k in ("header", "lines"):
        if k in sg:
            rep.add("error", p, f"{where}/{k}", "verify_body_signature", f"a body signature (field, concat) takes no {k} (contract 0002)")
    alg = sg.get("alg")
    if isinstance(alg, str) and alg and alg not in ("sha1", "sha256", "sha512", "md5"):
        rep.add("error", p, f"{where}/alg", "verify_body_signature", f'a body signature is a plain hash of the parts: alg sha1, sha256, sha512 or md5, not "{alg}" (contract 0002)')
    enc = sg.get("encoding")
    if isinstance(enc, str) and enc and enc not in ("hex", "base64"):
        rep.add("error", p, f"{where}/encoding", "verify_body_signature", f'a body signature is hex or base64, not "{enc}" (contract 0002)')
    uses_key = False
    for j, part in enumerate(parts):
        for ph in re.findall(r"\{[^{}]*\}", part):
            if not re.fullmatch(r"\{(auth|body)\.[A-Za-z0-9_.-]+\}", ph):
                rep.add("error", p, f"{where}/concat/{j}", "verify_body_signature", f'unknown placeholder "{ph}": a part takes {{body.<path>}} and {{auth.<field>}} (contract 0002)')
            elif ph == "{auth." + key + "}":
                uses_key = True
    if not uses_key:
        rep.add("error", p, f"{where}/concat", "verify_concat_no_key", f"verify.signature.concat must use {{auth.{key}}}: a hash without the secret can be computed by anyone (contract 0002)")


def check_composed_sign(rep, p, sg, names, secret):
    """Contract 0085: auth.sign.value holds {signature} once, never with prefix and never with a secret auth field;
    {signature} appears nowhere else; an HTTP version is the {request.http_version} placeholder, not literal text."""
    val = sg.get("value")
    if isinstance(val, str):
        if val.count("{signature}") != 1:
            rep.add("error", p, "auth/sign/value", "sign_invalid", "auth.sign.value must contain {signature} exactly once (contract 0085)")
        if "prefix" in sg:
            rep.add("error", p, "auth/sign/prefix", "sign_invalid", "auth.sign takes value or prefix, not both (contract 0085)")
        named = ["auth." + n for n in names if n in secret and "{auth." + n + "}" in val]
        if named:
            rep.add("error", p, "auth/sign/value", "sign_invalid", f"auth.sign.value names secret {', '.join(named)}: only the signature is computed from a secret (contract 0085)")
    for k in ("lines", "headers"):
        if any("{signature}" in t for t in _strings(sg.get(k))):
            rep.add("error", p, f"auth/sign/{k}", "sign_invalid", f"{{signature}} goes in auth.sign.value only, not in auth.sign.{k} (contract 0085)")
    for k in ("lines", "headers", "value"):
        if any(re.search(r"HTTP/[0-9]", t) for t in _strings(sg.get(k))):
            rep.add("warn", p, f"auth/sign/{k}", "sign_http_version", f"auth.sign.{k} spells the HTTP version: write {{request.http_version}}, which also sends the request over HTTP/1.1 (contract 0085)")


def check_signing_keys(rep, p, c, secret):
    """Contract 0077: aws-sigv4 takes service, region, key_id and key only; a session token and an mTLS client key are
    secret fields; the client certificate is an auth field; a key that only signs (rsa-sha256 or aws-sigv4 key, auth.tls
    client_key) is never named in a request or a sign template."""
    auth = c.get("auth") if isinstance(c.get("auth"), dict) else {}
    fields = auth.get("fields") if isinstance(auth.get("fields"), list) else []
    names = [f.get("name") for f in fields if isinstance(f, dict) and isinstance(f.get("name"), str)]
    sg = auth.get("sign") if isinstance(auth.get("sign"), dict) else None
    tl = auth.get("tls") if isinstance(auth.get("tls"), dict) else None
    never = []
    if sg is not None:
        st = sg.get("session_token")
        if isinstance(st, str) and st and st.removeprefix("auth.") not in secret:
            rep.add("error", p, "auth/sign/session_token", "sign_key_not_secret", f'auth.sign.session_token "{st}" must name a secret auth field (contract 0077)')
        alg = sg.get("alg")
        if alg == "aws-sigv4":
            for k in ("header", "lines", "prefix", "encoding", "headers", "value"):
                if k in sg:
                    rep.add("error", p, f"auth/sign/{k}", "sign_invalid", f"auth.sign with alg aws-sigv4 builds its own Authorization header: it takes no {k} (contract 0077)")
            kid = sg.get("key_id")
            if isinstance(kid, str) and kid and kid.removeprefix("auth.") not in names:
                rep.add("error", p, "auth/sign/key_id", "sign_invalid", f'auth.sign.key_id "{kid}" must name an auth field (contract 0077)')
            region = sg.get("region")
            for ph in re.findall(r"\{[^{}]*\}", region if isinstance(region, str) else ""):
                if not re.fullmatch(r"\{(auth|settings)\.[A-Za-z0-9_-]+\}", ph):
                    rep.add("error", p, "auth/sign/region", "sign_invalid", f'unknown placeholder "{ph}" in auth.sign.region: it takes {{auth.<field>}} and {{settings.<field>}} (contract 0077)')
        if alg != "aws-sigv4":
            check_composed_sign(rep, p, sg, names, secret)
        if alg in ("rsa-sha256", "aws-sigv4") and isinstance(sg.get("key"), str) and sg.get("key").strip().removeprefix("auth."):
            never.append(sg.get("key").strip().removeprefix("auth."))
    if tl is not None:
        ck, cc = tl.get("client_key"), tl.get("client_cert")
        if isinstance(ck, str) and ck and ck.removeprefix("auth.") not in secret:
            rep.add("error", p, "auth/tls/client_key", "tls_key_not_secret", f'auth.tls.client_key "{ck}" must name a secret auth field (contract 0077)')
        if isinstance(cc, str) and cc and cc.removeprefix("auth.") not in names:
            rep.add("error", p, "auth/tls/client_cert", "tls_invalid", f'auth.tls.client_cert "{cc}" must name an auth field (contract 0077)')
        if isinstance(ck, str) and ck.strip().removeprefix("auth.") and ck.strip().removeprefix("auth.") not in never:
            never.append(ck.strip().removeprefix("auth."))
    if not never:
        return

    def used(x):
        return ", ".join("auth." + n for n in never if any("{auth." + n + "}" in t for t in _strings(x)))
    if sg is not None:
        for k in ("headers", "lines", "region"):
            if used(sg.get(k)):
                rep.add("error", p, f"auth/sign/{k}", "private_key_sent", f"auth.sign.{k} names {used(sg.get(k))}: a key that only signs is never sent (contract 0077)")
    for i, a in enumerate(c.get("actions") if isinstance(c.get("actions"), list) else []):
        req = a.get("request") if isinstance(a, dict) else None
        if isinstance(req, dict) and used(req):
            rep.add("error", p, f"actions/{i}/request", "private_key_sent", f'action "{pystr(a.get("name"))}" sends {used(req)}: a key that only signs is never sent (contract 0077)')
    if isinstance(auth.get("basic"), dict):
        if used(auth.get("basic")):
            rep.add("error", p, "auth/basic", "private_key_sent", f"auth.basic names {used(auth.get('basic'))}: a key that only signs is never sent (contract 0077)")
    elif auth.get("type") == "basic":
        for i, f in enumerate(fields):
            if isinstance(f, dict) and f.get("secret") is True:
                if f.get("name") in never:
                    rep.add("error", p, f"auth/fields/{i}", "private_key_sent", f'auth.type basic sends the first secret field, auth.{f.get("name")}: a key that only signs is never sent (contract 0077)')
                break
    if isinstance(c.get("mail"), dict) and used(c.get("mail")):
        rep.add("error", p, "mail", "private_key_sent", f"mail names {used(c.get('mail'))}: a key that only signs is never sent (contract 0077)")


def check_small_gaps(rep, p, c, secret):
    """Contract 0087: {request.body} is signed, never sent; an action that turns signing off needs an auth.sign to turn
    off; auth.basic goes with type basic, fills {auth.<field>} and {settings.<field>} only, names a secret field and has
    no literal ':' in the user name."""
    auth = c.get("auth") if isinstance(c.get("auth"), dict) else {}
    sg = auth.get("sign") if isinstance(auth.get("sign"), dict) else None
    if sg is not None:
        for k in ("headers", "value", "region", "service"):
            if any("{request.body}" in t for t in _strings(sg.get(k))):
                rep.add("error", p, f"auth/sign/{k}", "sign_invalid", f"{{request.body}} is signed, never sent: it goes in auth.sign.lines only, not in auth.sign.{k} (contract 0087)")
    for i, a in enumerate(c.get("actions") if isinstance(c.get("actions"), list) else []):
        if isinstance(a, dict) and a.get("sign") is False and sg is None:
            rep.add("error", p, f"actions/{i}/sign", "sign_invalid", f'action "{pystr(a.get("name"))}" sets sign: false, but the connector has no auth.sign (contract 0087)')
    bs = auth.get("basic")
    if not isinstance(bs, dict):
        return
    if auth.get("type") != "basic":
        rep.add("error", p, "auth/basic", "basic_invalid", f'auth.basic goes with auth.type basic, not "{pystr(auth.get("type"))}" (contract 0087)')
    fields = {f.get("name") for f in (auth.get("fields") if isinstance(auth.get("fields"), list) else []) if isinstance(f, dict) and isinstance(f.get("name"), str)}
    settings = {x.get("name") for x in (c.get("settings") if isinstance(c.get("settings"), list) else []) if isinstance(x, dict) and isinstance(x.get("name"), str)}
    named_secret = False
    for k in ("username", "password"):
        tpl = bs.get(k) if isinstance(bs.get(k), str) else ""
        for ph in re.findall(r"\{[^{}]*\}", tpl):
            m = re.fullmatch(r"\{(auth|settings)\.([A-Za-z0-9_-]+)\}", ph)
            if m is None:
                rep.add("error", p, f"auth/basic/{k}", "basic_invalid", f'unknown placeholder "{ph}" in auth.basic.{k}: it takes {{auth.<field>}} and {{settings.<field>}} (contract 0087)')
            elif m.group(1) == "auth" and m.group(2) not in fields:
                rep.add("error", p, f"auth/basic/{k}", "basic_invalid", f"auth.basic.{k} names auth.{m.group(2)}, which is not an auth field (contract 0087)")
            elif m.group(1) == "settings" and m.group(2) not in settings:
                rep.add("error", p, f"auth/basic/{k}", "basic_invalid", f"auth.basic.{k} names settings.{m.group(2)}, which is not a setting (contract 0087)")
            elif m.group(1) == "auth" and m.group(2) in secret:
                named_secret = True
    if not named_secret:
        rep.add("error", p, "auth/basic", "basic_invalid", "auth.basic names no secret auth field: a Basic credential needs one (contract 0087)")
    u = bs.get("username") if isinstance(bs.get("username"), str) else ""
    if ":" in re.sub(r"\{[^{}]*\}", "", u):
        rep.add("error", p, "auth/basic/username", "basic_invalid", "auth.basic.username holds ':', which ends the user name of a Basic credential (contract 0087)")


OAUTH_KEYS = ("grant", "scope", "audience", "resource", "client_auth", "token_body", "token_params", "token_headers",
              "token_sign", "token_response", "assertion")


def check_oauth_grants(rep, p, c):
    """Contract 0084 §5 (kernel meta oauthGrants): the grant keys of auth.type oauth2, the fields each grant needs, the
    token fields the kernel writes, the placeholders of the token request and the assertion, and the assertion key
    (secret, never sent). A connector that uses none of the keys is left as before."""
    auth = c.get("auth")
    if not isinstance(auth, dict) or not any(k in auth for k in OAUTH_KEYS):
        return
    if auth.get("type") != "oauth2":
        for k in OAUTH_KEYS:
            if k in auth:
                rep.add("error", p, f"auth/{k}", "oauth2_grant_invalid", f"auth.{k} is for auth.type oauth2 (contract 0084 §1)")
        return
    fields = {}
    for f in auth.get("fields") if isinstance(auth.get("fields"), list) else []:
        if isinstance(f, dict) and isinstance(f.get("name"), str):
            fields[f["name"]] = f
    set_names = {s["name"] for s in (c.get("settings") if isinstance(c.get("settings"), list) else [])
                 if isinstance(s, dict) and isinstance(s.get("name"), str)}

    def secret(n):
        return n in fields and fields[n].get("secret") is True
    grant = auth.get("grant") if isinstance(auth.get("grant"), str) and auth.get("grant") else "refresh_token"
    ca = auth.get("client_auth") if isinstance(auth.get("client_auth"), str) and auth.get("client_auth") else "post"
    has_assertion = "assertion" in auth
    if has_assertion and grant != "jwt_bearer":
        rep.add("error", p, "auth/assertion", "oauth2_grant_invalid", "auth.assertion is for grant jwt_bearer (contract 0084 §2)")
    if grant == "jwt_bearer" and not has_assertion:
        rep.add("error", p, "auth/grant", "oauth2_grant_invalid", "grant jwt_bearer needs auth.assertion (contract 0084 §2)")
    need = []
    if grant == "refresh_token":
        need.append("refresh_token")
    if ca in ("post", "basic"):
        need.append("client_id")
    if ca == "basic" or (grant == "client_credentials" and ca == "post"):
        need.append("client_secret")
    for n in need:
        if n not in fields:
            rep.add("error", p, "auth/fields", "oauth2_grant_invalid", f'grant {grant} with client_auth {ca} needs the auth field "{n}" (contract 0084 §1)')
    if grant in ("client_credentials", "jwt_bearer"):
        f = fields.get("access_token")
        if f is None or f.get("secret") is not True or f.get("required") is not False:
            rep.add("error", p, "auth/fields", "oauth2_token_field", f"grant {grant}: the kernel writes access_token; declare {{name: access_token, secret: true, required: false}} (contract 0084 §3)")
        f = fields.get("expires_at")
        if f is None or f.get("required") is not False:
            rep.add("error", p, "auth/fields", "oauth2_token_field", f"grant {grant}: the kernel writes expires_at; declare {{name: expires_at, required: false}} (contract 0084 §3)")
    as_ = auth.get("assertion") if isinstance(auth.get("assertion"), dict) else None
    raw_key = as_.get("key") if as_ is not None and isinstance(as_.get("key"), str) else ""
    key = raw_key.removeprefix("auth.")

    def check(where, text, secret_ok):
        for ph in re.findall(r"\{[^{}]*\}", text):
            head, _, name = ph[1:-1].partition(".")
            if head == "auth" and key and name == key:
                continue
            if head == "auth" and name not in fields:
                reason = f'"{ph}" names no auth field'
            elif head == "auth" and secret(name) and not secret_ok:
                reason = f'"{ph}" is a secret field, which may not go there'
            elif head == "auth":
                continue
            elif head == "settings" and name not in set_names:
                reason = f'"{ph}" names no setting'
            elif head == "settings":
                continue
            else:
                reason = f'"{ph}" is not {{auth.<field>}} or {{settings.<name>}}'
            rep.add("error", p, f"auth/{where}", "oauth2_placeholder", f"auth.{where.replace('/', '.')}: {reason} (contract 0084 §1)")
    tu = auth.get("token_url")
    if isinstance(tu, str):
        hosts = isinstance(c.get("hosts"), list)
        authority = url_authority(tu)
        for ph in re.findall(r"\{[^{}]*\}", tu):
            head, _, name = ph[1:-1].partition(".")
            if head != "auth":
                reason = f'"{ph}" is not {{auth.<field>}}'
            elif name not in fields:
                reason = f'"{ph}" names no auth field'
            elif secret(name):
                reason = f'"{ph}" is a secret field, which may not go there'
            elif ph.lower() in authority and not hosts:
                reason = f'"{ph}" is in the host: declare hosts:'
            else:
                continue
            rep.add("error", p, "auth/token_url", "oauth2_placeholder", f"auth.token_url: {reason} (contract 0084 §1)")
    for k in ("scope", "audience", "resource"):
        if isinstance(auth.get(k), str):
            check(k, auth[k], False)
    for block in ("token_params", "token_headers"):
        m = auth.get(block) if isinstance(auth.get(block), dict) else {}
        for k in sorted(m):
            if isinstance(m[k], str):
                check(f"{block}/{k}", m[k], True)
    if as_ is not None:
        for k in ("iss", "sub", "aud"):
            if isinstance(as_.get(k), str):
                check(f"assertion/{k}", as_[k], False)
        claims = as_.get("claims") if isinstance(as_.get("claims"), dict) else {}
        for k in sorted(claims):
            if isinstance(claims[k], str):
                check(f"assertion/claims/{k}", claims[k], False)
        kid = as_.get("key_id")
        if isinstance(kid, str) and kid.removeprefix("auth.") not in fields:
            rep.add("error", p, "auth/assertion/key_id", "oauth2_assertion_invalid", f'auth.assertion.key_id "{kid}" names no auth field (contract 0084 §2)')
        elif isinstance(kid, str) and secret(kid.removeprefix("auth.")):
            rep.add("error", p, "auth/assertion/key_id", "oauth2_assertion_invalid", f'auth.assertion.key_id "{kid}" is a secret field: the kid is sent in the JWT header (contract 0084 §2)')
        for r in ("aud", "exp", "iat", "iss", "jti", "sub"):
            if r in claims:
                rep.add("error", p, f"auth/assertion/claims/{r}", "oauth2_assertion_invalid", f"auth.assertion.claims may not set {r}: the kernel sets it (contract 0084 §2)")
        if raw_key and not secret(key):
            rep.add("error", p, "auth/assertion/key", "sign_key_not_secret", f'auth.assertion.key "{raw_key}" must name a secret auth field (contract 0084 §2)')
    ts = auth.get("token_sign") if isinstance(auth.get("token_sign"), dict) else None
    if ts is not None and isinstance(ts.get("key"), str) and ts.get("key") and not secret(ts["key"].removeprefix("auth.")):
        rep.add("error", p, "auth/token_sign/key", "sign_key_not_secret", f'auth.token_sign.key "{ts["key"]}" must name a secret auth field (contract 0084 §1)')
    if not key:
        return

    def sent(where, x):
        if any("{auth." + key + "}" in t for t in _strings(x)):
            rep.add("error", p, where, "private_key_sent", f'auth.assertion.key "{key}" is a private key and is never sent: remove {{auth.{key}}} (contract 0084 §2)')
    for i, a in enumerate(c.get("actions") if isinstance(c.get("actions"), list) else []):
        sent(f"actions/{i}/request", a.get("request") if isinstance(a, dict) else None)
    sg = auth.get("sign") if isinstance(auth.get("sign"), dict) else None
    if sg is not None:
        sent("auth/sign", {"headers": sg.get("headers"), "lines": sg.get("lines")})
    if "mail" in c:
        sent("mail", c["mail"])
    for block in ("token_params", "token_headers"):
        m = auth.get(block) if isinstance(auth.get(block), dict) else {}
        for k in sorted(m):
            sent(f"auth/{block}/{k}", m[k])
    if ts is not None:
        sent("auth/token_sign", {"headers": ts.get("headers"), "lines": ts.get("lines")})
    for k in ("iss", "sub", "aud"):
        sent(f"auth/assertion/{k}", as_.get(k))
    claims = as_.get("claims") if isinstance(as_.get("claims"), dict) else {}
    for k in sorted(claims):
        sent(f"auth/assertion/claims/{k}", claims[k])


def check_secret_hosts(rep, p, c):
    """Contract 0017 §1, §5: a secret field has no default; an action carries a secret only in headers (the query
    string with allow_secret_in: [query], as a warning), uses https and, when the connector declares hosts:, sends it
    only to those hosts (after templating the URL with the settings' defaults)."""
    fields = (c.get("auth") or {}).get("fields") if isinstance(c.get("auth"), dict) else None
    secret = [f.get("name") for f in fields or [] if isinstance(f, dict) and f.get("secret") is True and isinstance(f.get("name"), str)]
    for i, f in enumerate(fields or []):
        if isinstance(f, dict) and f.get("secret") is True and "default" in f:
            rep.add("error", p, f"auth/fields/{i}/default", "secret_literal", f'secret field "{f.get("name")}" cannot have a default: bind its value per org (contract 0017 §1)')
    # contract 0002 (canonical-line signatures): an HMAC key is a secret field
    sg = (c.get("auth") or {}).get("sign") if isinstance(c.get("auth"), dict) else None
    if isinstance(sg, dict) and isinstance(sg.get("key"), str) and sg.get("key") and sg.get("key").removeprefix("auth.") not in secret:
        rep.add("error", p, "auth/sign/key", "sign_key_not_secret", f'auth.sign.key "{sg.get("key")}" must name a secret auth field (contract 0002)')
    for i, t in enumerate(c.get("triggers") if isinstance(c.get("triggers"), list) else []):
        vs = ((t.get("verify") or {}) if isinstance(t, dict) and isinstance(t.get("verify"), dict) else {}).get("signature")
        public = isinstance(vs, dict) and vs.get("alg") in ("ecdsa-sha256", "rsa-sha256")  # contract 0086 §5
        if isinstance(vs, dict) and not public and isinstance(vs.get("key"), str) and vs.get("key") and vs.get("key").removeprefix("auth.") not in secret:
            rep.add("error", p, f"triggers/{i}/verify/signature/key", "sign_key_not_secret", f'verify.signature.key "{vs.get("key")}" must name a secret auth field (contract 0002)')
        if isinstance(vs, dict):
            check_body_signature(rep, p, f"triggers/{i}/verify/signature", vs)
    check_signing_keys(rep, p, c, secret)
    check_small_gaps(rep, p, c, secret)
    # the kernel sends the OAuth2 refresh (client secret, refresh token) only to a declared host (contract 0017 §5);
    # an authority templated with {auth.x} is check_account_hosts' (contract 0082 section 1)
    au = c.get("auth") if isinstance(c.get("auth"), dict) else {}
    if au.get("type") == "oauth2" and isinstance(au.get("token_url"), str) and isinstance(c.get("hosts"), list) \
            and not auth_authority(au["token_url"]):
        # an error for a company connector; a warning for a catalogue one (contract 0078 §7)
        level = "error" if isinstance(c.get("name"), str) and c["name"].startswith("x_") else "warn"
        tu = au["token_url"]
        th, plain = token_url_host(tu)
        if not plain:
            rep.add(level, p, "auth/token_url", "token_url_host_undeclared", f'auth.token_url "{tu}" has no plain host the kernel can read (a placeholder other than {{auth.<field>}}, a port that is not a number, a backslash): the OAuth2 refresh always fails (contract 0017 §5)')
        elif th not in [h.lower() for h in c["hosts"] if isinstance(h, str)]:
            rep.add(level, p, "auth/token_url", "token_url_host_undeclared", f'auth.token_url host "{th}" is not in hosts: the kernel sends the OAuth2 refresh only to a declared host (contract 0017 §5)')
    if not secret:
        return
    hosts = c.get("hosts") if isinstance(c.get("hosts"), list) else None
    defaults = {}  # a setting's default is CEL: only a quoted string literal templates the URL
    for s in c.get("settings") or []:
        dv = s.get("default") if isinstance(s, dict) else None
        if isinstance(s, dict) and isinstance(s.get("name"), str) and isinstance(dv, str) and len(dv) >= 2 and dv[0] == dv[-1] and dv[0] in "'\"":
            defaults[s["name"]] = dv[1:-1]
    for i, a in enumerate(c.get("actions") or []):
        req = a.get("request") if isinstance(a, dict) else None
        if not isinstance(req, dict) or not isinstance(req.get("url"), str):
            continue
        if not any("{auth." + n + "}" in t for t in _strings(req) for n in secret):
            continue
        url, name = req["url"], a.get("name")
        allow = a.get("allow_secret_in") if isinstance(a.get("allow_secret_in"), list) else []

        def used(x):
            return [n for n in secret if any("{auth." + n + "}" in t for t in _strings(x))]
        base, _, qs = url.partition("?")
        pf = path_secret_field(c, a)
        if pf:  # contract 0161: the one secret the action sends in its path
            base = base.replace("{auth." + pf + "}", "")
        if used(base):
            rep.add("error", p, f"actions/{i}/request/url", "secret_misplaced", f'action "{name}" puts secret {", ".join(used(base))} in the URL: send it in a header (contract 0017 §5)')
        inq = used([qs, req.get("query")])
        if inq and "query" in allow:
            rep.add("warn", p, f"actions/{i}/allow_secret_in", "secret_in_query", f'action "{name}" sends secret {", ".join(inq)} in the query string (allow_secret_in); proxies and logs may keep it (contract 0017 §5)')
        elif inq:
            rep.add("error", p, f"actions/{i}/request/query" if used(req.get("query")) else f"actions/{i}/request/url", "secret_misplaced", f'action "{name}" puts secret {", ".join(inq)} in the query string: send it in a header, or allow it with allow_secret_in: [query] (contract 0017 §5)')
        named = body_secret_fields(c, a)  # contract 0163: the secrets the action names for its body
        in_body = [n for n in used(req.get("body")) if n not in named]
        if in_body:
            rep.add("error", p, f"actions/{i}/request/body", "secret_misplaced", f'action "{name}" puts secret {", ".join(in_body)} in the body: send it in a header (contract 0017 §5)')
        if url.lower().startswith("http://"):
            rep.add("error", p, f"actions/{i}/request/url", "secret_plain_http", f'action "{name}" sends a secret over plain http: use https (contract 0017 §5)')
        if hosts is None:
            continue
        for k in sorted(defaults):
            url = url.replace("{" + k + "}", defaults[k])
        host = url_host(url)
        if "{" in host or "$" in host:
            # templated with auth, input or settings: the kernel checks the rendered host at send time (contract 0082 section 6)
            continue
        found = False
        if host in [h.lower() for h in hosts if isinstance(h, str)]:
            found = True
        if not found:
            rep.add("error", p, f"actions/{i}/request/url", "secret_host_undeclared", f'action "{name}" sends a secret to {host}, which is not in hosts ({host_names(hosts)}) (contract 0017 §5)')


# A secret in the URL path (contract 0161); twin of kernel meta/validate_path_secret.go
PATH_SECRET_REF = re.compile(r"auth\.([a-z_][a-z0-9_]*)")


def path_secret_field(c, a):
    """kernel meta.PathSecretField: the secret auth field an action's secret_in_path names, else ""."""
    s = a.get("secret_in_path") if isinstance(a, dict) else None
    m = PATH_SECRET_REF.fullmatch(s) if isinstance(s, str) else None
    if not m:
        return ""
    fields = (c.get("auth") or {}).get("fields") if isinstance(c.get("auth"), dict) else None
    for f in fields if isinstance(fields, list) else []:
        if isinstance(f, dict) and f.get("name") == m.group(1) and f.get("secret") is True:
            return m.group(1)
    return ""


def url_path(url):
    """kernel meta.URLPath: the path of a request URL as written, after the authority, before ? and #."""
    rest = url.split("://", 1)[1] if "://" in url else url
    i = rest.find("/")
    if i < 0:
        return ""
    rest = rest[i:]
    for sep in "?#":
        rest = rest.split(sep, 1)[0]
    return rest


def check_path_secrets(rep, p, c):
    """Contract 0161: an action sends at most one secret auth field in its URL path, named by secret_in_path:
    auth.<field>, over https:// to a fixed host listed in hosts:, with {auth.<field>} exactly once in the path."""
    declared = isinstance(c.get("hosts"), list)
    for i, a in enumerate(c.get("actions") if isinstance(c.get("actions"), list) else []):
        if not isinstance(a, dict) or "secret_in_path" not in a:
            continue
        name = a.get("name")
        field = path_secret_field(c, a)
        if not field:
            rep.add("error", p, f"actions/{i}/secret_in_path", "secret_in_path_invalid", f'action "{name}": secret_in_path must name a secret auth field as auth.<field> (contract 0161)')
            continue
        req = a.get("request") if isinstance(a.get("request"), dict) else {}
        raw = req.get("url")
        if not isinstance(raw, str):
            rep.add("error", p, f"actions/{i}/secret_in_path", "secret_in_path_invalid", f'action "{name}": secret_in_path needs a request.url (contract 0161)')
            continue
        where = f"actions/{i}/request/url"
        if not raw.lower().startswith("https://") or any(ch in url_authority(raw) for ch in "{$"):
            rep.add("error", p, where, "secret_in_path_invalid", f'action "{name}": secret_in_path needs an https:// URL with a fixed host; auth.{field} never shapes the host (contract 0161)')
            continue
        if not declared:
            rep.add("error", p, where, "secret_in_path_invalid", f'action "{name}": secret_in_path needs hosts: listing {url_host(raw)} (contract 0161)')
            continue
        n = url_path(raw).count("{auth." + field + "}")
        if n != 1:
            rep.add("error", p, where, "secret_in_path_invalid", f'action "{name}": secret_in_path needs {{auth.{field}}} exactly once in the URL path, found {n} (contract 0161)')



def secret_auth_ref(c, x):
    """kernel meta.secretAuthRef: the field of an auth.<field> reference to a secret auth field of c, else ""."""
    m = PATH_SECRET_REF.fullmatch(x) if isinstance(x, str) else None
    if not m:
        return ""
    fields = (c.get("auth") or {}).get("fields") if isinstance(c.get("auth"), dict) else None
    for f in fields if isinstance(fields, list) else []:
        if isinstance(f, dict) and f.get("name") == m.group(1) and f.get("secret") is True:
            return m.group(1)
    return ""


def body_secret_fields(c, a):
    """kernel meta.BodySecretFields: the secret auth fields an action's secret_in_body names, in order, without repeats."""
    lst = a.get("secret_in_body") if isinstance(a, dict) else None
    out = []
    for x in lst if isinstance(lst, list) else []:
        f = secret_auth_ref(c, x)
        if f and f not in out:
            out.append(f)
    return out


def body_placeholder_uses(x, field):
    """kernel meta.BodyPlaceholderUses: (whole, partial) counts of the strings of a body holding {auth.<field>}."""
    if isinstance(x, str):
        ph = "{auth." + field + "}"
        if x == ph:
            return 1, 0
        return 0, x.count(ph)
    whole = partial = 0
    for e in x.values() if isinstance(x, dict) else x if isinstance(x, list) else []:
        w, q = body_placeholder_uses(e, field)
        whole, partial = whole + w, partial + q
    return whole, partial


def check_body_secrets(rep, p, c):
    """Contract 0163 §2: an action sends the secret auth fields its secret_in_body names in a JSON or form body map, each
    as the whole value of one key, exactly once, and the connector declares hosts: (validate_body_secret.go)."""
    declared = isinstance(c.get("hosts"), list)
    for i, a in enumerate(c.get("actions") if isinstance(c.get("actions"), list) else []):
        if not isinstance(a, dict) or "secret_in_body" not in a:
            continue
        name = a.get("name")
        at = f"actions/{i}/secret_in_body"
        lst = a["secret_in_body"]
        if not isinstance(lst, list) or not lst:
            rep.add("error", p, at, "secret_in_body_invalid", f'action "{name}": secret_in_body lists the secret auth fields the body sends, as [auth.<field>] (contract 0163)')
            continue
        fields, bad = [], False
        for j, e in enumerate(lst):
            f = secret_auth_ref(c, e)
            if not f:
                rep.add("error", p, f"{at}/{j}", "secret_in_body_invalid", f'action "{name}": secret_in_body must name a secret auth field as auth.<field> (contract 0163)')
                bad = True
            elif f in fields:
                rep.add("error", p, f"{at}/{j}", "secret_in_body_invalid", f'action "{name}": secret_in_body names auth.{f} twice (contract 0163)')
                bad = True
            else:
                fields.append(f)
        if bad:
            continue
        req = a.get("request") if isinstance(a.get("request"), dict) else {}
        if not isinstance(req.get("url"), str):
            rep.add("error", p, at, "secret_in_body_invalid", f'action "{name}": secret_in_body needs a request.url (contract 0163)')
            continue
        body = req.get("body")
        if not isinstance(body, dict):
            rep.add("error", p, at, "secret_in_body_invalid", f'action "{name}": secret_in_body needs a request.body map (contract 0163)')
            continue
        enc = req.get("encoding") if isinstance(req.get("encoding"), str) and req.get("encoding") else "json"
        if enc not in ("json", "form"):
            rep.add("error", p, f"actions/{i}/request/encoding", "secret_in_body_invalid", f'action "{name}": secret_in_body needs a json or form body, not {enc} (contract 0163)')
            continue
        if not declared:
            rep.add("error", p, at, "secret_in_body_invalid", f'action "{name}": secret_in_body needs hosts: listing the host it sends to (contract 0163)')
            continue
        for f in fields:
            whole, partial = body_placeholder_uses(body, f)
            if whole != 1 or partial != 0:
                rep.add("error", p, f"actions/{i}/request/body", "secret_in_body_invalid", f'action "{name}": secret_in_body needs {{auth.{f}}} exactly once in the body, as the whole value of a key; found {whole} whole and {partial} inside other text (contract 0163)')

# Account hosts (contract 0082); twin of kernel meta/accounthost.go
HOST_PATTERN_RE = re.compile(r"\{auth\.([a-z_][a-z0-9_]*)\}([a-z0-9-]*)((?:\.[a-z0-9-]+)*)")
HOST_LABEL_RE = re.compile(r"[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?")
PUBLIC_SLD = {"ac", "co", "com", "edu", "go", "gov", "mil", "ne", "net", "or", "org", "sch", "web"}
MAX_ACCOUNT_HOST_LABELS = 4
TLD_RE = re.compile(r"[a-z]{2,63}")
# kernel meta.sharedSuffixes: registrable domains under which anyone can get a name of their own
SHARED_SUFFIXES = ["github.io", "gitlab.io", "pages.dev", "workers.dev", "netlify.app", "vercel.app",
                   "herokuapp.com", "appspot.com", "web.app", "firebaseapp.com", "blogspot.com", "wordpress.com", "glitch.me",
                   "ngrok.io", "ngrok-free.app", "duckdns.org", "no-ip.org", "nip.io", "sslip.io", "eu.org", "ltd.uk", "plc.uk",
                   "me.uk", "com.br", "com.cn", "com.tr", "com.mx", "co.nz", "co.za", "or.id", "web.id", "my.id", "biz.id", "ac.id",
                   "s3.amazonaws.com", "azurewebsites.net", "cloudfront.net", "onrender.com", "fly.dev", "trycloudflare.com",
                   "railway.app", "deno.dev", "repl.co", "surge.sh", "azurestaticapps.net", "elasticbeanstalk.com"]


def shared_suffix(suffix):
    return any(suffix == x or suffix.endswith("." + x) for x in SHARED_SUFFIXES)


def parse_host_entry(x):
    """kernel meta.ParseHostEntry: a dict with fixed, pattern, field, tail, suffix, labels, any_domain, code, msg."""
    r = {"fixed": "", "pattern": "", "field": "", "tail": "", "suffix": "", "labels": 0, "any_domain": False, "code": "", "msg": ""}
    labels, has_labels = 1, False
    if isinstance(x, str):
        r["pattern"] = x
    elif isinstance(x, dict):
        pat = x.get("pattern")
        if not isinstance(pat, str):
            return dict(r, code="schema")
        r["pattern"] = pat
        if "labels" in x:
            n = x["labels"]
            if isinstance(n, float) and n == int(n):
                n = int(n)
            if isinstance(n, bool) or not isinstance(n, int) or n < 1 or n > MAX_ACCOUNT_HOST_LABELS:
                return dict(r, code="schema")
            labels, has_labels = n, True
        if "any_domain" in x:
            if not isinstance(x["any_domain"], bool):
                return dict(r, code="schema")
            r["any_domain"] = x["any_domain"]
    else:
        return dict(r, code="schema")
    p = r["pattern"]
    if "*" in p:
        r["code"], r["msg"] = "host_wildcard", f'host "{p}" is a wildcard: a secret would go to any account at the vendor. Write the account\'s part as an auth field, e.g. {{auth.subdomain}}.example.com (contract 0082 §1)'
        return r
    if "{" not in p and "}" not in p and not isinstance(x, dict):
        r["fixed"], r["pattern"] = p.lower(), ""
        return r
    m = HOST_PATTERN_RE.fullmatch(p)
    if not m:
        r["code"], r["msg"] = "account_host_pattern", f'host pattern "{p}" must start with one {{auth.<field>}} followed by fixed lower-case text, e.g. {{auth.subdomain}}.example.com (contract 0082 §1)'
        return r
    r["field"], r["tail"] = m.group(1), m.group(2)
    if r["any_domain"]:
        if r["tail"] or m.group(3) or has_labels:
            r["code"], r["msg"] = "account_host_pattern", f'any_domain pattern "{p}" must be exactly {{auth.<field>}}, without labels: the value is the whole host (contract 0082 §4)'
        return r
    r["labels"] = labels
    if not m.group(3):
        r["code"], r["msg"] = "account_host_suffix", f'host pattern "{p}" has no fixed suffix: write {{auth.{r["field"]}}}.<vendor domain>, or use any_domain: true for a domain the owner owns (contract 0082 §1, §4)'
        return r
    r["suffix"] = m.group(3)[1:]
    parts = r["suffix"].split(".")
    for lab in parts:
        if not HOST_LABEL_RE.fullmatch(lab):
            r["code"], r["msg"] = "account_host_pattern", f'host pattern "{p}" has an invalid label "{lab}" in its suffix (contract 0082 §1)'
            return r
    numeric = any(lab.strip("0123456789") == "" for lab in parts)
    if len(parts) < 2 or host_private(r["suffix"]) or numeric or not TLD_RE.fullmatch(parts[-1]) or shared_suffix(r["suffix"]) or (len(parts) == 2 and parts[0] in PUBLIC_SLD and len(parts[1]) == 2):
        r["code"], r["msg"] = "account_host_suffix", f'host pattern "{p}" must end in a fixed domain of the vendor (at least two labels ending in a top-level domain, no all-numeric label, not a public or shared suffix such as co.id or github.io, not a private name) (contract 0082 §3)'
    return r


def host_template(r):
    """kernel HostRule.Template: the host an action URL writes for a pattern."""
    if not r["field"]:
        return ""
    if r["any_domain"]:
        return "{auth." + r["field"] + "}"
    return "{auth." + r["field"] + "}" + r["tail"] + "." + r["suffix"]


def host_names(hosts):
    return ", ".join(h["pattern"] if isinstance(h, dict) and isinstance(h.get("pattern"), str) else pystr(h) for h in hosts)


def check_account_hosts(rep, p, cn, c):
    """Contract 0082 section 3; twin of validator.accountHosts."""
    auth = c.get("auth") if isinstance(c.get("auth"), dict) else {}
    fields = {}
    for f in auth.get("fields") if isinstance(auth.get("fields"), list) else []:
        if isinstance(f, dict) and isinstance(f.get("name"), str) and f["name"] not in fields:
            fields[f["name"]] = f
    # an OAuth2 connector's credentials are secrets: bound to the account, scrubbed, never shown (contract 0082 section 5)
    if auth.get("type") == "oauth2":
        for i, f in enumerate(auth.get("fields") if isinstance(auth.get("fields"), list) else []):
            n = f.get("name") if isinstance(f, dict) else None
            if n in ("access_token", "refresh_token", "client_secret") and f.get("secret") is not True:
                rep.add("error", p, f"auth/fields/{i}", "oauth2_field_not_secret", f'auth field "{n}" of an oauth2 connector must be secret: true: the kernel sends and stores it as a credential (contract 0017 §8, 0082 §5)')
    hosts = c.get("hosts") if isinstance(c.get("hosts"), list) else None
    usable = []
    for i, x in enumerate(hosts or []):
        r = parse_host_entry(x)
        where = f"hosts/{i}"
        if r["code"] == "schema":
            continue
        if r["code"]:
            rep.add("error", p, where, r["code"], r["msg"])
            continue
        usable.append(r)
        if not r["field"]:
            continue
        f = fields.get(r["field"])
        pat, fn = r["pattern"], r["field"]
        if f is None:
            rep.add("error", p, where, "account_host_field", f'host pattern "{pat}" names auth field "{fn}", which the connector does not have (contract 0082 §1)')
        elif f.get("secret") is True:
            rep.add("error", p, where, "account_host_field", f'host pattern "{pat}" names secret field "{fn}": a host is not a secret, and a secret never decides where secrets go (contract 0082 §1)')
        elif f.get("generate") is True:
            rep.add("error", p, where, "account_host_field", f'host pattern "{pat}" names generated field "{fn}": the owner enters the account (contract 0082 §1)')
        elif f.get("required") is False:
            rep.add("error", p, where, "account_host_field", f'host pattern "{pat}" names optional field "{fn}": a host field is required (contract 0082 §1)')
        if r["any_domain"]:
            if cn.startswith("x_"):
                rep.add("error", p, where, "account_host_company", f'company connector "{cn}" cannot use any_domain: only a reviewed catalogue connector may send keys to a domain the owner types (contract 0082 §4)')
            else:
                rep.add("warn", p, where, "account_host_any_domain", f'host pattern "{pat}" takes the whole host from auth field "{fn}": keys go to any public domain the owner enters (contract 0082 §4)')
    token_url = auth.get("token_url") if isinstance(auth.get("token_url"), str) else ""
    if "{" not in token_url and "}" not in token_url:
        return
    secret = [n for n, f in fields.items() if f.get("secret") is True]
    if any("{auth." + n + "}" in token_url for n in secret):
        rep.add("error", p, "auth/token_url", "secret_misplaced", "auth.token_url puts a secret in the URL: only non-secret auth fields may shape it (contract 0082 §1)")
    # a templated authority (the port included) needs hosts:, and the kernel holds the rendered host to them at send
    # time: an account host pattern, or a fixed host a {auth.x} renders to (contract 0084 section 1, as for action
    # URLs); a fixed host (a tenant in the path) must be one of the fixed hosts when hosts: is declared, as the refresh
    # checks it (contract 0033 section 2)
    host = url_host(token_url)
    ok = hosts is not None
    if "{" not in url_authority(token_url):
        ok = hosts is None or any(r["fixed"] == host for r in usable)
    if not ok:
        rep.add("error", p, "auth/token_url", "secret_host_undeclared", f'auth.token_url sends the client secret and refresh token to {host}, which is not in hosts ({host_names(hosts or [])}) (contract 0017 §5, 0082 §1)')


SECRET_REF = re.compile(r"^\$\{([A-Z][A-Z0-9_]*)\}$")
# kernel meta.PlatformEnv: variables of the platform a company's system.rk may not bind (audit business-raka F1)
PLATFORM_ENV_PREFIXES = ("RANGKA_", "RAKA_", "ANTHROPIC_", "OPENAI_", "VAULT_", "AWS_", "ECS_", "PG")


def platform_env(name):
    return name == "DATABASE_URL" or name.startswith(PLATFORM_ENV_PREFIXES)


CONSENT_RESERVED_PARAMS = ("response_type", "client_id", "redirect_uri", "state", "scope", "code_challenge", "code_challenge_method")
CONSENT_FIELDS = ("client_id", "client_secret", "access_token", "refresh_token")


def consent_hosts(c):
    """kernel meta.ConsentHosts: hosts:, else experimental.hosts, lower case; and whether either is a list."""
    raw = c.get("hosts")
    if not isinstance(raw, list):
        exp = c.get("experimental") if isinstance(c.get("experimental"), dict) else {}
        raw = exp.get("hosts")
    if not isinstance(raw, list):
        return [], False
    return [h.lower() for h in raw if isinstance(h, str)], True


def check_consent(rep, p, cn, c):
    """Contract 0090 §1 and §7: auth.consent on an oauth2 refresh-token connector, every consent URL on a declared
    host, well-formed scopes, no kernel-owned parameter, the four OAuth fields optional (the credentials secret), and
    no shared app for a company connector."""
    auth = c.get("auth") if isinstance(c.get("auth"), dict) else {}
    cs = auth.get("consent")
    if not isinstance(cs, dict):
        return
    if auth.get("type") != "oauth2":
        rep.add("error", p, "auth/consent", "oauth_consent_invalid", "auth.consent needs auth.type: oauth2 (contract 0090 §1)")
    if "grant" in auth and auth.get("grant") != "refresh_token":
        rep.add("error", p, "auth/grant", "oauth_consent_invalid", f'auth.consent needs the refresh_token grant, not "{pystr(auth.get("grant"))}" (contract 0090 §1)')
    au = cs.get("authorize_url") if isinstance(cs.get("authorize_url"), str) else ""
    if "?" in au or "#" in au:
        rep.add("error", p, "auth/consent/authorize_url", "oauth_consent_invalid", "auth.consent.authorize_url has a query string or fragment: put parameters in auth.consent.params (contract 0090 §1)")
    if "app" in cs and cn.startswith("x_"):
        rep.add("error", p, "auth/consent/app", "oauth_consent_app", f'company connector "{cn}" cannot name auth.consent.app: a company connector uses the owner\'s own OAuth app (contract 0090 §3)')
    fields, index = {}, {}
    for i, f in enumerate(auth.get("fields") if isinstance(auth.get("fields"), list) else []):
        if isinstance(f, dict) and isinstance(f.get("name"), str) and f["name"] not in fields:
            fields[f["name"]], index[f["name"]] = f, i
    if au:
        rest = au.split("://", 1)[1] if "://" in au else au
        cut = min([rest.index(ch) for ch in "/?#" if ch in rest] or [len(rest)])
        host_part, path = rest[:cut], rest[cut:]
        if "{" in host_part:
            rep.add("error", p, "auth/consent/authorize_url", "oauth_consent_placeholder", "auth.consent.authorize_url has a placeholder in its host: write the vendor's host (contract 0090 §1)")
        for m in re.finditer(r"\{([^{}]*)\}", path):
            name = m.group(1)
            f = fields.get(name[5:]) if name.startswith("auth.") else None
            if f is None or f.get("secret") is True:
                rep.add("error", p, "auth/consent/authorize_url", "oauth_consent_placeholder", f"auth.consent.authorize_url placeholder {{{name}}} must be {{auth.<field>}} of a declared auth field that is not secret (contract 0090 §1)")
    hosts, declared = consent_hosts(c)
    if not declared:
        rep.add("error", p, "auth/consent", "oauth_consent_host", f'connector "{cn}" declares auth.consent without hosts: list the authorize, token, userinfo and revoke hosts (contract 0090 §1)')
    else:
        ui = cs.get("userinfo") if isinstance(cs.get("userinfo"), dict) else {}
        for where, name, raw in (("auth/token_url", "auth.token_url", auth.get("token_url")),
                                 ("auth/consent/authorize_url", "auth.consent.authorize_url", cs.get("authorize_url")),
                                 ("auth/consent/userinfo/url", "auth.consent.userinfo.url", ui.get("url")),
                                 ("auth/consent/revoke_url", "auth.consent.revoke_url", cs.get("revoke_url"))):
            if not isinstance(raw, str) or not raw:
                continue
            host = url_host(raw)
            if "{" in host or host in hosts:
                continue
            rep.add("error", p, where, "oauth_consent_host", f'{name} sends the consent to {host}, which is not in hosts ({", ".join(hosts)}) (contract 0090 §1)')
    sep = cs.get("scope_separator") if isinstance(cs.get("scope_separator"), str) and cs.get("scope_separator") else " "
    seen = set()
    for i, x in enumerate(cs.get("scopes") if isinstance(cs.get("scopes"), list) else []):
        if not isinstance(x, str) or not x or any(ch in x for ch in " \t\r\n") or sep in x:
            rep.add("error", p, f"auth/consent/scopes/{i}", "oauth_consent_scopes", f'auth.consent scope "{pystr(x)}" is empty or has whitespace or the separator (contract 0090 §1)')
            continue
        if x in seen:
            rep.add("error", p, f"auth/consent/scopes/{i}", "oauth_consent_scopes", f'auth.consent scope "{x}" appears twice (contract 0090 §1)')
        seen.add(x)
    params = cs.get("params") if isinstance(cs.get("params"), dict) else {}
    for k in sorted(params):
        if k in CONSENT_RESERVED_PARAMS:
            rep.add("error", p, f"auth/consent/params/{k}", "oauth_consent_params", f"auth.consent.params sets {k}, which the kernel sends itself (contract 0090 §1)")
        elif isinstance(params[k], str) and "{" in params[k]:
            rep.add("error", p, f"auth/consent/params/{k}", "oauth_consent_params", f"auth.consent.params.{k} has a placeholder: parameters are literal text (contract 0090 §1)")
    for n in CONSENT_FIELDS:
        f = fields.get(n)
        if f is None:
            rep.add("error", p, "auth/fields", "oauth_consent_fields", f'auth.consent needs auth field "{n}" (contract 0090 §1)')
            continue
        at = f"auth/fields/{index[n]}"
        if f.get("required") is not False:
            rep.add("error", p, at, "oauth_consent_fields", f'auth field "{n}" must be required: false: with a shared OAuth app the owner sets none of it (contract 0090 §1)')
        if n != "client_id" and f.get("secret") is not True:
            rep.add("error", p, at, "oauth_consent_fields", f'auth field "{n}" must be secret: true (contract 0090 §1)')
    if cs.get("pkce") is False:
        rep.add("warn", p, "auth/consent/pkce", "oauth_consent_no_pkce", "auth.consent.pkce is false: the code is not bound to this kernel; use it only for a vendor that refuses PKCE (contract 0090 §1)")


def check_oauth_apps(rep, sysdoc, conns):
    """Contract 0090 §3.2: system.rk oauth_apps client_secret is a ${VAR} reference, no value reads a platform
    variable, and connectors: names connectors."""
    if not sysdoc or not isinstance(sysdoc[1], dict) or not isinstance(sysdoc[1].get("oauth_apps"), dict):
        return
    p, apps = sysdoc[0], sysdoc[1]["oauth_apps"]
    conns = conns or {}
    for app in sorted(apps):
        a = apps[app]
        if not isinstance(a, dict):
            continue
        for key in ("client_id", "client_secret"):
            ref = SECRET_REF.match(a[key]) if isinstance(a.get(key), str) else None
            where = f"oauth_apps/{app}/{key}"
            if ref and platform_env(ref.group(1)):
                rep.add("error", p, where, "platform_env", f'oauth_apps.{app}.{key} reads ${{{ref.group(1)}}}, a variable of the platform (RANGKA_*, RAKA_*, DATABASE_URL, PG*, VAULT_*, AWS_*, ...): bind a variable of your own (contract 0017 §2)')
            elif key == "client_secret" and key in a and not ref:
                rep.add("error", p, where, "secret_literal", f"oauth_apps.{app}.client_secret is secret: bind it to a ${{VAR}} reference, not a literal (contract 0090 §3.2)")
        for i, x in enumerate(a.get("connectors") if isinstance(a.get("connectors"), list) else []):
            if isinstance(x, str) and x not in conns:
                rep.add("error", p, f"oauth_apps/{app}/connectors/{i}", "unknown_connector", f'"{x}" is not a connector{suggest(x, conns)}')


def check_mail(rep, p, c):
    """Contract 0068 §1: a mail: action needs the connector's mail: block; mail.password is exactly {auth.<secret
    field>}, and no other value in mail: names a secret field. With mail.auth xoauth2 or oauthbearer (contract 0091)
    the connector is oauth2 with a secret access_token, mail.username is set and mail.password is absent."""
    block = c.get("mail") if isinstance(c.get("mail"), dict) else None
    for i, a in enumerate(c.get("actions") if isinstance(c.get("actions"), list) else []):
        if isinstance(a, dict) and isinstance(a.get("mail"), str) and block is None:
            rep.add("error", p, f"actions/{i}/mail", "mail_missing", f'action "{a.get("name")}" is a mail action but connector {c.get("name")} has no mail: block (contract 0068)')
    if block is None:
        return
    fields = (c.get("auth") or {}).get("fields") if isinstance(c.get("auth"), dict) else None
    secret = [f.get("name") for f in fields or [] if isinstance(f, dict) and f.get("secret") is True and isinstance(f.get("name"), str)]
    pw = block.get("password")
    mech = block.get("auth")
    if mech in ("xoauth2", "oauthbearer"):
        # contract 0091 §1: the token is the connector's OAuth2 access_token, sent for mail.username
        t = c["auth"].get("type") if isinstance(c.get("auth"), dict) else None
        if t != "oauth2":
            rep.add("error", p, "mail/auth", "mail_oauth_invalid", f'mail.auth {mech} needs auth.type oauth2, not "{t}" (contract 0091)')
        if "access_token" not in secret:
            rep.add("error", p, "mail/auth", "mail_oauth_invalid", f'mail.auth {mech} needs the auth field access_token, declared secret: the kernel sends and refreshes that token (contract 0091)')
        u = block.get("username")
        if not isinstance(u, str) or not u.strip():
            rep.add("error", p, "mail/auth", "mail_oauth_invalid", f'mail.auth {mech} needs mail.username, the mailbox the token belongs to (contract 0091)')
        if "password" in block:
            rep.add("error", p, "mail/password", "mail_oauth_invalid", f"mail.password must be absent with mail.auth {mech}: the token is the connector's access_token (contract 0091)")
    elif "password" not in block:
        rep.add("error", p, "mail", "mail_password_not_secret", "mail.password is required with mail.auth password: {auth.<field>} of a secret auth field (contract 0068)")
    else:
        m = re.fullmatch(r"\{auth\.([a-z_][a-z0-9_]*)\}", pw) if isinstance(pw, str) else None
        if not (m and m.group(1) in secret):
            rep.add("error", p, "mail/password", "mail_password_not_secret", f'mail.password must be {{auth.<field>}} of a secret auth field, not "{pw}" (contract 0068)')

    def walk(x, path):
        for k in sorted(x):
            v = x[k]
            if isinstance(v, dict):
                walk(v, path + [k])
            elif path + [k] != ["password"]:
                used = [n for n in secret if any("{auth." + n + "}" in t for t in _strings(v))]
                if used:
                    rep.add("error", p, "mail/" + "/".join(path + [k]), "secret_misplaced", f'mail.{".".join(path + [k])} names secret {", ".join(used)}: only mail.password may carry it (contract 0068)')
    walk(block, [])


def check_request_bodies(rep, p, cn, c):
    """Contract 0083 section 9: request.encoding sends a body (never on a GET), arrays and json_fields belong to form and
    multipart, the body has the encoding's shape, a literal Content-Type agrees with the encoding, and a file input
    goes only in a multipart body value or a whole raw body."""
    for i, a in enumerate(c.get("actions") if isinstance(c.get("actions"), list) else []):
        if not isinstance(a, dict) or not isinstance(a.get("request"), dict):
            continue
        req = a["request"]
        name = a.get("name")

        def at(x, i=i):
            return f"actions/{i}/request/{x}"
        enc = req.get("encoding") if isinstance(req.get("encoding"), str) else "json"
        method = req.get("method").upper() if isinstance(req.get("method"), str) else ""
        has_body = "body" in req
        body = req.get("body")
        if enc != "json" and method == "GET":
            rep.add("error", p, at("encoding"), "request_encoding", f'action "{name}" sends no body on a GET: drop encoding: {enc} (contract 0083 §1)')
        for k in ("arrays", "json_fields"):
            if k in req and enc not in ("form", "multipart"):
                rep.add("error", p, at(k), "request_encoding", f'action "{name}": {k} applies to form and multipart bodies, not {enc} (contract 0083 §2)')
        is_map = isinstance(body, dict)
        if has_body:
            if enc in ("form", "multipart") and not is_map:
                rep.add("error", p, at("body"), "request_encoding", f'action "{name}": a {enc} body is a map of fields (contract 0083 §2)')
            elif enc in ("raw", "xml") and not isinstance(body, str):
                rep.add("error", p, at("body"), "request_encoding", f'action "{name}": a {enc} body is text: a template, or {{input.<file input>}} for raw (contract 0083 §4, §5)')
        if enc in ("form", "multipart") and is_map:
            types = {f["name"]: f.get("type") for f in a.get("input") if isinstance(f, dict) and isinstance(f.get("name"), str)} if isinstance(a.get("input"), list) else {}
            for f in req.get("json_fields") if isinstance(req.get("json_fields"), list) else []:
                if not isinstance(f, str):
                    continue
                if f not in body:
                    rep.add("error", p, at("json_fields"), "request_encoding", f'action "{name}": json_fields names "{f}", which is not a body key (contract 0083 §2)')
                    continue
                m = re.fullmatch(r"\{input\.([a-z_][a-z0-9_]*)\}", body[f]) if isinstance(body[f], str) else None
                t = types.get(m.group(1)) if m else None
                if isinstance(t, str) and t != "json":
                    rep.add("error", p, at("json_fields"), "request_encoding", f'action "{name}": json_fields names "{f}", which sends input {m.group(1)} of type {t}: make it type json, or leave it out of json_fields (contract 0083 §2)')
        headers = req.get("headers") if isinstance(req.get("headers"), dict) else {}
        if method != "GET" and has_body:
            for k in sorted(headers):
                ct = headers[k]
                if k.lower() != "content-type" or not isinstance(ct, str) or "{" in ct:
                    continue
                mt = ct.split(";", 1)[0].strip().lower()
                bad = {"json": mt != "application/json" and not mt.endswith("+json"),
                       "form": mt != "application/x-www-form-urlencoded",
                       "multipart": mt != "multipart/form-data"}.get(enc, False)
                if bad:
                    # a company connector gets a warning for one release (contract 0083 section 9)
                    rep.add("warn" if cn.startswith("x_") else "error", p, at("headers/" + k), "request_content_type", f'action "{name}" declares Content-Type {ct} but sends a {enc} body: set request.encoding, or drop the header (contract 0083 §6)')
                break
        files = [f["name"] for f in a.get("input") if isinstance(f, dict) and isinstance(f.get("name"), str) and f.get("type") == "file"] if isinstance(a.get("input"), list) else []
        if not files:
            continue

        def uses(x, files=files):
            return [n for n in files if any("{input." + n + "}" in s for s in _strings(x))]

        def misplaced(path, where, used, name=name, at=at):
            if used:
                rep.add("error", p, at(path), "file_input_misplaced", f'action "{name}" uses file input {", ".join(used)} in {where}: a file goes only in a multipart body value or a whole raw body (contract 0083 §3)')
        misplaced("url", "the URL", uses(req.get("url")))
        misplaced("query", "the query", uses(req.get("query")))
        misplaced("headers", "the headers", uses(req.get("headers")))

        def whole(x, files=files):
            return isinstance(x, str) and any(x == "{input." + n + "}" for n in files)
        if enc == "multipart" and is_map:
            for k in sorted(body):
                x = body[k]
                ok = whole(x) or (isinstance(x, list) and len(x) > 0 and all(whole(e) for e in x))
                if not ok:
                    misplaced("body/" + k, "the body", uses(x))
        elif not (enc == "raw" and whole(body)):
            misplaced("body", "the body", uses(body))


def graphql_operations(doc):
    """The kinds of the top-level definitions of a GraphQL document (kernel meta.GraphQLOperations): query (named or a
    bare selection set), mutation, subscription, fragment, and unknown for anything not read with certainty. Comments
    end at LF or CR; strings are skipped. Fails closed."""
    out, depth, start, i, n = set(), 0, True, 0, len(doc)

    def is_word(ch):
        return ch == "_" or "a" <= ch <= "z" or "A" <= ch <= "Z" or "0" <= ch <= "9"
    while i < n:
        c = doc[i]
        if c == "#":
            while i < n and doc[i] not in "\n\r":
                i += 1
        elif c in " \t\n\r,":
            i += 1
        elif doc.startswith('"""', i):
            j = i + 3
            while j < n and not doc.startswith('"""', j):
                if doc.startswith('\\"""', j):
                    j += 4
                    continue
                j += 1
            if j >= n:
                out.add("unknown")
                return out
            if depth == 0:
                out.add("unknown")
            i = j + 3
        elif c == '"':
            i += 1
            while i < n and doc[i] != '"':
                if doc[i] in "\n\r":
                    break
                if doc[i] == "\\":
                    i += 1
                i += 1
            if i >= n or doc[i] != '"':
                out.add("unknown")
                return out
            if depth == 0:
                out.add("unknown")
            i += 1
        elif c in "{([":
            if depth == 0 and start:
                out.add("query" if c == "{" else "unknown")
            start = False
            depth += 1
            i += 1
        elif c in "})]":
            depth -= 1
            if depth < 0:
                out.add("unknown")
                return out
            if depth == 0 and c == "}":
                start = True
            i += 1
        elif is_word(c):
            j = i
            while j < n and is_word(doc[j]):
                j += 1
            if depth == 0 and start:
                w = doc[i:j]
                out.add(w if w in ("query", "mutation", "subscription", "fragment") else "unknown")
                start = False
            i = j
        else:
            if depth == 0 and start:
                out.add("unknown")
            i += 1
    if depth != 0 or not out:
        out.add("unknown")
    return out


EXACT_AUTH = re.compile(r"\{auth\.([a-z_][a-z0-9_]*)\}")
ANY_PLACEHOLDER = re.compile(r"\{([a-z_][a-z0-9_]*(?:\.[a-z_][a-z0-9_]*)?)\}")
GQL_PLACEHOLDER = re.compile(r"\{(input|auth|settings)\.[a-z_][a-z0-9_]*\}")
XML_PATH = re.compile(r"[A-Za-z_][A-Za-z0-9_-]*(\.[A-Za-z_][A-Za-z0-9_-]*)*")
NS_PREFIX = re.compile(r"[A-Za-z_][A-Za-z0-9_.-]*")
HOST_FINGERPRINT = re.compile(r"SHA256:[A-Za-z0-9+/]{43}=?")
HOST_KEY_LINE = re.compile(r"(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp256|ecdsa-sha2-nistp384|ecdsa-sha2-nistp521|sk-ssh-ed25519@openssh\.com|sk-ecdsa-sha2-nistp256@openssh\.com) [A-Za-z0-9+/]+={0,2}( .*)?", re.S)


def check_transports(rep, p, c):
    """Contract 0093 §7: response:, request.soap, request.graphql and the sftp: block with its actions."""
    fields = (c.get("auth") or {}).get("fields") if isinstance(c.get("auth"), dict) else None
    secret = [f.get("name") for f in fields or [] if isinstance(f, dict) and f.get("secret") is True and isinstance(f.get("name"), str)]

    def used(x):
        return [n for n in secret if any("{auth." + n + "}" in t for t in _strings(x))]

    def exact_secret(x):
        m = EXACT_AUTH.fullmatch(x) if isinstance(x, str) else None
        return bool(m and m.group(1) in secret)
    block = c.get("sftp") if isinstance(c.get("sftp"), dict) else None
    for i, a in enumerate(c.get("actions") if isinstance(c.get("actions"), list) else []):
        if not isinstance(a, dict):
            continue
        name, base = pystr_opt(a.get("name")), f"actions/{i}"
        is_sftp = isinstance(a.get("sftp"), str)
        if is_sftp and block is None:
            rep.add("error", p, base + "/sftp", "sftp_missing", f'action "{name}" is an sftp action but connector {pystr_opt(c.get("name"))} has no sftp: block (contract 0093 §6)')
        req = a.get("request") if isinstance(a.get("request"), dict) else {}
        soap = req.get("soap") if isinstance(req.get("soap"), dict) else None
        gql = req.get("graphql") if isinstance(req.get("graphql"), dict) else None
        if "response" in a:
            r = a["response"]
            fmt, lists = "", []
            if isinstance(r, str):
                fmt = r
            elif isinstance(r, dict):
                fmt = r.get("format") if isinstance(r.get("format"), str) else ""
                lists = r.get("lists") if isinstance(r.get("lists"), list) else []
            if isinstance(a.get("mail"), str) or is_sftp:
                rep.add("error", p, base + "/response", "response_format", f'action "{name}" is not an HTTP action: response applies to request: actions (contract 0093 §1)')
            elif soap is not None and fmt != "soap":
                rep.add("error", p, base + "/response", "response_format", f'action "{name}" has request.soap: its response is soap, not "{fmt}" (contract 0093 §3)')
            elif lists and fmt == "json":
                rep.add("error", p, base + "/response/lists", "response_format", f'action "{name}": lists go with response xml or soap (contract 0093 §1)')
            for j, entry in enumerate(lists):
                if not (isinstance(entry, str) and XML_PATH.fullmatch(entry)):
                    rep.add("error", p, f"{base}/response/lists/{j}", "response_format", f'action "{name}": lists entry "{pystr_opt(entry)}" is not a dotted path of element names (contract 0093 §2)')
        method = req.get("method") if isinstance(req.get("method"), str) else ""
        has_body_or_enc = "body" in req or "encoding" in req
        if soap is not None:
            at = base + "/request/soap"
            if method.upper() != "POST":
                rep.add("error", p, base + "/request/method", "soap_invalid", f'action "{name}" sends SOAP: its method must be POST (contract 0093 §3)')
            if has_body_or_enc:
                rep.add("error", p, at, "soap_invalid", f'action "{name}" has request.soap: leave out request.body and request.encoding (contract 0093 §3)')
            nss = soap.get("namespaces") if isinstance(soap.get("namespaces"), dict) else {}
            for k in sorted(nss):
                val = nss[k] if isinstance(nss[k], str) else ""
                if not NS_PREFIX.fullmatch(k) or k in ("soap", "wsse", "wsu") or k.lower().startswith("xml"):
                    rep.add("error", p, f"{at}/namespaces/{k}", "soap_invalid", f'action "{name}": namespace prefix "{k}" is reserved or malformed (contract 0093 §3)')
                elif ANY_PLACEHOLDER.search(val):
                    rep.add("error", p, f"{at}/namespaces/{k}", "soap_invalid", f'action "{name}": namespace {k} is a literal URI, without placeholders (contract 0093 §3)')
            act = soap.get("action")
            if isinstance(act, str):
                bad = '"' in act or any(not re.fullmatch(r"settings\.[a-z_][a-z0-9_]*", m) for m in ANY_PLACEHOLDER.findall(act))
                if bad:
                    rep.add("error", p, at + "/action", "soap_invalid", f'action "{name}": soap.action is a literal or {{settings.x}}, without a quote (contract 0093 §3)')
            sec = soap.get("security") if isinstance(soap.get("security"), dict) else {}
            if "password" in sec and not exact_secret(sec["password"]):
                rep.add("error", p, at + "/security/password", "soap_invalid", f'action "{name}": soap.security.password must be {{auth.<field>}} of a secret auth field, not "{pystr_opt(sec["password"])}" (contract 0093 §3)')
            for k in ("action", "namespaces", "header", "body"):
                if used(soap.get(k)):
                    rep.add("error", p, f"{at}/{k}", "secret_misplaced", f'action "{name}" puts secret {", ".join(used(soap.get(k)))} in soap.{k}: only soap.security.password may carry it (contract 0093 §3)')
            if used(sec.get("username")):
                rep.add("error", p, at + "/security/username", "secret_misplaced", f'action "{name}" puts secret {", ".join(used(sec.get("username")))} in soap.security.username: only soap.security.password may carry it (contract 0093 §3)')
        if gql is not None:
            at = base + "/request/graphql"
            if method.upper() != "POST":
                rep.add("error", p, base + "/request/method", "graphql_invalid", f'action "{name}" sends GraphQL: its method must be POST (contract 0093 §4)')
            if has_body_or_enc:
                rep.add("error", p, at, "graphql_invalid", f'action "{name}" has request.graphql: leave out request.body and request.encoding (contract 0093 §4)')
            q = gql.get("query") if isinstance(gql.get("query"), str) else ""
            if not q.strip():
                rep.add("error", p, at + "/query", "graphql_invalid", f'action "{name}": graphql.query is empty (contract 0093 §4)')
            elif GQL_PLACEHOLDER.search(q):
                rep.add("error", p, at + "/query", "graphql_invalid", f'action "{name}": graphql.query is sent as written; pass {GQL_PLACEHOLDER.search(q).group(0)} in variables (contract 0093 §4)')
            elif "subscription" in graphql_operations(q):
                rep.add("error", p, at + "/query", "graphql_invalid", f'action "{name}": a subscription is not supported; poll a query instead (contract 0093 §4)')
            for k in ("query", "variables"):
                if used(gql.get(k)):
                    rep.add("error", p, f"{at}/{k}", "secret_misplaced", f'action "{name}" puts secret {", ".join(used(gql.get(k)))} in graphql.{k}: send it in a header (contract 0093 §4)')
    if block is None:
        return
    has_pw, has_key, has_pass = "password" in block, "private_key" in block, "passphrase" in block
    if not has_pw and not has_key:
        rep.add("error", p, "sftp", "sftp_auth", "sftp needs password or private_key (contract 0093 §6)")
    elif has_pw and has_key:
        rep.add("error", p, "sftp", "sftp_auth", "sftp has both password and private_key: use one (contract 0093 §6)")
    if has_pass and not has_key:
        rep.add("error", p, "sftp/passphrase", "sftp_auth", "sftp.passphrase goes with private_key (contract 0093 §6)")
    for k in ("password", "private_key", "passphrase"):
        if k in block and not exact_secret(block[k]):
            rep.add("error", p, "sftp/" + k, "sftp_auth", f'sftp.{k} must be {{auth.<field>}} of a secret auth field, not "{pystr_opt(block[k])}" (contract 0093 §6)')
    if "host_key" not in block:
        rep.add("error", p, "sftp", "sftp_host_key", "sftp.host_key is required: pin the server's key, there is no trust on first use (contract 0093 §6)")
    elif isinstance(block["host_key"], str) and not ANY_PLACEHOLDER.search(block["host_key"]):
        for e in re.split(r"[,\n\r]", block["host_key"]):
            e = e.strip()
            if e and not HOST_FINGERPRINT.fullmatch(e) and not HOST_KEY_LINE.fullmatch(e):
                rep.add("error", p, "sftp/host_key", "sftp_host_key", f'sftp.host_key entry "{e}" is neither SHA256:<fingerprint> nor a public key line (contract 0093 §6)')
    if isinstance(block.get("root"), str) and ".." in block["root"].replace("\\", "/").split("/"):
        rep.add("error", p, "sftp/root", "sftp_root", f'sftp.root "{block["root"]}" may not hold .. (contract 0093 §6)')
    for k in sorted(block):
        if k in ("password", "private_key", "passphrase"):
            continue
        if used(block[k]):
            rep.add("error", p, "sftp/" + k, "secret_misplaced", f'sftp.{k} names secret {", ".join(used(block[k]))}: only sftp.password, private_key and passphrase may carry it (contract 0093 §6)')


SQL_MAX_LEN = 16384
SQL_DENIED_WORDS = set("""INSERT UPDATE DELETE MERGE TRUNCATE CREATE DROP ALTER RENAME GRANT REVOKE COPY CALL
    DO EXEC EXECUTE PREPARE DEALLOCATE LOCK UNLOCK SET RESET VACUUM REINDEX CLUSTER REFRESH LOAD HANDLER INTO OUTFILE
    DUMPFILE LISTEN NOTIFY UNLISTEN SHARE COMMIT ROLLBACK SAVEPOINT KILL SHUTDOWN""".split())
SQL_DENIED_FUNCS = set("""SLEEP BENCHMARK SET_CONFIG NEXTVAL SETVAL LOAD_FILE TS_STAT GET_LOCK RELEASE_LOCK
    RELEASE_ALL_LOCKS MASTER_POS_WAIT SOURCE_POS_WAIT WAIT_FOR_EXECUTED_GTID_SET WAIT_UNTIL_SQL_THREAD_AFTER_GTIDS
    SYS_EXEC SYS_EVAL""".split())
SQL_DENIED_PREFIXES = ("PG_", "DBLINK", "LO_", "QUERY_TO_XML", "CURSOR_TO_XML", "TABLE_TO_XML", "SCHEMA_TO_XML",
                       "DATABASE_TO_XML", "TXID_")
SQL_NUMBER = re.compile(r"(0[xX][0-9a-fA-F_]+|0[bB][01_]+|0[oO][0-7_]+|[0-9][0-9_]*(\.[0-9_]*)?([eE][0-9_]*)?)")


def _sql_denied_func(u):
    return u in SQL_DENIED_FUNCS or u.startswith(SQL_DENIED_PREFIXES)


def _sql_call_follows(s, j):
    while j < len(s) and s[j] in " \t\n\r\f\v":
        j += 1
    return j < len(s) and s[j] == "("


def _sql_word_start(c):
    return c == "_" or ("a" <= c <= "z") or ("A" <= c <= "Z") or ord(c) >= 0x80


def _sql_word_char(c):
    return _sql_word_start(c) or ("0" <= c <= "9")


def check_db_query(sql):
    """Twin of kernel internal/sqlcheck.Check (contract 0094 §1.2): (reason, None) for a refused statement, else
    (None, [parameter names in order of first appearance]). Works on UTF-8 bytes as the kernel does."""
    b = sql.encode("utf-8")
    if len(b) > SQL_MAX_LEN:
        return f"it is longer than {SQL_MAX_LEN} bytes", None
    s = b.decode("latin-1")  # one character per byte, so indexes match the kernel's
    n = len(s)
    state = {"tokens": 0, "first": ""}
    params, saw_select, prev_word = [], False, ""

    def start(word):
        state["tokens"] += 1
        if state["tokens"] > 1:
            return None
        state["first"] = word.upper()
        if state["first"] not in ("SELECT", "WITH"):
            return "it must start with SELECT or WITH"
        return None

    i = 0
    while i < n:
        c = s[i]
        nx = s[i + 1] if i + 1 < n else ""
        if c in " \t\n\r\f\v":
            i += 1
            continue
        elif c == "'":
            j = i + 1
            while True:
                if j >= n:
                    return "an unterminated string or quoted name", None
                if s[j] == "\\":
                    return "a backslash in a string is read differently by MySQL and Postgres", None
                if s[j] == "'":
                    if j + 1 < n and s[j + 1] == "'":
                        j += 2
                        continue
                    break
                j += 1
            e = start("")
            if e:
                return e, None
            i = j + 1
        elif c in "\"`":
            j = i + 1
            while True:
                if j >= n:
                    return "an unterminated string or quoted name", None
                if s[j] == "\\":
                    return "a backslash in a string is read differently by MySQL and Postgres", None
                if s[j] == c:
                    if j + 1 < n and s[j + 1] == c:
                        j += 2
                        continue
                    break
                j += 1
            e = start("")
            if e:
                return e, None
            if _sql_call_follows(s, j + 1):
                return "a quoted name before ( calls a function: write the function's name unquoted", None
            i = j + 1
        elif (c == "-" and nx == "-") or (c == "/" and nx == "*") or c == "#":
            return "comments are not allowed", None
        elif c == ";":
            return "a ; ends the statement: one statement only", None
        elif c == "$":
            return "$ is not allowed (dollar quotes, $1 parameters): use :name parameters", None
        elif c == "?":
            return "? is not allowed (a MySQL parameter marker): use :name parameters", None
        elif c in "{}":
            return "{ or } is not allowed: the statement is fixed, use :name parameters", None
        elif c == "\\":
            return "a backslash is not allowed", None
        elif c == ":":
            if nx == ":":
                e = start("")
                if e:
                    return e, None
                i += 2
                continue
            if nx and _sql_word_start(nx) and ord(nx) < 0x80:
                if i > 0 and (_sql_word_char(s[i - 1]) or s[i - 1] in "\"`'"):
                    return "a :name parameter must not touch the word before it (b:c): put a space before it", None
                j = i + 1
                while j < n and _sql_word_char(s[j]) and ord(s[j]) < 0x80:
                    j += 1
                e = start("")
                if e:
                    return e, None
                params.append(s[i + 1:j])
                i = j
                continue
            e = start("")
            if e:
                return e, None
            i += 1
        elif _sql_word_start(c):
            j = i
            while j < n and _sql_word_char(s[j]):
                j += 1
            w = s[i:j]
            e = start(w)
            if e:
                return e, None
            u = w.upper() if w.isascii() else "".join(ch.upper() if ch.isascii() else ch for ch in w)
            if u in SQL_DENIED_WORDS:
                return f"the word {u} is not allowed (writes, locks, INTO and session changes): quote a column with that name", None
            if _sql_call_follows(s, j) and _sql_denied_func(u):
                return f"the function {u.encode('latin-1').decode('utf-8', 'replace')} is not allowed", None
            if prev_word == "NEXT" and u == "VALUE":
                return "NEXT VALUE FOR (a sequence) is not allowed", None
            if u == "SELECT":
                saw_select = True
            prev_word = u
            i = j
            continue
        elif "0" <= c <= "9":
            j = i
            while j < n and (_sql_word_char(s[j]) or s[j] == "."):
                j += 1
            e = start("")
            if e:
                return e, None
            if not SQL_NUMBER.fullmatch(s[i:j]):
                return "a number glued to a word (1INTO): put a space between them", None
            i = j
        else:
            e = start("")
            if e:
                return e, None
            i += 1
        prev_word = ""
    if state["tokens"] == 0:
        return "it is empty", None
    if state["first"] == "WITH" and not saw_select:
        return "a WITH must end in a SELECT", None
    names = []
    for x in params:
        if x not in names:
            names.append(x)
    return None, names


# Query reports (contract 0120 section 3): twin of kernel internal/sqlcheck.CheckReport.
REPORT_DENIED_FUNCS = {"CURRENT_SETTING", "CURRVAL", "LASTVAL", "INET_SERVER_ADDR", "INET_SERVER_PORT", "INET_CLIENT_ADDR",
                       "INET_CLIENT_PORT", "VERSION"}
REPORT_SCHEMAS = {"public", "information_schema"}


def reserved_report_name(lower):
    if lower.startswith("pg_") or lower == "information_schema":
        return "is the database's own"
    if lower.startswith("rk_"):
        return "is a kernel table"
    if lower.startswith("r_"):
        return "is a model's table: name the model itself"
    return ""


def _report_tokens(s):
    """(kind, text) tokens of a statement check_db_query accepted: w word, q quoted name, . dot, o other."""
    out, n, i = [], len(s), 0
    while i < n:
        c = s[i]
        if c in " \t\n\r\f\v":
            i += 1
        elif c == "'":
            j = i + 1
            while j < n:
                if s[j] == "'":
                    if j + 1 < n and s[j + 1] == "'":
                        j += 2
                        continue
                    break
                j += 1
            out.append(("o", ""))
            i = j + 1
        elif c in "\"`":
            j, b = i + 1, []
            while j < n:
                if s[j] == c:
                    if j + 1 < n and s[j + 1] == c:
                        b.append(c)
                        j += 2
                        continue
                    break
                b.append(s[j])
                j += 1
            out.append(("q", "".join(b)))
            i = j + 1
        elif c == ":" and i + 1 < n and s[i + 1] == ":":
            out.append(("o", ""))
            i += 2
        elif c == ":" and i + 1 < n and _sql_word_start(s[i + 1]) and ord(s[i + 1]) < 0x80:
            j = i + 1
            while j < n and _sql_word_char(s[j]) and ord(s[j]) < 0x80:
                j += 1
            out.append(("o", ""))
            i = j
        elif _sql_word_start(c):
            j = i
            while j < n and _sql_word_char(s[j]):
                j += 1
            out.append(("w", s[i:j]))
            i = j
        elif "0" <= c <= "9":
            j = i
            while j < n and (_sql_word_char(s[j]) or s[j] == "."):
                j += 1
            out.append(("o", ""))
            i = j
        elif c == ".":
            out.append((".", ""))
            i += 1
        else:
            out.append(("o", c))
            i += 1
    return out


def _ascii_lower(w):
    return "".join(ch.lower() if "A" <= ch <= "Z" else ch for ch in w)


def _ascii_upper(w):
    return "".join(ch.upper() if "a" <= ch <= "z" else ch for ch in w)


def check_report_query(sql):
    """(reason, None) for a refused report statement, else (None, [parameter names in order of first appearance])."""
    reason, names = check_db_query(sql)
    if reason:
        return reason, None
    toks = _report_tokens(sql.encode("utf-8").decode("latin-1"))

    def is_name(t):
        return t[0] in ("w", "q")

    def disp(t):
        return t[1].encode("latin-1").decode("utf-8", "replace")

    for i, t in enumerate(toks):
        if not is_name(t):
            continue
        lower = _ascii_lower(t[1])
        why = reserved_report_name(lower)
        if why:
            return f"the name {disp(t)} {why}: a report reads only the models it lists", None
        if t[0] == "w" and i + 1 < len(toks) and toks[i + 1] == ("o", "(") and _ascii_upper(t[1]) in REPORT_DENIED_FUNCS:
            return f"the function {_ascii_upper(t[1])} is not allowed in a report", None
        if i + 2 < len(toks) and toks[i + 1][0] == "." and is_name(toks[i + 2]):
            if i + 4 < len(toks) and toks[i + 3][0] == "." and is_name(toks[i + 4]):
                return f"a three-part name ({disp(t)}.{disp(toks[i + 2])}.{disp(toks[i + 4])}): a report reads its models by their plain names", None
            if lower in REPORT_SCHEMAS:
                return f"a schema-qualified name ({disp(t)}.{disp(toks[i + 2])}): a report reads its models by their plain names", None
    return None, names


MAX_MQTT_FILTERS = 10
TOPIC_HOLDER = re.compile(r"\{([a-z_][a-z0-9_]*(?:\.[a-z_][a-z0-9_]*)?)\}")


def db_timeout_ok(t):
    m = re.fullmatch(r"([0-9]+)(s|m)", t) if isinstance(t, str) else None
    if not m:
        return False
    n = int(m.group(1)) * (60 if m.group(2) == "m" else 1)
    return 1 <= n <= 60


def topic_problem(topic, publish):
    """Twin of kernel meta.TopicProblem (contract 0094 §2.2, §2.3)."""
    if not isinstance(topic, str) or not topic.strip():
        return "it is empty"
    if topic.startswith("$"):
        return "a topic starting with $ is the broker's own"
    bare = TOPIC_HOLDER.sub(lambda m: "x" * len(m.group(0)), topic)
    for m in TOPIC_HOLDER.finditer(topic):
        head, dot, _ = m.group(1).partition(".")
        if not dot or (publish and head not in ("input", "settings")) or (not publish and head != "settings"):
            if publish:
                return "{" + m.group(1) + "} is not allowed: a topic takes {input.x} and {settings.x}"
            return "{" + m.group(1) + "} is not allowed: a filter takes {settings.x}"
    if "{" in bare or "}" in bare:
        return "a { or } that is not a placeholder"
    levels = bare.split("/")
    for i, l in enumerate(levels):
        if l == "":
            return "an empty level"
        if publish and ("+" in l or "#" in l):
            return "wildcards (+, #) are for subscriptions"
        if "+" in l and l != "+":
            return "+ must be a whole level"
        if "#" in l and (l != "#" or i != len(levels) - 1):
            return "# must be the last level"
    return ""


def private_network(c):
    """Twin of kernel meta.PrivateNetwork (contract 0094 §3)."""
    return any(isinstance(c.get(k), dict) and c[k].get("network") == "private" for k in ("db", "mqtt"))


def check_db_bus(rep, p, cn, c):
    """Contract 0094 §1, §2, §4: database reads (db:) and MQTT (mqtt:)."""
    fields = (c.get("auth") or {}).get("fields") if isinstance(c.get("auth"), dict) else None
    secret = [f.get("name") for f in fields or [] if isinstance(f, dict) and f.get("secret") is True and isinstance(f.get("name"), str)]

    def used(x):
        return [n for n in secret if any("{auth." + n + "}" in t for t in _strings(x))]

    db = c.get("db") if isinstance(c.get("db"), dict) else None
    mq = c.get("mqtt") if isinstance(c.get("mqtt"), dict) else None

    def block(kind, b):
        if "password" in b:
            pw = b["password"]
            m = re.fullmatch(r"\{auth\.([a-z_][a-z0-9_]*)\}", pw) if isinstance(pw, str) else None
            if not (m and m.group(1) in secret):
                rep.add("error", p, f"{kind}/password", f"{kind}_password_not_secret", f'{kind}.password must be {{auth.<field>}} of a secret auth field, not "{pystr(pw)}" (contract 0094)')
        for k in sorted(b):
            if k == "password":
                continue
            u = used(b[k])
            if u:
                rep.add("error", p, f"{kind}/{k}", "secret_misplaced", f'{kind}.{k} names secret {", ".join(u)}: only {kind}.password may carry it (contract 0094)')
        ca = b.get("ca") if isinstance(b.get("ca"), str) else ""
        if b.get("tls") == "verify-ca" and not ca.strip():
            rep.add("error", p, f"{kind}/tls", f"{kind}_tls", f"{kind}.tls verify-ca checks the chain only, so it needs ca: the CA to trust (contract 0094)")
        if b.get("network") == "private" and not cn.startswith("x_"):
            rep.add("error", p, f"{kind}/network", "private_network_catalogue", f'connector "{cn}" is a catalogue connector: only a company connector (x_) may reach a private network (contract 0094 §3)')

    if db is not None:
        block("db", db)
    if mq is not None:
        block("mqtt", mq)
    for i, a in enumerate(c.get("actions") if isinstance(c.get("actions"), list) else []):
        if not isinstance(a, dict):
            continue
        name = pystr(a.get("name"))
        d = a.get("db")
        if isinstance(d, dict):
            if db is None:
                rep.add("error", p, f"actions/{i}/db", "db_missing", f'action "{name}" reads a database but connector {pystr(c.get("name"))} has no db: block (contract 0094)')
            q = d.get("query")
            if isinstance(q, str):
                reason, names = check_db_query(q)
                if reason:
                    rep.add("error", p, f"actions/{i}/db/query", "db_query", f'the statement of action "{name}" is not allowed: {reason} (contract 0094 §1.2)')
                else:
                    inputs = {f.get("name") for f in (a.get("input") if isinstance(a.get("input"), list) else []) if isinstance(f, dict) and isinstance(f.get("name"), str)}
                    for x in names:
                        if x not in inputs:
                            rep.add("error", p, f"actions/{i}/db/query", "db_param", f'parameter :{x} of action "{name}" is not one of its inputs (contract 0094 §1.1)')
            if "timeout" in d and not db_timeout_ok(d["timeout"]):
                rep.add("error", p, f"actions/{i}/db/timeout", "db_limits", f'timeout "{pystr(d["timeout"])}" of action "{name}" must be 1s to 60s (contract 0094 §1)')
        m = a.get("mqtt")
        is_mq = isinstance(m, dict)
        if is_mq:
            if mq is None:
                rep.add("error", p, f"actions/{i}/mqtt", "mqtt_missing", f'action "{name}" publishes over MQTT but connector {pystr(c.get("name"))} has no mqtt: block (contract 0094)')
            t = m.get("publish")
            if isinstance(t, str):
                prob = topic_problem(t, True)
                if prob:
                    rep.add("error", p, f"actions/{i}/mqtt/publish", "mqtt_topic", f'topic of action "{name}": {prob} (contract 0094 §2.2)')
                u = used(t)
                if u:
                    rep.add("error", p, f"actions/{i}/mqtt/publish", "secret_misplaced", f'action "{name}" puts secret {", ".join(u)} in a topic (contract 0094)')
        if "payload" in a:
            if not is_mq:
                rep.add("error", p, f"actions/{i}/payload", "mqtt_payload", f'action "{name}" has a payload but is not an MQTT publish (contract 0094 §2.2)')
            u = used(a["payload"])
            if u:
                rep.add("error", p, f"actions/{i}/payload", "secret_misplaced", f'action "{name}" puts secret {", ".join(u)} in a payload (contract 0094)')
    filters = 0
    for i, t in enumerate(c.get("triggers") if isinstance(c.get("triggers"), list) else []):
        if not isinstance(t, dict) or t.get("via") != "mqtt":
            continue
        name = pystr(t.get("name"))
        if mq is None:
            rep.add("error", p, f"triggers/{i}/via", "mqtt_missing", f'trigger "{name}" subscribes over MQTT but connector {pystr(c.get("name"))} has no mqtt: block (contract 0094)')
        filters += 1
        topic = t.get("topic") if isinstance(t.get("topic"), str) else ""
        prob = topic_problem(topic, False)
        if filters > MAX_MQTT_FILTERS:
            prob = f"more than {MAX_MQTT_FILTERS} MQTT triggers in one connector"
        if prob:
            rep.add("error", p, f"triggers/{i}/topic", "mqtt_topic", f'topic of trigger "{name}": {prob} (contract 0094 §2.3)')
        u = used(t.get("topic"))
        if u:
            rep.add("error", p, f"triggers/{i}/topic", "secret_misplaced", f'trigger "{name}" puts secret {", ".join(u)} in a topic (contract 0094)')


DEVICE_TRIGGER_KEYS = {"name", "label", "via", "emit"}


def is_device_connector(c):
    """A connector with a device trigger (via: device): rangka-edge runs it at the outlet (contracts 0003 §1, 0138)."""
    return any(isinstance(t, dict) and t.get("via") == "device" for t in (c.get("triggers") if isinstance(c.get("triggers"), list) else []))


def check_device_triggers(rep, p, c):
    """Contract 0138 §1: a dotted trigger name is a device trigger's only; a device trigger has name, label, via and
    emit; a connector with device triggers has no trigger the kernel runs, no actions, and auth type none."""
    device = is_device_connector(c)
    for i, t in enumerate(c.get("triggers") if isinstance(c.get("triggers"), list) else []):
        if not isinstance(t, dict):
            continue
        name = t.get("name") if isinstance(t.get("name"), str) else ""
        if t.get("via") != "device":
            if "." in name:
                rep.add("error", p, f"triggers/{i}/name", "trigger_name_dotted", f'trigger "{name}" has a dot in its name: only a device trigger (via: device) names its device and event as <device>.<event> (contract 0138 §1)')
            if device:
                rep.add("error", p, f"triggers/{i}/via", "device_connector_mixed", f'trigger "{pystr(t.get("name"))}" runs in the kernel (via: {pystr(t.get("via"))}), but connector {pystr(c.get("name"))} has device triggers, which run in rangka-edge: split them into two connectors (contract 0138 §1)')
            continue
        for k in sorted(t):
            if k not in DEVICE_TRIGGER_KEYS:
                rep.add("error", p, f"triggers/{i}/{k}", "device_trigger_key", f"{k}: is not read on a device trigger: rangka-edge sends the read's data, which emit maps (contract 0138 §1)")
    if not device:
        return
    if isinstance(c.get("actions"), list) and c["actions"]:
        rep.add("error", p, "actions", "device_connector_mixed", f'connector {pystr(c.get("name"))} has device triggers, which run in rangka-edge: it cannot have actions the kernel sends (contract 0138 §1)')
    a = c.get("auth")
    if isinstance(a, dict) and a.get("type") != "none":
        rep.add("error", p, "auth/type", "device_connector_auth", f'connector {pystr(c.get("name"))} has device triggers: rangka-edge never holds the organisation\'s keys, so its auth type must be none (contract 0138 §1)')


def check_poll_triggers(rep, p, c):
    """Contract 0002 §A.1: a trigger with via: poll names one of the connector's actions."""
    actions = [a.get("name") for a in c.get("actions") or [] if isinstance(a, dict)]
    for i, t in enumerate(c.get("triggers") or []):
        if not isinstance(t, dict) or t.get("via") != "poll":
            continue
        act = t.get("action")
        if not isinstance(act, str) or not act:
            continue  # only described (a spec connector): a flow listening to it gets poll_action_missing
        names = [a for a in actions if isinstance(a, str)]
        if act not in actions:
            rep.add("error", p, f"triggers/{i}/action", "unknown_action", f'connector {c.get("name")} has no action "{act}"{suggest(act, names)}')
        each = t.get("each")
        if isinstance(each, dict) and isinstance(each.get("action"), str) and each["action"] not in actions:
            rep.add("error", p, f"triggers/{i}/each/action", "unknown_action", f'connector {c.get("name")} has no action "{each["action"]}"{suggest(each["action"], names)}')
    check_confirm_triggers(rep, p, c)
    check_webhook_verify(rep, p, c)
    check_body_triggers(rep, p, c)


def check_body_triggers(rep, p, c):
    """Contract 0095 §6: body: is read on a webhook only, and body: edi has no JSON fields for a body-carried signature."""
    for i, t in enumerate(c.get("triggers") or []):
        if not isinstance(t, dict) or "body" not in t:
            continue
        where = f"triggers/{i}/body"
        if t.get("via") != "webhook":
            rep.add("error", p, where, "trigger_body", "body: is for a webhook trigger: a poll reads its action's answer (contract 0095)")
            continue
        if t["body"] == "edi":
            v = t.get("verify") if isinstance(t.get("verify"), dict) else {}
            sig = v.get("signature") if isinstance(v.get("signature"), dict) else {}
            if "field" in sig:
                rep.add("error", p, where, "trigger_body", "body: edi has no JSON fields: a signature carried in the body (verify.signature.field) needs a JSON body (contract 0095)")


def check_edi_model_call(rep, p, where, x):
    """Contract 0095 §4: an EDI helper in a model expression is refused (devices compute model expressions offline)."""
    if not isinstance(x, str):
        return
    m = re.search(r"\b(edi_[a-z]+)\s*\(", x)
    if m and m.group(1) in FUNCTIONS:
        rep.add("error", p, where, "flow_only_function", f"`{m.group(1)}()` reads EDI interchanges; use it in a connector or a flow, not in a model (devices compute model expressions offline)")


def check_confirm_triggers(rep, p, c):
    """Contract 0002, refinement of 19 Nov 2026: a webhook trigger's confirm: names a GET action of the connector, its
    input is CEL text, and it reads one body (no for_each)."""
    actions = [a.get("name") for a in c.get("actions") or [] if isinstance(a, dict)]
    names = [a for a in actions if isinstance(a, str)]
    for i, t in enumerate(c.get("triggers") or []):
        if not isinstance(t, dict) or "confirm" not in t:
            continue
        where = f"triggers/{i}/confirm"
        m = t["confirm"] if isinstance(t["confirm"], dict) else {}
        act = m.get("action") if isinstance(m.get("action"), str) else ""
        if t.get("via") != "webhook":
            rep.add("error", p, where, "confirm_invalid", "confirm: is for a webhook trigger (contract 0002)")
        if isinstance(t.get("for_each"), str) and t["for_each"].strip():
            rep.add("error", p, where, "confirm_invalid", "confirm: reads one notification: a trigger with confirm has no for_each (contract 0002)")
        if not act:
            rep.add("error", p, where, "confirm_invalid", "confirm: needs action, a GET action of this connector (contract 0002)")
            continue
        if act not in actions:
            rep.add("error", p, f"{where}/action", "unknown_action", f'connector {c.get("name")} has no action "{act}"{suggest(act, names)}')
            continue
        for a in c.get("actions") or []:
            if isinstance(a, dict) and a.get("name") == act:
                mth = (a.get("request") or {}).get("method") if isinstance(a.get("request"), dict) else None
                if not isinstance(mth, str) or mth.upper() != "GET":
                    rep.add("error", p, f"{where}/action", "confirm_invalid", f'confirm action "{act}" must be a GET: a webhook never makes the kernel write to the vendor (contract 0002)')
        inp = m.get("input") if isinstance(m.get("input"), dict) else {}
        for k in inp:
            if not isinstance(inp[k], str):
                rep.add("error", p, f"{where}/input/{k}", "confirm_invalid", "confirm input values are CEL text over the body (contract 0002)")


HOOK_KNOWN = re.compile(r"\{(body\.[^{}]+|header\.[A-Za-z0-9_-]+|request\.(method|url|target|body_sha256_hex)|form\.sorted|auth\.[A-Za-z0-9_]+|timestamp|signature)\}")
HOOK_BODY_WORD = re.compile(r"(^|[^A-Za-z0-9_.])body([^A-Za-z0-9_]|$)")
HOOK_RESP_KNOWN = re.compile(r"\{(query|header|body)\.[^{}]+\}")


def _hook_duration(s):
    """Go's time.ParseDuration for the schema's shape [0-9]+(s|m|h), in seconds (None when it does not parse)."""
    m = re.fullmatch(r"([0-9]+)(s|m|h)", s)
    if not m:
        return None
    return int(m.group(1)) * {"s": 1, "m": 60, "h": 3600}[m.group(2)]


HOOK_OTHER_INDEX = re.compile(r"\.([1-9][0-9]*|0[0-9]+)(\.|\})")
HOOK_RESP_HEADER = re.compile(r"[Xx]-[A-Za-z0-9-]+")


def hook_resp_header(name):
    """connectors.RespondHeaderAllowed: a custom X- header that does not change how a browser treats the answer."""
    if not HOOK_RESP_HEADER.fullmatch(name):
        return False
    n = name.lower()
    if n in ("x-frame-options", "x-xss-protection", "x-content-type-options", "x-permitted-cross-domain-policies", "x-dns-prefetch-control", "x-download-options", "x-real-ip"):
        return False
    return not n.startswith("x-forwarded-")


def hook_has(tpl, ph):
    for x in re.findall(r"\{[^{}]+\}", tpl):
        if x == ph or (ph.startswith("{header.") and x.lower() == ph.lower()):
            return True
    return False


def hook_covered(sg, ph):
    """connectors.Covered: whether a placeholder's value is signed by the signature (contract 0086 §4)."""
    if ph == "{signature}":
        return True
    msg = sg.get("message") if isinstance(sg.get("message"), str) else ""
    lines = [x for x in sg.get("lines") if isinstance(x, str)] if isinstance(sg.get("lines"), list) else []
    if ph == "{timestamp}":
        if hook_has(msg, "{timestamp}"):
            return True
        src = (sg.get("timestamp") if isinstance(sg.get("timestamp"), str) else "").strip()
        return bool(src) and src != "{timestamp}" and hook_covered(sg, src)
    body = ph.startswith("{body.")
    if "concat" in sg:
        return False
    if msg:
        return hook_has(msg, ph) or (body and hook_has(msg, "{body.raw}"))
    if lines:
        return any(hook_has(x, ph) or (body and hook_has(x, "{request.digest}")) for x in lines)
    return body


def check_webhook_signature(rep, p, where, sg, kind):
    if "concat" not in sg and sg.get("alg") == "md5":
        rep.add("error", p, f"{where}/alg", "verify_body_signature", "alg md5 is only a body-field plain hash (concat), never an HMAC (contract 0086 §8)")
    if isinstance(sg.get("message"), str) and hook_has(sg["message"], "{request.url}"):
        rep.add("warn", p, f"{where}/message", "verify_request_url", "{request.url} signs the site's public address: set system.rk auth.issuer to the https origin the vendor calls, else the request's Host header is used (contract 0086 §3)")
    if "message" in sg and "lines" in sg:
        rep.add("error", p, f"{where}/message", "verify_message", "message and lines do not go together (contract 0086 §3)")
    if "message" in sg and "concat" in sg:
        rep.add("error", p, f"{where}/message", "verify_message", "message does not go with concat: a body-field plain hash keeps the rules of contract 0002 (contract 0086 §3)")
    for k in ("message", "timestamp", "replay"):
        s = sg.get(k) if isinstance(sg.get(k), str) else ""
        for ph in re.findall(r"\{[^{}]*\}", s):
            if not HOOK_KNOWN.fullmatch(ph):
                rep.add("error", p, f"{where}/{k}", "verify_message", f'unknown placeholder "{ph}" in {k} (contract 0086 §3)')
            elif ph == "{form.sorted}" and kind != "form":
                rep.add("error", p, f"{where}/{k}", "verify_message", "{form.sorted} needs body: form (contract 0086 §3)")
            elif ph.startswith("{body.") and ph != "{body.raw}" and kind in ("text", "none", "edi"):
                rep.add("error", p, f"{where}/{k}", "verify_message", f"{ph} reads a field: body: {kind} has none (contract 0086 §3)")
            elif ph == "{signature}" and k != "replay":
                rep.add("error", p, f"{where}/{k}", "verify_message", "{signature} is for replay only (contract 0086 §4)")
            elif ph.startswith("{body.") and HOOK_OTHER_INDEX.search(ph):
                rep.add("error", p, f"{where}/{k}", "verify_message", f"{ph} indexes an item other than 0: a signed list item must be the list's only item (contract 0086 §3)")
    f = sg.get("field") if isinstance(sg.get("field"), str) else ""
    if HOOK_OTHER_INDEX.search("{body." + f + "}"):
        rep.add("error", p, f"{where}/field", "verify_message", f"{{body.{f}}} indexes an item other than 0: a signed list item must be the list's only item (contract 0086 §3)")
    parse_ts = False
    if "parse" in sg:
        pm = sg["parse"] if isinstance(sg["parse"], dict) else {}
        roles = pm.get("keys") if isinstance(pm.get("keys"), dict) else {}
        has_sig = False
        for n in sorted(roles):
            r = roles[n]
            if r == "signature":
                has_sig = True
            elif r == "timestamp":
                parse_ts = True
            else:
                rep.add("error", p, f"{where}/parse/keys/{n}", "verify_parse", f'parse role "{pystr(r)}" of "{n}" is not signature or timestamp (contract 0086 §3)')
        if not has_sig:
            rep.add("error", p, f"{where}/parse", "verify_parse", "parse needs keys with a signature role (contract 0086 §3)")
        for k in ("separator", "pair"):
            if pm.get(k) == "":
                rep.add("error", p, f"{where}/parse/{k}", "verify_parse", "parse separator and pair are not empty (contract 0086 §3)")
        if "prefix" in sg or "field" in sg:
            rep.add("error", p, f"{where}/parse", "verify_parse", "parse does not go with prefix or field (contract 0086 §3)")
    ts = sg.get("timestamp") if isinstance(sg.get("timestamp"), str) else ""
    if ts and not re.fullmatch(r"\{[^{}]+\}", ts.strip()):
        rep.add("error", p, f"{where}/timestamp", "verify_timestamp", "timestamp is exactly one placeholder ({header.X} or {body.<path>}) (contract 0086 §4)")
    if ts and parse_ts:
        rep.add("error", p, f"{where}/timestamp", "verify_timestamp", "the timestamp comes from timestamp: or a parse timestamp role, not both (contract 0086 §4)")
    if "max_age" in sg:
        ma = sg["max_age"] if isinstance(sg["max_age"], str) else ""
        d = _hook_duration(ma)
        if d is not None and (d < 1 or d > 24 * 3600):
            rep.add("error", p, f"{where}/max_age", "verify_timestamp", f'max_age "{pystr(sg["max_age"])}" is a duration from 1s to 24h (contract 0086 §4)')
        if not ts and not parse_ts:
            rep.add("error", p, f"{where}/max_age", "verify_timestamp", "max_age needs a timestamp (timestamp: or a parse timestamp role) (contract 0086 §4)")
        elif not hook_covered(sg, "{timestamp}"):
            rep.add("error", p, f"{where}/max_age", "verify_timestamp", "max_age needs a signed timestamp: the message must name {timestamp} or the timestamp's placeholder (contract 0086 §4)")
    if "replay" in sg and "max_age" not in sg:
        rep.add("error", p, f"{where}/replay", "verify_timestamp", "replay needs max_age: seen values are kept for a bounded time (contract 0086 §4)")
    rs = sg.get("replay") if isinstance(sg.get("replay"), str) else ""
    for ph in re.findall(r"\{[^{}]*\}", rs):
        if HOOK_KNOWN.fullmatch(ph) and not hook_covered(sg, ph):
            rep.add("error", p, f"{where}/replay", "verify_timestamp", f'replay placeholder "{ph}" is not signed: use {{signature}} or a value the message signs (contract 0086 §4)')


def check_webhook_handshake(rep, p, where, t, hs, vf):
    if t.get("via") != "webhook":
        rep.add("error", p, where, "verify_handshake", "handshake: is for a webhook trigger (contract 0086 §6)")
    signed = hs.get("signed") is True
    m = hs.get("method") if isinstance(hs.get("method"), str) else ""
    if signed and m.upper() != "POST":
        rep.add("error", p, f"{where}/signed", "verify_handshake", "a signed handshake is a POST (contract 0086 §6)")
    w = hs.get("when") if isinstance(hs.get("when"), str) else ""
    if not signed and HOOK_BODY_WORD.search(w):
        rep.add("error", p, f"{where}/when", "verify_handshake", "when reads body only with signed: true (contract 0086 §6)")
    resp = hs.get("respond") if isinstance(hs.get("respond"), dict) else {}
    tpls = [resp["body"]] if isinstance(resp.get("body"), str) else []
    hdrs = resp.get("headers") if isinstance(resp.get("headers"), dict) else {}
    for k in sorted(hdrs):
        if not hook_resp_header(k):
            rep.add("error", p, f"{where}/respond/headers/{k}", "verify_handshake", f'respond header "{k}" is not allowed: a handshake sets custom X- headers only (contract 0086 §6)')
        if isinstance(hdrs[k], str):
            tpls.append(hdrs[k])
    for s in tpls:
        for ph in re.findall(r"\{[^{}]*\}", s):
            if ph.startswith("{auth."):
                rep.add("error", p, f"{where}/respond", "verify_handshake", "a handshake never answers a secret: respond takes no {auth.*} (contract 0086 §6)")
            elif not HOOK_RESP_KNOWN.fullmatch(ph):
                rep.add("error", p, f"{where}/respond", "verify_handshake", f'unknown placeholder "{ph}" in respond (contract 0086 §6)')
            elif ph.startswith("{body.") and not signed:
                rep.add("error", p, f"{where}/respond", "verify_handshake", "respond reads {body.*} only with signed: true (contract 0086 §6)")
    if "challenge" in vf:
        rep.add("error", p, where, "verify_handshake", "a trigger has handshake or verify.challenge, not both (contract 0086 §6)")


def check_webhook_verify(rep, p, c):
    """Contract 0086 §9: webhook bodies, signed messages, freshness, replay, body values and handshakes (webhookVerify
    in validate_webhooks.go, same codes and messages)."""
    fields = (c.get("auth") or {}).get("fields") if isinstance(c.get("auth"), dict) else None
    secret = {f.get("name") for f in fields or [] if isinstance(f, dict) and f.get("secret") is True and isinstance(f.get("name"), str)}
    known = {f.get("name") for f in fields or [] if isinstance(f, dict) and isinstance(f.get("name"), str)}
    for i, t in enumerate(c.get("triggers") if isinstance(c.get("triggers"), list) else []):
        if not isinstance(t, dict):
            continue
        where = f"triggers/{i}"
        kind = t.get("body") if isinstance(t.get("body"), str) and t.get("body") else "json"
        vf = t.get("verify") if isinstance(t.get("verify"), dict) else {}
        if isinstance(vf.get("signature"), dict):
            check_webhook_signature(rep, p, f"{where}/verify/signature", vf["signature"], kind)
        if "verify" in t:
            hd = vf.get("header") if isinstance(vf.get("header"), str) else ""
            fd = vf.get("field") if isinstance(vf.get("field"), str) else ""
            eq = vf.get("equals") if isinstance(vf.get("equals"), str) else ""
            if hd and not eq:
                rep.add("error", p, f"{where}/verify/header", "verify_field", "verify.header needs equals, the secret auth field it must equal (contract 0086 §7)")
            if eq and not hd and not fd:
                rep.add("error", p, f"{where}/verify/equals", "verify_field", "verify.equals needs header or field (contract 0086 §7)")
            if hd and eq and eq.removeprefix("auth.") not in known:
                rep.add("error", p, f"{where}/verify/equals", "verify_field", f'verify.equals "{eq}" is not an auth field of this connector (contract 0086 §7)')
            sg = vf.get("signature")
            if isinstance(sg, dict) and not (isinstance(sg.get("header"), str) and sg["header"]) and not (isinstance(sg.get("field"), str) and sg["field"]):
                rep.add("error", p, f"{where}/verify/signature", "verify_none", "verify.signature names neither header nor field: there is no signature to check (contract 0086 §3)")
            # a signature that is not a map is no check either, whatever else the block declares (contract 0002,
            # refinement of 28 Nov 2026: the runtime refuses it)
            if ("signature" in vf and not isinstance(vf["signature"], dict)) or (not isinstance(vf.get("signature"), dict) and (not eq or (not hd and not fd))):
                rep.add("error", p, f"{where}/verify", "verify_none", "verify: names no check, so the kernel refuses every request: add signature, header + equals or field + equals (contract 0086 §7)")
        if "field" in vf:
            eq = vf.get("equals") if isinstance(vf.get("equals"), str) else ""
            if not eq:
                rep.add("error", p, f"{where}/verify/field", "verify_field", "verify.field needs equals, the secret auth field it must equal (contract 0086 §7)")
            elif eq.removeprefix("auth.") not in secret:
                rep.add("error", p, f"{where}/verify/equals", "sign_key_not_secret", f'verify.equals "{eq}" must name a secret auth field (contract 0086)')
            if "header" in vf:
                rep.add("error", p, f"{where}/verify/field", "verify_field", "verify.field and verify.header do not go together (contract 0086 §7)")
        if isinstance(t.get("handshake"), dict):
            check_webhook_handshake(rep, p, f"{where}/handshake", t, t["handshake"], vf)


def check_connector_auth(rep, sysdoc, conns):
    """Contract 0017 §2: system.rk connector_auth binds known connectors and fields; a secret field is a ${VAR}."""
    if not sysdoc or not conns or not isinstance(sysdoc[1], dict) or not isinstance(sysdoc[1].get("connector_auth"), dict):
        return
    p, ca = sysdoc[0], sysdoc[1]["connector_auth"]
    blocks = [("connector_auth", {k: v for k, v in ca.items() if k != "orgs"})]
    orgs = ca.get("orgs") if isinstance(ca.get("orgs"), dict) else {}
    for org in sorted(orgs):
        if isinstance(orgs[org], dict):
            blocks.append((f"connector_auth/orgs/{org}", orgs[org]))
    for where, block in blocks:
        for cn in sorted(block):
            if cn not in conns:
                rep.add("error", p, f"{where}/{cn}", "unknown_connector", f'"{cn}" is not a connector{suggest(cn, conns)}')
                continue
            if not isinstance(block[cn], dict):
                continue
            c = conns[cn][1] if isinstance(conns[cn][1], dict) else {}
            fields = {f.get("name"): f for f in ((c.get("auth") or {}).get("fields") or []) if isinstance(f, dict)}
            for fn in sorted(block[cn]):
                ref = SECRET_REF.match(block[cn][fn]) if isinstance(block[cn][fn], str) else None
                if ref and platform_env(ref.group(1)):
                    rep.add("error", p, f"{where}/{cn}/{fn}", "platform_env", f'{cn}.{fn} reads ${{{ref.group(1)}}}, a variable of the platform (RANGKA_*, RAKA_*, DATABASE_URL, PG*, VAULT_*, AWS_*, ...): bind a variable of your own (contract 0017 §2)')
                    continue
                if fn not in fields:
                    rep.add("error", p, f"{where}/{cn}/{fn}", "unknown_auth_field", f'connector {cn} has no auth field "{fn}"{suggest(fn, [k for k in fields if isinstance(k, str)])}')
                elif fields[fn].get("secret") is True and not (isinstance(block[cn][fn], str) and SECRET_REF.match(block[cn][fn])):
                    rep.add("error", p, f"{where}/{cn}/{fn}", "secret_literal", f'{cn}.{fn} is secret: bind it to a ${{VAR}} reference, not a literal (contract 0017 §2)')


def check_auth_upstream(rep, sysdoc):
    """Contract 0017 §2: auth.upstream client_id / client_secret may not read a platform variable."""
    if not sysdoc or not isinstance(sysdoc[1], dict):
        return
    p, auth = sysdoc[0], sysdoc[1].get("auth")
    ups = auth.get("upstream") if isinstance(auth, dict) else None
    for i, u in enumerate(ups if isinstance(ups, list) else []):
        if not isinstance(u, dict):
            continue
        for key in ("client_id", "client_secret"):
            ref = SECRET_REF.match(u[key]) if isinstance(u.get(key), str) else None
            if ref and platform_env(ref.group(1)):
                rep.add("error", p, f"auth/upstream/{i}/{key}", "platform_env", f'auth.upstream {key} reads ${{{ref.group(1)}}}, a variable of the platform (RANGKA_*, RAKA_*, DATABASE_URL, PG*, VAULT_*, AWS_*, ...): bind a variable of your own (contract 0017 §2)')


def check_two_factor_roles(rep, sysdoc, apps):
    """Contract 0100 §1: every role in auth.two_factor_roles is a role of a module or app."""
    if not sysdoc or not isinstance(sysdoc[1], dict):
        return
    p, auth = sysdoc[0], sysdoc[1].get("auth")
    rs = auth.get("two_factor_roles") if isinstance(auth, dict) else None
    roles = all_role_names(apps)
    for i, r in enumerate(rs if isinstance(rs, list) else []):
        if isinstance(r, str) and r not in roles:
            rep.add("error", p, f"auth/two_factor_roles/{i}", "unknown_role", f'role "{r}" is not a role of any module or app{suggest(r, roles)}')


def check_notify_email(rep, sysdoc):
    """notify.email: the password is a ${VAR} reference, and no setting reads a platform variable (contract 0017 §2)."""
    if not sysdoc or not isinstance(sysdoc[1], dict) or not isinstance(sysdoc[1].get("notify"), dict):
        return
    p, em = sysdoc[0], sysdoc[1]["notify"].get("email")
    if not isinstance(em, dict):
        return
    for key in ("host", "username", "password", "from"):
        ref = SECRET_REF.match(em[key]) if isinstance(em.get(key), str) else None
        if ref and platform_env(ref.group(1)):
            rep.add("error", p, f"notify/email/{key}", "platform_env", f'notify.email.{key} reads ${{{ref.group(1)}}}, a variable of the platform (RANGKA_*, RAKA_*, DATABASE_URL, PG*, VAULT_*, AWS_*, ...): bind a variable of your own (contract 0017 §2)')
        elif key == "password" and key in em and not ref:
            rep.add("error", p, "notify/email/password", "secret_literal", 'notify.email.password is secret: bind it to a ${VAR} reference, not a literal (contract 0017 §2)')


def check_files_unread_keys(rep, sysdoc):
    """Contract 0097 §1: system.rk files.bucket, endpoint, access_key and secret_key are never read."""
    if not sysdoc or not isinstance(sysdoc[1], dict) or not isinstance(sysdoc[1].get("files"), dict):
        return
    p, f = sysdoc[0], sysdoc[1]["files"]
    for key in ("bucket", "endpoint", "access_key", "secret_key"):
        if f.get(key) not in (None, ""):
            rep.add("warning", p, f"files/{key}", "files_key_unread", f"files.{key} is not read: S3 storage is the operator's setting (RANGKA_FILES_DRIVER=s3 and RANGKA_S3_*); remove it (contract 0097 §1)")


NOMINATIM_PUBLIC = "nominatim.openstreetmap.org"


def check_maps(rep, sysdoc):
    """Contract 0072 §2-3: {s} in the tile URL and subdomains come together; public Nominatim gets at most 1 request
    per second."""
    if not sysdoc or not isinstance(sysdoc[1], dict) or not isinstance(sysdoc[1].get("maps"), dict):
        return
    p, maps = sysdoc[0], sysdoc[1]["maps"]
    tiles = maps.get("tiles")
    if isinstance(tiles, dict) and isinstance(tiles.get("url"), str):
        has_s, subs = "{s}" in tiles["url"], tiles.get("subdomains")
        if has_s and not subs:
            rep.add("error", p, "maps/tiles/url", "maps_subdomains", "maps.tiles.url has {s} but maps.tiles.subdomains is not set: list the subdomains, or drop {s} (contract 0072 §2)")
        elif subs and not has_s:
            rep.add("error", p, "maps/tiles/subdomains", "maps_subdomains", "maps.tiles.subdomains is set but maps.tiles.url has no {s}: put {s} in the host, or drop subdomains (contract 0072 §2)")
    geo = maps.get("geocoder")
    if isinstance(geo, dict):
        rate = geo.get("rate_per_second", 1)
        url = geo.get("url") if isinstance(geo.get("url"), str) else ("https://" + NOMINATIM_PUBLIC if geo.get("provider", "nominatim") == "nominatim" else "")
        host = url.split("://", 1)[-1].split("/", 1)[0].split(":", 1)[0]
        if host == NOMINATIM_PUBLIC and isinstance(rate, (int, float)) and not isinstance(rate, bool) and rate > 1:
            rep.add("error", p, "maps/geocoder/rate_per_second", "maps_rate_limit", f"maps.geocoder.rate_per_second is {rate}: public Nominatim allows at most 1 request per second; lower it, or point maps.geocoder.url at your own Nominatim (contract 0072 §3)")


# ---------- outbound webhooks (contract 0092 §12); mirrors kernel/internal/meta/validate_webhooks.go
WEBHOOK_OPS = {"created", "updated", "submitted", "cancelled", "deleted"}
WEBHOOK_FILTER_MAX = 1000
WEBHOOK_NAME = re.compile(r"^[a-z][a-z0-9_]{0,39}$")
WEBHOOK_QUOTED = re.compile(r"'(?:[^'\\]|\\.)*'|\"(?:[^\"\\]|\\.)*\"")
WEBHOOK_CALL = re.compile(r"([A-Za-z_][A-Za-z0-9_]*)\s*\(")


def webhook_url_problem(u):
    if not u.startswith("https://"):
        return "must start with https://"
    if any(c <= " " or c == "\x7f" for c in u):
        return "must not contain spaces or control characters"
    if "${" in u:
        return "must not hold ${VAR}: every member can read it, and the body is signed instead"
    if "#" in u:
        return "must not have a fragment (#...)"
    auth = re.split(r"[/?]", u[len("https://"):], maxsplit=1)[0]
    if "@" in auth:
        return "must not carry user info (user:password@)"
    if auth.startswith("["):
        return "must name a DNS host, not an IP address"
    host = auth.split(":", 1)[0].lower()
    if host == "":
        return "has no host"
    if re.fullmatch(r"[0-9.]+", host):
        return "must name a DNS host, not an IP address"
    if host == "localhost" or host.endswith(".localhost"):
        return "must not point at localhost"
    return ""


def webhook_event_problem(ev, models):
    bad = f'event "{ev}" is not <model>.<op> (created, updated, submitted, cancelled, deleted), <model>.* or custom:<name>'
    if ev.startswith("custom:"):
        return "" if WEBHOOK_NAME.fullmatch(ev[len("custom:"):]) else bad
    i = ev.rfind(".")
    if i <= 0:
        return bad
    model, op = ev[:i], ev[i + 1:]
    if op != "*" and op not in WEBHOOK_OPS:
        return bad
    if model not in models:
        return f'event "{ev}": "{model}" is not a model{suggest(model, sorted(models))}'
    return ""


def webhook_filter_problem(f):
    if len(f) > WEBHOOK_FILTER_MAX:
        return "filter is longer than 1,000 characters (contract 0092 §5)"
    if f.count("(") != f.count(")"):
        return f"unbalanced parentheses in `{f}`"
    for m in WEBHOOK_CALL.finditer(WEBHOOK_QUOTED.sub("''", f)):
        if m.group(1) not in ("has", "in"):
            return f"filter calls {m.group(1)}(): webhook filters allow no function or method calls (contract 0092 §5)"
    return ""


def check_webhooks(rep, sysdoc, allmodels, apps):
    """Contract 0092 §12: system.rk webhooks."""
    if not sysdoc or not isinstance(sysdoc[1], dict) or not isinstance(sysdoc[1].get("webhooks"), list):
        return
    p = sysdoc[0]
    roles = {"owner"}.union(*[a["roles"] for a in apps.values()])
    seen = set()
    for i, w in enumerate(sysdoc[1]["webhooks"]):
        if not isinstance(w, dict):
            continue
        at = f"webhooks/{i}"
        n = w.get("name")
        if isinstance(n, str):
            if n in seen:
                rep.add("error", p, f"{at}/name", "webhook_duplicate", f'webhook "{n}" is declared twice; names are unique')
            seen.add(n)
        if isinstance(w.get("url"), str):
            why = webhook_url_problem(w["url"])
            if why:
                rep.add("error", p, f"{at}/url", "webhook_url_invalid", f"webhook url {why} (contract 0092 §1)")
        for j, e in enumerate(w.get("events") if isinstance(w.get("events"), list) else []):
            if isinstance(e, str):
                why = webhook_event_problem(e, allmodels)
                if why:
                    rep.add("error", p, f"{at}/events/{j}", "webhook_event_unknown", why)
        r = w.get("role")
        if isinstance(r, str) and r not in roles:
            rep.add("error", p, f"{at}/role", "webhook_role_unknown", f'role "{r}" is not a role of any module or app{suggest(r, sorted(roles))}')
        if isinstance(w.get("filter"), str):
            why = webhook_filter_problem(w["filter"])
            if why:
                rep.add("error", p, f"{at}/filter", "webhook_filter_invalid", why)


def validate_more(rep, V, root, apps, allmodels, only, site, connectors):
    # load (in this order, so syntax problems are reported the same way everywhere)
    flows, roles, conns, sdocs, overlays = {}, [], {}, {}, {}
    conn_origin, conn_dup = {}, set()  # where each connector came from: "shared" directory or "site"
    app_overlays = {}  # <site>/custom/app.<app>.rk by app name (contract 0049)
    app_imports, site_imports, prints, letterheads, processes, screens = [], [], [], {}, [], []
    portals, mappings, reports = [], [], []
    messages, msg_overlays = [], {}  # contract 0116 §5, §7
    translations = []  # contract 0125 §4
    patches = []  # contract 0134
    tests = []  # contract 0137
    scripts, stray_scripts = [], []  # contract 0108
    for name, a in apps.items():
        for st, p in rkfile.listdir(os.path.join(a["dir"], "flows")):
            f = rep.load(p)
            if f is not None:
                flows[st] = (name, p, f)
        if a["kind"] == "site":
            continue  # the rest of the site is loaded below
        for st, p in rkfile.listdir(os.path.join(a["dir"], "imports")):
            d = rep.load(p)
            if d is not None:
                app_imports.append((name, st, p, d))
        for st, p in rkfile.listdir(os.path.join(a["dir"], "roles")):
            r = rep.load(p)
            if r is not None:
                roles.append((name, st, p, r))
        load_prints(rep, prints, name, a["dir"])
        load_processes(rep, processes, name, a["dir"])
        load_screens(rep, screens, name, a["dir"])
        load_portals(rep, portals, name, a["dir"])
        load_mappings(rep, mappings, name, a["dir"])
        load_messages(rep, messages, name, a["dir"])
        load_reports(rep, reports, name, a["dir"])
        load_translations(rep, translations, name, a["dir"])
        load_patches(rep, patches, name, a["dir"])  # contract 0134 §1
        load_tests(rep, tests, name, a["dir"])
        load_scripts(rep, scripts, stray_scripts, name, a["dir"])  # contract 0108 §2
    if site:
        for stem in ("system", "features", "config"):
            p = rkfile.find(site, stem)
            if p:
                d = rep.load(p)
                if d is not None:
                    sdocs[stem + ".rk"] = (p, d)
        for sub in ("themes", "layouts"):
            for st, p in rkfile.listdir(os.path.join(site, sub)):
                d = rep.load(p)
                if d is not None:
                    sdocs[f"{sub}/{st}.rk"] = (p, d)
        for st, p in rkfile.listdir(os.path.join(site, "imports")):
            d = rep.load(p)
            if d is not None:
                site_imports.append(("", st, p, d))
        for st, p in rkfile.listdir(os.path.join(site, "custom")):
            d = rep.load(p)
            if d is not None:
                if st.startswith("app."):  # a model name has no dot
                    app_overlays[st[4:]] = (p, d)
                elif st.startswith("message."):  # contract 0116 §7
                    msg_overlays[st[8:]] = (p, d)
                else:
                    overlays[st] = (p, d)
        for st, p in rkfile.listdir(os.path.join(site, "dashboards")):
            d = rep.load(p)
            if d is not None:
                sdocs[f"dashboards/{st}.rk"] = (p, d)
        load_prints(rep, prints, "", site)
        load_processes(rep, processes, "", site)
        heads = [("", rkfile.find(site, "letterhead"))] + rkfile.listdir(os.path.join(site, "letterheads"))
        for org, p in heads:
            d = rep.load(p) if p else None
            if d is not None:
                sdocs["letterheads/" + org + ".rk" if org else "letterhead.rk"] = (p, d)
                letterheads[org] = (p, d)
        load_mappings(rep, mappings, "", site)
        load_messages(rep, messages, "", site)
        load_reports(rep, reports, "", site)
        load_portals(rep, portals, "", site)   # site forms (contract 0129 §1)
        load_translations(rep, translations, "", site)
        load_tests(rep, tests, "", site)
        load_scripts(rep, scripts, stray_scripts, "site", site)  # contract 0108 §2: the site company module's scripts
    if connectors and os.path.isdir(connectors):
        for cn in sorted(os.listdir(connectors)):
            p = rkfile.find(os.path.join(connectors, cn), "connector")
            if p:
                d = rep.load(p)
                if d is not None:
                    conns[cn] = (p, d)
                    conn_origin[cn] = "shared"
    # company connectors (contract 0033 §2): <site>/connectors/<x_name>/connector.rk, after the shared directory
    if site and os.path.isdir(os.path.join(site, "connectors")):
        sc = os.path.join(site, "connectors")
        for cn in sorted(os.listdir(sc)):
            if not os.path.isdir(os.path.join(sc, cn)):
                continue
            p = rkfile.find(os.path.join(sc, cn), "connector")
            if p:
                d = rep.load(p)
                if d is not None:
                    if cn in conns and conn_origin.get(cn) == "shared":
                        conn_dup.add(cn)
                    conns[cn] = (p, d)
                    conn_origin[cn] = "site"

    mapping_by = resolve_mappings(mappings)
    msg_by = message_bases(messages)
    check_module_notices(rep, apps, allmodels, only)  # contract 0066 §1.1
    check_limit_scopes(rep, apps, allmodels, only)  # contract 0057 §5
    # flows
    called = called_flows(flows)  # contract 0117 §4: a flow only run_flow runs needs no on: or schedule:
    for _app, _p, _m in allmodels.values():  # nor one a flow action runs (contract 0139 §5)
        for _ac in _m.get("actions") or [] if isinstance(_m, dict) and isinstance(_m.get("actions"), list) else []:
            if isinstance(_ac, dict) and isinstance(_ac.get("flow"), str):
                called.add(_ac["flow"])
    for fname in sorted(flows):
        app, p, f = flows[fname]
        if only and app not in only:
            continue
        schema_errors(rep, V, "flow", p, f)
        if f.get("name") != fname:
            rep.add("error", p, "name", "name_mismatch", f'flow name "{f.get("name")}" must match the file name "{fname}"')
        if not f.get("on") and not f.get("schedule") and f.get("extends") is None and fname not in called:  # extends: contract 0156
            rep.add("warn", p, "(root)", "never_runs", "a flow needs on: (an event) or schedule: (cron)")
        conditional_as(rep, p, f.get("steps"))
        on = f.get("on")
        if isinstance(on, str) and "." in on:
            head, ev = on.split(".", 1)
            if head in allmodels:
                if ev not in FLOW_EVENTS:
                    rep.add("error", p, "on", "unknown_event", f'"{ev}" is not an event of model {head} ({", ".join(FLOW_EVENTS)})')
            elif conns:
                if head not in conns:
                    rep.add("error", p, "on", "unknown_connector", f'"{head}" is not a connector{suggest(head, conns)}')
                elif ev not in [t.get("name") for t in conns[head][1].get("triggers", [])]:
                    rep.add("error", p, "on", "unknown_trigger", f'connector {head} has no trigger "{ev}"')
                elif any(isinstance(t, dict) and t.get("name") == ev and t.get("via") == "poll" and not (isinstance(t.get("action"), str) and t.get("action"))
                         for t in conns[head][1].get("triggers", [])):
                    rep.add("warn", p, "on", "poll_action_missing", f'poll trigger {on} names no action to send: the kernel does not poll it, so this flow never runs (contract 0002 §A.1)')
        check_flow_trigger(rep, p, f, allmodels)  # contract 0116 §1, §3
        parens(rep, p, "if", f.get("if"))
        check_steps(rep, p, "steps", f.get("steps", []), allmodels, conns, mapping_by, on if isinstance(on, str) else flow_extends_on(f), flows)
        check_flow_notices(rep, p, app, f, apps, allmodels, msg_by)  # contract 0066 §1.2, §6; 0116 §6
    check_action_flows(rep, allmodels, flows, only)  # contract 0139 §5
    check_virtual_models(rep, allmodels, only, conns)  # contract 0157 §6

    # imports
    for app, st, p, d in sorted(app_imports, key=lambda x: (x[0], x[1])):
        if only and app not in only:
            continue
        check_import(rep, V, allmodels, st, p, d)

    # roles
    for app, st, p, r in roles:
        if only and app not in only:
            continue
        schema_errors(rep, V, "role", p, r)
        if r.get("name") != st:
            rep.add("error", p, "name", "name_mismatch", f'role name "{r.get("name")}" must match the file name "{st}"')
        if st == MEMBER_ROLE:
            rep.add("error", p, "name", "reserved_role", f'"{st}" is the pseudo-role the kernel gives every member (contract 0074); name the role file otherwise')
        check_scope(rep, p, r, allmodels)

    check_member_record(rep, allmodels, roles)

    # connectors
    for cn in sorted(conns):
        p, c = conns[cn]
        schema_errors(rep, V, "connector", p, c)
        if c.get("name") != cn:
            rep.add("error", p, "name", "name_mismatch", f'connector name "{c.get("name")}" must match the directory name "{cn}"')
        if not cn.startswith("x_") and isinstance(c, dict) and not c.get("summary"):
            rep.add("warn", p, "(root)", "catalogue_summary_missing", f'connector "{cn}" has no summary: add one sentence in plain words for the catalogue (contract 0036)')
        if isinstance(c, dict):
            check_company_connector(rep, p, cn, c, conn_origin.get(cn), cn in conn_dup, flows, allmodels,
                                    lambda n: (mapping_by[n][3].get("target") if n in mapping_by and isinstance(mapping_by[n][3], dict) and isinstance(mapping_by[n][3].get("target"), str) else ""))
            check_host_connector(rep, p, cn, c)
            check_certification(rep, p, cn, c)
            check_environments(rep, p, c)
            check_secret_hosts(rep, p, c)
            check_path_secrets(rep, p, c)  # contract 0161
            check_body_secrets(rep, p, c)  # contract 0163
            check_oauth_grants(rep, p, c)
            check_account_hosts(rep, p, cn, c)
            check_consent(rep, p, cn, c)
            check_poll_triggers(rep, p, c)
            check_mail(rep, p, c)
            check_request_bodies(rep, p, cn, c)
            check_transports(rep, p, c)
            check_db_bus(rep, p, cn, c)
            check_device_triggers(rep, p, c)  # contract 0138 §1

    if site:
        check_site(rep, V, root, apps, allmodels, sdocs, conns, overlays, flows)
        for app, st, p, d in sorted(site_imports, key=lambda x: x[1]):
            check_import(rep, V, allmodels, st, p, d)
        check_overlays(rep, V, apps, allmodels, overlays)
        check_app_overlays(rep, V, apps, app_overlays)
    check_prints(rep, V, allmodels, only, prints, site, letterheads, sdocs.get("config.rk"))
    check_processes(rep, V, allmodels, only, processes)
    check_screens(rep, V, apps, allmodels, only, screens, prints)
    check_portals(rep, V, apps, allmodels, only, portals, prints, site)
    check_mappings(rep, V, allmodels, only, mappings, conns, overlays)
    check_messages(rep, V, allmodels, only, messages, prints, msg_overlays, site)  # contract 0116 §5, §7
    check_reports(rep, V, allmodels, only, reports)
    check_translations(rep, V, only, translations)  # contract 0125 §4
    check_patches(rep, V, apps, allmodels, only, patches, conns, mapping_by, flows)  # contract 0134
    check_tests(rep, V, apps, allmodels, only, tests)  # contract 0137
    check_scripts(rep, V, apps, allmodels, only, scripts, stray_scripts, roles, sdocs.get("system.rk"))  # contract 0108
    check_extends(rep, apps, allmodels, only, flows, scripts)  # contract 0156


MEMBER_OWNED = ("email", "role", "outlets", "access", "account_id")


def check_member_record(rep, allmodels, roles):
    """A model named user with an account_id field is the member record (contract 0056 section 1, 5): its
    kernel-owned fields must be read_only, and phone and email must be hidden from every role but owner and
    head_office."""
    entry = allmodels.get("user")
    if not entry:
        return
    _, p, m = entry
    fields = {f.get("name"): f for f in (m.get("fields") or []) if isinstance(f, dict)} if isinstance(m, dict) else {}
    if "account_id" not in fields:
        return
    for name in MEMBER_OWNED:
        if name in fields and fields[name].get("read_only") is not True:
            rep.add("error", p, f"user/{name}", "member_field_writable", "kernel-owned field must be read_only")
    names = sorted({st for _, st, _, _ in roles})
    for name in ("phone", "email"):
        if name not in fields:
            continue
        hidden = fields[name].get("hidden_for") or []
        for role in names:
            if role not in ("owner", "head_office") and role not in hidden:
                rep.add("warn", p, f"user/{name}", "contact_field_visible", f'role "{role}" is not in hidden_for')


# The pseudo-role every member holds next to their own role (contract 0074 §1).
MEMBER_ROLE = "member"


MEMBER_TERM = re.compile(r"^(?:[A-Za-z_][A-Za-z0-9_.]*\s*==\s*user\.name|user\.name\s*==\s*[A-Za-z_][A-Za-z0-9_.]*)$")


def split_top(s, op):
    """s split on op outside parentheses, brackets and quotes; parts trimmed (splitTop in validate.go)."""
    out, depth, start, quote, i = [], 0, 0, "", 0
    while i < len(s):
        c = s[i]
        if quote:
            if c == "\\":
                i += 1
            elif c == quote:
                quote = ""
        elif c in "'\"":
            quote = c
        elif c in "([{":
            depth += 1
        elif c in ")]}":
            depth -= 1
        elif depth == 0 and s.startswith(op, i):
            out.append(s[start:i].strip())
            i += len(op) - 1
            start = i + 1
        i += 1
    return out + [s[start:].strip()]


def strip_parens(s):
    """s without parentheses that wrap the whole of it (stripParens in validate.go)."""
    while s.startswith("(") and s.endswith(")"):
        inner, depth, whole = s[1:-1], 0, True
        for c in inner:
            if c == "(":
                depth += 1
            elif c == ")":
                depth -= 1
                if depth < 0:
                    whole = False
                    break
        if not whole or depth != 0:
            break
        s = inner.strip()
    return s


def member_scoped(cond):
    """Every top-level || branch has a top-level && term <field> == user.name (MemberScoped, contract 0074 §2)."""
    return all(any(MEMBER_TERM.match(strip_parens(t)) for t in split_top(b, "&&")) for b in split_top(cond, "||"))


def check_member_grant(rep, p, i, g):
    """permissions/i granted to the member pseudo-role (contract 0074 §2): an if: on user.name, member actions only."""
    cond = g.get("if") if isinstance(g.get("if"), str) else ""
    if not member_scoped(cond):
        rep.add("error", p, f"permissions/{i}/if", "member_grant_unscoped", "a member grant needs an if: where every || branch requires <field> == user.name (the person's own records, contract 0074)")
    for a in ("cancel", "amend", "export", "import", "customize", "rename"):
        if g.get(a) is True:
            rep.add("error", p, f"permissions/{i}/{a}", "member_grant_action", f"a member grant cannot give {a}; only read, create, write, delete, submit and print (contract 0074)")


def check_scope(rep, p, r, allmodels):
    """Role scope (contract 0010): at least one scope field must be a field of some installed model."""
    sc = r.get("scope")
    if not isinstance(sc, dict):
        return
    f = sc.get("field")
    fields = [f] if isinstance(f, str) else [x for x in f if isinstance(x, str)] if isinstance(f, list) else []
    known = {fd.get("name") for _, _, m in allmodels.values() if isinstance(m, dict)
             for fd in (m.get("fields") if isinstance(m.get("fields"), list) else []) if isinstance(fd, dict)}
    # a list may name fields only an optional module has: those narrow nothing (warning); none existing is an error
    level = "warn" if any(name in known for name in fields) else "error"
    for name in fields:
        if name not in known:
            rep.add(level, p, "scope/field", "unknown_scope_field", f'scope field "{name}" is not a field of any installed model')


def import_map(d):
    """(CEL text, match, create) per key of an import map: block, in file order, as meta/imports.go reads it."""
    out = {}
    if not isinstance(d, dict):
        return out
    for k, v in d.items():
        match, create = "", False
        if isinstance(v, dict):
            match = v.get("match") if isinstance(v.get("match"), str) else ""
            create = v.get("create") is True
            v = v.get("value")
        cel = v[1:].strip() if isinstance(v, str) and v.startswith("=") else ""
        out[k] = (cel, match, create)
    return out


def check_import_map(rep, p, at, entries, model, fields, allmodels):
    for k, (cel, match, create) in entries.items():
        w = f"{at}/{k}"
        f = fields.get(k)
        if f is None and k not in SYSTEM_FIELDS:
            rep.add("error", p, w, "unknown_field", f'"{k}" is not a field of {model}')
        if cel:
            parens(rep, p, w, cel)
        if create and f is not None:  # contract 0132 §1
            t = f.get("type")
            if t not in ("link", "multilink"):
                rep.add("error", p, w + "/create", "import_link_create", f'create needs a link or multilink field; "{k}" is a {t} field')
            elif not match:
                rep.add("error", p, w + "/create", "import_link_create", "create needs match: the field the new record gets")
        if not match or f is None:
            continue
        if f.get("type") not in ("link", "multilink"):
            rep.add("error", p, w + "/match", "not_a_link", f'"{k}" is not a link field')
            continue
        to = f.get("to")
        if isinstance(to, str) and to in allmodels:
            if match not in {x["name"] for x in allmodels[to][2].get("fields", []) if "name" in x} | SYSTEM_FIELDS:
                rep.add("error", p, w + "/match", "unknown_field", f'"{match}" is not a field of {to}')


def check_import(rep, V, allmodels, stem, p, d):
    schema_errors(rep, V, "import", p, d)
    if not isinstance(d, dict):
        return
    if d.get("name") != stem:
        rep.add("error", p, "name", "name_mismatch", f'import name "{d.get("name")}" must match the file name "{stem}"')
    model = d.get("model")
    if not isinstance(model, str) or not model:
        return
    if model not in allmodels:
        rep.add("error", p, "model", "unknown_model", f'"{model}" is not a model{suggest(model, allmodels)}')
        return
    if is_virtual(allmodels, model):  # contract 0157 §5
        rep.add("error", p, "model", "virtual_write", virtual_write_msg(model, "nothing can be imported into it"))
        return
    fields = {f["name"]: f for f in allmodels[model][2].get("fields", []) if "name" in f}
    lines = d.get("lines") if isinstance(d.get("lines"), dict) else None
    child, child_name = None, ""
    if lines and isinstance(lines.get("field"), str) and lines["field"]:
        lf = lines["field"]
        if lf not in fields:
            rep.add("error", p, "lines/field", "unknown_field", f'"{lf}" is not a field of {model}')
        elif fields[lf].get("type") != "table":
            rep.add("error", p, "lines/field", "not_a_table", f'"{lf}" is not a table field of {model}')
        else:
            of = fields[lf].get("of")
            if isinstance(of, str) and of in allmodels:
                child_name = of
                child = {f["name"]: f for f in allmodels[of][2].get("fields", []) if "name" in f}
    check_import_map(rep, p, "map", import_map(d.get("map")), model, fields, allmodels)
    if lines and child is not None:
        check_import_map(rep, p, "lines/map", import_map(lines.get("map")), child_name, child, allmodels)
    if d.get("per") == "outlet":
        o = fields.get("outlet")
        if not o or o.get("type") != "link" or o.get("to") != "outlet":
            rep.add("error", p, "per", "import_per_outlet", f'per: outlet needs a link field "outlet" to outlet on {model}')
        if not d.get("key"):
            rep.add("warn", p, "per", "import_no_key", "per: outlet imports should set key so overlapping files are not imported twice")
    check_import_modes(rep, p, d, model, fields, lines, child_name, child)


IMPORT_MATCH_TYPES = {"data", "int", "barcode", "phone", "email", "npwp", "url"}


def check_import_modes(rep, p, d, model, fields, lines, child_name, child):
    """mode, match, lines.mode and lines.key (contract 0132 §7), as meta/validate_imports.go importModes."""
    mode = d.get("mode") if isinstance(d.get("mode"), str) and d.get("mode") else "create"
    updates = mode in ("update", "upsert")
    match = d.get("match") if isinstance(d.get("match"), str) else ""
    amap = import_map(d.get("map"))
    if updates and not match:
        rep.add("error", p, "mode", "import_match", f"mode: {mode} needs match: the field that finds the record")
    elif not updates and match:
        rep.add("error", p, "match", "import_match", "match is only used with mode: update or upsert")
    elif updates:
        ok = True
        if match != "name":
            f = fields.get(match)
            if f is None:
                rep.add("error", p, "match", "unknown_field", f'"{match}" is not a field of {model}')
                ok = False
            elif f.get("type") not in IMPORT_MATCH_TYPES:
                rep.add("error", p, "match", "import_match", f'"{match}" cannot identify a record (type {f.get("type")}); use name or a data, int, barcode, phone, email, npwp or url field')
                ok = False
        if not ok:
            pass
        elif match not in amap:
            rep.add("error", p, "match", "import_match", f'match "{match}" must be mapped in map')
        elif lines is not None and not d.get("group") and amap[match][0]:
            rep.add("error", p, "match", "import_match", f'match "{match}" must come from a column when lines has no group')
    if lines is None:
        return
    lm = lines.get("mode") if isinstance(lines.get("mode"), str) and lines.get("mode") else "replace"
    key = lines.get("key") if isinstance(lines.get("key"), str) else ""
    if lm in ("append", "update") and not updates:
        rep.add("error", p, "lines/mode", "import_lines_mode", f"lines mode: {lm} needs mode: update or upsert")
    if lm == "update" and not key:
        rep.add("error", p, "lines/mode", "import_lines_mode", "lines mode: update needs key")
    if not key:
        return
    if lm != "update":
        rep.add("error", p, "lines/key", "import_lines_mode", "lines key is only used with lines mode: update")
    elif child is None:
        pass
    elif key not in child and key not in SYSTEM_FIELDS:
        rep.add("error", p, "lines/key", "unknown_field", f'"{key}" is not a field of {child_name}')
    elif key not in import_map(lines.get("map")):
        rep.add("error", p, "lines/key", "import_lines_mode", f'lines key "{key}" must be mapped in lines/map')


def check_transition_step(rep, p, at, tr, allmodels):
    """Contract 0107 §5: a transition: step names a model with a workflow and an auto transition (validate_ext.go transitionStep)."""
    parens(rep, p, f"{at}/name", tr.get("name"))
    mn = tr.get("model")
    if not isinstance(mn, str) or mn == "":
        return
    if mn not in allmodels:
        rep.add("error", p, f"{at}/model", "unknown_model", f'"{mn}" is not a model{suggest(mn, allmodels)}')
        return
    wf = allmodels[mn][2].get("workflow")
    if not isinstance(wf, dict):
        rep.add("error", p, f"{at}/model", "workflow_step_unknown", f'"{mn}" has no workflow')
        return
    trs = [t for t in wf.get("transitions", []) if isinstance(t, dict)]
    name = tr.get("transition")
    if isinstance(name, str):
        t = next((t for t in trs if t.get("name") == name), None)
        if t is None:
            rep.add("error", p, f"{at}/transition", "workflow_step_unknown", f'"{name}" is not a transition of {mn}')
        elif not t.get("auto"):
            rep.add("error", p, f"{at}/transition", "workflow_step_not_auto", f'"{name}" is not auto: true; a flow can only run auto transitions (contract 0107 §5)')
    to = tr.get("to")
    if isinstance(to, str) and not any(t.get("auto") and t.get("to") == to for t in trs):
        rep.add("error", p, f"{at}/to", "workflow_step_unknown", f'no auto transition of {mn} goes to "{to}"')


def check_steps(rep, p, at, steps, allmodels, conns, mappings=None, on="", flows=None):
    if not isinstance(steps, list):
        return
    for i, st in enumerate(steps):
        if not isinstance(st, dict):
            continue
        w = f"{at}/{i}"
        for k in ("find", "find_all", "create"):
            mn = st.get(k)
            if isinstance(mn, str):
                if k == "create" and mn in allmodels and is_virtual(allmodels, mn):  # contract 0157 §5
                    rep.add("error", p, f"{w}/create", "virtual_write", virtual_write_msg(mn, "a flow cannot create its records"))
                if mn not in allmodels:
                    rep.add("error", p, f"{w}/{k}", "unknown_model", f'"{mn}" is not a model{suggest(mn, allmodels)}')
                elif isinstance(st.get("set"), dict):
                    known = {x["name"] for x in allmodels[mn][2].get("fields", []) if "name" in x} | SYSTEM_FIELDS
                    for fk in sorted(st["set"]):
                        if fk not in known:
                            rep.add("error", p, f"{w}/set/{fk}", "unknown_field", f'"{fk}" is not a field of {mn}')
        if isinstance(st.get("transition"), dict):
            check_transition_step(rep, p, f"{w}/transition", st["transition"], allmodels)
        call = st.get("call")
        if isinstance(call, str) and "." in call and conns:
            cn, act = call.split(".", 1)
            if cn not in conns:
                rep.add("error", p, f"{w}/call", "unknown_connector", f'"{cn}" is not a connector{suggest(cn, conns)}')
            elif act not in [x.get("name") for x in conns[cn][1].get("actions", [])]:
                rep.add("error", p, f"{w}/call", "unknown_action", f'connector {cn} has no action "{act}"')
        if "call" in st:
            check_call_answer(rep, p, w, at, st, conns, steps[i + 1:])  # contract 0139 §1
        check_mapping_step(rep, p, w, st, mappings or {}, on)  # contract 0081 §3
        if isinstance(st.get("run_flow"), str):
            check_run_flow_step(rep, p, f"{w}/run_flow", st["run_flow"], flows or {})
        for k in ("where", "if", "for_each", "from"):
            parens(rep, p, f"{w}/{k}", st.get(k))
        if isinstance(st.get("approve"), dict):
            parens(rep, p, f"{w}/approve/when", st["approve"].get("when"))
        if isinstance(st.get("set"), dict):
            for fk in sorted(st["set"]):
                parens(rep, p, f"{w}/set/{fk}", st["set"][fk])
        if isinstance(st.get("values"), dict):  # an emit step (contract 0092 §6)
            for fk in sorted(st["values"]):
                parens(rep, p, f"{w}/values/{fk}", st["values"][fk])
        for k in ("with", "return"):  # run_flow and return steps (contract 0117 §4, §5)
            if isinstance(st.get(k), dict):
                for fk in sorted(st[k]):
                    parens(rep, p, f"{w}/{k}/{fk}", st[k][fk])
            elif k == "return":
                parens(rep, p, f"{w}/return", st.get(k))
        if isinstance(st.get("fx_rate"), dict):  # contract 0159 §4
            for fk in sorted(st["fx_rate"]):
                parens(rep, p, f"{w}/fx_rate/{fk}", st["fx_rate"][fk])
        for k in ("then", "else", "do", "on_fail"):
            check_steps(rep, p, f"{w}/{k}", st.get(k), allmodels, conns, mappings, on, flows)
        if isinstance(st.get("do"), list):
            no_pause(rep, p, f"{w}/do", st["do"])


ANSWER_AT = re.compile(r"^steps(/[0-9]+/do)?$")  # contract 0139 §2: top level, or directly in a top-level for_each


def check_call_answer(rep, p, w, at, st, conns, after=()):
    """a call step's answer:, on_fail: and timeout: (contract 0139 §1); mirrors validate_ext.go callAnswer."""
    if "answer" not in st:
        for k in ("on_fail", "timeout"):
            if k in st:
                rep.add("error", p, f"{w}/{k}", "call_answer_keys", f"{k} goes with answer: (contract 0139 §1)")
        return
    if "as" in st:
        rep.add("error", p, f"{w}/as", "call_answer_keys", "as: holds a queued call; a call with answer: keeps the answer in its answer variable, so not both (contract 0139 §1)")
    if st.get("answer") == "event":
        rep.add("error", p, f"{w}/answer", "call_answer_keys", "answer: cannot be event, the run's trigger (contract 0139 §1)")
    if not ANSWER_AT.match(at):
        rep.add("error", p, f"{w}/answer", "call_answer_nested", "a call with answer: is allowed only at the top level of a flow or directly in the do: of a top-level for_each: the run goes on from the next step there, in a new transaction (contract 0139 §2)")
    call = st.get("call")
    if isinstance(call, str) and "." in call:
        cn, act = call.split(".", 1)
        if cn in (conns or {}):
            acts = conns[cn][1].get("actions") if isinstance(conns[cn][1], dict) else None
            for a in acts if isinstance(acts, list) else []:
                a = a if isinstance(a, dict) else {}
                if pystr(a.get("name")) != act:
                    continue
                if not (isinstance(a.get("output"), dict) and a["output"]):
                    rep.add("error", p, f"{w}/answer", "call_answer_output", f"connector {cn} action {act} declares no output:; answer: holds only the fields an action declares (contract 0139 §3)")
                elif isinstance(st.get("answer"), str) and st["answer"]:
                    check_answer_fields(rep, p, w, st["answer"], cn, act, sorted(a["output"]), st, after)
    on_fail_pause(rep, p, f"{w}/on_fail", st.get("on_fail"))


def check_answer_fields(rep, p, w, name, cn, act, declared, st, after):
    """the fields steps read from an answer variable against the declared output: (contract 0139 §3,
    call_answer_field); mirrors validate_ext.go answerFields."""
    rx = re.compile(r"""'(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*"|(^|[^A-Za-z0-9_.])""" + re.escape(name) + r"\.([A-Za-z_][A-Za-z0-9_]*)")

    def check(at, x, allowed, why):
        for where, s in walk_strings_at(at, x):
            seen = set()
            for m in rx.finditer(s):
                f = m.group(2)
                if not f or f in seen or f in allowed:
                    continue
                seen.add(f)
                rep.add("error", p, where, "call_answer_field", why(f))

    check(f"{w}/on_fail", st.get("on_fail"), ["error"], lambda f: f"{name}.{f}: in on_fail {name} holds only error (code, message, status) (contract 0139 §4)")
    base, idx = w.rsplit("/", 1)
    for j, sv in enumerate(after):
        if isinstance(sv, dict) and (sv.get("as") == name or sv.get("answer") == name):
            break
        check(f"{base}/{int(idx) + 1 + j}", sv, declared,
              lambda f: f"{name}.{f}: connector {cn} action {act} declares no output field {f} (declared: {', '.join(declared)}); answer: holds only the declared fields (contract 0139 §3)")


def walk_strings_at(at, x):
    """every string in x with its path under at (map keys sorted, list items in order); validate_ext.go walkStringsAt."""
    if isinstance(x, str):
        yield at, x
    elif isinstance(x, dict):
        for k in sorted(x):
            yield from walk_strings_at(f"{at}/{k}", x[k])
    elif isinstance(x, list):
        for i, y in enumerate(x):
            yield from walk_strings_at(f"{at}/{i}", y)


def on_fail_pause(rep, p, at, steps):
    """wait and approve under a call's on_fail: (contract 0139 §4); mirrors validate_ext.go onFailPause."""
    for i, st in enumerate(steps if isinstance(steps, list) else []):
        if not isinstance(st, dict):
            continue
        w = f"{at}/{i}"
        for k in ("wait", "approve"):
            if k in st:
                rep.add("error", p, w, "call_answer_nested", f"{k} is not allowed in on_fail: those steps end the run (contract 0139 §4)")
        for k in ("then", "else", "on_fail"):
            on_fail_pause(rep, p, f"{w}/{k}", st.get(k))


def answered(st):
    """a call step with answer: (contract 0139): the run pauses there as at a wait."""
    return "call" in st and "answer" in st


def check_action_flows(rep, allmodels, flows, only):
    """flow actions of models (contract 0139 §5); mirrors validate_ext.go actionFlows."""
    for mn in sorted(allmodels):
        app, p, m = allmodels[mn]
        if only and app not in only:
            continue
        acts = m.get("actions") if isinstance(m, dict) else None
        for i, ac in enumerate(acts if isinstance(acts, list) else []):
            ac = ac if isinstance(ac, dict) else {}
            name = ac.get("flow")
            if not isinstance(name, str):
                continue
            at = f"actions/{i}"
            if name not in flows:
                rep.add("error", p, f"{at}/flow", "action_flow_unknown", f'"{name}" is not a flow{suggest(name, sorted(flows))}')
            else:
                on = flows[name][2].get("on")
                if isinstance(on, str) and on:
                    rep.add("error", p, f"{at}/flow", "action_flow_event", f"flow {name} starts on {on}; a flow action runs only flows without on:, so a press is never taken for an event the kernel or a connector saw (contract 0139 §5)")
            if "queue" in ac:
                rep.add("error", p, f"{at}/queue", "action_flow_queue", "a flow action does not take queue:: the press waits for its flow, whose calls with answer: go on in the background by themselves (contract 0139 §5)")



# ---------- virtual models (contract 0157); mirrors kernel/internal/meta/validate_virtual.go
VIRTUAL_CONFLICTS = ("is_child", "is_submittable", "append_only", "single", "tree", "workflow", "naming", "naming_on",
                     "allow_rename", "valuation", "stock", "approvals", "assign", "actions", "automations", "on_submit", "on_cancel", "rules",
                     "track_changes", "trash", "realtime")
VIRTUAL_REFUSED_TYPES = {"table", "multilink", "dynamic_link", "attach", "image", "signature", "password", "money"}
VIRTUAL_KEY_TYPES = {"data", "int", "barcode", "email", "phone", "select", "link"}
VIRTUAL_QUERY_PARAMS = {"today", "user"}
VIRTUAL_IDENT = re.compile(r"^[a-z_][a-z0-9_]*$")


def is_virtual(allmodels, mn):
    return mn in allmodels and isinstance(allmodels[mn][2], dict) and isinstance(allmodels[mn][2].get("virtual"), dict)


def virtual_write_msg(mn, what):
    return f'"{mn}" is a virtual model: it is read-only and has no table, so {what.strip()} (contract 0157 \u00a75)'


def virtual_input_word(v):
    """(kind, arg) of a connector source's input value: q, name, filter (arg: the field), fixed, or ("", "")."""
    if isinstance(v, bool) or isinstance(v, (int, float)):
        return "fixed", ""
    if isinstance(v, str):
        if v in ("q", "name"):
            return v, ""
        if v.startswith("filter.") and VIRTUAL_IDENT.match(v[len("filter."):]):
            return "filter", v[len("filter."):]
        if len(v) >= 2 and v[0] == "'" and v[-1] == "'" and "'" not in v[1:-1]:
            return "fixed", ""
    return "", ""


def check_virtual_models(rep, allmodels, only, conns):
    """virtual models (contract 0157 §6); mirrors validate_virtual.go virtualModels."""
    for mn in sorted(allmodels):
        app, p, m = allmodels[mn]
        if only and app not in only:
            continue
        if not isinstance(m, dict):
            continue
        flist = m.get("fields") if isinstance(m.get("fields"), list) else []
        fields = {}
        for f in flist:
            if isinstance(f, dict) and isinstance(f.get("name"), str):
                fields[f["name"]] = f
        if isinstance(m.get("virtual"), dict):
            check_virtual_model(rep, p, m, m["virtual"], fields, allmodels, conns)
        for i, f in enumerate(flist):
            if not isinstance(f, dict):
                continue
            at = f"fields/{i}"
            typ = pystr(f.get("type"))
            of = f.get("of")
            if isinstance(of, str) and typ == "table" and is_virtual(allmodels, of):
                rep.add("error", p, f"{at}/of", "virtual_link", f'"{of}" is a virtual model: its rows are not stored, so a table field cannot hold them (contract 0157 \u00a75)')
            to = f.get("to") if isinstance(f.get("to"), str) else ""
            if typ == "multilink" and is_virtual(allmodels, to):
                rep.add("error", p, f"{at}/to", "virtual_link", f'"{to}" is a virtual model: a multilink needs stored records (contract 0157 \u00a75)')
            if "on_delete" in f and typ == "link" and is_virtual(allmodels, to):
                rep.add("error", p, f"{at}/on_delete", "virtual_link", f'"{to}" is a virtual model: its records are never deleted here, so on_delete has nothing to act on (contract 0157 \u00a75)')


def check_virtual_model(rep, p, m, vm, fields, allmodels, conns):
    for k in VIRTUAL_CONFLICTS:
        v = m.get(k)
        if k not in m or v is None or v is False or v == "":
            continue
        rep.add("error", p, k, "virtual_conflict", f"a virtual model has no table and is read-only; drop {k} (contract 0157 \u00a75)")
    for i, f in enumerate(m.get("fields") if isinstance(m.get("fields"), list) else []):
        if not isinstance(f, dict):
            continue
        t = pystr(f.get("type"))
        if t in VIRTUAL_REFUSED_TYPES:
            rep.add("error", p, f"fields/{i}/type", "virtual_field", f"a virtual model's field cannot be {t}: a source gives no plain value for it (contract 0157 \u00a76)")
        if "compute" in f:
            rep.add("error", p, f"fields/{i}/compute", "virtual_field", "a virtual model's fields are read from the source and never computed; drop compute (contract 0157 \u00a71)")
    k = vm.get("key")
    if isinstance(k, str):
        if k not in fields:
            rep.add("error", p, "virtual/key", "virtual_key", f'"{k}" is not a field of this model; key names the field whose value is a record\'s name')
        elif pystr(fields[k].get("type")) not in VIRTUAL_KEY_TYPES:
            rep.add("error", p, "virtual/key", "virtual_key", f'"{k}" is a {pystr(fields[k].get("type"))} field; key must be a data, int, barcode, email, phone, select or link field')
    fm = vm.get("fields") if isinstance(vm.get("fields"), dict) else {}
    for k in sorted(fm):
        if k not in fields:
            rep.add("error", p, f"virtual/fields/{k}", "virtual_fields", f'"{k}" is not a field of this model{suggest(k, list(fields))}')
    source = pystr(vm.get("source"))
    if source == "connector":
        for part in ("list", "get"):
            call = vm.get(part) if isinstance(vm.get(part), dict) else {}
            inp = call.get("input") if isinstance(call.get("input"), dict) else {}
            for k in sorted(inp):
                val = inp[k]
                w = f"virtual/{part}/input/{k}"
                kind, arg = virtual_input_word(val)
                if kind == "":
                    if isinstance(val, str):
                        rep.add("error", p, w, "virtual_input", f"input {k}: \"{pystr(val)}\" is not q, name, filter.<field> or a fixed value (a number, true/false or a quoted 'text')")
                elif kind == "name" and part == "list":
                    rep.add("error", p, w, "virtual_input", f"input {k}: name is the record's name, known only in get")
                elif kind == "filter" and arg not in fields:
                    rep.add("error", p, w, "virtual_input", f'input {k}: "{arg}" is not a field of this model')
        if conns:
            check_virtual_connector(rep, p, vm, conns)
    if source == "query":
        for i, s in enumerate(vm.get("models") if isinstance(vm.get("models"), list) else []):
            if not isinstance(s, str):
                continue
            if s not in allmodels:
                rep.add("error", p, f"virtual/models/{i}", "virtual_query", f'"{s}" is not a model{suggest(s, sorted(allmodels))}')
            elif is_virtual(allmodels, s):
                rep.add("error", p, f"virtual/models/{i}", "virtual_query", f'"{s}" is a virtual model: it has no table to read')
        q = vm.get("query")
        if isinstance(q, str):
            reason, used = check_report_query(q)
            if reason:
                rep.add("error", p, "virtual/query", "virtual_query", f"the statement is not allowed: {reason} (contract 0120 \u00a73)")
            else:
                for n in used:
                    if n not in VIRTUAL_QUERY_PARAMS:
                        rep.add("error", p, "virtual/query", "virtual_query", f":{n} is not bound; a virtual model's statement may use only :today and :user")


def check_virtual_connector(rep, p, vm, conns):
    cn = vm.get("connector")
    if not isinstance(cn, str):
        return
    if cn not in conns:
        rep.add("error", p, "virtual/connector", "virtual_connector", f'"{cn}" is not a connector{suggest(cn, sorted(conns))}')
        return
    c = conns[cn][1] if isinstance(conns[cn][1], dict) else {}
    for part in ("list", "get"):
        call = vm.get(part) if isinstance(vm.get(part), dict) else {}
        act = call.get("action")
        if not isinstance(act, str):
            continue
        a = None
        for x in c.get("actions") if isinstance(c.get("actions"), list) else []:
            if isinstance(x, dict) and pystr(x.get("name")) == act:
                a = x
                break
        w = f"virtual/{part}"
        if a is None:
            rep.add("error", p, f"{w}/action", "virtual_connector", f'connector {cn} has no action "{act}"')
            continue
        rows_key = "row" if part == "get" else "rows"
        rows = call.get(rows_key)
        if isinstance(rows, str) and rows not in (a.get("output") if isinstance(a.get("output"), dict) else {}):
            rep.add("error", p, f"{w}/{rows_key}", "virtual_connector", f'action {cn}.{act} declares no output field "{rows}"')
        inputs = {x["name"] for x in (a.get("input") if isinstance(a.get("input"), list) else []) if isinstance(x, dict) and isinstance(x.get("name"), str)}
        for k in sorted(call.get("input") if isinstance(call.get("input"), dict) else {}):
            if k not in inputs:
                rep.add("error", p, f"{w}/input/{k}", "virtual_connector", f'action {cn}.{act} has no input "{k}"')
        pg = call.get("page") if isinstance(call.get("page"), dict) else {}
        for k in ("input", "size_input"):
            s = pg.get(k)
            if isinstance(s, str) and s not in inputs:
                rep.add("error", p, f"{w}/page/{k}", "virtual_connector", f'action {cn}.{act} has no input "{s}"')


# ---------- notification rules and message files (contract 0116); mirrors kernel/internal/meta/validate_message.go
MESSAGE_IDENT = re.compile(r"[A-Za-z_][A-Za-z0-9_]*")
MESSAGE_FIELD = re.compile(r"\.\s*([A-Za-z_][A-Za-z0-9_]*)")
MESSAGE_LOOP_VAR = re.compile(r"\.(?:all|exists_one|exists|map|filter)\(\s*([A-Za-z_][A-Za-z0-9_]*)\s*,")
MESSAGE_KEYWORDS = {"true", "false", "null", "in"}
MESSAGE_NAMES = {"org", "tax"}


def message_names(expr):
    """The names a placeholder reads, in order: ("field", f) for record.<f>, ("name", n) for any other free name."""
    s = re.sub(r'"[^"]*"', '""', re.sub(r"'[^']*'", "''", expr))
    loop = set(MESSAGE_LOOP_VAR.findall(s))
    out = []
    for m in MESSAGE_IDENT.finditer(s):
        n = m.group(0)
        if m.start() > 0 and s[m.start() - 1] in "0123456789":  # the tail of a number (1e5)
            continue
        before, after = s[:m.start()].rstrip(), s[m.end():].lstrip()
        if before.endswith(".") or after.startswith("(") or n in MESSAGE_KEYWORDS or n in loop or n in MESSAGE_NAMES:
            continue
        if n == "record":
            mf = MESSAGE_FIELD.match(after)
            if mf:
                out.append(("field", mf.group(1)))
            continue
        out.append(("name", n))
    return out


def model_field_names(allmodels, mn):
    if mn not in allmodels:
        return None
    m = allmodels[mn][2]
    return {f["name"] for f in (m.get("fields") or []) if isinstance(f, dict) and isinstance(f.get("name"), str)} if isinstance(m, dict) else set()


def model_no_value_fields(allmodels, mn):
    """The fields of mn a placeholder may not read (a heading, a password, contract 0111 §2), by name: their type."""
    if not isinstance(mn, str) or mn not in allmodels:
        return {}
    m = allmodels[mn][2]
    out = {}
    for f in (m.get("fields") or []) if isinstance(m, dict) else []:
        if isinstance(f, dict) and isinstance(f.get("name"), str):
            if no_value_type(ftype_str(f)):
                out[f["name"]] = ftype_str(f)
            else:
                out.pop(f["name"], None)
    return out


def check_flow_trigger(rep, p, f, allmodels):
    """fields:, field: and offset_days: against the flow's on: (contract 0116 §1, §3)."""
    on = f.get("on") if isinstance(f.get("on"), str) else ""
    head, _, ev = on.partition(".")
    is_model = "." in on and head in allmodels
    changed, date = is_model and ev == "changed", is_model and ev == "date"
    if "fields" in f and not changed:
        rep.add("error", p, "fields", "trigger_key_misplaced", "fields: is for on: <model>.changed")
    for k in ("field", "offset_days"):
        if k in f and not date:
            rep.add("error", p, k, "trigger_key_misplaced", f"{k}: is for on: <model>.date")
    if not is_model:
        return
    m = allmodels[head][2]
    fields = {x["name"]: x for x in (m.get("fields") or []) if isinstance(x, dict) and isinstance(x.get("name"), str)} if isinstance(m, dict) else {}
    if changed:
        for i, n in enumerate(f.get("fields") if isinstance(f.get("fields"), list) else []):
            if not isinstance(n, str):
                continue
            if n not in fields:
                rep.add("error", p, f"fields/{i}", "trigger_field_unknown", f'"{n}" is not a field of {head}{suggest(n, sorted(fields))}')
            elif fields[n].get("type") == "table":
                rep.add("error", p, f"fields/{i}", "trigger_field_kind", f'"{n}" is a table field; its rows change on every save, so it cannot be watched')
    if date:
        if "field" not in f:
            rep.add("error", p, "(root)", "date_field_missing", f"on: {on} needs field: (a date field of {head})")
        elif isinstance(f["field"], str):
            n = f["field"]
            if n not in fields:
                rep.add("error", p, "field", "trigger_field_unknown", f'"{n}" is not a field of {head}{suggest(n, sorted(fields))}')
            elif fields[n].get("type") != "date":
                rep.add("error", p, "field", "trigger_field_kind", f'"{n}" is a {pystr(fields[n].get("type"))} field; on: {on} needs a date field')


def load_messages(rep, messages, app, root):
    """Message files (contract 0116 §5) in <root>/messages of a unit (app set) or of the site (app "")."""
    for st, p in rkfile.listdir(os.path.join(root, "messages")):
        d = rep.load(p)
        if d is not None:
            messages.append((app, st, p, d))


def load_translations(rep, translations, app, root):
    """Translation files (contract 0125 §4) in <root>/translations of a unit (app set) or of the site (app "")."""
    for st, p in rkfile.listdir(os.path.join(root, "translations")):
        d = rep.load(p)
        if d is not None:
            translations.append((app, st, p, d))


TEXT_PLACEHOLDER = re.compile(r"\{[^{}]*\}")


def text_placeholders(s):
    """The {expr} placeholders of a text, spaces inside the braces removed, sorted, without repeats (meta.Placeholders)."""
    return sorted({"".join(m.split()) for m in TEXT_PLACEHOLDER.findall(s)})


def check_translations(rep, V, only, translations):
    """Translation files (contract 0125 §4): schema, language against the file name, placeholders kept."""
    for app, stem, p, d in translations:
        if only and app not in only:
            continue
        schema_errors(rep, V, "translation", p, d)
        if not isinstance(d, dict):
            continue
        lang = d.get("language")
        if not isinstance(lang, str) or lang != stem:
            rep.add("error", p, "language", "name_mismatch", f'translation language "{pystr(lang)}" must match the file name "{stem}"')
        texts = d.get("texts")
        if not isinstance(texts, dict):
            continue
        for k in sorted(k for k in texts if isinstance(k, str)):
            v = texts[k]
            if not isinstance(v, str):
                continue
            want, got = text_placeholders(k), text_placeholders(v)
            if want != got:
                rep.add("error", p, "texts", "translation_placeholders",
                        f'the translation of "{k}" must keep its placeholders ({" ".join(want) or "none"}), not ({" ".join(got) or "none"})')


PATCH_REFUSED_STEPS = ("notify", "call", "emit", "wait", "approve", "run_flow", "transition", "fx_rate")


def load_patches(rep, patches, app, root):
    """Data patches (contract 0134 §1) in <root>/patches of a module or an app."""
    for st, p in rkfile.listdir(os.path.join(root, "patches")):
        d = rep.load(p)
        if d is not None:
            patches.append((app, st, p, d))


EXTEND_FLOW_EVENTS = ["created", "updated", "submitted", "cancelled", "deleted", "transitioned"]  # contract 0156
EXTEND_SCRIPT_EVENTS = ["before_save", "validate", "after_save", "after_submit", "after_cancel"]


def split_extends(s):
    """extends: <model>.<event> as (model, event), or None (meta SplitExtends)."""
    model, dot, event = s.partition(".")
    return (model, event) if dot and model and event and "." not in event else None


def extends_of(d, events, keys):
    """The (model, event) of a valid extends: when d names none of keys, else None (meta extendsOf)."""
    s = d.get("extends")
    if not isinstance(s, str) or any(d.get(k) is not None for k in keys):
        return None
    me = split_extends(s)
    return me if me and me[1] in events else None


def flow_extends_on(f):
    """The <model>.<event> a flow extends, as the on: its steps read, or "" (contract 0156)."""
    me = extends_of(f, EXTEND_FLOW_EVENTS, ("on", "schedule"))
    return me[0] + "." + me[1] if me else ""


def script_extends_view(d):
    """A script manifest with model: and on: taken from a valid extends: (contract 0156), else the manifest."""
    me = extends_of(d, EXTEND_SCRIPT_EVENTS, ("model", "on"))
    return dict(d, model=me[0], on=me[1]) if me else d


def order_extensions(items):
    """Run order of one event's extensions (meta OrderExtensions): items are dicts with unit, name, after, before.
    Returns (ordered, cyclic)."""
    items = sorted(items, key=lambda x: (x["unit"], x["name"]))
    by_unit = {}
    for i, x in enumerate(items):
        by_unit.setdefault(x["unit"], []).append(i)
    succ, indeg = [set() for _ in items], [0] * len(items)

    def link(a, b):
        if b not in succ[a]:
            succ[a].add(b)
            indeg[b] += 1
    for i, x in enumerate(items):
        for u in x["after"]:
            if u != x["unit"]:
                for j in by_unit.get(u, []):
                    link(j, i)
        for u in x["before"]:
            if u != x["unit"]:
                for j in by_unit.get(u, []):
                    link(i, j)
    done, ordered = [False] * len(items), []
    while True:
        nxt = next((i for i in range(len(items)) if not done[i] and indeg[i] == 0), None)
        if nxt is None:
            break
        done[nxt] = True
        ordered.append(items[nxt])
        for j in succ[nxt]:
            indeg[j] -= 1
    return ordered, [x for i, x in enumerate(items) if not done[i]]


def unit_requires(a):
    """What a unit's manifest lets it extend: requires: and optional: (modules: and optional: for an app)."""
    if a is None:
        return set()
    man = a["manifest"] if isinstance(a.get("manifest"), dict) else {}
    deps = man.get("modules") if a["kind"] == "app" else man.get("requires")
    out = set(deps) if isinstance(deps, dict) else set()
    return out | (set(man["optional"]) if isinstance(man.get("optional"), dict) else set())


def check_extends(rep, apps, allmodels, only, flows, scripts):
    """Extension points between units (contract 0156): extends:, after: and before: of flows and scripts (meta
    validateExtends)."""
    files = [("flow", flows[fn][0], fn, flows[fn][1], flows[fn][2]) for fn in sorted(flows) if isinstance(flows[fn][2], dict)]
    files += [("script", unit, stem, p, d) for unit, stem, p, d, _, _ in scripts if isinstance(d, dict)]
    called = called_flows(flows)
    for mn in sorted(allmodels):
        m = allmodels[mn][2]
        for ac in m.get("actions") if isinstance(m, dict) and isinstance(m.get("actions"), list) else []:
            if isinstance(ac, dict) and isinstance(ac.get("flow"), str):
                called.add(ac["flow"])
    by_target = {}
    for kind, unit, name, p, raw in files:
        x = check_extends_file(rep, apps, allmodels, only, called, kind, unit, name, p, raw)
        if x is not None:
            by_target.setdefault(x["model"] + "." + x["event"], []).append(x)
    for t in sorted(by_target):
        _, cyclic = order_extensions(by_target[t])
        if not cyclic:
            continue
        names = ", ".join(sorted({x["unit"] for x in cyclic}))
        for x in cyclic:
            if only and x["unit"] not in only:
                continue
            at = "after" if x["raw"].get("after") is not None else "before"
            rep.add("error", x["path"], at, "extends_cycle", f"the after: and before: of the extensions of {t} form a cycle between {names}; drop one of them (contract 0156)")


def check_extends_file(rep, apps, allmodels, only, called, kind, unit, name, p, raw):
    skip = bool(only) and unit not in only

    def add(where, code, msg):
        if not skip:
            rep.add("error", p, where, code, msg)
    ext = raw.get("extends")
    if ext is None:
        for k in ("after", "before"):
            if raw.get(k) is not None:
                add(k, "extends_order", k + ": orders an extension: it needs extends: <model>.<event> (contract 0156)")
        return None
    if not isinstance(ext, str):
        return None  # the schema reports it
    if kind == "flow" and (raw.get("on") is not None or raw.get("schedule") is not None):
        add("extends", "extends_on", "extends: replaces on: and schedule:; a flow either extends another unit's event or has a trigger of its own (contract 0156)")
        return None
    if kind == "script" and (raw.get("on") is not None or raw.get("model") is not None):
        add("extends", "extends_on", "extends: replaces model: and on: (contract 0156)")
        return None
    me = split_extends(ext)
    if me is None:
        add("extends", "extends_target", f'"{ext}" is not <model>.<event>')
        return None
    model, event = me
    if model not in allmodels:
        add("extends", "extends_target", f'"{model}" is not a model{suggest(model, allmodels)}')
        return None
    owner, _, m = allmodels[model]
    m = m if isinstance(m, dict) else {}
    if m.get("is_child") is True:
        add("extends", "extends_target", f'"{model}" is a child table: extend its parent document\'s events')
        return None
    events = EXTEND_FLOW_EVENTS if kind == "flow" else EXTEND_SCRIPT_EVENTS
    if event not in events:
        add("extends", "extends_event", f'"{event}" is not an event a {kind} can extend ({", ".join(events)})')
        return None
    if kind == "flow" and event in ("submitted", "cancelled") and m.get("is_submittable") is not True:
        add("extends", "extends_event", f"model {model} is not submittable, so it is never {event}")
    if owner == unit:
        add("extends", "extends_own", f"{model} is a model of {unit} itself: use on: for its own events; extends: is for another unit's models (contract 0156)")
    elif unit != "site" and owner not in unit_requires(apps.get(unit)):
        add("extends", "extends_requires", f"{model} is a model of {owner}, which {unit} does not require: add {owner} to its manifest's requires:, modules: or optional: (contract 0156)")
    order = {"after": [], "before": []}
    for k in ("after", "before"):
        for i, n in enumerate(raw.get(k) if isinstance(raw.get(k), list) else []):
            if not isinstance(n, str):
                continue
            w = f"{k}/{i}"
            if n == unit:
                add(w, "extends_order", f"{n} is this file's own unit: extensions of one unit run by file name")
            elif n not in apps:
                add(w, "extends_order", f'"{n}" is not a module or app{suggest(n, apps)}')
            elif k == "before" and n in order["after"]:
                add(w, "extends_order", f"{n} is in after: and before: alike")
            order[k].append(n)
    if kind == "flow" and name in called:
        add("extends", "extends_called", f"flow {name} extends {ext}, so run_flow and flow actions cannot run it: an extension runs on its event only (contract 0156)")
    return {"unit": unit, "name": name, "model": model, "event": event, "after": order["after"], "before": order["before"], "path": p, "raw": raw}


def load_scripts(rep, scripts, stray, unit, root):
    """Sandboxed scripts (contract 0108 §2) in <root>/scripts: each manifest with its code, and the .js files that
    have no manifest beside them."""
    sdir = os.path.join(root, "scripts")
    entries = rkfile.listdir(sdir)
    stems = {st for st, _ in entries}
    for st, p in entries:
        d = rep.load(p)
        if d is not None:
            js = os.path.splitext(p)[0] + ".js"
            src = None
            if os.path.isfile(js):
                with open(js, "rb") as fh:
                    src = fh.read()
            scripts.append((unit, st, p, d, js, src))
    for fn in sorted(os.listdir(sdir)) if os.path.isdir(sdir) else []:
        if fn.endswith(".js") and fn[:-3] not in stems and not os.path.isdir(os.path.join(sdir, fn)):
            stray.append(os.path.join(sdir, fn))


SCRIPT_FORM_EVENTS = ["form_load", "form_change", "form_button"]  # contract 0108, as built for #365: the form only
SCRIPT_EVENTS = ["before_save", "validate", "after_save", "after_submit", "after_cancel", "api", "schedule"] + SCRIPT_FORM_EVENTS
SCRIPT_LIMITS = {"before_save": (200, 16), "validate": (200, 16), "after_save": (1000, 32), "after_submit": (1000, 32),
                 "after_cancel": (1000, 32), "api": (2000, 32), "schedule": (10000, 64),
                 "form_load": (100, 16), "form_change": (100, 16), "form_button": (100, 16)}  # contract 0108 §5: cpu_ms, memory_mb
SCRIPT_MAX_SOURCE = 256 << 10
SCRIPT_CALLS = ["get", "find", "create", "update", "transition", "notify", "connector", "now", "user", "org", "tz", "log"]
SCRIPT_SHARED_CALLS = ["get", "find", "now", "user", "org", "tz", "log"]
SCRIPT_FORM_CALLS = ["set", "hide", "require", "readonly", "options", "message"]
SCRIPT_ROLE_REFUSED = ["owner", "head_office"]
JS_SPACE = " \t\n\r\v\f ﻿  "
JS_REGEX_AFTER = {"return", "typeof", "instanceof", "in", "of", "new", "delete", "void", "throw", "case", "do", "else", "yield", "await"}
JS_CLOSE = {")": "(", "]": "[", "}": "{"}


def js_ident(c):
    return c in "_$" or "a" <= c <= "z" or "A" <= c <= "Z" or "0" <= c <= "9" or (ord(c) >= 0x80 and c not in JS_SPACE)


def js_lex(src):
    """The validators' lexical check of a script (mirrors meta/script_lex.go jsLex): (tokens, error). A token is
    (kind, value, line, col, depth); an error is (line, col, message)."""
    s, n = src, len(src)
    toks, stack = [], []
    st = {"i": 0, "line": 1, "col": 1}

    def adv():
        if s[st["i"]] == "\n":
            st["line"] += 1
            st["col"] = 1
        else:
            st["col"] += 1
        st["i"] += 1

    def regex_ok():
        if not toks:
            return True
        k, v = toks[-1][0], toks[-1][1]
        if k in ("num", "str", "tpl", "re"):
            return False
        if k == "name":
            return v in JS_REGEX_AFTER
        return v not in (")", "]", "}")

    def template(l0, c0):
        while st["i"] < n:
            c = s[st["i"]]
            if c == "\\":
                adv()
                if st["i"] < n:
                    adv()
                continue
            if c == "`":
                adv()
                return None
            if c == "$" and st["i"] + 1 < n and s[st["i"] + 1] == "{":
                stack.append(("T", st["line"], st["col"]))
                adv()
                adv()
                return None
            adv()
        return (l0, c0, "unterminated template literal")

    while st["i"] < n:
        i = st["i"]
        c = s[i]
        if c in JS_SPACE:
            adv()
            continue
        l0, c0, depth = st["line"], st["col"], len(stack)
        if c == "/" and i + 1 < n and s[i + 1] == "/":
            while st["i"] < n and s[st["i"]] != "\n":
                adv()
        elif c == "/" and i + 1 < n and s[i + 1] == "*":
            adv()
            adv()
            closed = False
            while st["i"] < n:
                if s[st["i"]] == "*" and st["i"] + 1 < n and s[st["i"] + 1] == "/":
                    adv()
                    adv()
                    closed = True
                    break
                adv()
            if not closed:
                return toks, (l0, c0, "unterminated comment")
        elif c in "\"'":
            adv()
            closed = False
            while st["i"] < n:
                d = s[st["i"]]
                if d == "\\":
                    adv()
                    if st["i"] < n:
                        adv()
                    continue
                if d == "\n":
                    break
                adv()
                if d == c:
                    closed = True
                    break
            if not closed:
                return toks, (l0, c0, "unterminated string")
            toks.append(("str", "", l0, c0, depth))
        elif c == "`":
            adv()
            err = template(l0, c0)
            if err:
                return toks, err
            toks.append(("tpl", "", l0, c0, depth))
        elif c == "/" and regex_ok():
            adv()
            klass, closed = False, False
            while st["i"] < n:
                d = s[st["i"]]
                if d == "\n":
                    break
                if d == "\\":
                    adv()
                    if st["i"] < n and s[st["i"]] != "\n":
                        adv()
                    continue
                adv()
                if d == "[":
                    klass = True
                elif d == "]":
                    klass = False
                elif d == "/" and not klass:
                    closed = True
                    break
            if not closed:
                return toks, (l0, c0, "unterminated regular expression")
            while st["i"] < n and js_ident(s[st["i"]]):
                adv()
            toks.append(("re", "", l0, c0, depth))
        elif "0" <= c <= "9" or (c == "." and i + 1 < n and "0" <= s[i + 1] <= "9"):
            while st["i"] < n and (js_ident(s[st["i"]]) or s[st["i"]] == "."):
                adv()
            toks.append(("num", s[i:st["i"]], l0, c0, depth))
        elif js_ident(c) or c == "\\":
            while st["i"] < n and (js_ident(s[st["i"]]) or s[st["i"]] == "\\"):
                adv()
            toks.append(("name", s[i:st["i"]], l0, c0, depth))
        elif c in "([{":
            stack.append((c, l0, c0))
            adv()
            toks.append(("punct", c, l0, c0, depth))
        elif c in ")]}":
            if not stack:
                return toks, (l0, c0, f'unexpected "{c}"')
            top = stack[-1]
            if c == "}" and top[0] == "T":
                stack.pop()
                adv()
                err = template(top[1], top[2])
                if err:
                    return toks, err
                continue
            if top[0] != JS_CLOSE[c]:
                want = "{" if top[0] == "T" else top[0]
                return toks, (l0, c0, f'"{c}" does not close "{want}" opened at line {top[1]}')
            stack.pop()
            adv()
            toks.append(("punct", c, l0, c0, depth - 1))
        else:
            adv()
            toks.append(("punct", c, l0, c0, depth))
    if stack:
        top = stack[-1]
        if top[0] == "T":
            return toks, (top[1], top[2], "unterminated template literal")
        return toks, (top[1], top[2], f'"{top[0]}" is never closed')
    return toks, None


def js_static(toks):
    """A static import or export (meta jsStatic): (line, col, message) or None."""
    for i, t in enumerate(toks):
        if t[0] != "name" or t[1] not in ("import", "export"):
            continue
        if i > 0 and toks[i - 1][0] == "punct" and toks[i - 1][1] == ".":
            continue
        if t[1] == "import" and i + 1 < len(toks) and toks[i + 1][0] == "punct" and toks[i + 1][1] in ("(", "."):
            continue
        if i + 1 < len(toks) and toks[i + 1][0] == "punct" and toks[i + 1][1] == ":":
            continue
        return (t[2], t[3], f"a script cannot {t[1]}: it is one plain script without modules (contract 0108 §1)")
    return None


def js_handler(toks, name):
    for i in range(len(toks) - 2):
        t = toks[i]
        if t[4] != 0 or t[0] != "name" or t[1] != "function":
            continue
        if i > 0 and toks[i - 1][0] == "name" and toks[i - 1][1] == "async":
            continue
        if toks[i + 1][0] == "name" and toks[i + 1][1] == name and toks[i + 2][0] == "punct" and toks[i + 2][1] == "(":
            return True
    return False


def js_calls(toks):
    """The distinct rk.<name> and form.<name> (obj, name, line, col), in order of first use (meta jsCalls)."""
    out, seen = [], set()
    for i in range(len(toks) - 2):
        t = toks[i]
        if t[0] != "name" or t[1] not in ("rk", "form"):
            continue
        if i > 0 and toks[i - 1][0] == "punct" and toks[i - 1][1] == ".":
            continue
        if toks[i + 1][0] != "punct" or toks[i + 1][1] != "." or toks[i + 2][0] != "name":
            continue
        k = t[1] + "." + toks[i + 2][1]
        if k in seen:
            continue
        seen.add(k)
        out.append((t[1], toks[i + 2][1], t[2], t[3]))
    return out


CRON_MACROS = {"@hourly", "@daily", "@weekly", "@monthly", "@yearly"}


def cron_ok(spec):
    """A 5-field cron or a macro (meta CronOK)."""
    s = spec.strip(" \t\n\r\v\f")
    if s in CRON_MACROS:
        return True
    f = s.split()
    if len(f) != 5:
        return False
    digits = re.compile(r"^[0-9]+$")
    for (lo, hi), field in zip([(0, 59), (0, 23), (1, 31), (1, 12), (0, 7)], f):
        for part in field.split(","):
            base = part
            if "/" in part:
                base, step = part.split("/", 1)
                if not digits.match(step) or int(step) <= 0:
                    return False
            a, b = lo, hi
            if base == "*":
                pass
            elif "-" in base:
                x, y = base.split("-", 1)
                if not digits.match(x) or not digits.match(y):
                    return False
                a, b = int(x), int(y)
            else:
                if not digits.match(base):
                    return False
                a = b = int(base)
            if a < lo or b > hi or a > b:
                return False
    return True


def role_inherits(role_docs, role, target):
    seen = set()

    def walk(n):
        if n == target:
            return True
        if n in seen:
            return False
        seen.add(n)
        d = role_docs.get(n)
        if not isinstance(d, dict):
            return False
        return any(isinstance(x, str) and walk(x) for x in (d.get("inherits") if isinstance(d.get("inherits"), list) else []))
    return walk(role)


def check_script_form(rep, p, d, on, model, model_ok, allmodels, scripts):
    """The keys of form events (meta scriptForm): fields: on form_change only, naming fields of the model; button:
    required on form_button and only there, calling an api script or running one of the model's actions, not both."""
    if d.get("fields") is not None and on != "form_change":
        rep.add("error", p, "fields", "script_on", "fields: is for form_change scripts (contract 0108, form events)")
    elif d.get("fields") is not None and model_ok:
        names = model_field_names(allmodels, model)
        if names is not None:
            for i, f in enumerate(d.get("fields") if isinstance(d.get("fields"), list) else []):
                if isinstance(f, str) and f not in names:
                    rep.add("error", p, f"fields/{i}", "script_field", f'"{f}" is not a field of {model}')
    if on == "form_button" and d.get("button") is None:
        rep.add("error", p, "on", "script_on", "a form_button script needs button: {label, and call: an api script or action: an action} (contract 0108, form events)")
    elif on != "form_button" and d.get("button") is not None:
        rep.add("error", p, "button", "script_on", "button: is for form_button scripts (contract 0108, form events)")
    bm = d.get("button")
    if on != "form_button" or not isinstance(bm, dict):
        return
    call, action = bm.get("call"), bm.get("action")
    if isinstance(call, str) and isinstance(action, str):
        rep.add("error", p, "button", "script_button", "a button calls an api script or runs an action, not both (contract 0108, form events)")
    if isinstance(call, str):
        if not any(st == call and isinstance(sd, dict) and sd.get("on") == "api" for _, st, _, sd, _, _ in scripts):
            rep.add("error", p, "button/call", "script_button", f'"{call}" is not an api script; a button calls an api script (contract 0108, form events)')
    if isinstance(action, str) and model_ok and model in allmodels:
        mm = allmodels[model][2]
        acts = mm.get("actions") if isinstance(mm, dict) and isinstance(mm.get("actions"), list) else []
        if not any(isinstance(a, dict) and a.get("name") == action for a in acts):
            rep.add("error", p, "button/action", "script_button", f'"{action}" is not an action of {model}')


def check_scripts(rep, V, apps, allmodels, only, scripts, stray, roles, system):
    """Sandboxed scripts (contract 0108): manifest, code and the call grants of system.rk (meta validateScripts)."""
    all_roles = all_role_names(apps)
    role_docs = {st: r for _, st, _, r in roles}
    seen = {}
    for unit, stem, p, d, js, src in scripts:
        if only and unit not in only:
            continue
        schema_errors(rep, V, "script", p, d)
        if not isinstance(d, dict):
            continue
        if "on" not in d and d.get("extends") is None:  # on: is required unless extends: names the event (contract 0156)
            rep.add("error", p, "(root)", "schema", "'on' is a required property")
        if not isinstance(d.get("script"), str) or d.get("script") != stem:
            rep.add("error", p, "script", "name_mismatch", f'script name "{pystr(d.get("script"))}" must match the file name "{stem}"')
        if stem in seen:
            rep.add("error", p, "script", "script_name", f'script "{stem}" is already a script of {seen[stem]}; script names are unique in the site (contract 0108 §2)')
        else:
            seen[stem] = unit
        d = script_extends_view(d)  # contract 0156: model: and on: of a valid extends:
        on = d.get("on")
        if not isinstance(on, str) or on not in SCRIPT_EVENTS:
            continue
        event = on not in ("api", "schedule")
        after = on.startswith("after_")
        # shape
        model = d.get("model")
        if event and not isinstance(model, str):
            rep.add("error", p, "on", "script_on", f"{on} scripts run on a model's records: add model: (contract 0108 §2)")
        elif not event and model is not None:
            rep.add("error", p, "model", "script_on", f"{on} scripts have no model: remove model: (contract 0108 §2)")
        if isinstance(model, str) and event:
            mm = allmodels[model][2] if model in allmodels else None
            if mm is None:
                rep.add("error", p, "model", "script_model", f'"{model}" is not a model')
            elif isinstance(mm, dict) and mm.get("is_child") is True:
                rep.add("error", p, "model", "script_model", f'"{model}" is a child table: a script runs on its parent document\'s events')
            elif on in ("after_submit", "after_cancel") and not (isinstance(mm, dict) and mm.get("is_submittable") is True):
                rep.add("error", p, "on", "script_on", f"model {model} is not submittable, so it has no {on} (contract 0108 §2)")
        form = on in SCRIPT_FORM_EVENTS
        if d.get("runs") is not None:
            if form:
                if d.get("runs") != ["form"]:
                    rep.add("error", p, "runs", "script_on", f"{on} scripts run in the form only: leave runs: out or write runs: [form] (contract 0108, form events)")
            elif on not in ("validate", "before_save"):
                rep.add("error", p, "runs", "script_on", "runs: is for validate and before_save scripts; the others run on the server only (contract 0108 §2)")
        check_script_form(rep, p, d, on, model, isinstance(model, str) and event, allmodels, scripts)
        if d.get("async") is True and not after:
            rep.add("error", p, "async", "script_on", "async: is for after_save, after_submit and after_cancel scripts (contract 0108 §6)")
        sched = d.get("schedule")
        if on == "schedule" and sched is None:
            rep.add("error", p, "on", "script_on", 'a schedule script needs schedule: (a cron like "0 2 * * *", contract 0108 §2)')
        elif on != "schedule" and sched is not None:
            rep.add("error", p, "schedule", "script_on", "schedule: is for schedule scripts (contract 0108 §2)")
        elif isinstance(sched, str) and not cron_ok(sched):
            rep.add("error", p, "schedule", "script_schedule", f'"{sched}" is not a cron: five fields (minute hour day month weekday) or @hourly, @daily, @weekly, @monthly, @yearly')
        # run_as
        role = d.get("run_as")
        if event:
            if role is not None:
                rep.add("error", p, "run_as", "script_run_as", "run_as: is for api and schedule scripts; an event script runs as the person whose action triggered it (contract 0108 §4)")
        elif role is None:
            rep.add("error", p, "on", "script_run_as", f"{on} scripts run as a role: add run_as: (contract 0108 §4)")
        elif isinstance(role, str):
            if role not in all_roles:
                rep.add("error", p, "run_as", "script_run_as", f'role "{role}" is not a role of any module or app')
            else:
                for bad in SCRIPT_ROLE_REFUSED:
                    if role_inherits(role_docs, role, bad):
                        rep.add("error", p, "run_as", "script_run_as", f"role {role} has {bad} standing; a script runs as a role without owner or head-office standing, members or secrets rights (contract 0108 §2)")
                        break
        # limits
        lm = d.get("limits") if isinstance(d.get("limits"), dict) else {}
        kcpu, kmem = SCRIPT_LIMITS[on]
        for key, k in (("cpu_ms", kcpu), ("memory_mb", kmem)):
            n = lm.get(key)
            n = int(n) if isinstance(n, int) and not isinstance(n, bool) else int(n) if isinstance(n, float) and n == int(n) else 0
            if n > k:
                rep.add("error", p, f"limits/{key}", "script_limits", f"{key} {n} is above the kernel limit of {k} for {on}; a manifest may only lower it (contract 0108 §5)")
        # code
        if src is None:
            rep.add("error", p, "(root)", "script_source", f"script {stem} has no code: add scripts/{stem}.js beside its manifest (contract 0108 §2)")
            continue
        rel = os.path.relpath(js, rep.root)
        if len(src) > SCRIPT_MAX_SOURCE:
            rep.add("error", js, "(root)", "script_source", f"the code is {len(src)} bytes; a script is at most {SCRIPT_MAX_SOURCE} bytes (contract 0108 §5)")
            continue
        if b"\x00" in src:
            rep.add("error", js, "(root)", "script_source", "the code holds a NUL byte")
            continue
        toks, err = js_lex(src.decode("utf-8", "replace"))
        if err is None:
            err = js_static(toks)
        if err is not None:
            rep.items.append(("error", f"{rel}:{err[0]}:{err[1]}", "(syntax)", "script_source", err[2]))
            continue
        if not js_handler(toks, on):
            rep.add("error", js, "(root)", "script_handler", f"the code defines no top-level function {on}(...): the handler is named after on: (contract 0108 §2)")
        runs = d.get("runs") if isinstance(d.get("runs"), list) else ((["form"] if form else ["server"]) if d.get("runs") is None else [])
        shared = "form" in runs and not form
        for obj, name, line, col in js_calls(toks):
            msg = ""
            if obj == "form" and name not in SCRIPT_FORM_CALLS:
                msg = f"form.{name} is not a form call (contract 0108 §3)"
            elif obj == "form" and form:
                pass
            elif obj == "form":
                msg = f"form.{name} runs in the form, not on the server: the server runs this script too (contract 0108 §3)"
            elif name not in SCRIPT_CALLS:
                msg = f"rk.{name} is not a script call (contract 0108 §3)"
            elif form and name not in SCRIPT_SHARED_CALLS:
                msg = f"rk.{name} runs on the server only; a form script calls only rk.get, rk.find, rk.now, rk.user, rk.org, rk.tz, rk.log and form.* (contract 0108 §3)"
            elif shared and name not in SCRIPT_SHARED_CALLS:
                msg = f"rk.{name} runs on the server only; a runs: [form, server] script calls only rk.get, rk.find, rk.now, rk.user, rk.org, rk.tz and rk.log (contract 0108 §2)"
            elif name == "connector" and on in ("before_save", "validate"):
                msg = f"rk.connector is for after_*, api and schedule scripts; {on} scripts run inside the save (contract 0108 §3)"
            if msg:
                rep.items.append(("error", f"{rel}:{line}:{col}", "(code)", "script_call", msg))
    for f in stray:
        rep.add("error", f, "(root)", "script_source", "a script's code needs its manifest beside it: scripts/<name>.rk with the same name (contract 0108 §2)")
    # call grants (system.rk scripts.grants)
    if not system:
        return
    sp, sd = system
    apis = {stem for _, stem, _, d, _, _ in scripts if isinstance(d, dict) and d.get("on") == "api"}
    sc = sd.get("scripts") if isinstance(sd, dict) and isinstance(sd.get("scripts"), dict) else {}
    for i, g in enumerate(sc.get("grants") if isinstance(sc.get("grants"), list) else []):
        g = g if isinstance(g, dict) else {}
        at = f"scripts/grants/{i}"
        if isinstance(g.get("role"), str) and g["role"] not in all_roles:
            rep.add("error", sp, f"{at}/role", "script_grant", f'role "{g["role"]}" is not a role of any module or app')
        for j, c in enumerate(g.get("call") if isinstance(g.get("call"), list) else []):
            if isinstance(c, str) and c not in apis:
                rep.add("error", sp, f"{at}/call/{j}", "script_grant", f'"{c}" is not an api script; call grants name api scripts (contract 0108 §3)')


def patch_owns(apps, unit, owner):
    """A patch of unit may write the models of owner: its own, or for an app its modules' (contract 0134 §3)."""
    if owner == unit:
        return True
    man = apps.get(unit, {}).get("manifest")
    mods = man.get("modules") if isinstance(man, dict) else None
    return isinstance(mods, dict) and owner in mods


def check_patch_steps(rep, p, apps, unit, at, steps, allmodels):
    """The steps a patch may not use (patch_step) and a create of a model the unit does not own (patch_model)."""
    if not isinstance(steps, list):
        return
    for i, st in enumerate(steps):
        if not isinstance(st, dict):
            continue
        w = f"{at}/{i}"
        for k in PATCH_REFUSED_STEPS:
            if k in st:
                rep.add("error", p, f"{w}/{k}", "patch_step", f"a patch cannot use {k}: it runs inside the migration, once per organisation, and writes only records (contract 0134 §3)")
        mn = st.get("create")
        if isinstance(mn, str) and mn in allmodels and not patch_owns(apps, unit, allmodels[mn][0]):
            rep.add("error", p, f"{w}/create", "patch_model", f'"{mn}" is a model of {allmodels[mn][0]}; a patch of {unit} writes only its own unit\'s models (contract 0134 §3)')
        for k in ("then", "else", "do", "on_fail"):
            check_patch_steps(rep, p, apps, unit, f"{w}/{k}", st.get(k), allmodels)


def check_patches(rep, V, apps, allmodels, only, patches, conns, mapping_by, flows):
    """Data patches (contract 0134): schema, name against the file name, since against the unit's version, the steps a
    patch may not use and the models it may create, then the flow step checks."""
    for app, stem, p, d in patches:
        if only and app not in only:
            continue
        schema_errors(rep, V, "patch", p, d)
        if not isinstance(d, dict):
            continue
        if not isinstance(d.get("name"), str) or d.get("name") != stem:
            rep.add("error", p, "name", "name_mismatch", f'patch name "{pystr(d.get("name"))}" must match the file name "{stem}"')
        man = apps.get(app, {}).get("manifest")
        ver = man.get("version") if isinstance(man, dict) else None
        since, v = parse_version(d.get("since")), parse_version(ver)
        if since is not None and v is not None and v < since:
            rep.add("error", p, "since", "patch_since", f"since {pystr(d.get('since'))} is above {app}'s version {pystr(ver)}; a patch names the version that ships it (contract 0134 §1)")
        check_patch_steps(rep, p, apps, app, "steps", d.get("steps"), allmodels)
        conditional_as(rep, p, d.get("steps"))
        check_steps(rep, p, "steps", d.get("steps"), allmodels, conns, mapping_by, "", flows)


def message_bases(messages):
    """By name, as the kernel resolves them: the first unit keeps a name, then a site name no unit uses."""
    out = {}
    for app, st, p, d in messages:
        if app != "" and st not in out:
            out[st] = d
    for app, st, p, d in messages:
        if app == "" and st not in out:
            out[st] = d
    return out


def check_message_text(rep, p, where, x, fields, mn, allmodels):
    novalue = model_no_value_fields(allmodels, mn)
    seen = set()
    for t in notice_texts(x):
        for part in NOTICE_EXPR_PART.findall(t):
            inner = part[1:-1]
            parens(rep, p, where, inner)
            for ref in message_names(inner):
                if ref in seen:
                    continue
                seen.add(ref)
                kind, n = ref
                if kind == "field":
                    if fields is not None and n not in fields and n not in SYSTEM_FIELDS:
                        rep.add("error", p, where, "message_unknown_field", f'record.{n}: "{n}" is not a field of {mn}{suggest(n, sorted(fields))}')
                    elif fields is not None and novalue.get(n):  # contract 0111 §2: a password never reaches a message
                        rep.add("error", p, where, "no_value_field", no_value_msg("record." + n, novalue[n]))
                    continue
                rep.add("error", p, where, "message_unknown_name", f'"{n}" is not known in a message; read the record as record.<field> (org and tax are the other names)')


def check_message_length(rep, p, ch, subject, body):
    if ch not in ("push", "in_app"):
        return
    n = notice_literal(subject)
    if n > NOTICE_TITLE_MAX:
        rep.add("error", p, "subject", "message_too_long", f"the subject is {n} characters; {ch} messages take a subject of at most {NOTICE_TITLE_MAX}")
    n = notice_literal(body)
    if n > NOTICE_TEXT_MAX:
        rep.add("error", p, "body", "message_too_long", f"the body is {n} characters; {ch} messages take a body of at most {NOTICE_TEXT_MAX}")


def check_messages(rep, V, allmodels, only, messages, prints, msg_overlays, site):
    """Message files and the site's message overlays (contract 0116 §5, §7)."""
    seen, units = {}, {st for app, st, p, d in messages if app != ""}
    for app, stem, p, d in messages:
        first, dup = None, False
        if app != "":
            dup = stem in seen
            first = seen.get(stem)
            if not dup:
                seen[stem] = app
        if only and app not in only:
            continue
        if dup:
            rep.add("error", p, "(root)", "duplicate_message", f'message "{stem}" is already shipped by {first}; the company changes its text in custom/message.{stem}.rk, a second unit may not ship it')
            continue
        if app == "" and stem in units:
            rep.add("error", p, "(root)", "message_shadowed", f'a unit ships message "{stem}"; change its text in custom/message.{stem}.rk instead')
            continue
        check_message(rep, V, allmodels, prints, stem, p, d)
    if site:
        check_message_overlays(rep, V, allmodels, messages, msg_overlays)


def check_message(rep, V, allmodels, prints, stem, p, d):
    schema_errors(rep, V, "message", p, d)
    if not isinstance(d, dict):
        return
    if d.get("name") != stem:
        rep.add("error", p, "name", "name_mismatch", f'message name "{pystr(d.get("name"))}" must match the file name "{stem}"')
    mn, fields = d.get("model"), None
    if isinstance(mn, str):
        fields = model_field_names(allmodels, mn)
        if fields is None:
            rep.add("error", p, "model", "unknown_model", f'"{mn}" is not a model{suggest(mn, sorted(allmodels))}')
    for k in ("subject", "body"):
        check_message_text(rep, p, k, d.get(k), fields, mn if isinstance(mn, str) else "", allmodels)
    check_message_length(rep, p, d.get("channel"), d.get("subject"), d.get("body"))
    a = d.get("attach")
    if not (isinstance(a, dict) and isinstance(a.get("print"), str)):
        return
    pn = a["print"]
    if d.get("channel") != "email":
        rep.add("error", p, "attach", "message_attach_channel", f'only an email message can attach a print format; this one is {pystr(d.get("channel"))}')
    found = [x for x in prints if x[2] == pn]
    if not found:
        rep.add("error", p, "attach/print", "unknown_print", f'"{pn}" is not a print format{suggest(pn, sorted({x[2] for x in prints}))}')
        return
    if not isinstance(mn, str):
        return
    if any(isinstance(x[4], dict) and x[4].get("model") == mn for x in found):
        return
    pm = found[0][4].get("model") if isinstance(found[0][4], dict) else None
    rep.add("error", p, "attach/print", "message_print_model", f'print format "{pn}" is for {pystr(pm)}, not {mn}')


def check_message_overlays(rep, V, allmodels, messages, msg_overlays):
    """<site>/custom/message.<name>.rk (contract 0116 §7): it names a message, and its texts read that message's model."""
    by = message_bases(messages)
    for name in sorted(msg_overlays):
        p, o = msg_overlays[name]
        schema_errors(rep, V, "message-overlay", p, o)
        o = o if isinstance(o, dict) else {}
        if o.get("message") != name:
            rep.add("error", p, "message", "name_mismatch", f'message overlay message "{pystr(o.get("message"))}" must match the file name "message.{name}"')
        if name not in by:
            rep.add("error", p, "message", "unknown_message", f'"{name}" is not a message{suggest(name, sorted(by))}')
            continue
        base = by[name] if isinstance(by[name], dict) else {}
        mn = base.get("model")
        fields = model_field_names(allmodels, mn) if isinstance(mn, str) else None
        for k in ("subject", "body"):
            check_message_text(rep, p, k, o.get(k), fields, mn if isinstance(mn, str) else "", allmodels)
        check_message_length(rep, p, base.get("channel"), o.get("subject"), o.get("body"))


def check_message_step(rep, p, w, st, vars_, msg_by):
    """A notify step's message: (contract 0116 §6): known, alone, on its channel and on its model."""
    name = st.get("message")
    if not isinstance(name, str):
        return
    if "template" in st:
        rep.add("error", p, f"{w}/message", "message_and_template", "a step sends a message or a template, not both")
    if name not in msg_by:
        rep.add("error", p, f"{w}/message", "unknown_message", f'"{name}" is not a message{suggest(name, sorted(msg_by))}')
        return
    md = msg_by[name]
    if not isinstance(md, dict):
        return
    mch = md.get("channel")
    if isinstance(st.get("channel"), str) and isinstance(mch, str) and st["channel"] != mch:
        rep.add("error", p, f"{w}/channel", "message_channel_mismatch", f'message {name} is sent by {mch}, not {st["channel"]}')
    rv = st.get("record")
    rm = vars_.get(rv) if isinstance(rv, str) else vars_.get("event")
    if isinstance(md.get("model"), str) and rm and rm != md["model"]:
        rep.add("error", p, f"{w}/message", "message_model_mismatch", f'message {name} reads a {md["model"]} record; this step gives it {rm}')


# ---------- kernel notices (contract 0066 §1, §6); mirrors kernel/internal/meta/validate_notices.go
NOTICE_TITLE_MAX, NOTICE_TEXT_MAX = 80, 300
NOTICE_EXPR_PART = re.compile(r"\{[^{}]*\}")
NOTICE_FIELD_REF = re.compile(r"\b([a-z_][a-z0-9_]*)\.([a-z_][a-z0-9_]*)\b", re.ASCII)
NOTICE_VAR_NAME = re.compile(r"^[a-z_][a-z0-9_]*$")
NOTICE_PERSONAL = {"email", "phone", "mobile", "whatsapp", "address", "nik", "bank_account", "npwp"}


def notice_texts(x):
    if isinstance(x, str):
        return [x]
    if isinstance(x, dict):
        return [x[k] for k in sorted(x) if isinstance(x[k], str)]
    return []


def notice_literal(x):
    return max([len(NOTICE_EXPR_PART.sub("", t)) for t in notice_texts(x)] or [0])


def all_role_names(apps):
    return {"owner"}.union(*[a["roles"] for a in apps.values()])


SCOPED_LIMITS = {"outlets": "outlet"}  # contract 0057 §5: limit -> counted model


def check_limit_scopes(rep, apps, allmodels, only):
    """limit_scope: of every unit (contract 0057 §5): a known limit, declared by the unit that owns the counted model (so once), naming a check field of it."""
    for name in sorted(apps):
        a = apps[name]
        if (only and name not in only) or not a.get("app_path") or not isinstance(a.get("manifest"), dict):
            continue
        ls = a["manifest"].get("limit_scope")
        if not isinstance(ls, dict):
            continue
        for k in sorted(ls):
            p, w = a["app_path"], f"limit_scope/{k}"
            mn = SCOPED_LIMITS.get(k)
            if mn is None:
                rep.add("error", p, w, "limit_scope_unknown_limit", f'"{k}" cannot be scoped; only outlets can')
                continue
            if mn not in allmodels or allmodels[mn][0] != name:
                rep.add("error", p, w, "limit_scope_not_owner", f"only the unit that declares model {mn} can scope the {k} limit")
                continue
            fn = ls[k] if isinstance(ls[k], str) else ""
            f = fields_of(a["models"][mn][1]).get(fn) if isinstance(fn, str) else None
            if not isinstance(f, dict) or f.get("type") != "check":
                rep.add("error", p, w, "limit_scope_field", f'"{fn}" is not a check field of {mn}')


def check_module_notices(rep, apps, allmodels, only):
    """notices: of every module (contract 0066 §1.1): unique names, a label a title long at most, roles that exist."""
    roles = all_role_names(apps)
    for name in sorted(n for n, a in apps.items() if a["kind"] == "module"):
        a = apps[name]
        if (only and name not in only) or not a["app_path"] or not isinstance(a["manifest"], dict):
            continue
        p, seen = a["app_path"], set()
        notices = a["manifest"].get("notices")
        for i, n in enumerate(notices if isinstance(notices, list) else []):
            if not isinstance(n, dict):
                continue
            w = f"notices/{i}"
            nm = n.get("name")
            if nm in seen:
                rep.add("error", p, f"{w}/name", "duplicate_notice", f'notice "{nm}" is declared twice')
            seen.add(nm)
            if notice_literal(n.get("label")) > NOTICE_TITLE_MAX:
                rep.add("error", p, f"{w}/label", "notice_too_long", f"the label is {notice_literal(n.get('label'))} characters; a notice title is at most {NOTICE_TITLE_MAX}")
            for j, r in enumerate(n.get("to") if isinstance(n.get("to"), list) else []):
                if r not in roles:
                    rep.add("warn", p, f"{w}/to/{j}", "unknown_role", f'role "{r}" has no file in roles/ (it must exist at install)')
            c = n.get("can")
            if isinstance(c, dict) and isinstance(c.get("model"), str) and c["model"] not in allmodels:
                rep.add("error", p, f"{w}/can/model", "unknown_model", f'"{c["model"]}" is not a model{suggest(c["model"], allmodels)}')


def flow_var_models(f, allmodels):
    out = {}
    on = f.get("on")
    if isinstance(on, str) and "." in on and on.split(".", 1)[0] in allmodels:
        out["event"] = on.split(".", 1)[0]

    def walk(steps):
        for st in steps if isinstance(steps, list) else []:
            if not isinstance(st, dict):
                continue
            as_ = st.get("as") if isinstance(st.get("as"), str) else ""
            for k in ("find", "find_all", "create"):
                if isinstance(st.get(k), str) and as_ and st[k] in allmodels:
                    out[as_] = st[k]
            src = st.get("for_each")
            if isinstance(src, str) and as_ and out.get(src):
                out[as_] = out[src]
            for k in ("then", "else", "do", "on_fail"):
                walk(st.get(k))
    walk(f.get("steps"))
    return out


def role_can_read(m, role):
    if role == "owner" or "permissions" not in m or m["permissions"] is None:
        return True
    return any(isinstance(g, dict) and g.get("role") == role and g.get("read") is True for g in (m["permissions"] if isinstance(m["permissions"], list) else []))


def check_flow_notices(rep, p, app, f, apps, allmodels, msg_by=None):
    """notify steps (contract 0066 §1.2, §1.4, §6)."""
    roles = all_role_names(apps)
    decls, names = {}, []
    a = apps.get(app)
    if a and a["kind"] == "module" and isinstance(a["manifest"], dict):
        for n in a["manifest"].get("notices") if isinstance(a["manifest"].get("notices"), list) else []:
            if isinstance(n, dict) and isinstance(n.get("name"), str) and n["name"] not in decls:
                decls[n["name"]] = n
                names.append(n["name"])
    vars_ = flow_var_models(f, allmodels)

    def step(w, st, target):
        decl = None
        if isinstance(st.get("notice"), str):
            decl = decls.get(st["notice"])
            if decl is None:
                rep.add("error", p, f"{w}/notice", "unknown_notice", f'"{st["notice"]}" is not a notice of {app}{suggest(st["notice"], names)}')
        if notice_literal(st.get("title")) > NOTICE_TITLE_MAX:
            rep.add("error", p, f"{w}/title", "notice_too_long", f"the title is {notice_literal(st.get('title'))} characters; a notice title is at most {NOTICE_TITLE_MAX}")
        if notice_literal(st.get("template")) > NOTICE_TEXT_MAX:
            rep.add("error", p, f"{w}/template", "notice_too_long", f"the text is {notice_literal(st.get('template'))} characters; a notice text is at most {NOTICE_TEXT_MAX}")
        rv = st.get("record")
        if isinstance(rv, str) and NOTICE_VAR_NAME.match(rv) and vars_.get(rv):
            mn = vars_[rv]
            told = [target] if target != "owner" and target in roles else []
            for r in (decl or {}).get("to") if isinstance((decl or {}).get("to"), list) else []:
                if r != "owner" and r not in told:
                    told.append(r)
            for r in told:
                if not role_can_read(allmodels[mn][2], r):
                    rep.add("error", p, f"{w}/record", "notice_role_cannot_read", f'role "{r}" cannot read {mn}, so it may not be told about {rv} (contract 0066 §6)')
        for k in ("title", "template"):
            seen = set()
            for text in notice_texts(st.get(k)):
                for part in NOTICE_EXPR_PART.findall(text):
                    for n in method_names(part[1:-1]):
                        if n not in METHODS and "." + n not in seen:
                            seen.add("." + n)
                            rep.add("error", p, f"{w}/{k}", "unknown_method", f'`.{n}()` is not a CEL or Rangka method{suggest(n, METHODS)}')
                    for v, fld in NOTICE_FIELD_REF.findall(part):
                        mn = vars_.get(v)
                        if not mn or f"{v}.{fld}" in seen or allmodels[mn][0] not in ("users", "contacts"):
                            continue
                        fd = next((x for x in allmodels[mn][2].get("fields", []) if isinstance(x, dict) and x.get("name") == fld), None)
                        if fd is None:
                            continue
                        if fld in NOTICE_PERSONAL or fd.get("type") in ("phone", "npwp"):
                            seen.add(f"{v}.{fld}")
                            rep.add("warn", p, f"{w}/{k}", "notice_personal_field", f"{v}.{fld} is contact data of {mn}: keep it behind the link, not in the notice (contract 0066 §6)")
        check_message_step(rep, p, w, st, vars_, msg_by or {})  # contract 0116 §6

    def walk(at, steps):
        for i, st in enumerate(steps if isinstance(steps, list) else []):
            if not isinstance(st, dict):
                continue
            w = f"{at}/{i}"
            if isinstance(st.get("notify"), str):
                step(w, st, st["notify"])
            for k in ("then", "else", "do", "on_fail"):
                walk(f"{w}/{k}", st.get(k))
    walk("steps", f.get("steps"))


def check_run_flow_step(rep, p, at, name, flows):
    """a run_flow: step (contract 0117 §4): the flow exists, has no on: and no idempotency:, and never waits or asks for
    approval, itself or through a flow it runs; mirrors validate_ext.go runFlowStep."""
    if name not in flows:
        rep.add("error", p, at, "run_flow_unknown", f'"{name}" is not a flow{suggest(name, sorted(flows))}')
        return
    on = flows[name][2].get("on")
    if isinstance(on, str) and on:
        rep.add("error", p, at, "run_flow_event", f"flow {name} starts on {on}; run_flow runs only flows without on:, so an event a flow wrote is never taken for one the kernel or a connector saw (contract 0117 §4)")
    if flows[name][2].get("idempotency"):
        rep.add("error", p, at, "run_flow_idempotency", f"flow {name} has idempotency:, so run_flow cannot run it: only the flow a run started claims a key (contract 0117 §4)")
    if flow_pauses(flows, name, set()):
        rep.add("error", p, at, "run_flow_pause", f"flow {name} waits, asks for approval or waits for a call's answer (itself or through a flow it runs), so run_flow cannot run it: a sub-flow runs in its caller's transaction (contract 0117 §4, 0139 §2)")


def flow_pauses(flows, name, seen):
    if name not in flows or name in seen:
        return False
    seen.add(name)
    return steps_pause(flows[name][2].get("steps"), flows, seen)


def steps_pause(steps, flows, seen):
    for st in steps if isinstance(steps, list) else []:
        if not isinstance(st, dict):
            continue
        if "wait" in st or "approve" in st:
            return True
        if answered(st):
            return True
        if any(steps_pause(st.get(k), flows, seen) for k in ("then", "else", "do", "on_fail")):
            return True
        if isinstance(st.get("run_flow"), str) and flow_pauses(flows, st["run_flow"], seen):
            return True
    return False


def called_flows(flows):
    """the flows some flow's run_flow: step names, nested steps included."""
    out = set()

    def walk(steps):
        for st in steps if isinstance(steps, list) else []:
            if not isinstance(st, dict):
                continue
            if isinstance(st.get("run_flow"), str):
                out.add(st["run_flow"])
            for k in ("then", "else", "do", "on_fail"):
                walk(st.get(k))
    for fname in flows:
        walk(flows[fname][2].get("steps"))
    return out


def no_pause(rep, p, at, steps):
    """wait and approve anywhere under a for_each's do: (contract 0031): the loop runs in one transaction."""
    for i, st in enumerate(steps):
        if not isinstance(st, dict):
            continue
        w = f"{at}/{i}"
        for k in ("wait", "approve"):
            if k in st:
                rep.add("error", p, w, "for_each_pause", f"{k} is not allowed inside for_each (the loop runs in one transaction)")
        for k in ("then", "else", "do", "on_fail"):
            if isinstance(st.get(k), list):
                no_pause(rep, p, f"{w}/{k}", st[k])


def plan_info(features, plan):
    """apps and capabilities of a plan, following extends."""
    plans = {x.get("name"): x for x in features.get("plans", []) if isinstance(x, dict)}
    apps, seen = [], set()
    name, depth = plan, 0
    while name and name in plans and depth < 10 and name not in seen:
        seen.add(name)
        for a in plans[name].get("apps", []):
            if a not in apps:
                apps.append(a)
        name, depth = plans[name].get("extends"), depth + 1
    return apps


def plan_modules(apps, features, plan):
    """The modules a plan allows (contract 0032 section 6): the closure of its apps and modules, following extends.
    None when no plan in the chain has apps or modules (every module is allowed)."""
    plans = {x.get("name"): x for x in features.get("plans", []) if isinstance(x, dict)}
    names, keyed, seen = [], False, set()
    name, depth = plan, 0
    while name and name in plans and depth < 10 and name not in seen:
        seen.add(name)
        for key in ("apps", "modules"):
            if isinstance(plans[name].get(key), list):
                keyed = True
                names += [a for a in plans[name][key] if isinstance(a, str)]
        name, depth = plans[name].get("extends"), depth + 1
    if not keyed:
        return None
    return {n for n in closure(apps, names) if apps[n]["kind"] == "module"}


def template_exists(kind, name):
    for n in (name, name.replace("_", "-"), name.replace("-", "_")):
        if os.path.isfile(os.path.join(TEMPLATES_DIR, kind, n + ".rk")):
            return True
    return not os.path.isdir(TEMPLATES_DIR)


NAMING_TOKEN = re.compile(r"\{([a-z][a-z0-9_]*)(?:\.([a-z][a-z0-9_]*))?\}")
NAMING_TYPES = {"data", "link", "select", "int"}
# a device name carries the device's code, so two devices of one outlet never make the same name (contract 0058 §3)
NAMING_ON_DEVICE_MSG = "naming_on: device needs a string naming with {device.code}, e.g. STRK-{outlet.code}-{device.code}-{YY}{MM}-{#####} (contract 0058 §3)"


def allmodels_of(apps):
    return {mn: m for a in apps.values() for mn, (_, m) in a.get("models", {}).items() if isinstance(m, dict)}


PERSONAL_TYPES = {"data", "text", "phone", "npwp", "email", "url", "date", "datetime", "daterange", "select", "multiselect",
                  "attach", "image", "signature", "geo", "json", "richtext", "markdown", "barcode", "password"}
PERSONAL_REQUIRED_TYPES = {"data", "text", "email", "markdown", "richtext"}


def check_personal(rep, p, i, f):
    """Contract 0128 §1: personal: true only on a type an erasure can clear; a required one must take a marker."""
    if f.get("personal") is not True:
        return
    t = f.get("type")
    if not (isinstance(t, str) and t in PERSONAL_TYPES):
        rep.add("error", p, f"fields/{i}/personal", "personal_type", f"personal on a {t} field: mark the fields that hold the person's own data (data, text, phone, email, a file, ...); a table's rows are marked on the child model's fields (contract 0128)")
    elif f.get("required") is True and t not in PERSONAL_REQUIRED_TYPES:
        rep.add("error", p, f"fields/{i}/personal", "personal_required", f"a required personal field must be data, text, email, markdown or richtext: an erasure replaces its value with a marker; this one is {t} (contract 0128)")


MASK_TYPES = {"data", "text", "phone", "npwp", "email", "url", "barcode", "int", "float", "currency", "percent", "date", "datetime"}


def mask_str_list(v):
    return [x for x in v if isinstance(x, str)] if isinstance(v, list) else []


def check_mask(rep, p, i, f):
    """Contract 0143: mask_for only on a one-line type, mask only with mask_for; a role in hidden_for too is hidden."""
    roles = mask_str_list(f.get("mask_for"))
    if not roles:
        if "mask" in f:
            rep.add("error", p, f"fields/{i}/mask", "mask_without_roles", "mask without mask_for: name the roles that see this field masked (contract 0143)")
        return
    t = f.get("type")
    if not (isinstance(t, str) and t in MASK_TYPES):
        rep.add("error", p, f"fields/{i}/mask_for", "mask_type", f"mask_for on a {pystr(t)} field: masking shows part of a one-line value (data, text, phone, npwp, email, url, barcode, a number or a date); use hidden_for to keep this field from those roles (contract 0143)")
        return
    hidden = set(mask_str_list(f.get("hidden_for")))
    for r in roles:
        if r in hidden:
            rep.add("warn", p, f"fields/{i}/mask_for", "mask_hidden_overlap", f'role "{r}" is in hidden_for and mask_for: the field is hidden from it, not masked (contract 0143)')


def naming_fields(rep, path, where, mname, m, naming, models):
    """Field tokens of a string naming pattern ({outlet.code}, contract 0009 §2a), in the model's naming or a
    config.numbering override: followed by "-", a header field of a type that can be part of a name and hidden from
    no role (contract 0027), or a link and such a field of its target."""
    def field(model, name):
        for f in (model.get("fields") or []) if isinstance(model, dict) else []:
            if isinstance(f, dict) and f.get("name") == name:
                return f
        return None
    for g in NAMING_TOKEN.finditer(naming):
        a, b = g.group(1), g.group(2)
        tok = g.group(0)[1:-1]
        f = field(m, a)
        if g.end() >= len(naming) or naming[g.end()] != "-":
            rep.add("error", path, where, "naming_field", f'naming token {{{tok}}} must be followed by "-"')
        elif tok == "device.code" and isinstance(m, dict) and m.get("naming_on") == "device":
            pass  # the paired device's code (contract 0058 §3)
        elif f is None:
            rep.add("error", path, where, "naming_field", f'naming token {{{tok}}}: model {mname} has no field "{a}"')
        elif f.get("hidden_for"):
            rep.add("error", path, where, "naming_field", f'naming token {{{tok}}}: field "{a}" is hidden_for some roles; a document name shows it')
        elif f.get("mask_for"):
            rep.add("error", path, where, "naming_field", f'naming token {{{tok}}}: field "{a}" is masked for some roles (mask_for); a document name shows it whole (contract 0143)')
        elif f.get("personal") is True:
            rep.add("error", path, where, "naming_field", f'naming token {{{tok}}}: field "{a}" is personal; a document name keeps it after an erasure (contract 0128)')
        elif b is None and f.get("type") not in NAMING_TYPES:
            rep.add("error", path, where, "naming_field", f'naming token {{{tok}}}: field "{a}" is a {f.get("type")}; use a data, link, select or int field')
        elif b is not None and f.get("type") != "link":
            rep.add("error", path, where, "naming_field", f'naming token {{{tok}}}: field "{a}" is not a link')
        elif b is not None:
            t = models.get(f.get("to"))
            if t is None:
                continue
            tf = field(t, b)
            if tf is None or tf.get("type") not in NAMING_TYPES:
                rep.add("error", path, where, "naming_field", f'naming token {{{tok}}}: model {f.get("to")} has no data, link, select or int field "{b}"')
            elif tf.get("hidden_for"):
                rep.add("error", path, where, "naming_field", f'naming token {{{tok}}}: field "{b}" of {f.get("to")} is hidden_for some roles; a document name shows it')
            elif tf.get("mask_for"):
                rep.add("error", path, where, "naming_field", f'naming token {{{tok}}}: field "{b}" of {f.get("to")} is masked for some roles (mask_for); a document name shows it whole (contract 0143)')


def reset_needs_date(rep, path, where, series):
    """A series whose reset period is not in its pattern repeats numbers (a default reset is inferred, never fails)."""
    pattern, reset = series.get("pattern"), series.get("reset")
    if not isinstance(pattern, str) or not pattern:
        return
    year = "{YY}" in pattern or "{YYYY}" in pattern
    if reset == "yearly" and not year:
        what = "{YY} or {YYYY}"
    elif reset == "monthly" and not (year and "{MM}" in pattern):
        what = "{MM} and {YY} or {YYYY}"
    else:
        return
    rep.add("error", path, where, "reset_needs_date", f"reset {reset} needs {what} in the pattern, or numbers repeat")


def check_config_modules(rep, cp, cfg, apps, features, plan):
    """config.modules (contract 0032 section 2): each key a module in range and allowed by the plan. Returns the
    keys that name a module."""
    mod_names = [k for k, u in apps.items() if u["kind"] == "module"]
    allowed = plan_modules(apps, features, plan) if plan else None
    out = []
    for k, rng in cfg["modules"].items():
        where = f"modules/{k}"
        if k == SITE_UNIT:
            rep.add("error", cp, where, "unknown_module", f'"{k}" is the company module (contract 0016): it comes with the site and cannot be named')
        elif k in apps and is_app(apps[k]):
            rep.add("error", cp, where, "unknown_module", f'"{k}" is an app, not a module; list it under apps')
        elif k not in mod_names:
            rep.add("error", cp, where, "unknown_module", f'"{k}" is not a module{suggest(k, mod_names)}')
        elif not satisfies(apps[k]["manifest"].get("version"), rng):
            rep.add("error", cp, where, "version_mismatch", f'"{k}" is {apps[k]["manifest"].get("version")}; this needs {rng}')
        else:
            out.append(k)
            if allowed is not None and k not in allowed:
                rep.add("error", cp, where, "module_not_in_plan", f'plan "{plan}" does not include module "{k}" (it allows {", ".join(sorted(allowed)) or "no modules"})')
    return out


def check_uninstalled_models(rep, apps, allmodels, installed, sdocs, overlays, flows):
    """uses_uninstalled_model (contract 0032 section 2), on any site (config.apps, config.modules or the plan's apps):
    overlays, company models and flows, and site dashboards that name a model of a unit the site does not install.
    Layouts and numbering report it where they check models, on sites that name modules."""
    def gone(mn):
        return isinstance(mn, str) and mn in allmodels and allmodels[mn][0] not in installed

    def say(p, where, mn):
        rep.add("error", p, where, "uses_uninstalled_model", uninstalled_msg(mn, allmodels))
    for st in sorted(overlays):
        p, o = overlays[st]
        if gone(o.get("model")):
            say(p, "model", o["model"])
    company = apps.get(SITE_UNIT) if SITE_UNIT in apps and apps[SITE_UNIT]["kind"] == "site" else None
    for mn in sorted(company["models"]) if company else []:
        p, m = company["models"][mn]
        for i, f in enumerate(m.get("fields", []) if isinstance(m, dict) else []):
            for key in ("to", "of"):
                if isinstance(f, dict) and gone(f.get(key)):
                    say(p, f"fields/{i}/{key}", f[key])
    for fn in sorted(flows):
        app, p, f = flows[fn]
        if app != SITE_UNIT or not isinstance(f, dict):
            continue
        on = f.get("on")
        if isinstance(on, str) and gone(on.split(".", 1)[0]):
            say(p, "on", on.split(".", 1)[0])
        flow_steps_uninstalled(p, "steps", f.get("steps"), gone, say)
    for stem in sorted(k.split("/", 1)[1][:-3] for k in sdocs if k.startswith("dashboards/")):
        p, db = sdocs[f"dashboards/{stem}.rk"]
        for i, w in enumerate(db.get("widgets", []) if isinstance(db, dict) else []):
            if isinstance(w, dict) and gone(w.get("model")):
                say(p, f"widgets/{i}/model", w["model"])


def top_conjuncts(expr):
    """The top-level && parts of a CEL expression, whitespace removed (quotes and brackets kept whole)."""
    out, cur, depth, q, i = [], "", 0, "", 0
    e = str(expr)
    while i < len(e):
        ch = e[i]
        if q:
            cur += ch
            if ch == "\\" and i + 1 < len(e):
                cur += e[i + 1]
                i += 2
                continue
            if ch == q:
                q = ""
        elif ch in "'\"":
            q = ch
            cur += ch
        elif ch in "([{":
            depth += 1
            cur += ch
        elif ch in ")]}":
            depth -= 1
            cur += ch
        elif depth == 0 and (e.startswith("||", i) or ch in "?,"):
            # || and ?: bind looser than && (and a comma separates arguments): this is no && chain
            return [re.sub(r"\s+", "", e).replace('"', "'")]
        elif depth == 0 and e.startswith("&&", i):
            out.append(cur)
            cur = ""
            i += 2
            continue
        else:
            cur += ch
        i += 1
    out.append(cur)
    return [re.sub(r"\s+", "", x).replace('"', "'") for x in out if x.strip()]


def enclosing_groups(expr, pos):
    """The contents of the parenthesised groups of expr that hold position pos, innermost first, then expr itself."""
    stack, groups, q, i = [], [], "", 0
    while i < len(expr):
        ch = expr[i]
        if q:
            if ch == "\\":
                i += 2
                continue
            if ch == q:
                q = ""
        elif ch in "'\"":
            q = ch
        elif ch == "(":
            stack.append(i)
        elif ch == ")" and stack:
            start = stack.pop()
            # a call's parentheses (a name right before) hold arguments, not a condition
            call = start > 0 and (expr[start - 1].isalnum() or expr[start - 1] == "_")
            if start < pos < i and not call:
                groups.append((start + 1, i))
        i += 1
    out = []
    for s, e in sorted(groups, key=lambda g: g[1] - g[0]) + [(0, len(expr))]:
        text = expr[s:e]
        q = top_question(text)
        # a check in a ternary's condition is guarded by that condition's && chain (evaluated first)
        out.append(text[:q] if 0 <= q and pos - s < q else text)
    return out


def top_question(text):
    """Index of the first ? outside quotes and brackets, -1 when there is none."""
    depth, q, i = 0, "", 0
    while i < len(text):
        ch = text[i]
        if q:
            if ch == "\\":
                i += 2
                continue
            if ch == q:
                q = ""
        elif ch in "'\"":
            q = ch
        elif ch in "([{":
            depth += 1
        elif ch in ")]}":
            depth -= 1
        elif ch == "?" and depth == 0:
            return i
        i += 1
    return -1


def conditional_as(rep, p, steps):
    """A step's `as:` under `if:` is not declared when the step is skipped; a later step whose if: null-checks the
    name (x != null, x == null, size(x), x.size()) without the declaring condition first reads an undeclared name and
    fails the flow at run time (rangka-apps pos_sale_on_submit, 13 Nov). Top-level steps only."""
    if not isinstance(steps, list):
        return
    uncond = set()
    for i, st in enumerate(steps):
        if not isinstance(st, dict):
            continue
        x, c = st.get("as"), st.get("if")
        if isinstance(x, str) and x and not c:
            uncond.add(x)
        if not (isinstance(x, str) and x and isinstance(c, str) and c.strip()) or x in uncond:
            continue
        cs = top_conjuncts(c)
        xe = re.escape(x)
        for j in range(i + 1, len(steps)):
            t = steps[j]
            if not isinstance(t, dict):
                continue
            if t.get("as") == x and not t.get("if"):
                break
            nc = re.sub(r"\s+", "", str(t.get("if") or ""))
            # a null check of the name itself (not event.x or y.x): no letter, digit, _ or . just before it
            m = next((m for m in re.finditer(r"\b" + xe + r"(!=|==)null\b|\bsize\(" + xe + r"\)|\b" + xe + r"\.size\(\)", nc)
                      if not (m.group(0).startswith(x) and m.start() > 0 and (nc[m.start() - 1].isalnum() or nc[m.start() - 1] in "_."))), None)
            # guarded when every top-level conjunct of the declaring condition is a conjunct of the && chain around the
            # check: this if: or a parenthesised group holding it (CEL && absorbs an error on either side, so the
            # order does not matter; || or a ternary does not guard)
            if not m or any(set(cs) <= set(top_conjuncts(g)) for g in enclosing_groups(nc, m.start())):
                continue
            rep.add("warn", p, f"steps/{j}/if", "conditional_as_unguarded",
                    f'step {j + 1} reads "{x}", which step {i + 1} declares only when {c.strip()}; a null check does not cover a skipped step: start this if: with {c.strip()} && ...')


def flow_steps_uninstalled(p, at, steps, gone, say):
    for i, st in enumerate(steps if isinstance(steps, list) else []):
        if not isinstance(st, dict):
            continue
        for k in ("find", "find_all", "create"):
            if gone(st.get(k)):
                say(p, f"{at}/{i}/{k}", st[k])
        for k in ("then", "else", "do", "on_fail"):
            flow_steps_uninstalled(p, f"{at}/{i}/{k}", st.get(k), gone, say)


def uninstalled_msg(mn, allmodels):
    return f'"{mn}" comes from module "{allmodels[mn][0]}", which this site does not install; add the module to config.modules'


def check_site(rep, V, root, apps, allmodels, sdocs, conns=None, overlays=None, flows=None):
    for key in sorted(sdocs):
        p, d = sdocs[key]
        kind = kind_of(p) or (key[:-3] if "/" not in key else key.split("/")[0][:-1])
        if kind in V:
            schema_errors(rep, V, kind, p, d)
        if kind in ("theme", "layout", "dashboard"):
            stem = key.split("/", 1)[1][:-3]
            if d.get("name") != stem:
                rep.add("error", p, "name", "name_mismatch", f'{kind} name "{d.get("name")}" must match the file name "{stem}"')
    check_connector_auth(rep, sdocs.get("system.rk"), conns)
    check_auth_upstream(rep, sdocs.get("system.rk"))
    check_two_factor_roles(rep, sdocs.get("system.rk"), apps)
    check_notify_email(rep, sdocs.get("system.rk"))
    check_oauth_apps(rep, sdocs.get("system.rk"), conns)
    check_files_unread_keys(rep, sdocs.get("system.rk"))
    check_maps(rep, sdocs.get("system.rk"))
    check_webhooks(rep, sdocs.get("system.rk"), allmodels, apps)
    themes = {k.split("/", 1)[1][:-3]: v for k, v in sdocs.items() if k.startswith("themes/")}
    layouts = {k.split("/", 1)[1][:-3]: v for k, v in sdocs.items() if k.startswith("layouts/")}
    config = sdocs.get("config.rk", (None, {}))
    features = sdocs.get("features.rk", (None, {}))
    plans = {x.get("name"): x for x in features[1].get("plans", []) if isinstance(x, dict)}
    if features[0]:
        for i, pl in enumerate(features[1].get("plans", [])):
            for j, a in enumerate(pl.get("apps", [])):
                if a not in apps or not is_app(apps[a]):
                    rep.add("error", features[0], f"plans/{i}/apps/{j}", "unknown_app", f'"{a}" is not an app in {root}{suggest(a, [k for k, u in apps.items() if is_app(u)])}')
        mod_names = [k for k, u in apps.items() if u["kind"] == "module"]
        for i, pl in enumerate(features[1].get("plans", [])):
            for j, m in enumerate(pl.get("modules", []) if isinstance(pl.get("modules"), list) else []):
                if m not in mod_names:
                    rep.add("error", features[0], f"plans/{i}/modules/{j}", "unknown_module", f'"{m}" is not a module{suggest(m, mod_names)}')
        for i, pl in enumerate(features[1].get("plans", [])):
            ext = pl.get("extends")
            if ext and ext not in plans:
                rep.add("error", features[0], f"plans/{i}/extends", "unknown_plan", f'plan "{ext}" does not exist')
    cp, cfg = config
    installed = list(apps)
    app_names = [k for k, u in apps.items() if is_app(u)]
    company = [SITE_UNIT] if SITE_UNIT in apps and apps[SITE_UNIT]["kind"] == "site" else []
    if cp:
        plan = cfg.get("plan")
        # a plan that lists neither apps nor modules limits no app, as it limits no module (plan_modules)
        limits = plan and plan in plans and plan_modules(apps, features[1], plan) is not None
        allowed = plan_info(features[1], plan) if limits else None
        if plan and features[0] and plan not in plans:
            rep.add("error", cp, "plan", "unknown_plan", f'plan "{plan}" is not in features.rk{suggest(plan, plans)}')
        listed_apps, listed_mods = isinstance(cfg.get("apps"), list), isinstance(cfg.get("modules"), dict)
        if listed_apps:
            for i, a in enumerate(cfg["apps"]):
                if a not in app_names:
                    rep.add("error", cp, f"apps/{i}", "unknown_app", f'"{a}" is not an app in {root}{suggest(a, app_names)}')
                    continue
                if allowed is not None and a not in allowed:
                    rep.add("error", cp, f"apps/{i}", "app_not_in_plan", f'plan "{plan}" does not include "{a}" (it allows {", ".join(allowed)})')
                for dep in apps[a]["manifest"].get("requires", {}) if apps[a]["kind"] == "legacy" else ():
                    if dep in apps and apps[dep]["kind"] == "legacy" and dep not in cfg["apps"]:
                        rep.add("error", cp, f"apps/{i}", "missing_dependency", f'"{a}" requires "{dep}"; add it to apps')
        chosen = [m for m in check_config_modules(rep, cp, cfg, apps, features[1], plan if allowed is not None else None)] if listed_mods else []
        if listed_apps or listed_mods:  # either key replaces the plan's apps as the fallback (contract 0032)
            installed = closure(apps, [a for a in cfg.get("apps") or [] if listed_apps and a in app_names] + chosen) + company
        elif allowed is not None:
            installed = closure(apps, [a for a in allowed if a in app_names]) + company
        # every site, not only one that names modules; with no apps, modules or limiting plan, everything is installed
        check_uninstalled_models(rep, apps, allmodels, installed, sdocs, overlays or {}, flows or {})
        if conns and isinstance(cfg.get("connectors"), list):
            for i, cn in enumerate(cfg["connectors"]):
                if isinstance(cn, str) and cn not in conns:
                    rep.add("error", cp, f"connectors/{i}", "unknown_connector", f'"{cn}" is not a connector{suggest(cn, conns)}')
        th = cfg.get("theme")
        if th and th not in themes and not template_exists("themes", th):
            rep.add("error", cp, "theme", "unknown_theme", f'theme "{th}" has no file themes/{th}.rk{suggest(th, themes)}')
        ly = cfg.get("layout")
        if ly and ly not in layouts and not template_exists("layouts", ly):
            rep.add("error", cp, "layout", "unknown_layout", f'layout "{ly}" has no file layouts/{ly}.rk{suggest(ly, layouts)}')
        numbering = cfg.get("numbering", {}) or {}
        for mn in sorted(numbering):
            if isinstance(numbering[mn], dict):
                reset_needs_date(rep, cp, f"numbering/{mn}", numbering[mn])
                continue
            if mn not in allmodels:
                rep.add("error", cp, f"numbering/{mn}", "unknown_model", f'"{mn}" is not a model{suggest(mn, allmodels)}')
            elif allmodels[mn][0] not in installed and listed_mods:
                rep.add("error", cp, f"numbering/{mn}", "uses_uninstalled_model", uninstalled_msg(mn, allmodels))
            elif allmodels[mn][0] not in installed:
                rep.add("warn", cp, f"numbering/{mn}", "not_installed", f'"{mn}" comes from app "{allmodels[mn][0]}", which this site does not install')
            elif isinstance(numbering[mn], str) and numbering[mn]:
                naming_fields(rep, cp, f"numbering/{mn}", mn, allmodels[mn][2], numbering[mn], {k: v[2] for k, v in allmodels.items()})
                if allmodels[mn][2].get("naming_on") == "device" and "{device.code}" not in numbering[mn]:
                    rep.add("error", cp, f"numbering/{mn}", "naming_on_device", NAMING_ON_DEVICE_MSG)
        for mn in sorted(allmodels):
            app, mp, mm = allmodels[mn]
            naming = mm.get("naming")
            series = naming.get("series") if isinstance(naming, dict) else None
            if app not in installed or not isinstance(series, str) or not series:
                continue
            if isinstance(numbering.get(series), dict) or isinstance(naming.get("pattern"), str):
                continue
            own = numbering.get(mn)  # the engine resolves config.numbering[<model>] before the model's own naming
            if (isinstance(own, str) and own) or (isinstance(own, dict) and isinstance(own.get("pattern"), str) and own["pattern"]):
                continue
            rep.add("error", mp, "naming/series", "unknown_series", f'series "{series}" is not defined in config.rk numbering and the model gives no default pattern')
        orgs = cfg.get("orgs") if isinstance(cfg.get("orgs"), dict) else {}
        for oid in sorted(orgs):
            if oid == "all" or oid.startswith("_"):
                rep.add("warning", cp, f"orgs/{oid}", "org_id_reserved", f'org id "{oid}" is reserved ("all" and ids starting with "_"): a database that has no such org yet refuses to create it; rename it (contract 0097 §6)')
            oc = orgs[oid].get("config") if isinstance(orgs[oid], dict) else None
            if isinstance(oc, dict) and "orgs" in oc:
                rep.add("error", cp, f"orgs/{oid}/config/orgs", "nested_orgs", f'org "{oid}" config cannot contain orgs')
            if isinstance(oc, dict) and "connectors" in oc:
                rep.add("error", cp, f"orgs/{oid}/config/connectors", "org_config_key", f'org "{oid}" config cannot set connectors: one site has one installed set (contract 0036)')
            if isinstance(oc, dict) and "modules" in oc:
                rep.add("error", cp, f"orgs/{oid}/config/modules", "org_config_key", f'org "{oid}" config cannot set modules: one kernel has one schema (contract 0032)')
        dpp_where = [("tax/dpp_ratio", cfg.get("tax"))]
        for oid in sorted(orgs):
            oc = orgs[oid].get("config") if isinstance(orgs[oid], dict) else None
            if isinstance(oc, dict):
                dpp_where.append((f"orgs/{oid}/config/tax/dpp_ratio", oc.get("tax")))
        for where, tax in dpp_where:
            r = tax.get("dpp_ratio") if isinstance(tax, dict) else None
            if isinstance(r, str) and parse_dpp_ratio(r) is None:
                rep.add("error", cp, where, "bad_dpp_ratio", f'dpp_ratio "{r}" must be two positive whole numbers like 11/12')
        check_currency_config(rep, cp, cfg)  # contract 0159 §5
        pkp_where = [("org/pkp", cfg.get("org"))]
        for oid in sorted(orgs):
            oc = orgs[oid].get("config") if isinstance(orgs[oid], dict) else None
            if isinstance(oc, dict):
                pkp_where.append((f"orgs/{oid}/config/org/pkp", oc.get("org")))
        for where, org in pkp_where:
            if isinstance(org, dict) and "pkp" in org:
                rep.add("warn", cp, where, "org_pkp_ignored", "pkp pindah ke tax.pkp; org.pkp diabaikan (contract 0010 §8)")
    for tn in sorted(themes):
        p, d = themes[tn]
        ext = d.get("extends") or ""
        if ext.startswith("rangka/"):
            tn = ext[7:]
            if tn in RENAMED_THEMES:
                rep.add("warn", p, "extends", "renamed_template", f'theme template "{ext}" is now "rangka/{RENAMED_THEMES[tn]}" (contract 0067 §3)')
                tn = RENAMED_THEMES[tn]
            if not template_exists("themes", tn):
                rep.add("warn", p, "extends", "unknown_template", f'no theme template "{ext}" in rangka-os/templates/themes')
        for k in sorted((d.get("color") or {}) if isinstance(d.get("color"), dict) else {}):
            if locked_token(k):
                rep.add("error", p, f"color/{k}", "locked_token", f'"{k}" keeps its meaning in every theme and cannot be set (contract 0067 §1)')
        font = d.get("font") if isinstance(d.get("font"), dict) else {}
        for k in ("sans", "display"):
            f = font.get(k)
            if isinstance(f, str) and f not in FONTS:
                rep.add("error", p, f"font/{k}", "unknown_font", f'font "{f}" is not bundled; use one of {", ".join(FONTS)} (contract 0067 §5)')
        if d.get("contrast_check", True) is not False:
            check_contrast(rep, p, d)
    dashboards, dash_app = {}, {}
    for an, a in apps.items():
        for dn, (dp, db) in a["dashboards"].items():
            dashboards[dn] = db
            dash_app[dn] = an
    site_dash = {k.split("/", 1)[1][:-3]: v for k, v in sdocs.items() if k.startswith("dashboards/")}
    for dn, (dp, db) in site_dash.items():
        if dn in dash_app:  # a site dashboard replaces the installed one of its name (contract 0015 section 3)
            dashboards[dn] = db
    for ln in sorted(layouts):
        check_layout(rep, layouts[ln][0], layouts[ln][1], allmodels, dashboards, installed, isinstance(cfg, dict) and isinstance(cfg.get("modules"), dict))
    for dn in sorted(site_dash):
        dp, db = site_dash[dn]
        if dn not in dash_app:
            rep.add("error", dp, "name", "unknown_dashboard", f'"{dn}" is not an installed dashboard{suggest(dn, sorted(dash_app))}')
            continue
        check_dashboard(rep, dp, db, allmodels, set(), allmodels, dash_app[dn])


def check_currency_config(rep, cp, cfg):
    """config.rk's base currencies (contract 0159 §5): a tax: block where the base currency is not IDR is an error
    (tax_needs_idr), on the site and in an org's config (the org's own currency, else the site's). Twin of
    validator.currencyConfig."""
    site = cfg.get("currency") if isinstance(cfg.get("currency"), str) else "IDR"
    if "tax" in cfg and site != "IDR":
        rep.add("error", cp, "tax", "tax_needs_idr", f"tax (PPN) is for rupiah amounts; currency is {site}, so remove tax (contract 0159 §5)")
    orgs = cfg.get("orgs") if isinstance(cfg.get("orgs"), dict) else {}
    for oid in sorted(orgs):
        oc = orgs[oid].get("config") if isinstance(orgs[oid], dict) else None
        if not isinstance(oc, dict):
            continue
        code = oc["currency"] if isinstance(oc.get("currency"), str) else site
        if "tax" in oc and code != "IDR":
            rep.add("error", cp, f"orgs/{oid}/config/tax", "tax_needs_idr", f'tax (PPN) is for rupiah amounts; org "{oid}" has currency {code}, so remove its tax (contract 0159 §5)')


def parse_dpp_ratio(s):
    """A DPP ratio such as "11/12" as (11, 12): two positive whole numbers around "/" (kernel meta.ParseDPPRatio)."""
    a, sep, b = s.partition("/")
    a, b = a.strip(" \t\n\r\f\v"), b.strip(" \t\n\r\f\v")
    if not sep or not re.fullmatch(r"[0-9]{1,9}", a) or not re.fullmatch(r"[0-9]{1,9}", b) or int(a) == 0 or int(b) == 0:
        return None
    return int(a), int(b)


def check_layout(rep, p, l, allmodels, dashboards, installed, composed=False):
    def target(where, to, cond):
        if not isinstance(to, str) or ":" not in to:
            return
        kind, name = to.split(":", 1)
        if kind == "model":
            if name not in allmodels:
                rep.add("error", p, where, "unknown_model", f'"{name}" is not a model{suggest(name, allmodels)}')
            elif allmodels[name][0] not in installed and f"app_installed('{allmodels[name][0]}')" not in (cond or "") and composed:
                rep.add("error", p, where, "uses_uninstalled_model", uninstalled_msg(name, allmodels))
            elif allmodels[name][0] not in installed and f"app_installed('{allmodels[name][0]}')" not in (cond or ""):
                app = allmodels[name][0]
                rep.add("error", p, where, "optional_model", f'"{name}" comes from app "{app}", which this site does not install; add  if: app_installed(\'{app}\')')
        elif kind == "dashboard" and name not in dashboards:
            rep.add("error", p, where, "unknown_dashboard", f'"{name}" is not a dashboard{suggest(name, dashboards)}')
    if l.get("home"):
        target("home", l["home"], "")
    nav = l.get("nav") or {}
    for sec in sorted(nav):
        for i, it in enumerate(nav[sec] if isinstance(nav[sec], list) else []):
            if isinstance(it, dict) and sec == "side":
                # nav.side: groups of links and sub-menus of links (contract 0037)
                for j, x in enumerate(it.get("items") or []):
                    if not isinstance(x, dict):
                        continue
                    if isinstance(x.get("items"), list):
                        for k, y in enumerate(x["items"]):
                            if isinstance(y, dict):
                                target(f"nav/side/{i}/items/{j}/items/{k}/to", y.get("to"), y.get("if"))
                    else:
                        target(f"nav/side/{i}/items/{j}/to", x.get("to"), x.get("if"))
            elif isinstance(it, dict):
                target(f"nav/{sec}/{i}/to", it.get("to"), it.get("if"))
            elif isinstance(it, str) and sec == "create" and it not in allmodels:
                rep.add("error", p, f"nav/{sec}/{i}", "unknown_model", f'"{it}" is not a model{suggest(it, allmodels)}')
    # responsive (contract 0038): phone tabs come with phone: tabs and the reverse
    resp = l.get("responsive") if isinstance(l.get("responsive"), dict) else {}
    if resp.get("phone") == "tabs" and not resp.get("tabs"):
        rep.add("error", p, "responsive", "responsive_tabs", "phone: tabs needs 2 to 5 tabs")
    elif resp.get("tabs") and resp.get("phone") != "tabs":
        rep.add("error", p, "responsive/tabs", "responsive_tabs", "tabs are drawn only with phone: tabs")
    for i, it in enumerate(resp.get("tabs") or []):
        if isinstance(it, dict):
            target(f"responsive/tabs/{i}/to", it.get("to"), it.get("if"))

    def blocks(where, bl):
        for i, b in enumerate(bl if isinstance(bl, list) else []):
            if not isinstance(b, dict):
                continue
            at = f"{where}/{i}"
            props = b.get("props") or {}
            dn = props.get("dashboard")
            if dn:
                if dn not in dashboards:
                    rep.add("error", p, f"{at}/props/dashboard", "unknown_dashboard", f'"{dn}" is not a dashboard{suggest(dn, dashboards)}')
                elif props.get("widget"):
                    names = [w.get("name") for w in dashboards[dn].get("widgets", [])]
                    if props["widget"] not in names:
                        rep.add("error", p, f"{at}/props/widget", "unknown_widget", f'dashboard {dn} has no widget "{props["widget"]}"{suggest(props["widget"], sorted(names))}')
            mn = props.get("model")
            if mn and mn not in allmodels:
                rep.add("error", p, f"{at}/props/model", "unknown_model", f'"{mn}" is not a model{suggest(mn, allmodels)}')
            blocks(f"{at}/children", b.get("children"))
    for i, pg in enumerate(l.get("pages", []) or []):
        blocks(f"pages/{i}/blocks", (pg or {}).get("blocks"))


# ---- theme colours: dark derivation (CONTRACTS v0.1 decision 12) and contrast floors

ONE_THIRD, ONE_SIXTH, TWO_THIRD = 1.0 / 3.0, 1.0 / 6.0, 2.0 / 3.0
FOREGROUND = {"primary", "brand", "selected-ink", "link"}
CONTRAST_PAIRS = ([("ink", "surface", 4.5), ("ink-2", "surface", 4.5), ("muted", "surface", 4.5), ("link", "surface", 4.5),
                   ("selected-ink", "selected", 4.5), ("primary-ink", "primary", 4.5)]
                  + [(s, s + "-tint", 4.5) for s in ("ok", "warn", "bad", "info", "discovery")]
                  + [("primary", "surface", 3.0), ("brand", "surface", 3.0), ("focus", "surface", 3.0)]
                  + [(f"chart-{i}", "surface", 3.0) for i in range(1, 7)])


def pymod(a, b):
    return a % b


def rgb_to_hls(r, g, b):
    maxc, minc = max(r, g, b), min(r, g, b)
    sumc, rangec = maxc + minc, maxc - minc
    l = sumc / 2.0
    if minc == maxc:
        return 0.0, l, 0.0
    s = rangec / sumc if l <= 0.5 else rangec / (2.0 - maxc - minc)
    rc, gc, bc = (maxc - r) / rangec, (maxc - g) / rangec, (maxc - b) / rangec
    if r == maxc:
        h = bc - gc
    elif g == maxc:
        h = 2.0 + rc - bc
    else:
        h = 4.0 + gc - rc
    return pymod(h / 6.0, 1.0), l, s


def _v(m1, m2, hue):
    hue = pymod(hue, 1.0)
    if hue < ONE_SIXTH:
        return m1 + (m2 - m1) * hue * 6.0
    if hue < 0.5:
        return m2
    if hue < TWO_THIRD:
        return m1 + (m2 - m1) * (TWO_THIRD - hue) * 6.0
    return m1


def hls_to_rgb(h, l, s):
    if s == 0.0:
        return l, l, l
    m2 = l * (1.0 + s) if l <= 0.5 else l + s - (l * s)
    m1 = 2.0 * l - m2
    return _v(m1, m2, h + ONE_THIRD), _v(m1, m2, h), _v(m1, m2, h - ONE_THIRD)


def is_hex(v):
    return isinstance(v, str) and len(v) == 7 and v[0] == "#" and all(c in "0123456789abcdefABCDEF" for c in v[1:])


def to_rgb(hexs):
    return tuple(int(hexs[i:i + 2], 16) / 255.0 for i in (1, 3, 5))


def to_hex(rgb):
    return "#" + "".join("%02x" % int(min(max(x, 0.0), 1.0) * 255.0 + 0.5) for x in rgb)


def luminance(hexs):
    out = 0.0
    for w, c in zip((0.2126, 0.7152, 0.0722), to_rgb(hexs)):
        out += w * (c / 12.92 if c <= 0.03928 else ((c + 0.055) / 1.055) ** 2.4)
    return out


def contrast(a, b):
    la, lb = luminance(a), luminance(b)
    return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)


def is_background(name):
    return name == "selected" or name.endswith("-tint")


def with_lightness(hexs, l):
    h, _, s = rgb_to_hls(*to_rgb(hexs))
    return to_hex(hls_to_rgb(h, min(max(l, 0.0), 1.0), s))


def derive_dark(name, light, dark_tokens):
    """Dark value of a colour given only for light: keep hue; backgrounds/tints get lightness 100 - L*0.6,
    foregrounds/accents +15; then the contrast floors against the dark partner tokens are enforced."""
    h, l, s = rgb_to_hls(*to_rgb(light))
    bg = is_background(name)
    base = (100.0 - l * 100.0 * 0.6) / 100.0 if bg else min(l + 0.15, 1.0)
    out = to_hex(hls_to_rgb(h, base, s))
    for fg, bgt, floor in CONTRAST_PAIRS:
        if name == fg and is_hex(dark_tokens.get(bgt)):
            k = 0
            while contrast(out, dark_tokens[bgt]) < floor and base + k / 100.0 <= 1.0:
                out = to_hex(hls_to_rgb(h, min(base + k / 100.0, 1.0), s))
                k += 1
        elif name == bgt and is_hex(dark_tokens.get(fg)):
            k = 0
            while contrast(out, dark_tokens[fg]) < floor and base - k / 100.0 >= 0.0:
                out = to_hex(hls_to_rgb(h, max(base - k / 100.0, 0.0), s))
                k += 1
    return out


_BASE = None


def base_tokens():
    global _BASE
    if _BASE is None:
        light, dark = {}, {}
        if os.path.isfile(TOKENS_JSON):
            for t in json.load(open(TOKENS_JSON, encoding="utf-8")).get("color", {}).get("tokens", []):
                v = t.get("value")
                light[t["name"]], dark[t["name"]] = (v.get("light"), v.get("dark")) if isinstance(v, dict) else (v, v)
        _BASE = (light, dark)
    return _BASE


# ---- contract 0067: neutral families, one accent, button style, locked tokens, bundled fonts (mirrors kernel theme/derive.go)

RENAMED_THEMES = {"clinic": "daun", "retail": "senja"}
FONTS = ["system", "inter", "plus-jakarta-sans", "nunito-sans", "ibm-plex-sans", "source-serif-4"]
BUTTON_TOKENS = {"primary", "primary-hover", "primary-ink"}
NEUTRALS = {
    "slate": (
        {"app": "#ffffff", "surface": "#ffffff", "soft": "#f4f5f7", "ink": "#172b4d", "ink-2": "#44546f", "muted": "#5e6c84",
         "faint": "#8993a4", "line": "#ebecf0", "line-strong": "#dcdfe4", "border": "#8590a2",
         "hover": "rgba(23, 43, 77, .05)", "neutral": "rgba(23, 43, 77, .06)", "neutral-hover": "rgba(23, 43, 77, .13)",
         "disabled-bg": "rgba(23, 43, 77, .03)", "primary": "#172b4d", "primary-hover": "#2c3e5d", "primary-ink": "#ffffff"},
        {"app": "#1d2125", "surface": "#22272b", "soft": "#161a1d", "ink": "#dee4ea", "ink-2": "#b6c2cf", "muted": "#9fadbc",
         "faint": "#738496", "line": "#2c333a", "line-strong": "#38414a", "border": "#738496",
         "hover": "rgba(222, 228, 234, .07)", "neutral": "rgba(222, 228, 234, .08)", "neutral-hover": "rgba(222, 228, 234, .15)",
         "disabled-bg": "rgba(222, 228, 234, .04)", "primary": "#dee4ea", "primary-hover": "#ffffff", "primary-ink": "#1d2125"}),
    "gray": (
        {"app": "#ffffff", "surface": "#ffffff", "soft": "#f5f5f5", "ink": "#171717", "ink-2": "#404040", "muted": "#636363",
         "faint": "#a3a3a3", "line": "#ececec", "line-strong": "#dcdcdc", "border": "#8a8a8a",
         "hover": "rgba(23, 23, 23, .05)", "neutral": "rgba(23, 23, 23, .06)", "neutral-hover": "rgba(23, 23, 23, .13)",
         "disabled-bg": "rgba(23, 23, 23, .03)", "primary": "#171717", "primary-hover": "#333333", "primary-ink": "#ffffff"},
        {"app": "#171717", "surface": "#1f1f1f", "soft": "#111111", "ink": "#ededed", "ink-2": "#d4d4d4", "muted": "#a3a3a3",
         "faint": "#737373", "line": "#2a2a2a", "line-strong": "#383838", "border": "#737373",
         "hover": "rgba(237, 237, 237, .07)", "neutral": "rgba(237, 237, 237, .08)", "neutral-hover": "rgba(237, 237, 237, .15)",
         "disabled-bg": "rgba(237, 237, 237, .04)", "primary": "#ededed", "primary-hover": "#ffffff", "primary-ink": "#171717"}),
}


def locked_token(name):
    for p in ("ok", "warn", "bad", "info", "discovery", "raka"):
        if name == p or name.startswith(p + "-"):
            return True
    return name in ("on-bad", "on-warn", "spark", "helmet", "scrim", "mascot-ink")


def _mk(h, l, s):
    return to_hex(hls_to_rgb(h, min(max(l, 0.0), 1.0), s))


def _towards(c, direction, floor, *bgs):
    h, l, s = rgb_to_hls(*to_rgb(c))

    def ok(x):
        return all(not is_hex(b) or contrast(x, b) >= floor for b in bgs)
    out = _mk(h, l, s)
    k = 1
    while not ok(out) and k <= 100:
        out = _mk(h, l + direction * k / 100.0, s)
        k += 1
    return out


def derive_accent(accent, button, light, dark):
    h, l, s = rgb_to_hls(*to_rgb(accent))
    L, D = {}, {}
    L["brand"] = _towards(accent, -1, 3, light.get("surface"))
    L["selected"] = _mk(h, 0.94, min(s, 0.6))
    L["row-selected"] = _mk(h, 0.975, min(s, 0.5))
    L["selected-ink"] = _towards(accent, -1, 4.5, L["selected"])
    L["link"] = _towards(accent, -1, 4.5, light.get("surface"))
    L["focus"] = _towards(accent, -1, 3, light.get("surface"))
    L["chart-1"] = _towards(accent, -1, 3, light.get("surface"))
    D["brand"] = _towards(_mk(h, l + 0.15, s), 1, 3, dark.get("surface"))
    D["selected"] = _mk(h, 0.18, min(s, 0.45))
    D["row-selected"] = _mk(h, 0.14, min(s, 0.35))
    D["selected-ink"] = _towards(_mk(h, 0.6, s), 1, 4.5, D["selected"])
    D["link"] = _towards(_mk(h, 0.6, s), 1, 4.5, dark.get("surface"))
    D["focus"] = _towards(_mk(h, 0.55, s), 1, 3, dark.get("surface"))
    D["chart-1"] = _towards(_mk(h, 0.55, s), 1, 3, dark.get("surface"))
    if button == "accent":
        L["primary-ink"] = "#ffffff"
        L["primary"] = _towards(accent, -1, 4.5, L["primary-ink"])
        ph, pl, ps = rgb_to_hls(*to_rgb(L["primary"]))
        L["primary-hover"] = _mk(ph, pl - 0.08, ps)
        D["primary-ink"] = dark.get("app")
        D["primary"] = _towards(_mk(h, 0.6, s), 1, 4.5, D["primary-ink"])
        if is_hex(dark.get("surface")) and contrast(D["primary"], dark["surface"]) < 3:
            D["primary"] = _towards(D["primary"], 1, 3, dark["surface"])
        dh, dl, ds = rgb_to_hls(*to_rgb(D["primary"]))
        D["primary-hover"] = _mk(dh, dl + 0.08, ds)
    return L, D


def load_template(kind, name):
    if kind == "themes":
        name = RENAMED_THEMES.get(name, name)
    for n in (name, name.replace("_", "-"), name.replace("-", "_")):
        f = os.path.join(TEMPLATES_DIR, kind, n + ".rk")
        if os.path.isfile(f):
            try:
                return rkfile.load(f)[0]
            except Exception:
                return None
    return None


def theme_spec(theme):
    """The theme merged with the template it extends (one level) and its colour keys in order (template's, then own)."""
    spec, keys, color = {}, [], {}
    ext = theme.get("extends") or ""
    if isinstance(ext, str) and ext.startswith("rangka/"):
        base = load_template("themes", ext[7:])
        if isinstance(base, dict):
            spec.update(base)
            bc = base.get("color") if isinstance(base.get("color"), dict) else {}
            keys = sorted(bc)
            color.update(bc)
    for k, v in theme.items():
        if k != "color":
            spec[k] = v
    own = theme.get("color") if isinstance(theme.get("color"), dict) else {}
    for k in own:
        color[k] = own[k]
        if k not in keys:
            keys.append(k)
    spec["color"] = color
    return spec, keys


def theme_colours(theme):
    """(light, dark, overrides) for a theme: base tokens, neutral family, accent and button, then colours (dark derived
    when not given) — contract 0067 and decision 12."""
    spec, keys = theme_spec(theme)
    bl, bd = base_tokens()
    light, dark, over = dict(bl), dict(bd), {}

    def put(k, lv, dv, src):
        light[k], dark[k] = lv, dv
        over[k] = {"light": lv, "dark": dv, "dark_derived": False, "from": src}
    button = spec.get("button") if isinstance(spec.get("button"), str) else ""
    fam = NEUTRALS.get(spec.get("neutral")) if isinstance(spec.get("neutral"), str) else None
    if fam:
        for k in sorted(fam[0]):
            if k in BUTTON_TOKENS and button == "accent":
                continue
            put(k, fam[0][k], fam[1][k], "neutral")
    acc = spec.get("accent")
    if is_hex(acc):
        L, D = derive_accent(acc.lower(), button, light, dark)
        for k in sorted(L):
            put(k, L[k], D[k], "accent")
    colors = spec["color"]
    for k in keys:
        v = colors.get(k)
        if isinstance(v, str):
            light[k] = v
        elif isinstance(v, dict) and v.get("light"):
            light[k] = v["light"]
            if v.get("dark"):
                dark[k] = v["dark"]
    for k in keys:
        v = colors.get(k)
        lv = v if isinstance(v, str) else (v or {}).get("light") if isinstance(v, dict) else None
        dv = v.get("dark") if isinstance(v, dict) else None
        if not is_hex(lv):
            continue
        derived = not dv
        if derived:
            dv = derive_dark(k, lv, dark)
            dark[k] = dv
        over[k] = {"light": lv, "dark": dv, "dark_derived": derived}
    return light, dark, over


def check_contrast(rep, p, theme):
    light, dark, over = theme_colours(theme)
    for fg, bg, floor in CONTRAST_PAIRS:
        if fg not in over and bg not in over:
            continue
        tok = fg if fg in over else bg
        for mode, vals in (("light", light), ("dark", dark)):
            a, b = vals.get(fg), vals.get(bg)
            if is_hex(a) and is_hex(b):
                r = contrast(a, b)
                if r < floor:
                    rep.add("error", p, f"color/{tok}", "low_contrast", f"{fg} {a} on {bg} {b} is {r:.2f}:1 in {mode}; needs {floor:g}:1")


# ---- company overlays (<site>/custom/<model>.rk)

def merge_overlay(m, site, name):
    """The model with the fields of <site>/custom/<name>.rk appended (files that do not load are skipped here;
    pass 3 reports them)."""
    if not site:
        return m
    p = rkfile.find(os.path.join(site, "custom"), name)
    if not p:
        return m
    try:
        o, _ = rkfile.load(p)
    except rkfile.RkError:
        return m
    if not isinstance(o, dict) or o.get("model") != name:
        return m
    names = {f.get("name") for f in m.get("fields", []) if isinstance(f, dict)}
    extra = [f for f in o.get("fields", []) if isinstance(f, dict) and "name" in f and f["name"] not in names]
    if not extra:
        return m
    return {**m, "fields": list(m.get("fields", [])) + extra}


def menu_label_keys(man, kind=""):
    """The keys menu_labels may use for a unit: the Indonesian text of each group and sub-menu label of its menu, and
    for a module its title, the group a composed site's menu shows for it (contract 0049)."""
    out = []
    title = man.get("title") if isinstance(man.get("title"), dict) else {}
    if kind == "module" and isinstance(title.get("id"), str) and title["id"]:
        out.append(title["id"])
    for g in man.get("menu", []) if isinstance(man.get("menu"), list) else []:
        g = g if isinstance(g, dict) else {}
        lab = g.get("group") if isinstance(g.get("group"), dict) else {}
        if isinstance(lab.get("id"), str) and lab["id"]:
            out.append(lab["id"])
        for it in g.get("items", []) if isinstance(g.get("items"), list) else []:
            lab = it.get("label") if isinstance(it, dict) and isinstance(it.get("label"), dict) else {}
            if isinstance(lab.get("id"), str) and lab["id"]:
                out.append(lab["id"])
    return out


def check_app_overlays(rep, V, apps, app_overlays):
    """<site>/custom/app.<app>.rk (contract 0049): the company's words for an app's menu groups and sub-menus."""
    for name in sorted(app_overlays):
        p, o = app_overlays[name]
        schema_errors(rep, V, "app-overlay", p, o)
        o = o if isinstance(o, dict) else {}
        if o.get("app") != name:
            rep.add("error", p, "app", "name_mismatch", f'app overlay app "{pystr(o.get("app"))}" must match the file name "app.{name}"')
        if name not in apps or apps[name]["kind"] == "site":
            names = [n for n in apps if apps[n]["kind"] != "site"]
            rep.add("error", p, "app", "unknown_app", f'"{name}" is not an app or module{suggest(name, names)}')
            continue
        man = apps[name]["manifest"] if isinstance(apps[name]["manifest"], dict) else {}
        keys = menu_label_keys(man, apps[name]["kind"])
        ml = o.get("menu_labels") if isinstance(o.get("menu_labels"), dict) else {}
        for k in sorted(ml):
            if k not in keys:
                rep.add("warn", p, f"menu_labels/{k}", "unknown_group", f'"{k}" is not a menu group or sub-menu of {name}{suggest(k, keys)}')


def check_overlays(rep, V, apps, allmodels, overlays):
    for st in sorted(overlays):
        p, o = overlays[st]
        schema_errors(rep, V, "overlay", p, o)
        mn = o.get("model")
        if mn != st:
            rep.add("error", p, "model", "name_mismatch", f'overlay model "{mn}" must match the file name "{st}"')
        if mn not in allmodels:
            rep.add("error", p, "model", "unknown_model", f'"{mn}" is not a model{suggest(mn or "", allmodels)}')
            continue
        app = allmodels[mn][0]
        m = apps[app]["models"][mn][1]  # the app's own model: overlay fields are checked against it
        if "sensitive" in o and m.get("is_child") is True:
            rep.add("error", p, "sensitive", "sensitive_child", "a child model's rows are read with their document: set sensitive on the document model (contract 0123)")
        man = apps[app]["manifest"]
        reqs = set(man.get("requires", {})) | set(man.get("optional", {}))
        if apps[app]["kind"] == "site":  # the company module sees every unit (contract 0016)
            reqs = set(apps)
        visible = {k: v for k, v in allmodels.items() if v[0] == app or v[0] in reqs}
        base = {f["name"]: f for f in m.get("fields", []) if isinstance(f, dict) and "name" in f}
        merged = dict(base)
        for f in o.get("fields", []):
            if isinstance(f, dict) and "name" in f and f["name"] not in merged:
                merged[f["name"]] = f
        known = set(merged) | SYSTEM_FIELDS
        seen = set(base)
        for i, f in enumerate(o.get("fields", [])):
            if not isinstance(f, dict):
                continue
            n = f.get("name")
            if n in seen:
                rep.add("error", p, f"fields/{i}", "duplicate_field", f'"{n}" is already a field of {mn}')
            seen.add(n)
            check_set_once(rep, p, i, f, m.get("is_child") is True)  # an overlay may not unlock what a module may not
            check_on_delete(rep, p, i, f, m)
            check_field_keys(rep, p, f"fields/{i}", ftype_str(f), f, None)
            check_multilink(rep, p, i, f, mn, m, visible)
            for key in ("to", "of"):
                t = f.get(key)
                if t and t not in visible:
                    rep.add("error", p, f"fields/{i}/{key}", "unknown_model", f'"{t}" is not a model in this app or its dependencies{suggest(t, visible)}')
            for pk in f.get("peek", []):
                tm = visible.get(f.get("to"))
                if tm and pk not in {x["name"] for x in tm[2].get("fields", [])} | SYSTEM_FIELDS:
                    rep.add("error", p, f"fields/{i}/peek", "unknown_field", f'"{pk}" is not a field of {f["to"]}')
                elif tm and no_value_type(field_type_in(tm[2], pk)):
                    rep.add("error", p, f"fields/{i}/peek", "no_value_field", no_value_msg(f"{f['to']}.{pk}", field_type_in(tm[2], pk)))
            if f.get("relative_to") and f["relative_to"] not in merged:
                rep.add("error", p, f"fields/{i}/relative_to", "unknown_field", f'"{f["relative_to"]}" is not a field')
            for key in ("default", "compute", "depends_on", "required_if", "read_only_if"):
                if key in f:
                    check_expr(rep, p, f"fields/{i}/{key}", f[key], m, merged, visible)
        checks = o.get("checks") if isinstance(o.get("checks"), dict) else {}
        for fn in sorted(checks):  # contract 0111 §7: checks on the app's fields, only added
            at = f"checks/{fn}"
            if fn not in merged:
                rep.add("error", p, at, "unknown_field", f'"{fn}" is not a field of {mn}{suggest(fn, merged)}')
                continue
            c = checks[fn]
            if not isinstance(c, dict):
                continue
            check_field_keys(rep, p, at, ftype_str(merged[fn]), c, merged[fn])
            for key in ("required_if", "read_only_if"):
                if key in c:
                    check_expr(rep, p, f"{at}/{key}", c[key], m, merged, visible)
        # overrides of the app's field properties (contract 0126): a locked field only gets stricter
        check_overrides(rep, p, mn, o, merged, lambda where, e: check_expr(rep, p, where, e, m, merged, visible))
        for i, r in enumerate(o.get("rules", [])):
            if isinstance(r, dict):
                check_expr(rep, p, f"rules/{i}/check", r.get("check", ""), m, merged, visible)
        appr_names = {a.get("name") for a in m.get("approvals", []) if isinstance(a, dict)}
        app_roles = set().union(*[apps[x]["roles"] for x in [app, *reqs] if x in apps])
        for i, am in enumerate(o.get("approvals", [])):
            if not isinstance(am, dict):
                continue
            on = am.get("on")
            if on in ("submit", "cancel"):
                if not m.get("is_submittable"):
                    rep.add("error", p, f"approvals/{i}/on", "not_submittable", f"approvals on {on} need is_submittable: true")
            elif on not in [ac.get("name") for ac in m.get("actions", [])]:
                rep.add("error", p, f"approvals/{i}/on", "unknown_verb", f'"{on}" is not submit, cancel or an action of this model')
            if am.get("name") in appr_names:
                rep.add("error", p, f"approvals/{i}/name", "duplicate_approval", f'"{am.get("name")}" is declared twice')
            appr_names.add(am.get("name"))
            if "when" in am:
                check_expr(rep, p, f"approvals/{i}/when", am["when"], m, merged, visible)
            for j, r in enumerate(am.get("approvers", [])):
                if r not in app_roles:
                    rep.add("warn", p, f"approvals/{i}/approvers/{j}", "unknown_role", f'role "{r}" has no file in roles/ (it must exist at install)')
        assign_names = {pystr(r.get("name")) for r in (m.get("assign") if isinstance(m.get("assign"), list) else []) if isinstance(r, dict)}
        check_assign_rules(rep, p, o.get("assign") if isinstance(o.get("assign"), list) else [], m.get("is_child") is True, assign_names,
                           lambda where, e: check_expr(rep, p, where, e, m, merged, visible), app_roles)  # contract 0150
        views = m.get("views", {})
        oviews = o.get("views") if isinstance(o.get("views"), dict) else {}
        # add applies after a replacing layout or column list (contract 0015 section 3), so `after` names what is left in it
        # malformed overlays (schema errors) must not crash: wrong shapes count as empty, like the Go validator
        def as_list(v):
            return v if isinstance(v, list) else []

        def as_dict(v):
            return v if isinstance(v, dict) else {}
        layout = as_list(as_dict(oviews.get("form")).get("layout")) or as_list(as_dict(views.get("form")).get("layout"))
        placed = [n for s in layout if isinstance(s, dict)
                  for n in as_list(s.get("fields")) + [x for col in as_list(s.get("columns")) for x in as_list(col)]]
        ocols = as_list(as_dict(oviews.get("list")).get("columns"))
        cols = list(ocols or as_list(as_dict(views.get("list")).get("columns")))
        for view, have in (("form", placed), ("list", cols)):
            for i, ad in enumerate(as_list(as_dict(oviews.get(view)).get("add"))):
                if not isinstance(ad, dict):
                    continue
                fn = ad.get("field")
                if fn not in (merged if view == "form" else known):
                    rep.add("error", p, f"views/{view}/add/{i}", "unknown_field", f'"{fn}" is not a field of {mn}{suggest(fn or "", merged)}')
                elif view == "list" and no_value_type(ftype_str(merged.get(fn))):
                    rep.add("error", p, f"views/{view}/add/{i}", "no_value_field", no_value_msg(fn, ftype_str(merged.get(fn))))
                if ad.get("after") and ad["after"] not in have:
                    rep.add("error", p, f"views/{view}/add/{i}/after", "unknown_field", f'"{ad["after"]}" is not in the {view} view of {mn}')
        check_overlay_options_views(rep, p, mn, o, m, merged, known)
        sub = Report(rep.root)
        sub.at = rep.at
        check_cycles(sub, p, merged)
        for item in sub.items:
            if any(x.startswith("x_") for x in item[4].split(" → ")):
                rep.items.append(item)


# ---- contract 0126: an overlay's overrides of the app's field properties (validate_overrides.go)
OVERRIDE_KEYS = {"required", "hidden", "read_only", "default", "label", "help", "in_list", "personal"}
OVERRIDE_TIGHTENS = {"required", "hidden", "read_only"}  # true is the stricter value
HEADING_OVERRIDE_KEYS = {"label", "help", "hidden"}


def lock_reason(name, fields):
    """Why field name is locked against loosening overrides, "" when it is not (validate_overrides.go LockReason)."""
    f = fields.get(name)
    if not isinstance(f, dict):
        return ""
    if f.get("locked") is True:
        return "locked: true"
    if sensitive_field(f):
        return "a stock field" if f.get("stock") is True else "a money field"
    for mn in sorted(fields):
        mf = fields[mn]
        if not isinstance(mf, dict) or mf.get("type") != "money":
            continue
        cf = mf.get("currency_field")
        if isinstance(cf, str) and cf == name:
            return f"the currency of money field {mn}"
        rf = mf.get("rate_field") if isinstance(mf.get("rate_field"), str) else ""
        if (rf or "rate") == name:
            return f"the rate of money field {mn}"
    return ""


def override_loosens(k, x, f):
    """validate_overrides.go OverrideLoosens: a default, or false where the app's field has true."""
    if k == "default":
        return True
    return k in OVERRIDE_TIGHTENS and x is False and f.get(k) is True


def check_overrides(rep, p, mn, o, merged, exprs):
    """Contract 0126 section 4 (validate_overrides.go overlayOverrides)."""
    overrides = o.get("overrides") if isinstance(o.get("overrides"), dict) else {}
    labels = o.get("labels") if isinstance(o.get("labels"), dict) else {}
    for fn in sorted(overrides):
        at = f"overrides/{fn}"
        if fn not in merged:
            rep.add("error", p, at, "unknown_field", f'"{fn}" is not a field of {mn}{suggest(fn, merged)}')
            continue
        c = overrides[fn]
        if not isinstance(c, dict):
            continue
        f = merged[fn]
        typ = ftype_str(f)
        lock = lock_reason(fn, merged)
        for k in sorted(c):
            if k not in OVERRIDE_KEYS:
                continue  # a schema error
            x = c[k]
            if typ == "heading" and k not in HEADING_OVERRIDE_KEYS:
                rep.add("error", p, f"{at}/{k}", "heading_key", f'a heading takes only label, help and hidden in an override; "{k}" has no meaning on it (contract 0126)')
            elif typ == "password" and k in ("default", "in_list"):
                rep.add("error", p, f"{at}/{k}", "password_key", f"a password field holds a hash nobody reads back, so it cannot take {k} (contract 0111)")
            elif k == "personal" and x is not True:
                pass  # the schema allows only true; a site loaded despite it still never drops personal (contract 0128 x 0126)
            elif k == "personal" and typ not in PERSONAL_TYPES:
                rep.add("error", p, f"{at}/{k}", "personal_type", f"personal on a {typ} field: mark the fields that hold the person's own data (data, text, phone, email, a file, ...); a table's rows are marked on the child model's fields (contract 0128)")
            elif k == "personal" and overridden_required(f, c) and typ not in PERSONAL_REQUIRED_TYPES:
                rep.add("error", p, f"{at}/{k}", "personal_required", f"a required personal field must be data, text, email, markdown or richtext: an erasure replaces its value with a marker; this one is {typ} (contract 0128)")
            elif k == "required" and x is True and (f.get("personal") is True or c.get("personal") is True) and typ in PERSONAL_TYPES and typ not in PERSONAL_REQUIRED_TYPES:
                rep.add("error", p, f"{at}/{k}", "personal_required", f"a required personal field must be data, text, email, markdown or richtext: an erasure replaces its value with a marker; this one is {typ} (contract 0128)")
            elif k == "default" and f.get("compute") is not None:
                rep.add("error", p, f"{at}/{k}", "override_key", f"{fn} is computed: its value comes from its formula, so it takes no default (contract 0126)")
            elif lock and override_loosens(k, x, f):
                what = "set a default" if k == "default" else f"turn {k} off"
                rep.add("error", p, f"{at}/{k}", "field_locked", f"{fn} is locked ({lock}): an overlay may only make it stricter, so it cannot {what} (contract 0126)")
            elif k == "label" and labels.get(fn) is not None:
                rep.add("error", p, f"{at}/{k}", "override_conflict", f"labels/{fn} already gives {fn} the company's word; set it in one place (contract 0126)")
            elif k == "required" and x is True and f.get("on_delete") == "set_null":
                rep.add("error", p, f"{at}/{k}", "on_delete_required", f"{fn} empties itself when the linked record is deleted (on_delete: set_null), so it cannot be required (contract 0106)")
            elif k == "default":
                exprs(f"{at}/{k}", x)


def overridden_required(f, c):
    """Whether field f is required once the overrides c apply (validate_overrides.go overriddenRequired)."""
    r = c.get("required")
    if isinstance(r, bool):
        return r
    return f.get("required") is True


def check_overlay_options_views(rep, p, mn, o, m, merged, known):
    """Contract 0015 section 3: options for select fields, a replacing form layout and list columns, the kanban order."""
    added = {}  # select field -> option values the overlay adds
    opts = o.get("options")
    opts = opts if isinstance(opts, dict) else {}
    for fn in sorted(opts):
        at = f"options/{fn}"
        f = merged.get(fn)
        if f is None:
            rep.add("error", p, at, "unknown_field", f'"{fn}" is not a field of {mn}{suggest(fn, merged)}')
            continue
        if f.get("type") != "select":
            rep.add("error", p, at, "not_select", f'"{fn}" is {f.get("type")}; options only apply to select fields')
            continue
        have = {x.get("value") for x in f.get("options", []) if isinstance(x, dict)}
        for i, ov in enumerate(opts[fn] if isinstance(opts[fn], list) else []):
            val = ov.get("value") if isinstance(ov, dict) else None
            if val in have:
                rep.add("error", p, f"{at}/{i}/value", "bad_option", f'"{val}" is already an option of {fn}')
                continue
            have.add(val)
            added.setdefault(fn, []).append(val)
    labels = o.get("labels") if isinstance(o.get("labels"), dict) else {}
    for fn in sorted(labels):  # contract 0049 §5: the company's word for a field of the model
        if fn not in merged:
            rep.add("error", p, f"labels/{fn}", "unknown_field", f'"{fn}" is not a field of {mn}{suggest(fn, merged)}')
    ov = o.get("views") if isinstance(o.get("views"), dict) else {}
    form = ov.get("form") if isinstance(ov.get("form"), dict) else {}
    for si, sec in enumerate(form.get("layout", [])):
        if not isinstance(sec, dict):
            continue
        places = [(f"views/form/layout/{si}/fields/{j}", n) for j, n in enumerate(sec.get("fields", []))]
        for ci, col in enumerate(sec.get("columns", [])):
            places += [(f"views/form/layout/{si}/columns/{ci}/{j}", n) for j, n in enumerate(col)]
        for at, n in places:
            if not isinstance(n, str) or n not in merged:
                rep.add("error", p, at, "unknown_field", f'"{n}" is not a field of {mn}{suggest(n if isinstance(n, str) else "", merged)}')
    lst = ov.get("list") if isinstance(ov.get("list"), dict) else {}
    for i, c in enumerate(lst.get("columns", [])):
        if not isinstance(c, str) or c not in known:
            rep.add("error", p, f"views/list/columns/{i}", "unknown_field", f'"{c}" is not a field of {mn}{suggest(c if isinstance(c, str) else "", merged)}')
        elif no_value_type(ftype_str(merged.get(c))):
            rep.add("error", p, f"views/list/columns/{i}", "no_value_field", no_value_msg(c, ftype_str(merged.get(c))))
    kcols = (ov.get("kanban") or {}).get("columns", []) if isinstance(ov.get("kanban"), dict) else []
    if not kcols:
        return
    kb = (m.get("views") or {}).get("kanban")
    if not isinstance(kb, dict):
        rep.add("error", p, "views/kanban/columns", "no_kanban", f"{mn} has no kanban view")
        return
    gb = kb.get("group_by")
    valid = {x.get("value") for x in (merged.get(gb) or {}).get("options", []) if isinstance(x, dict)} | set(added.get(gb, []))
    for i, c in enumerate(kcols):
        if c not in valid:
            rep.add("error", p, f"views/kanban/columns/{i}", "bad_option", f'"{c}" is not an option of {gb}')


def load_prints(rep, prints, app, root):
    """Print formats (contract 0008 §1) in <root>/print: app is "" for the site's."""
    for st, p in rkfile.listdir(os.path.join(root, "print")):
        d = rep.load(p)
        if d is not None:
            prints.append((app, root, st, p, d))


def load_processes(rep, processes, app, root):
    """Processes (contract 0014 §1) in <root>/processes: app is "" for the site's."""
    for st, p in rkfile.listdir(os.path.join(root, "processes")):
        d = rep.load(p)
        if d is not None:
            processes.append((app, st, p, d))


def check_processes(rep, V, allmodels, only, processes):
    """Process files (contract 0014 §8). A stage may name any model of any loaded unit, installed or not."""
    for app, stem, p, d in processes:
        if only and app and app not in only:
            continue
        schema_errors(rep, V, "process", p, d)
        raw = d if isinstance(d, dict) else {}
        if not isinstance(raw.get("name"), str) or raw["name"] != stem:
            rep.add("error", p, "name", "process_name_mismatch", f'process name "{raw.get("name")}" must match the file name "{stem}"')
        stages = raw["stages"] if isinstance(raw.get("stages"), list) else []
        seen = set()
        for i, st in enumerate(stages):
            sm = st if isinstance(st, dict) else {}
            at = f"stages/{i}"
            if "name" in sm:
                n = sm["name"]
                if isinstance(n, str) and n in seen:
                    rep.add("error", p, f"{at}/name", "process_duplicate_stage", f'stage "{n}" is declared twice')
                if isinstance(n, str):
                    seen.add(n)
            model = sm["model"] if isinstance(sm.get("model"), str) else ""
            known = model in allmodels
            if "model" in sm and not known:
                rep.add("error", p, f"{at}/model", "process_unknown_model", f'"{model}" is not a model{suggest(model, allmodels)}')
            models = sm["models"] if isinstance(sm.get("models"), list) else []
            for j, mn in enumerate(x for x in models if isinstance(x, str)):
                if mn not in allmodels:
                    rep.add("error", p, f"{at}/models/{j}", "process_unknown_model", f'"{mn}" is not a model{suggest(mn, allmodels)}')
            if "when" in sm and known:
                sub = Report(rep.root)
                m = allmodels[model][2]
                fields = {f["name"]: f for f in m.get("fields", []) if "name" in f}
                if isinstance(sm["when"], str):
                    check_expr(sub, p, f"{at}/when", sm["when"], m, fields, allmodels)
                if sub.items:
                    rep.add("error", p, f"{at}/when", "process_when", sub.items[0][4])
        starter = raw["starter"] if isinstance(raw.get("starter"), dict) else {}
        for mn in sorted(starter):
            check_starter(rep, p, f"starter/{mn}", starter[mn], mn, allmodels[mn][2] if mn in allmodels else None, allmodels)


STARTER_TYPES = {"data", "small_text", "text"}


def check_starter(rep, p, at, rows, model, m, allmodels):
    """A process's starter rows of one model (contract 0076 §4), as processStarter in the kernel: the model exists and
    is master data (not submittable), and each key is a plain text field of it that is not computed, read-only or
    hidden from a role. m is None when the model is not known."""
    if m is None:
        rep.add("error", p, at, "process_starter_model", f'"{model}" is not a model{suggest(model, sorted(allmodels))}')
        return
    if m.get("is_submittable") is True:
        rep.add("error", p, at, "process_starter_document", f'"{model}" is a document; starter holds master data only')
        return
    fields = {f["name"]: f for f in m.get("fields", []) if isinstance(f, dict) and isinstance(f.get("name"), str)}
    for i, r in enumerate(rows if isinstance(rows, list) else []):
        for k in sorted(r.keys() if isinstance(r, dict) else []):
            where = f"{at}/{i}/{k}"
            f = fields.get(k)
            if f is None:
                rep.add("error", p, where, "process_starter_field", f'"{k}" is not a field of {model}{suggest(k, sorted(fields))}')
                continue
            hidden = f.get("hidden_for")
            if (f.get("type") not in STARTER_TYPES or f.get("compute") is not None or f.get("read_only") is True
                    or (isinstance(hidden, list) and len(hidden) > 0)):
                rep.add("error", p, where, "process_starter_field",
                        f'field "{k}" of {model} cannot come from the interview: plain text fields only, not computed, read-only or hidden from a role')


SCREEN_TYPES = ["counter", "queue", "roll", "route", "handover", "clock", "entry"]
OFFLINE_TYPES = {"counter", "roll", "route", "clock", "entry"}

PORTAL_TYPES = ["document", "documents", "catalogue", "booking", "intake", "order_page", "page"]
PORTAL_BUILT = {"document", "order_page", "catalogue", "intake", "booking", "page"}
PORTAL_SLOT_ORDER = ["customer", "amount", "due", "fields", "print", "payment", "anchor", "menu", "guest", "note", "status", "options",
                     "requests", "estimate", "session", "index", "visitor", "fulfilment", "receipt", "intro", "prefill", "thanks",
                     "daily_max", "service", "resource", "slots", "closed", "cancel_before", "lifetime_days", "lines", "attachments", "consent", "notify",
                     "home", "nav", "seo", "blocks", "blog"]
PORTAL_SLOTS = {
    "document": {"customer", "amount", "due", "fields", "print", "payment", "lines", "lifetime_days"},
    "order_page": {"anchor", "menu", "lines", "guest", "note", "status", "options", "requests", "estimate", "session", "visitor", "lifetime_days"},
    "catalogue": {"index", "anchor", "menu", "lines", "options", "visitor", "fulfilment", "note", "status", "estimate", "receipt"},
    "intake": {"anchor", "visitor", "fields", "prefill", "intro", "thanks", "daily_max", "attachments", "consent", "notify"},
    "booking": {"anchor", "visitor", "note", "status", "receipt", "daily_max", "service", "resource", "slots", "closed", "cancel_before", "consent", "notify"},
    "page": {"home", "nav", "seo", "blocks", "blog"},   # contract 0158 §1
}
PORTAL_NEED = {"document": [], "order_page": ["anchor", "menu", "lines", "status"], "catalogue": ["menu", "lines", "status", "visitor"],
               "intake": ["fields", "thanks"], "booking": ["slots", "status", "visitor"], "page": ["blocks"]}
PORTAL_WEEKDAYS = ["mon", "tue", "wed", "thu", "fri", "sat", "sun"]
PORTAL_LINES = {"document": (["columns"], ["item", "qty", "note", "key", "later"]), "order_page": (["item", "qty"], ["columns"]),
                "catalogue": (["item", "qty"], ["columns", "later"])}
PORTAL_TEXT = {"data", "text", "small_text"}
PORTAL_REFUSED = {"attach", "image", "json", "signature", "geo", "dynamic_link", "table", "password", "richtext", "heading"}
PORTAL_NUMERIC = {"currency", "int", "float", "percent", "rating"}
PORTAL_VISITOR_TYPES = PORTAL_TEXT | {"phone", "email"}
PORTAL_INTAKE_REFUSED = {"link", "multilink", "multiselect", "daterange", "money", "markdown", "barcode"}   # with PORTAL_REFUSED: the types a visitor cannot fill (contract 0109 §4)


def load_portals(rep, portals, app, root):
    """Portal pages (contract 0073 §1) in <root>/portal of a module."""
    for st, p in rkfile.listdir(os.path.join(root, "portal")):
        d = rep.load(p)
        if d is not None:
            portals.append((app, st, p, d))


def check_portals(rep, V, apps, allmodels, only, portals, prints=(), site=None):
    """Portal page files (contract 0073 "Validation"). The first unit that ships a name keeps it."""
    roles = {"owner"}.union(*[a["roles"] for a in apps.values()])
    pages = web_pages(portals)
    first, unit_type = {}, {}
    for app, stem, p, d in portals:
        dup = False
        if app != "":   # the site is never a second unit: its page replaces (contract 0129 §1)
            dup = stem in first
            if not dup:
                first[stem] = app
                unit_type[stem] = d.get("type") if isinstance(d, dict) and isinstance(d.get("type"), str) else ""
        if only and app not in only:
            continue
        if dup:
            rep.add("error", p, "(root)", "duplicate_portal", f'portal page "{stem}" is already shipped by {first[stem]}; page names are unique per site')
            continue
        if app == "":
            t = d.get("type") if isinstance(d, dict) else None
            if isinstance(t, str) and t not in ("intake", "page"):   # a form (contract 0129 §1) or a web page (contract 0158 §1)
                rep.add("error", p, "type", "portal_site_type", f'a site portal page must be an intake or web page, not {t}; catalogues and order pages come with a module')
                continue
            if stem in unit_type and t == "page" and unit_type[stem] != "page":
                rep.add("error", p, "(root)", "portal_site_type", f'site page "{stem}" replaces {first[stem]}\'s {unit_type[stem]} page; a site web page may only replace a web page')
                continue
            if stem in unit_type and t != "page" and unit_type[stem] != "intake":
                rep.add("error", p, "(root)", "portal_site_type", f'site page "{stem}" replaces {first[stem]}\'s {unit_type[stem]} page; a site page may only replace an intake page')
                continue
        check_portal(rep, V, allmodels, roles, p, d, prints, site, pages)
    check_web_homes(rep, portals, only)   # contract 0158 §1


def portal_field(rep, p, where, m, x):
    """One field a portal page shows (contract 0073 §2); returns the field when it exists."""
    if not isinstance(x, str):
        return None
    fields = fields_of({"fields": with_twins([f for f in m.get("fields", []) if isinstance(f, dict)])})
    f = fields.get(x)
    if f is None:
        rep.add("error", p, where, "portal_unknown_field", f'"{x}" is not a field of {m.get("name")}')
        return None
    def hidden_for(g):  # a masked field (mask_for, contract 0143) is limited by role like a hidden one
        if not isinstance(g, dict):
            return False
        return any(isinstance(g.get(k), list) and any(isinstance(r, str) for r in g.get(k)) for k in ("hidden_for", "mask_for"))
    base = fields.get(f["money_of"]) if isinstance(f.get("money_of"), str) else None   # an IDR twin follows its money field
    if hidden_for(f) or hidden_for(base) or f.get("hidden") is True:
        rep.add("error", p, where, "portal_field_hidden", f'"{x}" of {m.get("name")} is hidden in the app; a portal page never shows it')
    t = f.get("type") if isinstance(f.get("type"), str) else ""
    if t in PORTAL_REFUSED:
        rep.add("error", p, where, "portal_field_type", f'"{x}" is a {t} field; a portal page does not show {t} fields')
    return f


def portal_print_anchored(pd):
    """Every related list of a print format is matched on the document's name (contract 0073 §2)."""
    rel = pd.get("related") if isinstance(pd.get("related"), dict) else {}
    for r in rel.values():
        match = r.get("match") if isinstance(r, dict) and isinstance(r.get("match"), dict) else {}
        if "name" not in match.values():
            return False
    return True


def check_portal(rep, V, allmodels, roles, p, d, prints, site=None, pages=None):
    schema_errors(rep, V, "portal", p, d)
    raw = d if isinstance(d, dict) else {}
    t = raw.get("type")
    if isinstance(t, str) and t not in PORTAL_BUILT and t in PORTAL_TYPES:
        rep.add("error", p, "type", "portal_type_unbuilt", f'page type "{t}" is reserved and not built yet; use document')
    for slot in ("share", "notify"):
        if slot == "notify" and "notify" not in PORTAL_SLOTS[t if isinstance(t, str) and t in PORTAL_SLOTS else "document"]:
            continue   # reported as portal_slot_unused
        for i, r in enumerate(raw.get(slot) if isinstance(raw.get(slot), list) else []):
            if isinstance(r, str) and r not in roles:
                rep.add("error", p, f"{slot}/{i}", "portal_unknown_role", f'role "{r}" is not a role of any module or app{suggest(r, roles)}')
    if t == "page":   # a web page has no model (contract 0158 §1)
        ok = portal_slots(rep, p, raw)
        if "model" in raw:
            rep.add("error", p, "model", "portal_slot_unused", '"model" is not a slot of page pages')
        if ok:
            check_web_page(rep, p, raw, pages or {})
        return
    mn = raw.get("model") if isinstance(raw.get("model"), str) else ""
    if isinstance(raw.get("model"), str) and mn not in allmodels:
        rep.add("error", p, "model", "portal_unknown_model", f'"{mn}" is not a model{suggest(mn, allmodels)}')
    slots_ok = portal_slots(rep, p, raw)
    if not slots_ok or mn not in allmodels:
        return
    m = allmodels[mn][2]
    ftype = lambda f: f.get("type") if isinstance(f.get("type"), str) else ""
    if raw.get("type") in ("order_page", "catalogue"):
        check_order_page(rep, p, raw, m, allmodels)
        return
    if raw.get("type") == "intake":
        check_intake(rep, p, raw, m, allmodels, overlay_personal(site, mn))
        return
    if raw.get("type") == "booking":
        check_booking(rep, p, raw, m, allmodels, overlay_personal(site, mn))
        return
    f = portal_field(rep, p, "customer", m, raw.get("customer"))
    if f is not None and ftype(f) != "link":
        rep.add("error", p, "customer", "portal_field_type", f'customer "{f["name"]}" must be a link field, not {ftype(f)}')
    f = portal_field(rep, p, "amount", m, raw.get("amount"))
    if f is not None and ftype(f) not in PORTAL_NUMERIC:
        rep.add("error", p, "amount", "portal_field_type", f'amount "{f["name"]}" must be a number field, not {ftype(f)}')
    f = portal_field(rep, p, "due", m, raw.get("due"))
    if f is not None and ftype(f) not in ("date", "datetime"):
        rep.add("error", p, "due", "portal_field_type", f'due "{f["name"]}" must be a date field, not {ftype(f)}')
    for i, x in enumerate(raw.get("fields") if isinstance(raw.get("fields"), list) else []):
        if not isinstance(x, str):
            rep.add("error", p, f"fields/{i}", "portal_field_type", "fields of a document page are field names")
            continue
        portal_field(rep, p, f"fields/{i}", m, x)
    lines = raw.get("lines") if isinstance(raw.get("lines"), dict) else None
    if lines is not None and isinstance(lines.get("field"), str):
        fn = lines["field"]
        f = fields_of(m).get(fn)
        if f is None:
            rep.add("error", p, "lines/field", "portal_unknown_field", f'"{fn}" is not a field of {mn}')
        elif ftype(f) != "table":
            rep.add("error", p, "lines/field", "portal_field_type", f'lines "{fn}" must be a table field, not {ftype(f)}')
        elif f.get("of") in allmodels:
            cm = allmodels[f["of"]][2]
            for i, x in enumerate(lines.get("columns") if isinstance(lines.get("columns"), list) else []):
                portal_field(rep, p, f"lines/columns/{i}", cm, x)
    if isinstance(raw.get("print"), str):
        pn = raw["print"]
        if not any(st == pn and isinstance(pd, dict) and pd.get("model") == mn for _a, _r, st, _p, pd in prints):
            rep.add("error", p, "print", "portal_print_model", f'"{pn}" is not a print format of {mn}')
        for _a, _r, st, _p, pd in prints:
            if st == pn and isinstance(pd, dict) and pd.get("model") == mn and not portal_print_anchored(pd):
                rep.add("error", p, "print", "portal_print_related", f'print "{pn}" has a related list not matched on the document name; a portal page cannot show it')
                break
    pay = raw.get("payment") if isinstance(raw.get("payment"), dict) else None
    if pay is None:
        return
    pmn = pay.get("model") if isinstance(pay.get("model"), str) else ""
    if pmn not in allmodels:
        if isinstance(pay.get("model"), str):
            rep.add("error", p, "payment/model", "portal_unknown_model", f'"{pmn}" is not a model{suggest(pmn, allmodels)}')
        return
    pm = allmodels[pmn][2]
    f = portal_field(rep, p, "payment/link", pm, pay.get("link"))
    if f is not None and (ftype(f) != "link" or f.get("to") != mn):
        rep.add("error", p, "payment/link", "portal_field_type", f'payment link "{f["name"]}" must be a link to {mn}')
    for i, x in enumerate(pay.get("fields") if isinstance(pay.get("fields"), list) else []):
        portal_field(rep, p, f"payment/fields/{i}", pm, x)
    f = portal_field(rep, p, "payment/qris", pm, pay.get("qris"))
    if f is not None and ftype(f) not in ("text", "data"):
        rep.add("error", p, "payment/qris", "portal_field_type", f'qris "{f["name"]}" must be a text field, not {ftype(f)}')
    for i, x in enumerate(pay.get("qris_label") if isinstance(pay.get("qris_label"), list) else []):
        portal_field(rep, p, f"payment/qris_label/{i}", pm, x)


def portal_slots(rep, p, raw):
    """The slots of a page's type and none of another (contract 0073 §1, §9, 0109 §1); the document lifetime cap."""
    t = raw.get("type")
    if not isinstance(t, str):
        return False
    key = t if t in PORTAL_SLOTS else "document"   # a reserved type is held to the document rules until it is built
    allowed, need = PORTAL_SLOTS[key], PORTAL_NEED[key]
    lines = raw.get("lines") if isinstance(raw.get("lines"), dict) else None
    if key == "document":
        n = raw.get("lifetime_days")
        if isinstance(n, int) and not isinstance(n, bool) and n > 90:
            rep.add("error", p, "lifetime_days", "schema", "a document link lives at most 90 days")
    ok = True
    for k in PORTAL_SLOT_ORDER:
        if k in raw and k not in allowed:
            rep.add("error", p, k, "portal_slot_unused", f'"{k}" is not a slot of {t} pages')
    for k in need:
        if k not in raw:
            rep.add("error", p, "(root)", "portal_slot_missing", f'{t} pages need "{k}"')
            ok = False
    if lines is not None and key in PORTAL_LINES:
        line_need, line_unused = PORTAL_LINES[key]
        for k in line_unused:
            if k in lines:
                rep.add("error", p, "lines/" + k, "portal_slot_unused", f'"lines.{k}" is not a slot of {t} pages')
        for k in line_need:
            if k not in lines:
                rep.add("error", p, "lines", "portal_slot_missing", f'{t} pages need "lines.{k}"')
                ok = False
    anchor = raw.get("anchor") if isinstance(raw.get("anchor"), dict) else None
    if anchor is not None and "anchor" in allowed:
        for k in ("model", "field"):
            if k not in anchor:
                rep.add("error", p, "anchor", "portal_slot_missing", f'{t} pages need "anchor.{k}"')
                ok = False
        if t in ("catalogue", "intake", "booking") and "title" not in anchor:
            rep.add("error", p, "anchor", "portal_slot_missing", f'{t} pages need "anchor.title"')
    visitor = raw.get("visitor") if isinstance(raw.get("visitor"), dict) else {}
    if "guest" in raw and "guest" in allowed and "name" in visitor:
        rep.add("error", p, "guest", "portal_slot_conflict", '"guest" and "visitor.name" both name the visitor; keep one')
    return ok


def portal_anchor(rep, p, raw, m, allmodels, type_err):
    """The anchor record of a page (order_page, catalogue, intake); returns the anchor model name."""
    ftype = lambda f: f.get("type") if isinstance(f.get("type"), str) else ""
    sget = lambda d, k: d.get(k) if isinstance(d, dict) and isinstance(d.get(k), str) else ""
    anchor = raw.get("anchor") if isinstance(raw.get("anchor"), dict) else {}
    amn = sget(anchor, "model")
    if amn not in allmodels:
        rep.add("error", p, "anchor/model", "portal_unknown_model", f'"{amn}" is not a model{suggest(amn, allmodels)}')
    else:
        f = portal_field(rep, p, "anchor/field", m, sget(anchor, "field") or None)
        if f is not None and (ftype(f) != "link" or f.get("to") != amn):
            type_err("anchor/field", f["name"], "a link to " + amn, ftype(f))
        if sget(anchor, "title"):
            f = portal_field(rep, p, "anchor/title", allmodels[amn][2], sget(anchor, "title"))
            if f is not None and ftype(f) not in PORTAL_TEXT:
                type_err("anchor/title", f["name"], "a text field", ftype(f))
    return amn


def check_menu_extras(rep, p, raw, allmodels, type_err):
    """menu.description of a catalogue: a text field of the menu model."""
    menu = raw.get("menu") if isinstance(raw.get("menu"), dict) else {}
    mm = allmodels.get(menu.get("model")) if isinstance(menu.get("model"), str) else None
    if mm is not None and isinstance(menu.get("description"), str):
        f = portal_field(rep, p, "menu/description", mm[2], menu["description"])
        t = f.get("type") if f is not None and isinstance(f.get("type"), str) else ""
        if f is not None and t not in PORTAL_TEXT:
            type_err("menu/description", f["name"], "a text field", t)


def check_visitor(rep, p, raw, m, type_err):
    """visitor.name, phone, email: text or phone fields of the page's model (contract 0109 §1)."""
    visitor = raw.get("visitor") if isinstance(raw.get("visitor"), dict) else {}
    for k in ("name", "phone", "email"):
        v = visitor.get(k)
        if not isinstance(v, dict):
            continue
        f = portal_field(rep, p, f"visitor/{k}/field", m, v.get("field"))
        t = f.get("type") if f is not None and isinstance(f.get("type"), str) else ""
        if f is not None and t not in PORTAL_VISITOR_TYPES:
            type_err(f"visitor/{k}", f["name"], "a text or phone field", t)


def check_catalogue(rep, p, raw, m, type_err):
    """visitor.phone, fulfilment and receipt of a catalogue (contract 0109 §1)."""
    ftype = lambda f: f.get("type") if isinstance(f.get("type"), str) else ""
    visitor = raw.get("visitor") if isinstance(raw.get("visitor"), dict) else {}
    ph = visitor.get("phone")
    if not (isinstance(ph, dict) and ph.get("required") is True):
        rep.add("error", p, "visitor", "portal_visitor_contact",
                "catalogue pages need a required visitor.phone: an order is fulfilled away from the counter")
    fu = raw.get("fulfilment") if isinstance(raw.get("fulfilment"), dict) else None
    if fu is not None:
        values = [v for v in (fu.get("values") if isinstance(fu.get("values"), list) else []) if isinstance(v, str)]
        f = portal_field(rep, p, "fulfilment/field", m, fu.get("field"))
        if f is not None:
            if ftype(f) != "select":
                type_err("fulfilment/field", f["name"], "a select field", ftype(f))
            else:
                opts = {o.get("value") if isinstance(o, dict) else o for o in (f.get("options") or [])}
                for i, v in enumerate(fu.get("values") if isinstance(fu.get("values"), list) else []):
                    if v not in opts:
                        rep.add("error", p, f"fulfilment/values/{i}", "portal_unknown_field", f'"{v}" is not an option of {m.get("name")}.{f["name"]}')
        ad = fu.get("address") if isinstance(fu.get("address"), dict) else None
        if ad is not None:
            f = portal_field(rep, p, "fulfilment/address/field", m, ad.get("field"))
            if f is not None and ftype(f) not in PORTAL_TEXT:
                type_err("fulfilment/address/field", f["name"], "a text field", ftype(f))
            w = ad.get("when")
            if isinstance(w, str) and w not in values:
                rep.add("error", p, "fulfilment/address/when", "portal_unknown_field", f'"{w}" is not one of fulfilment.values')
    for i, x in enumerate(raw.get("receipt") if isinstance(raw.get("receipt"), list) else []):
        portal_field(rep, p, f"receipt/{i}", m, x)


def check_intake(rep, p, raw, m, allmodels, also_personal=()):
    """An intake page (contract 0109 §1): anchor, visitor, the fields a visitor fills and prefill."""
    ftype = lambda f: f.get("type") if isinstance(f.get("type"), str) else ""
    def type_err(where, name, want, got):
        rep.add("error", p, where, "portal_field_type", f'{where} "{name}" must be {want}, not {got}')
    if "anchor" in raw:
        portal_anchor(rep, p, raw, m, allmodels, type_err)
    check_visitor(rep, p, raw, m, type_err)
    names = set()
    for i, x in enumerate(raw.get("fields") if isinstance(raw.get("fields"), list) else []):
        if not isinstance(x, dict):
            rep.add("error", p, f"fields/{i}", "portal_field_type", "fields of an intake page are {field, required}")
            continue
        if isinstance(x.get("field"), str):
            names.add(x["field"])
        f = portal_field(rep, p, f"fields/{i}/field", m, x.get("field"))
        if f is not None and ftype(f) in PORTAL_INTAKE_REFUSED:
            type_err(f"fields/{i}/field", f["name"], "a field that does not name records", ftype(f))
    for i, x in enumerate(raw.get("prefill") if isinstance(raw.get("prefill"), list) else []):
        if isinstance(x, str) and x not in names:
            rep.add("error", p, f"prefill/{i}", "portal_prefill_field", f'"{x}" is not one of the page\'s fields')
    if "consent" not in raw:
        personal = intake_personal(raw, m, also_personal)
        if personal:
            rep.add("warning", p, "(root)", "portal_personal_consent", f'the page writes personal fields ({", ".join(personal)}); declare consent so the visitor agrees before sending')


def overlay_personal(site, name):
    """The fields <site>/custom/<name>.rk overrides to personal: true (contract 0126 §1), which the kernel's merge marks
    personal. Mirrors overlayPersonal in validate_portal.go."""
    if not site:
        return set()
    p = rkfile.find(os.path.join(site, "custom"), name)
    if not p:
        return set()
    try:
        o, _ = rkfile.load(p)
    except rkfile.RkError:
        return set()
    if not isinstance(o, dict) or o.get("model") != name or not isinstance(o.get("overrides"), dict):
        return set()
    return {k for k, x in o["overrides"].items() if isinstance(x, dict) and x.get("personal") is True}


def intake_personal(raw, m, also_personal=()):
    """The personal fields (contract 0128 §1) an intake or booking page writes, visitor keys first, each once (contract 0129 §3);
    also_personal are fields an overlay's overrides make personal (contract 0126)."""
    names = []
    vis = raw.get("visitor") if isinstance(raw.get("visitor"), dict) else {}
    for k in ("name", "phone", "email"):
        e = vis.get(k) if isinstance(vis.get(k), dict) else {}
        if isinstance(e.get("field"), str):
            names.append(e["field"])
    for x in raw.get("fields") if isinstance(raw.get("fields"), list) else []:
        if isinstance(x, dict) and isinstance(x.get("field"), str):
            names.append(x["field"])
    if raw.get("type") == "booking" and isinstance(raw.get("note"), str):  # a booking's note (contract 0130 §1)
        names.append(raw["note"])
    fields = fields_of({"fields": with_twins([f for f in m.get("fields", []) if isinstance(f, dict)])})
    out = []
    for n in names:
        f = fields.get(n)
        if f is not None and (f.get("personal") is True or n in also_personal) and not isinstance(f.get("money_of"), str) and n not in out:
            out.append(n)
    return out


def portal_window(s):
    """A window "HH:MM-HH:MM" in minutes (24:00 allowed as an end), or None: ParsePortalWindow in portal_booking.go."""
    def clock(x, end):
        if not isinstance(x, str) or len(x) != 5 or x[2] != ":" or not (x[:2].isdigit() and x[3:].isdigit()) or not x.isascii():
            return None
        h, mi = int(x[:2]), int(x[3:])
        if mi > 59:
            return None
        if h == 24 and mi == 0 and end:
            return 1440
        return None if h > 23 else h * 60 + mi
    if not isinstance(s, str) or "-" not in s:
        return None
    a, b = s.split("-", 1)
    start, stop = clock(a, False), clock(b, True)
    if start is None or stop is None or stop <= start:
        return None
    return (start, stop)


def check_booking(rep, p, raw, m, allmodels, also_personal=()):
    """A booking page (contract 0130 §1): bookingPage in validate_portal_booking.go, the same checks in the same order."""
    ftype = lambda f: f.get("type") if isinstance(f.get("type"), str) else ""
    def type_err(where, name, want, got):
        rep.add("error", p, where, "portal_field_type", f'{where} "{name}" must be {want}, not {got}')
    def model(where, x):
        if not isinstance(x, str):
            return None
        if x in allmodels:
            return allmodels[x][2]
        rep.add("error", p, where, "portal_unknown_model", f'"{x}" is not a model{suggest(x, allmodels)}')
        return None
    amn = portal_anchor(rep, p, raw, m, allmodels, type_err) if "anchor" in raw else ""
    for slot in ("service", "resource"):
        e = raw.get(slot) if isinstance(raw.get(slot), dict) else None
        if e is None:
            continue
        sm = model(slot + "/model", e.get("model"))
        if sm is None:
            continue
        smn = sm.get("name")
        f = portal_field(rep, p, slot + "/field", m, e.get("field"))
        if f is not None and (ftype(f) != "link" or f.get("to") != smn):
            type_err(slot + "/field", f["name"], "a link to " + str(smn), ftype(f))
        f = portal_field(rep, p, slot + "/title", sm, e.get("title"))
        if f is not None and ftype(f) not in PORTAL_TEXT:
            type_err(slot + "/title", f["name"], "a text field", ftype(f))
        if slot == "service":
            f = portal_field(rep, p, "service/duration", sm, e.get("duration"))
            if f is not None and ftype(f) != "int":
                type_err("service/duration", f["name"], "an int field (minutes)", ftype(f))
            f = portal_field(rep, p, "service/price", sm, e.get("price"))
            if f is not None and ftype(f) not in PORTAL_NUMERIC:
                type_err("service/price", f["name"], "a number field", ftype(f))
            continue
        if isinstance(e.get("anchor"), str):
            if "anchor" not in raw:
                rep.add("error", p, "resource/anchor", "portal_slot_missing", '"resource.anchor" needs the page\'s "anchor"')
            else:
                anchor = raw.get("anchor") if isinstance(raw.get("anchor"), dict) else {}
                an = anchor.get("model") if isinstance(anchor.get("model"), str) else ""
                f = portal_field(rep, p, "resource/anchor", sm, e["anchor"])
                if f is not None and (ftype(f) != "link" or f.get("to") != an):
                    type_err("resource/anchor", f["name"], "a link to " + an, ftype(f))
    sl = raw.get("slots") if isinstance(raw.get("slots"), dict) else None
    if sl is not None:
        for k in ("start", "end"):
            f = portal_field(rep, p, "slots/" + k, m, sl.get(k))
            if f is not None and ftype(f) != "datetime":
                type_err("slots/" + k, f["name"], "a datetime field", ftype(f))
        check_booking_hours(rep, p, raw, sl)
    c = raw.get("closed") if isinstance(raw.get("closed"), dict) else None
    if c is not None:
        cm = model("closed/model", c.get("model"))
        if cm is not None:
            f = portal_field(rep, p, "closed/date", cm, c.get("date"))
            if f is not None and ftype(f) != "date":
                type_err("closed/date", f["name"], "a date field", ftype(f))
    f = portal_field(rep, p, "note", m, raw.get("note"))
    if f is not None and ftype(f) not in PORTAL_TEXT:
        type_err("note", f["name"], "a text field", ftype(f))
    status = raw.get("status") if isinstance(raw.get("status"), dict) else {}
    sfield = status.get("field") if isinstance(status.get("field"), str) and status.get("field") else None
    f = portal_field(rep, p, "status/field", m, sfield)
    if f is not None:
        if ftype(f) != "select":
            type_err("status/field", f["name"], "a select field", ftype(f))
        else:
            opts = {o.get("value") if isinstance(o, dict) else o for o in (f.get("options") or [])}
            vals = [v for v in (status.get("open") if isinstance(status.get("open"), list) else []) if isinstance(v, str)]
            if isinstance(status.get("cancel"), str) and status.get("cancel"):
                vals.append(status["cancel"])
            for v in vals:
                if v not in opts:
                    rep.add("error", p, "status", "portal_unknown_field", f'"{v}" is not an option of {m.get("name")}.{f["name"]}')
    check_visitor(rep, p, raw, m, type_err)
    visitor = raw.get("visitor") if isinstance(raw.get("visitor"), dict) else {}
    ph = visitor.get("phone")
    if not (isinstance(ph, dict) and ph.get("required") is True):
        rep.add("error", p, "visitor", "portal_visitor_contact", "booking pages need a required visitor.phone: a booking is kept or moved over the phone")
    for i, x in enumerate(raw.get("receipt") if isinstance(raw.get("receipt"), list) else []):
        portal_field(rep, p, f"receipt/{i}", m, x)
    # consent and notify as on an intake page (contract 0129 §3, §4 beside 0130)
    if "consent" not in raw:
        personal = intake_personal(raw, m, also_personal)
        if personal:
            rep.add("warning", p, "(root)", "portal_personal_consent", f'the page writes personal fields ({", ".join(personal)}); declare consent so the visitor agrees before sending')


def check_booking_hours(rep, p, raw, sl):
    """slots.hours of a booking (portal_booking_hours): bookingHours in validate_portal_booking.go."""
    hours = sl.get("hours") if isinstance(sl.get("hours"), dict) else {}
    longest = 0
    for day in PORTAL_WEEKDAYS:
        wins = []
        for i, x in enumerate(hours.get(day) if isinstance(hours.get(day), list) else []):
            w = portal_window(x)
            if w is None:
                rep.add("error", p, f"slots/hours/{day}/{i}", "portal_booking_hours", f'"{x if isinstance(x, str) else ""}" is not a window HH:MM-HH:MM that ends after it starts')
                continue
            wins.append(w)
            longest = max(longest, w[1] - w[0])
        wins.sort(key=lambda w: w[0])
        for i in range(1, len(wins)):
            if wins[i][0] < wins[i - 1][1]:
                rep.add("error", p, "slots/hours/" + day, "portal_booking_hours", f"the windows of {day} overlap")
                break
    length = sl.get("length")
    length = length if isinstance(length, int) and not isinstance(length, bool) and 5 <= length <= 720 else 60
    if "service" not in raw or not isinstance(raw.get("service"), dict) or not isinstance(raw["service"].get("model"), str) or not raw["service"]["model"]:
        if 0 < longest < length:
            rep.add("error", p, "slots/hours", "portal_booking_hours", f"no window is as long as slots.length ({length} minutes)")


WEB_BLOCK_KEYS = {   # contract 0158 §1: WebBlockKeys in portal_web.go
    "hero": ["title", "text", "image", "button"],
    "text": ["markdown"],
    "gallery": ["title", "images"],
    "menu": ["title", "catalogue", "at", "limit"],
    "map": ["lat", "lng", "zoom", "label", "address"],
    "contact": ["title", "form", "whatsapp", "phone", "email", "address", "hours"],
    "posts": ["title", "blog", "category", "limit"],
}
WEB_BLOCK_NEED = {"hero": ["title"], "text": ["markdown"], "gallery": ["images"], "menu": ["catalogue"], "map": ["lat", "lng"],
                  "contact": [], "posts": ["blog"]}
WEB_BLOCK_ALL_KEYS = ["title", "text", "image", "button", "markdown", "images", "catalogue", "at", "limit", "lat", "lng",
                      "zoom", "label", "address", "form", "whatsapp", "phone", "email", "hours", "blog", "category"]
WEB_TEL_RE = re.compile(r"^\+?[0-9]{6,15}$")


def web_pages(portals):
    """The portal page files that take effect by name: the first unit's, replaced by the site's (Registry.Portals)."""
    out = {}
    for app, stem, p, d in portals:
        if app == "" or stem not in out:
            out[stem] = (app, stem, p, d if isinstance(d, dict) else {})
    return out


def web_href_ok(s):
    """A button link (WebHrefOK in portal_web.go): http(s) with a host, mailto: with an address, tel: with a number."""
    if len(s) > 2048 or any(c in s for c in " \t\r\n\"'<>\\"):
        return False
    low = s.lower()
    for pre in ("https://", "http://"):
        if low.startswith(pre):
            host = s[len(pre):].split("/", 1)[0]
            return host != "" and not host.startswith("@")
    if low.startswith("mailto:"):
        return "@" in s[7:]
    if low.startswith("tel:"):
        return WEB_TEL_RE.match(s[4:]) is not None and not s[4:].endswith("\n")
    return False


def web_phone_digits(s):
    """A phone number as contract 0109 §2 normalises it, without "+" (WebPhoneDigits in portal_web.go); "" when it is none."""
    s = "".join(c for c in s if c not in " -.()")
    if s.startswith("00"):
        s = "+" + s[2:]
    if s.startswith("+"):
        pass
    elif s.startswith("0"):
        s = "+62" + s[1:]
    elif s.startswith("62"):
        s = "+" + s
    else:
        return ""
    if s.startswith("+620"):
        s = "+62" + s[4:]
    n = len(s.encode()) - 1
    if n < 8 or n > 15 or s[1] == "0":
        return ""
    if any(c < "0" or c > "9" for c in s[1:]):
        return ""
    return s[1:]


def web_email_ok(s):
    """One "@" with a name before it and a dot inside the domain, no spaces (webEmailOK)."""
    at = s.find("@")
    if at < 1 or s.count("@") != 1 or any(c in s for c in " \t\r\n<>\"'"):
        return False
    dom = s[at + 1:]
    dot = dom.find(".")
    return 0 < dot < len(dom) - 1


def web_categories(raw):
    blog = raw.get("blog") if isinstance(raw.get("blog"), dict) else {}
    cats = blog.get("categories") if isinstance(blog.get("categories"), list) else []
    return [c["value"] for c in cats if isinstance(c, dict) and isinstance(c.get("value"), str) and c["value"] != ""]


def check_web_page(rep, p, raw, pages):
    """The blocks and blog of a web page (contract 0158 "Validation"): webPage in validate_portal_web.go."""
    blocks = raw.get("blocks") if isinstance(raw.get("blocks"), list) else []
    for i, blk in enumerate(blocks):
        t = blk.get("type") if isinstance(blk, dict) else None
        if not isinstance(t, str) or t not in WEB_BLOCK_KEYS:
            continue
        check_web_block(rep, p, f"blocks/{i}", t, WEB_BLOCK_KEYS[t], blk, pages)
    seen = set()
    blog = raw.get("blog") if isinstance(raw.get("blog"), dict) else {}
    for i, c in enumerate(blog.get("categories") if isinstance(blog.get("categories"), list) else []):
        val = c.get("value") if isinstance(c, dict) and isinstance(c.get("value"), str) else ""
        if val == "":
            continue
        if val in seen:
            rep.add("error", p, f"blog/categories/{i}", "web_category", f'category "{val}" is given twice')
        seen.add(val)


def check_web_block(rep, p, where, t, keys, blk, pages):
    for k in WEB_BLOCK_ALL_KEYS:
        if k in blk and k not in keys:
            rep.add("error", p, where + "/" + k, "web_block_unused", f'"{k}" is not a key of a {t} block')
    for k in WEB_BLOCK_NEED[t]:
        if k not in blk:
            rep.add("error", p, where, "web_block_missing", f'a {t} block needs "{k}"')
    def page(name):
        e = pages.get(name)
        return e[3] if e else None
    def ptype(d):
        return d.get("type") if d is not None and isinstance(d.get("type"), str) else ""
    if t == "hero":
        btn = blk.get("button") if isinstance(blk.get("button"), dict) else None
        if btn is not None:
            has_href, has_page = "href" in btn, "page" in btn
            if not has_href and not has_page:
                rep.add("error", p, where + "/button", "web_block_missing", 'a button needs "href" or "page"')
            elif has_href and has_page:
                rep.add("error", p, where + "/button", "web_block_unused", 'a button takes "href" or "page", not both')
            if isinstance(btn.get("href"), str) and not web_href_ok(btn["href"]):
                rep.add("error", p, where + "/button/href", "web_link", f'"{btn["href"]}" is not an http(s), mailto or tel link')
            if isinstance(btn.get("page"), str) and ptype(page(btn["page"])) != "page":
                rep.add("error", p, where + "/button/page", "web_page_ref", f'"{btn["page"]}" is not a web page')
    elif t == "menu":
        cn = blk.get("catalogue")
        if not isinstance(cn, str):
            return
        q = page(cn)
        if ptype(q) != "catalogue":
            rep.add("error", p, where + "/catalogue", "web_page_ref", f'"{cn}" is not a catalogue page')
            return
        anchor = q.get("anchor") if isinstance(q.get("anchor"), dict) else {}
        am = anchor.get("model") if isinstance(anchor.get("model"), str) else ""
        if am != "" and "at" not in blk:
            rep.add("error", p, where, "web_block_missing", f'catalogue {cn} has one address per {am}: a menu block needs "at"')
        elif am == "" and "at" in blk:
            rep.add("error", p, where + "/at", "web_block_unused", f'catalogue {cn} has one address; "at" names an address of an anchored catalogue')
    elif t == "contact":
        if not any(k in blk and k != "title" for k in keys):
            rep.add("error", p, where, "web_block_missing", "a contact block needs at least one of form, whatsapp, phone, email, address, hours")
        fn = blk.get("form")
        if isinstance(fn, str) and ptype(page(fn)) != "intake":
            rep.add("error", p, where + "/form", "web_page_ref", f'"{fn}" is not an intake page')
        for k in ("whatsapp", "phone"):
            if isinstance(blk.get(k), str) and web_phone_digits(blk[k]) == "":
                rep.add("error", p, where + "/" + k, "web_link", f'"{blk[k]}" is not a phone number')
        if isinstance(blk.get("email"), str) and not web_email_ok(blk["email"]):
            rep.add("error", p, where + "/email", "web_link", f'"{blk["email"]}" is not an e-mail address')
        hours = blk.get("hours") if isinstance(blk.get("hours"), dict) else {}
        for day in PORTAL_WEEKDAYS:
            wins = []
            for i, x in enumerate(hours.get(day) if isinstance(hours.get(day), list) else []):
                w = portal_window(x)
                if w is None:
                    rep.add("error", p, f"{where}/hours/{day}/{i}", "web_hours", f'"{x if isinstance(x, str) else ""}" is not a window HH:MM-HH:MM that ends after it starts')
                    continue
                wins.append(w)
            wins.sort(key=lambda w: w[0])
            for i in range(1, len(wins)):
                if wins[i][0] < wins[i - 1][1]:
                    rep.add("error", p, f"{where}/hours/{day}", "web_hours", f"the windows of {day} overlap")
                    break
    elif t == "posts":
        bn = blk.get("blog")
        if not isinstance(bn, str):
            return
        q = page(bn)
        if ptype(q) != "page" or not isinstance(q.get("blog"), dict):
            rep.add("error", p, where + "/blog", "web_page_ref", f'"{bn}" is not a blog page')
            return
        c = blk.get("category")
        if isinstance(c, str) and c not in web_categories(q):
            rep.add("error", p, where + "/category", "web_category", f'"{c}" is not a category of blog {bn}')


def check_web_homes(rep, portals, only):
    """Every page after the first (by name) that says home: true (web_home_twice), over the pages that take effect."""
    pages = web_pages(portals)
    homes = [n for n in sorted(pages) if pages[n][3].get("type") == "page" and pages[n][3].get("home") is True
             and not (only and pages[n][0] not in only)]
    for n in homes[1:]:
        rep.add("error", pages[n][2], "home", "web_home_twice", f'page "{homes[0]}" is already the home page')


def check_order_page(rep, p, raw, m, allmodels):
    """The slots of an order_page or catalogue (contract 0073 §9, 0109): the same checks as orderPage in validate_portal.go."""
    ftype = lambda f: f.get("type") if isinstance(f.get("type"), str) else ""
    sget = lambda d, k: d.get(k) if isinstance(d, dict) and isinstance(d.get(k), str) else ""
    def type_err(where, name, want, got):
        rep.add("error", p, where, "portal_field_type", f'{where} "{name}" must be {want}, not {got}')
    amn = portal_anchor(rep, p, raw, m, allmodels, type_err) if "anchor" in raw else ""
    menu = raw.get("menu") if isinstance(raw.get("menu"), dict) else {}
    mmn = sget(menu, "model")
    if mmn not in allmodels:
        rep.add("error", p, "menu/model", "portal_unknown_model", f'"{mmn}" is not a model{suggest(mmn, allmodels)}')
    else:
        mm = allmodels[mmn][2]
        f = portal_field(rep, p, "menu/title", mm, sget(menu, "title") or None)
        if f is not None and ftype(f) not in PORTAL_TEXT:
            type_err("menu/title", f["name"], "a text field", ftype(f))
        f = portal_field(rep, p, "menu/price", mm, sget(menu, "price") or None)
        if f is not None and ftype(f) not in PORTAL_NUMERIC:
            type_err("menu/price", f["name"], "a number field", ftype(f))
        if sget(menu, "group_by"):
            f = portal_field(rep, p, "menu/group_by", mm, sget(menu, "group_by"))
            if f is not None and ftype(f) not in PORTAL_TEXT | {"link", "select"}:
                type_err("menu/group_by", f["name"], "a link, select or text field", ftype(f))
        if sget(menu, "sold_out"):
            f = portal_field(rep, p, "menu/sold_out", mm, sget(menu, "sold_out"))
            if f is not None and ftype(f) != "check":
                type_err("menu/sold_out", f["name"], "a check field", ftype(f))
    check_menu_extras(rep, p, raw, allmodels, type_err)
    lines = raw.get("lines") if isinstance(raw.get("lines"), dict) else {}
    lfn = sget(lines, "field")
    f = fields_of(m).get(lfn)
    if f is None:
        rep.add("error", p, "lines/field", "portal_unknown_field", f'"{lfn}" is not a field of {m.get("name")}')
    elif ftype(f) != "table":
        type_err("lines/field", f["name"], "a table field", ftype(f))
    elif f.get("of") in allmodels:
        cm = allmodels[f["of"]][2]
        lf = portal_field(rep, p, "lines/item", cm, sget(lines, "item") or None)
        if lf is not None and (ftype(lf) != "link" or lf.get("to") != mmn):
            type_err("lines/item", lf["name"], "a link to " + mmn, ftype(lf))
        lf = portal_field(rep, p, "lines/qty", cm, sget(lines, "qty") or None)
        if lf is not None and ftype(lf) not in PORTAL_NUMERIC:
            type_err("lines/qty", lf["name"], "a number field", ftype(lf))
        if sget(lines, "note"):
            lf = portal_field(rep, p, "lines/note", cm, sget(lines, "note"))
            if lf is not None and ftype(lf) not in PORTAL_TEXT:
                type_err("lines/note", lf["name"], "a text field", ftype(lf))
    check_order_page_more(rep, p, raw, m, allmodels, mmn, amn, type_err)
    for slot in ("guest", "note"):
        if sget(raw, slot):
            f = portal_field(rep, p, slot, m, sget(raw, slot))
            if f is not None and ftype(f) not in PORTAL_TEXT:
                type_err(slot, f["name"], "a text field", ftype(f))
    status = raw.get("status") if isinstance(raw.get("status"), dict) else {}
    f = portal_field(rep, p, "status/field", m, sget(status, "field") or None)
    if f is not None:
        if ftype(f) != "select":
            type_err("status/field", f["name"], "a select field", ftype(f))
        else:
            opts = {o.get("value") if isinstance(o, dict) else o for o in (f.get("options") or [])}
            vals = [v for v in (status.get("open") if isinstance(status.get("open"), list) else []) if isinstance(v, str)]
            if sget(status, "cancel"):
                vals.append(sget(status, "cancel"))
            for v in vals:
                if v not in opts:
                    rep.add("error", p, "status", "portal_unknown_field", f'"{v}" is not an option of {m.get("name")}.{f["name"]}')
    check_visitor(rep, p, raw, m, type_err)
    if raw.get("type") == "catalogue":
        check_catalogue(rep, p, raw, m, type_err)


def check_order_page_more(rep, p, raw, m, allmodels, menu_model, anchor_model, type_err):
    """lines.key/later, options, requests, estimate, session of an order_page: orderPageMore in validate_portal.go."""
    ftype = lambda f: f.get("type") if isinstance(f, dict) and isinstance(f.get("type"), str) else ""
    sget = lambda d, k: d.get(k) if isinstance(d, dict) and isinstance(d.get(k), str) else ""
    fields = lambda mm: fields_of(mm)
    def model(where, name):
        if name in allmodels:
            return allmodels[name][2]
        rep.add("error", p, where, "portal_unknown_model", f'"{name}" is not a model{suggest(name, allmodels)}')
        return None
    lines = raw.get("lines") if isinstance(raw.get("lines"), dict) else {}
    lf = fields(m).get(sget(lines, "field"))
    line = allmodels[lf["of"]][2] if lf is not None and ftype(lf) == "table" and lf.get("of") in allmodels else None
    if line is not None and sget(lines, "key"):
        f = portal_field(rep, p, "lines/key", line, sget(lines, "key"))
        if f is not None and ftype(f) != "data":
            type_err("lines/key", f["name"], "a data field", ftype(f))
    if line is not None and sget(lines, "later"):
        f = portal_field(rep, p, "lines/later", line, sget(lines, "later"))
        if f is not None and ftype(f) != "check":
            type_err("lines/later", f["name"], "a check field", ftype(f))
    o = raw.get("options") if isinstance(raw.get("options"), dict) else None
    if o is not None:
        g = o.get("group") if isinstance(o.get("group"), dict) else {}
        gs = o.get("groups") if isinstance(o.get("groups"), dict) else {}
        if not sget(lines, "key"):
            rep.add("error", p, "options", "portal_slot_missing", "options need lines.key")
        om, gm = model("options/model", sget(o, "model")), model("options/group/model", sget(g, "model"))
        t = fields(m).get(sget(o, "table"))
        if t is None or ftype(t) != "table":
            rep.add("error", p, "options/table", "portal_field_type", f'options table "{sget(o, "table")}" must be a table field of {m.get("name")}')
        elif t.get("of") in allmodels:
            cf = fields(allmodels[t["of"]][2])
            x = cf.get(sget(o, "line"))
            if x is None or ftype(x) != "data":
                rep.add("error", p, "options/line", "portal_field_type", f'options line "{sget(o, "line")}" must be a data field of {t["of"]}')
            x = cf.get(sget(o, "option"))
            if x is None or ftype(x) != "link" or x.get("to") != sget(o, "model"):
                rep.add("error", p, "options/option", "portal_field_type", f'options option "{sget(o, "option")}" must be a link to {sget(o, "model")}')
        if om is not None:
            x = fields(om).get(sget(o, "link"))
            if x is None or ftype(x) != "link" or x.get("to") != sget(g, "model"):
                rep.add("error", p, "options/link", "portal_field_type", f'options link "{sget(o, "link")}" must be a link to {sget(g, "model")}')
            f = portal_field(rep, p, "options/title", om, sget(o, "title") or None)
            if f is not None and ftype(f) not in PORTAL_TEXT:
                type_err("options/title", f["name"], "a text field", ftype(f))
            f = portal_field(rep, p, "options/price", om, sget(o, "price") or None)
            if f is not None and ftype(f) not in PORTAL_NUMERIC:
                type_err("options/price", f["name"], "a number field", ftype(f))
        if gm is not None:
            f = portal_field(rep, p, "options/group/title", gm, sget(g, "title") or None)
            if f is not None and ftype(f) not in PORTAL_TEXT:
                type_err("options/group/title", f["name"], "a text field", ftype(f))
            for key, want in (("required", "check"), ("multi", "check"), ("max", "int")):
                if sget(g, key):
                    f = portal_field(rep, p, "options/group/" + key, gm, sget(g, key))
                    if f is not None and ftype(f) != want:
                        type_err("options/group/" + key, f["name"], "a " + want + " field", ftype(f))
        if menu_model in allmodels:
            t = fields(allmodels[menu_model][2]).get(sget(gs, "table"))
            if t is None or ftype(t) != "table":
                rep.add("error", p, "options/groups/table", "portal_field_type", f'options groups "{sget(gs, "table")}" must be a table field of {menu_model}')
            elif t.get("of") in allmodels:
                x = fields(allmodels[t["of"]][2]).get(sget(gs, "link"))
                if x is None or ftype(x) != "link" or x.get("to") != sget(g, "model"):
                    rep.add("error", p, "options/groups/link", "portal_field_type", f'options groups link "{sget(gs, "link")}" must be a link to {sget(g, "model")}')
    allowed = PORTAL_SLOTS.get(raw.get("type"), set())   # a slot of another type is reported once, not checked
    rq = raw.get("requests") if isinstance(raw.get("requests"), dict) and "requests" in allowed else None
    if rq is not None:
        f = fields(m).get(sget(rq, "field"))
        if f is None or ftype(f) != "select":
            rep.add("error", p, "requests/field", "portal_field_type", f'requests field "{sget(rq, "field")}" must be a select field of {m.get("name")}')
        else:
            opts = {x.get("value") if isinstance(x, dict) else x for x in (f.get("options") or [])}
            vals = [rq.get("order")] + [v for v in (rq.get("values") if isinstance(rq.get("values"), list) else [])]
            for v in vals:
                if v not in opts:
                    rep.add("error", p, "requests", "portal_unknown_field", f'"{v}" is not an option of {m.get("name")}.{f["name"]}')
        if sget(rq, "about"):
            f = portal_field(rep, p, "requests/about", m, sget(rq, "about"))
            if f is not None and ftype(f) != "data":
                type_err("requests/about", f["name"], "a data field", ftype(f))
    for i, n in enumerate(raw.get("estimate") if isinstance(raw.get("estimate"), list) else []):
        f = portal_field(rep, p, f"estimate/{i}", m, n)
        if f is not None and ftype(f) not in PORTAL_NUMERIC:
            type_err(f"estimate/{i}", f["name"], "a number field", ftype(f))
    se = raw.get("session") if isinstance(raw.get("session"), dict) and "session" in allowed else None
    if se is not None:
        smn = sget(se, "model")
        sm = model("session/model", smn)
        f = fields(m).get(sget(se, "order_link"))
        if f is None or ftype(f) != "link" or f.get("to") != smn:
            rep.add("error", p, "session/order_link", "portal_field_type", f'session order_link "{sget(se, "order_link")}" must be a link of {m.get("name")} to {smn}')
        if sm is None:
            return
        f = fields(sm).get(sget(se, "link"))
        if f is None or ftype(f) != "link" or f.get("to") != anchor_model:
            rep.add("error", p, "session/link", "portal_field_type", f'session link "{sget(se, "link")}" must be a link of {smn} to {anchor_model}')
        sl = se.get("lines") if isinstance(se.get("lines"), dict) else {}
        f = fields(sm).get(sget(sl, "field"))
        if f is None or ftype(f) != "table":
            rep.add("error", p, "session/lines/field", "portal_field_type", f'session lines "{sget(sl, "field")}" must be a table field of {smn}')
        elif f.get("of") in allmodels:
            cm = allmodels[f["of"]][2]
            for key in ("title", "qty", "amount", "key"):
                if sget(sl, key):
                    portal_field(rep, p, "session/lines/" + key, cm, sget(sl, key))
        for i, n in enumerate(se.get("totals") if isinstance(se.get("totals"), list) else []):
            f = portal_field(rep, p, f"session/totals/{i}", sm, n)
            if f is not None and ftype(f) not in PORTAL_NUMERIC:
                type_err(f"session/totals/{i}", f["name"], "a number field", ftype(f))


def load_screens(rep, screens, app, root):
    """Work screens (contract 0030 §1) in <root>/screens of a module or a 0.4 unit."""
    for st, p in rkfile.listdir(os.path.join(root, "screens")):
        d = rep.load(p)
        if d is not None:
            screens.append((app, st, p, d))


def check_screens(rep, V, apps, allmodels, only, screens, prints=()):
    """Screen files and the work: lists of apps (contract 0030 §1, §3). The first unit that ships a name keeps it."""
    roles = {"owner", MEMBER_ROLE}.union(*[a["roles"] for a in apps.values()])
    first = {}
    for app, stem, p, d in screens:
        dup = stem in first
        if not dup:
            first[stem] = (app, d)
        if only and app not in only:
            continue
        if dup:
            rep.add("error", p, "name", "duplicate_screen", f'screen "{stem}" is already shipped by {first[stem][0]}; screen names are unique per site')
            continue
        check_screen(rep, V, apps, allmodels, roles, app, stem, p, d, prints, {st for _a, st, _p, _d in screens})
    for name, a in apps.items():
        if a["kind"] != "app" or (only and name not in only) or not a["app_path"]:
            continue
        check_work(rep, apps, name, a, first)


def check_screen(rep, V, apps, allmodels, roles, app, stem, p, d, prints=(), names=()):
    schema_errors(rep, V, "screen", p, d)
    raw = d if isinstance(d, dict) else {}
    if not isinstance(raw.get("name"), str) or raw["name"] != stem:
        rep.add("error", p, "name", "name_mismatch", f'screen name "{raw.get("name")}" must match the file name "{stem}"')
    typ = raw.get("type") if isinstance(raw.get("type"), str) else ""
    known = typ in SCREEN_TYPES
    if known and typ not in raw:
        rep.add("error", p, "type", "screen_type_mismatch", f"a {typ} screen needs its {typ}: block")
    for t in SCREEN_TYPES:
        if t in raw and t != typ:
            rep.add("error", p, t, "screen_type_mismatch", f'"{t}" is the block of the {t} type; this screen is type {raw.get("type")}')
    for i, r in enumerate(raw.get("roles") if isinstance(raw.get("roles"), list) else []):
        if isinstance(r, str) and r not in roles:
            rep.add("error", p, f"roles/{i}", "unknown_role", f'role "{r}" is not a role of any module or app{suggest(r, roles)}')
    if raw.get("offline") in ("queue", "edge") and known and typ not in OFFLINE_TYPES:
        rep.add("error", p, "offline", "screen_offline", f"a {typ} screen cannot work offline (only counter, roll, route, clock and entry)")
    parens(rep, p, "if", raw.get("if"))
    units = set(closure(apps, [app]))
    visible = {m: v for m, v in allmodels.items() if v[0] in units}
    if isinstance(raw.get("if"), str):  # settings.<model>.<field> names a visible single model (contract 0163 §1)
        check_settings_refs(rep, p, "if", raw["if"], {}, visible)
    if typ == "entry" and isinstance(raw.get("entry"), dict):
        check_screen_entry(rep, p, raw["entry"], visible)
    if typ == "counter" and isinstance(raw.get("counter"), dict):
        check_screen_counter(rep, p, raw["counter"], visible, prints)
    if typ == "queue" and isinstance(raw.get("queue"), dict):
        check_screen_queue(rep, p, raw["queue"], visible)
    b = raw.get(typ) if isinstance(raw.get(typ), dict) else None
    if b is not None and typ == "roll":
        check_screen_roll(rep, p, b, visible)
    if b is not None and typ == "handover":
        check_screen_handover(rep, p, b, visible, prints)
    if b is not None and typ == "clock":
        check_screen_clock(rep, p, b, visible)
    if b is not None and typ == "route":
        check_screen_route(rep, p, b, visible, names)


def _d(x):
    return x if isinstance(x, dict) else None


def screen_document(rep, p, typ, b, visible):
    """The parent document slot of a roll or handover screen (validate_screen_ws.go screenDocument)."""
    doc = _d(b.get("document"))
    if doc is None:
        return None, None, None
    mn, m, fields = slot_model(rep, p, f"{typ}/document/model", doc, visible)
    if not mn:
        return None, None, None
    parens(rep, p, f"{typ}/document/find", doc.get("find"))
    slot_set(rep, p, f"{typ}/document/set", mn, fields, doc.get("set"))
    slot_field(rep, p, f"{typ}/document/title", mn, fields, doc.get("title"))
    slot_field(rep, p, f"{typ}/document/subtitle", mn, fields, doc.get("subtitle"))
    if b.get("submit") is not False and m.get("is_submittable") is not True:
        rep.add("error", p, f"{typ}/document/model", "screen_not_submittable", f"{mn} is not submittable; set submit: false or pick a submittable document")
    return mn, m, fields


def linked_model(f, visible):
    if not f or f.get("type") != "link" or not isinstance(f.get("to"), str) or f["to"] not in visible:
        return None, None
    return f["to"], fields_of(visible[f["to"]][2])


def check_screen_roll(rep, p, b, visible):
    mn, m, fields = screen_document(rep, p, "roll", b, visible)
    if not mn:
        return
    rows = _d(b.get("rows")) or {}
    table = slot_field(rep, p, "roll/rows/table", mn, fields, rows.get("table"), ["table"])
    rn, rm, rf = child_of(table, visible)
    if not rn:
        return
    slot_field(rep, p, "roll/rows/label", rn, rf, rows.get("label"))
    slot_field(rep, p, "roll/rows/note", rn, rf, rows.get("note"), ["data", "text"])
    slot_field(rep, p, "roll/rows/qty", rn, rf, rows.get("qty"), NUMERIC_KINDS)
    mark = _d(rows.get("mark"))
    if mark is not None and rows.get("qty") is not None:
        rep.add("error", p, "roll/rows", "screen_slot_type", "rows take mark or qty, not both")
    if mark is not None:
        f = slot_field(rep, p, "roll/rows/mark/field", rn, rf, mark.get("field"), ["select"])
        if f is not None:
            opts = option_values(f)
            for i, x in enumerate(mark.get("values") if isinstance(mark.get("values"), list) else []):
                if isinstance(x, str) and x not in opts:
                    rep.add("error", p, f"roll/rows/mark/values/{i}", "screen_slot_type", f'"{x}" is not an option of {pystr(mark.get("field"))}')
            dv = mark.get("default")
            if isinstance(dv, str) and dv not in opts:
                rep.add("error", p, "roll/rows/mark/default", "screen_slot_type", f'"{dv}" is not an option of {pystr(mark.get("field"))}')
    add_by = b.get("add_by") if isinstance(b.get("add_by"), str) else ""
    sc = _d(b.get("scan"))
    if add_by in ("scan", "search") and sc is None:
        rep.add("error", p, "roll/add_by", "screen_slot_type", f"add_by {add_by} needs the scan slot (the row link it fills)")
    if sc is not None:
        lf = slot_field(rep, p, "roll/scan/field", rn, rf, sc.get("field"), ["link"])
        ln, lff = linked_model(lf, visible)
        if ln:
            slot_field(rep, p, "roll/scan/match", ln, lff, sc.get("match"))


def screen_print(rep, p, where, x, mn, prints):
    if isinstance(x, str) and not any(st == x and isinstance(d, dict) and d.get("model") == mn for (_a, _r, st, _p, d) in prints):
        rep.add("error", p, where, "unknown_print", f'"{x}" is not a print format of {mn}')


def check_screen_handover(rep, p, b, visible, prints):
    mn, m, fields = screen_document(rep, p, "handover", b, visible)
    if not mn:
        return
    rows = _d(b.get("rows")) or {}
    table = slot_field(rep, p, "handover/rows/table", mn, fields, rows.get("table"), ["table"])
    rn, rm, rf = child_of(table, visible)
    if rn:
        unit = slot_field(rep, p, "handover/rows/unit", rn, rf, rows.get("unit"), ["link"])
        slot_field(rep, p, "handover/rows/condition", rn, rf, rows.get("condition"), ["select"])
        slot_field(rep, p, "handover/rows/qty", rn, rf, rows.get("qty"), NUMERIC_KINDS)
        slot_field(rep, p, "handover/rows/note", rn, rf, rows.get("note"), ["data", "text"])
        sc = _d(b.get("scan"))
        if sc is not None:
            un, uf = linked_model(unit, visible)
            if un:
                slot_field(rep, p, "handover/scan/match", un, uf, sc.get("match"))
    ph = _d(b.get("photos"))
    if ph is not None:
        slot_field(rep, p, "handover/photos/field", mn, fields, ph.get("field"), ["image"])
    sg = _d(b.get("signature"))
    if sg is not None:
        slot_field(rep, p, "handover/signature/field", mn, fields, sg.get("field"), ["signature"])
        slot_field(rep, p, "handover/signature/by", mn, fields, sg.get("by"), ["data", "text"])
    screen_print(rep, p, "handover/print", b.get("print"), mn, prints)


def check_screen_clock_shift(rep, p, b, mn, fields, visible):
    """clock.shift (same checks as screenClockShift in validate_screen_ws.go)."""
    sh = _d(b.get("shift"))
    if sh is None:
        return
    sn, sm, sf = slot_model(rep, p, "clock/shift/model", sh, visible)
    if not sn:
        return
    parens(rep, p, "clock/shift/filter", sh.get("filter"))
    slot_field(rep, p, "clock/shift/start", sn, sf, sh.get("start"), ["datetime"])
    slot_field(rep, p, "clock/shift/end", sn, sf, sh.get("end"), ["datetime"])
    slot_field(rep, p, "clock/shift/title", sn, sf, sh.get("title"), ["data", "text"])
    slot_field(rep, p, "clock/shift/outlet", sn, sf, sh.get("outlet"), ["link"])
    l = slot_field(rep, p, "clock/shift/link", mn, fields, sh.get("link"), ["link"])
    if l is not None and l.get("to") != sn:
        rep.add("error", p, "clock/shift/link", "screen_slot_type", f'"{pystr(sh.get("link"))}" links to {l.get("to")}; the shift is {sn}')


def check_screen_clock(rep, p, b, visible):
    rec = _d(b.get("record"))
    if rec is None:
        return
    mn, m, fields = slot_model(rep, p, "clock/record/model", rec, visible)
    if not mn:
        return
    parens(rep, p, "clock/record/filter", rec.get("filter"))
    slot_set(rep, p, "clock/record/set", mn, fields, rec.get("set"))
    for side in ("in", "out"):
        sd = _d(b.get(side)) or {}
        slot_field(rep, p, f"clock/{side}/field", mn, fields, sd.get("field"), ["datetime"])
        slot_field(rep, p, f"clock/{side}/location", mn, fields, sd.get("location"), ["geo"])
        slot_field(rep, p, f"clock/{side}/photo", mn, fields, sd.get("photo"), ["image"])
    slot_field(rep, p, "clock/reason", mn, fields, b.get("reason"), ["data", "text"])
    if b.get("submit") is True and m.get("is_submittable") is not True:
        rep.add("error", p, "clock/submit", "screen_not_submittable", f"{mn} is not submittable; drop submit: true")
    check_screen_clock_shift(rep, p, b, mn, fields, visible)
    site = _d(b.get("site"))
    if site is not None:
        sn, sm, sf = slot_model(rep, p, "clock/site/model", site, visible)
        if sn:
            l = slot_field(rep, p, "clock/site/link", mn, fields, site.get("link"), ["link"])
            if l is not None and l.get("to") != sn:
                rep.add("error", p, "clock/site/link", "screen_slot_type", f'"{pystr(site.get("link"))}" links to {l.get("to")}; the site is {sn}')
            parens(rep, p, "clock/site/filter", site.get("filter"))
            slot_field(rep, p, "clock/site/title", sn, sf, site.get("title"))
            slot_field(rep, p, "clock/site/location", sn, sf, site.get("location"), ["geo"])
            slot_field(rep, p, "clock/site/radius_m", sn, sf, site.get("radius_m"), NUMERIC_KINDS)


def check_screen_route(rep, p, b, visible, names):
    st = _d(b.get("stops"))
    if st is None:
        return
    mn, m, fields = slot_model(rep, p, "route/stops/model", st, visible)
    if not mn:
        return
    parens(rep, p, "route/stops/filter", st.get("filter"))
    for k in ("title", "subtitle", "address"):
        slot_field(rep, p, f"route/stops/{k}", mn, fields, st.get(k))
    slot_field(rep, p, "route/stops/location", mn, fields, st.get("location"), ["geo"])
    vi = _d(b.get("visit"))
    if vi is not None:
        vn, vm, vf = slot_model(rep, p, "route/visit/model", vi, visible)
        if vn:
            l = slot_field(rep, p, "route/visit/link", vn, vf, vi.get("link"), ["link"])
            if l is not None and l.get("to") != mn:
                rep.add("error", p, "route/visit/link", "screen_slot_type", f'"{pystr(vi.get("link"))}" links to {l.get("to")}; the stops are {mn}')
            slot_set(rep, p, "route/visit/set", vn, vf, vi.get("set"))
            slot_field(rep, p, "route/visit/location", vn, vf, vi.get("location"), ["geo"])
            slot_field(rep, p, "route/visit/photo", vn, vf, vi.get("photo"), ["image"])
            if vi.get("submit") is True and vm.get("is_submittable") is not True:
                rep.add("error", p, "route/visit/submit", "screen_not_submittable", f"{vn} is not submittable; drop submit: true")
    for i, a in enumerate(b.get("actions") if isinstance(b.get("actions"), list) else []):
        a = a if isinstance(a, dict) else {}
        at = f"route/actions/{i}"
        scr = a.get("screen") if isinstance(a.get("screen"), str) else None
        cr = a.get("create") if isinstance(a.get("create"), str) else None
        if (scr is None) == (cr is None):
            rep.add("error", p, at, "screen_slot_type", "an action opens a screen or creates a record (one of screen, create)")
            continue
        if scr is not None:
            if scr not in names:
                rep.add("error", p, f"{at}/screen", "unknown_screen", f'"{scr}" is not a screen of this site')
            if a.get("set") is not None:
                rep.add("error", p, f"{at}/set", "screen_slot_type", "an action that opens a screen takes no set: (the screen's own set: reads stop)")
            continue
        if cr not in visible:
            rep.add("error", p, f"{at}/create", "unknown_model", f'"{cr}" is not a model of this module or its requires{suggest(cr, visible)}')
            continue
        slot_set(rep, p, f"{at}/set", cr, fields_of(visible[cr][2]), a.get("set"))


def pystr(x):
    return x if isinstance(x, str) else repr(x) if not isinstance(x, bool) else ("True" if x else "False")


def check_screen_queue(rep, p, b, visible):
    src = b.get("source") if isinstance(b.get("source"), dict) else None
    if src is None:
        return
    mn, m, fields = slot_model(rep, p, "queue/source/model", src, visible)
    if not mn:
        return
    parens(rep, p, "queue/source/filter", src.get("filter"))
    card = b.get("card") if isinstance(b.get("card"), dict) else {}
    slot_field(rep, p, "queue/card/title", mn, fields, card.get("title"))
    slot_field(rep, p, "queue/card/subtitle", mn, fields, card.get("subtitle"))
    for i, x in enumerate(card.get("fields") if isinstance(card.get("fields"), list) else []):
        slot_field(rep, p, f"queue/card/fields/{i}", mn, fields, x)
    lines = slot_field(rep, p, "queue/card/lines", mn, fields, card.get("lines"), ["table"])
    ln, lm, lf = child_of(lines, visible)
    if ln:
        for i, x in enumerate(card.get("line") if isinstance(card.get("line"), list) else []):
            slot_field(rep, p, f"queue/card/line/{i}", ln, lf, x)
    af = card.get("age_from")
    if isinstance(af, str) and af not in ("created_at", "modified_at"):
        slot_field(rep, p, "queue/card/age_from", mn, fields, af, ["date", "datetime"])
    actions = {a.get("name") for a in (m.get("actions") or []) if isinstance(a, dict) and isinstance(a.get("name"), str)}
    for i, st in enumerate(b.get("steps") if isinstance(b.get("steps"), list) else []):
        st = st if isinstance(st, dict) else {}
        at = f"queue/steps/{i}"
        parens(rep, p, f"{at}/when", st.get("when"))
        act = st.get("action") if isinstance(st.get("action"), str) else None
        sset = st.get("set") if isinstance(st.get("set"), dict) else None
        if act is None and sset is None:
            rep.add("error", p, at, "screen_slot_type", "a step needs an action or a set")
        if act is not None and sset is not None:
            rep.add("error", p, at, "screen_slot_type", "a step takes an action or a set, not both")
        if act is not None:
            if act == "submit":
                if m.get("is_submittable") is not True:
                    rep.add("error", p, f"{at}/action", "screen_not_submittable", f"{mn} is not submittable; a step cannot submit it")
            elif act not in actions:
                rep.add("error", p, f"{at}/action", "unknown_action", f'"{act}" is not an action of {mn}{suggest(act, actions)}')
        sset = {str(k): v for k, v in sset.items()} if sset else {}
        for k in sorted(sset):
            if k not in fields:
                rep.add("error", p, f"{at}/set/{k}", "unknown_field", f'"{k}" is not a field of {mn}{suggest(k, fields)}')
            elif fields[k].get("compute") is not None or fields[k].get("read_only") is True:
                rep.add("error", p, f"{at}/set/{k}", "screen_slot_type", f'"{k}" is computed or read-only; set: cannot fill it')
            elif fields[k].get("type") == "select":
                val = pystr(sset[k])
                if val not in option_values(fields[k]):
                    rep.add("error", p, f"{at}/set/{k}", "screen_slot_type", f'"{val}" is not an option of {k}')
    check_queue_lines(rep, p, b, card, mn, fields, ln, lf)
    cols = b.get("columns") if isinstance(b.get("columns"), dict) else None
    if cols is not None:
        f = slot_field(rep, p, "queue/columns/by", mn, fields, cols.get("by"))
        if f is not None and f.get("type") == "select":
            opts = option_values(f)
            for i, x in enumerate(cols.get("values") if isinstance(cols.get("values"), list) else []):
                if isinstance(x, str) and x not in opts:
                    rep.add("error", p, f"queue/columns/values/{i}", "screen_slot_type", f'"{x}" is not an option of {cols.get("by")}')


def check_row_set(rep, p, at, sset, ln, lf):
    """A row step's set (contract 0077 §2): fields of the line model a client may write, select values options."""
    sset = {str(k): v for k, v in sset.items()} if isinstance(sset, dict) else {}
    for k in sorted(sset):
        if k not in lf:
            rep.add("error", p, f"{at}/set/{k}", "unknown_field", f'"{k}" is not a field of {ln}{suggest(k, lf)}')
        elif lf[k].get("compute") is not None or lf[k].get("read_only") is True:
            rep.add("error", p, f"{at}/set/{k}", "screen_slot_type", f'"{k}" is computed or read-only; set: cannot fill it')
        elif lf[k].get("type") == "select":
            val = pystr(sset[k])
            if val not in option_values(lf[k]):
                rep.add("error", p, f"{at}/set/{k}", "screen_slot_type", f'"{val}" is not an option of {k}')
        elif sset[k] == "now()" and lf[k].get("type") not in ("date", "datetime"):
            rep.add("error", p, f"{at}/set/{k}", "screen_slot_type", f'"now()" fills a date or datetime field; {k} is not one')


def check_queue_lines(rep, p, b, card, mn, fields, ln, lf):
    """Row slots of a queue (contract 0077 §2): line_show/muted/badge/tag, line_steps, bulk_steps, group_by, totals,
    recall. Row slots need card.lines."""
    slot_field(rep, p, "queue/card/line_tag", mn, fields, card.get("line_tag"))
    slot_field(rep, p, "queue/group_by", mn, fields, b.get("group_by"))
    slot_field(rep, p, "queue/choose", mn, fields, b.get("choose"))
    rowish = [k for k in ("line_steps", "bulk_steps", "totals", "recall") if k in b] + [f"card/{k}" for k in ("line_show", "line_muted", "line_badge") if k in card]
    if not ln:
        if rowish:
            rep.add("error", p, "queue/" + rowish[0], "screen_slot_type", "row slots need card.lines (a table field)")
        return
    parens(rep, p, "queue/card/line_show", card.get("line_show"))
    parens(rep, p, "queue/card/line_muted", card.get("line_muted"))
    slot_field(rep, p, "queue/card/line_badge", ln, lf, card.get("line_badge"), ["select"])
    for key in ("line_steps", "bulk_steps"):
        for i, st in enumerate(b.get(key) if isinstance(b.get(key), list) else []):
            st = st if isinstance(st, dict) else {}
            at = f"queue/{key}/{i}"
            parens(rep, p, f"{at}/when", st.get("when"))
            slot_field(rep, p, f"{at}/label_field", mn, fields, st.get("label_field"))
            check_row_set(rep, p, at, st.get("set"), ln, lf)
    tot = b.get("totals") if isinstance(b.get("totals"), dict) else None
    if tot is not None:
        slot_field(rep, p, "queue/totals/by", ln, lf, tot.get("by"))
        slot_field(rep, p, "queue/totals/qty", ln, lf, tot.get("qty"), NUMERIC_KINDS)
        slot_field(rep, p, "queue/totals/held", ln, lf, tot.get("held"), ["check"])
        slot_field(rep, p, "queue/totals/split", ln, lf, tot.get("split"))
        parens(rep, p, "queue/totals/when", tot.get("when"))
    rc = b.get("recall") if isinstance(b.get("recall"), dict) else None
    if rc is not None:
        parens(rep, p, "queue/recall/filter", rc.get("filter"))
        parens(rep, p, "queue/recall/when", rc.get("when"))
        check_row_set(rep, p, "queue/recall", rc.get("set"), ln, lf)


NUMERIC_KINDS = ["currency", "money", "float", "int", "percent"]


def fields_of(m):
    return {f["name"]: f for f in m.get("fields", []) if isinstance(f, dict) and "name" in f}


def slot_field(rep, p, where, mn, fields, x, kinds=None):
    """A slot naming a field of model mn (fields), of one of kinds when given; returns the field or None."""
    if not isinstance(x, str):
        return None
    if x not in fields:
        rep.add("error", p, where, "unknown_field", f'"{x}" is not a field of {mn}{suggest(x, fields)}')
        return None
    if kinds and fields[x].get("type") not in kinds:
        rep.add("error", p, where, "screen_slot_type", f'"{x}" is a field of type {fields[x].get("type")}; this slot needs {" or ".join(kinds)}')
        return None
    return fields[x]


def slot_model(rep, p, where, b, visible):
    got = screen_model(rep, p, where, b, visible)
    return (got[0], got[1], fields_of(got[1])) if got else (None, None, None)


def child_of(f, visible):
    if not f or not isinstance(f.get("of"), str) or f["of"] not in visible:
        return None, None, None
    m = visible[f["of"]][2]
    return f["of"], m, fields_of(m)


def slot_set(rep, p, where, mn, fields, x):
    st = {str(k): v for k, v in x.items()} if isinstance(x, dict) else {}
    for k in sorted(st):
        if k not in fields:
            rep.add("error", p, f"{where}/{k}", "unknown_field", f'"{k}" is not a field of {mn}{suggest(k, fields)}')
        elif fields[k].get("compute") is not None or fields[k].get("read_only") is True:
            rep.add("error", p, f"{where}/{k}", "screen_slot_type", f'"{k}" is computed or read-only; set: cannot fill it')
        else:
            parens(rep, p, f"{where}/{k}", st[k])


def option_values(f):
    opts = f.get("options") if isinstance(f.get("options"), list) else []
    return {pystr_opt(o.get("value") if isinstance(o, dict) else None) for o in opts}


def pystr_opt(v):
    """An option value as the Go validator prints it (pyStr): a string as is, anything else as Python repr."""
    return v if isinstance(v, str) else repr(v)


# field types a counter's checkout slot may show (contract 0069 §1)
CHECKOUT_KINDS = ["link", "data", "select", "check", "int", "float", "currency"]


def check_screen_counter(rep, p, b, visible, prints):
    cat = b.get("catalogue") if isinstance(b.get("catalogue"), dict) else None
    cat_name = None
    if cat is not None:
        cn, cm, cf = slot_model(rep, p, "counter/catalogue/model", cat, visible)
        cat_name = cn
        if cn:
            slot_field(rep, p, "counter/catalogue/price", cn, cf, cat.get("price"), NUMERIC_KINDS)
            for k in ("title", "group_by", "barcode", "image"):
                slot_field(rep, p, f"counter/catalogue/{k}", cn, cf, cat.get(k))
            slot_field(rep, p, "counter/catalogue/available", cn, cf, cat.get("available"), NUMERIC_KINDS)
            for i, x in enumerate(cat.get("search") if isinstance(cat.get("search"), list) else []):
                slot_field(rep, p, f"counter/catalogue/search/{i}", cn, cf, x)
            parens(rep, p, "counter/catalogue/filter", cat.get("filter"))
            vr = cat.get("variants") if isinstance(cat.get("variants"), dict) else None
            if vr is not None:
                for k in ("group", "label", "title"):
                    slot_field(rep, p, f"counter/catalogue/variants/{k}", cn, cf, vr.get(k), ["data"])
    doc = b.get("document") if isinstance(b.get("document"), dict) else None
    dn, dm, df = slot_model(rep, p, "counter/document/model", doc, visible) if doc is not None else (None, None, None)
    if dn:
        if b.get("submit") is not False and dm.get("is_submittable") is not True:
            rep.add("error", p, "counter/document/model", "screen_not_submittable", f"{dn} is not submittable; set submit: false or pick a submittable document")
        lines = slot_field(rep, p, "counter/document/lines", dn, df, doc.get("lines"), ["table"])
        ln, lm, lf = child_of(lines, visible)
        if ln:
            line = doc.get("line") if isinstance(doc.get("line"), dict) else {}
            item = slot_field(rep, p, "counter/document/line/item", ln, lf, line.get("item"), ["link"])
            if item is not None and cat_name and item.get("to") != cat_name:
                rep.add("error", p, "counter/document/line/item", "screen_slot_type", f'"{line.get("item")}" links to {item.get("to")}; the catalogue is {cat_name}')
            slot_field(rep, p, "counter/document/line/qty", ln, lf, line.get("qty"), NUMERIC_KINDS)
            slot_field(rep, p, "counter/document/line/price", ln, lf, line.get("price"), NUMERIC_KINDS)
            slot_field(rep, p, "counter/document/line/note", ln, lf, line.get("note"))
            slot_field(rep, p, "counter/document/line/amount", ln, lf, line.get("amount"), NUMERIC_KINDS)
            asg = slot_field(rep, p, "counter/document/line/assignee", ln, lf, line.get("assignee"), ["link"])
            if asg is not None and asg.get("to") != "user":
                rep.add("error", p, "counter/document/line/assignee", "screen_slot_type", f'"{line.get("assignee")}" links to {asg.get("to")}; the assignee is a user')
            fl = slot_field(rep, p, "counter/document/line/flag", ln, lf, line.get("flag"), ["check"])
            if fl is not None and (fl.get("compute") is not None or fl.get("read_only") is True):
                rep.add("error", p, "counter/document/line/flag", "screen_slot_type", f'"{line.get("flag")}" is computed or read-only; the cashier cannot switch it')
            hl = slot_field(rep, p, "counter/document/line/hold", ln, lf, line.get("hold"), ["check"])
            if hl is not None and (hl.get("compute") is not None or hl.get("read_only") is True):
                rep.add("error", p, "counter/document/line/hold", "screen_slot_type", f'"{line.get("hold")}" is computed or read-only; the cashier cannot switch it')
        slot_field(rep, p, "counter/document/total", dn, df, doc.get("total"), NUMERIC_KINDS)
        slot_field(rep, p, "counter/document/change", dn, df, doc.get("change"), NUMERIC_KINDS)
        for i, x in enumerate(doc.get("summary") if isinstance(doc.get("summary"), list) else []):
            slot_field(rep, p, f"counter/document/summary/{i}", dn, df, x, NUMERIC_KINDS)
        slot_set(rep, p, "counter/document/set", dn, df, doc.get("set"))
        for i, x in enumerate(doc.get("checkout") if isinstance(doc.get("checkout"), list) else []):
            w = f"counter/document/checkout/{i}"
            fx = x.get("field") if isinstance(x, dict) else x
            if isinstance(x, dict):
                w = f"{w}/field"
            cf_ = slot_field(rep, p, w, dn, df, fx, CHECKOUT_KINDS)
            if cf_ is not None and (cf_.get("compute") is not None or cf_.get("read_only") is True):
                rep.add("error", p, w, "screen_slot_type", f'"{fx}" is computed or read-only; the cashier cannot fill it')
            if isinstance(x, dict) and "filter" in x:
                if cf_ is not None and cf_.get("type") != "link":
                    rep.add("error", p, f"counter/document/checkout/{i}/filter", "screen_slot_type", f'"{fx}" is not a link; only a link\'s picker takes a filter')
                parens(rep, p, f"counter/document/checkout/{i}/filter", x.get("filter"))
        if isinstance(b.get("customer"), dict):
            slot_field(rep, p, "counter/customer/field", dn, df, b["customer"].get("field"))
            if isinstance(b["customer"].get("table"), dict):
                check_counter_table(rep, p, b, b["customer"]["table"], dn, df, visible)
        if isinstance(b.get("print"), str):
            if not any(st == b["print"] and isinstance(d, dict) and d.get("model") == dn for (_a, _r, st, _p, d) in prints):
                rep.add("error", p, "counter/print", "unknown_print", f'"{b["print"]}" is not a print format of {dn}')
    pay = b.get("payments") if isinstance(b.get("payments"), dict) else None
    if pay is not None and dn:
        table = slot_field(rep, p, "counter/payments/table", dn, df, pay.get("table"), ["table"])
        pn, pm, pf = child_of(table, visible)
        if pn:
            method = slot_field(rep, p, "counter/payments/method", pn, pf, pay.get("method"))
            slot_field(rep, p, "counter/payments/amount", pn, pf, pay.get("amount"), NUMERIC_KINDS)
            slot_field(rep, p, "counter/payments/ref", pn, pf, pay.get("ref"))
            slot_field(rep, p, "counter/payments/party", pn, pf, pay.get("party"), NUMERIC_KINDS)
            slot_field(rep, p, "counter/payments/parties", dn, df, pay.get("parties"), NUMERIC_KINDS)
            if method is not None and method.get("type") == "select":
                opts = option_values(method)
                for i, x in enumerate(pay.get("methods") if isinstance(pay.get("methods"), list) else []):
                    if isinstance(x, str) and x not in opts:
                        rep.add("error", p, f"counter/payments/methods/{i}", "screen_slot_type", f'"{x}" is not an option of {pay.get("method")}')
    ses = b.get("session") if isinstance(b.get("session"), dict) else None
    if ses is not None:
        sn, sm, sf = slot_model(rep, p, "counter/session/model", ses, visible)
        if sn:
            if dn:
                l = slot_field(rep, p, "counter/session/link", dn, df, ses.get("link"), ["link"])
                if l is not None and l.get("to") != sn:
                    rep.add("error", p, "counter/session/link", "screen_slot_type", f'"{ses.get("link")}" links to {l.get("to")}; the session is {sn}')
            st = ses.get("state") if isinstance(ses.get("state"), dict) else {}
            f = slot_field(rep, p, "counter/session/state/field", sn, sf, st.get("field"), ["select", "data"])
            if f is not None and f.get("type") == "select":
                opts = option_values(f)
                for k in ("open", "closed"):
                    if isinstance(st.get(k), str) and st[k] not in opts:
                        rep.add("error", p, f"counter/session/state/{k}", "screen_slot_type", f'"{st[k]}" is not an option of {st.get("field")}')
            for i, x in enumerate(ses.get("open") if isinstance(ses.get("open"), list) else []):
                slot_field(rep, p, f"counter/session/open/{i}", sn, sf, x)
            slot_set(rep, p, "counter/session/set", sn, sf, ses.get("set"))
            parens(rep, p, "counter/session/filter", ses.get("filter"))
            cl = ses.get("close") if isinstance(ses.get("close"), dict) else None
            if cl is not None:
                cn2, cm2, cf2 = slot_model(rep, p, "counter/session/close/model", cl, visible)
                if cn2:
                    if cm2.get("is_submittable") is not True:
                        rep.add("error", p, "counter/session/close/model", "screen_not_submittable", f"{cn2} is not submittable; a session closes with a submitted document")
                    l = slot_field(rep, p, "counter/session/close/link", cn2, cf2, cl.get("link"), ["link"])
                    if l is not None and l.get("to") != sn:
                        rep.add("error", p, "counter/session/close/link", "screen_slot_type", f'"{cl.get("link")}" links to {l.get("to")}; the session is {sn}')
                    for i, x in enumerate(cl.get("fields") if isinstance(cl.get("fields"), list) else []):
                        slot_field(rep, p, f"counter/session/close/fields/{i}", cn2, cf2, x)
                    slot_set(rep, p, "counter/session/close/set", cn2, cf2, cl.get("set"))
    # contract 0039: available as a balance model per the open session (e.g. stock_balance per outlet)
    av = cat.get("available") if cat is not None and isinstance(cat.get("available"), dict) else None
    if av is not None and cat_name:
        where = "counter/catalogue/available"
        an, am, af = slot_model(rep, p, where + "/model", av, visible)
        if an:
            it = slot_field(rep, p, where + "/item", an, af, av.get("item"), ["link"])
            if it is not None and it.get("to") != cat_name:
                rep.add("error", p, where + "/item", "screen_slot_type", f'"{av.get("item")}" links to {it.get("to")}; the catalogue is {cat_name}')
            slot_field(rep, p, where + "/qty", an, af, av.get("qty"), NUMERIC_KINDS)
            match = av.get("match") if isinstance(av.get("match"), dict) else {}
            ses2 = b.get("session") if isinstance(b.get("session"), dict) else None
            if match and ses2 is None:
                rep.add("error", p, where + "/match", "screen_slot_type", "match compares with the open session; add the session slot")
            sn2 = sf2 = None
            if ses2 is not None and isinstance(ses2.get("model"), str) and ses2["model"] in visible:
                sn2, sf2 = ses2["model"], fields_of(visible[ses2["model"]][2])
            for k in sorted(match):
                slot_field(rep, p, f"{where}/match/{k}", an, af, k)
                if sn2:
                    slot_field(rep, p, f"{where}/match/{k}", sn2, sf2, match[k])


def check_counter_table(rep, p, b, t, dn, df, visible):
    """The customer.table slot (contract 0048 section 2)."""
    where = "counter/customer/table"
    tn, tm, tf = slot_model(rep, p, where + "/model", t, visible)
    lf = slot_field(rep, p, where + "/link", dn, df, t.get("link"), ["link"])
    if lf is not None and tn and lf.get("to") != tn:
        rep.add("error", p, where + "/link", "screen_slot_type", f'"{t.get("link")}" links to {lf.get("to")}; the table model is {tn}')
    slot_field(rep, p, where + "/guests", dn, df, t.get("guests"), NUMERIC_KINDS)
    slot_field(rep, p, where + "/bill", dn, df, t.get("bill"), ["check"])
    if not tn:
        return
    slot_field(rep, p, where + "/title", tn, tf, t.get("title"))
    slot_field(rep, p, where + "/area", tn, tf, t.get("area"))
    slot_field(rep, p, where + "/seats", tn, tf, t.get("seats"), NUMERIC_KINDS)
    match = t.get("match") if isinstance(t.get("match"), dict) else {}
    ses = b.get("session") if isinstance(b.get("session"), dict) else None
    if match and ses is None:
        rep.add("error", p, where + "/match", "screen_slot_type", "match compares with the open session; add the session slot")
    sn = sf = None
    if ses is not None and isinstance(ses.get("model"), str) and ses["model"] in visible:
        sn, sf = ses["model"], fields_of(visible[ses["model"]][2])
    for k in sorted(match):
        slot_field(rep, p, f"{where}/match/{k}", tn, tf, k)
        if sn:
            slot_field(rep, p, f"{where}/match/{k}", sn, sf, match[k])


def screen_model(rep, p, where, b, visible):
    mn = b.get("model")
    if not isinstance(mn, str):
        return None
    if mn not in visible:
        rep.add("error", p, where, "unknown_model", f'"{mn}" is not a model of this module or its requires{suggest(mn, visible)}')
        return None
    return mn, visible[mn][2]


def check_screen_entry(rep, p, b, visible):
    got = screen_model(rep, p, "entry/model", b, visible)
    if not got:
        return
    mn, m = got
    fields = {f["name"]: f for f in m.get("fields", []) if isinstance(f, dict) and "name" in f}
    for i, fn in enumerate(b.get("fields") if isinstance(b.get("fields"), list) else []):
        if not isinstance(fn, str):
            continue
        at = f"entry/fields/{i}"
        if fn not in fields:
            rep.add("error", p, at, "unknown_field", f'"{fn}" is not a field of {mn}{suggest(fn, fields)}')
        elif fields[fn].get("type") == "table":
            rep.add("error", p, at, "screen_slot_type", f'"{fn}" is a table; an entry screen takes plain fields')
        elif fields[fn].get("compute") is not None:
            rep.add("error", p, at, "screen_slot_type", f'"{fn}" is computed; nobody types it')
    st = {str(k): v for k, v in b["set"].items()} if isinstance(b.get("set"), dict) else {}
    for k in sorted(st):
        if k not in fields:
            rep.add("error", p, f"entry/set/{k}", "unknown_field", f'"{k}" is not a field of {mn}{suggest(k, fields)}')
            continue
        if fields[k].get("compute") is not None or fields[k].get("read_only") is True:
            rep.add("error", p, f"entry/set/{k}", "screen_slot_type", f'"{k}" is computed or read-only; set: cannot fill it')
            continue
        parens(rep, p, f"entry/set/{k}", st[k])
    if b.get("submit") is True and m.get("is_submittable") is not True:
        rep.add("error", p, "entry/submit", "screen_not_submittable", f"{mn} is not submittable; drop submit: true")


def check_work(rep, apps, name, a, first):
    man = a["manifest"] if isinstance(a["manifest"], dict) else {}
    listed = man.get("modules") if isinstance(man.get("modules"), dict) else {}
    units = set(closure(apps, [k for k in listed if k in apps and apps[k]["kind"] in ("module", "legacy")]))
    mine = sorted(n for n, (u, _) in first.items() if u in units)
    homes = {}
    for i, w in enumerate(man.get("work") if isinstance(man.get("work"), list) else []):
        w = w if isinstance(w, dict) else {}
        sn = w.get("screen")
        if not isinstance(sn, str):
            continue
        at = f"work/{i}"
        if sn not in first or first[sn][0] not in units:
            rep.add("error", a["app_path"], f"{at}/screen", "unknown_screen", f'"{sn}" is not a screen of this app\'s modules{suggest(sn, mine)}')
            continue
        sd = first[sn][1] if isinstance(first[sn][1], dict) else {}
        allowed = [r for r in (sd.get("roles") if isinstance(sd.get("roles"), list) else []) if isinstance(r, str)]
        wr = w.get("roles") if isinstance(w.get("roles"), list) else []
        for j, r in enumerate(wr):
            if isinstance(r, str) and r not in allowed:
                rep.add("error", a["app_path"], f"{at}/roles/{j}", "screen_role_not_allowed", f'screen {sn} allows only {", ".join(allowed)}; work: can narrow its roles, not add "{r}"')
        if w.get("home") is True:
            for r in [x for x in wr if isinstance(x, str)] or allowed:
                if r in homes:
                    rep.add("warn", a["app_path"], f"{at}/home", "duplicate_home", f"role {r} already lands on work/{homes[r]}; only the first home: true counts")
                else:
                    homes[r] = i


def inside(root, path):
    """path is root or below it (both absolute and normalised)."""
    rel = os.path.relpath(path, root)
    return rel != ".." and not rel.startswith(".." + os.sep)


def field_names(m):
    fields = m.get("fields") if isinstance(m, dict) and isinstance(m.get("fields"), list) else []
    return {f"{f['name']}" for f in fields if isinstance(f, dict) and "name" in f}


def check_prints(rep, V, allmodels, only, prints, site, letterheads, config):
    """Print formats and letterheads (contract 0008). Go template parse errors (template_error) are kernel only:
    this tool does not parse Go templates, so a template that does not parse passes here."""
    for app, uroot, stem, p, d in prints:
        if only and app and app not in only:
            continue
        schema_errors(rep, V, "print", p, d)
        raw = d if isinstance(d, dict) else {}
        if not isinstance(raw.get("name"), str) or raw["name"] != stem:
            rep.add("error", p, "name", "name_mismatch", f'print name "{raw.get("name")}" must match the file name "{stem}"')
        model = raw["model"] if isinstance(raw.get("model"), str) else ""
        if "model" in raw and model not in allmodels:
            rep.add("error", p, "model", "unknown_model", f'"{model}" is not a model{suggest(model, allmodels)}')
        related = raw["related"] if isinstance(raw.get("related"), dict) else {}
        for rn in sorted(related):
            rel = related[rn] if isinstance(related[rn], dict) else {}
            rmodel = rel["model"] if isinstance(rel.get("model"), str) else ""
            if rmodel not in allmodels:
                if rmodel:
                    rep.add("error", p, f"related/{rn}/model", "unknown_model", f'"{rmodel}" is not a model{suggest(rmodel, allmodels)}')
                continue
            rel_fields = field_names(allmodels[rmodel][2]) | SYSTEM_FIELDS
            match = rel["match"] if isinstance(rel.get("match"), dict) else {}
            for k in sorted(match):
                if k not in rel_fields:
                    rep.add("error", p, f"related/{rn}/match/{k}", "unknown_field", f'"{k}" is not a field of {rmodel}')
                dv = match[k]
                if isinstance(dv, str) and model in allmodels and dv not in field_names(allmodels[model][2]) | SYSTEM_FIELDS:
                    rep.add("error", p, f"related/{rn}/match/{k}", "unknown_field", f'"{dv}" is not a field of {model}')
        check_print_template(rep, p, raw, os.path.abspath(uroot))
    for org in sorted(letterheads) if site else ():
        p, d = letterheads[org]
        logo = d.get("logo") if isinstance(d, dict) else None
        if not isinstance(logo, str) or not logo:
            continue
        sdir = os.path.abspath(site)
        path = os.path.normpath(os.path.join(sdir, logo))
        if os.path.isabs(logo) or not inside(sdir, path):
            rep.add("error", p, "logo", "logo_missing", f'logo "{logo}" must be a file inside the site folder {os.path.relpath(sdir, rep.root)}')
        elif not os.path.isfile(path):
            rep.add("error", p, "logo", "logo_missing", f'logo file "{logo}" does not exist in {os.path.relpath(sdir, rep.root)}')
    cp, cfg = config if site and config else (None, None)
    orgs = cfg.get("orgs") if isinstance(cfg, dict) and isinstance(cfg.get("orgs"), dict) else {}
    for oid in sorted(o for o in orgs if isinstance(orgs[o], dict)):
        if oid not in letterheads:
            rep.add("warn", cp, f"orgs/{oid}", "letterhead_missing", f'org "{oid}" has no letterheads/{oid}.rk; its documents print without address, bank or signatory')


def check_print_template(rep, p, raw, uroot):
    t = raw.get("template")
    if not isinstance(t, str) or not t:
        return  # the schema reports it
    path = os.path.normpath(t) if os.path.isabs(t) else os.path.abspath(os.path.join(os.path.dirname(p), t))
    if os.path.isabs(t) or not inside(uroot, path):
        rep.add("error", p, "template", "template_outside", f'template "{t}" must stay inside {os.path.relpath(uroot, rep.root)}')
        return
    try:
        with open(path, "rb") as fh:
            fh.read()
    except OSError:
        rep.add("error", p, "template", "template_missing", f'template file "{t}" does not exist')

# ---------- connector field mappings (contract 0081 §3); mirrors kernel/internal/meta/validate_mapping.go
MAPPING_NUMBER = {"int", "float", "currency", "percent", "rating", "money"}
MAPPING_TEXT = {"data", "text", "select", "link", "date", "datetime", "phone"}
CEL_TEXT_LIT = re.compile(r"""^(?:'([^'\\]*)'|"([^"\\]*)")$""")
CEL_NUMBER_LIT = re.compile(r"^-?[0-9]+(?:\.[0-9]+)?$")
MAPPING_SOURCE_REF = re.compile(r"\bsource\.([A-Za-z_][A-Za-z0-9_]*)")
LITERAL_WORD = {"text": "text", "number": "a number", "bool": "true/false"}


def load_mappings(rep, mappings, app, root):
    """Mapping files (contract 0081 §1) in <root>/mappings of a unit (app set) or of the site (app "")."""
    for st, p in rkfile.listdir(os.path.join(root, "mappings")):
        d = rep.load(p)
        if d is not None:
            mappings.append((app, st, p, d))


def resolve_mappings(mappings):
    """By name: a site mapping replaces a unit's; of two units the first keeps the name."""
    out = {}
    for m in mappings:
        old = out.get(m[1])
        if old is None or (m[0] == "" and old[0] != ""):
            out[m[1]] = m
    return out


def mapping_source(d):
    """(is_trigger, "<connector>.<trigger or action>") of a mapping's source."""
    src = d.get("source") if isinstance(d, dict) and isinstance(d.get("source"), dict) else {}
    s = lambda k: src.get(k) if isinstance(src.get(k), str) else ""
    trig = s("trigger")
    return trig != "", s("connector") + "." + (trig if trig else s("action"))


def connector_source_fields(c, trigger, action):
    """The declared keys (file order) of a trigger's emit: or an action's output:, or None."""
    lst, key, name = ("triggers", "emit", trigger) if trigger else ("actions", "output", action)
    for x in c.get(lst, []) if isinstance(c.get(lst), list) else []:
        if isinstance(x, dict) and x.get("name") == name:
            return list(x[key]) if isinstance(x.get(key), dict) else None
    return None


def cel_literal(expr):
    e = expr.strip()
    m = CEL_TEXT_LIT.match(e)
    if m:
        return "text", (m.group(1) or "") + (m.group(2) or "")
    if CEL_NUMBER_LIT.match(e):
        return "number", e
    if e in ("true", "false"):
        return "bool", e
    return None, None


def yaml_literal(v):
    if isinstance(v, str):
        return "text", v
    if isinstance(v, bool):
        return "bool", str(v).lower()
    if isinstance(v, (int, float)):
        return "number", str(v)
    return None, None


def mapping_options(target, f, overlays):
    out = [o["value"] for o in f.get("options", []) if isinstance(o, dict) and isinstance(o.get("value"), str)] if isinstance(f.get("options"), list) else []
    o = overlays.get(target, (None, None))[1]
    if isinstance(o, dict) and o.get("model") == target and isinstance(o.get("options"), dict):
        extra = o["options"].get(f.get("name"))
        out += [x["value"] for x in extra if isinstance(x, dict) and isinstance(x.get("value"), str)] if isinstance(extra, list) else []
    return out


def check_mappings(rep, V, allmodels, only, mappings, conns, overlays):
    seen = {}
    for app, stem, p, d in mappings:
        first, dup = None, False
        if app != "":
            dup = stem in seen
            first = seen.get(stem)
            if not dup:
                seen[stem] = app
        if only and app not in only:
            continue
        if dup:
            rep.add("error", p, "(root)", "duplicate_mapping", f'mapping "{stem}" is already shipped by {first}; a site file mappings/{stem}.rk may replace it, a second unit may not')
            continue
        check_mapping(rep, V, allmodels, stem, p, d, conns, overlays)


def check_mapping(rep, V, allmodels, stem, p, d, conns, overlays):
    schema_errors(rep, V, "mapping", p, d)
    if not isinstance(d, dict):
        return
    if d.get("name") != stem:
        rep.add("error", p, "name", "name_mismatch", f'mapping name "{d.get("name")}" must match the file name "{stem}"')
    declared, src = None, d.get("source")
    if isinstance(src, dict) and conns and isinstance(src.get("connector"), str):
        cn = src["connector"]
        trig, act = src.get("trigger"), src.get("action")
        if cn not in conns:
            rep.add("error", p, "source/connector", "unknown_connector", f'"{cn}" is not a connector{suggest(cn, sorted(conns))}')
        elif isinstance(trig, str):
            c = conns[cn][1]
            if trig not in [t.get("name") for t in c.get("triggers", []) if isinstance(t, dict)] if isinstance(c, dict) and isinstance(c.get("triggers"), list) else True:
                rep.add("error", p, "source/trigger", "unknown_trigger", f'connector {cn} has no trigger "{trig}"')
            else:
                declared = connector_source_fields(c, trig, "")
        elif isinstance(act, str):
            c = conns[cn][1]
            if act not in [t.get("name") for t in c.get("actions", []) if isinstance(t, dict)] if isinstance(c, dict) and isinstance(c.get("actions"), list) else True:
                rep.add("error", p, "source/action", "unknown_action", f'connector {cn} has no action "{act}"')
            else:
                declared = connector_source_fields(c, "", act)
    target = d.get("target")
    if not isinstance(target, str):
        return
    if target not in allmodels:
        rep.add("error", p, "target", "unknown_model", f'"{target}" is not a model{suggest(target, sorted(allmodels))}')
        return
    tm = allmodels[target][2]
    fmap = {}
    for f in tm.get("fields", []) if isinstance(tm.get("fields"), list) else []:
        if isinstance(f, dict) and "name" in f:
            fmap[str(f["name"])] = f
    fields = d.get("fields") if isinstance(d.get("fields"), dict) else None
    source_name = mapping_source(d)[1]

    def refs(where, expr):
        if not isinstance(expr, str):
            return
        parens(rep, p, where, expr)
        if declared is None:
            return
        for ref in dict.fromkeys(MAPPING_SOURCE_REF.findall(expr)):
            if ref not in declared:
                rep.add("error", p, where, "mapping_source_field", f'"{ref}" is not a field of {source_name}{suggest(ref, sorted(declared))}')

    def literal(where, fk, f, val, expr):
        kind, lit = yaml_literal(val)
        if isinstance(val, str) and expr:
            kind, lit = cel_literal(val)
        if kind is None:
            return
        t = f.get("type") if isinstance(f.get("type"), str) else ""
        fits = True
        if t in MAPPING_NUMBER:
            fits = kind == "number"
        elif t == "check":
            fits = kind == "bool"
        elif t in MAPPING_TEXT:
            fits = kind == "text"
        if not fits:
            rep.add("error", p, where, "mapping_field_type", f'"{fk}" is a {t} field: {LITERAL_WORD[kind]} does not fit')
            return
        if kind == "text" and t == "select":
            opts = mapping_options(target, f, overlays)
            if opts and lit not in opts:
                rep.add("error", p, where, "mapping_option", f'"{lit}" is not an option of {fk} ({", ".join(opts)})')

    for fk in sorted(fields or {}):
        w = "fields/" + fk
        val = fields[fk]
        f = fmap.get(fk)
        writable = f is not None
        if f is None:
            rep.add("error", p, w, "unknown_field", f'"{fk}" is not a field of {target}')
        elif f.get("type") == "table" or f.get("compute"):
            rep.add("error", p, w, "mapping_field_type", f'"{fk}" is a {"table" if f.get("type") == "table" else "computed"} field: a mapping cannot write it')
            writable = False
        if isinstance(val, dict):
            refs(w + "/from", val.get("from"))
        else:
            refs(w, val)
        if not writable:
            continue
        if isinstance(val, dict):
            values = val.get("values") if isinstance(val.get("values"), dict) else {}
            for k in sorted(values):
                literal(f"{w}/values/{k}", fk, f, values[k], False)
            if "default" in val:
                literal(w + "/default", fk, f, val["default"], False)
            continue
        literal(w, fk, f, val, True)
    key = d.get("key")
    if isinstance(key, str):
        if key not in fmap:
            rep.add("error", p, "key", "unknown_field", f'"{key}" is not a field of {target}')
        elif key not in (fields or {}):
            rep.add("error", p, "key", "mapping_key", f'key "{key}" is not one of the mapped fields')
        elif fmap[key].get("unique") is not True:
            rep.add("warn", p, "key", "mapping_key_unique", f'key "{key}" is not unique: true on {target}; two records may share it and the first found is updated')
    if fields is not None:
        done = set()
        for f in tm.get("fields", []) if isinstance(tm.get("fields"), list) else []:
            n = f.get("name") if isinstance(f, dict) else None
            if not isinstance(n, str) or n in done:
                continue
            done.add(n)
            if n in fields or f.get("required") is not True or f.get("default") not in (None, "") or f.get("compute") or f.get("type") == "table":
                continue
            rep.add("error", p, "fields", "mapping_required", f'required field "{n}" of {target} is not mapped: a new record would be refused')


def check_mapping_step(rep, p, w, st, mappings, on):
    name = st.get("map")
    if not isinstance(name, str):
        return
    m = mappings.get(name)
    if m is None:
        rep.add("error", p, f"{w}/map", "unknown_mapping", f'"{name}" is not a mapping{suggest(name, sorted(mappings))}')
        return
    is_trig, source = mapping_source(m[3])
    if "from" not in st and (not is_trig or on != source):
        rep.add("error", p, f"{w}/map", "mapping_source_mismatch", f'mapping {name} reads {source} but this flow runs on {on or "no connector trigger"}; add from: or use a mapping of that trigger')



# ---------- reports (contract 0120); mirrors kernel/internal/meta/reports.go
REPORT_AXIS_TYPES = {"data", "int", "check", "select", "link", "date", "datetime", "rating", "email", "phone", "npwp", "barcode", "time"}
REPORT_VALUE_TYPES = {"currency", "int", "float", "percent"}
REPORT_DATE_DEFAULTS = ("today", "month_start", "year_start")
ISO_DATE = re.compile(r"^[0-9]{4}-[0-9]{2}-[0-9]{2}$")


def load_reports(rep, reports, app, root):
    """Report files (contract 0120) in <root>/reports of a unit (app set) or of the site (app "")."""
    for st, p in rkfile.listdir(os.path.join(root, "reports")):
        d = rep.load(p)
        if d is not None:
            reports.append((app, st, p, d))


def report_system_axis(m, name):
    if name in ("created_at", "modified_at"):
        return "datetime"
    if name == "created_by":
        return "data"
    if name in ("status", "docstatus") and isinstance(m, dict) and m.get("is_submittable") is True:
        return "data"
    return None


def report_default_problem(typ, d, options):
    is_bool = isinstance(d, bool)
    if typ == "int":
        return "" if (isinstance(d, int) and not is_bool) or (isinstance(d, float) and d.is_integer() and abs(d) < 1e15) else "is not a whole number"
    if typ in ("number", "currency"):
        return "" if isinstance(d, (int, float)) and not is_bool else "is not a number"
    if typ == "check":
        return "" if is_bool else "is not true or false"
    if typ == "date":
        return "" if isinstance(d, str) and (d in REPORT_DATE_DEFAULTS or ISO_DATE.match(d)) else "is not a date (YYYY-MM-DD, today, month_start or year_start)"
    if typ == "select":
        s = d if isinstance(d, str) else ""
        for o in options:
            if isinstance(o, dict) and isinstance(o.get("value"), str) and o["value"] == s and s != "":
                return ""
        return "is not one of the options"
    return "" if isinstance(d, str) else "is not text"


def check_reports(rep, V, allmodels, only, reports):
    seen = {}
    for app, stem, p, d in reports:
        first, dup = None, False
        if app != "":
            dup = stem in seen
            first = seen.get(stem)
            if not dup:
                seen[stem] = app
        if only and app not in only:
            continue
        if dup:
            rep.add("error", p, "(root)", "duplicate_report", f'report "{stem}" is already shipped by {first}; a site file reports/{stem}.rk may replace it, a second unit may not')
            continue
        check_report(rep, V, allmodels, stem, p, d)


def check_report(rep, V, allmodels, stem, p, d):
    schema_errors(rep, V, "report", p, d)
    if not isinstance(d, dict):
        return
    if d.get("name") != stem:
        rep.add("error", p, "name", "name_mismatch", f'report name "{d.get("name")}" must match the file name "{stem}"')
    if d.get("type") == "pivot":
        check_pivot_report(rep, allmodels, p, d)
    elif d.get("type") == "query":
        check_query_report(rep, allmodels, p, d)


def _lst(x):
    return x if isinstance(x, list) else []


def check_pivot_report(rep, allmodels, p, d):
    model = d.get("model")
    if not isinstance(model, str):
        return
    if model not in allmodels:
        rep.add("error", p, "model", "unknown_model", f'"{model}" is not a model{suggest(model, sorted(allmodels))}')
        return
    m = allmodels[model][2]
    if isinstance(m, dict) and m.get("is_child") is True:
        rep.add("error", p, "model", "report_child_model", f"{model} is a child model: its rows are read through their parent; report on the parent or write a query report")
        return
    if isinstance(m, dict) and m.get("single") is True:
        rep.add("error", p, "model", "report_single_model", f"{model} is a single (settings) model: it holds one record, so there is nothing to pivot; read it in a query report (contract 0112)")
        return
    parens(rep, p, "filter", d.get("filter"))
    fmap = {}
    for f in _lst(m.get("fields") if isinstance(m, dict) else None):
        if isinstance(f, dict) and "name" in f:
            fmap[str(f["name"])] = f
    used = {}
    for key in ("rows", "columns"):
        for i, a in enumerate(_lst(d.get(key))):
            if not isinstance(a, str):
                continue
            w = f"{key}/{i}"
            name, _, grain = a.partition(":")
            if name in fmap:
                typ = fmap[name].get("type") if isinstance(fmap[name].get("type"), str) else ""
            elif report_system_axis(m, name):
                typ = report_system_axis(m, name)
            else:
                rep.add("error", p, w, "unknown_field", f'"{name}" is not a field of {model}')
                continue
            if typ not in REPORT_AXIS_TYPES:
                rep.add("error", p, w, "report_axis_type", f'"{name}" is a {typ} field: rows and columns group by a select, link, yes/no, number, date or short text (data) field')
                continue
            if grain and typ not in ("date", "datetime"):
                rep.add("error", p, w, "report_grain", f'"{name}" is a {typ} field: a grain (:{grain}) is only for a date field')
            if name in used:
                rep.add("error", p, w, "report_axis_duplicate", f'"{name}" is already used at {used[name]}')
                continue
            used[name] = w
    for i, x in enumerate(_lst(d.get("values"))):
        if not isinstance(x, str):
            continue
        kind, sep, field = x.partition(":")
        if not sep or kind == "count":
            continue
        w = f"values/{i}"
        if field not in fmap:
            rep.add("error", p, w, "unknown_field", f'"{field}" is not a field of {model}')
            continue
        t = fmap[field].get("type") if isinstance(fmap[field].get("type"), str) else ""
        if t not in REPORT_VALUE_TYPES:
            rep.add("error", p, w, "report_value_type", f'{kind} needs a number field (currency, int, float, percent); "{field}" is {t}')


def check_query_report(rep, allmodels, p, d):
    for i, m in enumerate(_lst(d.get("models"))):
        if isinstance(m, str) and m not in allmodels:
            rep.add("error", p, f"models/{i}", "unknown_model", f'"{m}" is not a model{suggest(m, sorted(allmodels))}')
        elif isinstance(m, str) and is_virtual(allmodels, m):  # contract 0157 §5
            rep.add("error", p, f"models/{i}", "virtual_write", virtual_write_msg(m, "a query report has no view of it to read"))
    declared, order, at = set(), [], {}
    for i, x in enumerate(_lst(d.get("params"))):
        pm = x if isinstance(x, dict) else {}
        name = pm.get("name")
        if not isinstance(name, str):
            continue
        w = f"params/{i}"
        if name in declared:
            rep.add("error", p, w + "/name", "report_param_duplicate", f'parameter "{name}" is declared twice')
            continue
        declared.add(name)
        order.append(name)
        at[name] = i
        typ = pm.get("type") if isinstance(pm.get("type"), str) else ""
        if typ == "select" and not _lst(pm.get("options")):
            rep.add("error", p, w, "report_param_options", f'select parameter "{name}" needs options')
        elif typ == "link":
            to = pm.get("to")
            if not isinstance(to, str):
                rep.add("error", p, w, "report_param_link", f'link parameter "{name}" needs to: (the model it names a record of)')
            elif to not in allmodels:
                rep.add("error", p, w + "/to", "unknown_model", f'"{to}" is not a model{suggest(to, sorted(allmodels))}')
        if pm.get("default") is not None:
            why = report_default_problem(typ, pm["default"], _lst(pm.get("options")))
            if why:
                rep.add("error", p, w + "/default", "report_param_default", f'default of "{name}" {why}')
    q = d.get("query")
    if isinstance(q, str):
        reason, used = check_report_query(q)
        if reason:
            rep.add("error", p, "query", "report_query", f"the statement is not allowed: {reason} (contract 0120 \u00a73)")
        else:
            for n in used:
                if n not in declared:
                    rep.add("error", p, "query", "report_param_unknown", f":{n} is not a declared parameter{suggest(n, order)}")
            for n in order:
                if n not in used:
                    rep.add("warn", p, f"params/{at[n]}", "report_param_unused", f'parameter "{n}" is not used by the statement')
    cols = set()
    for i, x in enumerate(_lst(d.get("columns"))):
        cm = x if isinstance(x, dict) else {}
        name = cm.get("name")
        if not isinstance(name, str):
            continue
        w = f"columns/{i}"
        if name in cols:
            rep.add("error", p, w + "/name", "report_column_duplicate", f'column "{name}" is listed twice')
            continue
        cols.add(name)
        fmt_ = cm.get("format") if isinstance(cm.get("format"), str) and cm.get("format") else "text"
        if fmt_ == "link":
            to = cm.get("to")
            if not isinstance(to, str):
                rep.add("error", p, w, "report_column_link", f'link column "{name}" needs to: (the model it names a record of)')
            elif to not in allmodels:
                rep.add("error", p, w + "/to", "unknown_model", f'"{to}" is not a model{suggest(to, sorted(allmodels))}')
        if cm.get("total") is True and fmt_ not in ("int", "number", "currency"):
            rep.add("error", p, w + "/total", "report_column_total", f'column "{name}" is {fmt_}: only an int, number or currency column has a total')



# ---------- app tests (contract 0137); mirrors kernel/internal/meta/tests.go
TEST_VERBS = ("create", "update", "submit", "cancel", "amend", "delete", "action", "transition", "assign", "run_jobs", "check", "count", "ledger", "notice")
TEST_STEP_KEYS = {
    "create": ("set", "as", "submit", "force", "user", "error"),
    "update": ("set", "user", "error"),
    "submit": ("force", "user", "error"),
    "cancel": ("user", "error"),
    "amend": ("as", "user", "error"),
    "delete": ("user", "error"),
    "action": ("on", "args", "user", "error"),
    "transition": ("on", "set", "user", "error"),
    "assign": ("to", "due", "note", "user", "error"),
    "run_jobs": (),
    "check": ("fields",),
    "count": ("match", "where", "equals"),
    "ledger": ("sum", "by", "match", "where", "equals"),
    "notice": ("record", "to", "text", "equals"),
}
TEST_STEP_NEEDS = {"action": ("on",), "transition": ("on",), "check": ("fields",), "count": ("equals",), "ledger": ("sum", "equals"), "assign": ("to",)}
TEST_REF_VERBS = ("update", "submit", "cancel", "amend", "delete", "check", "assign")
TEST_SUM_TYPES = ("currency", "int", "float", "percent")


def load_tests(rep, tests, app, root):
    """Test files (contract 0137) in <root>/tests of a unit (app set) or of the site (app "")."""
    for st, p in rkfile.listdir(os.path.join(root, "tests")):
        d = rep.load(p)
        if d is not None:
            tests.append((app, st, p, d))


def check_tests(rep, V, apps, allmodels, only, tests):
    units = {n for n, a in apps.items() if a["kind"] != "site"}
    for app, stem, p, d in tests:
        if only and app not in only:
            continue
        check_test(rep, V, units, allmodels, stem, p, d)


def test_a(verb):
    return ("an " if verb[0] in "aeiou" else "a ") + verb


def test_is_int(x):
    return (isinstance(x, int) and not isinstance(x, bool)) or (isinstance(x, float) and x.is_integer() and abs(x) < 1e15)


def test_is_num(x):
    return isinstance(x, (int, float)) and not isinstance(x, bool)


def test_kernel_fields(m):
    out = {"name", "created_at", "modified_at", "created_by"}
    if isinstance(m, dict) and m.get("is_submittable") is True:
        out |= {"docstatus", "status"}
    return out


def test_fields(m):
    out = {}
    for f in _lst(m.get("fields") if isinstance(m, dict) else None):
        if isinstance(f, dict) and isinstance(f.get("name"), str):
            out[f["name"]] = f
    return out


def check_test(rep, V, units, allmodels, stem, p, d):
    schema_errors(rep, V, "test", p, d)
    if not isinstance(d, dict):
        return
    if d.get("name") != stem:
        rep.add("error", p, "name", "name_mismatch", f'test name "{d.get("name")}" must match the file name "{stem}"')
    for i, n in enumerate(_lst(d.get("needs"))):
        if isinstance(n, str) and n not in units:
            rep.add("error", p, f"needs/{i}", "test_unknown_unit", f'"{n}" is neither a module nor an app{suggest(n, sorted(units))}')
    for i, f in enumerate(_lst(d.get("fixtures"))):
        if not isinstance(f, str):
            continue
        if os.path.isabs(f):
            rep.add("error", p, f"fixtures/{i}", "test_fixtures_missing", f'"{f}" is absolute: give the path relative to this file')
        elif not os.path.exists(os.path.join(os.path.dirname(p), f)):
            rep.add("error", p, f"fixtures/{i}", "test_fixtures_missing", f'"{f}" does not exist next to this file')
    recs = d.get("records")
    if isinstance(recs, dict):
        for mn in sorted(recs):
            if mn not in allmodels:
                rep.add("error", p, f"records/{mn}", "unknown_model", f'"{mn}" is not a model{suggest(mn, sorted(allmodels))}')
    members = set()
    for m in _lst(d.get("members")):
        if isinstance(m, dict) and isinstance(m.get("email"), str):
            members.add(m["email"].strip().lower())
    seen = set()
    bound = {}
    for i, c in enumerate(_lst(d.get("cases"))):
        if not isinstance(c, dict):
            continue
        n = c.get("name")
        if isinstance(n, str):
            if n in seen:
                rep.add("error", p, f"cases/{i}/name", "test_duplicate_case", f'another case of this file is named "{n}"')
            seen.add(n)
        for j, s in enumerate(_lst(c.get("steps"))):
            if isinstance(s, dict):
                check_test_step(rep, allmodels, p, f"cases/{i}/steps/{j}", s, members, bound)


def test_ref(rep, allmodels, p, w, ref, bound):
    """The model a reference names ("" when unknown), reporting an unknown model or name."""
    if not isinstance(ref, str):
        return ""
    if "/" in ref:
        mn = ref.split("/", 1)[0]
        if mn not in allmodels:
            rep.add("error", p, w, "unknown_model", f'"{mn}" is not a model{suggest(mn, sorted(allmodels))}')
            return ""
        return mn
    if ref not in bound:
        rep.add("error", p, w, "test_unknown_ref", f'"{ref}" is not bound by an earlier as:')
        return ""
    return bound[ref]


def test_user(rep, p, w, u, members):
    if isinstance(u, str) and u != "owner" and u.strip().lower() not in members:
        rep.add("error", p, w, "test_unknown_user", f'"{u}" is neither owner nor a member of this file (members:)')


def test_dollars(rep, p, w, x, bound):
    """$name and $name.field strings inside a value must name a bound record ($today and $$ excepted)."""
    if isinstance(x, dict):
        for k in sorted(x):
            test_dollars(rep, p, f"{w}/{k}", x[k], bound)
    elif isinstance(x, list):
        for i, v in enumerate(x):
            test_dollars(rep, p, f"{w}/{i}", v, bound)
    elif isinstance(x, str) and x.startswith("$") and not x.startswith("$$"):
        name = x[1:].split(".", 1)[0]
        if name != "today" and name not in bound:
            rep.add("error", p, w, "test_unknown_ref", f'"{x}": "{name}" is not bound by an earlier as:')


def test_no_value(field, typ):
    """A check, match or by: on a field without a value to compare (a password is read back as "", 0111 §2)."""
    return f'"{field}" is a {typ} field: a test cannot compare it (a password is never read back, a heading has no value)'


def check_test_step(rep, allmodels, p, w, s, members, bound):
    verbs = [k for k in TEST_VERBS if k in s and not (k == "submit" and isinstance(s[k], bool))]
    if not verbs:
        rep.add("error", p, w, "test_step_verb", "a step needs one verb: " + ", ".join(TEST_VERBS))
        return
    if len(verbs) > 1:
        rep.add("error", p, w, "test_step_verb", f'a step has one verb; this one has {", ".join(verbs)}')
        return
    verb = verbs[0]
    for k in sorted(s):
        if k != verb and k not in TEST_STEP_KEYS[verb]:
            rep.add("error", p, f"{w}/{k}", "test_step_key", f"{k} is not a key of {test_a(verb)} step")
    for k in TEST_STEP_NEEDS.get(verb, ()):
        if k not in s:
            rep.add("error", p, w, "test_step_key", f"{test_a(verb)} step needs {k}:")
    if "user" in s and "user" in TEST_STEP_KEYS[verb]:
        test_user(rep, p, f"{w}/user", s["user"], members)
    if verb in ("notice", "assign") and "to" in s:
        test_user(rep, p, f"{w}/to", s["to"], members)
    model = ""
    if verb in ("create", "count", "ledger"):
        mn = s[verb]
        if isinstance(mn, str):
            if mn in allmodels:
                model = mn
            else:
                rep.add("error", p, f"{w}/{verb}", "unknown_model", f'"{mn}" is not a model{suggest(mn, sorted(allmodels))}')
    elif verb in TEST_REF_VERBS:
        model = test_ref(rep, allmodels, p, f"{w}/{verb}", s[verb], bound)
    elif verb in ("action", "transition") and "on" in s:
        model = test_ref(rep, allmodels, p, f"{w}/on", s["on"], bound)
    m = allmodels[model][2] if model else None
    fmap = test_fields(m) if model else {}
    if model and (verb in ("submit", "cancel", "amend") or (verb == "create" and s.get("submit") is True)):
        if not (isinstance(m, dict) and m.get("is_submittable") is True):
            key = "submit" if verb == "create" else verb
            rep.add("error", p, f"{w}/{key}", "test_not_submittable", f"{model} is not submittable: it has no submit, cancel or amend")
    if verb == "action" and model and isinstance(s.get("action"), str):
        names = [a.get("name") for a in _lst(m.get("actions") if isinstance(m, dict) else None) if isinstance(a, dict) and isinstance(a.get("name"), str)]
        if s["action"] not in names:
            rep.add("error", p, f"{w}/action", "unknown_action", f'"{s["action"]}" is not an action of {model}{suggest(s["action"], sorted(names))}')
    if verb == "transition" and model and isinstance(s.get("transition"), str):
        wf = m.get("workflow") if isinstance(m, dict) else None
        names = [t.get("name") for t in _lst(wf.get("transitions") if isinstance(wf, dict) else None) if isinstance(t, dict) and isinstance(t.get("name"), str)]
        if s["transition"] not in names:
            rep.add("error", p, f"{w}/transition", "workflow_step_unknown", f'"{s["transition"]}" is not a transition of {model}{suggest(s["transition"], sorted(names))}')
    if model:
        known = set(fmap) | test_kernel_fields(m)
        for key in ("set", "fields", "match"):
            if key in TEST_STEP_KEYS[verb] and isinstance(s.get(key), dict):
                for k in sorted(s[key]):
                    if k not in known:
                        rep.add("error", p, f"{w}/{key}/{k}", "unknown_field", f'"{k}" is not a field of {model}{suggest(k, sorted(known))}')
                    elif key != "set" and k in fmap and fmap[k].get("type") in ("heading", "password"):
                        rep.add("error", p, f"{w}/{key}/{k}", "no_value_field", test_no_value(k, fmap[k]["type"]))
        if verb == "ledger" and isinstance(s.get("sum"), str):
            f = fmap.get(s["sum"])
            if f is None:
                rep.add("error", p, f"{w}/sum", "unknown_field", f'"{s["sum"]}" is not a field of {model}{suggest(s["sum"], sorted(fmap))}')
            elif f.get("type") not in TEST_SUM_TYPES:
                rep.add("error", p, f"{w}/sum", "test_sum_field", f'"{s["sum"]}" is a {f.get("type")} field: a ledger sums a currency, int, float or percent field')
        if verb == "ledger" and isinstance(s.get("by"), str) and s["by"] not in known:
            rep.add("error", p, f"{w}/by", "unknown_field", f'"{s["by"]}" is not a field of {model}{suggest(s["by"], sorted(known))}')
        elif verb == "ledger" and isinstance(s.get("by"), str) and s["by"] in fmap and fmap[s["by"]].get("type") in ("heading", "password"):
            rep.add("error", p, f"{w}/by", "no_value_field", test_no_value(s["by"], fmap[s["by"]]["type"]))
    if "equals" in s and "equals" in TEST_STEP_KEYS[verb]:
        eq = s["equals"]
        if verb in ("count", "notice") and not (test_is_int(eq) and eq >= 0):
            rep.add("error", p, f"{w}/equals", "test_equals", f"equals of a {verb} step is a whole number of at least 0")
        elif verb == "ledger" and "by" in s and not isinstance(eq, dict):
            rep.add("error", p, f"{w}/equals", "test_equals", "with by:, equals maps each value of the field to its sum")
        elif verb == "ledger" and "by" not in s and not test_is_num(eq):
            rep.add("error", p, f"{w}/equals", "test_equals", "without by:, equals is the one sum expected")
    if "where" in s and "where" in TEST_STEP_KEYS[verb]:
        parens(rep, p, f"{w}/where", s["where"])
    if verb == "notice" and "record" in s:
        test_ref(rep, allmodels, p, f"{w}/record", s["record"], bound)
    for key in ("set", "args", "fields", "match"):
        if key in s and key in TEST_STEP_KEYS[verb]:
            test_dollars(rep, p, f"{w}/{key}", s[key], bound)
    if verb in ("create", "amend") and isinstance(s.get("as"), str):
        bound[s["as"]] = model


if __name__ == "__main__":
    args, opts = [], {"--site": None, "--connectors": None, "--modules": None}
    it = iter(sys.argv[1:])
    for a in it:
        if a in opts:
            opts[a] = next(it, None)
        elif a.split("=", 1)[0] in opts:
            opts[a.split("=", 1)[0]] = a.split("=", 1)[1]
        else:
            args.append(a)
    root = args[0] if args else "apps"
    if opts["--site"] and os.path.isfile(os.path.join(opts["--site"], "rangka.lock")):
        # contract 0004: package units live in the package cache, which this validator does not read
        print("note: the site has a rangka.lock; package units are not checked here (models they provide may show as unknown); run `rangka validate` for the full check", file=sys.stderr)
    sys.exit(1 if validate(root, set(args[1:]) or None, opts["--site"], opts["--connectors"], opts["--modules"]).print() else 0)

