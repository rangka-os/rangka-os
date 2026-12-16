# Rangka OS kernel. Needs Go 1.24+ and, for DB tests and the demo, PostgreSQL 16+ server binaries
# (initdb/pg_ctl/postgres; scripts/pgtemp.sh finds Debian, Homebrew, DBngin and Postgres.app installs, else set PGBIN).

GO      ?= go
# Workspace that holds rangka-connectors/: $RANGKA_WORKSPACE, else the first ancestor of this repo's parent with
# rangka-apps/apps (works from a git worktree), else two levels up.
WS      ?= $(shell scripts/workspace.sh)
# rangka-apps as of v0 (0.4 layout), so the kernel does not follow rangka-apps' layout (contract 0001)
CAT     := testdata/catalogue-v0
APPS    ?= $(CAT)/apps
SITE    ?= $(CAT)/sites/kopi-senja
CONN    ?= $(WS)/rangka-connectors
ADDR    ?= :8080
BIN     := bin/rangka
# rangka-ai checkout whose dist/cli.js run-demo starts as the Zafdoz sidecar (skipped when not built)
RANGKA_AI_DIR ?= $(WS)/rangka-ai
AI_PORT ?= 8787
MODULE  ?=

.PHONY: build test test-isolation test-unit vet validate compare-python compare-scaffold run-demo sync-schemas proto-expected rename-module check-rkqjs clean

build:
	$(GO) build -o $(BIN) ./cmd/rangka

# All tests, against a throwaway Postgres cluster started for the run and removed afterwards. internal/server alone
# takes about 8 minutes, so the 10-minute default of go test is raised.
test:
	@URL=$$(PGTEMP_STATE=.pgtemp-test scripts/pgtemp.sh start) || exit 1; \
	echo "temporary postgres: $$URL"; \
	RANGKA_WORKSPACE="$(WS)" RANGKA_TEST_DATABASE_URL="$$URL" $(GO) test -count=1 -timeout 30m ./...; rc=$$?; \
	PGTEMP_STATE=.pgtemp-test scripts/pgtemp.sh stop; exit $$rc

# The suites whose behaviour depends on where organisations' records live, once per tenant isolation mode (contract
# 0160): ISOLATION_PKGS in shared, schema and database mode on one temporary Postgres.
ISOLATION_PKGS ?= ./internal/store ./internal/engine ./internal/api ./internal/backup ./internal/sandbox ./internal/jobs ./internal/server
test-isolation:
	@URL=$$(PGTEMP_STATE=.pgtemp-iso scripts/pgtemp.sh start) || exit 1; \
	echo "temporary postgres: $$URL"; rc=0; \
	for m in shared schema database; do \
	  echo "== isolation $$m"; \
	  RANGKA_TEST_ISOLATION=$$m RANGKA_WORKSPACE="$(WS)" RANGKA_TEST_DATABASE_URL="$$URL" $(GO) test -count=1 -p 1 -timeout 60m $(ISOLATION_PKGS) || rc=1; \
	done; \
	PGTEMP_STATE=.pgtemp-iso scripts/pgtemp.sh stop; exit $$rc

# Tests that need no database (DB tests skip).
test-unit:
	$(GO) test ./...

vet:
	$(GO) vet ./...
	@test -z "$$(gofmt -l .)" || (gofmt -l .; echo "run gofmt -w ."; exit 1)

validate: build
	$(BIN) validate --apps $(APPS) --site $(SITE) --connectors $(CONN)

