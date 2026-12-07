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

func TestQueueSQLiteFile(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "cfg"))
	if err != nil {
		t.Fatal(err)
	}
	a := New(st, nil, "test")
	head := append([]byte("SQLite format 3\x00"), make([]byte, 84)...)
	for _, d := range []string{"one", "two"} {
		os.MkdirAll(filepath.Join(dir, d), 0o755)
		os.WriteFile(filepath.Join(dir, d, "database.sqlite"), head, 0o644)
	}
	os.WriteFile(filepath.Join(dir, "empty.db"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "empty.sql"), nil, 0o644)

	QueueFiles(a, []string{"one/database.sqlite", "empty.db", "empty.sql"}, dir)
	files := a.TakeFiles()
	if len(files) != 3 || files[0].Conn == "" || !files[0].Added || files[1].Conn == "" || files[2].Conn != "" || files[2].Error != "" {
		t.Fatalf("files %+v", files)
	}
	c, _, ok := st.Get(files[0].Conn)
	if !ok || c.Name != "database.sqlite" || c.Path != filepath.Join(dir, "one", "database.sqlite") || c.Driver != "sqlite" || c.Via != "direct" {
		t.Fatalf("conn %+v", c)
	}
	// the same file again (another spelling of the path) reuses the connection
	QueueFiles(a, []string{filepath.Join(dir, "one", "..", "one", "database.sqlite"), "two/database.sqlite"}, dir)
	again := a.TakeFiles()
	if again[0].Conn != files[0].Conn || again[0].Added || again[1].Conn == files[0].Conn {
		t.Fatalf("again %+v", again)
	}
	if c, _, _ := st.Get(again[1].Conn); c.Name != "database.sqlite — two" {
		t.Fatalf("second name %q", c.Name)
	}
	if n := len(st.List()); n != 3 {
		t.Fatalf("%d connections", n)
	}
	// a database file is never written as text, and is not a recent SQL file
	if err := a.SaveSQLFile(files[0].Path, "x"); err == nil {
		t.Fatal("wrote SQL text over a database")
	}
	if r := a.RecentFiles(); len(r) != 1 || r[0] != files[2].Path {
		t.Fatalf("recent %v", r)
	}
}
