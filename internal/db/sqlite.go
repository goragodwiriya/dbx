package db

import (
	"context"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type sqliteDialect struct{}

func (s *sqliteDialect) Driver() Driver         { return SQLite }
func (s *sqliteDialect) Quote(id string) string { return quoteWith(id, '"') }

func (s *sqliteDialect) Ref(db, _ string, name string) string {
	if db == "" || db == "main" {
		return s.Quote(name)
	}
	return s.Quote(db) + "." + s.Quote(name)
}

func (s *sqliteDialect) schemaPrefix(db string) string {
	if db == "" {
		db = "main"
	}
	return s.Quote(db) + "."
}

func (s *sqliteDialect) Lit(v any) string {
	switch t := DecodeCell(v).(type) {
	case nil:
		return "NULL"
	case Bin:
		return "X'" + hex.EncodeToString(binBytes(t)) + "'"
	case string:
		return stdLit(t)
	}
	return "NULL"
}

func (s *sqliteDialect) Databases(ctx context.Context, ex Executor) ([]string, error) {
	r, err := Query(ctx, ex, "", "PRAGMA database_list")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, row := range r.Rows {
		if n := r.Get(row, "name"); n != "temp" {
			out = append(out, n)
		}
	}
	return out, nil
}

func (s *sqliteDialect) Objects(ctx context.Context, ex Executor, db string) ([]Object, error) {
	r, err := Query(ctx, ex, db, "SELECT type, name, tbl_name FROM "+s.schemaPrefix(db)+"sqlite_master WHERE type IN ('table','view','trigger') AND name NOT LIKE 'sqlite\\_%' ESCAPE '\\' ORDER BY name")
	if err != nil {
		return nil, err
	}
	var out []Object
	for _, row := range r.Rows {
		o := Object{Kind: Str(row[0]), Name: Str(row[1])}
		if o.Kind == "trigger" {
			o.Table = Str(row[2])
		}
		out = append(out, o)
	}
	return out, nil
}

var reAutoinc = regexp.MustCompile(`(?i)\bAUTOINCREMENT\b`)
var reWithoutRowid = regexp.MustCompile(`(?i)\bWITHOUT\s+ROWID\b`)

func (s *sqliteDialect) TableInfo(ctx context.Context, ex Executor, db, _ string, name string) (*TableInfo, error) {
	pfx := s.schemaPrefix(db)
	qn := s.Quote(name)
	res, err := ex.Exec(ctx, db, []Stmt{
		{SQL: "PRAGMA " + pfx + "table_info(" + qn + ")"},
		{SQL: "PRAGMA " + pfx + "index_list(" + qn + ")"},
		{SQL: "PRAGMA " + pfx + "foreign_key_list(" + qn + ")"},
		{SQL: "SELECT type, name, sql FROM " + pfx + "sqlite_master WHERE tbl_name = ? AND type IN ('table','view','index','trigger') ORDER BY type = 'table' DESC, name", Params: []any{name}},
	}, ExecOptions{Limit: -1})
	if err != nil {
		return nil, err
	}
	for _, r := range res {
		if r.Error != "" {
			return nil, fmt.Errorf("%s", r.Error)
		}
	}
	t := &TableInfo{DB: db, Name: name, Kind: "table", Rows: -1, Size: -1}
	var tableSQL string
	idxSQL := map[string]string{}
	mr := res[3]
	for _, row := range mr.Rows {
		switch Str(row[0]) {
		case "table":
			tableSQL = Str(row[2])
		case "view":
			t.Kind = "view"
			tableSQL = Str(row[2])
		case "index":
			idxSQL[Str(row[1])] = Str(row[2])
		case "trigger":
			t.Triggers = append(t.Triggers, Str(row[2]))
		}
	}
	if tableSQL == "" && len(res[0].Rows) == 0 {
		return nil, fmt.Errorf("ไม่พบตาราง %s", name)
	}
	t.WithoutRow = reWithoutRowid.MatchString(tableSQL)
	ci := res[0]
	type pkc struct {
		name string
		pos  int
	}
	var pks []pkc
	for _, row := range ci.Rows {
		c := ColumnInfo{Name: ci.Get(row, "name"), Type: ci.Get(row, "type"), Nullable: ci.Get(row, "notnull") == "0"}
		if !ci.IsNull(row, "dflt_value") {
			d := ci.Get(row, "dflt_value")
			c.Default = &d
		}
		if pos, _ := strconv.Atoi(ci.Get(row, "pk")); pos > 0 {
			c.PK = true
			pks = append(pks, pkc{c.Name, pos})
		}
		t.Columns = append(t.Columns, c)
	}
	for i := 1; i <= len(pks); i++ {
		for _, p := range pks {
			if p.pos == i {
				t.PK = append(t.PK, p.name)
			}
		}
	}
	if len(t.PK) == 1 && reAutoinc.MatchString(tableSQL) {
		for i := range t.Columns {
			if t.Columns[i].Name == t.PK[0] {
				t.Columns[i].AutoIncrement = true
			}
		}
	}
	var infoStmts []Stmt
	var names []string
	il := res[1]
	origins := map[string]string{}
	uniques := map[string]bool{}
	for _, row := range il.Rows {
		n := il.Get(row, "name")
		origins[n] = il.Get(row, "origin")
		uniques[n] = il.Get(row, "unique") == "1"
		names = append(names, n)
		infoStmts = append(infoStmts, Stmt{SQL: "PRAGMA " + pfx + "index_info(" + s.Quote(n) + ")"})
	}
	if len(infoStmts) > 0 {
		ir, err := ex.Exec(ctx, db, infoStmts, ExecOptions{Limit: -1})
		if err != nil {
			return nil, err
		}
		for i, r := range ir {
			ix := IndexInfo{Name: names[i], Unique: uniques[names[i]], Def: idxSQL[names[i]]}
			switch origins[names[i]] {
			case "pk":
				ix.Primary = true
			case "u":
				ix.Constraint = "unique"
			}
			for _, row := range r.Rows {
				ix.Columns = append(ix.Columns, r.Get(row, "name"))
			}
			if !ix.Primary {
				t.Indexes = append(t.Indexes, ix)
			}
		}
	}
	fk := res[2]
	byID := map[string]*FKInfo{}
	var fkOrder []string
	for _, row := range fk.Rows {
		id := fk.Get(row, "id")
		f, ok := byID[id]
		if !ok {
			f = &FKInfo{Name: "fk_" + id, RefTable: fk.Get(row, "table"), OnDelete: fk.Get(row, "on_delete"), OnUpdate: fk.Get(row, "on_update")}
			byID[id] = f
			fkOrder = append(fkOrder, id)
		}
		f.Columns = append(f.Columns, fk.Get(row, "from"))
		f.RefColumns = append(f.RefColumns, fk.Get(row, "to"))
	}
	for _, id := range fkOrder {
		t.FKs = append(t.FKs, *byID[id])
	}
	t.Checks = []Constraint{{Name: name, Kind: "sql", Def: tableSQL}}
	return t, nil
}

func (s *sqliteDialect) DDL(ctx context.Context, ex Executor, db string, o Object) (string, error) {
	r, err := Query(ctx, ex, db, "SELECT sql FROM "+s.schemaPrefix(db)+"sqlite_master WHERE (name = ? OR (tbl_name = ? AND type IN ('index','trigger') AND ? = 'table')) AND sql IS NOT NULL ORDER BY type = 'table' DESC, type = 'view' DESC, type = 'index' DESC, name", o.Name, o.Name, o.Kind)
	if err != nil {
		return "", err
	}
	var parts []string
	for _, row := range r.Rows {
		parts = append(parts, Str(row[0])+";")
	}
	if len(parts) == 0 {
		return "", fmt.Errorf("ไม่พบ %s", o.Name)
	}
	return strings.Join(parts, "\n\n"), nil
}

func (s *sqliteDialect) Identity(t *TableInfo) RowIdent {
	if t.WithoutRow && len(t.PK) == 0 {
		return RowIdent{Kind: "none", Reason: "ตาราง WITHOUT ROWID ที่ไม่มีคีย์หลัก"}
	}
	return identityFor(t, RowIdent{Kind: "rowid", Hidden: "__dbx_rowid", Expr: "rowid"})
}

func (s *sqliteDialect) SelectPage(db string, t *TableInfo, id RowIdent, where string, order []Order, limit, offset int) string {
	sel := "*"
	if id.Kind == "rowid" {
		sel = "rowid AS " + s.Quote(id.Hidden) + ", *"
	}
	return "SELECT " + sel + " FROM " + s.Ref(db, "", t.Name) + whereClause(where) + orderClause(s, order) + pageClause(limit, offset)
}

func (s *sqliteDialect) Count(db, _ string, name, where string) string {
	return "SELECT COUNT(*) FROM " + s.Ref(db, "", name) + whereClause(where)
}

var sqliteTypes = []string{"INTEGER", "TEXT", "REAL", "NUMERIC", "BLOB", "VARCHAR(255)", "BOOLEAN", "DATE", "DATETIME", "DECIMAL(10,2)", "JSON"}

func (s *sqliteDialect) Meta(ctx context.Context, ex Executor) (*DesignMeta, error) {
	return &DesignMeta{Types: sqliteTypes, CanReorder: true}, nil
}

func (s *sqliteDialect) Completion(ctx context.Context, ex Executor, db string) (map[string][]string, error) {
	objs, err := s.Objects(ctx, ex, db)
	if err != nil {
		return nil, err
	}
	var stmts []Stmt
	var names []string
	for _, o := range objs {
		if o.Kind == "table" || o.Kind == "view" {
			names = append(names, o.Name)
			stmts = append(stmts, Stmt{SQL: "PRAGMA " + s.schemaPrefix(db) + "table_info(" + s.Quote(o.Name) + ")"})
		}
	}
	out := map[string][]string{}
	if len(stmts) == 0 {
		return out, nil
	}
	res, err := ex.Exec(ctx, db, stmts, ExecOptions{Limit: -1})
	if err != nil {
		return nil, err
	}
	for i, r := range res {
		cols := []string{}
		for _, row := range r.Rows {
			cols = append(cols, r.Get(row, "name"))
		}
		out[names[i]] = cols
	}
	return out, nil
}

func (s *sqliteDialect) CreateDatabase(name, _, _ string) Plan {
	return Plan{Note: "SQLite เก็บหนึ่งฐานข้อมูลต่อหนึ่งไฟล์ ให้สร้างการเชื่อมต่อใหม่ที่ชี้ไปยังไฟล์ใหม่แทน"}
}

func (s *sqliteDialect) DropDatabase(name string) Plan {
	return Plan{Note: "SQLite เก็บหนึ่งฐานข้อมูลต่อหนึ่งไฟล์ ลบไฟล์นั้นทิ้งแทน"}
}

func (s *sqliteDialect) DropObject(db string, o Object) Plan {
	word := map[string]string{"view": "VIEW", "trigger": "TRIGGER", "index": "INDEX"}[o.Kind]
	if word == "" {
		word = "TABLE"
	}
	return Plan{Body: []string{"DROP " + word + " " + s.Ref(db, "", o.Name)}}
}

func (s *sqliteDialect) Truncate(db, _ string, name string) Plan {
	return Plan{Body: []string{"DELETE FROM " + s.Ref(db, "", name)}, Tx: true}
}

func (s *sqliteDialect) Rename(db string, o Object, newName string) Plan {
	if o.Kind != "table" {
		return Plan{Note: "SQLite เปลี่ยนชื่อได้เฉพาะตาราง"}
	}
	return Plan{Body: []string{"ALTER TABLE " + s.Ref(db, "", o.Name) + " RENAME TO " + s.Quote(newName)}}
}

func designFromTable(t *TableInfo) TableDesign {
	d := TableDesign{Name: t.Name, Schema: t.Schema, Comment: t.Comment, Engine: t.Engine, Collation: t.Collation}
	for _, c := range t.Columns {
		d.Columns = append(d.Columns, ColumnDesign{ColumnInfo: c, OrigName: c.Name})
	}
	for _, ix := range t.Indexes {
		if !ix.Primary {
			d.Indexes = append(d.Indexes, IndexDesign{IndexInfo: ix, OrigName: ix.Name})
		}
	}
	return d
}

func (s *sqliteDialect) CopyTable(db string, t *TableInfo, newName string, withData bool) Plan {
	d := designFromTable(t)
	d.Name = newName
	d.Indexes = nil
	create := s.createSQL(db, d, t.FKs, nil)
	p := Plan{Body: []string{create}, Tx: true}
	if withData {
		var cols []string
		for _, c := range t.Columns {
			cols = append(cols, c.Name)
		}
		list := joinQuoted(s, cols)
		p.Body = append(p.Body, "INSERT INTO "+s.Ref(db, "", newName)+" ("+list+") SELECT "+list+" FROM "+s.Ref(db, "", t.Name))
	}
	return p
}

func (s *sqliteDialect) colDef(c ColumnInfo, inlinePK bool) string {
	out := s.Quote(c.Name)
	if t := strings.TrimSpace(c.Type); t != "" {
		out += " " + t
	}
	if inlinePK {
		out += " PRIMARY KEY"
		if c.AutoIncrement {
			out += " AUTOINCREMENT"
		}
	}
	if !c.Nullable && !inlinePK {
		out += " NOT NULL"
	}
	if c.Default != nil {
		out += " DEFAULT " + normalizeDefault(*c.Default, stdLit)
	}
	if c.Collation != "" {
		out += " COLLATE " + c.Collation
	}
	return out
}

// createSQL writes CREATE TABLE for a design. rename maps original column
// names to new ones so foreign keys follow renamed columns.
func (s *sqliteDialect) createSQL(db string, d TableDesign, fks []FKInfo, rename map[string]string) string {
	pk := designPK(d)
	var lines []string
	for _, c := range d.Columns {
		inline := len(pk) == 1 && c.PK
		lines = append(lines, s.colDef(c.ColumnInfo, inline))
	}
	if len(pk) > 1 {
		lines = append(lines, "PRIMARY KEY ("+joinQuoted(s, pk)+")")
	}
	for _, f := range fks {
		cols := make([]string, 0, len(f.Columns))
		ok := true
		for _, c := range f.Columns {
			n := c
			if rename != nil {
				var found bool
				n, found = rename[c]
				if !found {
					ok = false
					break
				}
			}
			cols = append(cols, n)
		}
		if !ok {
			continue
		}
		line := "FOREIGN KEY (" + joinQuoted(s, cols) + ") REFERENCES " + s.Quote(f.RefTable) + " (" + joinQuoted(s, f.RefColumns) + ")"
		if f.OnDelete != "" && f.OnDelete != "NO ACTION" {
			line += " ON DELETE " + f.OnDelete
		}
		if f.OnUpdate != "" && f.OnUpdate != "NO ACTION" {
			line += " ON UPDATE " + f.OnUpdate
		}
		lines = append(lines, line)
	}
	return "CREATE TABLE " + s.Ref(db, "", d.Name) + " (\n  " + strings.Join(lines, ",\n  ") + "\n)"
}

func (s *sqliteDialect) indexSQL(db, table string, ix IndexInfo) string {
	u := ""
	if ix.Unique {
		u = "UNIQUE "
	}
	return "CREATE " + u + "INDEX " + s.Ref(db, "", ix.Name) + " ON " + s.Quote(table) + " (" + joinQuoted(s, ix.Columns) + ")"
}

func (s *sqliteDialect) AlterTable(db string, old *TableInfo, d TableDesign) (Plan, error) {
	if err := validateDesign(d); err != nil {
		return Plan{}, err
	}
	kept := map[string]string{}
	for _, c := range d.Columns {
		if c.OrigName != "" {
			kept[c.OrigName] = c.Name
		}
	}
	// Can the change be done with plain ALTER TABLE statements?
	simple := true
	var mappedPK []string
	for _, c := range old.PK {
		mappedPK = append(mappedPK, kept[c])
	}
	if !sameStrings(mappedPK, designPK(d)) {
		simple = false
	}
	for _, c := range old.Columns {
		if _, ok := kept[c.Name]; !ok {
			simple = false
		}
	}
	keptOrder := []string{}
	for _, c := range d.Columns {
		if c.OrigName != "" {
			keptOrder = append(keptOrder, c.OrigName)
		}
	}
	origOrder := []string{}
	for _, c := range old.Columns {
		if _, ok := kept[c.Name]; ok {
			origOrder = append(origOrder, c.Name)
		}
	}
	if !sameStrings(keptOrder, origOrder) {
		simple = false
	}
	seenNew := false
	for _, c := range d.Columns {
		if c.OrigName == "" {
			seenNew = true
			if c.PK || (!c.Nullable && c.Default == nil) || (c.Default != nil && strings.HasPrefix(strings.TrimSpace(*c.Default), "(")) {
				simple = false
			}
			continue
		}
		if seenNew {
			simple = false // a new column must go at the end
		}
		oc, _ := findCol(old.Columns, c.OrigName)
		probe := c.ColumnInfo
		probe.Name = oc.Name
		if colChanged(oc, probe) {
			simple = false
		}
	}
	for _, ix := range old.Indexes {
		if ix.Constraint == "unique" {
			found := false
			for _, nd := range d.Indexes {
				if nd.OrigName == ix.Name && !indexChanged(ix, nd.IndexInfo) {
					found = true
				}
			}
			if !found {
				simple = false
			}
		}
	}
	origIdx := map[string]IndexInfo{}
	for _, ix := range old.Indexes {
		origIdx[ix.Name] = ix
	}
	newName := d.Name
	if simple {
		var st []string
		ref := s.Ref(db, "", old.Name)
		newIdx := map[string]IndexDesign{}
		for _, ix := range d.Indexes {
			if ix.OrigName != "" {
				newIdx[ix.OrigName] = ix
			}
		}
		for _, ix := range old.Indexes {
			if ix.Constraint != "" {
				continue
			}
			if nd, ok := newIdx[ix.Name]; !ok || indexChanged(ix, nd.IndexInfo) {
				st = append(st, "DROP INDEX "+s.Ref(db, "", ix.Name))
			}
		}
		for _, c := range d.Columns {
			if c.OrigName != "" && c.OrigName != c.Name {
				st = append(st, "ALTER TABLE "+ref+" RENAME COLUMN "+s.Quote(c.OrigName)+" TO "+s.Quote(c.Name))
			}
		}
		for _, c := range d.Columns {
			if c.OrigName == "" {
				st = append(st, "ALTER TABLE "+ref+" ADD COLUMN "+s.colDef(c.ColumnInfo, false))
			}
		}
		if newName != old.Name {
			st = append(st, "ALTER TABLE "+ref+" RENAME TO "+s.Quote(newName))
		}
		for _, ix := range d.Indexes {
			if o, ok := origIdx[ix.OrigName]; ok && ix.OrigName != "" && !indexChanged(o, ix.IndexInfo) {
				continue
			}
			st = append(st, s.indexSQL(db, newName, ix.IndexInfo))
		}
		return Plan{Body: st, Tx: true}, nil
	}
	// Rebuild: the procedure from the SQLite manual (section 7 of lang_altertable).
	tmp := "_dbx_new_" + old.Name
	td := d
	td.Name = tmp
	var newCols, oldCols []string
	for _, c := range d.Columns {
		if c.OrigName != "" {
			newCols = append(newCols, c.Name)
			oldCols = append(oldCols, c.OrigName)
		}
	}
	body := []string{
		s.createSQL(db, td, old.FKs, kept),
		"INSERT INTO " + s.Ref(db, "", tmp) + " (" + joinQuoted(s, newCols) + ") SELECT " + joinQuoted(s, oldCols) + " FROM " + s.Ref(db, "", old.Name),
		"DROP TABLE " + s.Ref(db, "", old.Name),
		"ALTER TABLE " + s.Ref(db, "", tmp) + " RENAME TO " + s.Quote(newName),
	}
	for _, ix := range d.Indexes {
		body = append(body, s.indexSQL(db, newName, ix.IndexInfo))
	}
	body = append(body, old.Triggers...)
	return Plan{
		Pre:  []string{"PRAGMA foreign_keys = OFF", "PRAGMA legacy_alter_table = ON"},
		Body: body,
		Post: []string{"PRAGMA legacy_alter_table = OFF", "PRAGMA foreign_keys = ON"},
		Tx:   true,
		Note: "SQLite เปลี่ยนคอลัมน์ตรงๆ ไม่ได้ จึงสร้างตารางใหม่ คัดลอกข้อมูล แล้วสลับชื่อ (ดัชนีและทริกเกอร์ถูกสร้างคืนให้)",
	}, nil
}

func (s *sqliteDialect) CreateTable(db string, d TableDesign) (Plan, error) {
	if err := validateDesign(d); err != nil {
		return Plan{}, err
	}
	st := []string{s.createSQL(db, d, nil, nil)}
	for _, ix := range d.Indexes {
		st = append(st, s.indexSQL(db, d.Name, ix.IndexInfo))
	}
	return Plan{Body: st, Tx: true}, nil
}

func (s *sqliteDialect) ConnIDSQL() string         { return "" }
func (s *sqliteDialect) CancelSQL(_ string) string { return "" }
func (s *sqliteDialect) DumpHeader() []string      { return []string{"PRAGMA foreign_keys = OFF"} }
func (s *sqliteDialect) DumpFooter() []string      { return []string{"PRAGMA foreign_keys = ON"} }

func (s *sqliteDialect) DumpTable(ctx context.Context, ex Executor, db string, t *TableInfo) ([]string, []string, error) {
	var create []string
	for _, k := range t.Checks {
		if k.Kind == "sql" && k.Def != "" {
			create = append(create, k.Def)
		}
	}
	for _, ix := range t.Indexes {
		if ix.Def != "" {
			create = append(create, ix.Def)
		}
	}
	return create, t.Triggers, nil
}
