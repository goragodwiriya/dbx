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
