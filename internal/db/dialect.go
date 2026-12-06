package db

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// Object is one entry in the explorer tree.
type Object struct {
	Schema  string `json:"schema,omitempty"`
	Name    string `json:"name"`
	Kind    string `json:"kind"` // table | view | matview | procedure | function | trigger | sequence | event
	Ident   string `json:"ident,omitempty"`
	Args    string `json:"args,omitempty"`
	Table   string `json:"table,omitempty"` // owning table of a trigger
	Comment string `json:"comment,omitempty"`
}

type ColumnInfo struct {
	Name          string  `json:"name"`
	Type          string  `json:"type"`
	Nullable      bool    `json:"nullable"`
	Default       *string `json:"default"` // SQL expression; literals are quoted; nil = none
	AutoIncrement bool    `json:"autoIncrement"`
	Comment       string  `json:"comment"`
	Collation     string  `json:"collation,omitempty"`
	Extra         string  `json:"extra,omitempty"`     // e.g. MySQL "on update current_timestamp()"
	Generated     string  `json:"generated,omitempty"` // expression of a generated column
	Stored        bool    `json:"stored,omitempty"`
	PK            bool    `json:"pk"`
}

type IndexInfo struct {
	Name       string   `json:"name"`
	Columns    []string `json:"columns"`
	Lengths    []int    `json:"lengths,omitempty"` // MySQL prefix lengths, 0 = whole column
	Unique     bool     `json:"unique"`
	Primary    bool     `json:"primary"`
	Kind       string   `json:"kind,omitempty"` // BTREE, FULLTEXT, SPATIAL, gin …
	Def        string   `json:"def,omitempty"`
	Constraint string   `json:"constraint,omitempty"` // PostgreSQL constraint behind the index
}

type FKInfo struct {
	Name       string   `json:"name"`
	Columns    []string `json:"columns"`
	RefSchema  string   `json:"refSchema,omitempty"`
	RefTable   string   `json:"refTable"`
	RefColumns []string `json:"refColumns"`
	OnDelete   string   `json:"onDelete"`
	OnUpdate   string   `json:"onUpdate"`
}

type TableInfo struct {
	DB         string       `json:"db"`
	Schema     string       `json:"schema,omitempty"`
	Name       string       `json:"name"`
	Kind       string       `json:"kind"`
	Columns    []ColumnInfo `json:"columns"`
	Indexes    []IndexInfo  `json:"indexes"`
	FKs        []FKInfo     `json:"fks"`
	PK         []string     `json:"pk"`
	Engine     string       `json:"engine,omitempty"`
	Collation  string       `json:"collation,omitempty"`
	Comment    string       `json:"comment,omitempty"`
	Rows       int64        `json:"rows"` // approximate, -1 unknown
	Size       int64        `json:"size"` // bytes, -1 unknown
	AutoInc    int64        `json:"autoInc,omitempty"`
	WithoutRow bool         `json:"withoutRowid,omitempty"`
	Triggers   []string     `json:"triggers,omitempty"` // SQLite: trigger DDL, kept for rebuilds
	Checks     []Constraint `json:"constraints,omitempty"`
}

// Constraint is a named table constraint as the server prints it.
type Constraint struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	Def  string `json:"def"`
}

// RowIdent says how a row of a table is found again for UPDATE/DELETE.
type RowIdent struct {
	Kind    string   `json:"kind"` // pk | rowid | ctid | all | none
	Columns []string `json:"columns,omitempty"`
	Hidden  string   `json:"hidden,omitempty"` // alias of the hidden locator column
	Expr    string   `json:"-"`
	Reason  string   `json:"reason,omitempty"`
}

type Order struct {
	Col  string `json:"col"`
	Desc bool   `json:"desc"`
}

