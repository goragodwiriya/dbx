package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"dbx/internal/db"
	"dbx/tunnel"
)

// ---- tunnel ----

func (a *App) NewTunnelKey() string { return db.NewTunnelKey() }

// BuildTunnel returns tunnel.php filled with the given settings.
func (a *App) BuildTunnel(o tunnel.Options) (string, error) { return tunnel.Build(o) }

// SaveTunnel writes tunnel.php to a file the user picks.
func (a *App) SaveTunnel(o tunnel.Options, name string) (string, error) {
	php, err := tunnel.Build(o)
	if err != nil {
		return "", err
	}
	if name == "" {
		name = "tunnel.php"
	}
	path, err := a.PickSavePath("บันทึกไฟล์ tunnel", name, []Filter{{Name: "PHP", Pattern: "*.php"}})
	if err != nil || path == "" {
		return "", err
	}
	return path, tunnel.Save(path, php, o.ExternalKey)
}

// TunnelInfo pings the tunnel of a saved connection.
func (a *App) TunnelInfo(id string) (*db.TunnelInfo, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	t, ok := l.ex.(interface {
		Ping(context.Context, bool) (*db.TunnelInfo, error)
	})
	if !ok {
		return nil, errors.New("การเชื่อมต่อนี้ไม่ได้ใช้ HTTP tunnel")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return t.Ping(ctx, true)
}

// RemoveTunnel asks tunnel.php on the host to delete itself.
func (a *App) RemoveTunnel(id string) error {
	c, sec, ok := a.store.Get(id)
	if !ok || c.Via != db.ViaHTTP {
		return errors.New("การเชื่อมต่อนี้ไม่ได้ใช้ HTTP tunnel")
	}
	ex, err := db.NewExecutor(c, sec)
	if err != nil {
		return err
	}
	defer ex.Close()
	t := ex.(interface{ Remove(context.Context) error })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := t.Remove(ctx); err != nil {
		return err
	}
	a.Disconnect(id)
	return nil
}

// ---- files ----

// remember marks a path the user chose in a file dialog, so WriteText may
// later overwrite it without asking again.
func (a *App) remember(path string) {
	if path == "" {
		return
	}
	a.mu.Lock()
	if a.known == nil {
		a.known = map[string]bool{}
	}
	a.known[filepath.Clean(path)] = true
	a.mu.Unlock()
}

func (a *App) PickSavePath(title, defaultName string, filters []Filter) (string, error) {
	if a.dialogs == nil {
		return "", errors.New("ไม่มีหน้าต่างเลือกไฟล์")
	}
	p, err := a.dialogs.SaveFile(title, defaultName, filters)
	a.remember(p)
	return p, err
}

func (a *App) PickOpenPath(title string, filters []Filter) (string, error) {
	if a.dialogs == nil {
		return "", errors.New("ไม่มีหน้าต่างเลือกไฟล์")
	}
	p, err := a.dialogs.OpenFile(title, filters)
	a.remember(p)
	return p, err
}

// SaveText asks where to save and writes text there.
func (a *App) SaveText(title, defaultName, content string) (string, error) {
	path, err := a.PickSavePath(title, defaultName, nil)
	if err != nil || path == "" {
		return "", err
	}
	return path, os.WriteFile(path, []byte(content), 0o644)
}

// WriteText overwrites a file the user opened or saved earlier in this run
// (Ctrl+S on a query tab). Any other path is refused.
func (a *App) WriteText(path, content string) error {
	a.mu.Lock()
	ok := a.known[filepath.Clean(path)]
	a.mu.Unlock()
	if !ok {
		return errors.New("บันทึกทับได้เฉพาะไฟล์ที่เปิดหรือบันทึกจากโปรแกรมนี้ — ใช้ “บันทึกเป็น” แทน")
	}
	if strings.HasSuffix(strings.ToLower(path), ".gz") {
		return errors.New("ไฟล์ .gz บันทึกทับไม่ได้ — ใช้ “บันทึกเป็น” ไฟล์ .sql")
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

// ReadText reads a text file the user picked (e.g. a .sql file into the editor).
func (a *App) ReadText(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if st.Size() > 20<<20 {
		return "", errors.New("ไฟล์ใหญ่เกิน 20 MB — ใช้ “นำเข้าไฟล์ SQL” แทนการเปิดในตัวแก้")
	}
	b, err := readMaybeGzip(path)
	return string(b), err
}

// OpenFolder shows a file in the system file manager.
func (a *App) OpenFolder(path string) error {
	dir := path
	if st, err := os.Stat(path); err == nil && !st.IsDir() {
		dir = filepath.Dir(path)
	}
	return exec.Command("xdg-open", dir).Start()
}

// ---- browser-mode dialogs (zenity, else a default path) ----

type BrowserDialogs struct{}

func zenityFilters(filters []Filter) []string {
	var args []string
	for _, f := range filters {
		args = append(args, "--file-filter="+f.Name+" | "+strings.ReplaceAll(f.Pattern, ";", " "))
	}
	if len(filters) > 0 {
		args = append(args, "--file-filter=ทุกไฟล์ | *")
	}
	return args
}

func runZenity(args []string) (string, error) {
	out, err := exec.Command("zenity", args...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", nil // cancelled
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (BrowserDialogs) SaveFile(title, defaultName string, filters []Filter) (string, error) {
	home, _ := os.UserHomeDir()
	if _, err := exec.LookPath("zenity"); err == nil {
		args := append([]string{"--file-selection", "--save", "--confirm-overwrite", "--title=" + title, "--filename=" + filepath.Join(home, defaultName)}, zenityFilters(filters)...)
		return runZenity(args)
	}
	dir := filepath.Join(home, "Downloads")
	if _, err := os.Stat(dir); err != nil {
		dir = home
	}
	return filepath.Join(dir, defaultName), nil
}

func (BrowserDialogs) OpenFile(title string, filters []Filter) (string, error) {
	if _, err := exec.LookPath("zenity"); err == nil {
		return runZenity(append([]string{"--file-selection", "--title=" + title}, zenityFilters(filters)...))
	}
	return "", errors.New("ไม่มีหน้าต่างเลือกไฟล์ (ติดตั้ง zenity หรือพิมพ์เส้นทางไฟล์เอง)")
}
