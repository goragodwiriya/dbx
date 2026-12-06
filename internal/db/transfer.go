package db

import (
	"encoding/base64"
	"fmt"
	"hash/fnv"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Moving a table to another engine: column types, defaults, keys, indexes
// and foreign keys are rewritten for the target, and the few values that
// read differently there (booleans, time zones, zero dates, bit fields,
// money) get a converter.

// Converted is a source table rewritten for another engine.
type Converted struct {
	Design TableDesign
	FKs    []FKInfo                 // added after the data (MySQL, PostgreSQL) or inline (SQLite)
	Conv   map[string]func(any) any // by lower-case column name; nil entry = keep the value
	Notes  []string
}

// generic is an engine-neutral column type.
type generic struct {
	kind string // bool int16 int32 int64 decimal float32 float64 char varchar text blob date time timestamp timestamptz json uuid
	n    int    // length or precision; 0 = none
	s    int    // scale
	conv string // value converter: bool bits tz timetz zerodate money
}

type sqlType struct {
	base     string
	args     []string
	unsigned bool
	array    bool
}

func parseType(s string) sqlType {
	t := strings.ToLower(strings.TrimSpace(s))
	var out sqlType
	if strings.HasSuffix(t, "[]") {
		out.array = true
		t = strings.TrimSpace(strings.TrimSuffix(t, "[]"))
	}
	if i := strings.Index(t, "("); i >= 0 {
		if j := strings.LastIndex(t, ")"); j > i {
			for _, a := range splitArgs(t[i+1 : j]) {
				out.args = append(out.args, strings.TrimSpace(a))
			}
			t = t[:i] + " " + t[j+1:]
		}
	}
	words := strings.Fields(t)
	kept := words[:0]
	for _, w := range words {
		switch w {
		case "unsigned":
			out.unsigned = true
		case "zerofill", "signed":
		default:
			kept = append(kept, w)
		}
	}
	out.base = strings.Join(kept, " ")
	return out
}

// splitArgs splits "1,2" or "'a','b,c'" at commas outside quotes.
func splitArgs(s string) []string {
	var out []string
	var b strings.Builder
	inQ := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'' && inQ && i+1 < len(s) && s[i+1] == '\'':
			b.WriteString("''")
			i++
		case c == '\'':
			inQ = !inQ
			b.WriteByte(c)
		case c == ',' && !inQ:
			out = append(out, b.String())
			b.Reset()
		default:
			b.WriteByte(c)
		}
	}
	return append(out, b.String())
}

func unquoteLit(a string) string {
	a = strings.TrimSpace(a)
	if len(a) >= 2 && a[0] == '\'' && a[len(a)-1] == '\'' {
		a = strings.ReplaceAll(a[1:len(a)-1], "''", "'")
	}
	return a
}

func unquoteIdent(c string) string {
	if len(c) >= 2 && c[0] == '"' && c[len(c)-1] == '"' {
		return strings.ReplaceAll(c[1:len(c)-1], `""`, `"`)
	}
	return c
}

func (t sqlType) arg(i int) int {
	if i < len(t.args) {
		n, _ := strconv.Atoi(t.args[i])
		return n
	}
	return 0
}

func toGeneric(from Driver, typ string) generic {
	t := parseType(typ)
	if t.array {
		return generic{kind: "text"}
	}
	switch from {
	case MySQL:
		return mysqlGeneric(t)
	case Postgres:
		return pgGeneric(t)
	case MSSQL:
		return mssqlGeneric(t)
	}
	return sqliteGeneric(t)
}

