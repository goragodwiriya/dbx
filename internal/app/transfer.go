package app

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"dbx/internal/db"
)

// ---- transfer: copy tables (and, between the same engines, views and
// routines) from one connection/database to another ----

type TransferReq struct {
	SrcConn     string      `json:"srcConn"`
	SrcDB       string      `json:"srcDb"`
	Objects     []db.Object `json:"objects"` // empty = everything
	DstConn     string      `json:"dstConn"`
	DstDB       string      `json:"dstDb"`
	DstSchema   string      `json:"dstSchema"` // PostgreSQL destination of another engine's tables; "" = public
	CreateDB    bool        `json:"createDb"`  // create DstDB first
	Structure   bool        `json:"structure"`
	Data        bool        `json:"data"`
	Existing    string      `json:"existing"` // what to do with a table that exists: drop | empty | append | skip
	StopOnError bool        `json:"stopOnError"`
}

type TransferItem struct {
	Object db.Object `json:"object"`
	Exists bool      `json:"exists"`
	Action string    `json:"action"` // create | recreate | empty | append | skip
	Rows   int64     `json:"rows"`   // approximate, -1 = unknown
}

type TransferPlan struct {
	SameDriver  bool           `json:"sameDriver"`
	Items       []TransferItem `json:"items"`
	Skipped     []string       `json:"skipped"` // objects that cannot move between engines
	Notes       []string       `json:"notes"`
	SQL         []string       `json:"sql"`         // structure statements, for review
	Destructive int            `json:"destructive"` // existing tables that will be dropped or emptied
}

var errTruncated = errors.New("มีค่าไบนารีใหญ่เกิน 1 MB ที่อ่านมาไม่ครบ — ไฟล์ tunnel.php บนเซิร์ฟเวอร์เป็นรุ่นเก่า ให้สร้างไฟล์ใหม่แล้วอัปโหลดแทน")

type xferTable struct {
	t      *db.TableInfo
	schema string // destination schema (PostgreSQL)
	exists bool
	action string
	create []string
	conv   map[string]func(any) any
}

type xferLater struct {
	o      db.Object
	exists bool
}

type xfer struct {
	req      TransferReq
	src, dst *live
	same     bool
	tables   []*xferTable // parents before the tables that reference them
	later    []xferLater  // views, routines, triggers, events (same engine only)
	skipped  []string
	notes    []string
	after    []string // foreign keys, sequence resets, SQLite triggers
	schemas  []string // PostgreSQL schemas to create
}

func (x *xfer) ref(t *xferTable) string { return x.dst.d.Ref(x.req.DstDB, t.schema, t.t.Name) }

func objKey(d db.Driver, schema, name string) string {
	switch d {
	case db.Postgres:
		if schema == "" {
			schema = "public"
		}
		return schema + "." + name
	case db.SQLite:
		return strings.ToLower(name) // SQLite names ignore case
	case db.MSSQL:
		if schema == "" {
			schema = "dbo"
		}
		return strings.ToLower(schema + "." + name) // default collations ignore case
	}
	return name
}

// createSchemaSQL makes a schema unless it exists.
func createSchemaSQL(d db.Dialect, s string) string {
	if d.Driver() == db.MSSQL {
		return "IF SCHEMA_ID(N'" + strings.ReplaceAll(s, "'", "''") + "') IS NULL EXEC (N'CREATE SCHEMA " + strings.ReplaceAll(d.Quote(s), "'", "''") + "')"
	}
	return "CREATE SCHEMA IF NOT EXISTS " + d.Quote(s)
}

var kindLabel = map[string]string{"view": "วิว", "matview": "materialized view", "function": "ฟังก์ชัน", "procedure": "โพรซีเยอร์", "trigger": "ทริกเกอร์", "event": "อีเวนต์"}

