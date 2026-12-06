package db

import (
	"context"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

type pgDialect struct{}

func (p *pgDialect) Driver() Driver         { return Postgres }
func (p *pgDialect) Quote(id string) string { return quoteWith(id, '"') }

func (p *pgDialect) Ref(_ string, schema, name string) string {
	if schema == "" {
		return p.Quote(name)
	}
	return p.Quote(schema) + "." + p.Quote(name)
}

func (p *pgDialect) Lit(v any) string {
	switch t := DecodeCell(v).(type) {
	case nil:
		return "NULL"
	case Bin:
		return "'\\x" + hex.EncodeToString(binBytes(t)) + "'::bytea"
	case string:
		return stdLit(t)
	}
	return "NULL"
}

func (p *pgDialect) regclass(schema, name string) string {
	if schema == "" {
		schema = "public"
	}
	return p.Ref("", schema, name)
}

func (p *pgDialect) Databases(ctx context.Context, ex Executor) ([]string, error) {
	r, err := Query(ctx, ex, "", "SELECT datname FROM pg_database WHERE NOT datistemplate AND datallowconn ORDER BY datname")
	if err != nil {
		return nil, err
	}
	return rowsToStrings(r, 0), nil
}

const pgUserSchemas = "n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg\\_toast%' AND n.nspname NOT LIKE 'pg\\_temp%'"

func (p *pgDialect) Objects(ctx context.Context, ex Executor, db string) ([]Object, error) {
	res, err := ex.Exec(ctx, db, []Stmt{
		{SQL: "SELECT n.nspname, c.relname, c.relkind::text, obj_description(c.oid, 'pg_class') FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r','p','v','m','f','S') AND " + pgUserSchemas + " AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = c.oid AND d.deptype = 'e') ORDER BY 1, 2"},
		{SQL: "SELECT n.nspname, p.proname, p.prokind::text, pg_get_function_identity_arguments(p.oid), p.oid::text FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE p.prokind IN ('f','p') AND " + pgUserSchemas + " AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = p.oid AND d.deptype = 'e') ORDER BY 1, 2"},
		{SQL: "SELECT n.nspname FROM pg_namespace n WHERE " + pgUserSchemas + " ORDER BY 1"},
		{SQL: "SELECT n.nspname, t.tgname, c.relname FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE NOT t.tgisinternal AND " + pgUserSchemas + " ORDER BY 1, 2"},
	}, ExecOptions{Limit: -1})
	if err != nil {
		return nil, err
	}
	if res[0].Error != "" {
		return nil, fmt.Errorf("%s", res[0].Error)
	}
	var out []Object
	if res[2].Error == "" {
		for _, row := range res[2].Rows {
			out = append(out, Object{Schema: Str(row[0]), Name: Str(row[0]), Kind: "schema"})
		}
	}
	kinds := map[string]string{"r": "table", "p": "table", "f": "table", "v": "view", "m": "matview", "S": "sequence"}
	for _, row := range res[0].Rows {
		out = append(out, Object{Schema: Str(row[0]), Name: Str(row[1]), Kind: kinds[Str(row[2])], Comment: Str(row[3])})
	}
	if res[1].Error == "" {
		for _, row := range res[1].Rows {
			kind := "function"
			if Str(row[2]) == "p" {
				kind = "procedure"
			}
			out = append(out, Object{Schema: Str(row[0]), Name: Str(row[1]), Kind: kind, Args: Str(row[3]), Ident: Str(row[4])})
		}
	}
	if res[3].Error == "" {
		for _, row := range res[3].Rows {
			out = append(out, Object{Schema: Str(row[0]), Name: Str(row[1]), Kind: "trigger", Table: Str(row[2])})
		}
	}
	return out, nil
}

var pgFKAction = map[string]string{"a": "NO ACTION", "r": "RESTRICT", "c": "CASCADE", "n": "SET NULL", "d": "SET DEFAULT"}

func (p *pgDialect) TableInfo(ctx context.Context, ex Executor, db, schema, name string) (*TableInfo, error) {
	if schema == "" {
		schema = "public"
	}
	rc := p.regclass(schema, name)
	res, err := ex.Exec(ctx, db, []Stmt{
		{SQL: `SELECT a.attname, format_type(a.atttypid, a.atttypmod), NOT a.attnotnull, pg_get_expr(ad.adbin, ad.adrelid),
  a.attidentity::text, a.attgenerated::text, col_description(a.attrelid, a.attnum),
  CASE WHEN a.attcollation <> t.typcollation THEN co.collname END
FROM pg_attribute a
JOIN pg_type t ON t.oid = a.atttypid
LEFT JOIN pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
LEFT JOIN pg_collation co ON co.oid = a.attcollation
WHERE a.attrelid = ?::regclass AND a.attnum > 0 AND NOT a.attisdropped
ORDER BY a.attnum`, Params: []any{rc}},
		{SQL: `SELECT i.relname, ix.indisunique, ix.indisprimary, pg_get_indexdef(ix.indexrelid), am.amname,
  ARRAY(SELECT pg_get_indexdef(ix.indexrelid, k + 1, true) FROM generate_subscripts(ix.indkey, 1) AS k ORDER BY k)::text,
  con.conname
FROM pg_index ix
JOIN pg_class i ON i.oid = ix.indexrelid
JOIN pg_am am ON am.oid = i.relam
LEFT JOIN pg_constraint con ON con.conindid = ix.indexrelid AND con.contype IN ('p','u','x')
WHERE ix.indrelid = ?::regclass
ORDER BY ix.indisprimary DESC, i.relname`, Params: []any{rc}},
		{SQL: `SELECT con.conname,
  ARRAY(SELECT a.attname FROM unnest(con.conkey) WITH ORDINALITY k(n, o) JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.n ORDER BY k.o)::text,
  fn.nspname, fc.relname,
  ARRAY(SELECT a.attname FROM unnest(con.confkey) WITH ORDINALITY k(n, o) JOIN pg_attribute a ON a.attrelid = con.confrelid AND a.attnum = k.n ORDER BY k.o)::text,
  con.confdeltype::text, con.confupdtype::text
FROM pg_constraint con
JOIN pg_class fc ON fc.oid = con.confrelid
JOIN pg_namespace fn ON fn.oid = fc.relnamespace
WHERE con.conrelid = ?::regclass AND con.contype = 'f'
ORDER BY con.conname`, Params: []any{rc}},
		{SQL: "SELECT c.relkind::text, obj_description(c.oid, 'pg_class'), c.reltuples::bigint, pg_total_relation_size(c.oid) FROM pg_class c WHERE c.oid = ?::regclass", Params: []any{rc}},
		{SQL: "SELECT conname, contype::text, pg_get_constraintdef(oid, true) FROM pg_constraint WHERE conrelid = ?::regclass AND contype IN ('p','u','c','f','x') ORDER BY CASE contype WHEN 'p' THEN 0 WHEN 'u' THEN 1 WHEN 'c' THEN 2 WHEN 'f' THEN 3 ELSE 4 END, conname", Params: []any{rc}},
	}, ExecOptions{Limit: -1})
	if err != nil {
		return nil, err
	}
	for _, r := range res {
		if r.Error != "" {
			return nil, fmt.Errorf("%s", r.Error)
		}
	}
	t := &TableInfo{DB: db, Schema: schema, Name: name, Kind: "table", Rows: -1, Size: -1}
	for _, row := range res[0].Rows {
		c := ColumnInfo{Name: Str(row[0]), Type: Str(row[1]), Nullable: Str(row[2]) == "true" || Str(row[2]) == "t" || Str(row[2]) == "1", Comment: Str(row[6]), Collation: Str(row[7])}
		def := row[3]
		switch Str(row[4]) {
		case "a":
			c.AutoIncrement, c.Extra = true, "GENERATED ALWAYS AS IDENTITY"
		case "d":
			c.AutoIncrement, c.Extra = true, "GENERATED BY DEFAULT AS IDENTITY"
		}
		if Str(row[5]) == "s" {
			c.Generated, c.Stored = Str(def), true
		} else if def != nil {
			s := Str(def)
			c.Default = &s
			if strings.HasPrefix(s, "nextval(") {
				c.AutoIncrement = true
			}
		}
		t.Columns = append(t.Columns, c)
	}
	for _, row := range res[1].Rows {
		ix := IndexInfo{Name: Str(row[0]), Unique: isTrue(row[1]), Primary: isTrue(row[2]), Def: Str(row[3]), Kind: Str(row[4]), Columns: parsePGArray(Str(row[5])), Constraint: Str(row[6])}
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
		t.Indexes = append(t.Indexes, ix)
	}
	for _, row := range res[2].Rows {
		t.FKs = append(t.FKs, FKInfo{Name: Str(row[0]), Columns: parsePGArray(Str(row[1])), RefSchema: Str(row[2]), RefTable: Str(row[3]), RefColumns: parsePGArray(Str(row[4])), OnDelete: pgFKAction[Str(row[5])], OnUpdate: pgFKAction[Str(row[6])]})
	}
	if len(res[3].Rows) > 0 {
		row := res[3].Rows[0]
		switch Str(row[0]) {
		case "v":
			t.Kind = "view"
		case "m":
			t.Kind = "matview"
		}
		t.Comment = Str(row[1])
		if n, err := strconv.ParseInt(Str(row[2]), 10, 64); err == nil && n >= 0 {
			t.Rows = n
		}
		t.Size, _ = strconv.ParseInt(Str(row[3]), 10, 64)
	}
	for _, row := range res[4].Rows {
		t.Checks = append(t.Checks, Constraint{Name: Str(row[0]), Kind: Str(row[1]), Def: Str(row[2])})
	}
	return t, nil
}

func isTrue(v any) bool {
	s := strings.ToLower(Str(v))
	return s == "true" || s == "t" || s == "1"
}

func (p *pgDialect) colDef(c ColumnInfo, forCreate bool) string {
	s := p.Quote(c.Name) + " " + strings.TrimSpace(c.Type)
	if c.Collation != "" {
		s += " COLLATE " + p.Quote(c.Collation)
	}
	if c.Generated != "" {
		return s + " GENERATED ALWAYS AS (" + c.Generated + ") STORED"
	}
	hasSerial := (c.Default != nil && strings.HasPrefix(*c.Default, "nextval(")) || strings.HasSuffix(strings.ToLower(strings.TrimSpace(c.Type)), "serial")
	switch {
	case c.Extra != "":
		s += " " + c.Extra
	case c.AutoIncrement && !hasSerial:
		s += " GENERATED BY DEFAULT AS IDENTITY"
	}
	if c.Default != nil && (c.Extra == "" && !(c.AutoIncrement && !hasSerial)) {
		s += " DEFAULT " + normalizeDefault(*c.Default, stdLit)
	}
	if !c.Nullable {
		s += " NOT NULL"
	}
	_ = forCreate
	return s
}

func (p *pgDialect) tableDDL(t *TableInfo) string {
	ref := p.Ref("", t.Schema, t.Name)
	var lines []string
	for _, c := range t.Columns {
		lines = append(lines, p.colDef(c, true))
	}
	for _, k := range t.Checks {
		lines = append(lines, "CONSTRAINT "+p.Quote(k.Name)+" "+k.Def)
	}
	var b strings.Builder
	b.WriteString("CREATE TABLE " + ref + " (\n  " + strings.Join(lines, ",\n  ") + "\n);\n")
	for _, ix := range t.Indexes {
		if ix.Constraint == "" && ix.Def != "" {
			b.WriteString(ix.Def + ";\n")
		}
	}
	if t.Comment != "" {
		b.WriteString("COMMENT ON TABLE " + ref + " IS " + stdLit(t.Comment) + ";\n")
	}
	for _, c := range t.Columns {
		if c.Comment != "" {
			b.WriteString("COMMENT ON COLUMN " + ref + "." + p.Quote(c.Name) + " IS " + stdLit(c.Comment) + ";\n")
		}
	}
	return b.String()
}

func (p *pgDialect) DDL(ctx context.Context, ex Executor, db string, o Object) (string, error) {
	schema := o.Schema
	if schema == "" {
		schema = "public"
	}
	ref := p.Ref("", schema, o.Name)
	one := func(q string, params ...any) (string, error) {
		r, err := Query(ctx, ex, db, q, params...)
		if err != nil {
			return "", err
		}
		if len(r.Rows) == 0 {
			return "", fmt.Errorf("ไม่พบ %s", o.Name)
		}
		return Str(r.Rows[0][0]), nil
	}
	switch o.Kind {
	case "view":
		def, err := one("SELECT pg_get_viewdef(?::regclass, true)", ref)
		return "CREATE OR REPLACE VIEW " + ref + " AS\n" + def, err
	case "matview":
		def, err := one("SELECT pg_get_viewdef(?::regclass, true)", ref)
		return "CREATE MATERIALIZED VIEW " + ref + " AS\n" + def, err
	case "function", "procedure":
		return one("SELECT pg_get_functiondef(?::oid)", o.Ident)
	case "trigger":
		return one("SELECT pg_get_triggerdef(t.oid, true) FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE t.tgname = ? AND c.relname = ? AND n.nspname = ?", o.Name, o.Table, schema)
	case "sequence":
		return one("SELECT 'CREATE SEQUENCE ' || ? || ' INCREMENT BY ' || increment_by || ' MINVALUE ' || min_value || ' MAXVALUE ' || max_value || ' START WITH ' || start_value || ' CACHE ' || cache_size || CASE WHEN cycle THEN ' CYCLE' ELSE '' END || ';' FROM pg_sequences WHERE schemaname = ? AND sequencename = ?", ref, schema, o.Name)
	case "schema":
		return "CREATE SCHEMA " + p.Quote(o.Name) + ";", nil
	}
	t, err := p.TableInfo(ctx, ex, db, schema, o.Name)
	if err != nil {
		return "", err
	}
	return p.tableDDL(t), nil
}

func (p *pgDialect) Identity(t *TableInfo) RowIdent {
	return identityFor(t, RowIdent{Kind: "ctid", Hidden: "__dbx_ctid", Expr: "ctid::text", Reason: "ตารางนี้ไม่มีคีย์หลัก จะระบุแถวด้วย ctid ของ PostgreSQL"})
}

func (p *pgDialect) SelectPage(_ string, t *TableInfo, id RowIdent, where string, order []Order, limit, offset int) string {
	sel := "*"
	if id.Kind == "ctid" {
		sel = id.Expr + " AS " + p.Quote(id.Hidden) + ", *"
	}
	return "SELECT " + sel + " FROM " + p.Ref("", t.Schema, t.Name) + whereClause(where) + orderClause(p, order) + pageClause(limit, offset)
}

func (p *pgDialect) Count(_ string, schema, name, where string) string {
	return "SELECT COUNT(*) FROM " + p.Ref("", schema, name) + whereClause(where)
}

var pgTypes = []string{
	"integer", "bigint", "smallint", "numeric(10,2)", "real", "double precision", "boolean",
	"varchar(255)", "char(10)", "text", "uuid", "json", "jsonb",
	"date", "time", "timestamp", "timestamptz", "interval",
	"bytea", "inet", "cidr", "macaddr", "integer[]", "text[]", "serial", "bigserial",
}

func (p *pgDialect) Meta(ctx context.Context, ex Executor) (*DesignMeta, error) {
	return &DesignMeta{Types: pgTypes}, nil
}

func (p *pgDialect) Completion(ctx context.Context, ex Executor, db string) (map[string][]string, error) {
	r, err := Query(ctx, ex, db, "SELECT n.nspname, c.relname, a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r','p','v','m','f') AND a.attnum > 0 AND NOT a.attisdropped AND "+pgUserSchemas+" ORDER BY 1, 2, a.attnum")
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, row := range r.Rows {
		key := Str(row[1])
		if s := Str(row[0]); s != "public" {
			key = s + "." + key
		}
		out[key] = append(out[key], Str(row[2]))
	}
	return out, nil
}

func (p *pgDialect) CreateDatabase(name, charset, _ string) Plan {
	s := "CREATE DATABASE " + p.Quote(name)
	if charset != "" {
		s += " ENCODING " + stdLit(charset) + " TEMPLATE template0"
	}
	return Plan{Body: []string{s}}
}

func (p *pgDialect) DropDatabase(name string) Plan {
	return Plan{Body: []string{"DROP DATABASE " + p.Quote(name)}}
}

func (p *pgDialect) DropObject(_ string, o Object) Plan {
	ref := p.Ref("", o.Schema, o.Name)
	var s string
	switch o.Kind {
	case "view":
		s = "DROP VIEW " + ref
	case "matview":
		s = "DROP MATERIALIZED VIEW " + ref
	case "sequence":
		s = "DROP SEQUENCE " + ref
	case "function":
		s = "DROP FUNCTION " + ref + "(" + o.Args + ")"
	case "procedure":
		s = "DROP PROCEDURE " + ref + "(" + o.Args + ")"
	case "trigger":
		s = "DROP TRIGGER " + p.Quote(o.Name) + " ON " + p.Ref("", o.Schema, o.Table)
	case "schema":
		s = "DROP SCHEMA " + p.Quote(o.Name)
	default:
		s = "DROP TABLE " + ref
	}
	return Plan{Body: []string{s}, Tx: true}
}

func (p *pgDialect) Truncate(_ string, schema, name string) Plan {
	return Plan{Body: []string{"TRUNCATE TABLE " + p.Ref("", schema, name)}, Tx: true}
}

func (p *pgDialect) Rename(_ string, o Object, newName string) Plan {
	ref := p.Ref("", o.Schema, o.Name)
	word := map[string]string{"view": "VIEW", "matview": "MATERIALIZED VIEW", "sequence": "SEQUENCE"}[o.Kind]
	switch o.Kind {
	case "function", "procedure":
		return Plan{Body: []string{"ALTER " + strings.ToUpper(o.Kind) + " " + ref + "(" + o.Args + ") RENAME TO " + p.Quote(newName)}, Tx: true}
	case "schema":
		return Plan{Body: []string{"ALTER SCHEMA " + p.Quote(o.Name) + " RENAME TO " + p.Quote(newName)}, Tx: true}
	case "trigger":
		return Plan{Body: []string{"ALTER TRIGGER " + p.Quote(o.Name) + " ON " + p.Ref("", o.Schema, o.Table) + " RENAME TO " + p.Quote(newName)}, Tx: true}
	}
	if word == "" {
		word = "TABLE"
	}
	return Plan{Body: []string{"ALTER " + word + " " + ref + " RENAME TO " + p.Quote(newName)}, Tx: true}
}

func (p *pgDialect) CopyTable(_ string, t *TableInfo, newName string, withData bool) Plan {
	src, dst := p.Ref("", t.Schema, t.Name), p.Ref("", t.Schema, newName)
	pl := Plan{Body: []string{"CREATE TABLE " + dst + " (LIKE " + src + " INCLUDING ALL)"}, Tx: true}
	if withData {
		var cols []string
		for _, c := range t.Columns {
			if c.Generated == "" {
				cols = append(cols, c.Name)
			}
		}
		list := joinQuoted(p, cols)
		pl.Body = append(pl.Body, "INSERT INTO "+dst+" ("+list+") OVERRIDING SYSTEM VALUE SELECT "+list+" FROM "+src)
	}
	return pl
}

func (p *pgDialect) indexSQL(schema, table string, ix IndexInfo) string {
	s := "CREATE "
	if ix.Unique {
		s += "UNIQUE "
	}
	s += "INDEX " + p.Quote(ix.Name) + " ON " + p.Ref("", schema, table)
	if ix.Kind != "" && !strings.EqualFold(ix.Kind, "btree") {
		s += " USING " + ix.Kind
	}
	return s + " (" + joinQuoted(p, ix.Columns) + ")"
}

func (p *pgDialect) dropIndexSQL(schema, table string, ix IndexInfo) string {
	if ix.Constraint != "" {
		return "ALTER TABLE " + p.Ref("", schema, table) + " DROP CONSTRAINT " + p.Quote(ix.Constraint)
	}
	return "DROP INDEX " + p.Ref("", schema, ix.Name)
}

func (p *pgDialect) AlterTable(_ string, old *TableInfo, d TableDesign) (Plan, error) {
	if err := validateDesign(d); err != nil {
		return Plan{}, err
	}
	schema := old.Schema
	ref := p.Ref("", schema, old.Name)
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
	for _, ix := range old.Indexes {
		if ix.Primary {
			continue
		}
		origIdx[ix.Name] = ix
		if nd, ok := newIdx[ix.Name]; !ok || indexChanged(ix, nd.IndexInfo) {
			st = append(st, p.dropIndexSQL(schema, old.Name, ix))
		}
	}
	var mappedPK []string
	for _, c := range old.PK {
		mappedPK = append(mappedPK, kept[c])
	}
	newPK := designPK(d)
	pkChanged := !sameStrings(mappedPK, newPK)
	if pkChanged {
		for _, ix := range old.Indexes {
			if ix.Primary {
				st = append(st, p.dropIndexSQL(schema, old.Name, ix))
			}
		}
	}
	for _, c := range old.Columns {
		if _, ok := kept[c.Name]; !ok {
			st = append(st, "ALTER TABLE "+ref+" DROP COLUMN "+p.Quote(c.Name))
		}
	}
	for _, c := range d.Columns {
		if c.OrigName == "" {
			st = append(st, "ALTER TABLE "+ref+" ADD COLUMN "+p.colDef(c.ColumnInfo, false))
			if c.Comment != "" {
				st = append(st, "COMMENT ON COLUMN "+ref+"."+p.Quote(c.Name)+" IS "+stdLit(c.Comment))
			}
			continue
		}
		oc, _ := findCol(old.Columns, c.OrigName)
		col := p.Quote(c.Name)
		if c.Name != c.OrigName {
			st = append(st, "ALTER TABLE "+ref+" RENAME COLUMN "+p.Quote(c.OrigName)+" TO "+col)
		}
		if c.Generated != oc.Generated {
			return Plan{}, fmt.Errorf("เปลี่ยนสูตรของคอลัมน์ที่คำนวณอัตโนมัติ (%s) ยังทำผ่านตัวออกแบบไม่ได้", c.Name)
		}
		alter := "ALTER TABLE " + ref + " ALTER COLUMN " + col
		if !strings.EqualFold(c.Type, oc.Type) || c.Collation != oc.Collation {
			s := alter + " TYPE " + c.Type
			if c.Collation != "" {
				s += " COLLATE " + p.Quote(c.Collation)
			}
			st = append(st, s+" USING "+col+"::"+c.Type)
		}
		if c.Nullable != oc.Nullable {
			if c.Nullable {
				st = append(st, alter+" DROP NOT NULL")
			} else {
				st = append(st, alter+" SET NOT NULL")
			}
		}
		if c.AutoIncrement != oc.AutoIncrement {
			switch {
			case c.AutoIncrement:
				st = append(st, alter+" ADD GENERATED BY DEFAULT AS IDENTITY")
			case strings.Contains(oc.Extra, "IDENTITY"):
				st = append(st, alter+" DROP IDENTITY")
			}
		}
		if !sameDefault(c.Default, oc.Default) {
			if c.Default == nil {
				st = append(st, alter+" DROP DEFAULT")
			} else {
				st = append(st, alter+" SET DEFAULT "+normalizeDefault(*c.Default, stdLit))
			}
		}
		if c.Comment != oc.Comment {
			v := "NULL"
			if c.Comment != "" {
				v = stdLit(c.Comment)
			}
			st = append(st, "COMMENT ON COLUMN "+ref+"."+col+" IS "+v)
		}
	}
	if pkChanged && len(newPK) > 0 {
		st = append(st, "ALTER TABLE "+ref+" ADD PRIMARY KEY ("+joinQuoted(p, newPK)+")")
	}
	for _, ix := range d.Indexes {
		if ix.OrigName != "" {
			if o, ok := origIdx[ix.OrigName]; ok && !indexChanged(o, ix.IndexInfo) {
				continue
			}
		}
		st = append(st, p.indexSQL(schema, old.Name, ix.IndexInfo))
	}
	if d.Comment != old.Comment {
		v := "NULL"
		if d.Comment != "" {
			v = stdLit(d.Comment)
		}
		st = append(st, "COMMENT ON TABLE "+ref+" IS "+v)
	}
	if d.Name != old.Name {
		st = append(st, "ALTER TABLE "+ref+" RENAME TO "+p.Quote(d.Name))
	}
	return Plan{Body: st, Tx: true}, nil
}

func (p *pgDialect) CreateTable(_ string, d TableDesign) (Plan, error) {
	if err := validateDesign(d); err != nil {
		return Plan{}, err
	}
	schema := d.Schema
	if schema == "" {
		schema = "public"
	}
	ref := p.Ref("", schema, d.Name)
	var lines []string
	for _, c := range d.Columns {
		lines = append(lines, p.colDef(c.ColumnInfo, true))
	}
	if pk := designPK(d); len(pk) > 0 {
		lines = append(lines, "PRIMARY KEY ("+joinQuoted(p, pk)+")")
	}
	st := []string{"CREATE TABLE " + ref + " (\n  " + strings.Join(lines, ",\n  ") + "\n)"}
	for _, ix := range d.Indexes {
		st = append(st, p.indexSQL(schema, d.Name, ix.IndexInfo))
	}
	if d.Comment != "" {
		st = append(st, "COMMENT ON TABLE "+ref+" IS "+stdLit(d.Comment))
	}
	for _, c := range d.Columns {
		if c.Comment != "" {
			st = append(st, "COMMENT ON COLUMN "+ref+"."+p.Quote(c.Name)+" IS "+stdLit(c.Comment))
		}
	}
	return Plan{Body: st, Tx: true}, nil
}

func (p *pgDialect) ConnIDSQL() string { return "SELECT pg_backend_pid()" }

func (p *pgDialect) CancelSQL(id string) string {
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return ""
	}
	return "SELECT pg_cancel_backend(" + id + ")"
}

