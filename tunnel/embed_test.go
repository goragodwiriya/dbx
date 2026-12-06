package tunnel

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGeneratedKeyHandling(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	opts := Options{Key: key, SiteConfig: true, ExternalKey: true}
	src, err := Build(opts)
	if err != nil || strings.Contains(src, key) {
		t.Fatalf("external key handling: %v", err)
	}
	opts.ExternalKey = false
	src, err = Build(opts)
	if err != nil || !strings.Contains(src, key) {
		t.Fatalf("embedded key handling: %v", err)
	}
	path := filepath.Join(t.TempDir(), "t.php")
	if err := os.WriteFile(path, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Save(path, src, false); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("generated mode: %v, %v", info, err)
	}
}

func TestBuildServerWideAndNoExpiry(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	// No database: the tunnel pins server and user only.
	src, err := Build(Options{Key: key, Target: Target{Driver: "mysql", User: "app"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(src, "'dbname' => ''") {
		t.Error("server-wide target should carry an empty dbname")
	}
	if _, err := Build(Options{Key: key, Target: Target{Driver: "mysql"}}); err == nil {
		t.Error("a target without a user was accepted")
	}
	src, err = Build(Options{Key: key, NoExpiry: true, Target: Target{Driver: "pgsql", User: "app"}})
	if err != nil || !strings.Contains(src, "'expires'       => -1,") {
		t.Fatalf("no-expiry tunnel: %v", err)
	}
}
