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

// TestRename renames databases, schemas, routines, triggers and views on
// real servers (DBX_IT=1 with DBX_MYSQL, DBX_PG, DBX_MSSQL).
func TestRename(t *testing.T) {
	if os.Getenv("DBX_IT") != "1" {
		t.Skip("set DBX_IT=1 to run rename tests")
	}
	t.Setenv("DBX_SECRETS", "file")
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "cfg"))
	if err != nil {
		t.Fatal(err)
	}
	a := New(st, nil, "test")
	defer Shutdown(a)
	ctx := context.Background()
	hp := func(env string) (string, int) {
		h, p, _ := net.SplitHostPort(os.Getenv(env))
		n, _ := strconv.Atoi(p)
		return h, n
	}
	add := func(c db.ConnConfig, sec db.Secrets) string {
		c.Name, c.Via = string(c.Driver), db.ViaDirect
		saved, err := st.Save(c, &sec)
		if err != nil {
			t.Fatal(err)
		}
		return saved.ID
	}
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
	rename := func(t *testing.T, id, database string, o db.Object, name string) {
		t.Helper()
		action := "rename"
		if o.Kind == "database" {
			action = "renameDatabase"
		}
		p, err := a.PlanAction(ActionReq{Conn: id, DB: database, Action: action, Object: o, Name: name})
		if err != nil {
			t.Fatalf("plan rename %s: %v", o.Name, err)
		}
		r, err := a.ExecPlan(id, map[bool]string{true: "", false: database}[o.Kind == "database"], p)
		if err != nil || r.Error != "" {
			t.Fatalf("rename %s: %v %s\n%s", o.Name, err, r.Error, strings.Join(p.All(), ";\n"))
		}
	}

	if os.Getenv("DBX_MYSQL") != "" {
		t.Run("mysql", func(t *testing.T) {
			h, p := hp("DBX_MYSQL")
			id := add(db.ConnConfig{Driver: db.MySQL, Host: h, Port: p, User: "dbx"}, db.Secrets{Password: "dbx"})
			run(t, id, "", "DROP DATABASE IF EXISTS dbx_rn_a", "DROP DATABASE IF EXISTS dbx_rn_b", "CREATE DATABASE dbx_rn_a CHARACTER SET utf8mb4")
			run(t, id, "dbx_rn_a",
				"CREATE TABLE p (id INT PRIMARY KEY, name VARCHAR(20), n INT DEFAULT 0)",
				"CREATE TABLE c (id INT PRIMARY KEY, p_id INT, FOREIGN KEY (p_id) REFERENCES p (id))",
				"INSERT INTO p (id, name) VALUES (1, 'ก')", "INSERT INTO c VALUES (1, 1)",
				"CREATE VIEW v AS SELECT p.name, c.id FROM p JOIN c ON c.p_id = p.id",
				"CREATE PROCEDURE pr() SELECT COUNT(*) FROM p",
				"CREATE FUNCTION fn(x INT) RETURNS INT DETERMINISTIC RETURN x * 2",
				"CREATE TRIGGER tr BEFORE INSERT ON c FOR EACH ROW SET NEW.id = NEW.id + 100")
			rename(t, id, "dbx_rn_a", db.Object{Kind: "procedure", Name: "pr"}, "pr2")
			rename(t, id, "dbx_rn_a", db.Object{Kind: "function", Name: "fn"}, "fn2")
			rename(t, id, "dbx_rn_a", db.Object{Kind: "trigger", Name: "tr", Table: "c"}, "tr2")
			rename(t, id, "dbx_rn_a", db.Object{Kind: "database", Name: "dbx_rn_a"}, "dbx_rn_b")
			if v := one(t, id, "", "SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = 'dbx_rn_a'"); v != "0" {
				t.Fatal("old database still there")
			}
			if v := one(t, id, "dbx_rn_b", "SELECT name FROM v"); v != "ก" {
				t.Fatalf("view after move: %s", v)
			}
			if v := one(t, id, "dbx_rn_b", "SELECT fn2(21)"); v != "42" {
				t.Fatalf("function: %s", v)
			}
			run(t, id, "dbx_rn_b", "CALL pr2()", "INSERT INTO c (id, p_id) VALUES (2, 1)")
			if v := one(t, id, "dbx_rn_b", "SELECT MAX(id) FROM c"); v != "102" {
				t.Fatalf("trigger after move: %s", v)
			}
			if v := one(t, id, "", "SELECT DEFAULT_CHARACTER_SET_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = 'dbx_rn_b'"); v != "utf8mb4" {
				t.Fatalf("charset: %s", v)
			}
			run(t, id, "", "DROP DATABASE dbx_rn_b")
		})
	}
	if os.Getenv("DBX_PG") != "" {
		t.Run("postgres", func(t *testing.T) {
			h, p := hp("DBX_PG")
			id := add(db.ConnConfig{Driver: db.Postgres, Host: h, Port: p, User: "postgres", SSLMode: "disable"}, db.Secrets{Password: "dbx"})
			run(t, id, "", "DROP DATABASE IF EXISTS dbx_rn_a", "DROP DATABASE IF EXISTS dbx_rn_b", "CREATE DATABASE dbx_rn_a")
			run(t, id, "dbx_rn_a", "CREATE SCHEMA s1", "CREATE TABLE s1.t (id int)", "CREATE FUNCTION s1.f(x int) RETURNS int LANGUAGE sql AS 'SELECT x * 2'")
			rename(t, id, "dbx_rn_a", db.Object{Kind: "function", Schema: "s1", Name: "f", Args: "x integer"}, "f2")
			rename(t, id, "dbx_rn_a", db.Object{Kind: "schema", Schema: "s1", Name: "s1"}, "s2")
			if v := one(t, id, "dbx_rn_a", "SELECT s2.f2(21)"); v != "42" {
				t.Fatalf("function after renames: %s", v)
			}
			rename(t, id, "dbx_rn_a", db.Object{Kind: "database", Name: "dbx_rn_a"}, "dbx_rn_b")
			if v := one(t, id, "dbx_rn_b", "SELECT count(*) FROM s2.t"); v != "0" {
				t.Fatalf("renamed database: %s", v)
			}
			if l, err := a.open(id); err == nil {
				l.ex.(interface{ Release(string) }).Release("dbx_rn_b")
			}
			run(t, id, "", "DROP DATABASE dbx_rn_b")
		})
	}
	if os.Getenv("DBX_MSSQL") != "" {
		t.Run("mssql", func(t *testing.T) {
			h, p := hp("DBX_MSSQL")
			id := add(db.ConnConfig{Driver: db.MSSQL, Host: h, Port: p, User: "sa"}, db.Secrets{Password: os.Getenv("DBX_MSSQL_PW")})
			for _, n := range []string{"dbx_rn_a", "dbx_rn_b"} {
				run(t, id, "", "IF DB_ID(N'"+n+"') IS NOT NULL BEGIN ALTER DATABASE ["+n+"] SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE ["+n+"] END")
			}
			run(t, id, "", "CREATE DATABASE dbx_rn_a")
			run(t, id, "dbx_rn_a", "CREATE TABLE t (id int)", "CREATE PROCEDURE dbo.pr AS SELECT COUNT(*) FROM t", "CREATE VIEW dbo.v AS SELECT id FROM t", "CREATE TRIGGER tr ON t AFTER INSERT AS SET NOCOUNT ON")
			rename(t, id, "dbx_rn_a", db.Object{Kind: "procedure", Schema: "dbo", Name: "pr"}, "pr2")
			rename(t, id, "dbx_rn_a", db.Object{Kind: "view", Schema: "dbo", Name: "v"}, "v2")
			rename(t, id, "dbx_rn_a", db.Object{Kind: "trigger", Schema: "dbo", Name: "tr", Table: "t"}, "tr2")
			if v := one(t, id, "dbx_rn_a", "SELECT OBJECT_DEFINITION(OBJECT_ID(N'dbo.pr2'))"); !strings.Contains(v, "pr2") {
				t.Fatalf("definition keeps the old name: %s", v)
			}
			if v := one(t, id, "dbx_rn_a", "SELECT COUNT(*) FROM sys.objects WHERE name IN ('pr', 'v', 'tr')"); v != "0" {
				t.Fatal("old objects still there")
			}
			rename(t, id, "dbx_rn_a", db.Object{Kind: "database", Name: "dbx_rn_a"}, "dbx_rn_b")
			run(t, id, "dbx_rn_b", "EXEC dbo.pr2", "SELECT * FROM dbo.v2")
			if v := one(t, id, "", "SELECT CAST(DATABASEPROPERTYEX(N'dbx_rn_b', 'UserAccess') AS nvarchar(20))"); v != "MULTI_USER" {
				t.Fatalf("left in %s", v)
			}
			run(t, id, "", "ALTER DATABASE dbx_rn_b SET SINGLE_USER WITH ROLLBACK IMMEDIATE", "DROP DATABASE dbx_rn_b")
		})
	}
	t.Run("sqlite", func(t *testing.T) {
		path := filepath.Join(dir, "rn.sqlite")
		os.WriteFile(path, nil, 0o644)
		id := add(db.ConnConfig{Driver: db.SQLite, Path: path}, db.Secrets{})
		run(t, id, "main", "CREATE TABLE t (id INTEGER PRIMARY KEY, n INT)", "CREATE VIEW v AS SELECT id FROM t", "CREATE TRIGGER tr AFTER INSERT ON t BEGIN UPDATE t SET n = 1 WHERE id = NEW.id; END")
		rename(t, id, "main", db.Object{Kind: "view", Name: "v"}, "v2")
		rename(t, id, "main", db.Object{Kind: "trigger", Name: "tr", Table: "t"}, "tr2")
		run(t, id, "main", "INSERT INTO t (id) VALUES (1)")
		if v := one(t, id, "main", "SELECT n FROM t JOIN v2 USING (id)"); v != "1" {
			t.Fatalf("view/trigger after rename: %s", v)
		}
		if v := one(t, id, "main", "SELECT group_concat(name) FROM sqlite_master WHERE type IN ('view', 'trigger')"); v != "tr2,v2" && v != "v2,tr2" {
			t.Fatalf("names: %s", v)
		}
	})
}
