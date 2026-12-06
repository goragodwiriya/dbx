package db

import (
	"reflect"
	"testing"
)

func TestSplitMSSQL(t *testing.T) {
	sqls := func(src string) []string {
		var out []string
		for _, p := range Split(src, MSSQL) {
			out = append(out, p.SQL)
		}
		return out
	}
	cases := []struct {
		src  string
		want []string
	}{
		// plain statements split at semicolons
		{"SELECT 1; SELECT 2;", []string{"SELECT 1", "SELECT 2"}},
		// GO ends a batch, with or without a count or comment; go inside text does not
		{"SELECT 'go'\nGO\nselect 2\n  go 2\nSELECT 3 -- go\ngo -- done\n", []string{"SELECT 'go'", "select 2", "SELECT 3"}},
		// @variables live for one batch: keep it whole
		{"DECLARE @n int = 2;\nSELECT @n;\nGO\nSELECT @@ROWCOUNT; SELECT 1;", []string{"DECLARE @n int = 2;\nSELECT @n", "SELECT @@ROWCOUNT", "SELECT 1"}},
		// routine bodies reach the server whole
		{"CREATE OR ALTER PROCEDURE p AS BEGIN SELECT 1; SELECT 2; END\nGO\nEXEC p;", []string{"CREATE OR ALTER PROCEDURE p AS BEGIN SELECT 1; SELECT 2; END", "EXEC p"}},
		{"IF OBJECT_ID('t') IS NULL CREATE TABLE t (a int); INSERT INTO t VALUES (1);", []string{"IF OBJECT_ID('t') IS NULL CREATE TABLE t (a int); INSERT INTO t VALUES (1)"}},
		// [bracketed] names may hold ; and ?
		{"SELECT [a;b?] FROM [x]; SELECT 2", []string{"SELECT [a;b?] FROM [x]", "SELECT 2"}},
	}
	for _, c := range cases {
		if got := sqls(c.src); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Split(%q)\n got %q\nwant %q", c.src, got, c.want)
		}
	}
}

func TestRebindAtAndNulls(t *testing.T) {
	q, args := RebindAt("SELECT ?, '?', [?], ? WHERE x = ?", []any{"a", nil, []byte{1}})
	if q != "SELECT @p1, '?', [?], NULL WHERE x = @p2" || len(args) != 2 {
		t.Fatalf("RebindAt = %q %v", q, args)
	}
	q, args = InlineNulls("INSERT INTO t VALUES (?, ?, ?)", []any{"a", nil, "c"})
	if q != "INSERT INTO t VALUES (?, NULL, ?)" || !reflect.DeepEqual(args, []any{"a", "c"}) {
		t.Fatalf("InlineNulls = %q %v", q, args)
	}
}

func TestMSSQLPagingAndValues(t *testing.T) {
	if s, ok := AppendLimit("SELECT * FROM t ORDER BY id", MSSQL, 10, 20); !ok || s != "SELECT * FROM t ORDER BY id\nOFFSET 20 ROWS FETCH NEXT 10 ROWS ONLY" {
		t.Fatalf("ordered: %q %v", s, ok)
	}
	for _, q := range []string{"SELECT * FROM t", "SELECT TOP 5 * FROM t ORDER BY id", "SELECT a FROM t UNION SELECT b FROM u ORDER BY 1"} {
		if _, ok := AppendLimit(q, MSSQL, 10, 0); ok {
			t.Errorf("%q should not be paged", q)
		}
	}
	if g := guidText([]byte{0x33, 0x22, 0x11, 0x00, 0x55, 0x44, 0x77, 0x66, 0x88, 0x99, 0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF}); g != "00112233-4455-6677-8899-AABBCCDDEEFF" {
		t.Fatalf("guid %s", g)
	}
	for in, want := range map[string]string{"((0))": "0", "(getdate())": "getdate()", "(N'x')": "N'x'", "('a)b')": "'a)b'", "((1)+(2))": "(1)+(2)"} {
		if got := unwrapParens(in); got != want {
			t.Errorf("unwrapParens(%q) = %q want %q", in, got, want)
		}
	}
	if s, _ := NormalizeCell(99999999.99, "FLOAT"); s != "99999999.99" {
		t.Fatalf("float text %v", s)
	}
}
