#!/usr/bin/env bash
# Reproducible build of rkqjs.wasm: quickjs-ng for wasm32-wasip1 with rangka's glue
# (contract 0108, amendment A1).
#
#   kernel/internal/scriptspike/qjsbuild/build.sh [--check] [WORK_DIR]
#
# --check rebuilds without touching the committed rkqjs.wasm and fails unless the new
# bytes have the same sha256 (CI uses it: .github/workflows/rkqjs-build.yml).
#
# WORK_DIR (default: a fresh directory under ${TMPDIR:-/tmp}) receives the downloads and
# the toolchain. Nothing is installed system-wide. Each download lands in its own empty
# directory and is checked before it is unpacked or used:
#   - wasi-sdk: sha256 of the release archive, as GitHub publishes it for the asset. The
#     archive is kept in WORK_DIR and checked on every run, and the toolchain is unpacked
#     from it again each time, so a cached WORK_DIR is never trusted unchecked;
#   - quickjs-ng: the git tag must resolve to the pinned commit.
# rk-hooks.patch must apply exactly (no fuzz), and every hook site is counted after.
# The output is written next to this script's package: ../rkqjs.wasm, and its sha256 is
# printed. Two runs with the same pins give the same bytes.
set -euo pipefail

# --- pins -------------------------------------------------------------------------------
QJS_REPO=https://github.com/quickjs-ng/quickjs.git
QJS_TAG=v0.18.0                                        # released 2026-11-01, MIT
QJS_COMMIT=d7215b0ad3fc2c562e8317fd9bca058fd4863804
WASI_SDK_TAG=wasi-sdk-34                               # released 2026-08-25, Apache-2.0 WITH LLVM-exception
WASI_SDK_ASSET=wasi-sdk-34.0-x86_64-linux.tar.gz
WASI_SDK_SHA256=b761e3a0721dbae9c09a0059e5fdb2bf917d1b4a8a7b430fb3b5aafb0984b2c4
STACK_SIZE=393216                                      # must match RK_STACK_SIZE in rk_glue.c; JS limit = this - 128 KiB
INITIAL_MEMORY=1048576                                 # covers rk_init and a typical run, so wazero never grows (and copies) memory for one
# -----------------------------------------------------------------------------------------

CHECK=0
if [ "${1:-}" = "--check" ]; then
  CHECK=1
  shift
fi
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
OUT="$HERE/../rkqjs.wasm"
WORK="${1:-$(mktemp -d "${TMPDIR:-/tmp}/rkqjs-build.XXXXXX")}"
mkdir -p "$WORK"
WORK="$(cd "$WORK" && pwd)"

if [ "$(uname -sm)" != "Linux x86_64" ]; then
  echo "build.sh pins the x86_64 Linux wasi-sdk; add a pin for $(uname -sm)" >&2
  exit 1
fi

# wasi-sdk: the archive is checked on every run, cached or not, and unpacked fresh.
SDK="$WORK/wasi-sdk"
DL="$WORK/dl-wasi-sdk"
if ! echo "$WASI_SDK_SHA256  $DL/$WASI_SDK_ASSET" | sha256sum -c --status - 2>/dev/null; then
  rm -rf "$DL" && mkdir "$DL"
  curl -fsSL -o "$DL/$WASI_SDK_ASSET" \
    "https://github.com/WebAssembly/wasi-sdk/releases/download/$WASI_SDK_TAG/$WASI_SDK_ASSET"
fi
echo "$WASI_SDK_SHA256  $DL/$WASI_SDK_ASSET" | sha256sum -c -
rm -rf "$SDK" && mkdir "$SDK"
tar -xzf "$DL/$WASI_SDK_ASSET" -C "$SDK" --strip-components=1

# quickjs-ng
QJS="$WORK/src-quickjs/quickjs"
if [ ! -d "$QJS" ]; then
  rm -rf "$WORK/src-quickjs" && mkdir "$WORK/src-quickjs"
  git -c advice.detachedHead=false clone -q --depth 1 --branch "$QJS_TAG" "$QJS_REPO" "$QJS"
