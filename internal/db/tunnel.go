package db

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

// Tunnel protocol v1 — see docs/PROTOCOL.md.
//
//	body  = "DBX1" + cipher id ('A' AES-256-GCM | 'X' XChaCha20-Poly1305) + nonce + ciphertext||tag
//	AAD   = the first five bytes
//	plain = 'J' + JSON  |  'Z' + zlib(JSON)
const (
	tunnelMagic   = "DBX1"
	TunnelVersion = 1
)

// TunnelInfo is what tunnel.php reports about its host.
type TunnelInfo struct {
	Version       int               `json:"version"`
	PHP           string            `json:"php"`
	SAPI          string            `json:"sapi"`
	Server        string            `json:"server"`
	OS            string            `json:"os"`
	Drivers       []string          `json:"drivers"`
	Ext           map[string]bool   `json:"ext"`
	Limits        map[string]string `json:"limits"`
	ReadOnly      bool              `json:"readonly"`
	SiteConfig    bool              `json:"siteConfig"`
	Site          map[string]string `json:"site"`
	ServerVersion string            `json:"serverVersion"`
	ConnectError  string            `json:"connectError"`
	Time          int64             `json:"time"`
	Cipher        string            `json:"cipher"`
}

type tunnelExecutor struct {
	cfg    ConnConfig
	sec    Secrets
	key    []byte
	client *http.Client

	mu      sync.Mutex
	cipher  byte
	cancels map[string]context.CancelFunc
}