func (a *App) transferEnds(req TransferReq) (*live, *live, error) {
	if req.SrcConn == req.DstConn && req.SrcDB == req.DstDB {
		return nil, nil, errors.New("ต้นทางและปลายทางเป็นฐานข้อมูลเดียวกัน")
	}
	if !req.Structure && !req.Data {
		return nil, nil, errors.New("เลือกอย่างน้อยหนึ่งอย่าง: โครงสร้าง หรือ ข้อมูล")
	}
	if strings.TrimSpace(req.DstDB) == "" {
		return nil, nil, errors.New("ยังไม่ได้เลือกฐานข้อมูลปลายทาง")
	}
	src, err := a.open(req.SrcConn)
	if err != nil {
		return nil, nil, fmt.Errorf("ต้นทาง: %w", err)
	}
	dst, err := a.open(req.DstConn)
	if err != nil {
		return nil, nil, fmt.Errorf("ปลายทาง: %w", err)
	}
	if dst.cfg.ReadOnly {
		return nil, nil, errors.New("การเชื่อมต่อปลายทางตั้งเป็นอ่านอย่างเดียว")
	}
	if req.CreateDB && dst.cfg.Driver == db.SQLite {
		return nil, nil, errors.New("SQLite สร้างฐานข้อมูลใหม่ไม่ได้ ให้สร้างการเชื่อมต่อไปยังไฟล์ใหม่แทน")
	}
	// A tunnel pinned to one database refuses every other one (code TARGET).
	if src.lockedDB != "" && req.SrcDB != src.lockedDB {
		return nil, nil, fmt.Errorf("ต้นทาง: tunnel นี้ใช้ได้เฉพาะฐานข้อมูล %s", src.lockedDB)
	}
	if dst.lockedDB != "" && (req.CreateDB || req.DstDB != dst.lockedDB) {
		return nil, nil, fmt.Errorf("ปลายทาง: tunnel นี้ใช้ได้เฉพาะฐานข้อมูล %s สร้างหรือเลือกฐานข้อมูลอื่นไม่ได้", dst.lockedDB)
	}
	return src, dst, nil
}