func mssqlGeneric(t sqlType) generic {
	n := t.arg(0)
	if len(t.args) > 0 && t.args[0] == "max" {
		n = 0
	}
	switch t.base {
	case "bit":
		return generic{kind: "bool", conv: "bool"}
	case "tinyint", "smallint":
		return generic{kind: "int16"}
	case "int":
		return generic{kind: "int32"}
	case "bigint":
		return generic{kind: "int64"}
	case "decimal", "numeric":
		p := t.arg(0)
		if p == 0 {
			p = 18
		}
		return generic{kind: "decimal", n: p, s: t.arg(1)}
	case "money":
		return generic{kind: "decimal", n: 19, s: 4}
	case "smallmoney":
		return generic{kind: "decimal", n: 10, s: 4}
	case "real":
		return generic{kind: "float32"}
	case "float":
		if p := t.arg(0); p > 0 && p <= 24 {
			return generic{kind: "float32"}
		}
		return generic{kind: "float64"}
	case "char", "nchar":
		return generic{kind: "char", n: max(n, 1)}
	case "varchar", "nvarchar":
		if n > 0 {
			return generic{kind: "varchar", n: n}
		}
		return generic{kind: "text"}
	case "sysname":
		return generic{kind: "varchar", n: 128}
	case "text", "ntext", "xml", "sql_variant", "hierarchyid":
		return generic{kind: "text"}
	case "binary", "varbinary", "image", "timestamp", "rowversion", "geography", "geometry":
		return generic{kind: "blob"}
	case "date":
		return generic{kind: "date"}
	case "time":
		return generic{kind: "time", n: min(t.arg(0), 6)}
	case "datetime":
		return generic{kind: "timestamp", n: 3}
	case "smalldatetime":
		return generic{kind: "timestamp"}
	case "datetime2":
		if len(t.args) == 0 {
			return generic{kind: "timestamp", n: 6}
		}
		return generic{kind: "timestamp", n: min(t.arg(0), 6)}
	case "datetimeoffset":
		if len(t.args) == 0 {
			return generic{kind: "timestamptz", n: 6, conv: "tz"}
		}
		return generic{kind: "timestamptz", n: min(t.arg(0), 6), conv: "tz"}
	case "uniqueidentifier":
		return generic{kind: "uuid"}
	}
	return generic{kind: "text"}
}

func mysqlGeneric(t sqlType) generic {
	switch t.base {
	case "tinyint", "bool", "boolean":
		return generic{kind: "int16"}
	case "smallint":
		if t.unsigned {
			return generic{kind: "int32"}
		}
		return generic{kind: "int16"}
	case "mediumint":
		return generic{kind: "int32"}
	case "int", "integer":
		if t.unsigned {
			return generic{kind: "int64"}
		}
		return generic{kind: "int32"}
	case "bigint", "serial":
		if t.unsigned {
			return generic{kind: "decimal", n: 20}
		}
		return generic{kind: "int64"}
	case "decimal", "numeric", "dec", "fixed":
		p, s := t.arg(0), t.arg(1)
		if p == 0 {
			p = 10
		}
		return generic{kind: "decimal", n: p, s: s}
	case "float":
		return generic{kind: "float32"}
	case "double", "double precision", "real":
		return generic{kind: "float64"}
	case "bit":
		if n := t.arg(0); n <= 1 {
			return generic{kind: "bool", conv: "bits"}
		}
		return generic{kind: "int64", conv: "bits"}
	case "char":
		return generic{kind: "char", n: max(t.arg(0), 1)}
	case "varchar":
		return generic{kind: "varchar", n: t.arg(0)}
	case "enum":
		n := 1
		for _, a := range t.args {
			n = max(n, len(unquoteLit(a)))
		}
		return generic{kind: "varchar", n: n}
	case "set":
		n := 0
		for _, a := range t.args {
			n += len(unquoteLit(a)) + 1
		}
		return generic{kind: "varchar", n: max(n, 1)}
	case "tinytext", "text", "mediumtext", "longtext", "long", "long varchar":
		return generic{kind: "text"}
	case "binary", "varbinary", "tinyblob", "blob", "mediumblob", "longblob", "geometry", "point", "linestring", "polygon",
		"multipoint", "multilinestring", "multipolygon", "geometrycollection":
		return generic{kind: "blob"}
	case "date":
		return generic{kind: "date", conv: "zerodate"}
	case "datetime", "timestamp":
		return generic{kind: "timestamp", n: t.arg(0), conv: "zerodate"}
	case "time":
		return generic{kind: "time", n: t.arg(0)}
	case "year":
		return generic{kind: "int16"}
	case "json":
		return generic{kind: "json"}
	case "uuid":
		return generic{kind: "uuid"}
	case "inet4", "inet6":
		return generic{kind: "varchar", n: 45}
	}
	return generic{kind: "text"}
}

