package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"dbx/internal/db"
	"dbx/internal/store"
)

// MaintInfo is what the tools dialog needs to start: the engine's tools and
// the state of each table.
type MaintInfo struct {
	Tools      []db.Tool      `json:"tools"`
	Tables     []db.TableStat `json:"tables"`
	DB         *db.DBStat     `json:"db"`
	ReadOnly   bool           `json:"readOnly"`
	StatsError string         `json:"statsError,omitempty"`
}

type MaintReq struct {
	Conn    string      `json:"conn"`
	DB      string      `json:"db"`
	Tool    string      `json:"tool"`
	Arg     string      `json:"arg"`
	Objects []db.Object `json:"objects"` // tables; ignored by database-wide tools
}

// MaintStep is what runs for one table (or once for the database).
type MaintStep struct {
	Object db.Object `json:"object"`
	SQL    []string  `json:"sql"`
	Skip   string    `json:"skip,omitempty"` // why nothing runs here
}

type MaintPlan struct {
	Tool  db.Tool     `json:"tool"`
	Steps []MaintStep `json:"steps"`
}

func (l *live) maintainer() (db.Maintainer, error) {
	m, ok := l.d.(db.Maintainer)
	if !ok {
		return nil, errors.New("ฐานข้อมูลชนิดนี้ยังไม่มีเครื่องมือบำรุงรักษา")
	}
	return m, nil
}

func (a *App) maintTools(ctx context.Context, l *live, database string) ([]db.Tool, error) {
	l.mu.Lock()
	tools := l.tools[database]
	l.mu.Unlock()
	if tools != nil {
		return tools, nil
	}
	m, err := l.maintainer()
	if err != nil {
		return nil, err
	}
	tools, err = m.Tools(ctx, l.ex, database)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	if l.tools == nil {
		l.tools = map[string][]db.Tool{}
	}
	l.tools[database] = tools
	l.mu.Unlock()
	return tools, nil
}

// Maintenance lists the tools for a database and the state of its tables.
func (a *App) Maintenance(id, database string) (*MaintInfo, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	m, err := l.maintainer()
	if err != nil {
		return nil, err
	}
	ctx, cancel := bg()
	defer cancel()
	l.mu.Lock()
	delete(l.tools, database) // options (roles, collations …) may have changed
	l.mu.Unlock()
	tools, err := a.maintTools(ctx, l, database)
	if err != nil {
		return nil, err
	}
	out := &MaintInfo{Tools: tools, ReadOnly: l.cfg.ReadOnly}
	tables, dbs, err := m.TableStats(ctx, l.ex, database)
	if err != nil {
		out.StatsError = err.Error()
	}
	out.Tables, out.DB = tables, dbs
	if out.Tables == nil {
		out.Tables = []db.TableStat{}
	}
	return out, nil
}

func (a *App) maintSteps(ctx context.Context, l *live, req MaintReq, only int) (db.Tool, []MaintStep, error) {
	tools, err := a.maintTools(ctx, l, req.DB)
	if err != nil {
		return db.Tool{}, nil, err
	}
	tool, ok := db.FindTool(tools, req.Tool)
	if !ok {
		return tool, nil, fmt.Errorf("ไม่รู้จักเครื่องมือ %s", req.Tool)
	}
	if tool.Writes && l.cfg.ReadOnly {
		return tool, nil, errors.New("การเชื่อมต่อนี้ตั้งเป็นอ่านอย่างเดียว เครื่องมือนี้เปลี่ยนแปลงข้อมูลหรือโครงสร้าง")
	}
	m, _ := l.maintainer()
	objs := req.Objects
	if tool.Scope == "database" {
		objs = []db.Object{{}}
	} else if len(objs) == 0 {
		return tool, nil, errors.New("ยังไม่ได้เลือกตาราง")
	}
	var steps []MaintStep
	for i, o := range objs {
		if only >= 0 && i != only {
			continue
		}
		if tool.Scope == "table" && o.Kind != "" && o.Kind != "table" {
			return tool, nil, fmt.Errorf("%s ไม่ใช่ตาราง", o.Name)
		}
		var info *db.TableInfo
		if tool.Info {
			if info, err = a.tableInfo(l, req.DB, o.Schema, o.Name, false); err != nil {
				return tool, nil, fmt.Errorf("%s: %w", o.Name, err)
			}
		}
		sqls, err := m.ToolSQL(ctx, l.ex, tool, req.DB, o, info, req.Arg)
		if err != nil {
			return tool, nil, err
		}
		st := MaintStep{Object: o, SQL: sqls}
		if len(sqls) == 0 {
			st.Skip = "ไม่มีอะไรต้องทำกับตารางนี้"
		}
		steps = append(steps, st)
	}
	return tool, steps, nil
}

// PlanMaint shows every statement a tool will run, before anything runs.
func (a *App) PlanMaint(req MaintReq) (*MaintPlan, error) {
	l, err := a.open(req.Conn)
	if err != nil {
		return nil, err
	}
	ctx, cancel := bg()
	defer cancel()
	tool, steps, err := a.maintSteps(ctx, l, req, -1)
	if err != nil {
		return nil, err
	}
	return &MaintPlan{Tool: tool, Steps: steps}, nil
}

// RunMaint runs one step of a plan. The window runs the steps one by one,
// so it can show progress and stop between tables; session lets it cancel
// the statement that is running.
func (a *App) RunMaint(req MaintReq, step int, session string) (*PlanResult, error) {
	l, err := a.open(req.Conn)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
	defer cancel()
	tool, steps, err := a.maintSteps(ctx, l, req, step)
	if err != nil {
		return nil, err
	}
	if len(steps) != 1 {
		return nil, errors.New("ไม่มีขั้นตอนนี้")
	}
	st := steps[0]
	out := &PlanResult{}
	if len(st.SQL) == 0 {
		return out, nil
	}
	stmts := make([]db.Stmt, len(st.SQL))
	for i, s := range st.SQL {
		stmts[i] = db.Stmt{SQL: s}
	}
	opt := db.ExecOptions{StopOnError: true, Limit: 1000}
	if l.ex.Stateful() && session != "" {
		// Settings such as FOREIGN_KEY_CHECKS stay on this connection only;
		// closing the session throws the connection away afterwards.
		opt.Session = session
		defer l.ex.CloseSession(session)
	}
	start := time.Now()
	res, err := l.ex.Exec(ctx, req.DB, stmts, opt)
	out.Ms = float64(time.Since(start).Microseconds()) / 1000
	if err != nil {
		out.Error = err.Error()
	}
	out.Results = res
	for _, r := range res {
		if r.Error != "" {
			out.Error = r.Error
			break
		}
	}
	if tool.Writes {
		l.forget(req.DB)
	}
	if l.keepHistory() {
		var hist []store.HistoryItem
		for _, r := range res {
			hist = append(hist, store.HistoryItem{Time: time.Now(), Conn: req.Conn, DB: req.DB, SQL: r.SQL, Ms: r.Ms, Error: r.Error})
		}
		a.store.AddHistory(hist...)
	}
	return out, nil
}

// keepHistory follows the connection's SQL history setting: on, off, or
// (empty) on everywhere except production.
func (l *live) keepHistory() bool {
	return l.cfg.HistoryMode == "on" || (l.cfg.HistoryMode == "" && l.cfg.Env != "prod")
}
