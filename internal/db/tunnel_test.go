package db

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dbx/tunnel"
)

// phpServer serves dir with `php -S` and returns the base URL; the test is
// skipped when php-cli is not installed.
func phpServer(t *testing.T, dir string, env ...string) string {
	t.Helper()
	if _, err := exec.LookPath("php"); err != nil {
		t.Skip("php-cli not installed")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command("php", "-S", addr, "-t", dir)
	cmd.Env = append(os.Environ(), "DBX_REPLAY_DIR="+t.TempDir())
	cmd.Env = append(cmd.Env, env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	return "http://" + addr
}

func TestTunnelAllowIPs(t *testing.T) {
	dir := t.TempDir()
	key := NewTunnelKey()
	files := map[string][]string{
		"exact.php": {"127.0.0.1"},
		"range.php": {"127.0.0.0/8"},
		"other.php": {"10.0.0.0/8", "192.0.2.1"},
		"open.php":  nil,
	}
	for name, ips := range files {
		php, err := tunnel.Build(tunnel.Options{Writable: true, ClientTarget: true, Key: key, AllowIPs: ips})
		if err != nil {
			t.Fatal(name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(php), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	base := phpServer(t, dir)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for name, want := range map[string]bool{"exact.php": true, "range.php": true, "other.php": false, "open.php": true} {
		tx, err := newTunnel(ConnConfig{Driver: SQLite, Via: ViaHTTP, HTTP: HTTPConfig{URL: base + "/" + name}}, Secrets{TunnelKey: key})
		if err != nil {
			t.Fatal(err)
		}
		_, err = tx.Ping(ctx, false)
		if want && err != nil {
			t.Errorf("%s: expected access, got %v", name, err)
		}
		if !want && (err == nil || !strings.Contains(err.Error(), "404")) {
			t.Errorf("%s: expected a 404, got %v", name, err)
		}
	}
}

func TestTunnelBuildRejectsBadIP(t *testing.T) {
	key := NewTunnelKey()
	for _, ip := range []string{"300.1.1.1", "10.0.0.0/33", "host.example"} {
		if _, err := tunnel.Build(tunnel.Options{Writable: true, ClientTarget: true, Key: key, AllowIPs: []string{ip}}); err == nil {
			t.Errorf("%q accepted", ip)
		}
	}
	if _, err := tunnel.Build(tunnel.Options{Writable: true, ClientTarget: true, Key: key, AllowIPs: []string{"2001:db8::/32", " 203.0.113.5 "}}); err != nil {
		t.Error(err)
	}
}

func TestTunnelFixedSQLite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), "store.sqlite")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	key := NewTunnelKey()
	php, err := tunnel.Build(tunnel.Options{Key: key, Target: tunnel.Target{Driver: "sqlite", Path: path}})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "t.php")
	if err := os.WriteFile(file, []byte(php), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := ConnConfig{Driver: SQLite, Via: ViaHTTP, Path: path, HTTP: HTTPConfig{URL: phpServer(t, dir) + "/t.php"}}
	tx, err := newTunnel(cfg, Secrets{TunnelKey: key})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	ctx := context.Background()
	info, err := tx.Ping(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if info.ConnectError != "" || !info.ReadOnly || info.TargetMode != "fixed" || !info.ReplayReady || info.Expires <= time.Now().Unix() {
		t.Fatalf("unexpected policy: %+v", info)
	}
	r, err := Query(ctx, tx, "main", "PRAGMA query_only")
	if err != nil || len(r.Rows) != 1 || Str(r.Rows[0][0]) != "1" {
		t.Fatalf("SQLite read-only setting: %v, %v", r, err)
	}
	if _, err := Query(ctx, tx, "main", "CREATE TABLE sample (id INTEGER)"); err == nil {
		t.Error("read-only tunnel accepted a schema change")
	}
	if _, err := Query(ctx, tx, "other", "SELECT 1"); err == nil {
		t.Error("unexpected database accepted")
	}
	cfg.Path = filepath.Join(t.TempDir(), "other.sqlite")
	other, err := newTunnel(cfg, Secrets{TunnelKey: key})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	info, err = other.Ping(ctx, true)
	if err != nil || !strings.Contains(info.ConnectError, "target") {
		t.Fatalf("path mismatch: %+v, %v", info, err)
	}
	if os.Geteuid() > 0 {
		if err := os.Chmod(dir, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(dir, 0700) })
		if err := tx.Remove(ctx); err == nil {
			t.Error("removal reported success for a read-only directory")
		}
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("tunnel still present: %v", err)
	}
}

func TestTunnelResponseBinding(t *testing.T) {
	for _, reply := range []string{
		`{"id":"another","op":"exec","ok":true}`,
		`{"id":"current","op":"ping","ok":true}`,
		`{"ok":true}`,
	} {
		if err := decodeTunnelReply([]byte(reply), "current", "exec", nil); err == nil {
			t.Error("accepted unrelated response")
		}
	}
}

func TestTunnelTransportPolicy(t *testing.T) {
	for _, tc := range []struct {
		url, env       string
		insecure, want bool
	}{
		{"https://db.example/t.php", "prod", false, true},
		{"http://db.example/t.php", "dev", false, false},
		{"http://127.0.0.1/t.php", "dev", false, true},
		{"http://127.0.0.1/t.php", "prod", false, false},
		{"https://db.example/t.php", "prod", true, false},
	} {
		err := ValidateTunnelURL(ConnConfig{HTTP: HTTPConfig{URL: tc.url, Insecure: tc.insecure}, Env: tc.env})
		if (err == nil) != tc.want {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestTunnelRequiresReplayStore(t *testing.T) {
	dir := t.TempDir()
	key := NewTunnelKey()
	src, err := tunnel.Build(tunnel.Options{SiteConfig: true, ExternalKey: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "t.php"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	base := phpServer(t, dir, "DBX_TUNNEL_KEY="+key, "DBX_REPLAY_DIR="+filepath.Join(t.TempDir(), "unavailable"))
	tx, err := newTunnel(ConnConfig{HTTP: HTTPConfig{URL: base + "/t.php"}}, Secrets{TunnelKey: key})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	_, err = tx.Ping(context.Background(), false)
	if err == nil || !strings.Contains(err.Error(), "บันทึกรหัสคำขอ") {
		t.Fatalf("expected replay storage failure, got %v", err)
	}
}

func TestTunnelRemoveDoesNotRetry(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); http.NotFound(w, r) }))
	defer server.Close()
	tx, err := newTunnel(ConnConfig{HTTP: HTTPConfig{URL: server.URL}}, Secrets{TunnelKey: NewTunnelKey()})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	tx.cipher = 'A' // already negotiated
	if err := tx.Remove(context.Background()); err == nil || requests.Load() != 1 {
		t.Fatalf("remove: %v, requests: %d", err, requests.Load())
	}
}

func TestTunnelNoExpiry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), "store.sqlite")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	key := NewTunnelKey()
	php, err := tunnel.Build(tunnel.Options{Key: key, NoExpiry: true, Target: tunnel.Target{Driver: "sqlite", Path: path}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "t.php"), []byte(php), 0600); err != nil {
		t.Fatal(err)
	}
	tx, err := newTunnel(ConnConfig{Driver: SQLite, Via: ViaHTTP, Path: path, HTTP: HTTPConfig{URL: phpServer(t, dir) + "/t.php"}}, Secrets{TunnelKey: key})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	info, err := tx.Ping(context.Background(), true)
	if err != nil || info.ConnectError != "" || info.Expires != -1 {
		t.Fatalf("no-expiry tunnel: %+v, %v", info, err)
	}
}