fi
got="$(git -C "$QJS" rev-parse HEAD)"
if [ "$got" != "$QJS_COMMIT" ]; then
  echo "quickjs-ng $QJS_TAG is $got, want $QJS_COMMIT" >&2
  exit 1
fi

# A clean copy of the sources with rangka's hooks applied (rk-hooks.patch: the
# out-of-memory flag, and native-work accounting so built-in loops reach the interrupt).
SRC="$WORK/build-src"
rm -rf "$SRC" && mkdir "$SRC"
git -C "$QJS" archive HEAD | tar -x -C "$SRC"
patch -s -p1 --fuzz=0 --no-backup-if-mismatch -d "$SRC" < "$HERE/rk-hooks.patch"
# The 13 hook sites: 9 native-work charges, 3 allocator checks, 1 out-of-memory flag; plus
# the guard around the uncatchable "interrupted" error.
hooks() { grep -c -F "$1" "$SRC/quickjs.c" || true; }
[ "$(hooks 'unlikely(rk_work(')" = 9 ] || { echo "rk-hooks.patch: want 9 rk_work sites" >&2; exit 1; }
[ "$(hooks 'unlikely(rk_alloc_denied(')" = 3 ] || { echo "rk-hooks.patch: want 3 rk_alloc_denied sites" >&2; exit 1; }
[ "$(hooks 'rk_on_oom();')" = 1 ] || { echo "rk-hooks.patch: want 1 rk_on_oom site" >&2; exit 1; }
[ "$(hooks 'rk_in_throw++;')" = 1 ] && [ "$(hooks 'rk_in_throw--;')" = 1 ] || { echo "rk-hooks.patch: want the rk_in_throw guard" >&2; exit 1; }
cp "$HERE/rk_glue.c" "$SRC/rk_glue.c"

# Exports are listed one by one: no --export-dynamic, so the JS_* API is not exposed and
# the linker drops what the glue does not use.
"$SDK/bin/clang" --target=wasm32-wasip1 --sysroot="$SDK/share/wasi-sysroot" \
  -O2 -DNDEBUG -D_GNU_SOURCE -D_WASI_EMULATED_PROCESS_CLOCKS -D_WASI_EMULATED_SIGNAL \
  -DRK_STACK_SIZE="$STACK_SIZE" \
  -ffile-prefix-map="$SRC"=. -Wno-everything \
  -I "$SRC" \
  "$SRC/rk_glue.c" "$SRC/libregexp.c" "$SRC/libunicode.c" "$SRC/dtoa.c" \
  -mexec-model=reactor \
  -Wl,--stack-first -Wl,-z,stack-size="$STACK_SIZE" -Wl,--initial-memory="$INITIAL_MEMORY" \
  -Wl,--export=malloc -Wl,--export=free \
  -Wl,--strip-all \
  -lwasi-emulated-process-clocks -lwasi-emulated-signal \
  -o "$WORK/rkqjs.wasm"

echo "quickjs-ng $QJS_TAG ($QJS_COMMIT), $WASI_SDK_TAG"
echo "$(wc -c < "$WORK/rkqjs.wasm") bytes, gzip -9 $(gzip -9 -c "$WORK/rkqjs.wasm" | wc -c) bytes"
if [ "$CHECK" = 1 ]; then
  want="$(sha256sum < "$OUT" | cut -d' ' -f1)"
  got="$(sha256sum < "$WORK/rkqjs.wasm" | cut -d' ' -f1)"
  echo "committed $want"
  echo "rebuilt   $got"
  [ "$want" = "$got" ] || { echo "rkqjs.wasm does not match its build" >&2; exit 1; }
  exit 0
fi
cp "$WORK/rkqjs.wasm" "$OUT"
sha256sum "$OUT"
