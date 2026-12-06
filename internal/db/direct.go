package db

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	mssql "github.com/microsoft/go-mssqldb"
	_ "modernc.org/sqlite"
)

// NewExecutor opens an executor for a saved connection. Nothing connects
// until the first statement runs.
func NewExecutor(cfg ConnConfig, sec Secrets) (Executor, error) {
	switch cfg.Via {
	case ViaHTTP:
		return newTunnel(cfg, sec)
	case ViaSSH:
		if cfg.Driver == SQLite {
			return nil, errors.New("SQLite ผ่าน SSH ยังไม่รองรับ — ใช้ HTTP tunnel สำหรับไฟล์บนเซิร์ฟเวอร์")
		}
		e := newSQLExecutor(cfg, sec)
		e.ssh = &sshDialer{cfg: cfg.SSH, sec: sec, timeout: e.timeout}
		return e, nil
	default:
		return newSQLExecutor(cfg, sec), nil
	}
}

type session struct {
	mu        sync.Mutex
	conn      *sql.Conn
	db        string
	serverID  string
	runCancel context.CancelFunc
}

type sqlExecutor struct {
	cfg      ConnConfig
	sec      Secrets
	ssh      *sshDialer
	timeout  time.Duration
	dialect  Dialect
	mu       sync.Mutex
	pools    map[string]*sql.DB
	sessions map[string]*session
}

func newSQLExecutor(cfg ConnConfig, sec Secrets) *sqlExecutor {
	t := time.Duration(cfg.Timeout) * time.Second
	if t <= 0 {
		t = 15 * time.Second
	}
	return &sqlExecutor{cfg: cfg, sec: sec, timeout: t, dialect: NewDialect(cfg.Driver, ""), pools: map[string]*sql.DB{}, sessions: map[string]*session{}}
}

func (e *sqlExecutor) Stateful() bool { return true }

// HostKey reports the SSH host key fingerprint seen on the last connect.
func (e *sqlExecutor) HostKey() string {
	if e.ssh == nil {
		return ""
	}
	return e.ssh.Seen()
}

func (e *sqlExecutor) poolKey(db string) string {
	switch e.cfg.Driver {
	case SQLite:
		return ""
	case Postgres:
		if db == "" {
			db = e.cfg.Database
		}
		if db == "" {
			db = "postgres"
		}
	}
	return db
}

func (e *sqlExecutor) pool(db string) (*sql.DB, error) {
	key := e.poolKey(db)
	e.mu.Lock()
	defer e.mu.Unlock()
	if p, ok := e.pools[key]; ok {
		return p, nil
	}
	p, err := e.open(key)
	if err != nil {
		return nil, err
	}
	p.SetMaxOpenConns(8)
	p.SetMaxIdleConns(2)
	p.SetConnMaxIdleTime(5 * time.Minute)
	e.pools[key] = p
	return p, nil
}

func (e *sqlExecutor) dialFunc() func(ctx context.Context, network, addr string) (net.Conn, error) {
	if e.ssh != nil {
		return e.ssh.Dial
	}
	d := &net.Dialer{Timeout: e.timeout, KeepAlive: 30 * time.Second}
	return d.DialContext
}

