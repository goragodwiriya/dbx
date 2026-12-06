package db

// Integration tests against real servers. They run only when DBX_IT=1:
//
//	DBX_IT=1 DBX_MYSQL=127.0.0.1:3307 DBX_PG=127.0.0.1:5433 go test ./internal/db -run Integration -v
//
// MySQL login dbx/dbx, PostgreSQL postgres/dbx. Each run creates and drops
// databases named dbx_it_*. The tunnel cases serve a generated tunnel.php
// with `php -S`.

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dbx/tunnel"
)

type target struct {
	name string
	cfg  ConnConfig
	sec  Secrets
	db   string
}

func itTargets(t *testing.T) []target {
	if os.Getenv("DBX_IT") != "1" {
		t.Skip("set DBX_IT=1 to run integration tests")
	}
	var out []target
	hp := func(env string) (string, int) {
		h, p, _ := net.SplitHostPort(os.Getenv(env))
		n, _ := strconv.Atoi(p)
		return h, n
	}
	dir := t.TempDir()
	key := NewTunnelKey()
	php, err := tunnel.Build(tunnel.Options{Writable: true, ClientTarget: true, Key: key})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "t.php"), []byte(php), 0o644)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command("php", "-S", addr, "-t", dir)
	cmd.Env = append(os.Environ(), "DBX_REPLAY_DIR="+t.TempDir())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	for i := 0; i < 50; i++ {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	url := "http://" + addr + "/t.php"
	if os.Getenv("DBX_MYSQL") != "" {
		h, p := hp("DBX_MYSQL")
		c := ConnConfig{Driver: MySQL, Via: ViaDirect, Host: h, Port: p, User: "dbx"}
		out = append(out, target{"mysql", c, Secrets{Password: "dbx"}, "dbx_it_my"})
		ct := c
		ct.Via, ct.HTTP = ViaHTTP, HTTPConfig{URL: url}
		out = append(out, target{"mysql-tunnel", ct, Secrets{Password: "dbx", TunnelKey: key}, "dbx_it_myt"})
	}
	if os.Getenv("DBX_PG") != "" {
		h, p := hp("DBX_PG")
		c := ConnConfig{Driver: Postgres, Via: ViaDirect, Host: h, Port: p, User: "postgres", SSLMode: "disable"}
		out = append(out, target{"pg", c, Secrets{Password: "dbx"}, "dbx_it_pg"})
		ct := c
		ct.Via, ct.HTTP = ViaHTTP, HTTPConfig{URL: url}
		out = append(out, target{"pg-tunnel", ct, Secrets{Password: "dbx", TunnelKey: key}, "dbx_it_pgt"})
	}
	if os.Getenv("DBX_MSSQL") != "" {
		h, p := hp("DBX_MSSQL")
		c := ConnConfig{Driver: MSSQL, Via: ViaDirect, Host: h, Port: p, User: "sa"}
		out = append(out, target{"mssql", c, Secrets{Password: os.Getenv("DBX_MSSQL_PW")}, "dbx_it_ms"})
		if os.Getenv("DBX_MSSQL_TUNNEL") != "" {
			ct := c
			ct.Via, ct.HTTP = ViaHTTP, HTTPConfig{URL: url}
			out = append(out, target{"mssql-tunnel", ct, Secrets{Password: os.Getenv("DBX_MSSQL_PW"), TunnelKey: key}, "dbx_it_mst"})
		}
	}
	sq := ConnConfig{Driver: SQLite, Via: ViaDirect, Path: filepath.Join(dir, "it.sqlite")}
	os.WriteFile(sq.Path, nil, 0o644)
	out = append(out, target{"sqlite", sq, Secrets{}, "main"})
	sqt := ConnConfig{Driver: SQLite, Via: ViaHTTP, Path: filepath.Join(dir, "itt.sqlite"), HTTP: HTTPConfig{URL: url}}
	os.WriteFile(sqt.Path, nil, 0o644)
	out = append(out, target{"sqlite-tunnel", sqt, Secrets{TunnelKey: key}, "main"})
	return out
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func runPlan(t *testing.T, ctx context.Context, ex Executor, db string, p Plan) {
	t.Helper()
	stmts := func(list []string) []Stmt {
		out := make([]Stmt, len(list))
		for i, s := range list {
			out[i] = Stmt{SQL: s}
		}
		return out
	}
	if len(p.Body) == 0 {
		t.Fatalf("empty plan: %s", p.Note)
	}
	if len(p.Pre) > 0 || len(p.Post) > 0 {
		// pragmas must share the connection with the body
		all := stmts(p.All())
		res, err := ex.Exec(ctx, db, all, ExecOptions{StopOnError: true, Session: "plan"})
		must(t, err)
		for _, r := range res {
			if r.Error != "" {
				t.Fatalf("%s\n-> %s", r.SQL, r.Error)
			}
		}
		ex.CloseSession("plan")
		return
	}
	res, err := ex.Exec(ctx, db, stmts(p.Body), ExecOptions{Tx: p.Tx, StopOnError: true})
	must(t, err)
	for _, r := range res {
		if r.Error != "" {
			t.Fatalf("%s\n-> %s", r.SQL, r.Error)
		}
	}
}

func TestIntegration(t *testing.T) {
	for _, tg := range itTargets(t) {
		tg := tg
		t.Run(tg.name, func(t *testing.T) { suite(t, tg) })
	}
}

func suite(t *testing.T, tg target) {
	ctx := context.Background()
	ex, err := NewExecutor(tg.cfg, tg.sec)
	must(t, err)
	defer ex.Close()
	ver, err := Query(ctx, ex, "", VersionSQL(tg.cfg.Driver))
	must(t, err)
	d := NewDialect(tg.cfg.Driver, Str(ver.Rows[0][0]))
	t.Logf("server %s", Str(ver.Rows[0][0]))
	db := tg.db
	dropDB := func() {
		for _, s := range d.DropDatabase(db).Body {
			ex.Exec(ctx, "", []Stmt{{SQL: s}}, ExecOptions{})
		}
	}
	if tg.cfg.Driver != SQLite {
		dropDB()
		runPlan(t, ctx, ex, "", d.CreateDatabase(db, map[Driver]string{MySQL: "utf8mb4"}[tg.cfg.Driver], ""))
		defer func() {
			if r, ok := ex.(interface{ Release(string) }); ok {
				r.Release(db)
			}
			dropDB()
		}()
		dbs, err := d.Databases(ctx, ex)
		must(t, err)
		if !strings.Contains(strings.Join(dbs, ","), db) {
			t.Fatalf("database list %v lacks %s", dbs, db)
		}
	}
	types := map[Driver][]string{
		MySQL:    {"int", "varchar(100)", "decimal(10,2)", "text", "blob", "timestamp"},
		Postgres: {"integer", "varchar(100)", "numeric(10,2)", "text", "bytea", "timestamp"},
		SQLite:   {"INTEGER", "VARCHAR(100)", "DECIMAL(10,2)", "TEXT", "BLOB", "TIMESTAMP"},
		MSSQL:    {"int", "nvarchar(100)", "decimal(10,2)", "nvarchar(max)", "varbinary(max)", "datetime2"},
	}[tg.cfg.Driver]
	// PostgreSQL and SQL Server add columns at the end only.
	appendOnly := tg.cfg.Driver == Postgres || tg.cfg.Driver == MSSQL
	def := func(s string) *string { return &s }
	design := TableDesign{Name: "items", Comment: "สินค้า", Columns: []ColumnDesign{
		{ColumnInfo: ColumnInfo{Name: "id", Type: types[0], PK: true, AutoIncrement: true}},
		{ColumnInfo: ColumnInfo{Name: "name", Type: types[1], Default: def("x")}},
		{ColumnInfo: ColumnInfo{Name: "price", Type: types[2], Nullable: true}},
		{ColumnInfo: ColumnInfo{Name: "note", Type: types[3], Nullable: true, Comment: "หมายเหตุ"}},
		{ColumnInfo: ColumnInfo{Name: "data", Type: types[4], Nullable: true}},
		{ColumnInfo: ColumnInfo{Name: "created", Type: types[5], Nullable: true, Default: def("CURRENT_TIMESTAMP")}},
	}, Indexes: []IndexDesign{{IndexInfo: IndexInfo{Name: "idx_name", Columns: []string{"name"}}}}}
	if tg.cfg.Driver == MySQL {
		design.Engine = "InnoDB"
	}
	plan, err := d.CreateTable(db, design)
	must(t, err)
	runPlan(t, ctx, ex, db, plan)

	ti, err := d.TableInfo(ctx, ex, db, "", "items")
	must(t, err)
	if ti.Schema == "" && tg.cfg.Driver == Postgres {
		t.Fatal("pg schema empty")
	}
	if len(ti.Columns) != 6 || strings.Join(ti.PK, ",") != "id" || !ti.Columns[0].AutoIncrement {
		t.Fatalf("columns %+v pk %v", ti.Columns, ti.PK)
	}
	if ti.Columns[1].Default == nil || !strings.Contains(*ti.Columns[1].Default, "'x'") {
		t.Fatalf("default of name = %v", ti.Columns[1].Default)
	}
	found := false
	for _, ix := range ti.Indexes {
		found = found || (ix.Name == "idx_name" && !ix.Primary)
	}
	if !found {
		t.Fatalf("indexes %+v", ti.Indexes)
	}

	// insert through the grid path, with Thai text, NULL and binary bytes
	id := d.Identity(ti)
	if id.Kind != "pk" {
		t.Fatalf("identity %+v", id)
	}
	bin := Bin{B: base64.StdEncoding.EncodeToString([]byte{0, 1, 2, 255, 'a'}), N: 5}
	var stmts []Stmt
	for i := 1; i <= 3; i++ {
		st, err := BuildChange(d, db, ti, id, Change{Op: "insert", Values: map[string]any{"name": fmt.Sprintf("ชื่อ %d", i), "price": "12.50", "note": nil, "data": bin}})
		must(t, err)
		stmts = append(stmts, st)
	}
	res, err := ex.Exec(ctx, db, stmts, ExecOptions{Tx: true, StopOnError: true})
	must(t, err)
	for _, r := range res {
		if r.Error != "" || r.Affected != 1 {
			t.Fatalf("insert %+v", r)
		}
	}
	page, err := Query(ctx, ex, db, d.SelectPage(db, ti, id, "", []Order{{Col: "id", Desc: true}}, 2, 0))
	must(t, err)
	if len(page.Rows) != 2 || page.Get(page.Rows[0], "name") != "ชื่อ 3" || !page.IsNull(page.Rows[0], "note") {
		t.Fatalf("page %+v", page.Rows)
	}
	if b, ok := page.Rows[0][page.Col("data")].(Bin); !ok || b.B != bin.B {
		t.Fatalf("binary round trip: %#v", page.Rows[0][page.Col("data")])
	}
	firstID := page.Get(page.Rows[1], "id")
	st, err := BuildChange(d, db, ti, id, Change{Op: "update", Key: map[string]any{"id": firstID}, Values: map[string]any{"note": "แก้แล้ว", "price": nil}})
	must(t, err)
	res, err = ex.Exec(ctx, db, []Stmt{st}, ExecOptions{Tx: true, StopOnError: true})
	must(t, err)
	if res[0].Error != "" || res[0].Affected != 1 {
		t.Fatalf("update %+v", res[0])
	}
	cnt, err := Query(ctx, ex, db, d.Count(db, ti.Schema, "items", "note IS NOT NULL"))
	must(t, err)
	if Str(cnt.Rows[0][0]) != "1" {
		t.Fatalf("count %v", cnt.Rows)
	}

	// designer: rename, add, drop, retype, reorder, new unique index
	old := ti
	nd := designFromTable(old)
	nd.Columns[1].Name = "title"
	nd.Columns[2].Type = map[Driver]string{MySQL: "decimal(12,3)", Postgres: "numeric(12,3)", SQLite: "DECIMAL(12,3)", MSSQL: "decimal(12,3)"}[tg.cfg.Driver]
	nd.Columns = append(nd.Columns[:3], nd.Columns[4:]...) // drop note
	qty := ColumnDesign{ColumnInfo: ColumnInfo{Name: "qty", Type: types[0], Default: def("0")}}
	if appendOnly {
		nd.Columns = append(nd.Columns, qty)
	} else {
		nd.Columns = append([]ColumnDesign{nd.Columns[0], qty}, nd.Columns[1:]...)
	}
	nd.Indexes = append(nd.Indexes, IndexDesign{IndexInfo: IndexInfo{Name: "uq_title_qty", Columns: []string{"title", "qty"}, Unique: true}})
	nd.Indexes[0].Columns = []string{"title"}
	plan, err = d.AlterTable(db, old, nd)
	must(t, err)
	t.Logf("alter plan:\n%s", strings.Join(plan.All(), ";\n"))
	runPlan(t, ctx, ex, db, plan)
	ti, err = d.TableInfo(ctx, ex, db, "", "items")
	must(t, err)
	var names []string
	for _, c := range ti.Columns {
		names = append(names, c.Name)
	}
	want := map[Driver]string{MySQL: "id,qty,title,price,data,created", Postgres: "id,title,price,data,created,qty", SQLite: "id,qty,title,price,data,created", MSSQL: "id,title,price,data,created,qty"}[tg.cfg.Driver]
	if strings.Join(names, ",") != want {
		t.Fatalf("after alter columns %v want %s", names, want)
	}
	if !strings.Contains(strings.ToLower(ti.Columns[3-boolInt(appendOnly)].Type), "12,3") {
		t.Fatalf("price type %+v", ti.Columns)
	}
	page, err = Query(ctx, ex, db, d.SelectPage(db, ti, d.Identity(ti), "", []Order{{Col: "id"}}, 10, 0))
	must(t, err)
	if len(page.Rows) != 3 || page.Get(page.Rows[2], "title") != "ชื่อ 3" || page.Get(page.Rows[0], "qty") != "0" {
		t.Fatalf("data after alter %+v", page.Rows)
	}
	if b, ok := page.Rows[2][page.Col("data")].(Bin); !ok || b.B != bin.B {
		t.Fatalf("binary after alter: %#v", page.Rows[2][page.Col("data")])
	}

	objs, err := d.Objects(ctx, ex, db)
	must(t, err)
	if !hasObject(objs, "items", "table") {
		t.Fatalf("objects %+v", objs)
	}
	ddl, err := d.DDL(ctx, ex, db, Object{Name: "items", Kind: "table", Schema: ti.Schema})
	must(t, err)
	if !strings.Contains(ddl, "title") {
		t.Fatalf("ddl %s", ddl)
	}
	// A view's DDL must not name its own database, or a dump restored into
	// another database would recreate the view in the original one.
	vname := d.Ref("", ti.Schema, "items_view")
	runPlan(t, ctx, ex, db, Plan{Body: []string{"CREATE VIEW " + vname + " AS SELECT id, title FROM " + d.Ref("", ti.Schema, "items")}})
	vddl, err := d.DDL(ctx, ex, db, Object{Name: "items_view", Kind: "view", Schema: ti.Schema})
	must(t, err)
	if d.Driver() == MySQL && strings.Contains(vddl, d.Quote(db)+".") {
		t.Fatalf("view ddl names its database: %s", vddl)
	}
	runPlan(t, ctx, ex, db, Plan{Body: []string{"DROP VIEW " + vname}})
	if d.Driver() == Postgres {
		// A dumped serial column must recreate its sequence, which the dump does not carry.
		runPlan(t, ctx, ex, db, Plan{Body: []string{"CREATE TABLE ser_t (id serial PRIMARY KEY, v text)"}})
		st, err := d.TableInfo(ctx, ex, db, "public", "ser_t")
		must(t, err)
		create, _, err := d.DumpTable(ctx, ex, db, st)
		must(t, err)
		runPlan(t, ctx, ex, db, Plan{Body: append([]string{"DROP TABLE ser_t"}, append(create, "INSERT INTO ser_t (v) VALUES ('a')")...)})
		r, err := Query(ctx, ex, db, "SELECT id FROM ser_t")
		must(t, err)
		if Str(r.Rows[0][0]) != "1" {
			t.Fatalf("serial after restore: %v", r.Rows)
		}
		runPlan(t, ctx, ex, db, Plan{Body: []string{"DROP TABLE ser_t"}})
	}
	comp, err := d.Completion(ctx, ex, db)
	must(t, err)
	if len(comp["items"]) != 6 {
		t.Fatalf("completion %v", comp)
	}

	// a table with no primary key: rows are found by rowid / ctid / all columns
	runPlan(t, ctx, ex, db, Plan{Body: []string{"CREATE TABLE " + d.Ref(db, ti.Schema, "nopk") + " (a int, b varchar(20))",
		"INSERT INTO " + d.Ref(db, ti.Schema, "nopk") + " VALUES (1, 'x'), (1, 'x'), (2, NULL)"}})
	np, err := d.TableInfo(ctx, ex, db, ti.Schema, "nopk")
	must(t, err)
	nid := d.Identity(np)
	page, err = Query(ctx, ex, db, d.SelectPage(db, np, nid, "", nil, 10, 0))
	must(t, err)
	key := map[string]any{}
	for i, c := range page.Columns {
		key[c.Name] = page.Rows[0][i]
	}
	st, err = BuildChange(d, db, np, nid, Change{Op: "update", Key: key, Values: map[string]any{"b": "y"}})
	must(t, err)
	res, err = ex.Exec(ctx, db, []Stmt{st}, ExecOptions{StopOnError: true})
	must(t, err)
	if res[0].Error != "" || res[0].Affected != 1 {
		t.Fatalf("no-pk update (%s) %+v", nid.Kind, res[0])
	}
	key2 := map[string]any{}
	for i, c := range page.Columns {
		key2[c.Name] = page.Rows[2][i]
	}
	st, _ = BuildChange(d, db, np, nid, Change{Op: "delete", Key: key2})
	res, _ = ex.Exec(ctx, db, []Stmt{st}, ExecOptions{StopOnError: true})
	if res[0].Error != "" || res[0].Affected != 1 {
		t.Fatalf("no-pk delete with NULL (%s) %+v", nid.Kind, res[0])
	}

	// sessions keep state on direct connections
	if ex.Stateful() {
		_, err := ex.Exec(ctx, db, []Stmt{{SQL: map[Driver]string{MySQL: "SET @dbx = 42", Postgres: "CREATE TEMP TABLE dbx_tmp AS SELECT 42 AS v", SQLite: "CREATE TEMP TABLE dbx_tmp AS SELECT 42 AS v", MSSQL: "SELECT 42 AS v INTO #dbx_tmp"}[tg.cfg.Driver]}}, ExecOptions{Session: "s1"})
		must(t, err)
		r, err := ex.Exec(ctx, db, []Stmt{{SQL: map[Driver]string{MySQL: "SELECT @dbx", Postgres: "SELECT v FROM dbx_tmp", SQLite: "SELECT v FROM dbx_tmp", MSSQL: "SELECT v FROM #dbx_tmp"}[tg.cfg.Driver]}}, ExecOptions{Session: "s1"})
		must(t, err)
		if r[0].Error != "" || len(r[0].Rows) != 1 || Str(r[0].Rows[0][0]) != "42" {
			t.Fatalf("session state lost: %+v", r[0])
		}
		ex.CloseSession("s1")
	}
	// errors come back per statement, not as a broken connection
	res, err = ex.Exec(ctx, db, []Stmt{{SQL: "SELECT * FROM no_such_table"}, {SQL: "SELECT 1"}}, ExecOptions{})
	must(t, err)
	if res[0].Error == "" || res[1].Error != "" {
		t.Fatalf("error handling %+v", res)
	}
	t.Logf("error text: %s", res[0].Error)
	// a failing transaction leaves nothing behind
	res, err = ex.Exec(ctx, db, []Stmt{{SQL: "INSERT INTO " + d.Ref(db, ti.Schema, "nopk") + " VALUES (9, 'z')"}, {SQL: "INSERT INTO nope VALUES (1)"}}, ExecOptions{Tx: true})
	must(t, err)
	cnt, err = Query(ctx, ex, db, d.Count(db, ti.Schema, "nopk", "a = 9"))
	must(t, err)
	if Str(cnt.Rows[0][0]) != "0" {
		t.Fatal("transaction was not rolled back")
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func hasObject(objs []Object, name, kind string) bool {
	for _, o := range objs {
		if o.Name == name && o.Kind == kind {
			return true
		}
	}
	return false
}