// prepareTransfer reads both sides and decides what happens to each object.
func (a *App) prepareTransfer(ctx context.Context, req TransferReq, src, dst *live, progress func(string)) (*xfer, error) {
	switch req.Existing {
	case "drop", "empty", "append", "skip":
	default:
		req.Existing = "drop"
	}
	if !req.Structure && req.Existing == "drop" {
		req.Existing = "empty"
	}
	x := &xfer{req: req, src: src, dst: dst, same: src.cfg.Driver == dst.cfg.Driver}
	sd, dd := src.cfg.Driver, dst.cfg.Driver

	objs := req.Objects
	if len(objs) == 0 {
		var err error
		if objs, err = src.d.Objects(ctx, src.ex, req.SrcDB); err != nil {
			return nil, fmt.Errorf("ต้นทาง: %w", err)
		}
	}
	var tables []db.Object
	for _, o := range objs {
		switch {
		case o.Kind == "table":
			tables = append(tables, o)
		case o.Kind == "schema" || o.Kind == "sequence":
		case !x.same:
			x.skipped = append(x.skipped, kindLabel[o.Kind]+" "+o.Name)
		case !req.Structure || (sd == db.SQLite && o.Kind == "trigger"):
			// SQLite triggers travel with their table
		default:
			x.later = append(x.later, xferLater{o: o})
		}
	}
	if len(tables) == 0 && len(x.later) == 0 {
		return nil, errors.New("ไม่มีตารางให้โอน")
	}

	existing := map[string]bool{}
	if !req.CreateDB {
		list, err := dst.d.Objects(ctx, dst.ex, req.DstDB)
		if err != nil {
			return nil, fmt.Errorf("ปลายทาง: %w", err)
		}
		for _, o := range list {
			existing[o.Kind+"\x00"+objKey(dd, o.Schema, o.Name)] = true
		}
	}

	// Read every source table, four at a time.
	infos := make([]*db.TableInfo, len(tables))
	errs := make([]error, len(tables))
	var wg sync.WaitGroup
	var mu sync.Mutex
	next, done := 0, 0
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				i := next
				next++
				mu.Unlock()
				if i >= len(tables) || ctx.Err() != nil {
					return
				}
				infos[i], errs[i] = a.tableInfo(src, req.SrcDB, tables[i].Schema, tables[i].Name, true)
				mu.Lock()
				done++
				n := done
				mu.Unlock()
				if progress != nil {
					progress(fmt.Sprintf("อ่านโครงสร้าง %d/%d ตาราง", n, len(tables)))
				}
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	for i, err := range errs {
		if err != nil {
			return nil, fmt.Errorf("%s: %w", tables[i].Name, err)
		}
	}
	infos = parentsFirst(infos)

	defSchema := map[db.Driver]string{db.Postgres: "public", db.MSSQL: "dbo"}[dd]
	schemaOf := func(t *db.TableInfo) string {
		switch {
		case defSchema == "":
			return ""
		case x.same:
			return t.Schema
		case strings.TrimSpace(req.DstSchema) != "":
			return strings.TrimSpace(req.DstSchema)
		}
		return defSchema
	}
	// Names the destination will hold once the transfer is done, for foreign keys.
	willExist := map[string]bool{}
	for k := range existing {
		if strings.HasPrefix(k, "table\x00") {
			willExist[strings.TrimPrefix(k, "table\x00")] = true
		}
	}
	seen := map[string]bool{}
	schemas := map[string]bool{}
	used := map[string]bool{}
	for _, t := range infos {
		xt := &xferTable{t: t, schema: schemaOf(t)}
		key := objKey(dd, xt.schema, t.Name)
		if seen[key] {
			x.notes = append(x.notes, fmt.Sprintf("ข้าม %s.%s เพราะชื่อซ้ำกับตารางอื่นที่ปลายทาง", t.Schema, t.Name))
			continue
		}
		seen[key] = true
		xt.exists = existing["table\x00"+key]
		switch {
		case xt.exists && req.Existing == "drop":
			xt.action = "recreate"
		case xt.exists:
			xt.action = req.Existing
		case req.Structure:
			xt.action = "create"
		default:
			xt.action = "skip"
			x.notes = append(x.notes, "ไม่มีตาราง "+t.Name+" ที่ปลายทาง และไม่ได้เลือกให้สร้างโครงสร้าง จึงข้าม")
		}
		if xt.action != "skip" {
			willExist[key] = true
		}
		if defSchema != "" && xt.schema != defSchema && xt.action != "skip" {
			schemas[xt.schema] = true
		}
		x.tables = append(x.tables, xt)
	}
	for s := range schemas {
		x.schemas = append(x.schemas, s)
	}
	sort.Strings(x.schemas)

	for _, xt := range x.tables {
		t := xt.t
		if !x.same {
			c := db.ConvertTable(t, sd, dd, xt.schema, used)
			xt.conv = c.Conv
			if xt.action != "create" && xt.action != "recreate" {
				continue
			}
			x.notes = append(x.notes, c.Notes...)
			var fks []db.FKInfo
			var lost []string
			for _, f := range c.FKs {
				if willExist[objKey(dd, xt.schema, f.RefTable)] {
					fks = append(fks, f)
				} else {
					lost = append(lost, f.Name)
				}
			}
			if len(lost) > 0 {
				x.notes = append(x.notes, t.Name+": ไม่ได้สร้าง foreign key "+strings.Join(lost, ", ")+" เพราะตารางที่อ้างถึงไม่ได้ถูกโอนไปด้วย")
			}
			create, after, err := db.CreateConverted(dst.d, req.DstDB, c, fks)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", t.Name, err)
			}
			xt.create = create
			x.after = append(x.after, after...)
			continue
		}
		if xt.action != "create" && xt.action != "recreate" {
			continue
		}
		create, after, err := src.d.DumpTable(ctx, src.ex, req.SrcDB, t)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", t.Name, err)
		}
		for _, s := range create {
			xt.create = append(xt.create, strings.TrimRight(s, ";\n "))
		}
		for _, s := range after {
			x.after = append(x.after, strings.TrimRight(s, ";\n "))
		}
	}
	for i := range x.later {
		o := x.later[i].o
		x.later[i].exists = existing[o.Kind+"\x00"+objKey(dd, o.Schema, o.Name)]
	}
	if !x.same && len(x.skipped) > 0 {
		x.notes = append(x.notes, fmt.Sprintf("ต่างชนิดฐานข้อมูล โอนได้เฉพาะตาราง — ข้าม %d รายการ: %s", len(x.skipped), strings.Join(x.skipped, ", ")))
	}
	return x, nil
}