func (e *sqlExecutor) hostPort(defPort int) string {
	host := e.cfg.Host
	if host == "" {
		host = "127.0.0.1"
	}
	port := e.cfg.Port
	if port == 0 {
		port = defPort
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func pgQuote(v string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(v) + "'"
}

func certificatePool(path string) (*x509.CertPool, error) {
	if path == "" {
		return nil, nil
	}
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("ไฟล์ CA ต้องเป็นใบรับรอง PEM")
	}
	return pool, nil
}

func (e *sqlExecutor) sslMode() string {
	if e.ssh == nil && e.cfg.Env == "prod" {
		return "verify-full"
	}
	// Older profiles stored PostgreSQL's default "prefer" for MySQL as well.
	if e.cfg.SSLMode != "" && !(e.cfg.Driver == MySQL && e.cfg.SSLMode == "prefer") {
		return e.cfg.SSLMode
	}
	if e.ssh != nil || (e.cfg.Env != "prod" && (e.cfg.Host == "" || e.cfg.Host == "localhost" || net.ParseIP(e.cfg.Host).IsLoopback())) {
		return "disable"
	}
	return "verify-full"
}

func (e *sqlExecutor) open(db string) (*sql.DB, error) {
	switch e.cfg.Driver {
	case MySQL:
		mc := mysql.NewConfig()
		mc.User = e.cfg.User
		mc.Passwd = e.sec.Password
		mc.Net = "tcp"
		mc.Addr = e.hostPort(3306)
		mc.DBName = db
		mc.Timeout = e.timeout
		mc.ClientFoundRows = true
		mode := e.sslMode()
		switch mode {
		case "verify-full":
			roots, err := certificatePool(e.cfg.CAFile)
			if err != nil {
				return nil, err
			}
			mc.TLS = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
		case "disable":
		default:
			return nil, fmt.Errorf("unsupported MySQL TLS mode %q", mode)
		}
		mc.AllowCleartextPasswords = e.ssh != nil || mc.TLS != nil
		mc.DialFunc = e.dialFunc()
		mc.Loc = time.Local
		if err := mc.Apply(mysql.Charset("utf8mb4", "")); err != nil {
			return nil, err
		}
		conn, err := mysql.NewConnector(mc)
		if err != nil {
			return nil, err
		}
		return sql.OpenDB(conn), nil
	case Postgres:
		ssl := e.sslMode()
		host, port, _ := net.SplitHostPort(e.hostPort(5432))
		dsn := fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=%s connect_timeout=%d application_name=dbx",
			pgQuote(host), port, pgQuote(e.cfg.User), pgQuote(e.sec.Password), pgQuote(db), pgQuote(ssl), int(e.timeout.Seconds()))
		if e.cfg.CAFile != "" {
			dsn += " sslrootcert=" + pgQuote(e.cfg.CAFile)
		}
		pc, err := pgx.ParseConfig(dsn)
		if err != nil {
			return nil, err
		}
		pc.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
		pc.DialFunc = e.dialFunc()
		return stdlib.OpenDB(*pc), nil
	case SQLite:
		path := e.cfg.Path
		if path == "" {
			return nil, errors.New("ยังไม่ได้ระบุไฟล์ SQLite")
		}
		if strings.ContainsAny(path, "?#") {
			return nil, errors.New("ชื่อไฟล์ SQLite ห้ามมี ? หรือ #")
		}
		opts := "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
		if e.cfg.ReadOnly {
			opts += "&mode=ro&_pragma=query_only(1)"
		}
		return sql.Open("sqlite", "file:"+path+opts)
	case MSSQL:
		return e.openMSSQL(db)
	}
	return nil, fmt.Errorf("ไม่รู้จักชนิดฐานข้อมูล %q", e.cfg.Driver)
}

// dialerFunc lets the SQL Server driver dial through SSH like the others.
type dialerFunc func(ctx context.Context, network, addr string) (net.Conn, error)

func (f dialerFunc) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return f(ctx, network, addr)
}

