#!/bin/sh
# Copy rangka-os/web and rangka-os/templates into the binary's bundle (internal/bundle/files) for a release
# build (web/console, design-system, app, canvas; canvas/testdata ships for the Console demo mode).
# `scripts/bundle-assets.sh clean` empties it again. Run from rangka-os/kernel.
# `scripts/bundle-assets.sh --packages` also bundles the official packages pinned in packages.pin with the index
# (contract 0004 §2): each archive is downloaded once and its sha256 checked. An empty pin bundles none.
set -e
cd "$(dirname "$0")/.."
B=internal/bundle/files
find "$B" -mindepth 1 -maxdepth 1 ! -name README.md -exec rm -rf {} +
[ "$1" = "clean" ] && exit 0
mkdir -p "$B/web" "$B/templates"
for d in console design-system app canvas; do
  [ -d "../web/$d" ] || continue
  mkdir -p "$B/web/$d"
  # web/app/test holds the node unit tests: not part of the shipped app
  (cd "../web/$d" && find . -type f ! -name '*.py' ! -name 'README.md' ! -name '*.pyc' ! -path './test/*') | while read -r f; do
    mkdir -p "$B/web/$d/$(dirname "$f")"; cp "../web/$d/$f" "$B/web/$d/$f"
  done
done
cp -R ../templates/. "$B/templates/"
if [ "$1" = "--packages" ]; then
  REL=${RANGKA_APPS_RELEASES:-https://github.com/rangka-os/rangka-apps/releases/download}
  P="$B/packages"
  sum() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1; }
  n=0
  while read -r name version sha rest; do
    case "$name" in ''|'#'*) continue ;; esac
    [ -n "$sha" ] && [ -z "$rest" ] || { echo "packages.pin: bad line: $name $version $sha $rest" >&2; exit 1; }
    mkdir -p "$P"
    f="$P/$name-$version.rkpkg"
    curl -fsSL --proto '=https' --proto-redir '=https' --max-time 60 -o "$f" "$REL/$name-v$version/$name-$version.rkpkg"
    got=$(sum "$f")
    [ "$got" = "$sha" ] || { echo "$name $version: sha256 $got, pinned $sha" >&2; rm -f "$f"; exit 1; }
    n=$((n + 1))
  done < packages.pin
  if [ "$n" -gt 0 ]; then
    curl -fsSL --proto '=https' --proto-redir '=https' --max-time 60 -o "$P/index.json" "$REL/index/index.json"
    curl -fsSL --proto '=https' --proto-redir '=https' --max-time 60 -o "$P/index.sig" "$REL/index/index.sig"
    # The bundled index must list every pinned version with the pinned archive sha256, or the binary would carry
    # archives its own index does not describe.
    python3 - "$P/index.json" packages.pin <<'PY'
import json, sys
idx = json.load(open(sys.argv[1]))
units = idx.get("units", {})
bad = []
for line in open(sys.argv[2]):
    f = line.split()
    if not f or f[0].startswith("#"):
        continue
    name, version, sha = f
    vs = [v for v in units.get(name, {}).get("versions", []) if v.get("version") == version]
    if not vs or vs[0].get("sha256") != sha:
        bad.append(f"{name} {version}")
if bad:
    sys.exit("index.json does not list the pinned sha256 for: " + ", ".join(bad))
PY
  fi
  echo "bundled $n pinned packages"
fi
echo "bundled $(find "$B" -type f | wc -l | tr -d ' ') files into $B"
