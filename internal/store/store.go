// Package store keeps saved connections, their secrets, settings and the
// query history under ~/.config/dbx (or $DBX_HOME).
package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"dbx/internal/db"

	"github.com/zalando/go-keyring"
)

const keyringService = "dbx"

// keyringUser names this config folder's entry in the keyring, so two
// folders (e.g. $DBX_HOME for testing) never overwrite each other's secrets.
func (s *Store) keyringUser() string {
	if def, err := defaultDir(); err == nil && filepath.Clean(def) == filepath.Clean(s.dir) {
		return "connection-secrets"
	}
	abs, err := filepath.Abs(s.dir)
	if err != nil {
		abs = s.dir
	}
	return "connection-secrets:" + abs
}

type Store struct {
	dir string

	mu       sync.Mutex
	conns    []db.ConnConfig
	secrets  map[string]db.Secrets
	settings map[string]any
	backend  string // keyring | file
	history  []HistoryItem
	histLoad bool
}

// Dir returns the configuration directory.
func Dir() (string, error) {
	if d := os.Getenv("DBX_HOME"); d != "" {
		return d, nil
	}
	return defaultDir()
}

func defaultDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "dbx"), nil
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, secrets: map[string]db.Secrets{}, settings: map[string]any{}}
	if err := readJSON(filepath.Join(dir, "connections.json"), &s.conns); err != nil {
		return nil, err
	}
	if err := readJSON(filepath.Join(dir, "settings.json"), &s.settings); err != nil {
		return nil, err
	}
	s.backend = s.chooseBackend()
	if err := s.loadSecrets(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) Backend() string { return s.backend }

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(b) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("อ่าน %s ไม่ได้: %w", filepath.Base(path), err)
	}
	return nil
}

func writeFile(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, b)
}

// ---- secrets ----

// chooseBackend prefers the desktop keyring (GNOME Keyring / KWallet via the
// Secret Service) and falls back to an AES-GCM file when none answers. The
// choice is remembered so secrets never silently move between the two.
func (s *Store) chooseBackend() string {
	if v := os.Getenv("DBX_SECRETS"); v == "file" || v == "keyring" {
		return v
	}
	if v, ok := s.settings["secretBackend"].(string); ok && (v == "file" || v == "keyring") {
		return v
	}
	backend := "file"
	done := make(chan error, 1)
	go func() {
		_, err := keyring.Get(keyringService, s.keyringUser())
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || errors.Is(err, keyring.ErrNotFound) {
			backend = "keyring"
		}
	case <-time.After(3 * time.Second):
	}
	s.settings["secretBackend"] = backend
	writeJSON(filepath.Join(s.dir, "settings.json"), s.settings)
	return backend
}

func (s *Store) masterKey() ([]byte, error) {
	path := filepath.Join(s.dir, "master.key")
	b, err := os.ReadFile(path)
	if err == nil {
		k, err := hex.DecodeString(strings.TrimSpace(string(b)))
		if err == nil && len(k) == 32 {
			return k, nil
		}
		return nil, errors.New("master.key เสียหาย")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	k := make([]byte, 32)
	rand.Read(k)
	if err := writeFile(path, []byte(hex.EncodeToString(k))); err != nil {
		return nil, err
	}
	return k, nil
}

func (s *Store) loadSecrets() error {
	var raw []byte
	if s.backend == "keyring" {
		v, err := keyring.Get(keyringService, s.keyringUser())
		if errors.Is(err, keyring.ErrNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("อ่านรหัสผ่านจาก keyring ไม่ได้: %w", err)
		}
		raw = []byte(v)
	} else {
		enc, err := os.ReadFile(filepath.Join(s.dir, "secrets.enc"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		key, err := s.masterKey()
		if err != nil {
			return err
		}
		blk, _ := aes.NewCipher(key)
		gcm, _ := cipher.NewGCM(blk)
		if len(enc) < gcm.NonceSize() {
			return errors.New("secrets.enc เสียหาย")
		}
		raw, err = gcm.Open(nil, enc[:gcm.NonceSize()], enc[gcm.NonceSize():], nil)
		if err != nil {
			return errors.New("ถอดรหัส secrets.enc ไม่ได้ (master.key ไม่ตรง)")
		}
	}
	return json.Unmarshal(raw, &s.secrets)
}

func (s *Store) saveSecrets() error {
	raw, err := json.Marshal(s.secrets)
	if err != nil {
		return err
	}
	if s.backend == "keyring" {
		return keyring.Set(keyringService, s.keyringUser(), string(raw))
	}
	key, err := s.masterKey()
	if err != nil {
		return err
	}
	blk, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(blk)
	nonce := make([]byte, gcm.NonceSize())
	rand.Read(nonce)
	return writeFile(filepath.Join(s.dir, "secrets.enc"), gcm.Seal(nonce, nonce, raw, nil))
}

// ---- connections ----

func (s *Store) List() []db.ConnConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]db.ConnConfig{}, s.conns...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[i].Group < out[j].Group
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func (s *Store) Get(id string) (db.ConnConfig, db.Secrets, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		if c.ID == id {
			return c, s.secrets[id], true
		}
	}
	return db.ConnConfig{}, db.Secrets{}, false
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Save stores a connection; sec replaces the stored secrets when not nil.
func (s *Store) Save(c db.ConnConfig, sec *db.Secrets) (db.ConnConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.ID == "" {
		c.ID = newID()
	}
	replaced := false
	for i := range s.conns {
		if s.conns[i].ID == c.ID {
			s.conns[i] = c
			replaced = true
		}
	}
	if !replaced {
		s.conns = append(s.conns, c)
	}
	if err := writeJSON(filepath.Join(s.dir, "connections.json"), s.conns); err != nil {
		return c, err
	}
	if sec != nil {
		s.secrets[c.ID] = *sec
		if err := s.saveSecrets(); err != nil {
			return c, fmt.Errorf("บันทึกรหัสผ่านไม่ได้: %w", err)
		}
	}
	return c, nil
}

func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.conns[:0]
	for _, c := range s.conns {
		if c.ID != id {
			out = append(out, c)
		}
	}
	s.conns = out
	delete(s.secrets, id)
	if err := writeJSON(filepath.Join(s.dir, "connections.json"), s.conns); err != nil {
		return err
	}
	return s.saveSecrets()
}

func (s *Store) NewID() string { return newID() }

// ---- settings ----

func (s *Store) Settings() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]any{}
	for k, v := range s.settings {
		out[k] = v
	}
	return out
}