func (e *sqlExecutor) openMSSQL(db string) (*sql.DB, error) {
	host := e.cfg.Host
	if host == "" {
		host = "127.0.0.1"
	}
	q := url.Values{}
	q.Set("app name", "dbx")
	q.Set("dial timeout", strconv.Itoa(int(e.timeout.Seconds())))
	if db == "" {
		db = e.cfg.Database
	}
	if db != "" {
		q.Set("database", db)
	}
	switch mode := e.sslMode(); mode {
	case "verify-full":
		q.Set("encrypt", "true")
		q.Set("TrustServerCertificate", "false")
		if e.cfg.CAFile != "" {
			q.Set("certificate", e.cfg.CAFile)
		}
	case "require":
		q.Set("encrypt", "true")
		q.Set("TrustServerCertificate", "true")
	case "prefer":
		q.Set("encrypt", "false") // the login is encrypted, the rest only if the server insists
	case "disable":
		q.Set("encrypt", "disable")
	default:
		return nil, fmt.Errorf("unsupported SQL Server TLS mode %q", mode)
	}
	u := &url.URL{Scheme: "sqlserver", User: url.UserPassword(e.cfg.User, e.sec.Password), RawQuery: q.Encode()}
	// host\INSTANCE names a named instance (found through SQL Browser).
	if h, inst, ok := strings.Cut(host, `\`); ok {
		u.Host, u.Path = h, "/"+inst
		if e.cfg.Port != 0 {
			u.Host = net.JoinHostPort(h, strconv.Itoa(e.cfg.Port))
		}
	} else {
		u.Host = e.hostPort(1433)
	}
	c, err := mssql.NewConnector(u.String())
	if err != nil {
		return nil, err
	}
	c.Dialer = dialerFunc(e.dialFunc())
	return sql.OpenDB(c), nil
}

func (e *sqlExecutor) getSession(ctx context.Context, id, db string) (*session, error) {
	e.mu.Lock()
	s := e.sessions[id]
	e.mu.Unlock()
	if s != nil && s.db != db {
		switch e.cfg.Driver {
		case MySQL, MSSQL:
			if db != "" {
				use := "USE " + quoteWith(db, '`')
				if e.cfg.Driver == MSSQL {
					use = "USE [" + strings.ReplaceAll(db, "]", "]]") + "]"
				}
				if _, err := s.conn.ExecContext(ctx, use); err != nil {
					return nil, err
				}
			}
			s.db = db
		case Postgres:
			if e.poolKey(db) != e.poolKey(s.db) {
				e.CloseSession(id)
				s = nil
			} else {
				s.db = db
			}
		default:
			s.db = db
		}
	}
	if s != nil {
		return s, nil
	}
	p, err := e.pool(db)
	if err != nil {
		return nil, err
	}
	c, err := p.Conn(ctx)
	if err != nil {
		return nil, err
	}
	s = &session{conn: c, db: db}
	if q := e.dialect.ConnIDSQL(); q != "" {
		var v any
		if err := c.QueryRowContext(ctx, q).Scan(&v); err == nil {
			cell, _ := NormalizeCell(v, "")
			s.serverID = Str(cell)
		}
	}
	e.mu.Lock()
	e.sessions[id] = s
	e.mu.Unlock()
	return s, nil
}

func (e *sqlExecutor) CloseSession(id string) {
	e.mu.Lock()
	s := e.sessions[id]
	delete(e.sessions, id)
	e.mu.Unlock()
	if s != nil {
		// The session may have changed its connection (USE, SET, PRAGMA,
		// temporary tables). Throw it away rather than hand it back to the
		// pool, where the next caller would inherit those settings.
		s.conn.Raw(func(any) error { return driver.ErrBadConn })
		s.conn.Close()
	}
}

// Cancel stops the statement running on a session. MySQL and PostgreSQL get
// a KILL/cancel from a second connection so the session itself survives.
func (e *sqlExecutor) Cancel(id string) {
	e.mu.Lock()
	s := e.sessions[id]
	e.mu.Unlock()
	if s == nil {
		return
	}
	if q := e.dialect.CancelSQL(s.serverID); q != "" {
		if p, err := e.pool(s.db); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			p.ExecContext(ctx, q)
			cancel()
		}
		return
	}
	if s.runCancel != nil {
		s.runCancel()
	}
}

