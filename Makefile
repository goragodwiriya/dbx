# DBX build.  `make` = frontend + desktop binary in build/dbx
#
# Needs: Go 1.26.11+, Node 18+, and for the desktop window
#   Debian/Ubuntu: sudo apt install libgtk-3-dev libwebkit2gtk-4.1-dev
# (older distros with only webkit2gtk-4.0: make TAGS=desktop,production)

TAGS    ?= desktop,production,webkit2_41
BIN     ?= build/dbx
PREFIX  ?= $(HOME)/.local
GOFLAGS ?= -trimpath -buildmode=pie
LDFLAGS ?= -s -w

.PHONY: sql-default all frontend build serve watch test it vet install uninstall clean deb release screenshots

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
# SQL Server too: DBX_MSSQL=127.0.0.1:1433 with the sa password in the environment as DBX_MSSQL_PW,
# and DBX_MSSQL_TUNNEL=1 to test it through the tunnel (needs pdo_sqlsrv)
it:
	DBX_IT=1 DBX_MYSQL=$(DBX_MYSQL) DBX_PG=$(DBX_PG) DBX_MSSQL=$(DBX_MSSQL) DBX_MSSQL_TUNNEL=$(DBX_MSSQL_TUNNEL) \
		go test -count=1 -run "Integration|Transfer|Maintenance|Admin|Rename" ./internal/db/ ./internal/app/

install: all
	install -Dm755 $(BIN) $(PREFIX)/bin/dbx
	install -Dm644 assets/icon.png $(PREFIX)/share/icons/hicolor/256x256/apps/dbx.png
	install -d $(PREFIX)/share/applications
	sed 's|^Exec=dbx|Exec=$(PREFIX)/bin/dbx|' assets/dbx.desktop > $(PREFIX)/share/applications/dbx.desktop
	chmod 644 $(PREFIX)/share/applications/dbx.desktop
	-update-desktop-database $(PREFIX)/share/applications 2>/dev/null
	@echo "ติดตั้งแล้ว: คลิกขวาที่ไฟล์ .sql หรือไฟล์ SQLite › เปิดด้วย DBX  (ตั้งเป็นโปรแกรมหลักของ .sql: make sql-default)"

# Website screenshots (docs/img/*.webp) from the demo store; needs google-chrome and sqlite3.
screenshots: all
	node scripts/screenshots.mjs docs/img

# Debian/Ubuntu/Mint package: build/dbx_<version>_<arch>.deb (+ .sha256).
# Needs dpkg-dev. Optional: MAINTAINER="Name <mail>"
HOMEPAGE ?= https://goragodwiriya.github.io/dbx/
deb: all
	HOMEPAGE="$(HOMEPAGE)" MAINTAINER="$(MAINTAINER)" BIN=$(BIN) sh packaging/build-deb.sh

# Everything a release needs: checks, tests, then the package.
release: vet test deb
	@if command -v lintian >/dev/null; then lintian --tag-display-limit 0 build/dbx_*.deb || true; fi

# Make DBX the default program for .sql files (asks nothing, undo with xdg-mime).
sql-default:
	xdg-mime default dbx.desktop application/sql text/x-sql application/x-sql

uninstall:
	rm -f $(PREFIX)/bin/dbx $(PREFIX)/share/icons/hicolor/256x256/apps/dbx.png $(PREFIX)/share/applications/dbx.desktop

clean:
	rm -rf build
	find frontend/dist -mindepth 1 ! -name .gitkeep -delete