// parentsFirst orders tables so the ones referenced by foreign keys come
// before the tables that point at them. Cycles keep their original order.
func parentsFirst(list []*db.TableInfo) []*db.TableInfo {
	key := func(schema, name string) string { return schema + "\x00" + strings.ToLower(name) }
	byKey := map[string]int{}
	for i, t := range list {
		byKey[key(t.Schema, t.Name)] = i
	}
	deps := make([][]int, len(list))
	for i, t := range list {
		for _, f := range t.FKs {
			s := f.RefSchema
			if s == "" || t.Schema == "" {
				s = t.Schema
			}
			if j, ok := byKey[key(s, f.RefTable)]; ok && j != i {
				deps[i] = append(deps[i], j)
			}
		}
	}
	placed := make([]bool, len(list))
	out := make([]*db.TableInfo, 0, len(list))
	for len(out) < len(list) {
		progress := false
		for i, t := range list {
			if placed[i] {
				continue
			}
			ready := true
			for _, j := range deps[i] {
				if !placed[j] {
					ready = false
					break
				}
			}
			if ready {
				placed[i] = true
				out = append(out, t)
				progress = true
			}
		}
		if !progress { // a cycle: take the first remaining table as it is
			for i, t := range list {
				if !placed[i] {
					placed[i] = true
					out = append(out, t)
					break
				}
			}
		}
	}
	return out
}

func (x *xfer) dropSQL(t *xferTable) string {
	return "DROP TABLE IF EXISTS " + x.ref(t)
}

// PlanTransfer shows what StartTransfer would do, without changing anything.
func (a *App) PlanTransfer(req TransferReq) (*TransferPlan, error) {
	src, dst, err := a.transferEnds(req)
	if err != nil {
		return nil, err
	}
	ctx, cancel := bg()
	defer cancel()
	x, err := a.prepareTransfer(ctx, req, src, dst, nil)
	if err != nil {
		return nil, err
	}
	p := &TransferPlan{SameDriver: x.same, Skipped: x.skipped, Notes: x.notes}
	if req.CreateDB {
		p.SQL = append(p.SQL, createDBPlan(dst, req.DstDB).Body...)
	}
	for _, s := range x.schemas {
		p.SQL = append(p.SQL, createSchemaSQL(dst.d, s))
	}
	for _, t := range x.tables {
		obj := db.Object{Schema: t.schema, Name: t.t.Name, Kind: "table"}
		p.Items = append(p.Items, TransferItem{Object: obj, Exists: t.exists, Action: t.action, Rows: t.t.Rows})
		if t.action == "recreate" || (t.action == "empty" && req.Data) {
			p.Destructive++
		}
		if t.action == "recreate" {
			p.SQL = append(p.SQL, x.dropSQL(t))
		}
		p.SQL = append(p.SQL, t.create...)
	}
	p.SQL = append(p.SQL, x.after...)
	for _, l := range x.later {
		action := "create"
		switch {
		case l.exists && req.Existing == "drop":
			action = "recreate"
			p.Destructive++
		case l.exists:
			action = "skip"
		}
		p.Items = append(p.Items, TransferItem{Object: l.o, Exists: l.exists, Action: action, Rows: -1})
	}
	return p, nil
}

// xsink writes to the destination. A stateless tunnel gets the session
// settings again with every request; other executors keep one session.
type xsink struct {
	l      *live
	db     string
	sess   string
	header []db.Stmt
}

func (s *xsink) exec(ctx context.Context, sqls []string, params [][]any, tx bool) error {
	_, err := s.run(ctx, sqls, params, tx)
	return err
}