func newTunnel(cfg ConnConfig, sec Secrets) (*tunnelExecutor, error) {
	if strings.TrimSpace(cfg.HTTP.URL) == "" {
		return nil, errors.New("ยังไม่ได้ใส่ URL ของ tunnel")
	}
	key, err := base64.StdEncoding.DecodeString(sec.TunnelKey)
	if err != nil || len(key) != 32 {
		return nil, errors.New("กุญแจของ tunnel ไม่ถูกต้อง — สร้างไฟล์ tunnel.php ใหม่จากหน้าการเชื่อมต่อ")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.HTTP.Insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	timeout := time.Duration(cfg.Timeout) * time.Second
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	return &tunnelExecutor{cfg: cfg, sec: sec, key: key, client: &http.Client{Transport: tr, Timeout: timeout}, cipher: 'A', cancels: map[string]context.CancelFunc{}}, nil
}

// NewTunnelKey makes a fresh random key, base64 encoded.
func NewTunnelKey() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

func seal(key []byte, id byte, plain []byte) ([]byte, error) {
	head := []byte(tunnelMagic + string(id))
	var aead cipher.AEAD
	var err error
	switch id {
	case 'A':
		blk, e := aes.NewCipher(key)
		if e != nil {
			return nil, e
		}
		aead, err = cipher.NewGCM(blk)
	case 'X':
		aead, err = chacha20poly1305.NewX(key)
	default:
		return nil, fmt.Errorf("unknown cipher %c", id)
	}
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := append(head, nonce...)
	return aead.Seal(out, nonce, plain, head), nil
}

func unseal(key []byte, body []byte) ([]byte, byte, error) {
	if len(body) < 5 || string(body[:4]) != tunnelMagic {
		return nil, 0, errors.New("not a tunnel message")
	}
	id := body[4]
	head := body[:5]
	var aead cipher.AEAD
	var err error
	switch id {
	case 'A':
		blk, e := aes.NewCipher(key)
		if e != nil {
			return nil, 0, e
		}
		aead, err = cipher.NewGCM(blk)
	case 'X':
		aead, err = chacha20poly1305.NewX(key)
	default:
		return nil, 0, fmt.Errorf("unknown cipher %c", id)
	}
	if err != nil {
		return nil, 0, err
	}
	ns := aead.NonceSize()
	if len(body) < 5+ns+aead.Overhead() {
		return nil, 0, errors.New("short message")
	}
	plain, err := aead.Open(nil, body[5:5+ns], body[5+ns:], head)
	return plain, id, err
}

func frame(js []byte) []byte {
	if len(js) < 1024 {
		return append([]byte{'J'}, js...)
	}
	var b bytes.Buffer
	b.WriteByte('Z')
	w, _ := zlib.NewWriterLevel(&b, zlib.BestSpeed)
	w.Write(js)
	w.Close()
	return b.Bytes()
}

func unframe(p []byte) ([]byte, error) {
	if len(p) == 0 {
		return nil, errors.New("empty")
	}
	switch p[0] {
	case 'J':
		return p[1:], nil
	case 'Z':
		r, err := zlib.NewReader(bytes.NewReader(p[1:]))
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return io.ReadAll(r)
	}
	return nil, errors.New("unknown frame")
}

var reTags = regexp.MustCompile(`<[^>]+>`)

func snippet(b []byte) string {
	s := reTags.ReplaceAllString(string(b), " ")
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

type tunnelStatus struct {
	OK    bool   `json:"ok"`
	Code  string `json:"code"`
	Error string `json:"error"`
}

var errNotFound = errors.New("404")

func (t *tunnelExecutor) post(ctx context.Context, id byte, payload []byte) ([]byte, error) {
	body, err := seal(t.key, id, frame(payload))
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.cfg.HTTP.URL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("URL ไม่ถูกต้อง: %w", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("User-Agent", "dbx-tunnel/1")
	resp, err := t.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ErrCancelled
		}
		return nil, fmt.Errorf("ติดต่อ %s ไม่ได้: %w", t.cfg.HTTP.URL, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("อ่านคำตอบจาก tunnel ไม่ครบ: %w", err)
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, errNotFound
	}
	if !bytes.HasPrefix(raw, []byte(tunnelMagic)) {
		switch {
		case bytes.Contains(raw, []byte("<?php")):
			return nil, errors.New("เซิร์ฟเวอร์ส่งซอร์ส PHP กลับมา — URL นี้ไม่ได้รัน PHP")
		case resp.StatusCode >= 400:
			return nil, fmt.Errorf("tunnel ตอบ HTTP %d: %s", resp.StatusCode, snippet(raw))
		default:
			return nil, fmt.Errorf("คำตอบไม่ใช่ของ tunnel (อาจมี PHP error): %s", snippet(raw))
		}
	}
	plain, _, err := unseal(t.key, raw)
	if err != nil {
		return nil, errors.New("ถอดรหัสคำตอบไม่ได้ — กุญแจไม่ตรงกับไฟล์ tunnel.php")
	}
	return unframe(plain)
}

// call sends one request and decodes the reply into out.
func (t *tunnelExecutor) call(ctx context.Context, req map[string]any, out any) error {
	idb := make([]byte, 12)
	rand.Read(idb)
	req["v"] = TunnelVersion
	req["ts"] = time.Now().Unix()
	req["id"] = hex.EncodeToString(idb)
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	t.mu.Lock()
	id := t.cipher
	t.mu.Unlock()
	js, err := t.post(ctx, id, payload)
	if errors.Is(err, errNotFound) && id == 'A' {
		// Maybe the host lacks openssl; try libsodium before giving up.
		idb2 := make([]byte, 12)
		rand.Read(idb2)
		req["id"] = hex.EncodeToString(idb2)
		payload, _ = json.Marshal(req)
		if js2, err2 := t.post(ctx, 'X', payload); err2 == nil {
			t.mu.Lock()
			t.cipher = 'X'
			t.mu.Unlock()
			js, err = js2, nil
		}
	}
	if errors.Is(err, errNotFound) {
		return errors.New("tunnel ตอบ 404 — ไม่พบไฟล์ที่ URL นี้ หรือกุญแจไม่ตรง/หมดอายุ/IP ไม่ได้รับอนุญาต")
	}
	if err != nil {
		return err
	}
	var st tunnelStatus
	if err := json.Unmarshal(js, &st); err != nil {
		return fmt.Errorf("อ่าน JSON จาก tunnel ไม่ได้: %w", err)
	}
	if !st.OK {
		return tunnelError(st)
	}
	if out != nil {
		return json.Unmarshal(js, out)
	}
	return nil
}

func tunnelError(st tunnelStatus) error {
	switch st.Code {
	case "CLOCK":
		return fmt.Errorf("นาฬิกาของเครื่องนี้กับเซิร์ฟเวอร์ต่างกันเกิน 5 นาที (%s)", st.Error)
	case "REPLAY":
		return errors.New("tunnel ปฏิเสธคำขอซ้ำ (replay)")
	case "READONLY":
		return errors.New("tunnel นี้ตั้งเป็นอ่านอย่างเดียว: " + st.Error)
	case "NOCONN":
		return errors.New("tunnel ไม่รู้ว่าจะต่อฐานข้อมูลไหน: " + st.Error)
	case "DRIVER":
		return errors.New("PHP บนโฮสต์ไม่มีไดรเวอร์: " + st.Error)
	}
	return errors.New(st.Error)
}

func (t *tunnelExecutor) connParams() map[string]any {
	if t.cfg.HTTP.SiteConfig {
		return nil
	}
	drv := map[Driver]string{MySQL: "mysql", Postgres: "pgsql", SQLite: "sqlite"}[t.cfg.Driver]
	port := t.cfg.Port
	if port == 0 {
		port = map[Driver]int{MySQL: 3306, Postgres: 5432}[t.cfg.Driver]
	}
	host := t.cfg.Host
	if host == "" {
		host = "localhost"
	}
	return map[string]any{"driver": drv, "host": host, "port": port, "user": t.cfg.User, "pass": t.sec.Password, "dbname": t.cfg.Database, "path": t.cfg.Path}
}

// Ping asks the tunnel about its host and, with connect, tries the database.
func (t *tunnelExecutor) Ping(ctx context.Context, connect bool) (*TunnelInfo, error) {
	req := map[string]any{"op": "ping", "connect": connect}
	if c := t.connParams(); c != nil {
		req["conn"] = c
	}
	var info TunnelInfo
	if err := t.call(ctx, req, &info); err != nil {
		return nil, err
	}
	t.mu.Lock()
	info.Cipher = map[byte]string{'A': "AES-256-GCM", 'X': "XChaCha20-Poly1305"}[t.cipher]
	t.mu.Unlock()
	return &info, nil
}

// Remove asks tunnel.php to delete itself from the host.
func (t *tunnelExecutor) Remove(ctx context.Context) error {
	return t.call(ctx, map[string]any{"op": "remove"}, nil)
}

type wireStmt struct {
	SQL    string `json:"sql"`
	Params []any  `json:"params,omitempty"`
	Rows   bool   `json:"rows"`
}

func (t *tunnelExecutor) Exec(ctx context.Context, db string, stmts []Stmt, opt ExecOptions) ([]StmtResult, error) {
	limit := opt.Limit
	if limit == 0 {
		limit = DefaultLimit
	}
	maxBytes := opt.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 8 << 20
	}
	ws := make([]wireStmt, len(stmts))
	for i, s := range stmts {
		ws[i] = wireStmt{SQL: s.SQL, Params: s.Params, Rows: ReturnsRows(s.SQL, t.cfg.Driver)}
	}
	req := map[string]any{"op": "exec", "db": db, "stmts": ws, "tx": opt.Tx, "limit": limit, "maxBytes": maxBytes, "stopOnError": opt.StopOnError, "requireRow": opt.RequireRow}
	if c := t.connParams(); c != nil {
		req["conn"] = c
	}
	if opt.Session != "" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		t.mu.Lock()
		t.cancels[opt.Session] = cancel
		t.mu.Unlock()
		defer func() {
			t.mu.Lock()
			delete(t.cancels, opt.Session)
			t.mu.Unlock()
			cancel()
		}()
	}
	var resp struct {
		Results []StmtResult `json:"results"`
	}
	if err := t.call(ctx, req, &resp); err != nil {
		return nil, err
	}
	for i := range resp.Results {
		if resp.Results[i].Error == "NOROW" {
			resp.Results[i].Error = ErrNoRow
		}
		for _, row := range resp.Results[i].Rows {
			for j := range row {
				row[j] = DecodeCell(row[j])
			}
		}
	}
	return resp.Results, nil
}

func (t *tunnelExecutor) Stateful() bool       { return false }
func (t *tunnelExecutor) CloseSession(_ string) {}

// Cancel abandons the HTTP request. The host may still finish the statement.
func (t *tunnelExecutor) Cancel(session string) {
	t.mu.Lock()
	c := t.cancels[session]
	t.mu.Unlock()
	if c != nil {
		c()
	}
}

func (t *tunnelExecutor) Close() error {
	t.client.CloseIdleConnections()
	return nil
}
