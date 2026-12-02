#!/usr/bin/env bash
# Reproducible build of rkqjs.wasm: quickjs-ng for wasm32-wasip1 with rangka's glue
# (contract 0108, amendment A1).
#
#   kernel/internal/scriptspike/qjsbuild/build.sh [WORK_DIR]
#
# WORK_DIR (default: a fresh directory under ${TMPDIR:-/tmp}) receives the downloads and
# the toolchain. Nothing is installed system-wide. Each download lands in its own empty
# directory and is checked before it is unpacked or used:
#   - wasi-sdk: sha256 of the release archive, as GitHub publishes it for the asset;
#   - quickjs-ng: the git tag must resolve to the pinned commit.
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

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
OUT="$HERE/../rkqjs.wasm"
WORK="${1:-$(mktemp -d "${TMPDIR:-/tmp}/rkqjs-build.XXXXXX")}"
mkdir -p "$WORK"
WORK="$(cd "$WORK" && pwd)"

if [ "$(uname -sm)" != "Linux x86_64" ]; then
  echo "build.sh pins the x86_64 Linux wasi-sdk; add a pin for $(uname -sm)" >&2
  exit 1
fi

# wasi-sdk
SDK="$WORK/wasi-sdk"
if [ ! -x "$SDK/bin/clang" ]; then
  DL="$WORK/dl-wasi-sdk"
  rm -rf "$DL" && mkdir "$DL"
  curl -fsSL -o "$DL/$WASI_SDK_ASSET" \
    "https://github.com/WebAssembly/wasi-sdk/releases/download/$WASI_SDK_TAG/$WASI_SDK_ASSET"
  echo "$WASI_SDK_SHA256  $DL/$WASI_SDK_ASSET" | sha256sum -c -
  rm -rf "$SDK" && mkdir "$SDK"
  tar -xzf "$DL/$WASI_SDK_ASSET" -C "$SDK" --strip-components=1
fi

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
patch -s -p1 -d "$SRC" < "$HERE/rk-hooks.patch"
grep -c 'rk_on_oom();' "$SRC/quickjs.c" | grep -qx 1
[ "$(grep -c 'rk_work(' "$SRC/quickjs.c")" -ge 6 ]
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

cp "$WORK/rkqjs.wasm" "$OUT"
echo "quickjs-ng $QJS_TAG ($QJS_COMMIT), $WASI_SDK_TAG"
echo "$(wc -c < "$OUT") bytes, gzip -9 $(gzip -9 -c "$OUT" | wc -c) bytes"
sha256sum "$OUT"
