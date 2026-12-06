package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"dbx/internal/db"
	"dbx/internal/store"
)

type RunReq struct {
	Conn      string `json:"conn"`
	DB        string `json:"db"`
	Session   string `json:"session"`
	SQL       string `json:"sql"`
	Mode      string `json:"mode"` // all | current | selection
	Cursor    int    `json:"cursor"`
	SelStart  int    `json:"selStart"`
	SelEnd    int    `json:"selEnd"`
	Confirmed bool   `json:"confirmed"`
	Limit     int    `json:"limit"`
}

type RunStmt struct {
	db.StmtResult
	Start    int    `json:"start"` // UTF-16 offsets in the editor text
	End      int    `json:"end"`
	Limited  bool   `json:"limited"`
	Original string `json:"original"`
	Limit    int    `json:"limit"`
}

type RunResult struct {
	NeedConfirm bool      `json:"needConfirm"`
	Reasons     []string  `json:"reasons,omitempty"`
	Results     []RunStmt `json:"results"`
	DB          string    `json:"db"`
	Ms          float64   `json:"ms"`
	Stateful    bool      `json:"stateful"`
}

func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) > 90 {
		return string([]rune(s)[:90]) + "…"
	}
	return s
}

func (a *App) Run(req RunReq) (*RunResult, error) {
	l, err := a.open(req.Conn)
	if err != nil {
		return nil, err
	}
	drv := l.cfg.Driver
	text, base := req.SQL, 0
	if req.Mode == "selection" && req.SelEnd > req.SelStart {
		bs, be := db.UTF16ToByte(req.SQL, req.SelStart), db.UTF16ToByte(req.SQL, req.SelEnd)
		text, base = req.SQL[bs:be], bs
	}
	pieces := db.Split(text, drv)
	if req.Mode == "current" {
		i := db.StatementAt(pieces, db.UTF16ToByte(req.SQL, req.Cursor))
		if i < 0 {
			return nil, errors.New("ไม่มีคำสั่งให้รัน")
		}
		pieces = pieces[i : i+1]
	}
	if len(pieces) == 0 {
		return nil, errors.New("ไม่มีคำสั่งให้รัน")
	}
	if l.cfg.ReadOnly {
		for _, p := range pieces {
			if !db.IsReadOnly(p.SQL, drv) {
				return nil, fmt.Errorf("การเชื่อมต่อนี้ตั้งเป็นอ่านอย่างเดียว จึงไม่รัน: %s", short(p.SQL))
			}
		}
	}
	if !req.Confirmed {
		var reasons []string
		for _, p := range pieces {
			switch db.Danger(p.SQL, drv) {
			case "nowhere":
				reasons = append(reasons, "ไม่มี WHERE — จะกระทบทุกแถว: "+short(p.SQL))
			case "drop":
				reasons = append(reasons, "ลบหรือล้างข้อมูลถาวร: "+short(p.SQL))
			case "ddl", "write":
				if l.cfg.Env == "prod" {
					reasons = append(reasons, "แก้ไขฐานข้อมูล Production: "+short(p.SQL))
				}
			}
		}
		if len(reasons) > 0 {
			return &RunResult{NeedConfirm: true, Reasons: reasons}, nil
		}
	}
	limit := req.Limit
	if limit <= 0 {
		limit = db.DefaultLimit
	}
	stmts := make([]db.Stmt, len(pieces))
	out := &RunResult{Results: make([]RunStmt, 0, len(pieces)), DB: req.DB, Stateful: l.ex.Stateful()}
	limited := make([]bool, len(pieces))
	hasUse := false
	for i, p := range pieces {
		s, ok := db.AppendLimit(p.SQL, drv, limit+1, 0)
		stmts[i], limited[i] = db.Stmt{SQL: s}, ok
		hasUse = hasUse || db.FirstKeyword(p.SQL, drv) == "USE"
	}
	session := req.Session
	if session == "" {
		session = "editor"
	}
	start := time.Now()
	res, err := l.ex.Exec(context.Background(), req.DB, stmts, db.ExecOptions{Limit: limit, StopOnError: true, Session: session})
	if err != nil {
		return nil, err
	}
	out.Ms = float64(time.Since(start).Microseconds()) / 1000
	var hist []store.HistoryItem
	for i, r := range res {
		p := pieces[i]
		r.SQL = p.SQL
		rs := RunStmt{StmtResult: r, Start: db.ByteToUTF16(req.SQL, base+p.Start), End: db.ByteToUTF16(req.SQL, base+p.End), Limited: limited[i] && r.HasRows, Original: p.SQL, Limit: limit}
		if rs.Rows == nil && rs.HasRows {
			rs.Rows = [][]any{}
		}
		sets := rs.Sets
		rs.Sets = nil
		out.Results = append(out.Results, rs)
		// More result sets of the same batch (SQL Server) show as more results.
		for _, x := range sets {
			if x.Rows == nil {
				x.Rows = [][]any{}
			}
			out.Results = append(out.Results, RunStmt{StmtResult: x, Start: rs.Start, End: rs.End, Original: p.SQL, Limit: limit})
		}
		hist = append(hist, store.HistoryItem{Time: time.Now(), Conn: req.Conn, DB: req.DB, SQL: p.SQL, Ms: r.Ms, Error: r.Error, Rows: len(r.Rows)})
		if db.Danger(p.SQL, drv) == "ddl" || db.Danger(p.SQL, drv) == "drop" {
			l.forget(req.DB)
		}
	}
	if l.keepHistory() {
		a.store.AddHistory(hist...)
	}
	if hasUse && (drv == db.MySQL || drv == db.MSSQL) && l.ex.Stateful() {
		q := "SELECT DATABASE()"
		if drv == db.MSSQL {
			q = "SELECT DB_NAME()"
		}
		if r, err := l.ex.Exec(context.Background(), "", []db.Stmt{{SQL: q}}, db.ExecOptions{Session: session}); err == nil && len(r) > 0 && len(r[0].Rows) > 0 {
			out.DB = db.Str(r[0].Rows[0][0])
		}
	}
	return out, nil
}

