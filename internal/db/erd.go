package db

import (
	"context"
	"errors"
	"strings"
)

// ER diagrams need every table's columns, keys and foreign keys at once.
// Engines with a catalog answer in one round trip (ERDer); SQLite files are
// read table by table by the caller.

type ERColumn struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	PK       bool   `json:"pk,omitempty"`
	FK       bool   `json:"fk,omitempty"`
	Nullable bool   `json:"nullable,omitempty"`
}

type ERTable struct {
	Schema  string     `json:"schema,omitempty"`
	Name    string     `json:"name"`
	Kind    string     `json:"kind"` // table | view
	Columns []ERColumn `json:"columns"`
	FKs     []FKInfo   `json:"fks,omitempty"`
}

type ERDer interface {
	ERD(ctx context.Context, ex Executor, db string) ([]ERTable, error)
}

// ERFromInfo builds a diagram table from a TableInfo.
func ERFromInfo(t *TableInfo) ERTable {
	e := ERTable{Schema: t.Schema, Name: t.Name, Kind: t.Kind, FKs: t.FKs}
	fk := map[string]bool{}
	for _, f := range t.FKs {
		for _, c := range f.Columns {
			fk[c] = true
		}
	}
	for _, c := range t.Columns {
		e.Columns = append(e.Columns, ERColumn{Name: c.Name, Type: c.Type, PK: c.PK, FK: fk[c.Name], Nullable: c.Nullable})
	}
	return e
}

// erBuilder collects rows into tables in first-seen order.
type erBuilder struct {
	order []string
	byKey map[string]*ERTable
}

func newER() *erBuilder { return &erBuilder{byKey: map[string]*ERTable{}} }

func (b *erBuilder) table(schema, name, kind string) *ERTable {
	k := schema + "\x00" + name
	t := b.byKey[k]
	if t == nil {
		t = &ERTable{Schema: schema, Name: name, Kind: kind}
		b.byKey[k] = t
		b.order = append(b.order, k)
	}
	return t
}

func (b *erBuilder) mark(schema, name, col string, pk bool) {
	t := b.byKey[schema+"\x00"+name]
	if t == nil {
		return
	}
	for i := range t.Columns {
		if t.Columns[i].Name == col {
			if pk {
				t.Columns[i].PK = true
			} else {
				t.Columns[i].FK = true
			}
		}
	}
}

// fk adds one column pair of a foreign key, grouping rows by constraint.
func (b *erBuilder) fk(name, schema, table, col, rschema, rtable, rcol string) {
	t := b.byKey[schema+"\x00"+table]
	if t == nil {
		return
	}
	if n := len(t.FKs); n > 0 && t.FKs[n-1].Name == name {
		t.FKs[n-1].Columns = append(t.FKs[n-1].Columns, col)
		t.FKs[n-1].RefColumns = append(t.FKs[n-1].RefColumns, rcol)
	} else {
		t.FKs = append(t.FKs, FKInfo{Name: name, Columns: []string{col}, RefSchema: rschema, RefTable: rtable, RefColumns: []string{rcol}})
	}
	b.mark(schema, table, col, false)
}

func (b *erBuilder) list() []ERTable {
	out := make([]ERTable, 0, len(b.order))
	for _, k := range b.order {
		out = append(out, *b.byKey[k])
	}
	return out
}

func erExec(ctx context.Context, ex Executor, db string, stmts ...Stmt) ([]StmtResult, error) {
	res, err := ex.Exec(ctx, db, stmts, ExecOptions{Limit: -1, MaxBytes: 256 << 20})
	if err != nil {
		return nil, err
	}
	for _, r := range res {
		if r.Error != "" {
			return nil, errors.New(r.Error)
		}
	}
	return res, nil
}

func (m *mysqlDialect) ERD(ctx context.Context, ex Executor, db string) ([]ERTable, error) {
	res, err := erExec(ctx, ex, "",
		Stmt{SQL: "SELECT c.TABLE_NAME, t.TABLE_TYPE, c.COLUMN_NAME, c.COLUMN_TYPE, c.IS_NULLABLE, c.COLUMN_KEY FROM information_schema.COLUMNS c JOIN information_schema.TABLES t ON t.TABLE_SCHEMA = c.TABLE_SCHEMA AND t.TABLE_NAME = c.TABLE_NAME WHERE c.TABLE_SCHEMA = ? ORDER BY c.TABLE_NAME, c.ORDINAL_POSITION", Params: []any{db}},
		Stmt{SQL: "SELECT CONSTRAINT_NAME, TABLE_NAME, COLUMN_NAME, REFERENCED_TABLE_SCHEMA, REFERENCED_TABLE_NAME, REFERENCED_COLUMN_NAME FROM information_schema.KEY_COLUMN_USAGE WHERE TABLE_SCHEMA = ? AND REFERENCED_TABLE_NAME IS NOT NULL ORDER BY TABLE_NAME, CONSTRAINT_NAME, ORDINAL_POSITION", Params: []any{db}})
	if err != nil {
		return nil, err
	}
	b := newER()
	for _, row := range res[0].Rows {
		kind := "table"
		if strings.Contains(Str(row[1]), "VIEW") {
			kind = "view"
		}
		t := b.table("", Str(row[0]), kind)
		t.Columns = append(t.Columns, ERColumn{Name: Str(row[2]), Type: Str(row[3]), Nullable: Str(row[4]) == "YES", PK: Str(row[5]) == "PRI"})
	}
	for _, row := range res[1].Rows {
		rs := ""
		if Str(row[3]) != db {
			rs = Str(row[3])
		}
		b.fk(Str(row[0]), "", Str(row[1]), Str(row[2]), rs, Str(row[4]), Str(row[5]))
	}
	return b.list(), nil
}