// Release closes pools and sessions bound to one database (before DROP DATABASE).
func (e *sqlExecutor) Release(db string) {
	e.mu.Lock()
	key := e.poolKey(db)
	p := e.pools[key]
	delete(e.pools, key)
	var drop []string
	for id, s := range e.sessions {
		if e.poolKey(s.db) == key {
			drop = append(drop, id)
		}
	}
	e.mu.Unlock()
	for _, id := range drop {
		e.CloseSession(id)
	}
	if p != nil {
		p.Close()
	}
}

func (e *sqlExecutor) Close() error {
	e.mu.Lock()
	sessions := e.sessions
	pools := e.pools
	e.sessions = map[string]*session{}
	e.pools = map[string]*sql.DB{}
	e.mu.Unlock()
	for _, s := range sessions {
		s.conn.Close()
	}
	for _, p := range pools {
		p.Close()
	}
	if e.ssh != nil {
		e.ssh.Close()
	}
	return nil
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func badConn(err error) bool {
	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) || errors.Is(err, mysql.ErrInvalidConn)
}

func (e *sqlExecutor) Exec(ctx context.Context, db string, stmts []Stmt, opt ExecOptions) ([]StmtResult, error) {
	var conn *sql.Conn
	var sess *session
	if opt.Session != "" {
		s, err := e.getSession(ctx, opt.Session, db)
		if err != nil {
			if badConn(err) {
				e.CloseSession(opt.Session)
				s, err = e.getSession(ctx, opt.Session, db)
			}
			if err != nil {
				return nil, err
			}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		sess, conn = s, s.conn
	} else {
		p, err := e.pool(db)
		if err != nil {
			return nil, err
		}
		c, err := p.Conn(ctx)
		if err != nil {
			return nil, err
		}
		defer c.Close()
		conn = c
	}
	runCtx := ctx
	// SQLite and SQL Server stop a statement by cancelling its context (see
	// Cancel); the others are stopped from a second connection.
	if sess != nil && (e.cfg.Driver == SQLite || e.cfg.Driver == MSSQL) {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithCancel(ctx)
		sess.runCancel = cancel
		defer func() { cancel(); sess.runCancel = nil }()
	}
	var q queryer = conn
	var tx *sql.Tx
	if opt.Tx {
		t, err := conn.BeginTx(runCtx, nil)
		if err != nil {
			if sess != nil && badConn(err) {
				e.CloseSession(opt.Session)
			}
			return nil, err
		}
		tx, q = t, t
	}
	results := make([]StmtResult, 0, len(stmts))
	failed := false
	budget := opt.MaxBytes
	if budget <= 0 {
		budget = DefaultMaxBytes
	}
	for i, st := range stmts {
		r := runStmt(runCtx, q, st, opt, e.cfg.Driver, &budget)
		if i == 0 && sess != nil && tx == nil && r.badConn {
			// The pinned connection had died while idle; nothing reached the server.
			e.CloseSession(opt.Session)
			s, err := e.getSession(ctx, opt.Session, db)
			if err != nil {
				return nil, err
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			sess, q = s, s.conn
			r = runStmt(runCtx, q, st, opt, e.cfg.Driver, &budget)
		}
		if opt.RequireRow && r.Error == "" && !r.HasRows && r.Affected == 0 {
			r.Error = ErrNoRow
		}
		results = append(results, r.StmtResult)
		if r.Error != "" {
			failed = true
			if opt.StopOnError || opt.Tx {
				break
			}
		}
	}
	if tx != nil {
		if failed {
			tx.Rollback()
		} else if err := tx.Commit(); err != nil {
			results[len(results)-1].Error = "COMMIT: " + err.Error()
		}
	}
	return results, nil
}

type stmtOutcome struct {
	StmtResult
	badConn bool
}

func runStmt(ctx context.Context, q queryer, st Stmt, opt ExecOptions, d Driver, budget *int) (out stmtOutcome) {
	out = stmtOutcome{StmtResult: StmtResult{SQL: st.SQL}}
	text := st.SQL
	args := make([]any, len(st.Params))
	for i, p := range st.Params {
		args[i] = ParamValue(p)
	}
	if d == Postgres && len(args) > 0 {
		text = RebindDollar(text)
	}
	if d == MSSQL && len(args) > 0 {
		text, args = RebindAt(text, args)
	}
	limit := opt.Limit
	if limit == 0 {
		limit = DefaultLimit
	}
	start := time.Now()
	defer func() { out.Ms = float64(time.Since(start).Microseconds()) / 1000 }()
	if ReturnsRows(st.SQL, d) {
		rows, err := q.QueryContext(ctx, text, args...)
		if err != nil {
			out.Error, out.badConn = errText(err), badConn(err)
			return out
		}
		defer rows.Close()
		out.HasRows = true
		if d == MSSQL {
			readSets(rows, &out.StmtResult, limit, budget, opt.FullBinary)
			return out
		}
		if err := readRows(rows, &out.StmtResult, limit, budget, opt.FullBinary); err != nil {
			out.Error = errText(err)
		}
		return out
	}
	res, err := q.ExecContext(ctx, text, args...)
	if err != nil {
		out.Error, out.badConn = errText(err), badConn(err)
		return out
	}
	out.Affected, _ = res.RowsAffected()
	if d != Postgres && d != MSSQL {
		out.InsertID, _ = res.LastInsertId()
	}
	return out
}

// readSets reads every result set of a SQL Server batch. Sets without
// columns (from SET, INSERT …) are left out; the first real one fills r and
// the rest go to r.Sets.
func readSets(rows *sql.Rows, r *StmtResult, limit int, budget *int, fullBinary bool) {
	var sets []StmtResult
	for {
		var cur StmtResult
		cols, _ := rows.Columns()
		err := readRows(rows, &cur, limit, budget, fullBinary)
		if err != nil {
			r.Error = errText(err)
			break
		}
		if len(cols) > 0 {
			cur.SQL, cur.HasRows = r.SQL, true
			sets = append(sets, cur)
		}
		if !rows.NextResultSet() {
			if err := rows.Err(); err != nil {
				r.Error = errText(err)
			}
			break
		}
	}
	if len(sets) == 0 {
		r.HasRows = false
		return
	}
	errText := r.Error
	*r = sets[0]
	r.Error = errText
	if len(sets) > 1 {
		r.Sets = sets[1:]
	}
}

func readRows(rows *sql.Rows, r *StmtResult, limit int, budget *int, fullBinary bool) error {
	types, err := rows.ColumnTypes()
	if err != nil {
		return err
	}
	n := len(types)
	r.Columns = make([]Column, n)
	tnames := make([]string, n)
	for i, t := range types {
		tnames[i] = t.DatabaseTypeName()
		r.Columns[i] = Column{Name: t.Name(), Type: tnames[i]}
	}
	vals := make([]any, n)
	ptrs := make([]any, n)
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	r.Rows = [][]any{}
	for rows.Next() {
		if (limit >= 0 && len(r.Rows) >= limit) || *budget <= 0 {
			r.More = true
			break
		}
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		row := make([]any, n)
		for i := range vals {
			c, size := NormalizeCell(vals[i], tnames[i])
			if fullBinary && Truncated(c) {
				switch b := vals[i].(type) {
				case []byte:
					c = Bin{B: base64.StdEncoding.EncodeToString(b), N: len(b)}
				case string:
					c = Bin{B: base64.StdEncoding.EncodeToString([]byte(b)), N: len(b)}
				}
			}
			row[i] = c
			*budget -= size
		}
		r.Rows = append(r.Rows, row)
	}
	return rows.Err()
}

func errText(err error) string {
	if errors.Is(err, context.Canceled) {
		return "ยกเลิกคำสั่งแล้ว"
	}
	s := err.Error()
	return strings.TrimPrefix(strings.TrimPrefix(s, "ERROR: "), "mssql: ")
}