// A fixed tunnel without a database reaches every database the pinned user can
// open, but still refuses another server or user. Needs DBX_MYSQL; the account
// is dbx/dbx unless DBX_MYSQL_USER and DBX_MYSQL_PW say otherwise.
func TestTunnelServerWideMySQL(t *testing.T) {
	addr := os.Getenv("DBX_MYSQL")
	if addr == "" {
		t.Skip("set DBX_MYSQL=host:port to run")
	}
	host, p, _ := net.SplitHostPort(addr)
	port := 0
	for _, c := range p {
		port = port*10 + int(c-'0')
	}
	user, pass := os.Getenv("DBX_MYSQL_USER"), os.Getenv("DBX_MYSQL_PW")
	if user == "" {
		user, pass = "dbx", "dbx"
	}
	key := NewTunnelKey()
	php, err := tunnel.Build(tunnel.Options{Key: key, Target: tunnel.Target{Driver: "mysql", Host: host, Port: port, User: user}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "t.php"), []byte(php), 0600); err != nil {
		t.Fatal(err)
	}
	base := phpServer(t, dir)
	cfg := ConnConfig{Driver: MySQL, Via: ViaHTTP, Host: host, Port: port, User: user, HTTP: HTTPConfig{URL: base + "/t.php"}}
	tx, err := newTunnel(cfg, Secrets{Password: pass, TunnelKey: key})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	ctx := context.Background()
	info, err := tx.Ping(ctx, true)
	if err != nil || info.ConnectError != "" || info.TargetMode != "fixed" || info.Target.Database != "" || info.Target.User != user {
		t.Fatalf("server-wide tunnel: %+v, %v", info, err)
	}
	r, err := Query(ctx, tx, "", "SHOW DATABASES")
	if err != nil || len(r.Rows) == 0 {
		t.Fatalf("list databases: %v, %v", r, err)
	}
	r, err = Query(ctx, tx, "information_schema", "SELECT DATABASE()")
	if err != nil || Str(r.Rows[0][0]) != "information_schema" {
		t.Fatalf("switch database: %v, %v", r, err)
	}
	// A default database in the connection is allowed and used.
	cfg.Database = "information_schema"
	withDefault, err := newTunnel(cfg, Secrets{Password: pass, TunnelKey: key})
	if err != nil {
		t.Fatal(err)
	}
	defer withDefault.Close()
	r, err = Query(ctx, withDefault, "", "SELECT DATABASE()")
	if err != nil || Str(r.Rows[0][0]) != "information_schema" {
		t.Fatalf("default database: %v, %v", r, err)
	}
	// Another user is still refused.
	cfg.Database, cfg.User = "", user+"_other"
	other, err := newTunnel(cfg, Secrets{Password: pass, TunnelKey: key})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	info, err = other.Ping(ctx, true)
	if err != nil || !strings.Contains(info.ConnectError, "target") {
		t.Fatalf("other user: %+v, %v", info, err)
	}
}
