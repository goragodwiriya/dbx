package app

import (
	"os"
	"path/filepath"
	"testing"

	"dbx/internal/store"
)

func TestQueueFiles(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "cfg"))
	if err != nil {
		t.Fatal(err)
	}
	a := New(st, nil, "test")
	var pokes int
	SetNotify(a, func(string) { pokes++ })
	os.WriteFile(filepath.Join(dir, "a.sql"), []byte("SELECT 1;"), 0o644)
	os.WriteFile(filepath.Join(dir, "b c.sql"), []byte("SELECT 2;"), 0o644)
	// relative to the second launch's folder, file:// URIs, flags ignored
	if !QueueFiles(a, []string{"a.sql", "file://" + filepath.Join(dir, "b%20c.sql"), "--flag", "missing.sql"}, dir) || pokes != 1 {
		t.Fatalf("queue: pokes=%d", pokes)
	}
	files := a.TakeFiles()
	if len(files) != 3 || files[0].Text != "SELECT 1;" || files[1].Name != "b c.sql" || files[1].Text != "SELECT 2;" || files[2].Error == "" {
		t.Fatalf("files %+v", files)
	}
	if len(a.TakeFiles()) != 0 {
		t.Fatal("files handed out twice")
	}
	// opened files may be saved back and show up as recent
	if err := a.SaveSQLFile(files[0].Path, "SELECT 3;"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(files[0].Path); string(b) != "SELECT 3;" {
		t.Fatalf("saved %q", b)
	}
	if r := a.RecentFiles(); len(r) != 2 || r[0] != files[0].Path {
		t.Fatalf("recent %v", r)
	}
	// a path the user never opened is refused
	if err := a.SaveSQLFile(filepath.Join(dir, "other.sql"), "x"); err == nil {
		t.Fatal("wrote a file that was never opened")
	}
	if _, err := a.OpenRecent(filepath.Join(dir, "other.sql")); err == nil {
		t.Fatal("opened a file outside the recent list")
	}
	// unsaved tabs keep the window open until Quit
	quit := 0
	SetQuit(a, func() { quit++ })
	a.SetUnsaved(1)
	if !BeforeClose(a) || pokes != 2 {
		t.Fatal("closed with unsaved work")
	}
	a.Quit()
	if BeforeClose(a) || quit != 1 {
		t.Fatal("Quit did not close")
	}
}
