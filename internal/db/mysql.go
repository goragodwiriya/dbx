package db

import (
	"context"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type mysqlDialect struct{ maria bool }

func (m *mysqlDialect) Driver() Driver         { return MySQL }
func (m *mysqlDialect) Quote(id string) string { return quoteWith(id, '`') }

func (m *mysqlDialect) Ref(db, _ string, name string) string {
	if db == "" {
		return m.Quote(name)
	}
	return m.Quote(db) + "." + m.Quote(name)
}

var mysqlEscaper = strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\x00", `\0`, "\n", `\n`, "\r", `\r`, "\x1a", `\Z`)

func mysqlStr(s string) string { return "'" + mysqlEscaper.Replace(s) + "'" }

func (m *mysqlDialect) Lit(v any) string {
	switch t := DecodeCell(v).(type) {
	case nil:
		return "NULL"
	case Bin:
		if t.N == 0 {
			return "''"
		}
		return "0x" + strings.ToUpper(hex.EncodeToString(binBytes(t)))
	case string:
		return mysqlStr(t)
	}
	return "NULL"
}

func (m *mysqlDialect) Databases(ctx context.Context, ex Executor) ([]string, error) {
	r, err := Query(ctx, ex, "", "SHOW DATABASES")
	if err != nil {
		return nil, err
	}
	return rowsToStrings(r, 0), nil
}

func (m *mysqlDialect) Objects(ctx context.Context, ex Executor, db string) ([]Object, error) {
	res, err := ex.Exec(ctx, "", []Stmt{
		{SQL: "SHOW FULL TABLES FROM " + m.Quote(db)},
		{SQL: "SELECT ROUTINE_NAME, ROUTINE_TYPE FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA = ? ORDER BY ROUTINE_NAME", Params: []any{db}},
		{SQL: "SELECT TRIGGER_NAME, EVENT_OBJECT_TABLE FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA = ? ORDER BY TRIGGER_NAME", Params: []any{db}},
		{SQL: "SELECT EVENT_NAME FROM information_schema.EVENTS WHERE EVENT_SCHEMA = ? ORDER BY EVENT_NAME", Params: []any{db}},
	}, ExecOptions{Limit: -1})
	if err != nil {
		return nil, err
	}
	if res[0].Error != "" {
		return nil, fmt.Errorf("%s", res[0].Error)
	}
	var out []Object
	for _, row := range res[0].Rows {
		kind := "table"
		if strings.Contains(strings.ToUpper(Str(row[1])), "VIEW") {
			kind = "view"
		}
		out = append(out, Object{Name: Str(row[0]), Kind: kind})
	}
	if len(res) > 1 && res[1].Error == "" {
		for _, row := range res[1].Rows {
			out = append(out, Object{Name: Str(row[0]), Kind: strings.ToLower(Str(row[1]))})
		}
	}
	if len(res) > 2 && res[2].Error == "" {
		for _, row := range res[2].Rows {
			out = append(out, Object{Name: Str(row[0]), Kind: "trigger", Table: Str(row[1])})
		}
	}
	if len(res) > 3 && res[3].Error == "" {
		for _, row := range res[3].Rows {
			out = append(out, Object{Name: Str(row[0]), Kind: "event"})
		}
	}
	return out, nil
}

var (
	reMyFK       = regexp.MustCompile("CONSTRAINT `((?:[^`]|``)+)` FOREIGN KEY \\(([^)]+)\\) REFERENCES ((?:`(?:[^`]|``)+`\\.)?`(?:[^`]|``)+`) \\(([^)]+)\\)((?: ON (?:DELETE|UPDATE) (?:RESTRICT|CASCADE|SET NULL|NO ACTION|SET DEFAULT))*)")
	reMyOnDelete = regexp.MustCompile(`ON DELETE (RESTRICT|CASCADE|SET NULL|NO ACTION|SET DEFAULT)`)
	reMyOnUpdate = regexp.MustCompile(`ON UPDATE (RESTRICT|CASCADE|SET NULL|NO ACTION|SET DEFAULT)`)
	reMyOnUpdTS  = regexp.MustCompile(`(?i)on update [a-z_]+(\(\d*\))?`)
	reMyCurTS    = regexp.MustCompile(`(?i)^(current_timestamp|now|localtime|localtimestamp)(\(\d*\))?$`)
	reBacktick   = regexp.MustCompile("`((?:[^`]|``)+)`")
)

func backtickList(s string) []string {
	var out []string
	for _, m := range reBacktick.FindAllStringSubmatch(s, -1) {
		out = append(out, strings.ReplaceAll(m[1], "``", "`"))
	}
	return out
}

func (m *mysqlDialect) TableInfo(ctx context.Context, ex Executor, db, _ string, name string) (*TableInfo, error) {
	ref := m.Ref(db, "", name)
	colSQL := "SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, COLUMN_DEFAULT, EXTRA, COLUMN_COMMENT, COLLATION_NAME, COLUMN_KEY, GENERATION_EXPRESSION FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? ORDER BY ORDINAL_POSITION"
	stmts := []Stmt{
		{SQL: colSQL, Params: []any{db, name}},
		{SQL: "SHOW INDEX FROM " + ref},
		{SQL: "SHOW CREATE TABLE " + ref},
		{SQL: "SHOW TABLE STATUS FROM " + m.Quote(db) + " WHERE Name = " + mysqlStr(name)},
	}
	res, err := ex.Exec(ctx, "", stmts, ExecOptions{Limit: -1})
	if err != nil {
		return nil, err
	}
	if res[0].Error != "" && strings.Contains(res[0].Error, "GENERATION_EXPRESSION") {
		stmts[0].SQL = strings.Replace(colSQL, "GENERATION_EXPRESSION", "'' AS GENERATION_EXPRESSION", 1)
		if res, err = ex.Exec(ctx, "", stmts, ExecOptions{Limit: -1}); err != nil {
			return nil, err
		}
	}
	for _, r := range res[:3] {
		if r.Error != "" {
			return nil, fmt.Errorf("%s", r.Error)
		}
	}
	t := &TableInfo{DB: db, Name: name, Kind: "table", Rows: -1, Size: -1}
	cols := res[0]
	for _, row := range cols.Rows {
		c := ColumnInfo{
			Name:      Str(row[0]),
			Type:      Str(row[1]),
			Nullable:  Str(row[2]) == "YES",
			Comment:   Str(row[5]),
			Collation: Str(row[6]),
			PK:        Str(row[7]) == "PRI",
			Generated: Str(row[8]),
		}
		extra := Str(row[4])
		lower := strings.ToLower(extra)
		c.AutoIncrement = strings.Contains(lower, "auto_increment")
		c.Stored = strings.Contains(lower, "stored")
		if mt := reMyOnUpdTS.FindString(extra); mt != "" {
			c.Extra = strings.ToLower(mt)
		}
		if row[3] != nil && c.Generated == "" {
			s := Str(row[3])
			if !m.maria {
				switch {
				case strings.Contains(lower, "default_generated") && !reMyCurTS.MatchString(s):
					s = "(" + s + ")"
				case reMyCurTS.MatchString(s):
				default:
					s = mysqlStr(s)
				}
			}
			c.Default = &s
		}
		t.Columns = append(t.Columns, c)
	}
	idx := map[string]*IndexInfo{}
	var order []string
	ir := res[1]
	for _, row := range ir.Rows {
		key := ir.Get(row, "Key_name")
		ix, ok := idx[key]
		if !ok {
			ix = &IndexInfo{Name: key, Primary: key == "PRIMARY", Unique: ir.Get(row, "Non_unique") == "0", Kind: strings.ToUpper(ir.Get(row, "Index_type"))}
			idx[key] = ix
			order = append(order, key)
		}
		col := ir.Get(row, "Column_name")
		if col == "" {
			col = ir.Get(row, "Expression")
		}
		sub, _ := strconv.Atoi(ir.Get(row, "Sub_part"))
		ix.Columns = append(ix.Columns, col)
		ix.Lengths = append(ix.Lengths, sub)
	}
	for _, k := range order {
		ix := *idx[k]
		if ix.Primary {
			t.PK = append([]string{}, ix.Columns...)
		}
		t.Indexes = append(t.Indexes, ix)
	}
	cr := res[2]
	if len(cr.Rows) > 0 {
		if cr.Col("Create View") >= 0 {
			t.Kind = "view"
		}
		ddl := Str(cr.Rows[0][1])
		for _, mt := range reMyFK.FindAllStringSubmatch(ddl, -1) {
			refParts := backtickList(mt[3])
			fk := FKInfo{Name: strings.ReplaceAll(mt[1], "``", "`"), Columns: backtickList(mt[2]), RefColumns: backtickList(mt[4]), OnDelete: "RESTRICT", OnUpdate: "RESTRICT"}
			if len(refParts) == 2 {
				fk.RefSchema, fk.RefTable = refParts[0], refParts[1]
			} else if len(refParts) == 1 {
				fk.RefTable = refParts[0]
			}
			if d := reMyOnDelete.FindStringSubmatch(mt[5]); d != nil {
				fk.OnDelete = d[1]
			}
			if u := reMyOnUpdate.FindStringSubmatch(mt[5]); u != nil {
				fk.OnUpdate = u[1]
			}
			t.FKs = append(t.FKs, fk)
		}
	}
	if len(res) > 3 && res[3].Error == "" && len(res[3].Rows) > 0 {
		sr, row := res[3], res[3].Rows[0]
		t.Engine = sr.Get(row, "Engine")
		t.Collation = sr.Get(row, "Collation")
		if t.Kind != "view" {
			t.Comment = sr.Get(row, "Comment")
		}
		if v, err := strconv.ParseInt(sr.Get(row, "Rows"), 10, 64); err == nil {
			t.Rows = v
		}
		dl, _ := strconv.ParseInt(sr.Get(row, "Data_length"), 10, 64)
		il, _ := strconv.ParseInt(sr.Get(row, "Index_length"), 10, 64)
		if dl+il > 0 {
			t.Size = dl + il
		}
		t.AutoInc, _ = strconv.ParseInt(sr.Get(row, "Auto_increment"), 10, 64)
	}
	return t, nil
}

func (m *mysqlDialect) DDL(ctx context.Context, ex Executor, db string, o Object) (string, error) {
	ref := m.Ref(db, "", o.Name)
	var q, col string
	switch o.Kind {
	case "view":
		q, col = "SHOW CREATE VIEW "+ref, "Create View"
	case "procedure":
		q, col = "SHOW CREATE PROCEDURE "+ref, "Create Procedure"
	case "function":
		q, col = "SHOW CREATE FUNCTION "+ref, "Create Function"
	case "trigger":
		q, col = "SHOW CREATE TRIGGER "+ref, "SQL Original Statement"
	case "event":
		q, col = "SHOW CREATE EVENT "+ref, "Create Event"
	default:
		q, col = "SHOW CREATE TABLE "+ref, "Create Table"
	}
	// Ask from inside the database: MySQL then leaves out the database name
	// for objects in it, so the DDL can be restored into another database.
	r, err := Query(ctx, ex, db, q)
	if err != nil {
		return "", err
	}
	if len(r.Rows) == 0 {
		return "", fmt.Errorf("ไม่พบ %s", o.Name)
	}
	if r.IsNull(r.Rows[0], col) && r.Col(col) >= 0 {
		return "", fmt.Errorf("บัญชีนี้ไม่มีสิทธิ์ดูโค้ดของ %s", o.Name)
	}
	ddl := r.Get(r.Rows[0], col)
	if ddl == "" && len(r.Rows[0]) > 1 {
		ddl = Str(r.Rows[0][1])
	}
	return ddl, nil
}

func (m *mysqlDialect) Identity(t *TableInfo) RowIdent {
	var all []string
	for _, c := range t.Columns {
		if c.Generated == "" {
			all = append(all, c.Name)
		}
	}
	return identityFor(t, RowIdent{Kind: "all", Columns: all, Reason: "ตารางนี้ไม่มีคีย์หลัก จะระบุแถวจากค่าทุกคอลัมน์ (LIMIT 1)"})
}

func (m *mysqlDialect) SelectPage(db string, t *TableInfo, _ RowIdent, where string, order []Order, limit, offset int) string {
	return "SELECT * FROM " + m.Ref(db, "", t.Name) + whereClause(where) + orderClause(m, order) + pageClause(limit, offset)
}

func (m *mysqlDialect) Count(db, _ string, name, where string) string {
	return "SELECT COUNT(*) FROM " + m.Ref(db, "", name) + whereClause(where)
}

var mysqlTypes = []string{
	"int", "int unsigned", "tinyint", "tinyint(1)", "smallint", "mediumint", "bigint", "bigint unsigned",
	"decimal(10,2)", "float", "double", "bit(1)",
	"varchar(255)", "varchar(50)", "char(36)", "tinytext", "text", "mediumtext", "longtext",
	"date", "datetime", "timestamp", "time", "year",
	"enum('a','b')", "set('a','b')", "json",
	"binary(16)", "varbinary(255)", "tinyblob", "blob", "mediumblob", "longblob",
	"geometry", "point",
}

func (m *mysqlDialect) Meta(ctx context.Context, ex Executor) (*DesignMeta, error) {
	res, err := ex.Exec(ctx, "", []Stmt{
		{SQL: "SHOW CHARACTER SET"},
		{SQL: "SHOW COLLATION"},
		{SQL: "SHOW ENGINES"},
		{SQL: "SELECT @@character_set_server, @@default_storage_engine"},
	}, ExecOptions{Limit: -1})
	if err != nil {
		return nil, err
	}
	meta := &DesignMeta{Types: mysqlTypes, CanReorder: true}
	byName := map[string]*Charset{}
	if res[0].Error == "" {
		for _, row := range res[0].Rows {
			cs := &Charset{Name: res[0].Get(row, "Charset"), Default: res[0].Get(row, "Default collation")}
			byName[cs.Name] = cs
		}
	}
	if res[1].Error == "" {
		for _, row := range res[1].Rows {
			if cs := byName[res[1].Get(row, "Charset")]; cs != nil {
				cs.Collations = append(cs.Collations, res[1].Get(row, "Collation"))
			}
		}
	}
	for _, cs := range byName {
		sort.Strings(cs.Collations)
		meta.Charsets = append(meta.Charsets, *cs)
	}
	sort.Slice(meta.Charsets, func(i, j int) bool { return meta.Charsets[i].Name < meta.Charsets[j].Name })
	if res[2].Error == "" {
		for _, row := range res[2].Rows {
			s := strings.ToUpper(res[2].Get(row, "Support"))
			if s == "YES" || s == "DEFAULT" {
				meta.Engines = append(meta.Engines, res[2].Get(row, "Engine"))
			}
		}
	}
	if res[3].Error == "" && len(res[3].Rows) > 0 {
		meta.DefaultCharset = Str(res[3].Rows[0][0])
		meta.DefaultEngine = Str(res[3].Rows[0][1])
	}
	return meta, nil
}

func (m *mysqlDialect) Completion(ctx context.Context, ex Executor, db string) (map[string][]string, error) {
	res, err := ex.Exec(ctx, "", []Stmt{{SQL: "SELECT TABLE_NAME, COLUMN_NAME FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ? ORDER BY TABLE_NAME, ORDINAL_POSITION", Params: []any{db}}}, ExecOptions{Limit: 50000})
	if err != nil {
		return nil, err
	}
	if res[0].Error != "" {
		return nil, fmt.Errorf("%s", res[0].Error)
	}
	out := map[string][]string{}
	for _, row := range res[0].Rows {
		t := Str(row[0])
		out[t] = append(out[t], Str(row[1]))
	}
	return out, nil
}

func (m *mysqlDialect) CreateDatabase(name, charset, collation string) Plan {
	s := "CREATE DATABASE " + m.Quote(name)
	if charset != "" {
		s += " CHARACTER SET " + charset
	}
	if collation != "" {
		s += " COLLATE " + collation
	}
	return Plan{Body: []string{s}}
}

func (m *mysqlDialect) DropDatabase(name string) Plan {
	return Plan{Body: []string{"DROP DATABASE " + m.Quote(name)}}
}

func (m *mysqlDialect) DropObject(db string, o Object) Plan {
	word := map[string]string{"view": "VIEW", "procedure": "PROCEDURE", "function": "FUNCTION", "trigger": "TRIGGER", "event": "EVENT"}[o.Kind]
	if word == "" {
		word = "TABLE"
	}
	return Plan{Body: []string{"DROP " + word + " " + m.Ref(db, "", o.Name)}}
}

func (m *mysqlDialect) Truncate(db, _ string, name string) Plan {
	return Plan{Body: []string{"TRUNCATE TABLE " + m.Ref(db, "", name)}}
}

func (m *mysqlDialect) Rename(db string, o Object, newName string) Plan {
	return Plan{Body: []string{"RENAME TABLE " + m.Ref(db, "", o.Name) + " TO " + m.Ref(db, "", newName)}}
}

func (m *mysqlDialect) CopyTable(db string, t *TableInfo, newName string, withData bool) Plan {
	src, dst := m.Ref(db, "", t.Name), m.Ref(db, "", newName)
	p := Plan{Body: []string{"CREATE TABLE " + dst + " LIKE " + src}}
	if withData {
		var cols []string
		for _, c := range t.Columns {
			if c.Generated == "" {
				cols = append(cols, c.Name)
			}
		}
		list := joinQuoted(m, cols)
		p.Body = append(p.Body, "INSERT INTO "+dst+" ("+list+") SELECT "+list+" FROM "+src)
	}
	return p
}

func mysqlTextual(t string) bool {
	t = strings.ToLower(t)
	if strings.Contains(t, "binary") || strings.Contains(t, "blob") {
		return false
	}
	return strings.Contains(t, "char") || strings.Contains(t, "text") || strings.HasPrefix(t, "enum") || strings.HasPrefix(t, "set")
}

func (m *mysqlDialect) colDef(c ColumnInfo) string {
	s := m.Quote(c.Name) + " " + strings.TrimSpace(c.Type)
	if c.Generated != "" {
		s += " AS (" + c.Generated + ")"
		if c.Stored {
			s += " STORED"
		} else {
			s += " VIRTUAL"
		}
		if c.Comment != "" {
			s += " COMMENT " + mysqlStr(c.Comment)
		}
		return s
	}
	if c.Collation != "" && mysqlTextual(c.Type) {
		s += " COLLATE " + c.Collation
	}
	if c.Nullable {
		s += " NULL"
	} else {
		s += " NOT NULL"
	}
	if c.Default != nil && !c.AutoIncrement {
		s += " DEFAULT " + normalizeDefault(*c.Default, mysqlStr)
	}
	if c.AutoIncrement {
		s += " AUTO_INCREMENT"
	}
	if c.Extra != "" {
		s += " " + strings.ToUpper(c.Extra)
	}
	if c.Comment != "" {
		s += " COMMENT " + mysqlStr(c.Comment)
	}
	return s
}

func (m *mysqlDialect) indexCols(ix IndexInfo) string {
	parts := make([]string, len(ix.Columns))
	for i, c := range ix.Columns {
		parts[i] = m.Quote(c)
		if n := lenAt(ix.Lengths, i); n > 0 {
			parts[i] += "(" + strconv.Itoa(n) + ")"
		}
	}
	return strings.Join(parts, ", ")
}

func (m *mysqlDialect) indexWord(ix IndexInfo) string {
	switch {
	case strings.EqualFold(ix.Kind, "FULLTEXT"):
		return "FULLTEXT INDEX "
	case strings.EqualFold(ix.Kind, "SPATIAL"):
		return "SPATIAL INDEX "
	case ix.Unique:
		return "UNIQUE INDEX "
	}
	return "INDEX "
}

func (m *mysqlDialect) tableOptions(d TableDesign, old *TableInfo) []string {
	var o []string
	if old == nil || d.Engine != old.Engine {
		if d.Engine != "" {
			o = append(o, "ENGINE = "+d.Engine)
		}
	}
	if old == nil || d.Collation != old.Collation {
		if d.Collation != "" {
			o = append(o, "COLLATE = "+d.Collation)
		}
	}
	if old == nil || d.Comment != old.Comment {
		if d.Comment != "" || old != nil {
			o = append(o, "COMMENT = "+mysqlStr(d.Comment))
		}
	}
	return o
}

func (m *mysqlDialect) AlterTable(db string, old *TableInfo, d TableDesign) (Plan, error) {
	if err := validateDesign(d); err != nil {
		return Plan{}, err
	}
	ref := m.Ref(db, "", old.Name)
	kept := map[string]string{} // original name -> new name
	for _, c := range d.Columns {
		if c.OrigName != "" {
			kept[c.OrigName] = c.Name
		}
	}
	var cl []string
	origIdx := map[string]IndexInfo{}
	for _, ix := range old.Indexes {
		if !ix.Primary {
			origIdx[ix.Name] = ix
		}
	}
	newIdx := map[string]IndexDesign{}
	for _, ix := range d.Indexes {
		if ix.OrigName != "" {
			newIdx[ix.OrigName] = ix
		}
	}
	for _, ix := range old.Indexes {
		if ix.Primary {
			continue
		}
		nd, ok := newIdx[ix.Name]
		if !ok || indexChanged(ix, nd.IndexInfo) {
			cl = append(cl, "DROP INDEX "+m.Quote(ix.Name))
		}
	}
	var mappedPK []string
	for _, c := range old.PK {
		mappedPK = append(mappedPK, kept[c])
	}
	newPK := designPK(d)
	pkChanged := !sameStrings(mappedPK, newPK)
	if pkChanged && len(old.PK) > 0 {
		cl = append(cl, "DROP PRIMARY KEY")
	}
	for _, c := range old.Columns {
		if _, ok := kept[c.Name]; !ok {
			cl = append(cl, "DROP COLUMN "+m.Quote(c.Name))
		}
	}
	origPrev := map[string]string{}
	prev := ""
	for _, c := range old.Columns {
		if _, ok := kept[c.Name]; ok {
			origPrev[c.Name] = prev
			prev = c.Name
		}
	}
	for i, c := range d.Columns {
		pos := " FIRST"
		if i > 0 {
			pos = " AFTER " + m.Quote(d.Columns[i-1].Name)
		}
		if c.OrigName == "" {
			cl = append(cl, "ADD COLUMN "+m.colDef(c.ColumnInfo)+pos)
			continue
		}
		oc, _ := findCol(old.Columns, c.OrigName)
		prevKept := ""
		for j := i - 1; j >= 0; j-- {
			if d.Columns[j].OrigName != "" {
				prevKept = d.Columns[j].OrigName
				break
			}
		}
		moved := prevKept != origPrev[c.OrigName]
		if !colChanged(oc, c.ColumnInfo) && !moved {
			continue
		}
		where := ""
		if moved {
			where = pos
		}
		if c.Name != c.OrigName {
			cl = append(cl, "CHANGE COLUMN "+m.Quote(c.OrigName)+" "+m.colDef(c.ColumnInfo)+where)
		} else {
			cl = append(cl, "MODIFY COLUMN "+m.colDef(c.ColumnInfo)+where)
		}
	}
	if pkChanged && len(newPK) > 0 {
		cl = append(cl, "ADD PRIMARY KEY ("+joinQuoted(m, newPK)+")")
	}
	for _, ix := range d.Indexes {
		if ix.OrigName != "" {
			if o, ok := origIdx[ix.OrigName]; ok && !indexChanged(o, ix.IndexInfo) {
				continue
			}
		}
		cl = append(cl, "ADD "+m.indexWord(ix.IndexInfo)+m.Quote(ix.Name)+" ("+m.indexCols(ix.IndexInfo)+")")
	}
	cl = append(cl, m.tableOptions(d, old)...)
	var p Plan
	if len(cl) > 0 {
		p.Body = append(p.Body, "ALTER TABLE "+ref+"\n  "+strings.Join(cl, ",\n  "))
	}
	if d.Name != old.Name {
		p.Body = append(p.Body, "RENAME TABLE "+ref+" TO "+m.Ref(db, "", d.Name))
	}
	return p, nil
}

func (m *mysqlDialect) CreateTable(db string, d TableDesign) (Plan, error) {
	if err := validateDesign(d); err != nil {
		return Plan{}, err
	}
	var lines []string
	for _, c := range d.Columns {
		lines = append(lines, m.colDef(c.ColumnInfo))
	}
	if pk := designPK(d); len(pk) > 0 {
		lines = append(lines, "PRIMARY KEY ("+joinQuoted(m, pk)+")")
	}
	for _, ix := range d.Indexes {
		lines = append(lines, m.indexWord(ix.IndexInfo)+m.Quote(ix.Name)+" ("+m.indexCols(ix.IndexInfo)+")")
	}
	s := "CREATE TABLE " + m.Ref(db, "", d.Name) + " (\n  " + strings.Join(lines, ",\n  ") + "\n)"
	if o := m.tableOptions(d, nil); len(o) > 0 {
		s += " " + strings.Join(o, " ")
	}
	return Plan{Body: []string{s}}, nil
}

func (m *mysqlDialect) ConnIDSQL() string { return "SELECT CONNECTION_ID()" }

func (m *mysqlDialect) CancelSQL(id string) string {
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return ""
	}
	return "KILL QUERY " + id
}

func (m *mysqlDialect) DumpHeader() []string {
	return []string{"SET NAMES utf8mb4", "SET FOREIGN_KEY_CHECKS = 0", "SET SQL_MODE = 'NO_AUTO_VALUE_ON_ZERO'"}
}

func (m *mysqlDialect) DumpFooter() []string { return []string{"SET FOREIGN_KEY_CHECKS = 1"} }

var reDefiner = regexp.MustCompile("(?i)\\s*DEFINER\\s*=\\s*(`[^`]*`|'[^']*'|[^\\s@]+)@(`[^`]*`|'[^']*'|[^\\s]+)")

// StripDefiner removes DEFINER=user@host so a dump loads under another account.
func StripDefiner(ddl string) string { return reDefiner.ReplaceAllString(ddl, "") }

func (m *mysqlDialect) DumpTable(ctx context.Context, ex Executor, db string, t *TableInfo) ([]string, []string, error) {
	ddl, err := m.DDL(ctx, ex, db, Object{Name: t.Name, Kind: "table"})
	if err != nil {
		return nil, nil, err
	}
	return []string{ddl}, nil, nil
}