# The Go validator and rangka_validate.py must print the same reports: the real apps + site + connectors, the overlay and numbering sites,
# the company connector sites (contract 0033: valid, and broken with every connector code), the host connector
# sites (contract 0063: valid, and broken with both host connector codes), the connector tier and environment sites
# (contract 0079: valid, and broken with every certification and environment code), the account host sites (contract
# 0082: valid, and broken with every account host code), the consent connector sites (contract 0090: valid, and broken
# with every consent code), the broken apps copy,
# the broken apps + broken site (overlays, theme contrast) + broken connectors, and the
# contract 0001 layout (modules/ + apps/), valid and broken, print formats + letterheads, valid and broken, and
# processes (contract 0014: the canvas snapshot and a broken set), declared stock moves (contract 0021), valid and broken, work screens (contract 0030), valid and broken, the catalogue keys (contract 0036), valid and broken, and config.modules (contract 0032), valid and broken, kernel notices (contract 0066), valid and broken, system.rk maps (contract 0072), valid and broken, portal pages (contract 0073, booking pages 0130), valid and broken, connector field mappings (contract 0081), valid and broken, reports (contract 0120; valid in the catalogue, broken), outbound webhooks (contract 0092), valid and broken, every field type and check (contract 0111; broken in broken-apps and broken-site), calendar and Gantt views (contract 0118), valid and broken, gallery views (contract 0146), valid and broken, dashboard chart types and filters (contract 0122), valid and broken, app tests (contract 0137), valid and broken, and dynamic links with a select model field (contract 0142), valid and broken, and assignment rules (contract 0150), valid and broken, and virtual models (contract 0157), valid and broken, and base currencies and exchange rates (contract 0159), valid and broken.
# template_error (a template Go's html/template cannot parse) is kernel only: Python has no Go template parser,
# so the broken print input has no such template.
compare-python: build compare-scaffold
	@D=$$(mktemp -d); rc=0; \
	for args in "$(APPS) --site $(SITE) --connectors $(CONN)" "$(APPS) --site testdata/overlay-site --connectors $(CONN)" \
	            "$(APPS) --site testdata/numbering-site --connectors $(CONN)" "testdata/broken-apps" \
	            "$(APPS) --site testdata/company-connector/site --connectors $(CONN)" \
	            "testdata/modules-apps/apps --site testdata/broken-company-connector/site --connectors testdata/broken-company-connector/connectors" \
	            "testdata/modules-apps/apps --site testdata/host-connector/site --connectors testdata/host-connector/connectors" \
	            "testdata/modules-apps/apps --site testdata/broken-host-connector/site --connectors testdata/broken-host-connector/connectors" \
	            "testdata/modules-apps/apps --site testdata/connector-tiers/site --connectors testdata/connector-tiers/connectors" \
	            "testdata/modules-apps/apps --site testdata/broken-connector-tiers/site --connectors testdata/broken-connector-tiers/connectors" \
	            "testdata/modules-apps/apps --site testdata/account-hosts/site --connectors testdata/account-hosts/connectors" \
	            "testdata/modules-apps/apps --site testdata/broken-account-hosts/site --connectors testdata/broken-account-hosts/connectors" \
	            "testdata/modules-apps/apps --site testdata/consent-connector/site --connectors testdata/consent-connector/connectors" \
	            "testdata/modules-apps/apps --site testdata/broken-consent-connector/site --connectors testdata/broken-consent-connector/connectors" \
	            "$(APPS) --site testdata/rate-site --connectors $(CONN)" "$(APPS) --site testdata/theme-site --connectors $(CONN)" "$(APPS) --site testdata/broken-rate-site --connectors $(CONN)" \
	            "testdata/broken-apps --site testdata/broken-site --connectors testdata/broken-connectors" \
	            "testdata/order-page/apps --site testdata/order-page/site" "testdata/broken-order-page/apps --site testdata/broken-order-page/site" \
	            "testdata/modules-apps/apps --site testdata/modules-apps/site" \
	            "testdata/broken-modules-apps/apps --site testdata/broken-modules-apps/site" \
	            "testdata/nav-apps/apps --site testdata/nav-apps/site" \
	            "testdata/broken-nav-apps/apps --site testdata/broken-nav-apps/site" \
	            "testdata/print-apps/apps --site testdata/print-site" \
	            "testdata/broken-print-apps/apps --site testdata/broken-print-site" \
	            "testdata/canvas/apps --site testdata/canvas/site" \
	            "testdata/broken-canvas/apps --site testdata/broken-canvas/site" \
	            "testdata/modules-apps/apps --site testdata/site-module" \
	            "testdata/modules-apps/apps --site testdata/broken-site-module" \
	            "testdata/stock-apps/apps --site testdata/stock-apps/site" \
	            "testdata/broken-stock-apps/apps --site testdata/broken-stock-apps/site" \
	            "testdata/screens/apps --site testdata/screens/site" \
	            "testdata/broken-screens/apps --site testdata/broken-screens/site" \
	            "testdata/portal/apps --site testdata/portal/site" \
	            "testdata/broken-portal/apps --site testdata/broken-portal/site" \
	            "testdata/open-portal/apps --site testdata/open-portal/site" "testdata/broken-open-portal/apps --site testdata/broken-open-portal/site" \
	            "testdata/booking-portal/apps --site testdata/booking-portal/site" "testdata/broken-booking-portal/apps --site testdata/broken-booking-portal/site" \
	            "testdata/web-pages/apps --site testdata/web-pages/site" "testdata/broken-web-pages/apps --site testdata/broken-web-pages/site" \
	            "testdata/mappings/apps --site testdata/mappings/site --connectors testdata/mappings/connectors" \
	            "testdata/broken-mappings/apps --site testdata/broken-mappings/site --connectors testdata/broken-mappings/connectors" \
	            "testdata/broken-reports/apps --site testdata/broken-reports/site" \
	            "testdata/catalogue-keys/apps --site testdata/catalogue-keys/site --connectors testdata/catalogue-keys/connectors" \
	            "testdata/broken-catalogue-keys/apps --site testdata/broken-catalogue-keys/site --connectors testdata/broken-catalogue-keys/connectors" \
	            "testdata/config-modules/apps --site testdata/config-modules/site" \
	            "testdata/broken-config-modules/apps --site testdata/broken-config-modules/site" \
	            "testdata/config-modules/apps --site testdata/installed-site" \
	            "testdata/config-modules/apps --site testdata/broken-installed-site" \
	            "testdata/device-apps/apps --site testdata/device-apps/site" \
	            "testdata/device-apps/apps --site testdata/device-apps/site-numbering" \
	            "testdata/broken-naming-on/apps --site testdata/broken-naming-on/site" \
	            "testdata/broken-member-record/apps --site testdata/broken-member-record/site" \
	            "testdata/notices/apps --site testdata/notices/site" \
	            "testdata/broken-notices/apps --site testdata/broken-notices/site" \
	            "testdata/queue-widgets/apps --site testdata/queue-widgets/site" \
	            "testdata/broken-queue-widgets/apps --site testdata/broken-queue-widgets/site" \
	            "testdata/broken-limit-scope/apps --site testdata/broken-limit-scope/site" \
	            "testdata/member-apps/apps --site testdata/member-apps/site" \
	            "testdata/broken-member-apps/apps --site testdata/broken-member-apps/site" \
	            "testdata/workflow/apps --site testdata/workflow/site" \
	            "testdata/messages/apps --site testdata/messages/site" "testdata/broken-messages/apps --site testdata/broken-messages/site" \
	            "testdata/translations/apps --site testdata/translations/site" "testdata/broken-translations/apps --site testdata/broken-translations/site" \
	            "testdata/broken-workflow/apps --site testdata/broken-workflow/site" \
	            "testdata/tree-single/apps --site testdata/tree-single/site" \
	            "testdata/broken-tree-single/apps --site testdata/broken-tree-single/site" \
	            "testdata/calendar-gantt/apps --site testdata/calendar-gantt/site" \
	            "testdata/broken-calendar-gantt/apps --site testdata/broken-calendar-gantt/site" \
	            "testdata/gallery/apps --site testdata/gallery/site" \
	            "testdata/broken-gallery/apps --site testdata/broken-gallery/site" \
	            "testdata/assign-rules/apps --site testdata/assign-rules/site" \
	            "testdata/broken-assign-rules/apps --site testdata/broken-assign-rules/site" \
	            "testdata/rename/apps --site testdata/rename/site" \
	            "testdata/broken-rename/apps --site testdata/broken-rename/site" \
	            "testdata/dynamic-link/apps --site testdata/dynamic-link/site" \
	            "testdata/broken-dynamic-link/apps --site testdata/broken-dynamic-link/site" \
	            "testdata/broken-patches/apps --site testdata/broken-patches/site" \
	            "testdata/broken-scripts/apps --site testdata/broken-scripts/site" \
	            "testdata/modules-apps/apps --site testdata/maps/site" \
	            "testdata/modules-apps/apps --site testdata/broken-maps/site" \
	            "testdata/modules-apps/apps --site testdata/broken-maps/site-subdomains" \
	            "testdata/modules-apps/apps --site testdata/broken-maps/site-unused" \
	            "testdata/modules-apps/apps --site testdata/webhooks/site" \
	            "testdata/modules-apps/apps --site testdata/broken-webhooks/site" \
	            "testdata/field-types/apps --site testdata/field-types/site" \
	            "testdata/dash-widgets/apps --site testdata/dash-widgets/site" \
	            "testdata/broken-dash-widgets/apps --site testdata/broken-dash-widgets/site" \
	            "testdata/app-tests/apps --site testdata/app-tests/site" \
	            "testdata/broken-app-tests/apps --site testdata/broken-app-tests/site" \
	            "testdata/field-masking/apps --site testdata/field-masking/site" \
	            "testdata/broken-field-masking/apps --site testdata/broken-field-masking/site" \
	            "testdata/extends/apps --site testdata/extends/site" \
	            "testdata/broken-extends/apps --site testdata/broken-extends/site" \
	            "testdata/virtual-models/apps --site testdata/virtual-models/site --connectors testdata/virtual-models/connectors" \
	            "testdata/broken-virtual-models/apps --site testdata/broken-virtual-models/site --connectors testdata/broken-virtual-models/connectors" \
	            "testdata/currency/apps --site testdata/currency/site --connectors testdata/currency/connectors" \
	            "testdata/broken-currency/apps --site testdata/broken-currency/site --connectors testdata/currency/connectors"; do \
	  python3 ../tools/rangka_validate.py $$args > $$D/py.txt; \
	  set -- $$args; a=$$1; shift; $(BIN) validate --apps $$a "$$@" > $$D/go.txt; \
	  if diff $$D/py.txt $$D/go.txt; then echo "identical ($$(tail -1 $$D/go.txt)): $$args"; else rc=1; fi; \
	done; rm -rf $$D; exit $$rc