// Plan is a list of statements shown to the user before they run.
// Pre and Post run outside the transaction (SQLite pragmas), Post always runs.
type Plan struct {
	Pre  []string `json:"pre,omitempty"`
	Body []string `json:"body"`
	Post []string `json:"post,omitempty"`
	Tx   bool     `json:"tx"`
	Note string   `json:"note,omitempty"`
	// Secret marks a plan that holds a password: it stays out of the history.
	Secret bool `json:"secret,omitempty"`
	// Release names a database whose pooled connections must close before
	// the plan runs (rename, drop).
	Release string `json:"release,omitempty"`
}

func (p Plan) All() []string {
	out := append([]string{}, p.Pre...)
	if p.Tx && len(p.Body) > 0 {
		out = append(out, "BEGIN")
	}
	out = append(out, p.Body...)
	if p.Tx && len(p.Body) > 0 {
		out = append(out, "COMMIT")
	}
	return append(out, p.Post...)
}

type ColumnDesign struct {
	ColumnInfo
	OrigName string `json:"origName"` // "" = new column
}

type IndexDesign struct {
	IndexInfo
	OrigName string `json:"origName"`
}

type TableDesign struct {
	Name      string         `json:"name"`
	Schema    string         `json:"schema,omitempty"`
	Comment   string         `json:"comment"`
	Engine    string         `json:"engine,omitempty"`
	Collation string         `json:"collation,omitempty"`
	Columns   []ColumnDesign `json:"columns"`
	Indexes   []IndexDesign  `json:"indexes"` // not the primary key; that comes from Columns[].PK
}

type Charset struct {
	Name       string   `json:"name"`
	Default    string   `json:"default"`
	Collations []string `json:"collations"`
}

type DesignMeta struct {
	Types          []string  `json:"types"`
	Charsets       []Charset `json:"charsets,omitempty"`
	Engines        []string  `json:"engines,omitempty"`
	DefaultEngine  string    `json:"defaultEngine,omitempty"`
	DefaultCharset string    `json:"defaultCharset,omitempty"`
	CanReorder     bool      `json:"canReorder"`
}

// Dialect knows one engine's catalog and SQL. Every method that touches the
// server goes through an Executor, so it works the same over the tunnel.
type Dialect interface {
	Driver() Driver
	Quote(id string) string
	Lit(v any) string
	Ref(db, schema, name string) string
	Databases(ctx context.Context, ex Executor) ([]string, error)
	Objects(ctx context.Context, ex Executor, db string) ([]Object, error)
	TableInfo(ctx context.Context, ex Executor, db, schema, name string) (*TableInfo, error)
	DDL(ctx context.Context, ex Executor, db string, o Object) (string, error)
	Identity(t *TableInfo) RowIdent
	SelectPage(db string, t *TableInfo, id RowIdent, where string, order []Order, limit, offset int) string
	Count(db, schema, name, where string) string
	Meta(ctx context.Context, ex Executor) (*DesignMeta, error)
	Completion(ctx context.Context, ex Executor, db string) (map[string][]string, error)

	CreateDatabase(name, charset, collation string) Plan
	DropDatabase(name string) Plan
	DropObject(db string, o Object) Plan
	Truncate(db, schema, name string) Plan
	Rename(db string, o Object, newName string) Plan
	CopyTable(db string, t *TableInfo, newName string, withData bool) Plan
	AlterTable(db string, old *TableInfo, d TableDesign) (Plan, error)
	CreateTable(db string, d TableDesign) (Plan, error)

	ConnIDSQL() string
	CancelSQL(id string) string
	DumpHeader() []string
	DumpFooter() []string
	// DumpTable returns what recreates a table before its rows are loaded,
	// and what must wait until every table is loaded (foreign keys, triggers).
	DumpTable(ctx context.Context, ex Executor, db string, t *TableInfo) (create, after []string, err error)
}

// NewDialect returns the dialect for a driver; version is the server's
// version string (it tells MariaDB from MySQL).
func NewDialect(d Driver, version string) Dialect {
	switch d {
	case MySQL:
		return &mysqlDialect{maria: strings.Contains(strings.ToLower(version), "mariadb")}
	case Postgres:
		return &pgDialect{}
	case MSSQL:
		return &mssqlDialect{}
	default:
		return &sqliteDialect{}
	}
}