type PageReq struct {
	Conn    string `json:"conn"`
	DB      string `json:"db"`
	Session string `json:"session"`
	SQL     string `json:"sql"`
	Limit   int    `json:"limit"`
	Offset  int    `json:"offset"`
}

// RunPage re-runs one SELECT for the next page of its result.
func (a *App) RunPage(req PageReq) (*db.StmtResult, error) {
	l, err := a.open(req.Conn)
	if err != nil {
		return nil, err
	}
	s, ok := db.AppendLimit(req.SQL, l.cfg.Driver, req.Limit+1, req.Offset)
	if !ok {
		return nil, errors.New("คำสั่งนี้โหลดเพิ่มทีละหน้าไม่ได้")
	}
	session := req.Session
	if session == "" {
		session = "editor"
	}
	res, err := l.ex.Exec(context.Background(), req.DB, []db.Stmt{{SQL: s}}, db.ExecOptions{Limit: req.Limit, Session: session})
	if err != nil {
		return nil, err
	}
	if res[0].Error != "" {
		return nil, errors.New(res[0].Error)
	}
	return &res[0], nil
}

func (a *App) Cancel(conn, session string) {
	a.mu.Lock()
	l := a.conns[conn]
	a.mu.Unlock()
	if l != nil {
		l.ex.Cancel(session)
	}
}

func (a *App) CloseSession(conn, session string) {
	a.mu.Lock()
	l := a.conns[conn]
	a.mu.Unlock()
	if l != nil {
		l.ex.CloseSession(session)
	}
}

// ---- table data ----

type BrowseReq struct {
	Conn    string     `json:"conn"`
	DB      string     `json:"db"`
	Schema  string     `json:"schema"`
	Table   string     `json:"table"`
	Where   string     `json:"where"`
	Order   []db.Order `json:"order"`
	Limit   int        `json:"limit"`
	Offset  int        `json:"offset"`
	Refresh bool       `json:"refresh"`
}

type BrowseResult struct {
	Columns  []db.Column   `json:"columns"`
	Rows     [][]any       `json:"rows"`
	More     bool          `json:"more"`
	Ident    db.RowIdent   `json:"ident"`
	Table    *db.TableInfo `json:"table"`
	SQL      string        `json:"sql"`
	Ms       float64       `json:"ms"`
	Editable bool          `json:"editable"`
	Reason   string        `json:"reason,omitempty"`
}