func (p *pgDialect) ERD(ctx context.Context, ex Executor, db string) ([]ERTable, error) {
	res, err := erExec(ctx, ex, db,
		Stmt{SQL: "SELECT n.nspname, c.relname, c.relkind::text, a.attname, format_type(a.atttypid, a.atttypmod), NOT a.attnotnull FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f') AND a.attnum > 0 AND NOT a.attisdropped AND " + pgUserSchemas + " AND NOT c.relispartition ORDER BY 1, 2, a.attnum"},
		Stmt{SQL: "SELECT n.nspname, c.relname, a.attname FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = ANY (con.conkey) WHERE con.contype = 'p' AND " + pgUserSchemas},
		Stmt{SQL: `SELECT con.conname, n.nspname, c.relname, a.attname, fn.nspname, fc.relname, fa.attname
FROM pg_constraint con
JOIN pg_class c ON c.oid = con.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_class fc ON fc.oid = con.confrelid JOIN pg_namespace fn ON fn.oid = fc.relnamespace
CROSS JOIN LATERAL unnest(con.conkey, con.confkey) WITH ORDINALITY k(col, ref, o)
JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.col
JOIN pg_attribute fa ON fa.attrelid = con.confrelid AND fa.attnum = k.ref
WHERE con.contype = 'f' AND ` + pgUserSchemas + ` ORDER BY 2, 3, 1, k.o`})
	if err != nil {
		return nil, err
	}
	b := newER()
	for _, row := range res[0].Rows {
		kind := "table"
		if k := Str(row[2]); k == "v" || k == "m" {
			kind = "view"
		}
		t := b.table(Str(row[0]), Str(row[1]), kind)
		t.Columns = append(t.Columns, ERColumn{Name: Str(row[3]), Type: Str(row[4]), Nullable: isTrue(row[5])})
	}
	for _, row := range res[1].Rows {
		b.mark(Str(row[0]), Str(row[1]), Str(row[2]), true)
	}
	for _, row := range res[2].Rows {
		b.fk(Str(row[0]), Str(row[1]), Str(row[2]), Str(row[3]), Str(row[4]), Str(row[5]), Str(row[6]))
	}
	return b.list(), nil
}

func (m *mssqlDialect) ERD(ctx context.Context, ex Executor, db string) ([]ERTable, error) {
	res, err := erExec(ctx, ex, db,
		Stmt{SQL: "SELECT s.name, o.name, RTRIM(o.type), c.name, TYPE_NAME(c.user_type_id), c.max_length, c.precision, c.scale, c.is_nullable FROM sys.columns c JOIN sys.objects o ON o.object_id = c.object_id JOIN sys.schemas s ON s.schema_id = o.schema_id WHERE o.type IN ('U', 'V') AND o.is_ms_shipped = 0 AND o.name <> 'sysdiagrams' ORDER BY s.name, o.name, c.column_id"},
		Stmt{SQL: "SELECT s.name, t.name, c.name FROM sys.indexes i JOIN sys.index_columns ic ON ic.object_id = i.object_id AND ic.index_id = i.index_id JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id JOIN sys.tables t ON t.object_id = i.object_id JOIN sys.schemas s ON s.schema_id = t.schema_id WHERE i.is_primary_key = 1"},
		Stmt{SQL: `SELECT fk.name, s.name, t.name, c.name, rs.name, rt.name, rc.name
FROM sys.foreign_keys fk
JOIN sys.foreign_key_columns fkc ON fkc.constraint_object_id = fk.object_id
JOIN sys.tables t ON t.object_id = fk.parent_object_id JOIN sys.schemas s ON s.schema_id = t.schema_id
JOIN sys.columns c ON c.object_id = fkc.parent_object_id AND c.column_id = fkc.parent_column_id
JOIN sys.tables rt ON rt.object_id = fkc.referenced_object_id JOIN sys.schemas rs ON rs.schema_id = rt.schema_id
JOIN sys.columns rc ON rc.object_id = fkc.referenced_object_id AND rc.column_id = fkc.referenced_column_id
ORDER BY s.name, t.name, fk.name, fkc.constraint_column_id`})
	if err != nil {
		return nil, err
	}
	b := newER()
	for _, row := range res[0].Rows {
		kind := "table"
		if Str(row[2]) == "V" {
			kind = "view"
		}
		t := b.table(Str(row[0]), Str(row[1]), kind)
		t.Columns = append(t.Columns, ERColumn{Name: Str(row[3]), Type: msType(Str(row[4]), cellInt(row[5]), cellInt(row[6]), cellInt(row[7])), Nullable: isTrue(row[8])})
	}
	for _, row := range res[1].Rows {
		b.mark(Str(row[0]), Str(row[1]), Str(row[2]), true)
	}
	for _, row := range res[2].Rows {
		b.fk(Str(row[0]), Str(row[1]), Str(row[2]), Str(row[3]), Str(row[4]), Str(row[5]), Str(row[6]))
	}
	return b.list(), nil
}
