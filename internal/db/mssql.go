package db

import (
	"context"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// mssqlDialect speaks Microsoft SQL Server (2012 and later; Azure SQL).
// Objects live in schemas (dbo by default) like PostgreSQL; identifiers are
// quoted with [brackets] and text literals are N'unicode'.
type mssqlDialect struct{}

func (m *mssqlDialect) Driver() Driver { return MSSQL }

func (m *mssqlDialect) Quote(id string) string {
	return "[" + strings.ReplaceAll(id, "]", "]]") + "]"
}

// Ref names an object inside the current database; the executor already
// connects to db, so the database is never part of the name.
func (m *mssqlDialect) Ref(_ string, schema, name string) string {
	if schema == "" {
		schema = "dbo"
	}
	return m.Quote(schema) + "." + m.Quote(name)
}

func msLit(s string) string { return "N" + stdLit(s) }

func (m *mssqlDialect) Lit(v any) string {
	switch t := DecodeCell(v).(type) {
	case nil:
		return "NULL"
	case Bin:
		b := binBytes(t)
		if len(b) == 0 {
			return "0x"
		}
		return "0x" + strings.ToUpper(hex.EncodeToString(b))
	case string:
		return msLit(t)
	}
	return "NULL"
}

func (m *mssqlDialect) Databases(ctx context.Context, ex Executor) ([]string, error) {
	r, err := Query(ctx, ex, "", "SELECT name FROM sys.databases WHERE state = 0 AND HAS_DBACCESS(name) = 1 ORDER BY name")
	if err != nil {
		return nil, err
	}
	return rowsToStrings(r, 0), nil
}

// user schemas: dbo and the ones people create (ids 5 … 16383); the fixed
// database roles own schemas from 16384 up.
const msUserSchema = "(s.schema_id = 1 OR s.schema_id BETWEEN 5 AND 16383)"

func (m *mssqlDialect) Objects(ctx context.Context, ex Executor, db string) ([]Object, error) {
	res, err := ex.Exec(ctx, db, []Stmt{
		{SQL: "SELECT s.name FROM sys.schemas s WHERE " + msUserSchema + " ORDER BY s.name"},
		{SQL: `SELECT s.name AS sch, o.name, RTRIM(o.type) AS type, OBJECT_NAME(o.parent_object_id) AS parent, CAST(ep.value AS nvarchar(4000)) AS comment
FROM sys.objects o
JOIN sys.schemas s ON s.schema_id = o.schema_id
LEFT JOIN sys.extended_properties ep ON ep.class = 1 AND ep.major_id = o.object_id AND ep.minor_id = 0 AND ep.name = 'MS_Description'
WHERE o.is_ms_shipped = 0 AND o.type IN ('U', 'V', 'P', 'FN', 'IF', 'TF', 'TR', 'SO') AND NOT (o.type = 'U' AND o.name = 'sysdiagrams')
ORDER BY s.name, o.name`},
	}, ExecOptions{Limit: -1})
	if err != nil {
		return nil, err
	}
	for _, r := range res {
		if r.Error != "" {
			return nil, fmt.Errorf("%s", r.Error)
		}
	}
	var out []Object
	for _, row := range res[0].Rows {
		out = append(out, Object{Schema: Str(row[0]), Name: Str(row[0]), Kind: "schema"})
	}
	kinds := map[string]string{"U": "table", "V": "view", "P": "procedure", "FN": "function", "IF": "function", "TF": "function", "TR": "trigger", "SO": "sequence"}
	r := &res[1]
	for _, row := range r.Rows {
		o := Object{Schema: r.Get(row, "sch"), Name: r.Get(row, "name"), Kind: kinds[r.Get(row, "type")], Comment: r.Get(row, "comment")}
		if o.Kind == "trigger" {
			o.Table = r.Get(row, "parent")
			if o.Table == "" {
				continue // database-level DDL trigger
			}
		}
		out = append(out, o)
	}
	return out, nil
}

// msType rebuilds a column type from sys.columns.
func msType(name string, maxLen, prec, scale int64) string {
	switch strings.ToLower(name) {
	case "varchar", "char", "varbinary", "binary":
		if maxLen == -1 {
			return name + "(max)"
		}
		return fmt.Sprintf("%s(%d)", name, maxLen)
	case "nvarchar", "nchar":
		if maxLen == -1 {
			return name + "(max)"
		}
		return fmt.Sprintf("%s(%d)", name, maxLen/2)
	case "decimal", "numeric":
		return fmt.Sprintf("%s(%d,%d)", name, prec, scale)
	case "datetime2", "time", "datetimeoffset":
		if scale == 7 {
			return name
		}
		return fmt.Sprintf("%s(%d)", name, scale)
	case "float":
		if prec == 53 {
			return name
		}
		return fmt.Sprintf("float(%d)", prec)
	}
	return name
}

// unwrapParens strips the parentheses SQL Server stores around defaults:
// ((0)) → 0, (getdate()) → getdate(), (N'x') → N'x'.
func unwrapParens(s string) string {
	s = strings.TrimSpace(s)
	for len(s) >= 2 && s[0] == '(' && s[len(s)-1] == ')' {
		depth, ok := 0, true
		for i := 0; i < len(s); i++ {
			switch s[i] {
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 && i != len(s)-1 {
					ok = false
				}
			case '\'':
				j := skipQuote(s, i, '\'', false)
				i = j - 1
			}
			if !ok {
				break
			}
		}
		if !ok {
			break
		}
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

func cellInt(v any) int64 {
	s := Str(v)
	if i := strings.IndexByte(s, '.'); i >= 0 {
		s = s[:i]
	}
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

var msFKAction = map[string]string{"NO_ACTION": "NO ACTION", "CASCADE": "CASCADE", "SET_NULL": "SET NULL", "SET_DEFAULT": "SET DEFAULT"}

func (m *mssqlDialect) TableInfo(ctx context.Context, ex Executor, db, schema, name string) (*TableInfo, error) {
	if schema == "" {
		schema = "dbo"
	}
	ref := m.Ref("", schema, name)
	res, err := ex.Exec(ctx, db, []Stmt{
		{SQL: `SELECT c.name, TYPE_NAME(c.user_type_id) AS type, c.max_length, c.precision, c.scale, c.is_nullable, c.is_identity,
  cc.definition AS computed, cc.is_persisted, dc.definition AS def,
  CASE WHEN c.collation_name <> CAST(DATABASEPROPERTYEX(DB_NAME(), 'Collation') AS nvarchar(128)) THEN c.collation_name END AS coll,
  CAST(ep.value AS nvarchar(4000)) AS comment,
  CAST(ic.seed_value AS nvarchar(40)) AS seed, CAST(ic.increment_value AS nvarchar(40)) AS inc
FROM sys.columns c
LEFT JOIN sys.computed_columns cc ON cc.object_id = c.object_id AND cc.column_id = c.column_id
LEFT JOIN sys.default_constraints dc ON dc.object_id = c.default_object_id
LEFT JOIN sys.identity_columns ic ON ic.object_id = c.object_id AND ic.column_id = c.column_id
LEFT JOIN sys.extended_properties ep ON ep.class = 1 AND ep.major_id = c.object_id AND ep.minor_id = c.column_id AND ep.name = 'MS_Description'
WHERE c.object_id = OBJECT_ID(?)
ORDER BY c.column_id`, Params: []any{ref}},
		{SQL: `SELECT i.name, i.is_unique, i.is_primary_key, i.is_unique_constraint, i.type_desc, i.filter_definition, c.name AS col, ic.is_descending_key, ic.is_included_column
FROM sys.indexes i
JOIN sys.index_columns ic ON ic.object_id = i.object_id AND ic.index_id = i.index_id
JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
WHERE i.object_id = OBJECT_ID(?) AND i.type > 0 AND i.is_hypothetical = 0
ORDER BY i.is_primary_key DESC, i.name, ic.is_included_column, ic.key_ordinal, ic.index_column_id`, Params: []any{ref}},
		{SQL: `SELECT fk.name, c.name AS col, SCHEMA_NAME(rt.schema_id) AS rschema, rt.name AS rtable, rc.name AS rcol,
  fk.delete_referential_action_desc AS ondel, fk.update_referential_action_desc AS onupd
FROM sys.foreign_keys fk
JOIN sys.foreign_key_columns fkc ON fkc.constraint_object_id = fk.object_id
JOIN sys.columns c ON c.object_id = fkc.parent_object_id AND c.column_id = fkc.parent_column_id
JOIN sys.objects rt ON rt.object_id = fkc.referenced_object_id
JOIN sys.columns rc ON rc.object_id = fkc.referenced_object_id AND rc.column_id = fkc.referenced_column_id
WHERE fk.parent_object_id = OBJECT_ID(?)
ORDER BY fk.name, fkc.constraint_column_id`, Params: []any{ref}},
		{SQL: `SELECT RTRIM(o.type) AS type, CAST(ep.value AS nvarchar(4000)) AS comment,
  (SELECT SUM(p.rows) FROM sys.partitions p WHERE p.object_id = o.object_id AND p.index_id IN (0, 1)) AS rows,
  (SELECT SUM(a.total_pages) FROM sys.partitions p JOIN sys.allocation_units a ON a.container_id = p.partition_id WHERE p.object_id = o.object_id) * 8192 AS size,
  CAST(IDENT_CURRENT(?) AS nvarchar(40)) AS ident
FROM sys.objects o
LEFT JOIN sys.extended_properties ep ON ep.class = 1 AND ep.major_id = o.object_id AND ep.minor_id = 0 AND ep.name = 'MS_Description'
WHERE o.object_id = OBJECT_ID(?)`, Params: []any{ref, ref}},
		{SQL: "SELECT name, definition FROM sys.check_constraints WHERE parent_object_id = OBJECT_ID(?) ORDER BY name", Params: []any{ref}},
	}, ExecOptions{Limit: -1})
	if err != nil {
		return nil, err
	}
	for _, r := range res {
		if r.Error != "" {
			return nil, fmt.Errorf("%s", r.Error)
		}
	}
	if len(res[3].Rows) == 0 {
		return nil, fmt.Errorf("ไม่พบตาราง %s", ref)
	}
	t := &TableInfo{DB: db, Schema: schema, Name: name, Kind: "table", Rows: -1, Size: -1}
	r := &res[0]
	for _, row := range r.Rows {
		c := ColumnInfo{Name: r.Get(row, "name"), Nullable: isTrue(row[r.Col("is_nullable")]), Comment: r.Get(row, "comment"), Collation: r.Get(row, "coll")}
		c.Type = msType(r.Get(row, "type"), cellInt(row[r.Col("max_length")]), cellInt(row[r.Col("precision")]), cellInt(row[r.Col("scale")]))
		if !r.IsNull(row, "computed") {
			c.Generated, c.Stored = unwrapParens(r.Get(row, "computed")), isTrue(row[r.Col("is_persisted")])
		}
		if isTrue(row[r.Col("is_identity")]) {
			c.AutoIncrement = true
			c.Extra = "IDENTITY(" + r.Get(row, "seed") + "," + r.Get(row, "inc") + ")"
		}
		if !r.IsNull(row, "def") {
			d := unwrapParens(r.Get(row, "def"))
			c.Default = &d
		}
		t.Columns = append(t.Columns, c)
	}
	ri := &res[1]
	byName := map[string]*IndexInfo{}
	var order []string
	includes := map[string][]string{}
	for _, row := range ri.Rows {
		n := ri.Get(row, "name")
		ix := byName[n]
		if ix == nil {
			ix = &IndexInfo{Name: n, Unique: isTrue(row[ri.Col("is_unique")]), Primary: isTrue(row[ri.Col("is_primary_key")]), Kind: ri.Get(row, "type_desc")}
			if ix.Primary || isTrue(row[ri.Col("is_unique_constraint")]) {
				ix.Constraint = n
			}
			if f := ri.Get(row, "filter_definition"); f != "" {
				ix.Def = "WHERE " + f
			}
			byName[n] = ix
			order = append(order, n)
		}
		col := ri.Get(row, "col")
		if isTrue(row[ri.Col("is_included_column")]) {
			includes[n] = append(includes[n], col)
			continue
		}
		ix.Columns = append(ix.Columns, col)
	}
	for _, n := range order {
		ix := byName[n]
		ix.Def = m.indexDef(schema, name, *ix, includes[n], ix.Def)
		if ix.Primary {
			t.PK = append([]string{}, ix.Columns...)
			for i := range t.Columns {
				for _, k := range t.PK {
					if t.Columns[i].Name == k {
						t.Columns[i].PK = true
					}
				}
			}
		}
		t.Indexes = append(t.Indexes, *ix)
	}
	rf := &res[2]
	var fk *FKInfo
	for _, row := range rf.Rows {
		n := rf.Get(row, "name")
		if fk == nil || fk.Name != n {
			t.FKs = append(t.FKs, FKInfo{Name: n, RefSchema: rf.Get(row, "rschema"), RefTable: rf.Get(row, "rtable"), OnDelete: msFKAction[rf.Get(row, "ondel")], OnUpdate: msFKAction[rf.Get(row, "onupd")]})
			fk = &t.FKs[len(t.FKs)-1]
		}
		fk.Columns = append(fk.Columns, rf.Get(row, "col"))
		fk.RefColumns = append(fk.RefColumns, rf.Get(row, "rcol"))
	}
	ro := &res[3]
	row := ro.Rows[0]
	if ro.Get(row, "type") == "V" {
		t.Kind = "view"
	}
	t.Comment = ro.Get(row, "comment")
	if !ro.IsNull(row, "rows") {
		t.Rows = cellInt(row[ro.Col("rows")])
	}
	if !ro.IsNull(row, "size") {
		t.Size = cellInt(row[ro.Col("size")])
	}
	if !ro.IsNull(row, "ident") {
		t.AutoInc = cellInt(row[ro.Col("ident")])
	}
	for _, row := range res[4].Rows {
		t.Checks = append(t.Checks, Constraint{Name: Str(row[0]), Kind: "c", Def: "CHECK " + Str(row[1])})
	}
	return t, nil
}

// indexDef writes the statement that recreates an index that is not a
// constraint; tail is the WHERE of a filtered index.
func (m *mssqlDialect) indexDef(schema, table string, ix IndexInfo, include []string, tail string) string {
	if ix.Constraint != "" {
		return ""
	}
	s := "CREATE "
	if ix.Unique {
		s += "UNIQUE "
	}
	if k := strings.ToUpper(ix.Kind); k == "CLUSTERED" || k == "NONCLUSTERED" {
		s += k + " "
	}
	s += "INDEX " + m.Quote(ix.Name) + " ON " + m.Ref("", schema, table) + " (" + joinQuoted(m, ix.Columns) + ")"
	if len(include) > 0 {
		s += " INCLUDE (" + joinQuoted(m, include) + ")"
	}
	if tail != "" {
		s += " " + tail
	}
	return s
}

func (m *mssqlDialect) colDef(c ColumnInfo, table string) string {
	s := m.Quote(c.Name) + " "
	if c.Generated != "" {
		s += "AS (" + c.Generated + ")"
		if c.Stored {
			s += " PERSISTED"
		}
		return s
	}
	s += strings.TrimSpace(c.Type)
	if c.Collation != "" {
		s += " COLLATE " + c.Collation
	}
	if c.AutoIncrement {
		if strings.HasPrefix(strings.ToUpper(c.Extra), "IDENTITY(") {
			s += " " + c.Extra
		} else {
			s += " IDENTITY(1,1)"
		}
	}
	// IDENTITY and primary key columns cannot hold NULL in SQL Server.
	if c.Nullable && !c.AutoIncrement && !c.PK {
		s += " NULL"
	} else {
		s += " NOT NULL"
	}
	if c.Default != nil && !c.AutoIncrement {
		s += " CONSTRAINT " + m.Quote(nameLimitMS("DF_"+table+"_"+c.Name)) + " DEFAULT (" + normalizeDefault(*c.Default, msLit) + ")"
	}
	return s
}

// nameLimitMS keeps generated constraint names within SQL Server's 128.
func nameLimitMS(s string) string {
	if r := []rune(s); len(r) > 128 {
		return string(r[:128])
	}
	return s
}

func (m *mssqlDialect) fkSQL(schema, table string, f FKInfo) string {
	rs := f.RefSchema
	if rs == "" {
		rs = schema
	}
	s := "ALTER TABLE " + m.Ref("", schema, table) + " ADD CONSTRAINT " + m.Quote(f.Name) + " FOREIGN KEY (" + joinQuoted(m, f.Columns) + ") REFERENCES " + m.Ref("", rs, f.RefTable) + " (" + joinQuoted(m, f.RefColumns) + ")"
	if a := strings.ToUpper(f.OnDelete); a != "" && a != "NO ACTION" && a != "RESTRICT" {
		s += " ON DELETE " + a
	}
	if a := strings.ToUpper(f.OnUpdate); a != "" && a != "NO ACTION" && a != "RESTRICT" {
		s += " ON UPDATE " + a
	}
	return s
}

// commentSQL sets (or with "" removes) MS_Description on a table or column.
func (m *mssqlDialect) commentSQL(schema, table, column, comment string, existed bool) string {
	args := "@level0type = N'SCHEMA', @level0name = " + msLit(schema) + ", @level1type = N'TABLE', @level1name = " + msLit(table)
	if column != "" {
		args += ", @level2type = N'COLUMN', @level2name = " + msLit(column)
	}
	switch {
	case comment == "":
		return "EXEC sys.sp_dropextendedproperty @name = N'MS_Description', " + args
	case existed:
		return "EXEC sys.sp_updateextendedproperty @name = N'MS_Description', @value = " + msLit(comment) + ", " + args
	}
	return "EXEC sys.sp_addextendedproperty @name = N'MS_Description', @value = " + msLit(comment) + ", " + args
}

// createSQL builds CREATE TABLE with its keys, then the other indexes and
// comments. Foreign keys are left to the caller.
func (m *mssqlDialect) createSQL(schema, table string, cols []ColumnInfo, pk []string, idx []IndexInfo, checks []Constraint, comment string) []string {
	ref := m.Ref("", schema, table)
	var lines []string
	for _, c := range cols {
		lines = append(lines, m.colDef(c, table))
	}
	if len(pk) > 0 {
		name := "PK_" + table
		kind := ""
		for _, ix := range idx {
			if ix.Primary {
				if ix.Name != "" {
					name = ix.Name
				}
				if strings.EqualFold(ix.Kind, "NONCLUSTERED") {
					kind = " NONCLUSTERED"
				}
			}
		}
		lines = append(lines, "CONSTRAINT "+m.Quote(nameLimitMS(name))+" PRIMARY KEY"+kind+" ("+joinQuoted(m, pk)+")")
	}
	for _, ix := range idx {
		if !ix.Primary && ix.Constraint != "" {
			lines = append(lines, "CONSTRAINT "+m.Quote(ix.Constraint)+" UNIQUE ("+joinQuoted(m, ix.Columns)+")")
		}
	}
	for _, k := range checks {
		if k.Kind == "c" {
			lines = append(lines, "CONSTRAINT "+m.Quote(k.Name)+" "+k.Def)
		}
	}
	out := []string{"CREATE TABLE " + ref + " (\n  " + strings.Join(lines, ",\n  ") + "\n)"}
	for _, ix := range idx {
		if ix.Primary || ix.Constraint != "" {
			continue
		}
		def := ix.Def
		if def == "" || !strings.HasPrefix(strings.ToUpper(def), "CREATE") {
			def = m.indexDef(schema, table, ix, nil, strings.TrimSpace(def))
		}
		out = append(out, def)
	}
	if comment != "" {
		out = append(out, m.commentSQL(schema, table, "", comment, false))
	}
	for _, c := range cols {
		if c.Comment != "" {
			out = append(out, m.commentSQL(schema, table, c.Name, c.Comment, false))
		}
	}
	return out
}

func (m *mssqlDialect) DDL(ctx context.Context, ex Executor, db string, o Object) (string, error) {
	schema := o.Schema
	if schema == "" {
		schema = "dbo"
	}
	ref := m.Ref("", schema, o.Name)
	switch o.Kind {
	case "view", "procedure", "function", "trigger":
		r, err := Query(ctx, ex, db, "SELECT OBJECT_DEFINITION(OBJECT_ID(?))", ref)
		if err != nil {
			return "", err
		}
		if len(r.Rows) == 0 || r.Rows[0][0] == nil {
			return "", fmt.Errorf("อ่านคำสั่งสร้าง %s ไม่ได้ (อาจสร้างด้วย WITH ENCRYPTION หรือไม่มีสิทธิ์ VIEW DEFINITION)", o.Name)
		}
		return strings.TrimSpace(Str(r.Rows[0][0])), nil
	case "sequence":
		r, err := Query(ctx, ex, db, "SELECT TYPE_NAME(user_type_id), CAST(start_value AS nvarchar(40)), CAST(increment AS nvarchar(40)), CAST(minimum_value AS nvarchar(40)), CAST(maximum_value AS nvarchar(40)), is_cycling, cache_size FROM sys.sequences WHERE object_id = OBJECT_ID(?)", ref)
		if err != nil {
			return "", err
		}
		if len(r.Rows) == 0 {
			return "", fmt.Errorf("ไม่พบ %s", o.Name)
		}
		row := r.Rows[0]
		s := fmt.Sprintf("CREATE SEQUENCE %s AS %s START WITH %s INCREMENT BY %s MINVALUE %s MAXVALUE %s", ref, Str(row[0]), Str(row[1]), Str(row[2]), Str(row[3]), Str(row[4]))
		if isTrue(row[5]) {
			s += " CYCLE"
		}
		if row[6] != nil {
			s += " CACHE " + Str(row[6])
		}
		return s + ";", nil
	case "schema":
		return "CREATE SCHEMA " + m.Quote(o.Name) + ";", nil
	}
	t, err := m.TableInfo(ctx, ex, db, schema, o.Name)
	if err != nil {
		return "", err
	}
	create, after, _ := m.DumpTable(ctx, ex, db, t)
	return strings.Join(append(create, after...), ";\n") + ";\n", nil
}

func (m *mssqlDialect) Identity(t *TableInfo) RowIdent {
	var all []string
	for _, c := range t.Columns {
		lt := strings.ToLower(c.Type)
		if c.Generated == "" && lt != "text" && lt != "ntext" && lt != "image" && lt != "xml" {
			all = append(all, c.Name)
		}
	}
	return identityFor(t, RowIdent{Kind: "all", Columns: all, Reason: "ตารางนี้ไม่มีคีย์หลัก จะระบุแถวจากค่าทุกคอลัมน์ (TOP (1))"})
}

func (m *mssqlDialect) SelectPage(_ string, t *TableInfo, _ RowIdent, where string, order []Order, limit, offset int) string {
	ord := orderClause(m, order)
	if ord == "" {
		if len(t.PK) > 0 {
			ord = " ORDER BY " + joinQuoted(m, t.PK)
		} else {
			ord = " ORDER BY (SELECT NULL)"
		}
	}
	return "SELECT * FROM " + m.Ref("", t.Schema, t.Name) + whereClause(where) + ord + fmt.Sprintf(" OFFSET %d ROWS FETCH NEXT %d ROWS ONLY", offset, limit)
}

// KeysetPage is eachPage's query for SQL Server, which has neither LIMIT nor
// row-value comparison: (a, b) > (x, y) is spelled out.
func (m *mssqlDialect) KeysetPage(t *TableInfo, where string, last []any, size int) (string, []any) {
	var conds []string
	var params []any
	if w := strings.TrimSpace(where); w != "" {
		conds = append(conds, "("+w+")")
	}
	if last != nil {
		var ors []string
		for i := range t.PK {
			var ands []string
			for j := 0; j < i; j++ {
				ands = append(ands, m.Quote(t.PK[j])+" = ?")
				params = append(params, last[j])
			}
			ands = append(ands, m.Quote(t.PK[i])+" > ?")
			params = append(params, last[i])
			ors = append(ors, "("+strings.Join(ands, " AND ")+")")
		}
		conds = append(conds, "("+strings.Join(ors, " OR ")+")")
	}
	q := fmt.Sprintf("SELECT TOP (%d) * FROM %s", size, m.Ref("", t.Schema, t.Name))
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	return q + " ORDER BY " + joinQuoted(m, t.PK), params
}

func (m *mssqlDialect) Count(_ string, schema, name, where string) string {
	return "SELECT COUNT_BIG(*) FROM " + m.Ref("", schema, name) + whereClause(where)
}

var mssqlTypes = []string{
	"int", "bigint", "smallint", "tinyint", "bit", "decimal(18,2)", "numeric(18,2)", "money", "float", "real",
	"nvarchar(255)", "nvarchar(max)", "varchar(255)", "varchar(max)", "nchar(10)", "char(10)",
	"date", "time", "datetime2", "datetime", "smalldatetime", "datetimeoffset",
	"uniqueidentifier", "varbinary(max)", "varbinary(255)", "binary(16)", "xml", "sql_variant", "rowversion",
}

func (m *mssqlDialect) Meta(ctx context.Context, ex Executor) (*DesignMeta, error) {
	meta := &DesignMeta{Types: mssqlTypes}
	r, err := Query(ctx, ex, "", "SELECT name FROM sys.fn_helpcollations() WHERE name NOT LIKE 'SQL[_]%' OR name LIKE 'SQL[_]Latin1[_]General%' ORDER BY name")
	if err == nil {
		def := ""
		if d, err := Query(ctx, ex, "", "SELECT CAST(SERVERPROPERTY('Collation') AS nvarchar(128))"); err == nil && len(d.Rows) > 0 {
			def = Str(d.Rows[0][0])
		}
		meta.Charsets = []Charset{{Name: "", Default: def, Collations: rowsToStrings(r, 0)}}
		meta.DefaultCharset = ""
	}
	return meta, nil
}

func (m *mssqlDialect) Completion(ctx context.Context, ex Executor, db string) (map[string][]string, error) {
	res, err := ex.Exec(ctx, db, []Stmt{{SQL: "SELECT TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME FROM INFORMATION_SCHEMA.COLUMNS ORDER BY TABLE_SCHEMA, TABLE_NAME, ORDINAL_POSITION"}}, ExecOptions{Limit: 50000})
	if err != nil {
		return nil, err
	}
	if res[0].Error != "" {
		return nil, fmt.Errorf("%s", res[0].Error)
	}
	out := map[string][]string{}
	for _, row := range res[0].Rows {
		key := Str(row[1])
		if s := Str(row[0]); s != "dbo" {
			key = s + "." + key
		}
		out[key] = append(out[key], Str(row[2]))
	}
	return out, nil
}

func (m *mssqlDialect) CreateDatabase(name, _, collation string) Plan {
	s := "CREATE DATABASE " + m.Quote(name)
	if collation != "" {
		s += " COLLATE " + collation
	}
	return Plan{Body: []string{s}}
}

func (m *mssqlDialect) DropDatabase(name string) Plan {
	// Other sessions in the database would block the drop.
	return Plan{Body: []string{"ALTER DATABASE " + m.Quote(name) + " SET SINGLE_USER WITH ROLLBACK IMMEDIATE", "DROP DATABASE " + m.Quote(name)}}
}

func (m *mssqlDialect) DropObject(_ string, o Object) Plan {
	ref := m.Ref("", o.Schema, o.Name)
	word := map[string]string{"view": "VIEW", "procedure": "PROCEDURE", "function": "FUNCTION", "trigger": "TRIGGER", "sequence": "SEQUENCE"}[o.Kind]
	switch {
	case o.Kind == "schema":
		return Plan{Body: []string{"DROP SCHEMA " + m.Quote(o.Name)}}
	case word == "":
		word = "TABLE"
	}
	return Plan{Body: []string{"DROP " + word + " " + ref}, Tx: true}
}

func (m *mssqlDialect) Truncate(_ string, schema, name string) Plan {
	return Plan{Body: []string{"TRUNCATE TABLE " + m.Ref("", schema, name)}, Tx: true}
}

func (m *mssqlDialect) Rename(_ string, o Object, newName string) Plan {
	if o.Kind == "schema" {
		return Plan{Note: "SQL Server เปลี่ยนชื่อ schema ไม่ได้ ต้องสร้าง schema ใหม่แล้วย้ายด้วย ALTER SCHEMA … TRANSFER"}
	}
	return Plan{Body: []string{"EXEC sp_rename " + msLit(m.Ref("", o.Schema, o.Name)) + ", " + msLit(newName)}, Tx: true}
}

func (m *mssqlDialect) identityCol(t *TableInfo) bool {
	for _, c := range t.Columns {
		if c.AutoIncrement {
			return true
		}
	}
	return false
}

func (m *mssqlDialect) CopyTable(_ string, t *TableInfo, newName string, withData bool) Plan {
	// Constraint names are unique per schema, so the copy gets its own.
	var idx []IndexInfo
	for _, ix := range t.Indexes {
		switch {
		case ix.Primary:
			ix.Name = "PK_" + newName
		case ix.Constraint != "":
			ix.Constraint = nameLimitMS(ix.Constraint + "_" + newName)
		default:
			ix.Def = ""
		}
		idx = append(idx, ix)
	}
	var checks []Constraint
	for _, k := range t.Checks {
		k.Name = nameLimitMS(k.Name + "_" + newName)
		checks = append(checks, k)
	}
	pl := Plan{Body: m.createSQL(t.Schema, newName, t.Columns, t.PK, idx, checks, t.Comment), Tx: true}
	if withData {
		var cols []string
		for _, c := range t.Columns {
			if c.Generated == "" && !strings.EqualFold(c.Type, "rowversion") && !strings.EqualFold(c.Type, "timestamp") {
				cols = append(cols, c.Name)
			}
		}
		list := joinQuoted(m, cols)
		dst := m.Ref("", t.Schema, newName)
		ins := "INSERT INTO " + dst + " (" + list + ") SELECT " + list + " FROM " + m.Ref("", t.Schema, t.Name)
		if m.identityCol(t) {
			pl.Body = append(pl.Body, "SET IDENTITY_INSERT "+dst+" ON", ins, "SET IDENTITY_INSERT "+dst+" OFF")
		} else {
			pl.Body = append(pl.Body, ins)
		}
	}
	return pl
}

// dropDefaultSQL drops whatever default constraint a column has; SQL Server
// names them, and the name is not part of the design.
func (m *mssqlDialect) dropDefaultSQL(ref, col string) string {
	return "DECLARE @df sysname = (SELECT dc.name FROM sys.default_constraints dc JOIN sys.columns c ON c.default_object_id = dc.object_id WHERE c.object_id = OBJECT_ID(" + msLit(ref) + ") AND c.name = " + msLit(col) + ");\n" +
		"IF @df IS NOT NULL EXEC (N'ALTER TABLE " + strings.ReplaceAll(ref, "'", "''") + " DROP CONSTRAINT [' + @df + N']')"
}

func (m *mssqlDialect) AlterTable(_ string, old *TableInfo, d TableDesign) (Plan, error) {
	if err := validateDesign(d); err != nil {
		return Plan{}, err
	}
	schema := old.Schema
	ref := m.Ref("", schema, old.Name)
	var st []string
	kept := map[string]string{}
	for _, c := range d.Columns {
		if c.OrigName != "" {
			kept[c.OrigName] = c.Name
		}
	}
	newIdx := map[string]IndexDesign{}
	for _, ix := range d.Indexes {
		if ix.OrigName != "" {
			newIdx[ix.OrigName] = ix
		}
	}
	origIdx := map[string]IndexInfo{}
	dropIndex := func(ix IndexInfo) string {
		if ix.Constraint != "" {
			return "ALTER TABLE " + ref + " DROP CONSTRAINT " + m.Quote(ix.Constraint)
		}
		return "DROP INDEX " + m.Quote(ix.Name) + " ON " + ref
	}
	for _, ix := range old.Indexes {
		if ix.Primary {
			continue
		}
		origIdx[ix.Name] = ix
		if nd, ok := newIdx[ix.Name]; !ok || indexChanged(ix, nd.IndexInfo) {
			st = append(st, dropIndex(ix))
		}
	}
	var mappedPK []string
	for _, c := range old.PK {
		mappedPK = append(mappedPK, kept[c])
	}
	newPK := designPK(d)
	pkChanged := !sameStrings(mappedPK, newPK)
	pkName := "PK_" + old.Name
	for _, ix := range old.Indexes {
		if ix.Primary {
			pkName = ix.Name
			if pkChanged {
				st = append(st, dropIndex(ix))
			}
		}
	}
	for _, c := range old.Columns {
		if _, ok := kept[c.Name]; !ok {
			if c.Default != nil {
				st = append(st, m.dropDefaultSQL(ref, c.Name))
			}
			st = append(st, "ALTER TABLE "+ref+" DROP COLUMN "+m.Quote(c.Name))
		}
	}
	table := d.Name
	for _, c := range d.Columns {
		if c.OrigName == "" {
			st = append(st, "ALTER TABLE "+ref+" ADD "+m.colDef(c.ColumnInfo, table))
			if c.Comment != "" {
				st = append(st, m.commentSQL(schema, old.Name, c.Name, c.Comment, false))
			}
			continue
		}
		oc, _ := findCol(old.Columns, c.OrigName)
		if c.Name != c.OrigName {
			st = append(st, "EXEC sp_rename "+msLit(ref+"."+m.Quote(c.OrigName))+", "+msLit(c.Name)+", N'COLUMN'")
		}
		if c.Generated != oc.Generated || c.Stored != oc.Stored {
			return Plan{}, fmt.Errorf("เปลี่ยนสูตรของคอลัมน์ที่คำนวณ (%s) ใน SQL Server ต้องลบคอลัมน์แล้วสร้างใหม่", c.Name)
		}
		if c.AutoIncrement != oc.AutoIncrement {
			return Plan{}, fmt.Errorf("SQL Server เพิ่มหรือเอา IDENTITY ออกจากคอลัมน์เดิม (%s) ไม่ได้ ต้องสร้างคอลัมน์ใหม่", c.Name)
		}
		if c.Generated != "" {
			continue
		}
		if !strings.EqualFold(c.Type, oc.Type) || c.Collation != oc.Collation || c.Nullable != oc.Nullable {
			s := "ALTER TABLE " + ref + " ALTER COLUMN " + m.Quote(c.Name) + " " + c.Type
			if c.Collation != "" {
				s += " COLLATE " + c.Collation
			}
			if c.Nullable {
				s += " NULL"
			} else {
				s += " NOT NULL"
			}
			st = append(st, s)
		}
		if !sameDefault(c.Default, oc.Default) {
			if oc.Default != nil {
				st = append(st, m.dropDefaultSQL(ref, c.Name))
			}
			if c.Default != nil {
				st = append(st, "ALTER TABLE "+ref+" ADD CONSTRAINT "+m.Quote(nameLimitMS("DF_"+table+"_"+c.Name))+" DEFAULT ("+normalizeDefault(*c.Default, msLit)+") FOR "+m.Quote(c.Name))
			}
		}
		if c.Comment != oc.Comment {
			st = append(st, m.commentSQL(schema, old.Name, c.Name, c.Comment, oc.Comment != ""))
		}
	}
	if pkChanged && len(newPK) > 0 {
		st = append(st, "ALTER TABLE "+ref+" ADD CONSTRAINT "+m.Quote(pkName)+" PRIMARY KEY ("+joinQuoted(m, newPK)+")")
	}
	for _, ix := range d.Indexes {
		if ix.OrigName != "" {
			if o, ok := origIdx[ix.OrigName]; ok && !indexChanged(o, ix.IndexInfo) {
				continue
			}
		}
		ii := ix.IndexInfo
		ii.Constraint = ""
		st = append(st, m.indexDef(schema, old.Name, ii, nil, ""))
	}
	if d.Comment != old.Comment {
		st = append(st, m.commentSQL(schema, old.Name, "", d.Comment, old.Comment != ""))
	}
	if d.Name != old.Name {
		st = append(st, "EXEC sp_rename "+msLit(ref)+", "+msLit(d.Name))
	}
	return Plan{Body: st, Tx: true}, nil
}

func (m *mssqlDialect) CreateTable(_ string, d TableDesign) (Plan, error) {
	if err := validateDesign(d); err != nil {
		return Plan{}, err
	}
	schema := d.Schema
	if schema == "" {
		schema = "dbo"
	}
	var cols []ColumnInfo
	for _, c := range d.Columns {
		cols = append(cols, c.ColumnInfo)
	}
	var idx []IndexInfo
	for _, ix := range d.Indexes {
		ii := ix.IndexInfo
		ii.Constraint, ii.Def, ii.Primary = "", "", false
		idx = append(idx, ii)
	}
	return Plan{Body: m.createSQL(schema, d.Name, cols, designPK(d), idx, nil, d.Comment), Tx: true}, nil
}

func (m *mssqlDialect) ConnIDSQL() string { return "SELECT @@SPID" }

// CancelSQL is empty: KILL would end the whole session, so a running
// statement is stopped by cancelling its context (a TDS attention) instead.
func (m *mssqlDialect) CancelSQL(string) string { return "" }

func (m *mssqlDialect) DumpHeader() []string { return []string{"SET NOCOUNT ON"} }

func (m *mssqlDialect) DumpFooter() []string { return nil }

func (m *mssqlDialect) DumpTable(_ context.Context, _ Executor, _ string, t *TableInfo) ([]string, []string, error) {
	create := m.createSQL(t.Schema, t.Name, t.Columns, t.PK, t.Indexes, t.Checks, t.Comment)
	var after []string
	for _, f := range t.FKs {
		after = append(after, m.fkSQL(t.Schema, t.Name, f))
	}
	return create, after, nil
}

// IdentityInsert brackets explicit values for an IDENTITY column.
func (m *mssqlDialect) IdentityInsert(t *TableInfo) (on, off string) {
	if !m.identityCol(t) {
		return "", ""
	}
	ref := m.Ref("", t.Schema, t.Name)
	return "SET IDENTITY_INSERT " + ref + " ON", "SET IDENTITY_INSERT " + ref + " OFF"
}

// ---- maintenance ----

func (m *mssqlDialect) Tools(ctx context.Context, ex Executor, db string) ([]Tool, error) {
	meta, _ := m.Meta(ctx, ex)
	var colls []ToolOption
	def := ""
	if meta != nil && len(meta.Charsets) > 0 {
		def = meta.Charsets[0].Default
		for _, c := range meta.Charsets[0].Collations {
			colls = append(colls, ToolOption{Value: c, Label: c})
		}
	}
	if r, err := Query(ctx, ex, db, "SELECT CAST(DATABASEPROPERTYEX(DB_NAME(), 'Collation') AS nvarchar(128))"); err == nil && len(r.Rows) > 0 && r.Rows[0][0] != nil {
		def = Str(r.Rows[0][0])
	}
	sort.Slice(colls, func(i, j int) bool { return colls[i].Value < colls[j].Value })
	return []Tool{
		{ID: "check", Label: "ตรวจสอบตาราง (DBCC CHECKTABLE)", Group: grpCheck, Scope: "table",
			Help: "ตรวจความถูกต้องของหน้าข้อมูลและดัชนีของตาราง ไม่แก้ไขอะไร"},
		{ID: "rebuild", Label: "สร้างดัชนีใหม่ทั้งหมด (REBUILD)", Group: grpTune, Scope: "table", Writes: true, Locks: true,
			Help: "ALTER INDEX ALL … REBUILD — จัดเรียงและบีบอัดดัชนีทุกตัวของตารางใหม่ แก้ fragmentation สูง คืนพื้นที่ว่างภายในตาราง"},
		{ID: "reorganize", Label: "จัดเรียงดัชนี (REORGANIZE)", Group: grpTune, Scope: "table", Writes: true,
			Help: "ALTER INDEX ALL … REORGANIZE — จัดเรียงแบบออนไลน์ เบากว่า REBUILD เหมาะกับ fragmentation ปานกลาง"},
		{ID: "stats", Label: "อัปเดตสถิติ (UPDATE STATISTICS)", Group: grpTune, Scope: "table", Writes: true, Arg: "วิธี", Input: "select",
			Options: []ToolOption{{Value: "", Label: "สุ่มตัวอย่าง (ค่าเริ่มต้น)"}, {Value: "FULLSCAN", Label: "อ่านทุกแถว (FULLSCAN)"}},
			Help:    "เก็บสถิติใหม่ให้ตัววางแผนคิวรี เมื่อคิวรีช้าผิดปกติหลังข้อมูลเปลี่ยนมาก"},
		{ID: "compress", Label: "บีบอัดข้อมูล (DATA_COMPRESSION)", Group: grpChange, Scope: "table", Writes: true, Locks: true, Arg: "แบบ", Input: "select",
			Options: []ToolOption{{Value: "PAGE", Label: "PAGE — เล็กที่สุด"}, {Value: "ROW", Label: "ROW — บีบอัดรายแถว"}, {Value: "NONE", Label: "NONE — ไม่บีบอัด"}}, Default: "PAGE",
			Help: "ALTER TABLE … REBUILD WITH (DATA_COMPRESSION) — ลดขนาดตารางบนดิสก์ แลกกับ CPU เล็กน้อย"},
		{ID: "reseed", Label: "รีเซ็ตเลขอัตโนมัติให้ต่อจากค่าสูงสุด (CHECKIDENT)", Group: grpData, Scope: "table", Writes: true, Info: true,
			Help: "ตั้งเลข IDENTITY ถัดไปเป็นค่าสูงสุดในตาราง + 1 (ตารางว่างจะเริ่มที่ 1)"},
		{ID: "truncate", Label: "ล้างข้อมูลทั้งหมด (TRUNCATE)", Group: grpData, Scope: "table", Writes: true, Danger: true,
			Help: "ลบทุกแถวอย่างรวดเร็ว เลข IDENTITY เริ่มใหม่ ใช้ไม่ได้ถ้ามีตารางอื่นอ้างถึงด้วย foreign key"},
		{ID: "empty", Label: "ลบทุกแถว (DELETE) — เลขอัตโนมัติเดินต่อ", Group: grpData, Scope: "table", Writes: true, Danger: true,
			Help: "ลบทีละแถว ทำงานกับ trigger และ foreign key ตามปกติ ช้ากว่า TRUNCATE"},
		{ID: "dbcheck", Label: "ตรวจสอบทั้งฐานข้อมูล (DBCC CHECKDB)", Group: grpDB, Scope: "database",
			Help: "ตรวจความถูกต้องของทุกตารางและโครงสร้างภายใน ใช้เวลาตามขนาดฐานข้อมูล"},
		{ID: "shrink", Label: "บีบอัดคืนพื้นที่ (DBCC SHRINKDATABASE)", Group: grpDB, Scope: "database", Writes: true, Locks: true,
			Help: "คืนพื้นที่ว่างในไฟล์ข้อมูลและ log ให้ระบบ ทำให้ดัชนีกระจัดกระจาย ควรทำ REBUILD ตามหลัง และไม่ควรทำเป็นประจำ"},
		{ID: "dbstats", Label: "อัปเดตสถิติทุกตาราง (sp_updatestats)", Group: grpDB, Scope: "database", Writes: true,
			Help: "อัปเดตสถิติที่ล้าสมัยของทุกตาราง"},
		{ID: "recovery", Label: "เปลี่ยน recovery model", Group: grpDB, Scope: "database", Writes: true, Arg: "model", Input: "select",
			Options: []ToolOption{{Value: "SIMPLE", Label: "SIMPLE — log เล็ก สำรองได้แบบเต็ม/ส่วนต่าง"}, {Value: "FULL", Label: "FULL — กู้คืนถึงจุดเวลาได้ ต้องสำรอง log สม่ำเสมอ"}, {Value: "BULK_LOGGED", Label: "BULK_LOGGED"}}, Default: "SIMPLE",
			Help: "วิธีเก็บ transaction log ของฐานข้อมูล"},
		{ID: "dbcoll", Label: "เปลี่ยน collation ของฐานข้อมูล", Group: grpDB, Scope: "database", Writes: true, Locks: true, Arg: "collation", Input: "select", Options: colls, Default: def,
			Help: "ALTER DATABASE … COLLATE — มีผลกับคอลัมน์ที่สร้างใหม่ ต้องไม่มีผู้ใช้อื่นเชื่อมต่ออยู่ และจะไม่สำเร็จถ้ามีวัตถุที่ผูกกับ collation เดิม"},
	}, nil
}

func (m *mssqlDialect) ToolSQL(_ context.Context, _ Executor, t Tool, db string, o Object, info *TableInfo, arg string) ([]string, error) {
	arg, err := checkArg(t, arg)
	if err != nil {
		return nil, err
	}
	ref := m.Ref("", o.Schema, o.Name)
	switch t.ID {
	case "check":
		return []string{"DBCC CHECKTABLE (" + msLit(ref) + ") WITH NO_INFOMSGS, TABLERESULTS"}, nil
	case "rebuild":
		return []string{"ALTER INDEX ALL ON " + ref + " REBUILD"}, nil
	case "reorganize":
		return []string{"ALTER INDEX ALL ON " + ref + " REORGANIZE"}, nil
	case "stats":
		if arg == "FULLSCAN" {
			return []string{"UPDATE STATISTICS " + ref + " WITH FULLSCAN"}, nil
		}
		return []string{"UPDATE STATISTICS " + ref}, nil
	case "compress":
		return []string{"ALTER TABLE " + ref + " REBUILD WITH (DATA_COMPRESSION = " + arg + ")"}, nil
	case "reseed":
		col := ""
		for _, c := range info.Columns {
			if c.AutoIncrement {
				col = c.Name
			}
		}
		if col == "" {
			return nil, nil
		}
		// After RESEED v the next row gets v + 1, except in a table that has
		// never had a row (or was truncated), where it gets v itself.
		return []string{"DECLARE @max bigint = (SELECT ISNULL(MAX(" + m.Quote(col) + "), 0) FROM " + ref + ");\n" +
			"IF (SELECT last_value FROM sys.identity_columns WHERE object_id = OBJECT_ID(" + msLit(ref) + ") AND name = " + msLit(col) + ") IS NULL SET @max = @max + 1;\n" +
			"DBCC CHECKIDENT (" + msLit(ref) + ", RESEED, @max) WITH NO_INFOMSGS"}, nil
	case "truncate":
		return []string{"TRUNCATE TABLE " + ref}, nil
	case "empty":
		return []string{"DELETE FROM " + ref}, nil
	case "dbcheck":
		return []string{"DBCC CHECKDB (" + m.Quote(db) + ") WITH NO_INFOMSGS, TABLERESULTS"}, nil
	case "shrink":
		return []string{"DBCC SHRINKDATABASE (" + m.Quote(db) + ")"}, nil
	case "dbstats":
		return []string{"EXEC sp_updatestats"}, nil
	case "recovery":
		return []string{"ALTER DATABASE " + m.Quote(db) + " SET RECOVERY " + arg}, nil
	case "dbcoll":
		// COLLATE needs the database to itself. One batch, so that MULTI_USER
		// comes back even when the change fails.
		q := m.Quote(db)
		return []string{"ALTER DATABASE " + q + " SET SINGLE_USER WITH ROLLBACK IMMEDIATE;\n" +
			"BEGIN TRY ALTER DATABASE " + q + " COLLATE " + arg + "; END TRY\n" +
			"BEGIN CATCH ALTER DATABASE " + q + " SET MULTI_USER; THROW; END CATCH;\n" +
			"ALTER DATABASE " + q + " SET MULTI_USER"}, nil
	}
	return nil, fmt.Errorf("ไม่รู้จักเครื่องมือ %s", t.ID)
}

func (m *mssqlDialect) TableStats(ctx context.Context, ex Executor, db string) ([]TableStat, *DBStat, error) {
	res, err := ex.Exec(ctx, db, []Stmt{
		{SQL: `SELECT s.name AS sch, t.name,
  (SELECT SUM(p.rows) FROM sys.partitions p WHERE p.object_id = t.object_id AND p.index_id IN (0, 1)) AS rows,
  (SELECT SUM(a.total_pages) FROM sys.partitions p JOIN sys.allocation_units a ON a.container_id = p.partition_id WHERE p.object_id = t.object_id) * 8192 AS size,
  (SELECT SUM(a.total_pages - a.used_pages) FROM sys.partitions p JOIN sys.allocation_units a ON a.container_id = p.partition_id WHERE p.object_id = t.object_id) * 8192 AS free,
  (SELECT MAX(p.data_compression_desc) FROM sys.partitions p WHERE p.object_id = t.object_id AND p.index_id IN (0, 1)) AS compression
FROM sys.tables t JOIN sys.schemas s ON s.schema_id = t.schema_id
WHERE t.is_ms_shipped = 0
ORDER BY s.name, t.name`},
		{SQL: `SELECT CAST(SUM(CAST(size AS bigint)) * 8192 AS bigint) AS size,
  CAST(SUM(CAST(size - FILEPROPERTY(name, 'SpaceUsed') AS bigint)) * 8192 AS bigint) AS free,
  CAST(DATABASEPROPERTYEX(DB_NAME(), 'Collation') AS nvarchar(128)) AS coll,
  CAST(DATABASEPROPERTYEX(DB_NAME(), 'Recovery') AS nvarchar(60)) AS recovery
FROM sys.database_files`},
	}, ExecOptions{Limit: -1})
	if err != nil {
		return nil, nil, err
	}
	if res[0].Error != "" {
		return nil, nil, fmt.Errorf("%s", res[0].Error)
	}
	r := &res[0]
	var out []TableStat
	for _, row := range r.Rows {
		st := TableStat{Schema: r.Get(row, "sch"), Name: r.Get(row, "name"), Rows: statInt(r, row, "rows"), Size: statInt(r, row, "size"), Free: statInt(r, row, "free")}
		if c := r.Get(row, "compression"); c != "" && c != "NONE" {
			st.Note = "DATA_COMPRESSION " + c
		}
		out = append(out, st)
	}
	dbs := &DBStat{Size: -1, Free: -1}
	if len(res) > 1 && res[1].Error == "" && len(res[1].Rows) > 0 {
		d := &res[1]
		row := d.Rows[0]
		dbs.Size, dbs.Free, dbs.Collation = statInt(d, row, "size"), statInt(d, row, "free"), d.Get(row, "coll")
		if v := d.Get(row, "recovery"); v != "" {
			dbs.Note = "recovery model " + v
		}
	}
	return out, dbs, nil
}
