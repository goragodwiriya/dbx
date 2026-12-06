package db

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A closed session must not hand its settings to later pool queries.
func TestCloseSessionDiscardsConnection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sqlite")
	os.WriteFile(path, nil, 0o644)
	ex, err := NewExecutor(ConnConfig{Driver: SQLite, Via: ViaDirect, Path: path}, Secrets{})
	if err != nil {
		t.Fatal(err)
	}
	defer ex.Close()
	ctx := context.Background()
	if _, err := ex.Exec(ctx, "main", []Stmt{{SQL: "PRAGMA foreign_keys = OFF"}}, ExecOptions{Session: "s1"}); err != nil {
		t.Fatal(err)
	}
	ex.CloseSession("s1")
	for i := 0; i < 3; i++ {
		r, err := Query(ctx, ex, "main", "PRAGMA foreign_keys")
		if err != nil {
			t.Fatal(err)
		}
		if v := Str(r.Rows[0][0]); v != "1" {
			t.Fatalf("pool connection inherited the session's PRAGMA: foreign_keys = %s", v)
		}
	}
}
