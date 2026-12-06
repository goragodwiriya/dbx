# DBX build.  `make` = frontend + desktop binary in build/dbx
#
# Needs: Go 1.26.11+, Node 18+, and for the desktop window
#   Debian/Ubuntu: sudo apt install libgtk-3-dev libwebkit2gtk-4.1-dev
# (older distros with only webkit2gtk-4.0: make TAGS=desktop,production)

TAGS    ?= desktop,production,webkit2_41
BIN     ?= build/dbx
PREFIX  ?= $(HOME)/.local
GOFLAGS ?= -trimpath
LDFLAGS ?= -s -w

.PHONY: all frontend build serve watch test it vet install uninstall clean

all: frontend build

frontend/node_modules: frontend/package.json frontend/package-lock.json
	cd frontend && npm ci
	@touch $@

frontend: frontend/node_modules
	cd frontend && npm run build

build:
	go build $(GOFLAGS) -tags $(TAGS) -ldflags "$(LDFLAGS)" -o $(BIN) .

# Browser mode on a fixed port, for working on the UI (run `make watch` alongside).
serve: all
	$(BIN) serve -port 8765

watch: frontend/node_modules
	cd frontend && npm run watch

vet:
	go vet -tags $(TAGS) ./...

test:
	go test ./internal/... ./tunnel

# Integration tests against real servers, e.g.
#   make it DBX_MYSQL=127.0.0.1:3307 DBX_PG=127.0.0.1:5433
# (user dbx/dbx on MySQL, postgres/dbx on PostgreSQL; needs php-cli with pdo_mysql/pdo_pgsql/pdo_sqlite)
it:
	DBX_IT=1 DBX_MYSQL=$(DBX_MYSQL) DBX_PG=$(DBX_PG) go test -count=1 -run "Integration|Transfer" ./internal/db/ ./internal/app/

install: all
	install -Dm755 $(BIN) $(PREFIX)/bin/dbx
	install -Dm644 assets/icon.png $(PREFIX)/share/icons/hicolor/256x256/apps/dbx.png
	install -Dm644 assets/dbx.desktop $(PREFIX)/share/applications/dbx.desktop
	-update-desktop-database $(PREFIX)/share/applications 2>/dev/null

uninstall:
	rm -f $(PREFIX)/bin/dbx $(PREFIX)/share/icons/hicolor/256x256/apps/dbx.png $(PREFIX)/share/applications/dbx.desktop

clean:
	rm -rf build
	find frontend/dist -mindepth 1 ! -name .gitkeep -delete