# rangka new (contract 0149): each generator's output validates with 0 errors and 0 warnings in both validators.
compare-scaffold: build
	@scripts/compare-scaffold.sh $(BIN)

# Temp Postgres → migrate → seed (org kopi-senja, ceo@saga.co.id / rangka-demo) → serve on :8080 with
# --dev-open. When rangka-ai is built ($(RANGKA_AI_DIR)/dist/cli.js; set RANGKA_AI_DIR when the workspace has no
# rangka-ai/), its scripted sidecar (serve --demo, no LLM key) runs on 127.0.0.1:$(AI_PORT) with a random shared
# secret and the kernel gets --ai-url, so Zafdoz answers in /app/ and /console/ (contract 0020).
# Ctrl-C stops the server and the sidecar and removes the database.
run-demo: build
	@URL=$$(PGTEMP_STATE=.pgtemp-demo scripts/pgtemp.sh start) || exit 1; \
	AI_PID=; trap 'test -n "$$AI_PID" && kill $$AI_PID 2>/dev/null; PGTEMP_STATE=.pgtemp-demo scripts/pgtemp.sh stop' EXIT INT TERM; \
	echo "temporary postgres: $$URL"; \
	$(BIN) migrate --apps $(APPS) --site $(SITE) --connectors $(CONN) --db "$$URL" | tail -1 && \
	$(BIN) seed --apps $(APPS) --site $(SITE) --connectors $(CONN) --db "$$URL" || exit 1; \
	AI_FLAGS=; \
	if [ -f "$(RANGKA_AI_DIR)/dist/cli.js" ] && command -v node >/dev/null; then \
	  RANGKA_AI_SECRET=$$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n'); export RANGKA_AI_SECRET; \
	  RAKA_SERVE_TOKEN=$$RANGKA_AI_SECRET node "$(RANGKA_AI_DIR)/dist/cli.js" serve --demo --port $(AI_PORT) & AI_PID=$$!; \
	  AI_FLAGS="--ai-url http://127.0.0.1:$(AI_PORT)"; \
	  i=0; until curl -fs -o /dev/null http://127.0.0.1:$(AI_PORT)/healthz; do \
	    i=$$((i+1)); if [ $$i -ge 25 ]; then echo "peringatan: Zafdoz belum menjawab di http://127.0.0.1:$(AI_PORT)/healthz setelah 5 detik"; break; fi; sleep 0.2; \
	  done; \
	elif [ ! -f "$(RANGKA_AI_DIR)/dist/cli.js" ]; then \
	  echo "Zafdoz tidak dijalankan: $(RANGKA_AI_DIR)/dist/cli.js belum ada (npm run build)"; \
	fi; \
	echo "open http://localhost$(ADDR)/app/  ·  API http://localhost$(ADDR)/api/v1/meta  ·  MCP POST http://localhost$(ADDR)/mcp" && \
	$(BIN) serve --apps $(APPS) --site $(SITE) --connectors $(CONN) --db "$$URL" --addr $(ADDR) --dev-open $$AI_FLAGS