// VersionSQL is the query that reports a server's version.
func VersionSQL(d Driver) string {
	switch d {
	case SQLite:
		return "SELECT 'SQLite ' || sqlite_version()"
	case MSSQL:
		return "SELECT @@VERSION"
	default:
		return "SELECT VERSION()"
	}
}

// ---- helpers shared by dialects ----

func quoteWith(id string, q byte) string {
	s := string(q)
	return s + strings.ReplaceAll(id, s, s+s) + s
}

// stdLit writes an ANSI string literal (” doubles a quote).
func stdLit(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func binBytes(b Bin) []byte {
	out, _ := base64.StdEncoding.DecodeString(b.B)
	return out
}

func hexLit(b Bin, prefix string) string {
	return prefix + "'" + hex.EncodeToString(binBytes(b)) + "'"
}

func joinQuoted(d Dialect, cols []string) string {
	q := make([]string, len(cols))
	for i, c := range cols {
		q[i] = d.Quote(c)
	}
	return strings.Join(q, ", ")
}

func orderClause(d Dialect, order []Order) string {
	if len(order) == 0 {
		return ""
	}
	parts := make([]string, 0, len(order))
	for _, o := range order {
		dir := "ASC"
		if o.Desc {
			dir = "DESC"
		}
		parts = append(parts, d.Quote(o.Col)+" "+dir)
	}
	return " ORDER BY " + strings.Join(parts, ", ")
}

func whereClause(where string) string {
	where = strings.TrimSpace(where)
	if where == "" {
		return ""
	}
	return " WHERE (" + where + ")"
}

func pageClause(limit, offset int) string {
	s := fmt.Sprintf(" LIMIT %d", limit)
	if offset > 0 {
		s += fmt.Sprintf(" OFFSET %d", offset)
	}
	return s
}

func colChanged(a ColumnInfo, b ColumnInfo) bool {
	return a.Name != b.Name || !strings.EqualFold(a.Type, b.Type) || a.Nullable != b.Nullable ||
		!sameDefault(a.Default, b.Default) || a.AutoIncrement != b.AutoIncrement || a.Comment != b.Comment ||
		a.Collation != b.Collation || a.Extra != b.Extra || a.Generated != b.Generated || a.Stored != b.Stored
}

func sameDefault(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func findCol(cols []ColumnInfo, name string) (ColumnInfo, bool) {
	for _, c := range cols {
		if c.Name == name {
			return c, true
		}
	}
	return ColumnInfo{}, false
}

func designPK(d TableDesign) []string {
	var pk []string
	for _, c := range d.Columns {
		if c.PK {
			pk = append(pk, c.Name)
		}
	}
	return pk
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func indexChanged(a IndexInfo, b IndexInfo) bool {
	if a.Name != b.Name || a.Unique != b.Unique || !strings.EqualFold(a.Kind, b.Kind) || !sameStrings(a.Columns, b.Columns) {
		return true
	}
	for i := range a.Columns {
		if lenAt(a.Lengths, i) != lenAt(b.Lengths, i) {
			return true
		}
	}
	return false
}

func lenAt(l []int, i int) int {
	if i < len(l) {
		return l[i]
	}
	return 0
}

// validateDesign catches the mistakes every engine rejects anyway, with a
// clearer message.
func validateDesign(d TableDesign) error {
	if strings.TrimSpace(d.Name) == "" {
		return fmt.Errorf("ต้องตั้งชื่อตาราง")
	}
	if len(d.Columns) == 0 {
		return fmt.Errorf("ตารางต้องมีอย่างน้อยหนึ่งคอลัมน์")
	}
	seen := map[string]bool{}
	for _, c := range d.Columns {
		n := strings.ToLower(strings.TrimSpace(c.Name))
		if n == "" {
			return fmt.Errorf("มีคอลัมน์ที่ยังไม่ได้ตั้งชื่อ")
		}
		if seen[n] {
			return fmt.Errorf("ชื่อคอลัมน์ %q ซ้ำกัน", c.Name)
		}
		seen[n] = true
		if strings.TrimSpace(c.Type) == "" && c.Generated == "" {
			return fmt.Errorf("คอลัมน์ %q ยังไม่ได้เลือกชนิดข้อมูล", c.Name)
		}
	}
	for _, ix := range d.Indexes {
		if strings.TrimSpace(ix.Name) == "" {
			return fmt.Errorf("มีดัชนีที่ยังไม่ได้ตั้งชื่อ")
		}
		if len(ix.Columns) == 0 {
			return fmt.Errorf("ดัชนี %q ยังไม่ได้เลือกคอลัมน์", ix.Name)
		}
		for _, c := range ix.Columns {
			if !seen[strings.ToLower(c)] {
				return fmt.Errorf("ดัชนี %q อ้างถึงคอลัมน์ %q ที่ไม่มีในตาราง", ix.Name, c)
			}
		}
	}
	return nil
}

var (
	reNumber   = regexp.MustCompile(`^[-+]?(\d+\.?\d*|\.\d+)([eE][-+]?\d+)?$`)
	reFuncCall = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*\s*\(.*\)$`)
	reKeywords = regexp.MustCompile(`(?i)^(null|true|false|current_timestamp|current_date|current_time|localtime|localtimestamp|current_user|session_user)$`)
)

// normalizeDefault keeps SQL expressions as they are and quotes plain text,
// so typing abc in the designer means the string 'abc'.
func normalizeDefault(expr string, lit func(string) string) string {
	e := strings.TrimSpace(expr)
	switch {
	case e == "":
		return lit("")
	case strings.HasPrefix(e, "'") || strings.HasPrefix(e, "("),
		strings.HasPrefix(strings.ToLower(e), "b'") || strings.HasPrefix(strings.ToLower(e), "x'") || strings.HasPrefix(strings.ToLower(e), "e'") || strings.HasPrefix(strings.ToLower(e), "0x"),
		reNumber.MatchString(e), reFuncCall.MatchString(e), reKeywords.MatchString(e), strings.Contains(e, "::"):
		return e
	}
	return lit(e)
}

func rowsToStrings(r *StmtResult, col int) []string {
	out := make([]string, 0, len(r.Rows))
	for _, row := range r.Rows {
		if col < len(row) {
			out = append(out, Str(row[col]))
		}
	}
	return out
}

func identityFor(t *TableInfo, fallback RowIdent) RowIdent {
	if t.Kind != "table" {
		return RowIdent{Kind: "none", Reason: "ข้อมูลในวิวแก้ไขตรงๆ ไม่ได้"}
	}
	if len(t.PK) > 0 {
		return RowIdent{Kind: "pk", Columns: t.PK}
	}
	for _, ix := range t.Indexes {
		if !ix.Unique || len(ix.Columns) == 0 {
			continue
		}
		ok := true
		for _, c := range ix.Columns {
			col, found := findCol(t.Columns, c)
			if !found || col.Nullable {
				ok = false
				break
			}
		}
		if ok {
			return RowIdent{Kind: "pk", Columns: ix.Columns}
		}
	}
	return fallback
}

// parsePGArray reads a one-dimensional text array literal such as {a,"b c"}.
func parsePGArray(s string) []string {
	s = strings.TrimSpace(s)
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		if s == "" {
			return nil
		}
		return []string{s}
	}
	s = s[1 : len(s)-1]
	var out []string
	var cur strings.Builder
	inQ := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inQ && c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
		case c == '"':
			inQ = !inQ
		case c == ',' && !inQ:
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	if cur.Len() > 0 || len(out) > 0 {
		out = append(out, cur.String())
	}
	return out
}