func pgGeneric(t sqlType) generic {
	switch t.base {
	case "boolean", "bool":
		return generic{kind: "bool", conv: "bool"}
	case "smallint", "int2", "smallserial", "serial2":
		return generic{kind: "int16"}
	case "integer", "int", "int4", "serial", "serial4":
		return generic{kind: "int32"}
	case "bigint", "int8", "bigserial", "serial8", "oid":
		return generic{kind: "int64"}
	case "numeric", "decimal":
		return generic{kind: "decimal", n: t.arg(0), s: t.arg(1)}
	case "money":
		return generic{kind: "decimal", n: 19, s: 2, conv: "money"}
	case "real", "float4":
		return generic{kind: "float32"}
	case "double precision", "float8", "float":
		return generic{kind: "float64"}
	case "character varying", "varchar":
		if n := t.arg(0); n > 0 {
			return generic{kind: "varchar", n: n}
		}
		return generic{kind: "text"}
	case "character", "char":
		return generic{kind: "char", n: max(t.arg(0), 1)}
	case "bpchar":
		if n := t.arg(0); n > 0 {
			return generic{kind: "char", n: n}
		}
		return generic{kind: "text"}
	case "name":
		return generic{kind: "varchar", n: 63}
	case "bytea":
		return generic{kind: "blob"}
	case "date":
		return generic{kind: "date"}
	case "time", "time without time zone":
		return generic{kind: "time", n: t.arg(0)}
	case "time with time zone", "timetz":
		return generic{kind: "time", n: t.arg(0), conv: "timetz"}
	case "timestamp", "timestamp without time zone":
		return generic{kind: "timestamp", n: t.arg(0)}
	case "timestamp with time zone", "timestamptz":
		return generic{kind: "timestamptz", n: t.arg(0), conv: "tz"}
	case "json", "jsonb":
		return generic{kind: "json"}
	case "uuid":
		return generic{kind: "uuid"}
	case "inet", "cidr", "macaddr", "macaddr8":
		return generic{kind: "varchar", n: 64}
	}
	return generic{kind: "text"}
}

// sqliteGeneric follows SQLite's own affinity rules, after a few common names.
func sqliteGeneric(t sqlType) generic {
	b := t.base
	switch b {
	case "bool", "boolean":
		return generic{kind: "bool"}
	case "date":
		return generic{kind: "date"}
	case "datetime", "timestamp":
		return generic{kind: "timestamp"}
	case "time":
		return generic{kind: "time"}
	case "json":
		return generic{kind: "json"}
	case "uuid":
		return generic{kind: "uuid"}
	case "decimal", "numeric":
		if p := t.arg(0); p > 0 {
			return generic{kind: "decimal", n: p, s: t.arg(1)}
		}
		return generic{kind: "decimal"}
	case "":
		return generic{kind: "text"}
	}
	switch {
	case strings.Contains(b, "int"):
		return generic{kind: "int64"}
	case strings.Contains(b, "char") || strings.Contains(b, "clob") || strings.Contains(b, "text"):
		if n := t.arg(0); n > 0 && strings.Contains(b, "char") {
			if strings.Contains(b, "var") {
				return generic{kind: "varchar", n: n}
			}
			return generic{kind: "char", n: n}
		}
		return generic{kind: "text"}
	case strings.Contains(b, "blob"):
		return generic{kind: "blob"}
	case strings.Contains(b, "real") || strings.Contains(b, "floa") || strings.Contains(b, "doub"):
		return generic{kind: "float64"}
	}
	return generic{kind: "text"}
}