# Copy rangka-os/schema/0.5 (and 0.4 app.json, for legacy app.rk files) into the binary's embedded copy
# (a test fails when they differ).
sync-schemas:
	cp ../schema/0.5/*.json internal/schema/0.5/ && cp ../schema/0.4/app.json internal/schema/0.4/ && cp ../web/design-system/tokens.json internal/theme/tokens.json && \
	rm -rf internal/skills/platform && mkdir -p internal/skills/platform && cp -R ../skills/. internal/skills/platform/

# Recompute the prototype's dashboard numbers used by the dashboard tests (needs node).
proto-expected:
	scripts/proto-expected.sh

# Rename the Go module (the GitHub org is a placeholder): make rename-module MODULE=github.com/acme/rangka-os/kernel
rename-module:
	@test -n "$(MODULE)" || (echo "usage: make rename-module MODULE=github.com/<org>/rangka-os/kernel"; exit 1)
	@OLD=$$($(GO) list -m); $(GO) mod edit -module $(MODULE); \
	grep -rl "$$OLD" --include='*.go' . | xargs sed -i "s#$$OLD#$(MODULE)#g"; echo "renamed $$OLD → $(MODULE)"

# 0108 A1: rebuild rkqjs.wasm from its pins (downloads wasi-sdk-34 and quickjs-ng v0.18.0 into a temp dir)
# and fail unless the sha256 matches the committed file. RKQJS_WORK=<dir> reuses a work dir.
check-rkqjs:
	internal/jsrt/qjsbuild/build.sh --check $(RKQJS_WORK)

clean:
	rm -rf bin
