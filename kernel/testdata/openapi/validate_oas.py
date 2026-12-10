#!/usr/bin/env python3
"""Validate OpenAPI documents against the OpenAPI 3.1 schema (contract 0133).

usage: validate_oas.py <document.json>...

Each document is checked against oas-3.1/schema-base.json (the published 2022-10-07 schema of OpenAPI 3.1 with the
OpenAPI dialect for Schema Objects, so every schema in the document is also checked against JSON Schema 2020-12), then
for what that schema cannot see: every local $ref resolves, operationIds are unique, each templated path parameter is
declared by its operations, and every pattern compiles. The schemas in oas-3.1/ are copies of
https://spec.openapis.org/oas/3.1/ (Apache License 2.0). Prints one line per problem; exit 1 when there is any,
2 when jsonschema or referencing is missing.
"""
import json
import os
import re
import sys

try:
    from jsonschema import Draft202012Validator
    from referencing import Registry, Resource
except ImportError as e:  # the Go test skips (or fails on CI) on exit 2
    print("missing python package: %s" % e)
    sys.exit(2)

HERE = os.path.dirname(os.path.abspath(__file__))


def registry():
    reg = Registry()
    for name in ("schema.json", "schema-base.json", "dialect-base.json", "meta-base.json"):
        with open(os.path.join(HERE, "oas-3.1", name)) as f:
            doc = json.load(f)
        reg = reg.with_resource(doc["$id"], Resource.from_contents(doc))
    return reg


def pointer(doc, ref):
    cur = doc
    for tok in ref[2:].split("/"):
        tok = tok.replace("~1", "/").replace("~0", "~")
        if not isinstance(cur, dict) or tok not in cur:
            return False
        cur = cur[tok]
    return True


def walk(node, path, out):
    if isinstance(node, dict):
        for k, v in node.items():
            out.append((path + [k], k, v))
            walk(v, path + [k], out)
    elif isinstance(node, list):
        for i, v in enumerate(node):
            walk(v, path + [i], out)


def check(doc, validator):
    problems = []
    for err in sorted(validator.iter_errors(doc), key=lambda e: list(map(str, e.absolute_path))):
        problems.append("%s: %s" % ("/".join(map(str, err.absolute_path)) or "(root)", err.message[:300]))
    nodes = []
    walk(doc, [], nodes)
    for path, key, val in nodes:
        where = "/".join(map(str, path))
        if key == "$ref" and isinstance(val, str):
            if not val.startswith("#/") or not pointer(doc, val):
                problems.append("%s: $ref %s does not resolve" % (where, val))
        if key == "pattern" and isinstance(val, str):
            try:
                re.compile(val)
            except re.error as e:
                problems.append("%s: pattern %r does not compile: %s" % (where, val, e))
    ids = {}
    params = doc.get("components", {}).get("parameters", {})
    for p, item in doc.get("paths", {}).items():
        wanted = set(re.findall(r"\{([^}]+)\}", p))
        for method, op in item.items():
            if method not in ("get", "put", "post", "patch", "delete", "head", "options", "trace"):
                continue
            oid = op.get("operationId")
            if oid in ids:
                problems.append("paths/%s/%s: operationId %s also on %s" % (p, method, oid, ids[oid]))
            ids[oid] = p + " " + method
            declared = set()
            for prm in op.get("parameters", []) + item.get("parameters", []):
                if "$ref" in prm:
                    prm = params.get(prm["$ref"].rsplit("/", 1)[-1], {})
                if prm.get("in") == "path":
                    declared.add(prm.get("name"))
            if wanted != declared:
                problems.append("paths/%s/%s: path parameters %s, declared %s" % (p, method, sorted(wanted), sorted(declared)))
    return problems


def main(argv):
    if len(argv) < 2:
        print(__doc__)
        return 2
    with open(os.path.join(HERE, "oas-3.1", "schema-base.json")) as f:
        base = json.load(f)
    validator = Draft202012Validator(base, registry=registry())
    bad = 0
    for name in argv[1:]:
        with open(name) as f:
            doc = json.load(f)
        for p in check(doc, validator):
            print("%s: %s" % (os.path.basename(name), p))
            bad += 1
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
