package app

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// The SQL editor side of the app: files handed over by the desktop (command
// line, "Open With" in a file manager, a second launch, a drop on the
// window), recent files, and the guard against closing with unsaved tabs.

// OpenedFile is a SQL file on its way into an editor tab.
type OpenedFile struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Text  string `json:"text"`
	Error string `json:"error,omitempty"`
}

// SetNotify sets how the app pokes the window (desktop: a Wails event).
// It is a function, not a method, so the window cannot call it.
func SetNotify(a *App, f func(event string)) {
	a.mu.Lock()
	a.notify = f
	a.mu.Unlock()
}

func (a *App) poke(event string) {
	a.mu.Lock()
	f := a.notify
	a.mu.Unlock()
	if f != nil {
		f(event)
	}
}

// QueueFiles hands files to the window, which reads them with TakeFiles.
// Paths come from the user's own action outside the page (command line, file
// manager, drop), so they become paths the editor may save back to.
// Relative paths are taken from wd. It reports whether anything was queued.
func QueueFiles(a *App, paths []string, wd string) bool {
	var add []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || strings.HasPrefix(p, "-") {
			continue
		}
		if strings.HasPrefix(p, "file://") {
			if u, err := url.Parse(p); err == nil {
				p = u.Path
			}
		}
		if !filepath.IsAbs(p) && wd != "" {
			p = filepath.Join(wd, p)
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		add = append(add, filepath.Clean(p))
	}
	if len(add) == 0 {
		return false
	}
	a.mu.Lock()
	a.pending = append(a.pending, add...)
	a.mu.Unlock()
	for _, p := range add {
		a.remember(p)
	}
	a.poke("dbx:files")
	return true
}

// TakeFiles returns the files waiting to be opened, once.
func (a *App) TakeFiles() []OpenedFile {
	a.mu.Lock()
	list := a.pending
	a.pending = nil
	a.mu.Unlock()
	out := make([]OpenedFile, 0, len(list))
	for _, p := range list {
		out = append(out, a.readSQLFile(p))
	}
	return out
}

func (a *App) readSQLFile(p string) OpenedFile {
	f := OpenedFile{Path: p, Name: filepath.Base(p)}
	st, err := os.Stat(p)
	switch {
	case err != nil:
		f.Error = "เปิดไฟล์ไม่ได้: " + err.Error()
	case st.IsDir():
		f.Error = p + " เป็นโฟลเดอร์ ไม่ใช่ไฟล์"
	default:
		text, err := a.ReadText(p)
		if err != nil {
			f.Error = err.Error()
		} else if strings.ContainsRune(text, 0) {
			f.Error = f.Name + " ไม่ใช่ไฟล์ข้อความ"
		} else {
			f.Text = text
			a.store.AddRecent(p)
		}
	}
	return f
}

// OpenSQLFile asks for a file and reads it.
func (a *App) OpenSQLFile() (*OpenedFile, error) {
	p, err := a.PickOpenPath("เปิดไฟล์ SQL", []Filter{{Name: "SQL", Pattern: "*.sql;*.sql.gz;*.txt"}})
	if err != nil || p == "" {
		return nil, err
	}
	f := a.readSQLFile(p)
	return &f, nil
}

// OpenRecent reopens a file from the recent list.
func (a *App) OpenRecent(path string) (*OpenedFile, error) {
	found := false
	for _, p := range a.store.RecentFiles() {
		if p == path {
			found = true
			break
		}
	}
	if !found {
		return nil, errors.New("ไม่มีไฟล์นี้ในรายการไฟล์ล่าสุด")
	}
	a.remember(path)
	f := a.readSQLFile(path)
	if f.Error != "" {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			a.store.ForgetRecent(path)
		}
	}
	return &f, nil
}

func (a *App) RecentFiles() []string { return a.store.RecentFiles() }

func (a *App) ForgetRecent(path string) error { return a.store.ForgetRecent(path) }

// SaveSQLFile writes an editor tab back to its file.
func (a *App) SaveSQLFile(path, text string) error {
	if err := a.WriteText(path, text); err != nil {
		return err
	}
	a.store.AddRecent(path)
	return nil
}

// SaveSQLFileAs asks where to save an editor tab.
func (a *App) SaveSQLFileAs(defaultName, text string) (string, error) {
	p, err := a.PickSavePath("บันทึกไฟล์ SQL", defaultName, []Filter{{Name: "SQL", Pattern: "*.sql"}})
	if err != nil || p == "" {
		return "", err
	}
	if strings.HasSuffix(strings.ToLower(p), ".gz") {
		return "", errors.New("บันทึกเป็นไฟล์ .gz ไม่ได้ — ใช้ชื่อไฟล์ .sql")
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		return "", err
	}
	a.store.AddRecent(p)
	return p, nil
}

// ---- closing with unsaved tabs ----

// SetUnsaved tells the app how many tabs hold unsaved work.
func (a *App) SetUnsaved(n int) {
	a.mu.Lock()
	a.unsaved = n
	a.mu.Unlock()
}

// BeforeClose decides whether the window may close now. With unsaved tabs it
// asks the window to confirm first (event dbx:close) and keeps it open; the
// window calls Quit when the user has decided.
func BeforeClose(a *App) (prevent bool) {
	a.mu.Lock()
	ask := a.unsaved > 0 && !a.quitting
	a.mu.Unlock()
	if ask {
		a.poke("dbx:close")
	}
	return ask
}

// SetQuit sets how Quit ends the program (desktop: close the window).
func SetQuit(a *App, f func()) {
	a.mu.Lock()
	a.quit = f
	a.mu.Unlock()
}

// Quit closes the program without asking again.
func (a *App) Quit() {
	a.mu.Lock()
	a.quitting = true
	f := a.quit
	a.mu.Unlock()
	if f != nil {
		f()
	}
}
