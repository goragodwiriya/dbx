package db

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Renames the engines have no statement for: databases on MySQL, and
// routines, triggers and events (and SQLite views) that are recreated
// under the new name from their own DDL.

// ident is one identifier as DDL prints it: `x`, "x", [x] or a bare word.
const identRe = "(?:`(?:[^`]|``)+`|\"(?:[^\"]|\"\")+\"|\\[(?:[^\\]]|\\]\\])+\\]|[A-Za-z_][A-Za-z0-9_$]*)"

var reCreateHead = regexp.MustCompile(`(?is)^(\s*CREATE\s+(?:(?:OR\s+(?:REPLACE|ALTER)|DEFINER\s*=\s*\S+|ALGORITHM\s*=\s*\S+|SQL\s+SECURITY\s+\S+|TEMP|TEMPORARY)\s+)*(?:VIEW|PROCEDURE|PROC|FUNCTION|TRIGGER|EVENT)\s+(?:IF\s+NOT\s+EXISTS\s+)?)((?:` + identRe + `\s*\.\s*)?)(` + identRe + `)`)

// RenameInDDL puts a new name into a CREATE statement, keeping any schema
// prefix. It fails when the statement does not start the usual way.
func RenameInDDL(d Dialect, ddl, newName string) (string, error) {
	m := reCreateHead.FindStringSubmatchIndex(ddl)
	if m == nil {
		return "", errors.New("อ่านส่วนหัวของคำสั่งสร้างไม่ได้ จึงเปลี่ยนชื่อให้อัตโนมัติไม่ได้")
	}
	return ddl[:m[6]] + d.Quote(newName) + ddl[m[7]:], nil
}

// RecreateRenamed is the plan that creates an object under a new name from
// its DDL, then drops the old one. Body runs in db.
func RecreateRenamed(ctx context.Context, ex Executor, d Dialect, db string, o Object, newName string) (Plan, error) {
	ddl, err := d.DDL(ctx, ex, db, o)
	if err != nil {
		return Plan{}, err
	}
	ddl = strings.TrimRight(strings.TrimSpace(ddl), ";")
	if d.Driver() == MySQL {
		ddl = StripDefiner(ddl)
	}
	nd, err := RenameInDDL(d, ddl, newName)
	if err != nil {
		return Plan{}, err
	}
	drop := d.DropObject(db, o)
	if len(drop.Body) == 0 {
		return Plan{}, errors.New(drop.Note)
	}
	p := Plan{Body: append([]string{nd}, drop.Body...), Tx: d.Driver() != MySQL,
		Note: "สร้าง" + kindThai(o.Kind) + "ใหม่ด้วยชื่อ " + newName + " จากคำสั่งเดิม แล้วลบตัวเก่า — สิทธิ์ที่ให้ไว้กับชื่อเดิม (GRANT) ต้องให้ใหม่"}
	if d.Driver() == MySQL && o.Kind == "trigger" {
		// one trigger per timing and event before MySQL 5.7: drop first
		p.Body = []string{drop.Body[0], nd}
	}
	return p, nil
}

func kindThai(k string) string {
	return map[string]string{"view": "วิว", "procedure": "โพรซีเยอร์", "function": "ฟังก์ชัน", "trigger": "ทริกเกอร์", "event": "อีเวนต์"}[k]
}

// NeedsRecreate reports renames an engine cannot do in place.
func NeedsRecreate(d Driver, kind string) bool {
	switch d {
	case MySQL:
		return kind == "procedure" || kind == "function" || kind == "trigger" || kind == "event"
	case SQLite:
		return kind == "view" || kind == "trigger"
	case MSSQL:
		// sp_rename leaves the old name inside the stored definition
		return kind == "procedure" || kind == "function" || kind == "trigger" || kind == "view"
	}
	return false
}

