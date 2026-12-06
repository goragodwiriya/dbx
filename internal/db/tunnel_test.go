package db

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dbx/tunnel"
)

// phpServer serves dir with `php -S` and returns the base URL; the test is
// skipped when php-cli is not installed.
func phpServer(t *testing.T, dir string) string {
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
		php, err := tunnel.Build(tunnel.Options{Key: key, AllowIPs: ips})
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
		if _, err := tunnel.Build(tunnel.Options{Key: key, AllowIPs: []string{ip}}); err == nil {
			t.Errorf("%q accepted", ip)
		}
	}
	if _, err := tunnel.Build(tunnel.Options{Key: key, AllowIPs: []string{"2001:db8::/32", " 203.0.113.5 "}}); err != nil {
		t.Error(err)
	}
}
