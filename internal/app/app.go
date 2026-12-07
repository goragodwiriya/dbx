// Package app is the service the window talks to. Every exported method of
// App is callable from the frontend (Wails bindings or the /rpc endpoint).
package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"dbx/internal/db"
	"dbx/internal/store"
)

const Version = "0.1.1"

// Filter is a file-type filter for file dialogs, e.g. {"SQL", "*.sql"}.
type Filter struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
}

// Dialogs opens native file pickers; desktop and browser modes differ.
type Dialogs interface {
	SaveFile(title, defaultName string, filters []Filter) (string, error)
	OpenFile(title string, filters []Filter) (string, error)
}

type live struct {
	lockedDB string
	cfg      db.ConnConfig
	ex       db.Executor
	d        db.Dialect
	version  string

	mu     sync.Mutex
	tables map[string]*db.TableInfo
	tools  map[string][]db.Tool // maintenance tools by database
}

func (l *live) cacheKey(database, schema, name string) string {
	return database + "\x00" + schema + "\x00" + name
}

type App struct {
	store   *store.Store
	dialogs Dialogs
	mode    string

	mu    sync.Mutex
	conns map[string]*live
	jobs  *jobs
	known map[string]bool // paths picked in file dialogs (see WriteText)

	pending  []string           // files waiting for the editor (see QueueFiles)
	notify   func(event string) // pokes the window
	unsaved  int                // tabs with unsaved work (see BeforeClose)
	quitting bool
	quit     func()
}

func New(st *store.Store, dialogs Dialogs, mode string) *App {
	return &App{store: st, dialogs: dialogs, mode: mode, conns: map[string]*live{}, jobs: newJobs()}
}

// SetDialogs swaps the file dialog implementation (desktop mode sets it once
// the window exists). It is a function, not a method, so the window cannot
// call it.
func SetDialogs(a *App, d Dialogs) { a.dialogs = d }

// Shutdown closes every open connection.
func Shutdown(a *App) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, l := range a.conns {
		l.ex.Close()
		delete(a.conns, id)
	}
}

func bg() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 10*time.Minute)
}

// ---- info & settings ----

type AppInfo struct {
	Version       string `json:"version"`
	Mode          string `json:"mode"`
	ConfigDir     string `json:"configDir"`
	SecretBackend string `json:"secretBackend"`
	Home          string `json:"home"`
}

func (a *App) Info() AppInfo {
	dir, _ := store.Dir()
	home, _ := os.UserHomeDir()
	return AppInfo{Version: Version, Mode: a.mode, ConfigDir: dir, SecretBackend: a.store.Backend(), Home: home}
}

func (a *App) Settings() map[string]any { return a.store.Settings() }

func (a *App) SaveSettings(v map[string]any) error { return a.store.SaveSettings(v) }

// ---- connections ----

type ConnView struct {
	db.ConnConfig
	HasPassword      bool `json:"hasPassword"`
	HasSSHPassword   bool `json:"hasSshPassword"`
	HasSSHPassphrase bool `json:"hasSshPassphrase"`
	HasTunnelKey     bool `json:"hasTunnelKey"`
	Connected        bool `json:"connected"`
}

// SecretsInput carries secrets from the form; a nil field keeps what is stored.
type SecretsInput struct {
	Password      *string `json:"password"`
	SSHPassword   *string `json:"sshPassword"`
	SSHPassphrase *string `json:"sshPassphrase"`
	TunnelKey     *string `json:"tunnelKey"`
}

func (s SecretsInput) merge(old db.Secrets) db.Secrets {
	if s.Password != nil {
		old.Password = *s.Password
	}
	if s.SSHPassword != nil {
		old.SSHPassword = *s.SSHPassword
	}
	if s.SSHPassphrase != nil {
		old.SSHPassphrase = *s.SSHPassphrase
	}
	if s.TunnelKey != nil {
		old.TunnelKey = *s.TunnelKey
	}
	return old
}

func (a *App) view(c db.ConnConfig) ConnView {
	_, sec, _ := a.store.Get(c.ID)
	a.mu.Lock()
	_, on := a.conns[c.ID]
	a.mu.Unlock()
	return ConnView{ConnConfig: c, HasPassword: sec.Password != "", HasSSHPassword: sec.SSHPassword != "", HasSSHPassphrase: sec.SSHPassphrase != "", HasTunnelKey: sec.TunnelKey != "", Connected: on}
}

func (a *App) Connections() []ConnView {
	var out []ConnView
	for _, c := range a.store.List() {
		out = append(out, a.view(c))
	}
	return out
}