// render writes a generic type in the target's syntax. indexed columns get a
// bounded type on MySQL, which cannot index TEXT/BLOB without a prefix.
func (g generic) render(to Driver, indexed bool) string {
	switch to {
	case MySQL:
		switch g.kind {
		case "bool":
			return "tinyint(1)"
		case "int16":
			return "smallint"
		case "int32":
			return "int"
		case "int64":
			return "bigint"
		case "decimal":
			if g.n == 0 {
				return "decimal(65,30)"
			}
			return fmt.Sprintf("decimal(%d,%d)", min(g.n, 65), min(g.s, 30))
		case "float32":
			return "float"
		case "float64":
			return "double"
		case "char":
			if g.n <= 255 {
				return fmt.Sprintf("char(%d)", g.n)
			}
			return mysqlVarchar(g.n, indexed)
		case "varchar":
			return mysqlVarchar(g.n, indexed)
		case "blob":
			if indexed {
				return "varbinary(255)"
			}
			return "longblob"
		case "date":
			return "date"
		case "time":
			return "time" + frac(g.n)
		case "timestamp", "timestamptz":
			return "datetime" + frac(g.n)
		case "json":
			if indexed {
				return "varchar(255)"
			}
			return "json"
		case "uuid":
			return "char(36)"
		}
		if indexed {
			return "varchar(255)"
		}
		return "longtext"
	case Postgres:
		switch g.kind {
		case "bool":
			return "boolean"
		case "int16":
			return "smallint"
		case "int32":
			return "integer"
		case "int64":
			return "bigint"
		case "decimal":
			if g.n == 0 {
				return "numeric"
			}
			return fmt.Sprintf("numeric(%d,%d)", min(g.n, 1000), g.s)
		case "float32":
			return "real"
		case "float64":
			return "double precision"
		case "char":
			return fmt.Sprintf("character(%d)", g.n)
		case "varchar":
			if g.n <= 0 {
				return "text"
			}
			return fmt.Sprintf("character varying(%d)", g.n)
		case "blob":
			return "bytea"
		case "date":
			return "date"
		case "time":
			return "time" + frac(g.n) + " without time zone"
		case "timestamp":
			return "timestamp" + frac(g.n) + " without time zone"
		case "timestamptz":
			return "timestamp" + frac(g.n) + " with time zone"
		case "json":
			return "jsonb"
		case "uuid":
			return "uuid"
		}
		return "text"
	case MSSQL:
		switch g.kind {
		case "bool":
			return "bit"
		case "int16":
			return "smallint"
		case "int32":
			return "int"
		case "int64":
			return "bigint"
		case "decimal":
			if g.n == 0 {
				return "decimal(38,10)"
			}
			return fmt.Sprintf("decimal(%d,%d)", min(g.n, 38), min(g.s, min(g.n, 38)))
		case "float32":
			return "real"
		case "float64":
			return "float"
		case "char":
			if g.n <= 4000 {
				return fmt.Sprintf("nchar(%d)", g.n)
			}
		case "varchar":
			switch {
			case indexed && (g.n <= 0 || g.n > 450):
				return "nvarchar(450)" // an index key holds at most 900 bytes
			case g.n > 0 && g.n <= 4000:
				return fmt.Sprintf("nvarchar(%d)", g.n)
			}
		case "blob":
			if indexed {
				return "varbinary(900)"
			}
			return "varbinary(max)"
		case "date":
			return "date"
		case "time":
			return "time" + frac(g.n)
		case "timestamp":
			return "datetime2" + frac(g.n)
		case "timestamptz":
			return "datetimeoffset" + frac(g.n)
		case "uuid":
			return "uniqueidentifier"
		}
		if indexed {
			return "nvarchar(450)"
		}
		return "nvarchar(max)"
	}
	switch g.kind {
	case "bool":
		return "BOOLEAN"
	case "int16", "int32", "int64":
		return "INTEGER"
	case "decimal":
		if g.n == 0 {
			return "NUMERIC"
		}
		return fmt.Sprintf("DECIMAL(%d,%d)", g.n, g.s)
	case "float32", "float64":
		return "REAL"
	case "char":
		return fmt.Sprintf("CHAR(%d)", g.n)
	case "varchar":
		if g.n <= 0 {
			return "TEXT"
		}
		return fmt.Sprintf("VARCHAR(%d)", g.n)
	case "blob":
		return "BLOB"
	case "date":
		return "DATE"
	case "time":
		return "TIME"
	case "timestamp", "timestamptz":
		return "DATETIME"
	}
	return "TEXT"
}

func mysqlVarchar(n int, indexed bool) string {
	switch {
	case n <= 0 && indexed:
		return "varchar(255)"
	case n <= 0:
		return "longtext"
	case indexed && n > 768:
		return "varchar(768)"
	case n > 16383:
		return "longtext"
	}
	return fmt.Sprintf("varchar(%d)", n)
}

