#!/bin/sh
# Builds build/dbx_<version>_<arch>.deb from an already built build/dbx.
# Run through `make deb`. Needs dpkg-dev (dpkg-shlibdeps) and Go/npm modules
# already downloaded (the license notices are copied from them).
set -eu

cd "$(dirname "$0")/.."
BIN=${BIN:-build/dbx}
[ -x "$BIN" ] || { echo "build-deb: $BIN not found, run make first" >&2; exit 1; }

VERSION=$(sed -n 's/^const Version = "\(.*\)"/\1/p' internal/app/app.go)
ARCH=$(dpkg --print-architecture)
MAINTAINER=${MAINTAINER:-"$(git config user.name) <$(git config user.email)>"}
OUT=build/dbx_${VERSION}_${ARCH}.deb
# The Makefile passes the project page; empty leaves the field out.
HOMEPAGE=${HOMEPAGE:-}

# Every place that names the version must agree before anything is packaged.
META=packaging/io.github.goragodwiriya.dbx.metainfo.xml
grep -q "^dbx ($VERSION)" packaging/changelog || { echo "build-deb: add a $VERSION entry at the top of packaging/changelog" >&2; exit 1; }
grep -q "<release version=\"$VERSION\"" "$META" || { echo "build-deb: add <release version=\"$VERSION\"> to $META" >&2; exit 1; }
grep -q "\"dbx $VERSION\"" packaging/dbx.1 || { echo "build-deb: update the version in packaging/dbx.1" >&2; exit 1; }

# Stage outside the project: dpkg-deb rejects the loose modes of shared mounts.
STAGE=$(mktemp -d)
trap 'rm -rf "$STAGE"' EXIT
ROOT=$STAGE/root
DOC=$ROOT/usr/share/doc/dbx

install -Dm755 "$BIN" "$ROOT/usr/bin/dbx"
install -Dm644 assets/dbx.desktop "$ROOT/usr/share/applications/dbx.desktop"
install -Dm644 assets/icon.png "$ROOT/usr/share/icons/hicolor/256x256/apps/dbx.png"
install -Dm644 frontend/icon.svg "$ROOT/usr/share/icons/hicolor/scalable/apps/dbx.svg"
install -Dm644 "$META" "$ROOT/usr/share/metainfo/$(basename "$META")"
install -Dm644 /dev/null "$ROOT/usr/share/man/man1/dbx.1.gz"
gzip -9n -c packaging/dbx.1 > "$ROOT/usr/share/man/man1/dbx.1.gz"
install -d "$DOC"

# Debian copyright: our MIT license, then every third-party license that is
# compiled into the binary (Go modules) or bundled into the UI (npm packages).
{
	echo "Format: https://www.debian.org/doc/packaging-manuals/copyright-format/1.0/"
	echo "Upstream-Name: DBX"
	echo
	echo "Files: *"
	echo "Copyright: 2026 Goragod Wiriya"
	echo "License: MIT"
	sed 's/^$/./; s/^/ /' LICENSE
} > "$DOC/copyright"
chmod 644 "$DOC/copyright"

notices=$STAGE/third-party
{
	echo "DBX includes the following third-party software."
	go list -deps -tags desktop,production,webkit2_41 -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' . | sort -u |
		while read -r path ver dir; do
			lic=$(ls "$dir" 2>/dev/null | grep -iE '^(licen[cs]e|copying|notice)(\..*)?$' || true)
			[ -n "$lic" ] || continue
			printf '\n==== %s %s ====\n' "$path" "$ver"
			for f in $lic; do echo; cat "$dir/$f"; done
		done
	for pj in frontend/node_modules/*/package.json frontend/node_modules/@*/*/package.json; do
		dir=$(dirname "$pj")
		case "$dir" in */esbuild | */@esbuild/*) continue ;; esac # build tool only
		name=$(sed -n 's/^  "name": "\(.*\)",$/\1/p' "$pj" | head -1)
		ver=$(sed -n 's/^  "version": "\(.*\)",$/\1/p' "$pj" | head -1)
		lic=$(ls "$dir" | grep -iE '^(licen[cs]e|copying)(\..*)?$' || true)
		[ -n "$lic" ] || continue
		printf '\n==== %s %s (npm) ====\n' "$name" "$ver"
		for f in $lic; do echo; cat "$dir/$f"; done
	done
} > "$notices"
install -Dm644 "$notices" "$DOC/THIRD-PARTY-LICENSES"
sed "s|@MAINTAINER@|$MAINTAINER|" packaging/changelog | gzip -9n > "$DOC/changelog.gz"
chmod 644 "$DOC/changelog.gz"

# Shared-library dependencies, worked out from the binary itself.
mkdir -p "$STAGE/debian"
printf 'Source: dbx\n\nPackage: dbx\nArchitecture: any\n' > "$STAGE/debian/control"
DEPENDS=$(cd "$STAGE" && dpkg-shlibdeps -O "root/usr/bin/dbx" 2>/dev/null | sed -n 's/^shlibs:Depends=//p')
[ -n "$DEPENDS" ] || { echo "build-deb: dpkg-shlibdeps found no dependencies" >&2; exit 1; }

SIZE=$(du -sk "$ROOT" | cut -f1)
install -d -m755 "$ROOT/DEBIAN"
cat > "$ROOT/DEBIAN/control" <<CTL
Package: dbx
Version: $VERSION
Architecture: $ARCH
Maintainer: $MAINTAINER
Installed-Size: $SIZE
Depends: $DEPENDS
Suggests: gnome-keyring | kwalletmanager
Section: database
Priority: optional
CTL
[ -z "$HOMEPAGE" ] || echo "Homepage: $HOMEPAGE" >> "$ROOT/DEBIAN/control"
cat >> "$ROOT/DEBIAN/control" <<CTL
Description: database manager for MySQL/MariaDB, PostgreSQL, SQLite and SQL Server
 DBX is a desktop database manager. It connects directly, over SSH, or
 through a single encrypted PHP file on a web host that offers only PHP.
 .
 It browses and edits tables, runs and formats SQL, imports and exports
 data, transfers between connections, draws ER diagrams and manages users
 and privileges. Passwords are kept in the desktop keyring.
CTL

dpkg-deb --root-owner-group -Zxz --build "$ROOT" "$STAGE/out.deb" >/dev/null
cp "$STAGE/out.deb" "$OUT"
( cd build && sha256sum "$(basename "$OUT")" > "$(basename "$OUT").sha256" )
echo "$OUT"