// RenameDatabasePlan renames a database. Release names the database whose
// pooled connections must close first.
func RenameDatabasePlan(ctx context.Context, ex Executor, d Dialect, old, name string) (Plan, error) {
	if strings.TrimSpace(name) == "" || name == old {
		return Plan{}, errors.New("ใส่ชื่อใหม่")
	}
	switch d.Driver() {
	case Postgres:
		return Plan{Body: []string{"ALTER DATABASE " + d.Quote(old) + " RENAME TO " + d.Quote(name)}, Release: old,
			Note: "PostgreSQL เปลี่ยนชื่อได้เมื่อไม่มีใครเชื่อมต่อฐานข้อมูลนี้อยู่ (DBX ปิดการเชื่อมต่อของตัวเองให้ก่อน)"}, nil
	case MSSQL:
		q, n := d.Quote(old), d.Quote(name)
		return Plan{Body: []string{"ALTER DATABASE " + q + " SET SINGLE_USER WITH ROLLBACK IMMEDIATE;\n" +
			"BEGIN TRY ALTER DATABASE " + q + " MODIFY NAME = " + n + "; END TRY\n" +
			"BEGIN CATCH ALTER DATABASE " + q + " SET MULTI_USER; THROW; END CATCH;\n" +
			"ALTER DATABASE " + n + " SET MULTI_USER"}, Release: old,
			Note: "การเชื่อมต่ออื่นที่ใช้ฐานข้อมูลนี้อยู่จะถูกตัด ชื่อไฟล์ข้อมูลบนดิสก์ยังเป็นชื่อเดิม"}, nil
	case MySQL:
		return mysqlRenameDB(ctx, ex, d, old, name)
	}
	return Plan{}, errors.New("SQLite เปลี่ยนชื่อฐานข้อมูลไม่ได้ — เปลี่ยนชื่อไฟล์แล้วแก้การเชื่อมต่อแทน")
}

// mysqlRenameDB: MySQL has no RENAME DATABASE. Make the new database, move
// every table with RENAME TABLE, recreate views, routines, triggers and
// events there, then drop the old (by then empty) database.
func mysqlRenameDB(ctx context.Context, ex Executor, d Dialect, old, name string) (Plan, error) {
	r, err := Query(ctx, ex, "", "SELECT DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?", old)
	if err != nil {
		return Plan{}, err
	}
	if len(r.Rows) == 0 {
		return Plan{}, fmt.Errorf("ไม่พบฐานข้อมูล %s", old)
	}
	objs, err := d.Objects(ctx, ex, old)
	if err != nil {
		return Plan{}, err
	}
	qo, qn := d.Quote(old), d.Quote(name)
	pre := []string{"CREATE DATABASE " + qn + " CHARACTER SET " + Str(r.Rows[0][0]) + " COLLATE " + Str(r.Rows[0][1])}
	var drops, moves, creates []string
	for _, o := range objs {
		if o.Kind == "table" {
			moves = append(moves, qo+"."+d.Quote(o.Name)+" TO "+qn+"."+d.Quote(o.Name))
			continue
		}
		ddl, err := d.DDL(ctx, ex, old, o)
		if err != nil {
			return Plan{}, fmt.Errorf("%s: %w", o.Name, err)
		}
		ddl = strings.TrimRight(StripDefiner(strings.TrimSpace(ddl)), ";")
		if o.Kind == "trigger" {
			// a table with triggers cannot move to another database
			drops = append(drops, "DROP TRIGGER "+qo+"."+d.Quote(o.Name))
		}
		creates = append(creates, ddl)
	}
	// views first, so routines that use them find them
	sortViewsFirst(creates)
	body := append([]string{}, drops...)
	if len(moves) > 0 {
		body = append(body, "RENAME TABLE "+strings.Join(moves, ", "))
	}
	body = append(body, "USE "+qn)
	body = append(body, creates...)
	body = append(body, "DROP DATABASE "+qo)
	return Plan{Pre: pre, Body: body, Release: old,
		Note: fmt.Sprintf("MySQL ไม่มีคำสั่งเปลี่ยนชื่อฐานข้อมูล: สร้าง %s แล้วย้ายตาราง %d ตาราง และสร้างวิว/routine/trigger/event %d รายการใหม่ แล้วลบ %s ที่ว่างแล้ว — สิทธิ์ผู้ใช้ที่ให้ไว้กับ %s ต้องให้ใหม่กับ %s", name, len(moves), len(creates), old, old, name)}, nil
}

func sortViewsFirst(list []string) {
	isView := func(s string) bool {
		m := reCreateHead.FindStringSubmatch(s)
		return m != nil && strings.Contains(strings.ToUpper(m[1]), "VIEW")
	}
	var views, rest []string
	for _, s := range list {
		if isView(s) {
			views = append(views, s)
		} else {
			rest = append(rest, s)
		}
	}
	copy(list, append(views, rest...))
}
