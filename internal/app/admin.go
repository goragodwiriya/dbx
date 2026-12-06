package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"dbx/internal/db"
)

// Users, server administration and ER diagrams. Changes come back as
// plans the window shows before they run (ExecPlan).

var errReadOnly = errors.New("การเชื่อมต่อนี้ตั้งเป็นอ่านอย่างเดียว")

func (l *live) userAdmin() (db.UserAdmin, error) {
	u, ok := l.d.(db.UserAdmin)
	if !ok {
		return nil, errors.New("SQLite ไม่มีระบบผู้ใช้ — สิทธิ์ขึ้นกับสิทธิ์ของไฟล์บนเครื่อง")
	}
	return u, nil
}

func (l *live) serverAdmin() (db.ServerAdmin, error) {
	s, ok := l.d.(db.ServerAdmin)
	if !ok {
		return nil, errors.New("SQLite เป็นไฟล์ ไม่มีเซิร์ฟเวอร์ให้จัดการ — ใช้ “เครื่องมือ” ของฐานข้อมูลแทน")
	}
	return s, nil
}

func (a *App) Users(id, database string) ([]db.DBUser, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	u, err := l.userAdmin()
	if err != nil {
		return nil, err
	}
	ctx, cancel := bg()
	defer cancel()
	list, err := u.Users(ctx, l.ex, database)
	if list == nil {
		list = []db.DBUser{}
	}
	return list, err
}

func (a *App) UserDetail(id, database, key string) (*db.UserDetail, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	u, err := l.userAdmin()
	if err != nil {
		return nil, err
	}
	ctx, cancel := bg()
	defer cancel()
	return u.UserDetail(ctx, l.ex, database, key)
}

func (a *App) PlanUser(id, database string, c db.UserChange) (db.Plan, error) {
	l, err := a.open(id)
	if err != nil {
		return db.Plan{}, err
	}
	if l.cfg.ReadOnly {
		return db.Plan{}, errReadOnly
	}
	u, err := l.userAdmin()
	if err != nil {
		return db.Plan{}, err
	}
	ctx, cancel := bg()
	defer cancel()
	return u.UserPlan(ctx, l.ex, database, c)
}

func (a *App) PlanDropUser(id, database, key string) (db.Plan, error) {
	l, err := a.open(id)
	if err != nil {
		return db.Plan{}, err
	}
	if l.cfg.ReadOnly {
		return db.Plan{}, errReadOnly
	}
	u, err := l.userAdmin()
	if err != nil {
		return db.Plan{}, err
	}
	ctx, cancel := bg()
	defer cancel()
	return u.DropUserPlan(ctx, l.ex, database, key)
}

func (a *App) ServerOverview(id string) ([]db.ServerItem, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	s, err := l.serverAdmin()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return s.ServerOverview(ctx, l.ex)
}

func (a *App) ServerProcesses(id string) (*db.Processes, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	s, err := l.serverAdmin()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	p, err := s.Processes(ctx, l.ex)
	if p != nil && p.Rows == nil {
		p.Rows = [][]any{}
	}
	return p, err
}

// KillProcess stops one statement (session false) or ends a whole session.
func (a *App) KillProcess(id, pid string, session bool) error {
	l, err := a.open(id)
	if err != nil {
		return err
	}
	if l.cfg.ReadOnly {
		return errReadOnly
	}
	s, err := l.serverAdmin()
	if err != nil {
		return err
	}
	q, err := s.KillSQL(pid, session)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = db.Query(ctx, l.ex, "", q)
	return err
}

func (a *App) ServerSettings(id string) ([]db.ServerSetting, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	s, err := l.serverAdmin()
	if err != nil {
		return nil, err
	}
	ctx, cancel := bg()
	defer cancel()
	list, err := s.ServerSettings(ctx, l.ex)
	if list == nil {
		list = []db.ServerSetting{}
	}
	return list, err
}

// PlanSetting writes the statements that change one server setting.
func (a *App) PlanSetting(id, name, value string) (db.Plan, error) {
	l, err := a.open(id)
	if err != nil {
		return db.Plan{}, err
	}
	if l.cfg.ReadOnly {
		return db.Plan{}, errReadOnly
	}
	s, err := l.serverAdmin()
	if err != nil {
		return db.Plan{}, err
	}
	ctx, cancel := bg()
	defer cancel()
	list, err := s.ServerSettings(ctx, l.ex)
	if err != nil {
		return db.Plan{}, err
	}
	for _, st := range list {
		if st.Name == name {
			if !st.Editable {
				return db.Plan{}, fmt.Errorf("%s เปลี่ยนไม่ได้", name)
			}
			sqls, err := s.SettingSQL(st, value)
			if err != nil {
				return db.Plan{}, err
			}
			p := db.Plan{Body: sqls}
			if st.Restart {
				p.Note = "ค่านี้มีผลหลังรีสตาร์ตเซิร์ฟเวอร์"
			}
			return p, nil
		}
	}
	return db.Plan{}, fmt.Errorf("ไม่พบค่าตั้ง %s", name)
}

func (a *App) ServerActions(id string) ([]db.Tool, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	s, err := l.serverAdmin()
	if err != nil {
		return nil, err
	}
	return s.ServerActions(), nil
}

// PlanServerAction shows the statements of a server command.
func (a *App) PlanServerAction(id, action string) (db.Plan, error) {
	l, err := a.open(id)
	if err != nil {
		return db.Plan{}, err
	}
	if l.cfg.ReadOnly {
		return db.Plan{}, errReadOnly
	}
	s, err := l.serverAdmin()
	if err != nil {
		return db.Plan{}, err
	}
	sqls, err := s.ServerActionSQL(action)
	if err != nil {
		return db.Plan{}, err
	}
	return db.Plan{Body: sqls}, nil
}

// Diagram reads every table of a database for the ER diagram.
func (a *App) Diagram(id, database string) ([]db.ERTable, error) {
	l, err := a.open(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := bg()
	defer cancel()
	if e, ok := l.d.(db.ERDer); ok {
		list, err := e.ERD(ctx, l.ex, database)
		if list == nil {
			list = []db.ERTable{}
		}
		return list, err
	}
	objs, err := l.d.Objects(ctx, l.ex, database)
	if err != nil {
		return nil, err
	}
	var tables []db.Object
	for _, o := range objs {
		if o.Kind == "table" || o.Kind == "view" {
			tables = append(tables, o)
		}
	}
	out := make([]db.ERTable, len(tables))
	errs := make([]error, len(tables))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, o := range tables {
		wg.Add(1)
		go func(i int, o db.Object) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			t, err := a.tableInfo(l, database, o.Schema, o.Name, false)
			if err != nil {
				errs[i] = fmt.Errorf("%s: %w", o.Name, err)
				return
			}
			out[i] = db.ERFromInfo(t)
		}(i, o)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