func (a *App) Browse(req BrowseReq) (*BrowseResult, error) {
	l, err := a.open(req.Conn)
	if err != nil {
		return nil, err
	}
	t, err := a.tableInfo(l, req.DB, req.Schema, req.Table, req.Refresh)
	if err != nil {
		return nil, err
	}
	if req.Limit <= 0 {
		req.Limit = 500
	}
	id := l.d.Identity(t)
	order := req.Order
	if len(order) == 0 && len(t.PK) > 0 {
		for _, c := range t.PK {
			order = append(order, db.Order{Col: c})
		}
	}
	q := l.d.SelectPage(req.DB, t, id, req.Where, order, req.Limit+1, req.Offset)
	ctx, cancel := bg()
	defer cancel()
	res, err := l.ex.Exec(ctx, req.DB, []db.Stmt{{SQL: q}}, db.ExecOptions{Limit: req.Limit})
	if err != nil {
		return nil, err
	}
	r := res[0]
	if r.Error != "" {
		return nil, errors.New(r.Error)
	}
	out := &BrowseResult{Columns: r.Columns, Rows: r.Rows, More: r.More, Ident: id, Table: t, SQL: q, Ms: r.Ms}
	if out.Rows == nil {
		out.Rows = [][]any{}
	}
	switch {
	case l.cfg.ReadOnly:
		out.Reason = "การเชื่อมต่อนี้ตั้งเป็นอ่านอย่างเดียว"
	case id.Kind == "none":
		out.Reason = id.Reason
	default:
		out.Editable = true
		out.Reason = id.Reason // e.g. rows located by ctid or by all their values
	}
	return out, nil
}

func (a *App) CountRows(conn, database, schema, table, where string) (int64, error) {
	l, err := a.open(conn)
	if err != nil {
		return 0, err
	}
	ctx, cancel := bg()
	defer cancel()
	r, err := db.Query(ctx, l.ex, database, l.d.Count(database, schema, table, where))
	if err != nil {
		return 0, err
	}
	var n int64
	fmt.Sscan(db.Str(r.Rows[0][0]), &n)
	return n, nil
}

type ChangesReq struct {
	Conn    string      `json:"conn"`
	DB      string      `json:"db"`
	Schema  string      `json:"schema"`
	Table   string      `json:"table"`
	Changes []db.Change `json:"changes"`
	Preview bool        `json:"preview"`
}

type ChangesResult struct {
	SQL      []string `json:"sql"`
	Applied  int      `json:"applied"`
	Error    string   `json:"error,omitempty"`
	ErrorAt  int      `json:"errorAt"`
	InsertID []int64  `json:"insertIds"`
}

// SaveChanges applies grid edits in one transaction; nothing is written if
// any row fails or was changed by someone else meanwhile.
func (a *App) SaveChanges(req ChangesReq) (*ChangesResult, error) {
	l, err := a.open(req.Conn)
	if err != nil {
		return nil, err
	}
	if l.cfg.ReadOnly {
		return nil, errors.New("การเชื่อมต่อนี้ตั้งเป็นอ่านอย่างเดียว")
	}
	t, err := a.tableInfo(l, req.DB, req.Schema, req.Table, false)
	if err != nil {
		return nil, err
	}
	id := l.d.Identity(t)
	out := &ChangesResult{ErrorAt: -1}
	var stmts []db.Stmt
	for _, c := range req.Changes {
		st, err := db.BuildChange(l.d, req.DB, t, id, c)
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, st)
		out.SQL = append(out.SQL, db.InlineParams(l.d, st))
	}
	if req.Preview || len(stmts) == 0 {
		return out, nil
	}
	ctx, cancel := bg()
	defer cancel()
	res, err := l.ex.Exec(ctx, req.DB, stmts, db.ExecOptions{Tx: true, StopOnError: true, RequireRow: true})
	if err != nil {
		return nil, err
	}
	for i, r := range res {
		if r.Error != "" {
			out.Error, out.ErrorAt = r.Error, i
			return out, nil
		}
		out.InsertID = append(out.InsertID, r.InsertID)
	}
	out.Applied = len(res)
	hist := make([]store.HistoryItem, 0, len(out.SQL))
	for _, s := range out.SQL {
		hist = append(hist, store.HistoryItem{Time: time.Now(), Conn: req.Conn, DB: req.DB, SQL: s})
	}
	if l.keepHistory() {
		a.store.AddHistory(hist...)
	}
	return out, nil
}
