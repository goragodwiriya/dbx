package db

import (
	"strings"
	"testing"
)

func TestSplitBasics(t *testing.T) {
	cases := []struct {
		d    Driver
		src  string
		want []string
	}{
		{MySQL, "SELECT 1; SELECT 2", []string{"SELECT 1", "SELECT 2"}},
		{MySQL, "SELECT 'a;b'; SELECT \"c;d\"", []string{"SELECT 'a;b'", "SELECT \"c;d\""}},
		{MySQL, "SELECT 'it\\'s;'; SELECT 2", []string{"SELECT 'it\\'s;'", "SELECT 2"}},
		{MySQL, "-- c;\nSELECT 1; # x;\nSELECT 2;", []string{"SELECT 1", "SELECT 2"}},
		{MySQL, "SELECT 1--1;", []string{"SELECT 1--1"}},
		{MySQL, "/*!40101 SET NAMES utf8 */;\nSELECT 1;", []string{"/*!40101 SET NAMES utf8 */", "SELECT 1"}},
		{MySQL, "DELIMITER ;;\nCREATE PROCEDURE p() BEGIN SELECT 1; SELECT 2; END;;\nDELIMITER ;\nCALL p();", []string{"CREATE PROCEDURE p() BEGIN SELECT 1; SELECT 2; END", "CALL p()"}},
		{MySQL, "SELECT `a;b` FROM t", []string{"SELECT `a;b` FROM t"}},
		{Postgres, "CREATE FUNCTION f() RETURNS int AS $$ SELECT 1; $$ LANGUAGE sql; SELECT 2", []string{"CREATE FUNCTION f() RETURNS int AS $$ SELECT 1; $$ LANGUAGE sql", "SELECT 2"}},
		{Postgres, "SELECT $tag$a;b$tag$; SELECT $1", []string{"SELECT $tag$a;b$tag$", "SELECT $1"}},
		{Postgres, "SELECT E'x\\';y'; SELECT 'a\\'; SELECT 3", []string{"SELECT E'x\\';y'", "SELECT 'a\\'", "SELECT 3"}},
		{Postgres, "/* a /* nested; */ still; */ SELECT 1;", []string{"SELECT 1"}},
		{SQLite, "SELECT [a;b] FROM t; SELECT 2", []string{"SELECT [a;b] FROM t", "SELECT 2"}},
		{SQLite, "  ;; \n -- only comment\n", nil},
		{MySQL, "SELECT 'ไทย;' ; SELECT 2", []string{"SELECT 'ไทย;'", "SELECT 2"}},
	}
	for _, c := range cases {
		got := Split(c.src, c.d)
		var texts []string
		for _, p := range got {
			texts = append(texts, p.SQL)
			if c.src[p.Start:p.End] != p.SQL {
				t.Errorf("offsets wrong for %q", p.SQL)
			}
		}
		if strings.Join(texts, "|") != strings.Join(c.want, "|") {
			t.Errorf("%s %q\n got  %q\n want %q", c.d, c.src, texts, c.want)
		}
	}
}

func TestClassify(t *testing.T) {
	if !ReturnsRows("  -- x\n select 1", MySQL) || ReturnsRows("UPDATE t SET a=1", MySQL) {
		t.Error("ReturnsRows")
	}
	if !ReturnsRows("INSERT INTO t VALUES (1) RETURNING id", Postgres) {
		t.Error("RETURNING")
	}
	if Danger("DELETE FROM t", MySQL) != "nowhere" || Danger("DELETE FROM t WHERE id IN (SELECT id FROM x)", MySQL) != "write" {
		t.Error("danger delete")
	}
	if Danger("UPDATE t SET a = (SELECT 1 FROM x WHERE y)", MySQL) != "nowhere" {
		t.Error("WHERE inside a subquery must not count")
	}
	if Danger("DROP TABLE t", MySQL) != "drop" || Danger("SELECT 1", MySQL) != "" {
		t.Error("danger drop/select")
	}
	if IsReadOnly("SELECT * INTO OUTFILE '/tmp/x' FROM t", MySQL) || !IsReadOnly("SHOW TABLES", MySQL) || IsReadOnly("PRAGMA foreign_keys = OFF", SQLite) {
		t.Error("IsReadOnly")
	}
}

func TestAppendLimit(t *testing.T) {
	s, ok := AppendLimit("SELECT * FROM t -- trailing", MySQL, 1001, 0)
	if !ok || s != "SELECT * FROM t -- trailing\nLIMIT 1001" {
		t.Errorf("got %q", s)
	}
	for _, q := range []string{"SELECT * FROM t LIMIT 5", "SELECT * FROM t FOR UPDATE", "UPDATE t SET a=1", "SELECT * FROM t OFFSET 3"} {
		if _, ok := AppendLimit(q, Postgres, 10, 0); ok {
			t.Errorf("should not touch %q", q)
		}
	}
	if s, ok := AppendLimit("SELECT * FROM (SELECT * FROM t LIMIT 3) x", MySQL, 10, 20); !ok || !strings.HasSuffix(s, "LIMIT 10 OFFSET 20") {
		t.Errorf("sub-query LIMIT must not block: %q", s)
	}
}

func TestRebindAndOffsets(t *testing.T) {
	if got := RebindDollar("SELECT ? , '?', \"?\", $$?$$, ?"); got != "SELECT $1 , '?', \"?\", $$?$$, $2" {
		t.Errorf("rebind %q", got)
	}
	s := "ก ข 😀 x"
	for _, b := range []int{0, 3, 4, 7, 8, 12, 13, 14} {
		if UTF16ToByte(s, ByteToUTF16(s, b)) != b {
			t.Errorf("round trip %d", b)
		}
	}
}

func TestNormalizeDefault(t *testing.T) {
	for in, want := range map[string]string{
		"abc": "'abc'", "'abc'": "'abc'", "0": "0", "-1.5": "-1.5", "NULL": "NULL", "current_timestamp()": "current_timestamp()",
		"CURRENT_TIMESTAMP": "CURRENT_TIMESTAMP", "nextval('s'::regclass)": "nextval('s'::regclass)", "(1+2)": "(1+2)", "it's": "'it''s'",
	} {
		if got := normalizeDefault(in, stdLit); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}