func frac(n int) string {
	if n > 0 {
		return fmt.Sprintf("(%d)", min(n, 6))
	}
	return ""
}

func (g generic) isInt() bool { return g.kind == "int16" || g.kind == "int32" || g.kind == "int64" }

// ---- defaults ----

var (
	reCastTail = regexp.MustCompile(`::[a-zA-Z_][a-zA-Z0-9_ ]*(\(\d+(,\s*\d+)?\))?(\[\])?$`)
	reNowFunc  = regexp.MustCompile(`(?i)^\(?\s*(current_timestamp(\(\d*\))?|now\(\)|localtimestamp(\(\d*\))?|transaction_timestamp\(\)|statement_timestamp\(\)|datetime\('now'(,\s*'localtime')?\)|getdate\(\)|sysdatetime\(\)|getutcdate\(\)|sysutcdatetime\(\)|sysdatetimeoffset\(\))\s*\)?$`)
	reToday    = regexp.MustCompile(`(?i)^\(?\s*(current_date|curdate\(\)|date\('now'(,\s*'localtime')?\))\s*\)?$`)
	reBitLit   = regexp.MustCompile(`(?i)^b'([01]+)'$`)
	reZeroDate = regexp.MustCompile(`^'?0000-00-00`)
)

// convDefault rewrites a column default for another engine; ok=false means
// the expression has no portable form and is left out.
func convDefault(def string, g generic, to Driver) (string, bool) {
	s := strings.TrimSpace(def)
	for {
		n := reCastTail.ReplaceAllString(s, "")
		if n == s {
			break
		}
		s = strings.TrimSpace(n)
	}
	s = unwrapParens(s) // SQL Server keeps defaults as ((0)) or (N'x')
	if (strings.HasPrefix(s, "N'") || strings.HasPrefix(s, "n'")) && strings.HasSuffix(s, "'") {
		s = s[1:]
	}
	lower := strings.ToLower(s)
	boolOut := func(v bool) string {
		if to == Postgres {
			return strconv.FormatBool(v)
		}
		if v {
			return "1"
		}
		return "0"
	}
	switch {
	case lower == "null":
		return "NULL", true
	case lower == "true" || lower == "false":
		if g.kind == "bool" || to != Postgres {
			return boolOut(lower == "true"), true
		}
		return "", false
	case reBitLit.MatchString(s):
		v, _ := strconv.ParseUint(reBitLit.FindStringSubmatch(s)[1], 2, 64)
		if g.kind == "bool" {
			return boolOut(v != 0), true
		}
		return strconv.FormatUint(v, 10), true
	case reNumber.MatchString(s):
		if g.kind == "bool" && to == Postgres {
			return boolOut(s != "0"), true
		}
		return s, true
	case reZeroDate.MatchString(s):
		return "", false
	case strings.HasPrefix(s, "'") && strings.HasSuffix(s, "'") && len(s) >= 2:
		inner := s[1 : len(s)-1]
		if g.kind == "bool" {
			switch strings.ToLower(inner) {
			case "1", "t", "true", "y", "yes":
				return boolOut(true), true
			case "0", "f", "false", "n", "no":
				return boolOut(false), true
			}
			return "", false
		}
		if to == MySQL && (g.kind == "text" || g.kind == "blob" || g.kind == "json") {
			return "", false // older MySQL refuses literal defaults on TEXT/BLOB/JSON
		}
		return s, true
	case reNowFunc.MatchString(s):
		switch g.kind {
		case "timestamp", "timestamptz":
			if to == MySQL {
				return "CURRENT_TIMESTAMP" + frac(g.n), true
			}
			return "CURRENT_TIMESTAMP", true
		case "date":
			if to == MSSQL {
				return "CAST(GETDATE() AS date)", true
			}
			if to != MySQL {
				return "CURRENT_DATE", true
			}
		}
		return "", false
	case reToday.MatchString(s):
		if g.kind == "date" && to == MSSQL {
			return "CAST(GETDATE() AS date)", true
		}
		if g.kind == "date" && to != MySQL {
			return "CURRENT_DATE", true
		}
		return "", false
	}
	return "", false
}

// ---- value converters ----