// run sends statements and returns how many rows they changed.
func (s *xsink) run(ctx context.Context, sqls []string, params [][]any, tx bool) (int64, error) {
	stmts := make([]db.Stmt, 0, len(sqls)+len(s.header))
	if s.sess == "" {
		stmts = append(stmts, s.header...)
	}
	for i, q := range sqls {
		st := db.Stmt{SQL: q}
		if params != nil {
			st.Params = params[i]
		}
		stmts = append(stmts, st)
	}
	res, err := s.l.ex.Exec(ctx, s.db, stmts, db.ExecOptions{Tx: tx, StopOnError: true, Limit: 1, Session: s.sess})
	if err != nil {
		return 0, err
	}
	var n int64
	for i, r := range res {
		if r.Error != "" {
			return 0, fmt.Errorf("%s — %s", r.Error, short(r.SQL))
		}
		if s.sess != "" || i >= len(s.header) {
			n += r.Affected
		}
	}
	return n, nil
}

// createDBPlan makes the destination database. MySQL gets utf8mb4 even on a
// server whose default is still latin1, so Thai text survives the copy.
func createDBPlan(dst *live, name string) db.Plan {
	if dst.cfg.Driver == db.MySQL {
		return dst.d.CreateDatabase(name, "utf8mb4", "")
	}
	return dst.d.CreateDatabase(name, "", "")
}

func transferHeader(d db.Driver) []string {
	switch d {
	case db.MySQL:
		return []string{"SET NAMES utf8mb4", "SET FOREIGN_KEY_CHECKS = 0",
			"SET SESSION sql_mode = TRIM(BOTH ',' FROM CONCAT(@@SESSION.sql_mode, ',NO_AUTO_VALUE_ON_ZERO'))"}
	case db.Postgres:
		return []string{"SET client_encoding = 'UTF8'"}
	case db.MSSQL:
		return nil // foreign keys are added after the data
	}
	return []string{"PRAGMA foreign_keys = OFF"}
}