func validateConn(c *db.ConnConfig) error {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		return errors.New("กรุณาตั้งชื่อการเชื่อมต่อ")
	}
	switch c.Driver {
	case db.MySQL, db.Postgres, db.SQLite, db.MSSQL:
	default:
		return errors.New("กรุณาเลือกชนิดฐานข้อมูล")
	}
	if c.Via == "" {
		c.Via = db.ViaDirect
	}
	if c.Driver == db.SQLite && c.Via == db.ViaSSH {
		return errors.New("SQLite ใช้ผ่าน SSH ไม่ได้ เลือก “ต่อตรง” หรือ “HTTP tunnel”")
	}
	if c.Driver == db.SQLite && !(c.Via == db.ViaHTTP && c.HTTP.SiteConfig) && strings.TrimSpace(c.Path) == "" {
		return errors.New("กรุณาระบุไฟล์ SQLite")
	}
	if c.Via == db.ViaSSH && (c.SSH.Host == "" || c.SSH.User == "") {
		return errors.New("กรุณากรอกเครื่องและผู้ใช้ของ SSH")
	}
	if c.Via == db.ViaHTTP {
		if err := db.ValidateTunnelURL(*c); err != nil {
			return err
		}
	}
	if c.Env == "" {
		c.Env = "dev"
	}
	return nil
}

func (a *App) SaveConnection(c db.ConnConfig, s SecretsInput) (ConnView, error) {
	if err := validateConn(&c); err != nil {
		return ConnView{}, err
	}
	var sec db.Secrets
	if c.ID != "" {
		_, sec, _ = a.store.Get(c.ID)
	}
	merged := s.merge(sec)
	saved, err := a.store.Save(c, &merged)
	if err != nil {
		return ConnView{}, err
	}
	a.Disconnect(saved.ID)
	return a.view(saved), nil
}

func (a *App) DeleteConnection(id string) error {
	a.Disconnect(id)
	return a.store.Delete(id)
}

func (a *App) DuplicateConnection(id string) (ConnView, error) {
	c, sec, ok := a.store.Get(id)
	if !ok {
		return ConnView{}, errors.New("ไม่พบการเชื่อมต่อ")
	}
	c.ID = ""
	c.Name += " (สำเนา)"
	saved, err := a.store.Save(c, &sec)
	if err != nil {
		return ConnView{}, err
	}
	return a.view(saved), nil
}

type TestResult struct {
	Version string         `json:"version"`
	Ms      float64        `json:"ms"`
	HostKey string         `json:"hostKey,omitempty"`
	Tunnel  *db.TunnelInfo `json:"tunnel,omitempty"`
}

func checkSQLiteFile(c db.ConnConfig) error {
	if c.Driver != db.SQLite || c.Via != db.ViaDirect {
		return nil
	}
	st, err := os.Stat(c.Path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("ไม่พบไฟล์ %s (ถ้าต้องการสร้างใหม่ ใช้ปุ่ม “สร้างไฟล์ใหม่”)", c.Path)
	}
	if err != nil {
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("%s เป็นโฟลเดอร์ ไม่ใช่ไฟล์", c.Path)
	}
	if st.Size() > 0 {
		f, err := os.Open(c.Path)
		if err != nil {
			return err
		}
		head := make([]byte, 16)
		f.Read(head)
		f.Close()
		if string(head) != "SQLite format 3\x00" {
			return fmt.Errorf("%s ไม่ใช่ไฟล์ SQLite", filepath.Base(c.Path))
		}
	}
	return nil
}

// CreateSQLiteFile makes an empty database file.
func (a *App) CreateSQLiteFile(path string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("มีไฟล์ %s อยู่แล้ว", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o644)
}

func (a *App) TestConnection(c db.ConnConfig, s SecretsInput) (*TestResult, error) {
	if err := validateConn(&c); err != nil {
		return nil, err
	}
	if err := checkSQLiteFile(c); err != nil {
		return nil, err
	}
	var sec db.Secrets
	if c.ID != "" {
		_, sec, _ = a.store.Get(c.ID)
	}
	ex, err := db.NewExecutor(c, s.merge(sec))
	if err != nil {
		return nil, err
	}
	defer ex.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	res := &TestResult{}
	if tx, ok := ex.(interface {
		Ping(context.Context, bool) (*db.TunnelInfo, error)
	}); ok {
		info, err := tx.Ping(ctx, true)
		if err != nil {
			return nil, err
		}
		res.Tunnel = info
		if info.ConnectError != "" {
			return res, errors.New("tunnel ทำงาน แต่ต่อฐานข้อมูลไม่ได้: " + info.ConnectError)
		}
		res.Version = info.ServerVersion
	} else {
		r, err := db.Query(ctx, ex, c.Database, db.VersionSQL(c.Driver))
		if err != nil {
			return nil, err
		}
		if len(r.Rows) > 0 {
			res.Version = db.Str(r.Rows[0][0])
		}
	}
	res.Ms = float64(time.Since(start).Microseconds()) / 1000
	if hk, ok := ex.(interface{ HostKey() string }); ok {
		res.HostKey = hk.HostKey()
	}
	return res, nil
}

type ConnectResult struct {
	Version   string   `json:"version"`
	Databases []string `json:"databases"`
	Stateful  bool     `json:"stateful"`
	ReadOnly  bool     `json:"readOnly"`
	Driver    string   `json:"driver"`
	LockedDB  string   `json:"lockedDb,omitempty"` // a tunnel pinned to one database
}