func cellBytes(v any) ([]byte, bool) {
	switch t := v.(type) {
	case string:
		return []byte(t), true
	case Bin:
		b, err := base64.StdEncoding.DecodeString(t.B)
		return b, err == nil
	}
	return nil, false
}

var tzLayouts = []string{
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999Z07",
	"2006-01-02T15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999-0700",
}

var reTZTail = regexp.MustCompile(`([+-]\d{2}(:?\d{2})?|Z)$`)

func converter(kind string, to Driver) func(any) any {
	switch kind {
	case "bool":
		if to == Postgres {
			return nil
		}
		return func(v any) any {
			switch strings.ToLower(Str(v)) {
			case "t", "true":
				return "1"
			case "f", "false":
				return "0"
			}
			return v
		}
	case "bits":
		return func(v any) any {
			b, ok := cellBytes(v)
			if !ok || v == nil {
				return v
			}
			if s, isStr := v.(string); isStr && reNumber.MatchString(s) && len(b) > 1 {
				return s // already a number (some drivers print bit fields as digits)
			}
			var n uint64
			for _, c := range b {
				n = n<<8 | uint64(c)
			}
			return strconv.FormatUint(n, 10)
		}
	case "tz":
		if to != MySQL && to != MSSQL {
			return nil
		}
		return func(v any) any {
			s, ok := v.(string)
			if !ok {
				return v
			}
			for _, l := range tzLayouts {
				if t, err := time.Parse(l, s); err == nil {
					if to == MSSQL {
						return t.Format("2006-01-02 15:04:05.999999-07:00") // datetimeoffset wants +07:00
					}
					return t.UTC().Format("2006-01-02 15:04:05.999999")
				}
			}
			return v
		}
	case "timetz":
		if to == Postgres {
			return nil
		}
		return func(v any) any {
			if s, ok := v.(string); ok {
				return reTZTail.ReplaceAllString(s, "")
			}
			return v
		}
	case "zerodate":
		if to != Postgres && to != MSSQL {
			return nil
		}
		return func(v any) any {
			s, ok := v.(string)
			if ok && (strings.HasPrefix(s, "0000-") || strings.Contains(s[:min(len(s), 10)], "-00")) {
				return nil
			}
			return v
		}
	case "money":
		return func(v any) any {
			s, ok := v.(string)
			if !ok {
				return v
			}
			neg := strings.Contains(s, "-") || strings.HasPrefix(s, "(")
			var b strings.Builder
			for _, r := range s {
				if r >= '0' && r <= '9' || r == '.' {
					b.WriteRune(r)
				}
			}
			if neg {
				return "-" + b.String()
			}
			return b.String()
		}
	}
	return nil
}

// ---- tables ----

func shortName(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	h := fnv.New32a()
	h.Write([]byte(s))
	suffix := fmt.Sprintf("_%08x", h.Sum32())
	return s[:limit-len(suffix)] + suffix
}

// nameLimit is the longest identifier each engine keeps.
func nameLimit(d Driver) int {
	switch d {
	case Postgres:
		return 63
	case MSSQL:
		return 128
	}
	return 64
}