// StartTransfer copies tables (structure and/or data) to another connection
// or database in the background.
func (a *App) StartTransfer(req TransferReq) (string, error) {
	src, dst, err := a.transferEnds(req)
	if err != nil {
		return "", err
	}
	title := fmt.Sprintf("โอน %s/%s → %s/%s", src.cfg.Name, req.SrcDB, dst.cfg.Name, req.DstDB)
	return a.jobs.start("transfer", title, "", req.DstConn, req.DstDB, 0, "ตาราง", func(ctx context.Context, job *Job) error {
		defer dst.forget(req.DstDB)
		say := func(msg string) { a.jobs.update(job, func(j *Job) { j.Message = msg }) }
		problem := func(msg string) error {
			if req.StopOnError {
				return errors.New(msg)
			}
			a.jobs.update(job, func(j *Job) {
				if len(j.Errors) < 200 {
					j.Errors = append(j.Errors, msg)
				}
			})
			return nil
		}
		if req.CreateDB {
			say("สร้างฐานข้อมูล " + req.DstDB)
			var stmts []db.Stmt
			for _, s := range createDBPlan(dst, req.DstDB).Body {
				stmts = append(stmts, db.Stmt{SQL: s})
			}
			res, err := dst.ex.Exec(ctx, "", stmts, db.ExecOptions{StopOnError: true, Limit: 1})
			if err != nil {
				return err
			}
			for _, r := range res {
				if r.Error != "" {
					return fmt.Errorf("สร้างฐานข้อมูลไม่ได้: %s", r.Error)
				}
			}
		}
		x, err := a.prepareTransfer(ctx, req, src, dst, say)
		if err != nil {
			return err
		}
		a.jobs.update(job, func(j *Job) { j.Total = int64(len(x.tables)) })

		sink := &xsink{l: dst, db: req.DstDB}
		for _, s := range transferHeader(dst.cfg.Driver) {
			sink.header = append(sink.header, db.Stmt{SQL: s})
		}
		if dst.ex.Stateful() {
			sink.sess = "xfer-" + job.ID
			defer dst.ex.CloseSession(sink.sess)
			if _, err := dst.ex.Exec(ctx, req.DstDB, sink.header, db.ExecOptions{Session: sink.sess, Limit: 1}); err != nil {
				return err
			}
		}
		ddlTx := dst.cfg.Driver != db.MySQL // MySQL commits DDL on its own

		for _, s := range x.schemas {
			if err := sink.exec(ctx, []string{createSchemaSQL(dst.d, s)}, nil, false); err != nil {
				return err
			}
		}
		// Make room: views and routines that will be recreated go first, since
		// they may depend on the tables; then tables, children first.
		if err := dropLater(ctx, x, sink, say, problem); err != nil {
			return err
		}
		var empty []*xferTable
		for i := len(x.tables) - 1; i >= 0; i-- {
			t := x.tables[i]
			switch {
			case t.action == "recreate":
				say("ลบตารางเดิม " + t.t.Name)
				if err := sink.exec(ctx, []string{x.dropSQL(t)}, nil, false); err != nil {
					if e := problem(t.t.Name + ": " + err.Error()); e != nil {
						return e
					}
					t.action = "failed"
				}
			case t.action == "empty" && req.Data:
				empty = append(empty, t)
			}
		}
		if len(empty) > 0 {
			say("ล้างข้อมูลเดิม")
			var sqls []string
			switch dst.cfg.Driver {
			case db.Postgres:
				refs := make([]string, len(empty))
				for i, t := range empty {
					refs[i] = x.ref(t)
				}
				sqls = []string{"TRUNCATE TABLE " + strings.Join(refs, ", ")}
			case db.MySQL:
				for _, t := range empty {
					sqls = append(sqls, "TRUNCATE TABLE "+x.ref(t))
				}
			default:
				for _, t := range empty {
					sqls = append(sqls, "DELETE FROM "+x.ref(t))
				}
			}
			if err := sink.exec(ctx, sqls, nil, dst.cfg.Driver == db.SQLite); err != nil {
				return fmt.Errorf("ล้างข้อมูลเดิมไม่ได้: %w", err)
			}
		}
		for _, t := range x.tables {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if t.action != "create" && t.action != "recreate" {
				continue
			}
			say("สร้างตาราง " + t.t.Name)
			if err := sink.exec(ctx, t.create, nil, ddlTx); err != nil {
				if e := problem(t.t.Name + ": " + err.Error()); e != nil {
					return e
				}
				t.action = "failed"
			}
		}

		var total int64
		for i, t := range x.tables {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			a.jobs.update(job, func(j *Job) { j.Done = int64(i) })
			if !req.Data || t.action == "skip" || t.action == "failed" {
				continue
			}
			n, err := a.copyRows(ctx, x, sink, t, say, problem)
			total += n
			if err != nil {
				return fmt.Errorf("%s: %w", t.t.Name, err)
			}
		}
		a.jobs.update(job, func(j *Job) { j.Done = int64(len(x.tables)) })

		if len(x.after) > 0 {
			say("สร้าง foreign key และส่วนท้าย")
		}
		for _, s := range x.after {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := sink.exec(ctx, []string{s}, nil, false); err != nil {
				if e := problem(err.Error()); e != nil {
					return e
				}
			}
		}
		if err := a.copyLater(ctx, x, sink, say, problem); err != nil {
			return err
		}
		msg := fmt.Sprintf("โอน %d ตาราง", len(x.tables))
		if req.Data {
			msg += fmt.Sprintf(" รวม %d แถว", total)
		}
		say(msg)
		return nil
	}), nil
}

