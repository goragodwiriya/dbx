// Package db holds everything that talks to a database: the executors that
// carry statements (direct, over SSH, or through the PHP tunnel), the SQL
// dialects that know each engine's catalog, and the statement splitter.
package db

import (
	"context"
	"errors"
)

// Driver names the database engine.
type Driver string

const (
	MySQL    Driver = "mysql"
	Postgres Driver = "postgres"
	SQLite   Driver = "sqlite"
	MSSQL    Driver = "mssql" // Microsoft SQL Server
)

// Transport names how the app reaches the database.
const (
	ViaDirect = "direct"
	ViaSSH    = "ssh"
	ViaHTTP   = "http"
)

// ConnConfig is one saved connection. Secrets live in Secrets, never here,
// so this struct can be written to disk and shown to the UI as-is.
type ConnConfig struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Group       string     `json:"group"`
	Color       string     `json:"color"`
	Env         string     `json:"env"` // dev | test | prod
	ReadOnly    bool       `json:"readOnly"`
	Driver      Driver     `json:"driver"`
	Via         string     `json:"via"`
	Host        string     `json:"host"`
	Port        int        `json:"port"`
	User        string     `json:"user"`
	Database    string     `json:"database"` // optional default database
	Path        string     `json:"path"`     // SQLite file
	SSLMode     string     `json:"sslMode"`  // PostgreSQL: disable | prefer | require
	CAFile      string     `json:"caFile"`
	HistoryMode string     `json:"historyMode"` // empty = disabled in production, enabled elsewhere
	SSH         SSHConfig  `json:"ssh"`
	HTTP        HTTPConfig `json:"http"`
	Timeout     int        `json:"timeout"` // seconds; 0 = default
}

type SSHConfig struct {
	Host    string `json:"host"`
	Port    int    `json:"port"`
	User    string `json:"user"`
	Auth    string `json:"auth"` // password | key | agent
	KeyPath string `json:"keyPath"`
	HostKey string `json:"hostKey"` // SHA256 fingerprint accepted on first use
}

type HTTPConfig struct {
	CAFile     string `json:"caFile"`
	URL        string `json:"url"`
	Insecure   bool   `json:"insecure"`   // accept a self-signed certificate
	SiteConfig bool   `json:"siteConfig"` // let tunnel.php use the site's own credentials
}

// Secrets are stored apart from ConnConfig (keyring or encrypted file).
type Secrets struct {
	Password      string `json:"password,omitempty"`
	SSHPassword   string `json:"sshPassword,omitempty"`
	SSHPassphrase string `json:"sshPassphrase,omitempty"`
	TunnelKey     string `json:"tunnelKey,omitempty"`
}

// Stmt is one statement with optional positional parameters written as ?.
type Stmt struct {
	SQL    string `json:"sql"`
	Params []any  `json:"params,omitempty"`
}

// ExecOptions shape one Exec call.
type ExecOptions struct {
	Tx          bool   // run every statement in one transaction
	Limit       int    // most rows to return per statement (0 = default)
	MaxBytes    int    // stop reading rows past this many bytes (0 = default)
	StopOnError bool   // stop at the first failing statement
	Session     string // pin a connection so session state survives between calls
	RequireRow  bool   // a write that touches no row is an error (row changed by someone else)
	FullBinary  bool   // return binary values over MaxInlineBinary in full (copies, not the UI)
}

// ErrNoRow is the message for a RequireRow statement that matched nothing.
const ErrNoRow = "ไม่พบแถวนี้แล้ว — อาจถูกแก้หรือลบไปโดยผู้อื่น กดรีเฟรชแล้วลองใหม่"

const (
	DefaultLimit    = 1000
	DefaultMaxBytes = 32 << 20
)

// Column describes one result column.
type Column struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// Bin is a binary cell. B holds base64 data unless the value was too large,
// in which case only N (the size in bytes) is filled.
type Bin struct {
	B string `json:"b"`
	N int    `json:"n"`
}

// StmtResult is the outcome of one statement. Cells are nil, string or Bin.
type StmtResult struct {
	SQL      string   `json:"sql"`
	Columns  []Column `json:"columns,omitempty"`
	Rows     [][]any  `json:"rows,omitempty"`
	HasRows  bool     `json:"hasRows"`
	More     bool     `json:"more"`
	Affected int64    `json:"affected"`
	InsertID int64    `json:"insertId"`
	Error    string   `json:"error,omitempty"`
	Ms       float64  `json:"ms"`
	// Sets holds further result sets of the same statement (a SQL Server
	// batch can return several).
	Sets []StmtResult `json:"sets,omitempty"`
}

// Executor carries statements to one server. Every implementation (direct,
// SSH, HTTP tunnel) behaves the same, so dialects never care which is used.
type Executor interface {
	Exec(ctx context.Context, database string, stmts []Stmt, opt ExecOptions) ([]StmtResult, error)
	// Stateful reports whether sessions keep state between calls.
	Stateful() bool
	CloseSession(id string)
	Cancel(session string)
	Close() error
}

// ErrCancelled is returned when the user stops a running statement.
var ErrCancelled = errors.New("cancelled")

// Query runs one statement and returns its result or its error.
func Query(ctx context.Context, ex Executor, database, sql string, params ...any) (*StmtResult, error) {
	res, err := ex.Exec(ctx, database, []Stmt{{SQL: sql, Params: params}}, ExecOptions{Limit: -1, StopOnError: true})
	if err != nil {
		return nil, err
	}
	if len(res) == 0 {
		return &StmtResult{}, nil
	}
	if res[0].Error != "" {
		return nil, errors.New(res[0].Error)
	}
	return &res[0], nil
}

// Str returns a cell as text ("" for NULL).
func Str(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case Bin:
		return t.B
	default:
		return ""
	}
}

// Col returns the index of a column by name (case-insensitive), or -1.
func (r *StmtResult) Col(name string) int {
	for i, c := range r.Columns {
		if equalFold(c.Name, name) {
			return i
		}
	}
	return -1
}

// Get returns the text of a named column in a row.
func (r *StmtResult) Get(row []any, name string) string {
	i := r.Col(name)
	if i < 0 || i >= len(row) {
		return ""
	}
	return Str(row[i])
}

// IsNull reports whether a named column in a row is NULL.
func (r *StmtResult) IsNull(row []any, name string) bool {
	i := r.Col(name)
	return i < 0 || i >= len(row) || row[i] == nil
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 32
		}
		if 'A' <= y && y <= 'Z' {
			y += 32
		}
		if x != y {
			return false
		}
	}
	return true
}
