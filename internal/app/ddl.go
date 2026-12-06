package app

import (
	"context"
	"errors"
	"strings"
	"time"

	"dbx/internal/db"
	"dbx/internal/store"
)

func (a *App) DesignMeta(id string) (*db.DesignMeta, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := bg()
	defer cancel()
	return l.d.Meta(ctx, l.ex)
}

// PlanAlter compares a design with the table as it is on the server now.
func (a *App) PlanAlter(id, database, schema, table string, d db.TableDesign) (db.Plan, error) {
	l, err := a.open(id)
	if err != nil {
		return db.Plan{}, err
	}
	t, err := a.tableInfo(l, database, schema, table, true)
	if err != nil {
		return db.Plan{}, err
	}
	return l.d.AlterTable(database, t, d)
}

func (a *App) PlanCreate(id, database string, d db.TableDesign) (db.Plan, error) {
	l, err := a.open(id)
	if err != nil {
		return db.Plan{}, err
	}
	return l.d.CreateTable(database, d)
}

type ActionReq struct {
	Conn      string    `json:"conn"`
	DB        string    `json:"db"`
	Action    string    `json:"action"` // createDatabase dropDatabase createSchema drop truncate rename copy
	Object    db.Object `json:"object"`
	Name      string    `json:"name"`
	Charset   string    `json:"charset"`
	Collation string    `json:"collation"`
	WithData  bool      `json:"withData"`
}

func (a *App) PlanAction(req ActionReq) (db.Plan, error) {
	l, err := a.open(req.Conn)
	if err != nil {
		return db.Plan{}, err
	}
	name := strings.TrimSpace(req.Name)
	needName := func() error {
		if name == "" {
			return errors.New("กรุณาใส่ชื่อ")
		}
		return nil
	}
	var p db.Plan
	switch req.Action {
	case "createDatabase":
		if err := needName(); err != nil {
			return p, err
		}
		p = l.d.CreateDatabase(name, req.Charset, req.Collation)
	case "dropDatabase":
		p = l.d.DropDatabase(req.DB)
	case "createSchema":
		if err := needName(); err != nil {
			return p, err
		}
		p = db.Plan{Body: []string{"CREATE SCHEMA " + l.d.Quote(name)}}
	case "drop":
		p = l.d.DropObject(req.DB, req.Object)
	case "truncate":
		p = l.d.Truncate(req.DB, req.Object.Schema, req.Object.Name)
	case "rename":
		if err := needName(); err != nil {
			return p, err
		}
		if db.NeedsRecreate(l.cfg.Driver, req.Object.Kind) {
			ctx, cancel := bg()
			defer cancel()
			return db.RecreateRenamed(ctx, l.ex, l.d, req.DB, req.Object, name)
		}
		p = l.d.Rename(req.DB, req.Object, name)
	case "renameDatabase":
		if err := needName(); err != nil {
			return p, err
		}
		ctx, cancel := bg()
		defer cancel()
		return db.RenameDatabasePlan(ctx, l.ex, l.d, req.DB, name)
	case "copy":
		if err := needName(); err != nil {
			return p, err
		}
		t, err := a.tableInfo(l, req.DB, req.Object.Schema, req.Object.Name, true)
		if err != nil {
			return p, err
		}
		p = l.d.CopyTable(req.DB, t, name, req.WithData)
	default:
		return p, errors.New("ไม่รู้จักคำสั่ง " + req.Action)
	}
	if len(p.Body) == 0 && p.Note != "" {
		return p, errors.New(p.Note)
	}
	return p, nil
}

type PlanResult struct {
	Results []db.StmtResult `json:"results"`
	Error   string          `json:"error,omitempty"`
	Ms      float64         `json:"ms"`
}

// ExecPlan runs statements the user has reviewed.
func (a *App) ExecPlan(id, database string, p db.Plan) (*PlanResult, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	if l.cfg.ReadOnly {
		return nil, errors.New("การเชื่อมต่อนี้ตั้งเป็นอ่านอย่างเดียว")
	}
	toStmts := func(list []string) []db.Stmt {
		out := make([]db.Stmt, 0, len(list))
		for _, s := range list {
			if strings.TrimSpace(s) != "" {
				out = append(out, db.Stmt{SQL: s})
			}
		}
		return out
	}
	// DROP DATABASE must not run while our own pools hold it open.
	if p.Release != "" {
		if r, ok := l.ex.(interface{ Release(string) }); ok {
			r.Release(p.Release)
		}
		if database == p.Release {
			database = ""
		}
	}
	for _, s := range p.Body {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(s)), "DROP DATABASE") {
			if r, ok := l.ex.(interface{ Release(string) }); ok {
				r.Release(database)
			}
			database = ""
		}
	}
	ctx := context.Background()
	start := time.Now()
	out := &PlanResult{}
	run := func(list []db.Stmt, opt db.ExecOptions) bool {
		if len(list) == 0 {
			return true
		}
		res, err := l.ex.Exec(ctx, database, list, opt)
		if err != nil {
			out.Error = err.Error()
			return false
		}
		out.Results = append(out.Results, res...)
		for _, r := range res {
			if r.Error != "" {
				out.Error = r.Error
				return false
			}
		}
		return true
	}
	switch {
	case (len(p.Pre) > 0 || len(p.Post) > 0) && l.ex.Stateful():
		sess := "plan-" + a.store.NewID()
		opt := db.ExecOptions{StopOnError: true, Session: sess, Limit: -1}
		if run(toStmts(p.Pre), opt) {
			bodyOpt := opt
			bodyOpt.Tx = p.Tx
			run(toStmts(p.Body), bodyOpt)
		}
		l.ex.Exec(ctx, database, toStmts(p.Post), db.ExecOptions{Session: sess})
		l.ex.CloseSession(sess)
	case len(p.Pre) > 0 || len(p.Post) > 0:
		// Stateless tunnel: send everything in one request; the host's
		// connection ends with the request, which undoes an unfinished BEGIN.
		run(toStmts(p.All()), db.ExecOptions{StopOnError: true, Limit: -1})
	default:
		run(toStmts(p.Body), db.ExecOptions{Tx: p.Tx, StopOnError: true, Limit: -1})
	}
	out.Ms = float64(time.Since(start).Microseconds()) / 1000
	l.forget(database)
	if l.keepHistory() && !p.Secret {
		var hist []store.HistoryItem
		for _, r := range out.Results {
			hist = append(hist, store.HistoryItem{Time: time.Now(), Conn: id, DB: database, SQL: r.SQL, Ms: r.Ms, Error: r.Error})
		}
		a.store.AddHistory(hist...)
	}
	return out, nil
}