// ConvertTable rewrites t (read from engine from) for engine to. schema is
// the PostgreSQL schema the table goes into. used collects index and
// constraint names so they stay unique across the whole transfer.
func ConvertTable(t *TableInfo, from, to Driver, schema string, used map[string]bool) *Converted {
	out := &Converted{Conv: map[string]func(any) any{}}
	d := TableDesign{Name: t.Name, Comment: t.Comment}
	if to == Postgres || to == MSSQL {
		d.Schema = schema
	}
	cols := map[string]bool{}
	for _, c := range t.Columns {
		cols[strings.ToLower(c.Name)] = true
	}
	unique := func(name string) string {
		name = shortName(name, nameLimit(to))
		base, i := name, 2
		for used[strings.ToLower(name)] {
			name = shortName(fmt.Sprintf("%s_%d", base, i), nameLimit(to))
			i++
		}
		used[strings.ToLower(name)] = true
		return name
	}

	// Indexes first: they decide which columns need a bounded type on MySQL.
	indexed := map[string]bool{}
	for _, c := range t.PK {
		indexed[strings.ToLower(c)] = true
	}
	var dropped []string
	for _, ix := range t.Indexes {
		if ix.Primary {
			continue
		}
		kind := strings.ToLower(ix.Kind)
		if kind != "" && kind != "btree" && kind != "hash" && kind != "clustered" && kind != "nonclustered" {
			dropped = append(dropped, ix.Name+" ("+ix.Kind+")")
			continue
		}
		ok := len(ix.Columns) > 0
		ixCols := make([]string, len(ix.Columns))
		for i, c := range ix.Columns {
			ixCols[i] = unquoteIdent(c)
			if !cols[strings.ToLower(ixCols[i])] {
				ok = false
			}
		}
		if !ok {
			dropped = append(dropped, ix.Name)
			continue
		}
		name := ix.Name
		lower := strings.ToLower(name)
		switch {
		case strings.HasPrefix(lower, "sqlite_autoindex"):
			name = t.Name + "_" + strings.Join(ixCols, "_") + "_key"
		case from == MySQL && !strings.HasPrefix(lower, strings.ToLower(t.Name)):
			name = t.Name + "_" + name // MySQL index names are per table; elsewhere they share one namespace
		}
		d.Indexes = append(d.Indexes, IndexDesign{IndexInfo: IndexInfo{Name: unique(name), Columns: ixCols, Unique: ix.Unique}})
		for _, c := range ixCols {
			indexed[strings.ToLower(c)] = true
		}
	}
	for _, f := range t.FKs {
		for _, c := range f.Columns {
			indexed[strings.ToLower(c)] = true
		}
	}
	if len(dropped) > 0 {
		out.Notes = append(out.Notes, t.Name+": ไม่ได้สร้างดัชนี "+strings.Join(dropped, ", ")+" (ชนิดดัชนีหรือนิพจน์ที่ปลายทางไม่รองรับ)")
	}

	autoUsed := false
	var lostDefaults, lostGenerated, lostExtra []string
	for _, c := range t.Columns {
		g := toGeneric(from, c.Type)
		key := strings.ToLower(c.Name)
		nc := ColumnInfo{Name: c.Name, Type: g.render(to, indexed[key]), Nullable: c.Nullable, Comment: c.Comment, PK: c.PK}
		auto := c.AutoIncrement
		if from == SQLite && len(t.PK) == 1 && c.PK && strings.EqualFold(strings.TrimSpace(c.Type), "integer") && !t.WithoutRow {
			auto = true // INTEGER PRIMARY KEY is the rowid and numbers itself
		}
		if auto && g.isInt() && !autoUsed {
			switch to {
			case MySQL:
				nc.AutoIncrement = indexed[key]
			case Postgres, MSSQL:
				nc.AutoIncrement = true
			case SQLite:
				nc.AutoIncrement = len(t.PK) == 1 && strings.EqualFold(t.PK[0], c.Name)
			}
			autoUsed = nc.AutoIncrement
		}
		if c.Generated != "" {
			lostGenerated = append(lostGenerated, c.Name)
			nc.Nullable = true
		}
		if from == MSSQL && (strings.EqualFold(c.Type, "timestamp") || strings.EqualFold(c.Type, "rowversion")) {
			// The server fills rowversion; elsewhere it is plain bytes.
			nc.Nullable = true
			lostExtra = append(lostExtra, c.Name+" (rowversion)")
		}
		if c.Extra != "" && !c.AutoIncrement {
			lostExtra = append(lostExtra, c.Name+" ("+c.Extra+")")
		}
		if c.Default != nil && !nc.AutoIncrement && c.Generated == "" {
			if v, ok := convDefault(*c.Default, g, to); ok {
				nc.Default = &v
			} else if !(c.AutoIncrement && strings.HasPrefix(*c.Default, "nextval(")) {
				lostDefaults = append(lostDefaults, c.Name+" = "+*c.Default)
			}
		}
		if f := converter(g.conv, to); f != nil {
			out.Conv[key] = f
		}
		d.Columns = append(d.Columns, ColumnDesign{ColumnInfo: nc})
	}
	if len(lostGenerated) > 0 {
		out.Notes = append(out.Notes, t.Name+": คอลัมน์คำนวณ "+strings.Join(lostGenerated, ", ")+" กลายเป็นคอลัมน์ธรรมดา (คัดลอกค่าที่คำนวณแล้วไปแทน)")
	}
	if len(lostDefaults) > 0 {
		out.Notes = append(out.Notes, t.Name+": ไม่ได้คัดลอกค่าเริ่มต้น "+strings.Join(lostDefaults, ", "))
	}
	if len(lostExtra) > 0 {
		out.Notes = append(out.Notes, t.Name+": ไม่ได้คัดลอก "+strings.Join(lostExtra, ", "))
	}
	checks := 0
	for _, k := range t.Checks {
		if k.Kind == "c" {
			checks++
		}
	}
	if checks > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("%s: ไม่ได้คัดลอกเงื่อนไข CHECK %d รายการ", t.Name, checks))
	}

	for _, f := range t.FKs {
		nf := f
		nf.Columns = append([]string{}, f.Columns...)
		nf.RefColumns = append([]string{}, f.RefColumns...)
		nf.RefSchema = ""
		if to == Postgres || to == MSSQL {
			nf.RefSchema = schema
		}
		if from == SQLite || nf.Name == "" {
			nf.Name = t.Name + "_" + strings.Join(f.Columns, "_") + "_fkey"
		}
		nf.Name = unique(nf.Name)
		nf.OnDelete, nf.OnUpdate = fkAction(f.OnDelete, to), fkAction(f.OnUpdate, to)
		out.FKs = append(out.FKs, nf)
	}
	out.Design = d
	return out
}