// copyRows moves one table's rows in batches, each batch in its own transaction.
func (a *App) copyRows(ctx context.Context, x *xfer, sink *xsink, t *xferTable, say func(string), problem func(string) error) (int64, error) {
	dst, src := x.dst, x.src
	dt, err := dst.d.TableInfo(ctx, dst.ex, x.req.DstDB, t.schema, t.t.Name)
	if err != nil {
		return 0, err
	}
	// Same server, same engine: let MySQL copy across databases by itself.
	if src == dst && src.cfg.Driver == db.MySQL {
		var cols []string
		for _, c := range dt.Columns {
			if c.Generated == "" {
				if _, ok := findColumn(t.t, c.Name); ok {
					cols = append(cols, dst.d.Quote(c.Name))
				}
			}
		}
		list := strings.Join(cols, ", ")
		say(t.t.Name + " — คัดลอกภายในเซิร์ฟเวอร์")
		q := "INSERT INTO " + dst.d.Ref(x.req.DstDB, "", t.t.Name) + " (" + list + ") SELECT " + list + " FROM " + src.d.Ref(x.req.SrcDB, "", t.t.Name)
		n, err := sink.run(ctx, []string{q}, nil, false)
		if err != nil {
			return 0, problem(t.t.Name + ": " + err.Error())
		}
		return n, nil
	}

	maxParams, batchBytes := 30000, 16<<20
	switch dst.cfg.Driver {
	case db.SQLite:
		maxParams = 900
	case db.MSSQL:
		maxParams = 2000 // SQL Server takes at most 2100 parameters
	}
	// Explicit values for an IDENTITY column need IDENTITY_INSERT, which is
	// per session: each batch turns it on and off again.
	var identOn, identOff string
	if ii, ok := dst.d.(interface {
		IdentityInsert(*db.TableInfo) (string, string)
	}); ok {
		identOn, identOff = ii.IdentityInsert(dt)
	}
	if !dst.ex.Stateful() {
		batchBytes = 2 << 20 // PHP hosts often accept only 8 MB per request
	}
	overriding := ""
	var names []string
	var srcIdx []int
	var convs []func(any) any
	var missing []string
	var copied int64
	first := true
	estimate := ""
	if t.t.Rows > 0 {
		estimate = fmt.Sprintf(" จากราว %d", t.t.Rows)
	}

	var sqls []string
	var params [][]any
	size := 0
	from := int64(0)
	flush := func() error {
		if len(sqls) == 0 {
			return nil
		}
		n := int64(0)
		for _, p := range params {
			n += int64(len(p) / len(names))
		}
		if identOn != "" {
			sqls = append(append([]string{identOn}, sqls...), identOff)
			params = append(append([][]any{nil}, params...), nil)
		}
		err := sink.exec(ctx, sqls, params, true)
		sqls, params, size = sqls[:0], params[:0], 0
		if err != nil {
			if e := problem(fmt.Sprintf("%s แถวที่ %d–%d: %s", t.t.Name, from+1, from+n, err.Error())); e != nil {
				return e
			}
		} else {
			copied += n
		}
		from += n
		say(fmt.Sprintf("%s — %d%s แถว", t.t.Name, copied, estimate))
		return nil
	}
	err = eachPage(ctx, src, x.req.SrcDB, t.t, "", func(r *db.StmtResult) error {
		if first {
			first = false
			byName := map[string]int{}
			for i, c := range r.Columns {
				byName[strings.ToLower(c.Name)] = i
			}
			for _, c := range dt.Columns {
				i, ok := byName[strings.ToLower(c.Name)]
				if !ok || c.Generated != "" || serverStamped(dst.cfg.Driver, c) {
					continue
				}
				delete(byName, strings.ToLower(c.Name))
				names = append(names, dst.d.Quote(c.Name))
				srcIdx = append(srcIdx, i)
				cv := t.conv[strings.ToLower(c.Name)]
				if db.IsBinaryColumn(dst.cfg.Driver, c.Type) {
					if prev := cv; prev != nil {
						cv = func(v any) any { return db.AsBinary(prev(v)) }
					} else {
						cv = db.AsBinary
					}
				}
				convs = append(convs, cv)
				if dst.cfg.Driver == db.Postgres && strings.Contains(c.Extra, "ALWAYS AS IDENTITY") {
					overriding = " OVERRIDING SYSTEM VALUE"
				}
			}
			for n, i := range byName {
				if col, ok := findColumn(t.t, r.Columns[i].Name); !ok || (col.Generated == "" && !serverStamped(src.cfg.Driver, col)) {
					missing = append(missing, n)
				}
			}
			if len(missing) > 0 {
				sort.Strings(missing)
				if e := problem(t.t.Name + ": ปลายทางไม่มีคอลัมน์ " + strings.Join(missing, ", ") + " จึงไม่ได้คัดลอกค่าเหล่านี้"); e != nil {
					return e
				}
			}
			if len(names) == 0 {
				return errors.New("ไม่มีคอลัมน์ที่ตรงกันระหว่างต้นทางกับปลายทาง")
			}
		}
		per := min(500, max(1, maxParams/len(names)))
		ph := "(" + strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ") + ")"
		head := "INSERT INTO " + x.ref(t) + " (" + strings.Join(names, ", ") + ")" + overriding + " VALUES "
		for start := 0; start < len(r.Rows); start += per {
			end := min(start+per, len(r.Rows))
			vals := make([]string, 0, end-start)
			p := make([]any, 0, (end-start)*len(names))
			for _, row := range r.Rows[start:end] {
				for k, i := range srcIdx {
					v := row[i]
					if db.Truncated(v) {
						return errTruncated
					}
					if convs[k] != nil {
						v = convs[k](v)
					}
					p = append(p, v)
					size += cellSize(v)
				}
				vals = append(vals, ph)
			}
			sqls = append(sqls, head+strings.Join(vals, ", "))
			params = append(params, p)
			if size >= batchBytes {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		return flush()
	})
	if err != nil {
		return copied, err
	}
	if r, ok := dst.d.(interface{ SequenceResets(*db.TableInfo) []string }); ok {
		for _, s := range r.SequenceResets(dt) {
			if err := sink.exec(ctx, []string{s}, nil, false); err != nil {
				if e := problem(t.t.Name + ": " + err.Error()); e != nil {
					return copied, e
				}
			}
		}
	}
	return copied, nil
}

func cellSize(v any) int {
	switch t := v.(type) {
	case string:
		return len(t) + 8
	case db.Bin:
		return len(t.B) + 8
	}
	return 8
}

// dropLater drops the destination's views and routines that the transfer
// recreates. One may depend on another, so failures are retried while any succeed.
func dropLater(ctx context.Context, x *xfer, sink *xsink, say func(string), problem func(string) error) error {
	var todo []db.Object
	for _, l := range x.later {
		if l.exists && x.req.Existing == "drop" {
			todo = append(todo, l.o)
		}
	}
	for len(todo) > 0 {
		var failed []db.Object
		var last error
		for _, o := range todo {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			say("ลบ " + kindLabel[o.Kind] + "เดิม " + o.Name)
			if err := sink.exec(ctx, x.dst.d.DropObject(x.req.DstDB, o).Body, nil, false); err != nil {
				failed, last = append(failed, o), err
			}
		}
		if len(failed) == len(todo) {
			return problem(failed[0].Name + ": " + last.Error())
		}
		todo = failed
	}
	return nil
}

// copyLater creates views, routines, triggers and events (same engine only).
// One may depend on another, so failures are retried while any succeed.
func (a *App) copyLater(ctx context.Context, x *xfer, sink *xsink, say func(string), problem func(string) error) error {
	type item struct {
		o   db.Object
		ddl string
		err string
	}
	var todo []*item
	for _, l := range x.later {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if l.exists && x.req.Existing != "drop" {
			continue
		}
		say("อ่าน " + kindLabel[l.o.Kind] + " " + l.o.Name)
		ddl, err := x.src.d.DDL(ctx, x.src.ex, x.req.SrcDB, l.o)
		if err != nil {
			if e := problem(l.o.Name + ": " + err.Error()); e != nil {
				return e
			}
			continue
		}
		ddl = strings.TrimRight(strings.TrimSpace(ddl), ";")
		if x.src.cfg.Driver == db.MySQL {
			ddl = db.StripDefiner(ddl)
		}
		todo = append(todo, &item{o: l.o, ddl: ddl})
	}
	for len(todo) > 0 {
		var failed []*item
		for _, it := range todo {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			say("สร้าง " + kindLabel[it.o.Kind] + " " + it.o.Name)
			if err := sink.exec(ctx, []string{it.ddl}, nil, false); err != nil {
				it.err = err.Error()
				failed = append(failed, it)
			}
		}
		if len(failed) == len(todo) {
			for _, it := range failed {
				if e := problem(kindLabel[it.o.Kind] + " " + it.o.Name + ": " + it.err); e != nil {
					return e
				}
			}
			break
		}
		todo = failed
	}
	return nil
}
