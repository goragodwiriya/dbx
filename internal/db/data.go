package db

import (
	"errors"
	"fmt"
	"strings"
)

// Change is one edit made in the data grid.
type Change struct {
	Op     string         `json:"op"`     // update | insert | delete
	Key    map[string]any `json:"key"`    // locator values: key columns or the hidden locator
	Values map[string]any `json:"values"` // new values by column (update, insert)
}

// BuildChange turns a grid edit into one parameterised statement.
func BuildChange(d Dialect, db string, t *TableInfo, id RowIdent, c Change) (Stmt, error) {
	ref := d.Ref(db, t.Schema, t.Name)
	switch c.Op {
	case "insert":
		var cols []string
		var params []any
		for _, col := range t.Columns {
			if v, ok := c.Values[col.Name]; ok {
				cols = append(cols, d.Quote(col.Name))
				params = append(params, cellFor(d, col, v))
			}
		}
		if len(cols) == 0 {
			if d.Driver() == MySQL {
				return Stmt{SQL: "INSERT INTO " + ref + " () VALUES ()"}, nil
			}
			return Stmt{SQL: "INSERT INTO " + ref + " DEFAULT VALUES"}, nil
		}
		ph := strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ")
		return Stmt{SQL: "INSERT INTO " + ref + " (" + strings.Join(cols, ", ") + ") VALUES (" + ph + ")", Params: params}, nil
	case "update", "delete":
		where, wp, err := locate(d, id, c.Key)
		if err != nil {
			return Stmt{}, err
		}
		suffix, top := "", ""
		if id.Kind == "all" {
			switch d.Driver() {
			case MySQL:
				suffix = " LIMIT 1"
			case MSSQL:
				top = " TOP (1)"
			}
		}
		if c.Op == "delete" {
			return Stmt{SQL: "DELETE" + top + " FROM " + ref + " WHERE " + where + suffix, Params: wp}, nil
		}
		var sets []string
		var params []any
		for _, col := range t.Columns {
			if v, ok := c.Values[col.Name]; ok {
				sets = append(sets, d.Quote(col.Name)+" = ?")
				params = append(params, cellFor(d, col, v))
			}
		}
		if len(sets) == 0 {
			return Stmt{}, errors.New("ไม่มีค่าที่เปลี่ยน")
		}
		return Stmt{SQL: "UPDATE" + top + " " + ref + " SET " + strings.Join(sets, ", ") + " WHERE " + where + suffix, Params: append(params, wp...)}, nil
	}
	return Stmt{}, fmt.Errorf("ไม่รู้จักการแก้ไขชนิด %q", c.Op)
}

func locate(d Dialect, id RowIdent, key map[string]any) (string, []any, error) {
	switch id.Kind {
	case "rowid":
		return "rowid = ?", []any{key[id.Hidden]}, nil
	case "ctid":
		return "ctid = ?::tid", []any{key[id.Hidden]}, nil
	case "pk", "all":
		var parts []string
		var params []any
		for _, c := range id.Columns {
			v, ok := key[c]
			if !ok {
				return "", nil, fmt.Errorf("ไม่มีค่าของคอลัมน์ %s สำหรับระบุแถว", c)
			}
			if DecodeCell(v) == nil {
				parts = append(parts, d.Quote(c)+" IS NULL")
				continue
			}
			parts = append(parts, d.Quote(c)+" = ?")
			params = append(params, v)
		}
		if len(parts) == 0 {
			return "", nil, errors.New("ระบุแถวไม่ได้")
		}
		return strings.Join(parts, " AND "), params, nil
	}
	return "", nil, errors.New(firstNonEmpty(id.Reason, "ตารางนี้แก้ไขรายแถวไม่ได้"))
}

// cellFor adapts a grid value to its column: text typed into a SQL Server
// binary column is sent as bytes.
func cellFor(d Dialect, col ColumnInfo, v any) any {
	if IsBinaryColumn(d.Driver(), col.Type) {
		return AsBinary(DecodeCell(v))
	}
	return v
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// InlineParams writes a statement with its ? placeholders replaced by
// literals, for showing the user what will run.
func InlineParams(d Dialect, s Stmt) string {
	if len(s.Params) == 0 {
		return s.SQL
	}
	o := optsFor(d.Driver())
	var b strings.Builder
	n := 0
	for i := 0; i < len(s.SQL); {
		if end, _ := o.skip(s.SQL, i); end >= 0 {
			b.WriteString(s.SQL[i:end])
			i = end
			continue
		}
		if s.SQL[i] == '?' && n < len(s.Params) {
			b.WriteString(d.Lit(s.Params[n]))
			n++
			i++
			continue
		}
		b.WriteByte(s.SQL[i])
		i++
	}
	return b.String()
}