func (p *pgDialect) DumpHeader() []string {
	return []string{"SET client_encoding = 'UTF8'", "SET standard_conforming_strings = on"}
}

func (p *pgDialect) DumpFooter() []string { return nil }

// SequenceResets returns statements that move identity/serial sequences past
// the highest value present, needed after loading data with explicit ids.
func (p *pgDialect) SequenceResets(t *TableInfo) []string {
	var out []string
	ref := p.Ref("", t.Schema, t.Name)
	for _, c := range t.Columns {
		if !c.AutoIncrement {
			continue
		}
		out = append(out, fmt.Sprintf("SELECT setval(pg_get_serial_sequence(%s, %s), COALESCE(MAX(%s), 0) + 1, false) FROM %s",
			stdLit(ref), stdLit(c.Name), p.Quote(c.Name), ref))
	}
	return out
}

func (p *pgDialect) DumpTable(ctx context.Context, ex Executor, db string, t *TableInfo) ([]string, []string, error) {
	ref := p.Ref("", t.Schema, t.Name)
	var lines []string
	for _, c := range t.Columns {
		// The dump does not carry sequences, so a nextval() default becomes serial.
		lines = append(lines, p.colDef(DumpSerial(c), true))
	}
	var after []string
	for _, k := range t.Checks {
		if k.Kind == "f" {
			after = append(after, "ALTER TABLE "+ref+" ADD CONSTRAINT "+p.Quote(k.Name)+" "+k.Def)
			continue
		}
		lines = append(lines, "CONSTRAINT "+p.Quote(k.Name)+" "+k.Def)
	}
	create := []string{"CREATE TABLE " + ref + " (\n  " + strings.Join(lines, ",\n  ") + "\n)"}
	for _, ix := range t.Indexes {
		if ix.Constraint == "" && ix.Def != "" {
			create = append(create, ix.Def)
		}
	}
	if t.Comment != "" {
		create = append(create, "COMMENT ON TABLE "+ref+" IS "+stdLit(t.Comment))
	}
	for _, c := range t.Columns {
		if c.Comment != "" {
			create = append(create, "COMMENT ON COLUMN "+ref+"."+p.Quote(c.Name)+" IS "+stdLit(c.Comment))
		}
	}
	return create, append(p.SequenceResets(t), after...), nil
}