func fkAction(a string, to Driver) string {
	a = strings.ToUpper(strings.TrimSpace(a))
	if a == "SET DEFAULT" && to == MySQL {
		return "RESTRICT" // InnoDB has no SET DEFAULT
	}
	if a == "RESTRICT" && to == MSSQL {
		return "NO ACTION" // the same, under SQL Server's name
	}
	return a
}

// FKSQL writes ALTER TABLE … ADD CONSTRAINT for a foreign key (MySQL, PostgreSQL).
func FKSQL(d Dialect, schema, table string, f FKInfo) string {
	ref := d.Ref("", schema, table)
	s := "ALTER TABLE " + ref + " ADD CONSTRAINT " + d.Quote(f.Name) + " FOREIGN KEY (" + joinQuoted(d, f.Columns) + ") REFERENCES " +
		d.Ref("", f.RefSchema, f.RefTable) + " (" + joinQuoted(d, f.RefColumns) + ")"
	if f.OnDelete != "" && f.OnDelete != "NO ACTION" {
		s += " ON DELETE " + f.OnDelete
	}
	if f.OnUpdate != "" && f.OnUpdate != "NO ACTION" {
		s += " ON UPDATE " + f.OnUpdate
	}
	return s
}

// CreateConverted returns the statements that create a converted table, and
// the foreign keys to add once every table holds its data. fks is the subset
// of c.FKs whose target tables exist in the destination.
func CreateConverted(d Dialect, database string, c *Converted, fks []FKInfo) (create, after []string, err error) {
	if s, ok := d.(*sqliteDialect); ok {
		if err := validateDesign(c.Design); err != nil {
			return nil, nil, err
		}
		create = []string{s.createSQL(database, c.Design, fks, nil)}
		for _, ix := range c.Design.Indexes {
			create = append(create, s.indexSQL(database, c.Design.Name, ix.IndexInfo))
		}
		return create, nil, nil
	}
	p, err := d.CreateTable(database, c.Design)
	if err != nil {
		return nil, nil, err
	}
	for _, f := range fks {
		after = append(after, FKSQL(d, c.Design.Schema, c.Design.Name, f))
	}
	return p.Body, after, nil
}

// DumpSerial rewrites a PostgreSQL column whose default draws from a
// sequence as serial/bigserial, so the table can be created where that
// sequence does not exist yet.
func DumpSerial(c ColumnInfo) ColumnInfo {
	if c.Default == nil || !strings.HasPrefix(*c.Default, "nextval(") || c.Extra != "" {
		return c
	}
	switch strings.ToLower(strings.TrimSpace(c.Type)) {
	case "integer", "int", "int4":
		c.Type = "serial"
	case "bigint", "int8":
		c.Type = "bigserial"
	case "smallint", "int2":
		c.Type = "smallserial"
	default:
		return c
	}
	c.Default = nil
	return c
}