func (a *App) open(id string) (*live, error) {
	a.mu.Lock()
	l := a.conns[id]
	a.mu.Unlock()
	if l != nil {
		return l, nil
	}
	c, sec, ok := a.store.Get(id)
	if !ok {
		return nil, errors.New("ไม่พบการเชื่อมต่อ")
	}
	if err := checkSQLiteFile(c); err != nil {
		return nil, err
	}
	ex, err := db.NewExecutor(c, sec)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	version := ""
	lockedDB := ""
	if t, ok := ex.(interface {
		Ping(context.Context, bool) (*db.TunnelInfo, error)
	}); ok {
		info, err := t.Ping(ctx, true)
		if err != nil {
			ex.Close()
			return nil, err
		}
		if info.ConnectError != "" {
			ex.Close()
			return nil, errors.New(info.ConnectError)
		}
		c.ReadOnly = c.ReadOnly || info.ReadOnly
		version = info.ServerVersion
		if info.TargetMode != "client" {
			lockedDB = info.Target.Database
			if info.TargetMode == "site" {
				lockedDB = info.Site["dbname"]
			}
			if c.Driver == db.SQLite {
				lockedDB = "main"
			}
		}
	} else {
		r, err := db.Query(ctx, ex, c.Database, db.VersionSQL(c.Driver))
		if err != nil {
			ex.Close()
			return nil, err
		}
		if len(r.Rows) > 0 {
			version = db.Str(r.Rows[0][0])
		}
	}
	if hk, ok := ex.(interface{ HostKey() string }); ok && hk.HostKey() != "" && c.SSH.HostKey == "" {
		c.SSH.HostKey = hk.HostKey()
		if _, err := a.store.Save(c, nil); err != nil {
			ex.Close()
			return nil, fmt.Errorf("บันทึก SSH host key ไม่สำเร็จ: %w", err)
		}
	}
	l = &live{lockedDB: lockedDB, cfg: c, ex: ex, d: db.NewDialect(c.Driver, version), version: version, tables: map[string]*db.TableInfo{}}
	a.mu.Lock()
	if old := a.conns[id]; old != nil {
		a.mu.Unlock()
		ex.Close()
		return old, nil
	}
	a.conns[id] = l
	a.mu.Unlock()
	return l, nil
}

func (a *App) Connect(id string) (*ConnectResult, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := bg()
	defer cancel()
	dbs, err := l.databases(ctx)
	if err != nil {
		return nil, err
	}
	return &ConnectResult{Version: l.version, Databases: dbs, Stateful: l.ex.Stateful(), ReadOnly: l.cfg.ReadOnly, Driver: string(l.cfg.Driver), LockedDB: l.lockedDB}, nil
}

func (a *App) Disconnect(id string) {
	a.mu.Lock()
	l := a.conns[id]
	delete(a.conns, id)
	a.mu.Unlock()
	if l != nil {
		l.ex.Close()
	}
}

// ---- explorer ----

func (a *App) Databases(id string) ([]string, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := bg()
	defer cancel()
	return l.databases(ctx)
}

func (a *App) Objects(id, database string) ([]db.Object, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := bg()
	defer cancel()
	objs, err := l.d.Objects(ctx, l.ex, database)
	if objs == nil {
		objs = []db.Object{}
	}
	return objs, err
}

func (a *App) tableInfo(l *live, database, schema, name string, refresh bool) (*db.TableInfo, error) {
	key := l.cacheKey(database, schema, name)
	l.mu.Lock()
	t := l.tables[key]
	l.mu.Unlock()
	if t != nil && !refresh {
		return t, nil
	}
	ctx, cancel := bg()
	defer cancel()
	t, err := l.d.TableInfo(ctx, l.ex, database, schema, name)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	l.tables[key] = t
	l.mu.Unlock()
	return t, nil
}

func (l *live) forget(database string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k := range l.tables {
		if strings.HasPrefix(k, database+"\x00") {
			delete(l.tables, k)
		}
	}
}

func (a *App) TableInfo(id, database, schema, name string) (*db.TableInfo, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	return a.tableInfo(l, database, schema, name, true)
}

func (a *App) DDL(id, database string, o db.Object) (string, error) {
	l, err := a.open(id)
	if err != nil {
		return "", err
	}
	ctx, cancel := bg()
	defer cancel()
	return l.d.DDL(ctx, l.ex, database, o)
}

func (a *App) Completion(id, database string) (map[string][]string, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := bg()
	defer cancel()
	return l.d.Completion(ctx, l.ex, database)
}

func (a *App) History(id, q string) []store.HistoryItem {
	h := a.store.History(id, q, 300)
	if h == nil {
		h = []store.HistoryItem{}
	}
	return h
}

func (a *App) ClearHistory(id string) error {
	if id == "" {
		return errors.New("เลือกการเชื่อมต่อที่จะล้างประวัติ")
	}
	return a.store.ClearHistory(id)
}

func (l *live) databases(ctx context.Context) ([]string, error) {
	if l.lockedDB != "" {
		return []string{l.lockedDB}, nil
	}
	return l.d.Databases(ctx, l.ex)
}
