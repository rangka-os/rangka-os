#!/usr/bin/env bash
# rangka new (contract 0149): every generator's output validates with 0 errors and 0 warnings, and the Python validator
# prints the same report as the Go one. Runs `bin/rangka new` for each shape into a copy of testdata/modules-apps,
# installs the new module on the site, then compares both validators. Usage: scripts/compare-scaffold.sh [bin/rangka]
set -euo pipefail
cd "$(dirname "$0")/.."
bin=$(cd "$(dirname "${1:-bin/rangka}")" && pwd)/$(basename "${1:-bin/rangka}")
py=${RANGKA_PYTHON:-python3}
tools=$(cd ../tools && pwd)
d=$(mktemp -d)
trap 'rm -rf "$d"' EXIT
cp -r testdata/modules-apps/. "$d/"
cd "$d"
new() { "$bin" new "$@" --apps apps --site site > out.txt || { cat out.txt; echo "rangka new $*: failed"; exit 1; }
        grep -q 'checked: 0 error(s), 0 warning(s)' out.txt || { cat out.txt; exit 1; }; }
new module servis --requires contacts --category operations
new model tiket --module servis --submittable
new model kunjungan_teknisi --module servis
new model x_kunjungan
for ev in created updated changed submitted cancelled deleted date; do new flow "tiket_$ev" --module servis --on "tiket.$ev"; done
new flow kunjungan_pagi --module servis --schedule '0 8 * * 1-5' --model kunjungan_teknisi
new flow x_pengingat --schedule '0 7 * * *'
new flow x_kunjungan_baru --on x_kunjungan.created
new report tiket_bulanan --module servis --model tiket
new report tiket_daftar --module servis --model tiket --type query
new report x_kunjungan_bulanan --model x_kunjungan
new report x_pelanggan_daftar --model customer --type query
sed -i.bak 's/^apps: \[crm\]$/apps: [crm]\nmodules: {servis: ^0.1}/' site/config.rk
sed -i.bak 's/^    apps: \[crm\]$/    apps: [crm]\n    modules: [servis]/' site/features.rk
rm -f site/*.bak
grep -q "modules: {servis" site/config.rk && grep -q "modules: \[servis\]" site/features.rk || { echo "could not install servis on the test site"; exit 1; }
"$py" "$tools/rangka_validate.py" apps --site site > py.txt
"$bin" validate --apps apps --site site > go.txt || true
diff py.txt go.txt
if [ "$(cat go.txt)" != "$(printf '\n0 error(s), 0 warning(s)')" ]; then cat go.txt; echo "scaffolds do not validate cleanly"; exit 1; fi
echo "identical (0 error(s), 0 warning(s)): rangka new module, model, flow, report"
