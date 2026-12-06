package app

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"dbx/internal/db"
	"dbx/internal/store"
)

// TestMaintenance runs every maintenance tool of each engine on real
// servers (DBX_IT=1 DBX_MYSQL DBX_PG, optionally DBX_MSSQL) and checks the
// ones whose effect can be seen.
func TestMaintenance(t *testing.T) {
	if os.Getenv("DBX_IT") != "1" {
		t.Skip("set DBX_IT=1 (and DBX_MYSQL, DBX_PG, DBX_MSSQL) to run maintenance tests")
	}
	t.Setenv("DBX_SECRETS", "file")
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "cfg"))
	if err != nil {
		t.Fatal(err)
	}
	a := New(st, nil, "test")
	defer Shutdown(a)
	add := func(c db.ConnConfig, sec db.Secrets) string {
		c.Name = string(c.Driver)
		c.Via = db.ViaDirect
		saved, err := st.Save(c, &sec)
		if err != nil {
			t.Fatal(err)
		}
		return saved.ID
	}
	hp := func(env string) (string, int) {
		h, p, _ := net.SplitHostPort(os.Getenv(env))
		n, _ := strconv.Atoi(p)
		return h, n
	}
	ctx := context.Background()
	run := func(t *testing.T, id, database string, sqls ...string) {
		t.Helper()
		l, err := a.open(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range sqls {
			if _, err := db.Query(ctx, l.ex, database, s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	one := func(t *testing.T, id, database, q string) string {
		t.Helper()
		l, _ := a.open(id)
		r, err := db.Query(ctx, l.ex, database, q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if len(r.Rows) == 0 {
			return "<none>"
		}
		return db.Str(r.Rows[0][0])
	}
	// tool runs one tool on the given tables and fails on any error.
	tool := func(t *testing.T, id, database, name, arg string, objs ...db.Object) *PlanResult {
		t.Helper()
		req := MaintReq{Conn: id, DB: database, Tool: name, Arg: arg, Objects: objs}
		plan, err := a.PlanMaint(req)
		if err != nil {
			t.Fatalf("plan %s: %v", name, err)
		}
		var last *PlanResult
		for i := range plan.Steps {
			r, err := a.RunMaint(req, i, "mt-"+name)
			if err != nil || r.Error != "" {
				t.Fatalf("%s %v: %v %s", name, plan.Steps[i].SQL, err, r.Error)
			}
			last = r
		}
		return last
	}
	// every runs all tools of an engine (data-removing ones last) with their
	// default value.
	every := func(t *testing.T, id, database string, objs []db.Object, skip ...string) {
		t.Helper()
		info, err := a.Maintenance(id, database)
		if err != nil {
			t.Fatal(err)
		}
		if info.StatsError != "" {
			t.Fatalf("stats: %s", info.StatsError)
		}
		names := map[string]bool{}
		for _, s := range info.Tables {
			names[s.Name] = true
		}
		for _, o := range objs {
			if !names[o.Name] {
				t.Fatalf("stats miss table %s: %+v", o.Name, info.Tables)
			}
		}
		skipped := map[string]bool{}
		for _, s := range skip {
			skipped[s] = true
		}
		for _, danger := range []bool{false, true} {
			for _, tl := range info.Tools {
				if tl.Danger != danger || skipped[tl.ID] {
					continue
				}
				arg := tl.Default
				if arg == "" && len(tl.Options) > 0 && tl.Input != "number" {
					arg = tl.Options[0].Value
				}
				t.Run(tl.ID, func(t *testing.T) { tool(t, id, database, tl.ID, arg, objs...) })
			}
		}
	}

	if os.Getenv("DBX_MYSQL") != "" {
		t.Run("mysql", func(t *testing.T) {
			h, port := hp("DBX_MYSQL")
			id := add(db.ConnConfig{Driver: db.MySQL, Host: h, Port: port, User: "dbx"}, db.Secrets{Password: "dbx"})
			run(t, id, "", "DROP DATABASE IF EXISTS dbx_mt", "CREATE DATABASE dbx_mt CHARACTER SET latin1")
			run(t, id, "dbx_mt",
				"CREATE TABLE p (id INT AUTO_INCREMENT PRIMARY KEY, name VARCHAR(20)) ENGINE=InnoDB",
				"CREATE TABLE c (id INT AUTO_INCREMENT PRIMARY KEY, p_id INT, FOREIGN KEY (p_id) REFERENCES p (id)) ENGINE=InnoDB",
				"CREATE TABLE m (id INT AUTO_INCREMENT PRIMARY KEY, v TEXT) ENGINE=MyISAM",
				"INSERT INTO p (name) VALUES ('a'), ('b'), ('c')", "INSERT INTO c (p_id) VALUES (1)", "INSERT INTO m (v) VALUES ('x'), ('y')")
			p, c, m := db.Object{Name: "p", Kind: "table"}, db.Object{Name: "c", Kind: "table"}, db.Object{Name: "m", Kind: "table"}
			every(t, id, "dbx_mt", []db.Object{m})
			// Effects.
			tool(t, id, "dbx_mt", "engine", "InnoDB", m)
			if e := one(t, id, "", "SELECT ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA = 'dbx_mt' AND TABLE_NAME = 'm'"); e != "InnoDB" {
				t.Errorf("engine = %s", e)
			}
			tool(t, id, "dbx_mt", "convert", "utf8mb4:utf8mb4_unicode_ci", p)
			if v := one(t, id, "", "SELECT COLLATION_NAME FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = 'dbx_mt' AND TABLE_NAME = 'p' AND COLUMN_NAME = 'name'"); v != "utf8mb4_unicode_ci" {
				t.Errorf("column collation = %s", v)
			}
			run(t, id, "dbx_mt", "INSERT INTO p (name) VALUES ('ไทย')")
			if v := one(t, id, "dbx_mt", "SELECT name FROM p WHERE id = 4"); v != "ไทย" {
				t.Errorf("thai after convert = %q", v)
			}
			tool(t, id, "dbx_mt", "dbcoll", "utf8mb4:utf8mb4_general_ci")
			if v := one(t, id, "", "SELECT DEFAULT_COLLATION_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = 'dbx_mt'"); v != "utf8mb4_general_ci" {
				t.Errorf("db collation = %s", v)
			}
			if r := tool(t, id, "dbx_mt", "check", "", p); len(r.Results) == 0 || !strings.Contains(strings.ToLower(db.Str(r.Results[0].Rows[len(r.Results[0].Rows)-1][3])), "ok") {
				t.Errorf("check result: %+v", r.Results)
			}
			// TRUNCATE of a parent table needs foreign key checks off.
			if _, err := a.RunMaint(MaintReq{Conn: id, DB: "dbx_mt", Tool: "truncate", Objects: []db.Object{p}}, 0, "x"); err != nil {
				t.Fatal(err)
			}
			tool(t, id, "dbx_mt", "truncate", "nofk", p)
			if n := one(t, id, "dbx_mt", "SELECT COUNT(*) FROM p"); n != "0" {
				t.Errorf("rows after truncate = %s", n)
			}
			// The session that turned the checks off is gone: they are on again.
			if v := one(t, id, "dbx_mt", "SELECT @@FOREIGN_KEY_CHECKS"); v != "1" {
				t.Errorf("FOREIGN_KEY_CHECKS leaked: %s", v)
			}
			run(t, id, "dbx_mt", "DELETE FROM c", "INSERT INTO p (name) VALUES ('z')")
			tool(t, id, "dbx_mt", "empty", "", p)
			tool(t, id, "dbx_mt", "autoinc", "1", p)
			run(t, id, "dbx_mt", "INSERT INTO p (name) VALUES ('n')")
			if v := one(t, id, "dbx_mt", "SELECT MAX(id) FROM p"); v != "1" {
				t.Errorf("id after autoinc reset = %s", v)
			}
			_ = c
		})
	}

	if os.Getenv("DBX_PG") != "" {
		t.Run("postgres", func(t *testing.T) {
			h, port := hp("DBX_PG")
			id := add(db.ConnConfig{Driver: db.Postgres, Host: h, Port: port, User: "postgres", SSLMode: "disable"}, db.Secrets{Password: "dbx"})
			run(t, id, "", "DROP DATABASE IF EXISTS dbx_mt", "CREATE DATABASE dbx_mt")
			run(t, id, "dbx_mt",
				"CREATE TABLE p (id serial PRIMARY KEY, name varchar(20), note text)",
				"CREATE TABLE c (id int GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY, p_id int REFERENCES p (id))",
				"INSERT INTO p (id, name) VALUES (10, 'a'), (11, 'b')", "INSERT INTO c (id, p_id) VALUES (5, 10)")
			pt, ct := db.Object{Schema: "public", Name: "p", Kind: "table"}, db.Object{Schema: "public", Name: "c", Kind: "table"}
			every(t, id, "dbx_mt", []db.Object{ct}, "truncate", "empty")
			// resetseq: serial and identity both continue after the copied ids.
			tool(t, id, "dbx_mt", "resetseq", "", pt, ct)
			run(t, id, "dbx_mt", "INSERT INTO p (name) VALUES ('n')", "INSERT INTO c (p_id) VALUES (10)")
			if v := one(t, id, "dbx_mt", "SELECT MAX(id) FROM p"); v != "12" {
				t.Errorf("serial after reset = %s", v)
			}
			if v := one(t, id, "dbx_mt", "SELECT MAX(id) FROM c"); v != "6" {
				t.Errorf("identity after reset = %s", v)
			}
			tool(t, id, "dbx_mt", "collation", "C", pt)
			if v := one(t, id, "dbx_mt", "SELECT collation_name FROM information_schema.columns WHERE table_name = 'p' AND column_name = 'note'"); v != "C" {
				t.Errorf("collation = %s", v)
			}
			tool(t, id, "dbx_mt", "truncate", "cascade", pt)
			if v := one(t, id, "dbx_mt", "SELECT COUNT(*) FROM c"); v != "0" {
				t.Errorf("cascade left %s rows in c", v)
			}
			run(t, id, "dbx_mt", "INSERT INTO p (name) VALUES ('x')")
			if v := one(t, id, "dbx_mt", "SELECT MAX(id) FROM p"); v != "1" {
				t.Errorf("serial after RESTART IDENTITY = %s", v)
			}
			tool(t, id, "dbx_mt", "empty", "", pt)
			if v := one(t, id, "dbx_mt", "SELECT COUNT(*) FROM p"); v != "0" {
				t.Errorf("rows after empty = %s", v)
			}
		})
	}

	if os.Getenv("DBX_MSSQL") != "" {
		t.Run("mssql", func(t *testing.T) {
			h, port := hp("DBX_MSSQL")
			id := add(db.ConnConfig{Driver: db.MSSQL, Host: h, Port: port, User: "sa"}, db.Secrets{Password: os.Getenv("DBX_MSSQL_PW")})
			run(t, id, "", "IF DB_ID(N'dbx_mt') IS NOT NULL BEGIN ALTER DATABASE [dbx_mt] SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE [dbx_mt] END", "CREATE DATABASE dbx_mt")
			run(t, id, "dbx_mt",
				"CREATE TABLE p (id int IDENTITY(1,1) PRIMARY KEY, name nvarchar(20))",
				"CREATE TABLE c (id int IDENTITY(1,1) PRIMARY KEY, p_id int REFERENCES p (id))",
				"INSERT INTO p (name) VALUES (N'a'), (N'b'), (N'c')", "INSERT INTO c (p_id) VALUES (1)")
			pt, ct := db.Object{Schema: "dbo", Name: "p", Kind: "table"}, db.Object{Schema: "dbo", Name: "c", Kind: "table"}
			every(t, id, "dbx_mt", []db.Object{ct}, "dbcoll")
			if v := one(t, id, "dbx_mt", "SELECT CAST(DATABASEPROPERTYEX(DB_NAME(), 'Recovery') AS nvarchar(20))"); v != "SIMPLE" {
				t.Errorf("recovery = %s", v)
			}
			if v := one(t, id, "dbx_mt", "SELECT MAX(data_compression_desc) FROM sys.partitions WHERE object_id = OBJECT_ID(N'dbo.c')"); v != "PAGE" {
				t.Errorf("compression = %s", v)
			}
			run(t, id, "dbx_mt", "DELETE FROM p WHERE id = 3")
			tool(t, id, "dbx_mt", "reseed", "", pt)
			run(t, id, "dbx_mt", "INSERT INTO p (name) VALUES (N'd')")
			if v := one(t, id, "dbx_mt", "SELECT MAX(id) FROM p"); v != "3" {
				t.Errorf("id after reseed = %s", v)
			}
			tool(t, id, "dbx_mt", "empty", "", ct)
			tool(t, id, "dbx_mt", "empty", "", pt)
			tool(t, id, "dbx_mt", "reseed", "", pt)
			run(t, id, "dbx_mt", "INSERT INTO p (name) VALUES (N'e')")
			if v := one(t, id, "dbx_mt", "SELECT MAX(id) FROM p"); v != "1" {
				t.Errorf("id after empty + reseed = %s", v)
			}
			tool(t, id, "dbx_mt", "truncate", "", ct)
			tool(t, id, "dbx_mt", "dbcoll", "Thai_CI_AS")
			if v := one(t, id, "", "SELECT CAST(DATABASEPROPERTYEX(N'dbx_mt', 'Collation') AS nvarchar(128))"); v != "Thai_CI_AS" {
				t.Errorf("db collation = %s", v)
			}
			if v := one(t, id, "", "SELECT CAST(DATABASEPROPERTYEX(N'dbx_mt', 'UserAccess') AS nvarchar(20))"); v != "MULTI_USER" {
				t.Errorf("left in %s mode", v)
			}
			if _, err := a.RunMaint(MaintReq{Conn: id, DB: "dbx_mt", Tool: "dbcoll", Arg: "No_Such_Collation"}, 0, "x"); err == nil {
				if v := one(t, id, "", "SELECT CAST(DATABASEPROPERTYEX(N'dbx_mt', 'UserAccess') AS nvarchar(20))"); v != "MULTI_USER" {
					t.Errorf("failed COLLATE left the database in %s mode", v)
				}
			}
		})
	}

	t.Run("sqlite", func(t *testing.T) {
		path := filepath.Join(dir, "mt.sqlite")
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		id := add(db.ConnConfig{Driver: db.SQLite, Path: path}, db.Secrets{})
		run(t, id, "main",
			"CREATE TABLE p (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT)",
			"CREATE TABLE q (id INTEGER PRIMARY KEY, v TEXT)",
			"INSERT INTO p (name) VALUES ('a'), ('b'), ('c')", "INSERT INTO q (v) VALUES ('x')")
		pt := db.Object{Name: "p", Kind: "table"}
		every(t, id, "main", []db.Object{pt, {Name: "q", Kind: "table"}}, "truncate", "empty")
		if r := tool(t, id, "main", "dbintegrity", ""); db.Str(r.Results[0].Rows[0][0]) != "ok" {
			t.Errorf("integrity_check = %v", r.Results[0].Rows)
		}
		if v := one(t, id, "main", "PRAGMA journal_mode"); v != "wal" {
			t.Errorf("journal_mode = %s", v)
		}
		run(t, id, "main", "DELETE FROM p WHERE id = 3")
		tool(t, id, "main", "resetseq", "", pt)
		run(t, id, "main", "INSERT INTO p (name) VALUES ('d')")
		if v := one(t, id, "main", "SELECT MAX(id) FROM p"); v != "3" {
			t.Errorf("id after resetseq = %s", v)
		}
		tool(t, id, "main", "truncate", "", pt)
		run(t, id, "main", "INSERT INTO p (name) VALUES ('e')")
		if v := one(t, id, "main", "SELECT MAX(id) FROM p"); v != "1" {
			t.Errorf("id after truncate = %s", v)
		}
		tool(t, id, "main", "journal", "DELETE")
	})
}
