package app

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dbx/internal/db"
	"dbx/internal/store"
)

// TestAdmin covers users, server administration and ER diagrams on real
// servers (DBX_IT=1 with DBX_MYSQL, DBX_PG, DBX_MSSQL as available).
func TestAdmin(t *testing.T) {
	if os.Getenv("DBX_IT") != "1" {
		t.Skip("set DBX_IT=1 to run admin tests")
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
	add := func(name string, c db.ConnConfig, sec db.Secrets) string {
		c.Name, c.Via = name, db.ViaDirect
		saved, err := st.Save(c, &sec)
		if err != nil {
			t.Fatal(err)
		}
		return saved.ID
	}
	exec := func(t *testing.T, id, database string, p db.Plan, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		r, err := a.ExecPlan(id, database, p)
		if err != nil || r.Error != "" {
			t.Fatalf("%v: %v %s", p.All(), err, r.Error)
		}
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
	try := func(id, database, q string) error {
		l, err := a.open(id)
		if err != nil {
			return err
		}
		_, err = db.Query(ctx, l.ex, database, q)
		return err
	}
	granted := func(t *testing.T, id, database, key, scope string) string {
		t.Helper()
		d, err := a.UserDetail(id, database, key)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range d.Scopes {
			if s.ID == scope {
				return strings.Join(s.Granted, ",")
			}
		}
		t.Fatalf("no scope %s in %+v", scope, d.Scopes)
		return ""
	}

	type engine struct {
		name   string
		admin  string // connection id of the administrator
		dbName string
		setup  []string
		login  func(user, pw string) string // connection for the new user
		key    string                       // how the new user is keyed
		host   string
		scope  string
		privs  []string
		read   string // a statement the user may run after the grant
		write  string // one that needs the revoked privilege
		killQ  string // a statement that runs long
		set    [2]string
	}
	var engines []engine
	if os.Getenv("DBX_MYSQL") != "" {
		h, p := hp("DBX_MYSQL")
		engines = append(engines, engine{name: "mysql", admin: add("my", db.ConnConfig{Driver: db.MySQL, Host: h, Port: p, User: "dbx"}, db.Secrets{Password: "dbx"}), dbName: "dbx_adm",
			setup: []string{"DROP DATABASE IF EXISTS dbx_adm", "CREATE DATABASE dbx_adm", "DROP USER IF EXISTS 'dbx_u1'@'%'", "DROP USER IF EXISTS 'dbx_u2'@'%'"},
			login: func(u, pw string) string {
				return add("my-"+u, db.ConnConfig{Driver: db.MySQL, Host: h, Port: p, User: u, Database: "dbx_adm"}, db.Secrets{Password: pw})
			},
			key: "'dbx_u1'@'%'", host: "%", scope: "db:dbx_adm", privs: []string{"SELECT", "INSERT"},
			read: "SELECT * FROM dbx_adm.p", write: "INSERT INTO dbx_adm.p (name) VALUES ('w')", killQ: "SELECT SLEEP(30)", set: [2]string{"max_connections", ""}})
	}
	if os.Getenv("DBX_PG") != "" {
		h, p := hp("DBX_PG")
		engines = append(engines, engine{name: "postgres", admin: add("pg", db.ConnConfig{Driver: db.Postgres, Host: h, Port: p, User: "postgres", SSLMode: "disable"}, db.Secrets{Password: "dbx"}), dbName: "dbx_adm",
			setup: []string{"DROP DATABASE IF EXISTS dbx_adm", "CREATE DATABASE dbx_adm", "DROP ROLE IF EXISTS dbx_u1", "DROP ROLE IF EXISTS dbx_u2"},
			login: func(u, pw string) string {
				return add("pg-"+u, db.ConnConfig{Driver: db.Postgres, Host: h, Port: p, User: u, Database: "dbx_adm", SSLMode: "disable"}, db.Secrets{Password: pw})
			},
			key: "dbx_u1", scope: "schema:public", privs: []string{"USAGE", "SELECT", "INSERT"},
			read: "SELECT * FROM p", write: "INSERT INTO p (name) VALUES ('w')", killQ: "SELECT pg_sleep(30)", set: [2]string{"work_mem", "8MB"}})
	}
	if os.Getenv("DBX_MSSQL") != "" {
		h, p := hp("DBX_MSSQL")
		engines = append(engines, engine{name: "mssql", admin: add("ms", db.ConnConfig{Driver: db.MSSQL, Host: h, Port: p, User: "sa"}, db.Secrets{Password: os.Getenv("DBX_MSSQL_PW")}), dbName: "dbx_adm",
			setup: []string{"IF DB_ID(N'dbx_adm') IS NOT NULL BEGIN ALTER DATABASE [dbx_adm] SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE [dbx_adm] END", "CREATE DATABASE dbx_adm",
				"IF SUSER_ID(N'dbx_u1') IS NOT NULL DROP LOGIN dbx_u1", "IF SUSER_ID(N'dbx_u2') IS NOT NULL DROP LOGIN dbx_u2"},
			login: func(u, pw string) string {
				return add("ms-"+u, db.ConnConfig{Driver: db.MSSQL, Host: h, Port: p, User: u, Database: "dbx_adm"}, db.Secrets{Password: pw})
			},
			key: "dbx_u1", scope: "db:dbx_adm", privs: []string{"ACCESS", "db_datareader", "db_datawriter"},
			read: "SELECT * FROM p", write: "INSERT INTO p (name) VALUES ('w')", killQ: "WAITFOR DELAY '00:00:30'", set: [2]string{"cost threshold for parallelism", ""}})
	}

	for _, e := range engines {
		t.Run(e.name, func(t *testing.T) {
			run(t, e.admin, "", e.setup...)
			idCol := map[string]string{"mysql": "id INT AUTO_INCREMENT PRIMARY KEY", "postgres": "id serial PRIMARY KEY", "mssql": "id int IDENTITY(1,1) PRIMARY KEY"}[e.name]
			run(t, e.admin, e.dbName, "CREATE TABLE p ("+idCol+", name varchar(20))", "CREATE TABLE c ("+idCol+", p_id int REFERENCES p (id))", "INSERT INTO p (name) VALUES ('a')")

			// ---- users ----
			pw := "Dbx_Test_9x!"
			opts := map[string]bool{}
			if e.name == "mssql" {
				opts["check_policy"] = false
			}
			exec(t, e.admin, e.dbName, a.mustPlanUser(t, e.admin, e.dbName, db.UserChange{Name: "dbx_u1", Host: e.host, Password: pw, Options: opts, Grant: map[string][]string{e.scope: e.privs}}), nil)
			if g := granted(t, e.admin, e.dbName, e.key, e.scope); !strings.Contains(g, e.privs[len(e.privs)-1]) {
				t.Fatalf("granted after create: %s", g)
			}
			users, err := a.Users(e.admin, e.dbName)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, u := range users {
				found = found || u.Key == e.key
			}
			if !found {
				t.Fatalf("users %+v lack %s", users, e.key)
			}
			u1 := e.login("dbx_u1", pw)
			if err := try(u1, e.dbName, e.read); err != nil {
				t.Fatalf("new user cannot read: %v", err)
			}
			if err := try(u1, e.dbName, e.write); err != nil {
				t.Fatalf("new user cannot write: %v", err)
			}
			if err := try(u1, e.dbName, "DELETE FROM p"); err == nil && e.name != "mssql" { // db_datawriter includes DELETE
				t.Fatal("new user may delete without the privilege")
			}
			// take the write privilege back
			revoke := map[string][]string{e.scope: {e.privs[len(e.privs)-1]}}
			exec(t, e.admin, e.dbName, a.mustPlanUser(t, e.admin, e.dbName, db.UserChange{Key: e.key, Name: "dbx_u1", Host: e.host, Revoke: revoke}), nil)
			a.Disconnect(u1)
			if err := try(u1, e.dbName, e.write); err == nil {
				t.Fatal("write still allowed after revoke")
			}
			if err := try(u1, e.dbName, e.read); err != nil {
				t.Fatalf("read lost after revoking write: %v", err)
			}
			// lock, then drop
			lock := map[string]string{"mysql": "locked", "postgres": "LOGIN", "mssql": "disabled"}[e.name]
			exec(t, e.admin, e.dbName, a.mustPlanUser(t, e.admin, e.dbName, db.UserChange{Key: e.key, Name: "dbx_u1", Host: e.host, Options: map[string]bool{lock: e.name != "postgres"}}), nil)
			a.Disconnect(u1)
			if err := try(u1, e.dbName, e.read); err == nil {
				t.Fatal("locked user can still log in")
			}
			p, err := a.PlanDropUser(e.admin, e.dbName, e.key)
			exec(t, e.admin, e.dbName, p, err)
			users, _ = a.Users(e.admin, e.dbName)
			for _, u := range users {
				if u.Key == e.key {
					t.Fatal("user still there after drop")
				}
			}
			// a password stays out of the history
			for _, h := range st.History("", "Dbx_Test_9x", 10) {
				t.Fatalf("password in history: %s", h.SQL)
			}

			// ---- server ----
			items, err := a.ServerOverview(e.admin)
			if err != nil || len(items) < 5 {
				t.Fatalf("overview %v %v", items, err)
			}
			// a long statement on another connection, stopped from here
			other := e.login("dbx_u2", pw)
			exec(t, e.admin, e.dbName, a.mustPlanUser(t, e.admin, e.dbName, db.UserChange{Name: "dbx_u2", Host: e.host, Password: pw, Options: opts, Grant: map[string][]string{e.scope: e.privs[:1]}}), nil)
			done := make(chan time.Duration, 1)
			go func() {
				start := time.Now()
				try(other, e.dbName, e.killQ)
				done <- time.Since(start)
			}()
			var pid string
			for i := 0; i < 50 && pid == ""; i++ {
				time.Sleep(100 * time.Millisecond)
				ps, err := a.ServerProcesses(e.admin)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range ps.Rows {
					if q := ps.Get(row, ps.SQLCol); strings.Contains(strings.ToUpper(q), strings.ToUpper(strings.Fields(e.killQ)[0]+" ")) && strings.Contains(q, "30") {
						pid = ps.Get(row, ps.IDCol)
					}
				}
			}
			if pid == "" {
				t.Fatal("the long statement is not in the process list")
			}
			if err := a.KillProcess(e.admin, pid, e.name == "mssql"); err != nil {
				t.Fatal(err)
			}
			select {
			case d := <-done:
				if d > 20*time.Second {
					t.Fatalf("statement ran %v after kill", d)
				}
			case <-time.After(25 * time.Second):
				t.Fatal("kill did not stop the statement")
			}
			a.Disconnect(other)
			p, err = a.PlanDropUser(e.admin, e.dbName, strings.Replace(e.key, "dbx_u1", "dbx_u2", 1))
			exec(t, e.admin, e.dbName, p, err)

			sets, err := a.ServerSettings(e.admin)
			if err != nil || len(sets) < 10 {
				t.Fatalf("settings %d %v", len(sets), err)
			}
			value := e.set[1]
			for _, s := range sets {
				if s.Name == e.set[0] && value == "" {
					value = s.Value
				}
			}
			p, err = a.PlanSetting(e.admin, e.set[0], value)
			exec(t, e.admin, "", p, err)
			if e.name == "postgres" {
				p, err = a.PlanSetting(e.admin, e.set[0], "DEFAULT")
				exec(t, e.admin, "", p, err)
			}
			acts, err := a.ServerActions(e.admin)
			if err != nil || len(acts) == 0 {
				t.Fatalf("actions %v %v", acts, err)
			}
			p, err = a.PlanServerAction(e.admin, acts[0].ID)
			exec(t, e.admin, e.dbName, p, err)

			// ---- ER diagram ----
			tables, err := a.Diagram(e.admin, e.dbName)
			if err != nil {
				t.Fatal(err)
			}
			var child *db.ERTable
			for i := range tables {
				if tables[i].Name == "c" {
					child = &tables[i]
				}
			}
			if len(tables) != 2 || child == nil || len(child.FKs) != 1 || child.FKs[0].RefTable != "p" || !child.Columns[0].PK || !child.Columns[1].FK {
				t.Fatalf("diagram %+v", tables)
			}
		})
	}

	t.Run("sqlite-diagram", func(t *testing.T) {
		path := filepath.Join(dir, "erd.sqlite")
		os.WriteFile(path, nil, 0o644)
		id := add("sq", db.ConnConfig{Driver: db.SQLite, Path: path}, db.Secrets{})
		run(t, id, "main", "CREATE TABLE p (id INTEGER PRIMARY KEY, name TEXT)", "CREATE TABLE c (id INTEGER PRIMARY KEY, p_id INTEGER REFERENCES p (id))")
		tables, err := a.Diagram(id, "main")
		if err != nil || len(tables) != 2 {
			t.Fatalf("%v %v", tables, err)
		}
		if _, err := a.Users(id, "main"); err == nil {
			t.Fatal("SQLite has no users")
		}
	})
}

func (a *App) mustPlanUser(t *testing.T, id, database string, c db.UserChange) db.Plan {
	t.Helper()
	p, err := a.PlanUser(id, database, c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