func (s *Store) SaveSettings(v map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, val := range v {
		if k == "secretBackend" {
			continue
		}
		s.settings[k] = val
	}
	return writeJSON(filepath.Join(s.dir, "settings.json"), s.settings)
}

// ---- history ----

type HistoryItem struct {
	Time  time.Time `json:"time"`
	Conn  string    `json:"conn"`
	DB    string    `json:"db"`
	SQL   string    `json:"sql"`
	Ms    float64   `json:"ms"`
	Error string    `json:"error,omitempty"`
	Rows  int       `json:"rows"`
}

const historyCap = 2000

func (s *Store) loadHistory() {
	if !s.histLoad {
		readJSON(filepath.Join(s.dir, "history.json"), &s.history)
		s.histLoad = true
	}
}

func (s *Store) AddHistory(items ...HistoryItem) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadHistory()
	s.history = append(s.history, items...)
	if len(s.history) > historyCap {
		s.history = s.history[len(s.history)-historyCap:]
	}
	writeJSON(filepath.Join(s.dir, "history.json"), s.history)
}

// History returns the newest entries first, filtered by connection and text.
func (s *Store) History(conn, q string, limit int) []HistoryItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadHistory()
	q = strings.ToLower(q)
	var out []HistoryItem
	for i := len(s.history) - 1; i >= 0 && len(out) < limit; i-- {
		h := s.history[i]
		if conn != "" && h.Conn != conn {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(h.SQL), q) {
			continue
		}
		out = append(out, h)
	}
	return out
}

func (s *Store) ClearHistory(conn string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadHistory()
	var keep []HistoryItem
	for _, item := range s.history {
		if item.Conn != conn {
			keep = append(keep, item)
		}
	}
	if err := writeJSON(filepath.Join(s.dir, "history.json"), keep); err != nil {
		return err
	}
	s.history = keep
	return nil
}

// ---- recent SQL files ----

const maxRecent = 15

// RecentFiles lists the SQL files opened or saved in the editor, newest
// first. The list is kept apart from the settings the window may write, so
// only the app itself decides which paths the editor may reopen.
func (s *Store) RecentFiles() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	readJSON(filepath.Join(s.dir, "recent.json"), &out)
	return out
}

// AddRecent moves a path to the top of the recent files.
func (s *Store) AddRecent(path string) error {
	return s.editRecent(func(list []string) []string {
		out := []string{path}
		for _, p := range list {
			if p != path && len(out) < maxRecent {
				out = append(out, p)
			}
		}
		return out
	})
}

// ForgetRecent removes a path from the recent files.
func (s *Store) ForgetRecent(path string) error {
	return s.editRecent(func(list []string) []string {
		out := []string{}
		for _, p := range list {
			if p != path {
				out = append(out, p)
			}
		}
		return out
	})
}

func (s *Store) editRecent(f func([]string) []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	file := filepath.Join(s.dir, "recent.json")
	var list []string
	readJSON(file, &list)
	return writeJSON(file, f(list))
}
