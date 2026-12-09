#!/usr/bin/env python3
"""Missing-translation report for the web app's UI strings (contract 0125 §5).

Every UI string of web/app and the design system goes through T("<Indonesian text>") (or RangkaI18n.t). The English
catalogue is web/app/i18n/en.js, keyed by the Indonesian text. This tool lists:

  missing      strings the code uses that have no English entry (they show in Indonesian to an English reader)
  unused       entries no code uses any more
  placeholders entries whose English drops or adds a {name} placeholder

  python3 tools/i18n_report.py            # the report; exit 0
  python3 tools/i18n_report.py --strict   # exit 1 when something is missing or a placeholder differs (CI, node test)
  python3 tools/i18n_report.py --json
  python3 tools/i18n_report.py --merge new.json   # add {"Indonesian": "English"} entries to en.js, sorted

The .rk labels of apps, modules and the site have their own report: `rangka translations missing` and, for an
owner, GET /api/v1/translations/missing.
"""
import argparse
import glob
import json
import os
import re
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
APP = os.path.join(ROOT, "web", "app")
CATALOGUE = os.path.join(APP, "i18n", "en.js")
SOURCES = sorted(f for f in glob.glob(os.path.join(APP, "*.js")) if not f.endswith("i18n.js")) + [os.path.join(ROOT, "web", "design-system", "bundle.js")]
CALL = re.compile(r'(?:\bT|\btr|RangkaI18n\.t|\bI\.t)\(\s*("(?:[^"\\\n]|\\.)*")')
PLACEHOLDER = re.compile(r"\{[A-Za-z0-9_]+\}")

HEAD = """/* Rangka end-user app: the English UI catalogue (contract 0125), keyed by the Indonesian text exactly as the code
 * writes it in T("..."). A string without an entry shows in Indonesian. Keep {name} placeholders as they are.
 * Check with: python3 tools/i18n_report.py --strict (add entries with --merge <file.json>).
 */
(function (global) {
  "use strict";
  var EN = """

TAIL = """;
  if (global.RangkaI18n) global.RangkaI18n.add("en", EN);
  if (typeof module !== "undefined" && module.exports) module.exports = EN;
})(typeof window !== "undefined" ? window : globalThis);
"""


def load_catalogue(path=CATALOGUE):
    if not os.path.exists(path):
        return {}
    src = open(path, encoding="utf-8").read()
    start = src.index("var EN = ") + len("var EN = ")
    end = src.index(";\n  if (global.RangkaI18n)", start)
    return json.loads(src[start:end])


def write_catalogue(entries, path=CATALOGUE):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    body = json.dumps(dict(sorted(entries.items())), ensure_ascii=False, indent=2)
    body = "\n".join(("  " + line if i else line) for i, line in enumerate(body.split("\n")))
    with open(path, "w", encoding="utf-8") as f:
        f.write(HEAD + body + TAIL)


def used_strings(files=SOURCES):
    out = {}
    for f in files:
        if not os.path.exists(f):
            continue
        rel = os.path.relpath(f, ROOT)
        for m in CALL.finditer(open(f, encoding="utf-8").read()):
            try:
                s = json.loads(m.group(1))
            except ValueError:
                continue
            out.setdefault(s, set()).add(rel)
    return out


def report(used, cat):
    missing = sorted(k for k in used if k not in cat)
    unused = sorted(k for k in cat if k not in used)
    bad = sorted(k for k, v in cat.items() if sorted(PLACEHOLDER.findall(k)) != sorted(PLACEHOLDER.findall(v)) or not str(v).strip())
    return {"used": len(used), "translated": len(used) - len(missing), "missing": missing, "unused": unused, "placeholders": bad}


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--strict", action="store_true")
    ap.add_argument("--json", action="store_true")
    ap.add_argument("--merge", metavar="FILE")
    a = ap.parse_args(argv)
    cat = load_catalogue()
    if a.merge:
        cat.update(json.load(open(a.merge, encoding="utf-8")))
        write_catalogue(cat)
    used = used_strings()
    r = report(used, cat)
    if a.json:
        print(json.dumps(r, ensure_ascii=False, indent=2))
    else:
        for k in r["missing"]:
            print("missing\t%s\t%s" % (k, ", ".join(sorted(used[k]))))
        for k in r["placeholders"]:
            print("placeholders\t%s\t%s" % (k, cat[k]))
        for k in r["unused"]:
            print("unused\t%s" % k)
        print("\n%d UI strings, %d translated, %d missing, %d unused, %d placeholder problems" % (
            r["used"], r["translated"], len(r["missing"]), len(r["unused"]), len(r["placeholders"])))
    return 1 if a.strict and (r["missing"] or r["placeholders"]) else 0


if __name__ == "__main__":
    sys.exit(main())
