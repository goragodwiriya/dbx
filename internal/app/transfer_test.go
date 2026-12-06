package app

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dbx/internal/db"
	"dbx/internal/store"
	"dbx/tunnel"
)

// TestTransfer copies the same small schema between every pair of engines,
// directly and through the PHP tunnel. It needs real servers:
//
//	DBX_IT=1 DBX_MYSQL=127.0.0.1:3306 DBX_PG=127.0.0.1:5432 go test ./internal/app/
//
// (MySQL user dbx/dbx and PostgreSQL user postgres/dbx, both allowed to create databases.)
func TestTransfer(t *testing.T) {
	if os.Getenv("DBX_IT") != "1" || os.Getenv("DBX_MYSQL") == "" || os.Getenv("DBX_PG") == "" {
		t.Skip("set DBX_IT=1, DBX_MYSQL and DBX_PG to run transfer tests")
	}
	t.Setenv("DBX_SECRETS", "file")
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "cfg"))
	if err != nil {
		t.Fatal(err)
	}
	a := New(st, nil, "test")
	defer Shutdown(a)

	hp := func(env string) (string, int) {
		h, p, _ := net.SplitHostPort(os.Getenv(env))
		n, _ := strconv.Atoi(p)
		return h, n
	}
	add := func(name string, c db.ConnConfig, sec db.Secrets) string {
		c.Name = name
		if c.Via == "" {
			c.Via = db.ViaDirect
		}
		saved, err := st.Save(c, &sec)
		if err != nil {
			t.Fatal(err)
		}
		return saved.ID
	}
	newFile := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// The tunnel, served by php -S, for destinations reached over HTTP.
	key := db.NewTunnelKey()
	php, err := tunnel.Build(tunnel.Options{Writable: true, ClientTarget: true, Key: key})
	if err != nil {
		t.Fatal(err)
	}
	www := filepath.Join(dir, "www")
	os.Mkdir(www, 0o755)
	os.WriteFile(filepath.Join(www, "t.php"), []byte(php), 0o644)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command("php", "-S", addr, "-t", www)
	cmd.Env = append(os.Environ(), "DBX_REPLAY_DIR="+t.TempDir())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	url := "http://" + addr + "/t.php"

	mh, mp := hp("DBX_MYSQL")
	ph, pp := hp("DBX_PG")
	my := add("my", db.ConnConfig{Driver: db.MySQL, Host: mh, Port: mp, User: "dbx"}, db.Secrets{Password: "dbx"})
	pg := add("pg", db.ConnConfig{Driver: db.Postgres, Host: ph, Port: pp, User: "postgres", SSLMode: "disable"}, db.Secrets{Password: "dbx"})
	myT := add("my-tunnel", db.ConnConfig{Driver: db.MySQL, Via: db.ViaHTTP, Host: mh, Port: mp, User: "dbx", HTTP: db.HTTPConfig{URL: url}}, db.Secrets{Password: "dbx", TunnelKey: key})
	pgT := add("pg-tunnel", db.ConnConfig{Driver: db.Postgres, Via: db.ViaHTTP, Host: ph, Port: pp, User: "postgres", HTTP: db.HTTPConfig{URL: url}}, db.Secrets{Password: "dbx", TunnelKey: key})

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
	query := func(t *testing.T, id, database, q string) string {
		t.Helper()
		l, err := a.open(id)
		if err != nil {
			t.Fatal(err)
		}
		r, err := db.Query(ctx, l.ex, database, q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if len(r.Rows) == 0 {
			return "<none>"
		}
		v := r.Rows[0][0]
		if b, ok := v.(db.Bin); ok {
			return "bin:" + strconv.Itoa(b.N)
		}
		if v == nil {
			return "<null>"
		}
		return db.Str(v)
	}

	// ---- sources: one schema, written for each engine ----
	var ms, msT string
	if os.Getenv("DBX_MSSQL") != "" {
		h, p := hp("DBX_MSSQL")
		ms = add("ms", db.ConnConfig{Driver: db.MSSQL, Host: h, Port: p, User: "sa"}, db.Secrets{Password: os.Getenv("DBX_MSSQL_PW")})
		if os.Getenv("DBX_MSSQL_TUNNEL") != "" {
			msT = add("ms-tunnel", db.ConnConfig{Driver: db.MSSQL, Via: db.ViaHTTP, Host: h, Port: p, User: "sa", HTTP: db.HTTPConfig{URL: url}}, db.Secrets{Password: os.Getenv("DBX_MSSQL_PW"), TunnelKey: key})
		}
	}
	for _, n := range []string{"dbx_xf_src", "dbx_xf_from_mysql", "dbx_xf_from_pg", "dbx_xf_from_sqlite", "dbx_xf_from_mssql", "dbx_xf_tun_mysql", "dbx_xf_tun_pg", "dbx_xf_tun_sqlite", "dbx_xf_tun_mssql", "dbx_xf_pinned"} {
		run(t, my, "", "DROP DATABASE IF EXISTS "+n)
		run(t, pg, "", "DROP DATABASE IF EXISTS "+n)
		if ms != "" {
			run(t, ms, "", "IF DB_ID(N'"+n+"') IS NOT NULL BEGIN ALTER DATABASE ["+n+"] SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE ["+n+"] END")
		}
	}
	run(t, my, "", "CREATE DATABASE dbx_xf_src CHARACTER SET utf8mb4")
	run(t, my, "dbx_xf_src",
		"CREATE TABLE parent (id INT AUTO_INCREMENT PRIMARY KEY, name VARCHAR(50) NOT NULL, active TINYINT(1) NOT NULL DEFAULT 1, price DECIMAL(10,2) DEFAULT 0.00, created DATETIME DEFAULT CURRENT_TIMESTAMP, note TEXT, data LONGBLOB, UNIQUE KEY name_u (name))",
		"CREATE TABLE a_child (id INT AUTO_INCREMENT PRIMARY KEY, parent_id INT NOT NULL, label VARCHAR(20), KEY label (label), CONSTRAINT a_child_parent FOREIGN KEY (parent_id) REFERENCES parent (id) ON DELETE CASCADE)",
		"INSERT INTO parent (id, name, active, price, created, note, data) VALUES (1, 'ก้อน', 1, 12.50, '2024-01-02 03:04:05', NULL, X'00FF10'), (2, 'two', 0, 0, '2023-12-31 23:59:59', 'it''s', NULL), (3, 'big', 1, 99999999.99, NULL, 'x', UNHEX(REPEAT('AB', 1600000)))",
		"INSERT INTO a_child (id, parent_id, label) VALUES (1, 1, 'a'), (2, 1, NULL), (3, 3, 'c')",
		"CREATE VIEW v_parent AS SELECT id, name FROM parent")
	run(t, pg, "", "CREATE DATABASE dbx_xf_src")
	run(t, pg, "dbx_xf_src",
		"CREATE TABLE parent (id serial PRIMARY KEY, name varchar(50) NOT NULL UNIQUE, active boolean NOT NULL DEFAULT true, price numeric(10,2) DEFAULT 0, created timestamp DEFAULT now(), note text, data bytea)",
		"CREATE TABLE a_child (id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY, parent_id int NOT NULL REFERENCES parent (id) ON DELETE CASCADE, label varchar(20))",
		"CREATE INDEX a_child_label ON a_child (label)",
		"INSERT INTO parent (id, name, active, price, created, note, data) VALUES (1, 'ก้อน', true, 12.50, '2024-01-02 03:04:05', NULL, '\\x00ff10'), (2, 'two', false, 0, '2023-12-31 23:59:59', 'it''s', NULL), (3, 'big', true, 99999999.99, NULL, 'x', decode(repeat('ab', 1600000), 'hex'))",
		"SELECT setval('parent_id_seq', 3)",
		"INSERT INTO a_child (id, parent_id, label) OVERRIDING SYSTEM VALUE VALUES (1, 1, 'a'), (2, 1, NULL), (3, 3, 'c')",
		"CREATE VIEW v_parent AS SELECT id, name FROM parent")
	sq := add("sq", db.ConnConfig{Driver: db.SQLite, Path: newFile("src.sqlite")}, db.Secrets{})
	run(t, sq, "main",
		"CREATE TABLE parent (id INTEGER PRIMARY KEY AUTOINCREMENT, name VARCHAR(50) NOT NULL UNIQUE, active BOOLEAN NOT NULL DEFAULT 1, price DECIMAL(10,2) DEFAULT 0, created DATETIME DEFAULT CURRENT_TIMESTAMP, note TEXT, data BLOB)",
		"CREATE TABLE a_child (id INTEGER PRIMARY KEY, parent_id INTEGER NOT NULL REFERENCES parent (id) ON DELETE CASCADE, label VARCHAR(20))",
		"CREATE INDEX a_child_label ON a_child (label)",
		"INSERT INTO parent (id, name, active, price, created, note, data) VALUES (1, 'ก้อน', 1, 12.50, '2024-01-02 03:04:05', NULL, X'00FF10'), (2, 'two', 0, 0, '2023-12-31 23:59:59', 'it''s', NULL), (3, 'big', 1, 99999999.99, NULL, 'x', zeroblob(1600000))",
		"INSERT INTO a_child (id, parent_id, label) VALUES (1, 1, 'a'), (2, 1, NULL), (3, 3, 'c')",
		"CREATE VIEW v_parent AS SELECT id, name FROM parent")

	type end struct {
		name, conn, db string
		driver         db.Driver
	}
	sources := []end{{"mysql", my, "dbx_xf_src", db.MySQL}, {"pg", pg, "dbx_xf_src", db.Postgres}, {"sqlite", sq, "main", db.SQLite}}
	if ms != "" {
		run(t, ms, "", "CREATE DATABASE dbx_xf_src")
		run(t, ms, "dbx_xf_src",
			"CREATE TABLE parent (id int IDENTITY(1,1) PRIMARY KEY, name nvarchar(50) NOT NULL UNIQUE, active bit NOT NULL DEFAULT 1, price decimal(10,2) DEFAULT 0, created datetime2 DEFAULT SYSDATETIME(), note nvarchar(max), data varbinary(max), ver rowversion)",
			"CREATE TABLE a_child (id int IDENTITY(1,1) PRIMARY KEY, parent_id int NOT NULL REFERENCES parent (id) ON DELETE CASCADE, label nvarchar(20))",
			"CREATE INDEX a_child_label ON a_child (label)",
			"SET IDENTITY_INSERT parent ON; INSERT INTO parent (id, name, active, price, created, note, data) VALUES (1, N'ก้อน', 1, 12.50, '2024-01-02 03:04:05', NULL, 0x00FF10), (2, N'two', 0, 0, '2023-12-31 23:59:59', N'it''s', NULL), (3, N'big', 1, 99999999.99, NULL, N'x', CAST(REPLICATE(CAST('a' AS varchar(max)), 1600000) AS varbinary(max))); SET IDENTITY_INSERT parent OFF",
			"SET IDENTITY_INSERT a_child ON; INSERT INTO a_child (id, parent_id, label) VALUES (1, 1, N'a'), (2, 1, NULL), (3, 3, N'c'); SET IDENTITY_INSERT a_child OFF",
			"CREATE VIEW v_parent AS SELECT id, name FROM parent")
		sources = append(sources, end{"mssql", ms, "dbx_xf_src", db.MSSQL})
	}

	transfer := func(t *testing.T, req TransferReq) {
		t.Helper()
		id, err := a.StartTransfer(req)
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(2 * time.Minute)
		for {
			j, err := a.Job(id)
			if err != nil {
				t.Fatal(err)
			}
			if j.State != "running" {
				if j.State != "done" || len(j.Errors) > 0 {
					t.Fatalf("%s: %s %s %v", j.Title, j.State, j.Message, j.Errors)
				}
				t.Logf("%s: %s", j.Title, j.Message)
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("transfer did not finish")
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	truthy := map[string]bool{"1": true, "t": true, "true": true}

	check := func(t *testing.T, src end, dst end) {
		t.Helper()
		q := func(s string) string { return query(t, dst.conn, dst.db, s) }
		if n := q("SELECT COUNT(*) FROM parent"); n != "3" {
			t.Fatalf("%s→%s: parent has %s rows", src.name, dst.name, n)
		}
		if n := q("SELECT COUNT(*) FROM a_child"); n != "3" {
			t.Fatalf("%s→%s: a_child has %s rows", src.name, dst.name, n)
		}
		if v := q("SELECT name FROM parent WHERE id = 1"); v != "ก้อน" {
			t.Errorf("%s→%s: name = %q", src.name, dst.name, v)
		}
		if v := q("SELECT active FROM parent WHERE id = 1"); !truthy[strings.ToLower(v)] {
			t.Errorf("%s→%s: active = %q", src.name, dst.name, v)
		}
		if v := q("SELECT active FROM parent WHERE id = 2"); truthy[strings.ToLower(v)] {
			t.Errorf("%s→%s: active(2) = %q", src.name, dst.name, v)
		}
		if v := q("SELECT price FROM parent WHERE id = 1"); !strings.HasPrefix(v, "12.5") {
			t.Errorf("%s→%s: price = %q", src.name, dst.name, v)
		}
		if v := q("SELECT created FROM parent WHERE id = 1"); !strings.HasPrefix(strings.Replace(v, "T", " ", 1), "2024-01-02 03:04:05") {
			t.Errorf("%s→%s: created = %q", src.name, dst.name, v)
		}
		if v := q("SELECT note FROM parent WHERE id = 2"); v != "it's" {
			t.Errorf("%s→%s: note = %q", src.name, dst.name, v)
		}
		if v := q("SELECT data FROM parent WHERE id = 2"); v != "<null>" {
			t.Errorf("%s→%s: data(2) = %q", src.name, dst.name, v)
		}
		blen := map[db.Driver]string{db.MySQL: "LENGTH(data)", db.Postgres: "octet_length(data)", db.SQLite: "length(data)", db.MSSQL: "DATALENGTH(data)"}[dst.driver]
		if v := q("SELECT " + blen + " FROM parent WHERE id = 1"); v != "3" {
			t.Errorf("%s→%s: data(1) length = %q", src.name, dst.name, v)
		}
		if v := q("SELECT " + blen + " FROM parent WHERE id = 3"); v != "1600000" {
			t.Errorf("%s→%s: big blob length = %q", src.name, dst.name, v)
		}
		// Keys keep numbering after the copied rows.
		run(t, dst.conn, dst.db, "INSERT INTO parent (name, active) VALUES ('new', '1')")
		if v := q("SELECT id FROM parent WHERE name = 'new'"); v != "4" {
			t.Errorf("%s→%s: next id = %q", src.name, dst.name, v)
		}
		// The foreign key came along.
		l, _ := a.open(dst.conn)
		if _, err := db.Query(ctx, l.ex, dst.db, "INSERT INTO a_child (parent_id, label) VALUES (999, 'x')"); err == nil {
			t.Errorf("%s→%s: foreign key missing", src.name, dst.name)
		}
		if src.driver == dst.driver {
			if v := q("SELECT COUNT(*) FROM v_parent"); v != "4" {
				t.Errorf("%s→%s: view rows = %q", src.name, dst.name, v)
			}
		}
	}

	// Reading through the tunnel: big binaries must arrive whole.
	tunSources := []end{{"mysql-via-tunnel", myT, "dbx_xf_src", db.MySQL}, {"pg-via-tunnel", pgT, "dbx_xf_src", db.Postgres}}
	for i, s := range tunSources {
		d := end{"sqlite", add(fmt.Sprintf("sq-tun-%d", i), db.ConnConfig{Driver: db.SQLite, Path: newFile(fmt.Sprintf("tunsrc-%d.sqlite", i))}, db.Secrets{}), "main", db.SQLite}
		t.Run(s.name+"→sqlite", func(t *testing.T) {
			transfer(t, TransferReq{SrcConn: s.conn, SrcDB: s.db, DstConn: d.conn, DstDB: d.db, Structure: true, Data: true, Existing: "drop", StopOnError: true})
			check(t, s, d)
		})
	}

	for _, s := range sources {
		dsts := []end{
			{"mysql", my, "dbx_xf_from_" + s.name, db.MySQL},
			{"pg", pg, "dbx_xf_from_" + s.name, db.Postgres},
			{"sqlite", add("sq-"+s.name, db.ConnConfig{Driver: db.SQLite, Path: newFile("from-" + s.name + ".sqlite")}, db.Secrets{}), "main", db.SQLite},
			{"mysql-tunnel", myT, "dbx_xf_tun_" + s.name, db.MySQL},
			{"pg-tunnel", pgT, "dbx_xf_tun_" + s.name, db.Postgres},
			{"sqlite-tunnel", add("sqt-"+s.name, db.ConnConfig{Driver: db.SQLite, Via: db.ViaHTTP, Path: newFile("tun-" + s.name + ".sqlite"), HTTP: db.HTTPConfig{URL: url}}, db.Secrets{TunnelKey: key}), "main", db.SQLite},
		}
		if ms != "" {
			dsts = append(dsts, end{"mssql", ms, "dbx_xf_from_" + s.name, db.MSSQL})
		}
		if msT != "" {
			dsts = append(dsts, end{"mssql-tunnel", msT, "dbx_xf_tun_" + s.name, db.MSSQL})
		}
		for _, d := range dsts {
			t.Run(s.name+"→"+d.name, func(t *testing.T) {
				create := d.driver != db.SQLite
				transfer(t, TransferReq{SrcConn: s.conn, SrcDB: s.db, DstConn: d.conn, DstDB: d.db, CreateDB: create, Structure: true, Data: true, Existing: "drop", StopOnError: true})
				check(t, s, d)
				// Again over the copy: drop and recreate everything.
				transfer(t, TransferReq{SrcConn: s.conn, SrcDB: s.db, DstConn: d.conn, DstDB: d.db, Structure: true, Data: true, Existing: "drop", StopOnError: true})
				if v := query(t, d.conn, d.db, "SELECT COUNT(*) FROM parent"); v != "3" {
					t.Errorf("after recreate: %s rows", v)
				}
				// Data only into the existing tables, emptied first.
				run(t, d.conn, d.db, "INSERT INTO parent (name, active) VALUES ('extra', '1')")
				transfer(t, TransferReq{SrcConn: s.conn, SrcDB: s.db, DstConn: d.conn, DstDB: d.db, Data: true, Existing: "empty", StopOnError: true})
				if v := query(t, d.conn, d.db, "SELECT COUNT(*) FROM parent"); v != "3" {
					t.Errorf("after empty+copy: %s rows", v)
				}
			})
		}
	}

	// Backup and restore: a dump of each source loads into an empty database
	// of the same engine and holds the same rows, view and next id.
	for _, s := range sources {
		t.Run("dump→restore "+s.name, func(t *testing.T) {
			path := filepath.Join(dir, "dump-"+s.name+".sql")
			id, err := a.StartDump(DumpReq{Conn: s.conn, DB: s.db, Structure: true, Data: true, Path: path})
			if err != nil {
				t.Fatal(err)
			}
			waitJob(t, a, id)
			d := end{s.name, s.conn, "dbx_xf_restore", s.driver}
			switch s.driver {
			case db.SQLite:
				d.conn = add("sq-restore", db.ConnConfig{Driver: db.SQLite, Path: newFile("restore.sqlite")}, db.Secrets{})
				d.db = "main"
			case db.MSSQL:
				run(t, s.conn, "", "IF DB_ID(N'dbx_xf_restore') IS NOT NULL BEGIN ALTER DATABASE [dbx_xf_restore] SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE [dbx_xf_restore] END", "CREATE DATABASE dbx_xf_restore")
			default:
				run(t, s.conn, "", "DROP DATABASE IF EXISTS dbx_xf_restore", "CREATE DATABASE dbx_xf_restore")
			}
			id, err = a.StartImport(ImportReq{Conn: d.conn, DB: d.db, Path: path, Format: "sql", StopOnError: true})
			if err != nil {
				t.Fatal(err)
			}
			waitJob(t, a, id)
			check(t, s, d)
		})
	}

	// A tunnel pinned to one database (the default since protocol v2): the
	// copy goes into that database, and any other one is refused up front.
	pinned, err := tunnel.Build(tunnel.Options{Writable: true, Key: key, Target: tunnel.Target{Driver: "mysql", Host: mh, Port: mp, User: "dbx", Database: "dbx_xf_pinned"}})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(www, "pinned.php"), []byte(pinned), 0o644)
	run(t, my, "", "CREATE DATABASE dbx_xf_pinned CHARACTER SET utf8mb4")
	myP := add("my-pinned", db.ConnConfig{Driver: db.MySQL, Via: db.ViaHTTP, Host: mh, Port: mp, User: "dbx", Database: "dbx_xf_pinned", HTTP: db.HTTPConfig{URL: "http://" + addr + "/pinned.php"}}, db.Secrets{Password: "dbx", TunnelKey: key})
	t.Run("sqlite→mysql-pinned-tunnel", func(t *testing.T) {
		if dbs, err := a.Databases(myP); err != nil || len(dbs) != 1 || dbs[0] != "dbx_xf_pinned" {
			t.Fatalf("pinned databases = %v, %v", dbs, err)
		}
		d := end{"mysql-pinned", myP, "dbx_xf_pinned", db.MySQL}
		transfer(t, TransferReq{SrcConn: sq, SrcDB: "main", DstConn: d.conn, DstDB: d.db, Structure: true, Data: true, Existing: "drop", StopOnError: true})
		check(t, sources[2], d)
		for _, bad := range []TransferReq{
			{SrcConn: sq, SrcDB: "main", DstConn: myP, DstDB: "dbx_xf_other", CreateDB: true, Structure: true, Data: true},
			{SrcConn: sq, SrcDB: "main", DstConn: myP, DstDB: "dbx_xf_src", Structure: true, Data: true},
			{SrcConn: myP, SrcDB: "dbx_xf_src", DstConn: sq, DstDB: "main", Structure: true, Data: true},
		} {
			if _, err := a.PlanTransfer(bad); err == nil || !strings.Contains(err.Error(), "dbx_xf_pinned") {
				t.Errorf("%s/%s → %s/%s: want a pinned-database error, got %v", bad.SrcConn, bad.SrcDB, bad.DstConn, bad.DstDB, err)
			}
		}
	})
}

func waitJob(t *testing.T, a *App, id string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		j, err := a.Job(id)
		if err != nil {
			t.Fatal(err)
		}
		if j.State != "running" {
			if j.State != "done" || len(j.Errors) > 0 {
				t.Fatalf("%s: %s %s %v", j.Title, j.State, j.Message, j.Errors)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("job did not finish")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
