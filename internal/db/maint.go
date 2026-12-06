package db

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// Maintenance tools: what a DBA runs on tables and whole databases — check,
// repair, optimize/vacuum (compact), analyze, change engine or collation,
// truncate, reset auto increment … Each engine offers its own set.

// ToolOption is one choice for a tool's value (an engine, a collation …).
type ToolOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
	Group string `json:"group,omitempty"`
}

// Tool describes one maintenance command.
type Tool struct {
	ID      string       `json:"id"`
	Label   string       `json:"label"`
	Group   string       `json:"group"`
	Help    string       `json:"help"`
	Scope   string       `json:"scope"`           // table: once per table | database: once
	Arg     string       `json:"arg,omitempty"`   // what the value is, e.g. "engine"; empty = no value
	Input   string       `json:"input,omitempty"` // select | number
	Options []ToolOption `json:"options,omitempty"`
	Default string       `json:"default,omitempty"`
	Writes  bool         `json:"writes"`           // refused on a read-only connection
	Danger  bool         `json:"danger,omitempty"` // removes data
	Locks   bool         `json:"locks,omitempty"`  // blocks the table while it runs
	Info    bool         `json:"-"`                // ToolSQL needs the table's TableInfo
}

// TableStat is what the tools dialog shows next to each table.
type TableStat struct {
	Schema    string `json:"schema,omitempty"`
	Name      string `json:"name"`
	Engine    string `json:"engine,omitempty"`
	Collation string `json:"collation,omitempty"`
	Rows      int64  `json:"rows"` // -1 unknown
	Size      int64  `json:"size"` // bytes, -1 unknown
	Free      int64  `json:"free"` // bytes a compaction would give back, -1 unknown
	Note      string `json:"note,omitempty"`
}

// DBStat is the same for the whole database.
type DBStat struct {
	Size      int64  `json:"size"`
	Free      int64  `json:"free"`
	Collation string `json:"collation,omitempty"`
	Note      string `json:"note,omitempty"`
}

// Maintainer is implemented by every dialect.
type Maintainer interface {
	Tools(ctx context.Context, ex Executor, db string) ([]Tool, error)
	// ToolSQL returns the statements for one table (o set) or for the whole
	// database (o empty). They run in order on one connection.
	ToolSQL(ctx context.Context, ex Executor, tool Tool, db string, o Object, t *TableInfo, arg string) ([]string, error)
	TableStats(ctx context.Context, ex Executor, db string) ([]TableStat, *DBStat, error)
}

const (
	grpCheck  = "ตรวจสอบและซ่อม"
	grpTune   = "บีบอัดและปรับประสิทธิภาพ"
	grpChange = "เปลี่ยนการตั้งค่า"
	grpData   = "ข้อมูล"
	grpDB     = "ทั้งฐานข้อมูล"
)

// FindTool picks a tool by id.
func FindTool(list []Tool, id string) (Tool, bool) {
	for _, t := range list {
		if t.ID == id {
			return t, true
		}
	}
	return Tool{}, false
}

// checkArg makes sure a value is one of the tool's options (they become
// identifiers or keywords in the SQL), or a whole number for number inputs.
func checkArg(t Tool, arg string) (string, error) {
	if t.Arg == "" {
		return "", nil
	}
	switch t.Input {
	case "number":
		if strings.TrimSpace(arg) == "" {
			arg = t.Default
		}
		n, err := strconv.ParseInt(strings.TrimSpace(arg), 10, 64)
		if err != nil || n < 0 {
			return "", fmt.Errorf("%s ต้องเป็นจำนวนเต็มตั้งแต่ 0 ขึ้นไป", t.Arg)
		}
		return strconv.FormatInt(n, 10), nil
	default:
		for _, o := range t.Options {
			if o.Value == arg {
				return arg, nil
			}
		}
		return "", fmt.Errorf("เลือก%sจากรายการ", t.Arg)
	}
}

func opts(values ...string) []ToolOption {
	out := make([]ToolOption, len(values))
	for i, v := range values {
		out[i] = ToolOption{Value: v, Label: v}
	}
	return out
}

func statInt(r *StmtResult, row []any, col string) int64 {
	if r.IsNull(row, col) {
		return -1
	}
	s := r.Get(row, col)
	if i := strings.IndexByte(s, '.'); i >= 0 {
		s = s[:i]
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// ---- MySQL / MariaDB ----

func (m *mysqlDialect) Tools(ctx context.Context, ex Executor, db string) ([]Tool, error) {
	meta, err := m.Meta(ctx, ex)
	if err != nil {
		return nil, err
	}
	var engines []ToolOption
	for _, e := range meta.Engines {
		if strings.EqualFold(e, "PERFORMANCE_SCHEMA") {
			continue
		}
		engines = append(engines, ToolOption{Value: e, Label: e})
	}
	var colls []ToolOption
	defColl := ""
	for _, cs := range meta.Charsets {
		for _, c := range cs.Collations {
			label := c
			if c == cs.Default {
				label += " (ค่าเริ่มต้นของ " + cs.Name + ")"
			}
			colls = append(colls, ToolOption{Value: cs.Name + ":" + c, Label: label, Group: cs.Name})
		}
		if cs.Name == "utf8mb4" {
			defColl = cs.Name + ":" + cs.Default
		}
	}
	return []Tool{
		{ID: "check", Label: "ตรวจสอบตาราง (CHECK TABLE)", Group: grpCheck, Scope: "table", Arg: "วิธีตรวจ", Input: "select",
			Options: []ToolOption{{Value: "", Label: "ปกติ"}, {Value: "QUICK", Label: "QUICK — เร็ว ไม่อ่านทุกแถว"}, {Value: "MEDIUM", Label: "MEDIUM"}, {Value: "EXTENDED", Label: "EXTENDED — ละเอียดที่สุด ช้า"}, {Value: "CHANGED", Label: "CHANGED — เฉพาะที่เปลี่ยนตั้งแต่ตรวจครั้งก่อน"}},
			Help:    "หาความเสียหายของข้อมูลและดัชนี ไม่แก้ไขอะไร"},
		{ID: "repair", Label: "ซ่อมตาราง (REPAIR TABLE)", Group: grpCheck, Scope: "table", Writes: true, Locks: true, Arg: "วิธีซ่อม", Input: "select",
			Options: []ToolOption{{Value: "", Label: "ปกติ"}, {Value: "QUICK", Label: "QUICK — ซ่อมเฉพาะดัชนี"}, {Value: "EXTENDED", Label: "EXTENDED — สร้างดัชนีใหม่ทีละแถว"}, {Value: "USE_FRM", Label: "USE_FRM — สร้างไฟล์ดัชนีใหม่จาก .frm"}},
			Help:    "ใช้ได้กับ MyISAM, Aria, ARCHIVE และ CSV — ตาราง InnoDB ให้ใช้ “สร้างตารางใหม่ (FORCE)” แทน"},
		{ID: "rebuild", Label: "สร้างตารางใหม่ (ALTER TABLE … FORCE)", Group: grpCheck, Scope: "table", Writes: true, Locks: true,
			Help: "เขียนข้อมูลและดัชนีใหม่ทั้งตาราง แก้ปัญหาเล็กน้อยของ InnoDB และคืนพื้นที่ว่าง"},
		{ID: "checksum", Label: "คำนวณ checksum (CHECKSUM TABLE)", Group: grpCheck, Scope: "table",
			Help: "ค่าตรวจสอบของข้อมูลทั้งตาราง ใช้เทียบว่าสองตาราง (เช่น ต้นทางกับสำเนา) ตรงกันหรือไม่"},
		{ID: "optimize", Label: "บีบอัดและจัดเรียงพื้นที่ (OPTIMIZE TABLE)", Group: grpTune, Scope: "table", Writes: true, Locks: true,
			Help: "คืนพื้นที่จากแถวที่ลบไปแล้ว และจัดเรียงข้อมูล/ดัชนีใหม่ ตาราง InnoDB จะถูกสร้างใหม่ทั้งตาราง ใช้เวลาตามขนาดข้อมูล"},
		{ID: "analyze", Label: "อัปเดตสถิติ (ANALYZE TABLE)", Group: grpTune, Scope: "table", Writes: true,
			Help: "เก็บสถิติการกระจายของคีย์ใหม่ ช่วยให้เลือกดัชนีได้ถูก เมื่อคิวรีช้าผิดปกติหลังข้อมูลเปลี่ยนมาก"},
		{ID: "engine", Label: "เปลี่ยน storage engine", Group: grpChange, Scope: "table", Writes: true, Locks: true, Arg: "engine", Input: "select", Options: engines, Default: meta.DefaultEngine,
			Help: "แปลงตารางไปใช้ engine อื่น (เช่น MyISAM → InnoDB) ข้อมูลถูกคัดลอกใหม่ทั้งตาราง"},
		{ID: "convert", Label: "เปลี่ยนชุดอักขระ/collation (แปลงข้อมูลทุกคอลัมน์)", Group: grpChange, Scope: "table", Writes: true, Locks: true, Arg: "collation", Input: "select", Options: colls, Default: defColl,
			Help: "ALTER TABLE … CONVERT TO CHARACTER SET — เปลี่ยนตารางและคอลัมน์ข้อความทุกคอลัมน์ และแปลงข้อมูลเดิมให้ตรงชุดอักขระใหม่ (เช่น แก้ภาษาไทยเป็น ??? หลังย้ายจาก latin1)"},
		{ID: "tablecoll", Label: "เปลี่ยน collation เริ่มต้นของตาราง (คอลัมน์เดิมไม่เปลี่ยน)", Group: grpChange, Scope: "table", Writes: true, Arg: "collation", Input: "select", Options: colls, Default: defColl,
			Help: "มีผลกับคอลัมน์ที่เพิ่มใหม่เท่านั้น ไม่แตะข้อมูลเดิม"},
		{ID: "rowformat", Label: "เปลี่ยนรูปแบบแถว (ROW_FORMAT)", Group: grpChange, Scope: "table", Writes: true, Locks: true, Arg: "รูปแบบ", Input: "select", Options: opts("DYNAMIC", "COMPRESSED", "COMPACT", "REDUNDANT"), Default: "DYNAMIC",
			Help: "InnoDB: DYNAMIC เหมาะกับงานทั่วไป, COMPRESSED บีบอัดข้อมูลให้เล็กลงแลกกับ CPU"},
		{ID: "autoinc", Label: "รีเซ็ตเลขอัตโนมัติ (AUTO_INCREMENT)", Group: grpData, Scope: "table", Writes: true, Arg: "เริ่มที่", Input: "number", Default: "1",
			Help: "ตั้งเลขถัดไปของคอลัมน์ AUTO_INCREMENT ถ้าต่ำกว่าค่าสูงสุดที่มีอยู่ (เช่น 1) จะต่อจากค่าสูงสุด + 1"},
		{ID: "truncate", Label: "ล้างข้อมูลทั้งหมด (TRUNCATE)", Group: grpData, Scope: "table", Writes: true, Danger: true, Arg: "foreign key", Input: "select",
			Options: []ToolOption{{Value: "", Label: "ปกติ (ล้างไม่ได้ถ้ามีตารางอื่นอ้างถึง)"}, {Value: "nofk", Label: "ปิดการตรวจ foreign key ระหว่างล้าง"}},
			Help:    "ลบทุกแถวอย่างรวดเร็ว เลขอัตโนมัติเริ่มใหม่ กู้คืนไม่ได้"},
		{ID: "empty", Label: "ลบทุกแถว (DELETE) — เลขอัตโนมัติเดินต่อ", Group: grpData, Scope: "table", Writes: true, Danger: true,
			Help: "ลบทีละแถวผ่าน DELETE ทำงานกับ trigger และ foreign key ตามปกติ ช้ากว่า TRUNCATE"},
		{ID: "dbcoll", Label: "เปลี่ยนชุดอักขระ/collation เริ่มต้นของฐานข้อมูล", Group: grpDB, Scope: "database", Writes: true, Arg: "collation", Input: "select", Options: colls, Default: defColl,
			Help: "มีผลกับตารางที่สร้างใหม่ ตารางเดิมให้ใช้ “เปลี่ยนชุดอักขระ/collation (แปลงข้อมูลทุกคอลัมน์)” กับทุกตาราง"},
	}, nil
}

func (m *mysqlDialect) ToolSQL(_ context.Context, _ Executor, t Tool, db string, o Object, _ *TableInfo, arg string) ([]string, error) {
	arg, err := checkArg(t, arg)
	if err != nil {
		return nil, err
	}
	ref := m.Ref(db, "", o.Name)
	suffix := func() string {
		if arg == "" {
			return ""
		}
		return " " + arg
	}
	csColl := func() (string, string) {
		cs, coll, _ := strings.Cut(arg, ":")
		return cs, coll
	}
	switch t.ID {
	case "check":
		return []string{"CHECK TABLE " + ref + suffix()}, nil
	case "repair":
		return []string{"REPAIR TABLE " + ref + suffix()}, nil
	case "rebuild":
		return []string{"ALTER TABLE " + ref + " FORCE"}, nil
	case "checksum":
		return []string{"CHECKSUM TABLE " + ref}, nil
	case "optimize":
		return []string{"OPTIMIZE TABLE " + ref}, nil
	case "analyze":
		return []string{"ANALYZE TABLE " + ref}, nil
	case "engine":
		return []string{"ALTER TABLE " + ref + " ENGINE = " + arg}, nil
	case "convert":
		cs, coll := csColl()
		return []string{"ALTER TABLE " + ref + " CONVERT TO CHARACTER SET " + cs + " COLLATE " + coll}, nil
	case "tablecoll":
		cs, coll := csColl()
		return []string{"ALTER TABLE " + ref + " DEFAULT CHARACTER SET " + cs + " COLLATE " + coll}, nil
	case "rowformat":
		return []string{"ALTER TABLE " + ref + " ROW_FORMAT = " + arg}, nil
	case "autoinc":
		return []string{"ALTER TABLE " + ref + " AUTO_INCREMENT = " + arg}, nil
	case "truncate":
		if arg == "nofk" {
			return []string{"SET FOREIGN_KEY_CHECKS = 0", "TRUNCATE TABLE " + ref, "SET FOREIGN_KEY_CHECKS = 1"}, nil
		}
		return []string{"TRUNCATE TABLE " + ref}, nil
	case "empty":
		return []string{"DELETE FROM " + ref}, nil
	case "dbcoll":
		cs, coll := csColl()
		return []string{"ALTER DATABASE " + m.Quote(db) + " CHARACTER SET " + cs + " COLLATE " + coll}, nil
	}
	return nil, fmt.Errorf("ไม่รู้จักเครื่องมือ %s", t.ID)
}

func (m *mysqlDialect) TableStats(ctx context.Context, ex Executor, db string) ([]TableStat, *DBStat, error) {
	res, err := ex.Exec(ctx, "", []Stmt{
		{SQL: "SELECT TABLE_NAME, ENGINE, TABLE_COLLATION, ROW_FORMAT, TABLE_ROWS, DATA_LENGTH + INDEX_LENGTH AS SIZE, DATA_FREE, AUTO_INCREMENT FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_TYPE = 'BASE TABLE' ORDER BY TABLE_NAME", Params: []any{db}},
		{SQL: "SELECT DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?", Params: []any{db}},
	}, ExecOptions{Limit: -1})
	if err != nil {
		return nil, nil, err
	}
	if res[0].Error != "" {
		return nil, nil, fmt.Errorf("%s", res[0].Error)
	}
	r := &res[0]
	out := make([]TableStat, 0, len(r.Rows))
	dbs := &DBStat{Size: 0, Free: 0}
	for _, row := range r.Rows {
		s := TableStat{Name: r.Get(row, "TABLE_NAME"), Engine: r.Get(row, "ENGINE"), Collation: r.Get(row, "TABLE_COLLATION"),
			Rows: statInt(r, row, "TABLE_ROWS"), Size: statInt(r, row, "SIZE"), Free: statInt(r, row, "DATA_FREE")}
		var note []string
		if f := r.Get(row, "ROW_FORMAT"); f != "" {
			note = append(note, "ROW_FORMAT "+f)
		}
		if !r.IsNull(row, "AUTO_INCREMENT") {
			note = append(note, "AUTO_INCREMENT "+r.Get(row, "AUTO_INCREMENT"))
		}
		s.Note = strings.Join(note, " · ")
		if s.Size > 0 {
			dbs.Size += s.Size
		}
		if s.Free > 0 {
			dbs.Free += s.Free
		}
		out = append(out, s)
	}
	if len(res) > 1 && res[1].Error == "" && len(res[1].Rows) > 0 {
		dbs.Collation = res[1].Get(res[1].Rows[0], "DEFAULT_COLLATION_NAME")
	}
	return out, dbs, nil
}

// ---- PostgreSQL ----

func (p *pgDialect) Tools(ctx context.Context, ex Executor, db string) ([]Tool, error) {
	res, err := ex.Exec(ctx, db, []Stmt{
		{SQL: "SELECT rolname FROM pg_roles WHERE rolname NOT LIKE 'pg\\_%' ORDER BY rolname"},
		{SQL: "SELECT spcname FROM pg_tablespace ORDER BY spcname"},
		{SQL: "SELECT collname FROM pg_collation WHERE collencoding IN (-1, (SELECT encoding FROM pg_database WHERE datname = current_database())) ORDER BY collname <> 'default', collname <> 'C', collname"},
		{SQL: "SELECT current_user"},
	}, ExecOptions{Limit: -1})
	if err != nil {
		return nil, err
	}
	col := func(i int) []ToolOption {
		if i >= len(res) || res[i].Error != "" {
			return nil
		}
		return opts(rowsToStrings(&res[i], 0)...)
	}
	me := ""
	if len(res) > 3 && res[3].Error == "" && len(res[3].Rows) > 0 {
		me = Str(res[3].Rows[0][0])
	}
	return []Tool{
		{ID: "vacuum", Label: "เก็บกวาดแถวที่ตายแล้ว (VACUUM)", Group: grpTune, Scope: "table", Writes: true, Arg: "แบบ", Input: "select",
			Options: []ToolOption{{Value: "ANALYZE", Label: "พร้อมอัปเดตสถิติ (VACUUM ANALYZE)"}, {Value: "", Label: "VACUUM อย่างเดียว"}}, Default: "ANALYZE",
			Help: "นำพื้นที่ของแถวที่ถูกลบ/แก้ไขกลับมาใช้ใหม่ ไม่ล็อกตาราง ทำงานได้ระหว่างใช้งาน"},
		{ID: "vacuumfull", Label: "บีบอัดคืนพื้นที่ให้ระบบ (VACUUM FULL)", Group: grpTune, Scope: "table", Writes: true, Locks: true,
			Help: "เขียนตารางใหม่ทั้งตารางให้เล็กที่สุดและคืนพื้นที่ดิสก์ ล็อกตารางทั้งอ่านและเขียนจนเสร็จ ต้องมีที่ว่างบนดิสก์เท่าขนาดตาราง"},
		{ID: "analyze", Label: "อัปเดตสถิติ (ANALYZE)", Group: grpTune, Scope: "table", Writes: true,
			Help: "เก็บสถิติใหม่ให้ตัววางแผนคิวรี เมื่อคิวรีช้าผิดปกติหลังข้อมูลเปลี่ยนมาก"},
		{ID: "reindex", Label: "สร้างดัชนีใหม่ (REINDEX)", Group: grpCheck, Scope: "table", Writes: true, Locks: true,
			Help: "สร้างดัชนีทั้งหมดของตารางใหม่ แก้ดัชนีที่บวมหรือเสียหาย ล็อกการเขียนระหว่างทำ"},
		{ID: "owner", Label: "เปลี่ยนเจ้าของตาราง (OWNER)", Group: grpChange, Scope: "table", Writes: true, Arg: "เจ้าของ", Input: "select", Options: col(0), Default: me,
			Help: "ALTER TABLE … OWNER TO — ต้องเป็นเจ้าของเดิมหรือ superuser"},
		{ID: "tablespace", Label: "ย้าย tablespace", Group: grpChange, Scope: "table", Writes: true, Locks: true, Arg: "tablespace", Input: "select", Options: col(1), Default: "pg_default",
			Help: "ย้ายไฟล์ข้อมูลของตารางไปยัง tablespace อื่น ล็อกตารางระหว่างย้าย"},
		{ID: "collation", Label: "เปลี่ยน collation ของคอลัมน์ข้อความทั้งหมด", Group: grpChange, Scope: "table", Writes: true, Locks: true, Arg: "collation", Input: "select", Options: col(2), Default: "default", Info: true,
			Help: "PostgreSQL กำหนด collation รายคอลัมน์ เครื่องมือนี้เปลี่ยนทุกคอลัมน์ char / varchar / text ของตาราง (ดัชนีที่เกี่ยวข้องจะถูกสร้างใหม่)"},
		{ID: "resetseq", Label: "รีเซ็ตเลขอัตโนมัติให้ต่อจากค่าสูงสุด", Group: grpData, Scope: "table", Writes: true,
			Help: "ตั้ง sequence ของคอลัมน์ serial / identity ให้เลขถัดไปเป็นค่าสูงสุดในตาราง + 1 (แก้ปัญหา duplicate key หลังนำเข้าข้อมูล)"},
		{ID: "truncate", Label: "ล้างข้อมูลทั้งหมด (TRUNCATE)", Group: grpData, Scope: "table", Writes: true, Danger: true, Arg: "ตัวเลือก", Input: "select",
			Options: []ToolOption{{Value: "restart", Label: "เริ่มเลขอัตโนมัติใหม่ (RESTART IDENTITY)"}, {Value: "", Label: "เลขอัตโนมัติเดินต่อ"}, {Value: "cascade", Label: "เริ่มเลขใหม่ และล้างตารางที่อ้างถึงด้วย (CASCADE)"}}, Default: "restart",
			Help: "ลบทุกแถวอย่างรวดเร็ว กู้คืนไม่ได้ CASCADE จะล้างตารางอื่นที่มี foreign key ชี้มาที่ตารางนี้ด้วย"},
		{ID: "empty", Label: "ลบทุกแถว (DELETE)", Group: grpData, Scope: "table", Writes: true, Danger: true,
			Help: "ลบทีละแถว ทำงานกับ trigger และ foreign key ตามปกติ ช้ากว่า TRUNCATE"},
		{ID: "dbvacuum", Label: "VACUUM ANALYZE ทั้งฐานข้อมูล", Group: grpDB, Scope: "database", Writes: true,
			Help: "เก็บกวาดและอัปเดตสถิติทุกตาราง ไม่ล็อกตาราง"},
		{ID: "dbvacuumfull", Label: "VACUUM FULL ทั้งฐานข้อมูล", Group: grpDB, Scope: "database", Writes: true, Locks: true,
			Help: "บีบอัดทุกตารางและคืนพื้นที่ดิสก์ ล็อกทีละตารางจนเสร็จ ควรทำนอกเวลาใช้งาน"},
		{ID: "dbanalyze", Label: "ANALYZE ทั้งฐานข้อมูล", Group: grpDB, Scope: "database", Writes: true,
			Help: "อัปเดตสถิติของทุกตาราง"},
		{ID: "dbreindex", Label: "REINDEX ทั้งฐานข้อมูล", Group: grpDB, Scope: "database", Writes: true, Locks: true,
			Help: "สร้างดัชนีทุกตัวในฐานข้อมูลใหม่ ใช้เวลานานและล็อกการเขียน"},
	}, nil
}

func (p *pgDialect) ToolSQL(_ context.Context, _ Executor, t Tool, db string, o Object, info *TableInfo, arg string) ([]string, error) {
	arg, err := checkArg(t, arg)
	if err != nil {
		return nil, err
	}
	ref := p.Ref("", o.Schema, o.Name)
	switch t.ID {
	case "vacuum":
		if arg == "ANALYZE" {
			return []string{"VACUUM (ANALYZE) " + ref}, nil
		}
		return []string{"VACUUM " + ref}, nil
	case "vacuumfull":
		return []string{"VACUUM FULL " + ref}, nil
	case "analyze":
		return []string{"ANALYZE " + ref}, nil
	case "reindex":
		return []string{"REINDEX TABLE " + ref}, nil
	case "owner":
		return []string{"ALTER TABLE " + ref + " OWNER TO " + p.Quote(arg)}, nil
	case "tablespace":
		return []string{"ALTER TABLE " + ref + " SET TABLESPACE " + p.Quote(arg)}, nil
	case "collation":
		var parts []string
		for _, c := range info.Columns {
			lt := strings.ToLower(c.Type)
			if c.Generated != "" || !(strings.Contains(lt, "char") || lt == "text" || lt == "citext" || lt == "name") {
				continue
			}
			parts = append(parts, "ALTER COLUMN "+p.Quote(c.Name)+" TYPE "+c.Type+" COLLATE "+p.Quote(arg))
		}
		if len(parts) == 0 {
			return nil, nil
		}
		return []string{"ALTER TABLE " + ref + " " + strings.Join(parts, ", ")}, nil
	case "resetseq":
		// Every serial/identity column of the table, whatever it is called.
		return []string{`DO $dbx$
DECLARE r record;
BEGIN
  FOR r IN SELECT a.attname, pg_get_serial_sequence(` + stdLit(ref) + `, a.attname) AS seq
    FROM pg_attribute a WHERE a.attrelid = ` + stdLit(ref) + `::regclass AND a.attnum > 0 AND NOT a.attisdropped
  LOOP
    IF r.seq IS NOT NULL THEN
      EXECUTE format('SELECT setval(%L, COALESCE((SELECT MAX(%I) FROM %s), 0) + 1, false)', r.seq, r.attname, ` + stdLit(ref) + `);
    END IF;
  END LOOP;
END $dbx$`}, nil
	case "truncate":
		switch arg {
		case "restart":
			return []string{"TRUNCATE TABLE " + ref + " RESTART IDENTITY"}, nil
		case "cascade":
			return []string{"TRUNCATE TABLE " + ref + " RESTART IDENTITY CASCADE"}, nil
		}
		return []string{"TRUNCATE TABLE " + ref}, nil
	case "empty":
		return []string{"DELETE FROM " + ref}, nil
	case "dbvacuum":
		return []string{"VACUUM (ANALYZE)"}, nil
	case "dbvacuumfull":
		return []string{"VACUUM FULL"}, nil
	case "dbanalyze":
		return []string{"ANALYZE"}, nil
	case "dbreindex":
		return []string{"REINDEX DATABASE " + p.Quote(db)}, nil
	}
	return nil, fmt.Errorf("ไม่รู้จักเครื่องมือ %s", t.ID)
}

func (p *pgDialect) TableStats(ctx context.Context, ex Executor, db string) ([]TableStat, *DBStat, error) {
	res, err := ex.Exec(ctx, db, []Stmt{
		{SQL: `SELECT n.nspname AS schema, c.relname AS name, pg_total_relation_size(c.oid) AS size, c.reltuples::bigint AS rows,
  COALESCE(s.n_dead_tup, 0) AS dead, pg_get_userbyid(c.relowner) AS owner, COALESCE(t.spcname, '') AS tablespace,
  to_char(GREATEST(s.last_vacuum, s.last_autovacuum), 'YYYY-MM-DD HH24:MI') AS vacuumed
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN pg_stat_user_tables s ON s.relid = c.oid
LEFT JOIN pg_tablespace t ON t.oid = c.reltablespace
WHERE c.relkind IN ('r', 'p') AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_toast%'
ORDER BY 1, 2`},
		{SQL: "SELECT pg_database_size(current_database()) AS size, datcollate FROM pg_database WHERE datname = current_database()"},
	}, ExecOptions{Limit: -1})
	if err != nil {
		return nil, nil, err
	}
	if res[0].Error != "" {
		return nil, nil, fmt.Errorf("%s", res[0].Error)
	}
	r := &res[0]
	out := make([]TableStat, 0, len(r.Rows))
	for _, row := range r.Rows {
		s := TableStat{Schema: r.Get(row, "schema"), Name: r.Get(row, "name"), Rows: statInt(r, row, "rows"), Size: statInt(r, row, "size"), Free: -1}
		if s.Rows < 0 {
			s.Rows = -1
		}
		note := []string{"เจ้าของ " + r.Get(row, "owner")}
		if ts := r.Get(row, "tablespace"); ts != "" {
			note = append(note, "tablespace "+ts)
		}
		if d := statInt(r, row, "dead"); d > 0 {
			note = append(note, "แถวที่ตายแล้ว "+strconv.FormatInt(d, 10))
		}
		if v := r.Get(row, "vacuumed"); v != "" {
			note = append(note, "VACUUM ล่าสุด "+v)
		}
		s.Note = strings.Join(note, " · ")
		out = append(out, s)
	}
	dbs := &DBStat{Size: -1, Free: -1}
	if len(res) > 1 && res[1].Error == "" && len(res[1].Rows) > 0 {
		dbs.Size = statInt(&res[1], res[1].Rows[0], "size")
		dbs.Collation = res[1].Get(res[1].Rows[0], "datcollate")
	}
	return out, dbs, nil
}

// ---- SQLite ----

func (s *sqliteDialect) Tools(context.Context, Executor, string) ([]Tool, error) {
	return []Tool{
		{ID: "integrity", Label: "ตรวจความสมบูรณ์ของตาราง (integrity_check)", Group: grpCheck, Scope: "table",
			Help: "ตรวจหน้าข้อมูลและดัชนีของตารางนี้ ตอบ ok เมื่อไม่พบปัญหา"},
		{ID: "fkcheck", Label: "ตรวจ foreign key (foreign_key_check)", Group: grpCheck, Scope: "table",
			Help: "หาแถวที่อ้างถึงแถวที่ไม่มีอยู่ในตารางแม่"},
		{ID: "reindex", Label: "สร้างดัชนีใหม่ (REINDEX)", Group: grpCheck, Scope: "table", Writes: true,
			Help: "สร้างดัชนีทั้งหมดของตารางใหม่"},
		{ID: "analyze", Label: "อัปเดตสถิติ (ANALYZE)", Group: grpTune, Scope: "table", Writes: true,
			Help: "เก็บสถิติใหม่ให้ตัววางแผนคิวรี"},
		{ID: "resetseq", Label: "รีเซ็ตเลขอัตโนมัติให้ต่อจากค่าสูงสุด", Group: grpData, Scope: "table", Writes: true,
			Help: "สำหรับตารางที่ใช้ AUTOINCREMENT: ตั้งเลขถัดไปเป็นค่าสูงสุดในตาราง + 1"},
		{ID: "truncate", Label: "ล้างข้อมูลทั้งหมดและเริ่มเลขใหม่", Group: grpData, Scope: "table", Writes: true, Danger: true,
			Help: "ลบทุกแถว และเริ่มเลข AUTOINCREMENT ใหม่ กู้คืนไม่ได้"},
		{ID: "empty", Label: "ลบทุกแถว (DELETE) — เลขอัตโนมัติเดินต่อ", Group: grpData, Scope: "table", Writes: true, Danger: true,
			Help: "ลบทุกแถวโดยไม่แตะลำดับเลข AUTOINCREMENT"},
		{ID: "vacuum", Label: "บีบอัดไฟล์ฐานข้อมูล (VACUUM)", Group: grpDB, Scope: "database", Writes: true, Locks: true,
			Help: "เขียนไฟล์ใหม่ให้เล็กที่สุด คืนพื้นที่ของข้อมูลที่ลบไปแล้ว ต้องมีที่ว่างบนดิสก์เท่าขนาดไฟล์ และห้ามมีการเขียนจากที่อื่นระหว่างทำ"},
		{ID: "dbintegrity", Label: "ตรวจความสมบูรณ์ทั้งไฟล์ (integrity_check)", Group: grpDB, Scope: "database",
			Help: "ตรวจทุกหน้าในไฟล์อย่างละเอียด ตอบ ok เมื่อไม่พบปัญหา"},
		{ID: "dbquick", Label: "ตรวจแบบเร็ว (quick_check)", Group: grpDB, Scope: "database",
			Help: "เหมือน integrity_check แต่ไม่ตรวจเนื้อหาดัชนี เร็วกว่ามาก"},
		{ID: "dbfk", Label: "ตรวจ foreign key ทั้งไฟล์", Group: grpDB, Scope: "database",
			Help: "หาแถวที่อ้างถึงแถวที่ไม่มีอยู่ ในทุกตาราง"},
		{ID: "dbanalyze", Label: "ANALYZE ทั้งไฟล์", Group: grpDB, Scope: "database", Writes: true, Help: "อัปเดตสถิติของทุกตาราง"},
		{ID: "optimize", Label: "ปรับแต่งอัตโนมัติ (PRAGMA optimize)", Group: grpDB, Scope: "database", Writes: true,
			Help: "ให้ SQLite อัปเดตสถิติเฉพาะที่จำเป็น เหมาะทำเป็นประจำ"},
		{ID: "dbreindex", Label: "REINDEX ทั้งไฟล์", Group: grpDB, Scope: "database", Writes: true, Help: "สร้างดัชนีทุกตัวใหม่"},
		{ID: "checkpoint", Label: "รวม WAL กลับเข้าไฟล์หลัก (wal_checkpoint)", Group: grpDB, Scope: "database", Writes: true,
			Help: "เขียนข้อมูลจากไฟล์ -wal กลับเข้าไฟล์หลักและย่อไฟล์ -wal (ใช้เมื่อเปิดโหมด WAL)"},
		{ID: "journal", Label: "เปลี่ยน journal mode", Group: grpDB, Scope: "database", Writes: true, Arg: "โหมด", Input: "select",
			Options: []ToolOption{{Value: "WAL", Label: "WAL — อ่านและเขียนพร้อมกันได้ดี"}, {Value: "DELETE", Label: "DELETE — ค่าเริ่มต้นของ SQLite"}, {Value: "TRUNCATE", Label: "TRUNCATE"}, {Value: "PERSIST", Label: "PERSIST"}, {Value: "MEMORY", Label: "MEMORY"}, {Value: "OFF", Label: "OFF — ไม่มี rollback (เสี่ยง)"}}, Default: "WAL",
			Help: "วิธีเก็บการเปลี่ยนแปลงก่อน commit — WAL ทำให้ผู้อ่านไม่ถูกบล็อกระหว่างเขียน"},
		{ID: "autovacuum", Label: "ตั้งค่าบีบอัดอัตโนมัติ (auto_vacuum)", Group: grpDB, Scope: "database", Writes: true, Locks: true, Arg: "โหมด", Input: "select",
			Options: []ToolOption{{Value: "FULL", Label: "FULL — คืนพื้นที่ทุกครั้งที่ commit"}, {Value: "INCREMENTAL", Label: "INCREMENTAL — คืนเมื่อสั่ง incremental_vacuum"}, {Value: "NONE", Label: "NONE — ไม่คืนอัตโนมัติ (ค่าเริ่มต้น)"}}, Default: "FULL",
			Help: "ตั้งค่าแล้วจะ VACUUM ทั้งไฟล์หนึ่งครั้งเพื่อให้มีผล"},
	}, nil
}

func (s *sqliteDialect) ToolSQL(ctx context.Context, ex Executor, t Tool, db string, o Object, _ *TableInfo, arg string) ([]string, error) {
	arg, err := checkArg(t, arg)
	if err != nil {
		return nil, err
	}
	if db == "" {
		db = "main"
	}
	schema := s.Quote(db)
	ref := s.Ref(db, "", o.Name)
	hasSeq := func() bool {
		r, err := Query(ctx, ex, db, "SELECT 1 FROM "+schema+".sqlite_master WHERE type = 'table' AND name = 'sqlite_sequence'")
		return err == nil && len(r.Rows) > 0
	}
	switch t.ID {
	case "integrity":
		return []string{"PRAGMA " + schema + ".integrity_check(" + s.Quote(o.Name) + ")"}, nil
	case "fkcheck":
		return []string{"PRAGMA " + schema + ".foreign_key_check(" + s.Quote(o.Name) + ")"}, nil
	case "reindex":
		return []string{"REINDEX " + ref}, nil
	case "analyze":
		return []string{"ANALYZE " + ref}, nil
	case "resetseq":
		if !hasSeq() {
			return nil, nil
		}
		return []string{"UPDATE " + schema + ".sqlite_sequence SET seq = (SELECT COALESCE(MAX(rowid), 0) FROM " + ref + ") WHERE name = " + stdLit(o.Name)}, nil
	case "truncate":
		out := []string{"DELETE FROM " + ref}
		if hasSeq() {
			out = append(out, "DELETE FROM "+schema+".sqlite_sequence WHERE name = "+stdLit(o.Name))
		}
		return out, nil
	case "empty":
		return []string{"DELETE FROM " + ref}, nil
	case "vacuum":
		return []string{"VACUUM " + schema}, nil
	case "dbintegrity":
		return []string{"PRAGMA " + schema + ".integrity_check"}, nil
	case "dbquick":
		return []string{"PRAGMA " + schema + ".quick_check"}, nil
	case "dbfk":
		return []string{"PRAGMA " + schema + ".foreign_key_check"}, nil
	case "dbanalyze":
		return []string{"ANALYZE " + schema}, nil
	case "optimize":
		return []string{"PRAGMA " + schema + ".optimize"}, nil
	case "dbreindex":
		return []string{"REINDEX"}, nil
	case "checkpoint":
		return []string{"PRAGMA " + schema + ".wal_checkpoint(TRUNCATE)"}, nil
	case "journal":
		return []string{"PRAGMA " + schema + ".journal_mode = " + arg}, nil
	case "autovacuum":
		return []string{"PRAGMA " + schema + ".auto_vacuum = " + arg, "VACUUM " + schema}, nil
	}
	return nil, fmt.Errorf("ไม่รู้จักเครื่องมือ %s", t.ID)
}

func (s *sqliteDialect) TableStats(ctx context.Context, ex Executor, db string) ([]TableStat, *DBStat, error) {
	if db == "" {
		db = "main"
	}
	schema := s.Quote(db)
	res, err := ex.Exec(ctx, db, []Stmt{
		{SQL: "SELECT name FROM " + schema + ".sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\\_%' ESCAPE '\\' ORDER BY name"},
		{SQL: "PRAGMA " + schema + ".page_count"},
		{SQL: "PRAGMA " + schema + ".page_size"},
		{SQL: "PRAGMA " + schema + ".freelist_count"},
		{SQL: "PRAGMA " + schema + ".journal_mode"},
		{SQL: "PRAGMA " + schema + ".auto_vacuum"},
		// dbstat is optional in SQLite builds; without it sizes stay unknown.
		{SQL: "SELECT name, SUM(pgsize) AS size FROM dbstat(" + stdLit(db) + ") GROUP BY name"},
	}, ExecOptions{Limit: -1})
	if err != nil {
		return nil, nil, err
	}
	if res[0].Error != "" {
		return nil, nil, fmt.Errorf("%s", res[0].Error)
	}
	one := func(i int) int64 {
		if i >= len(res) || res[i].Error != "" || len(res[i].Rows) == 0 {
			return -1
		}
		n, err := strconv.ParseInt(Str(res[i].Rows[0][0]), 10, 64)
		if err != nil {
			return -1
		}
		return n
	}
	sizes := map[string]int64{}
	if len(res) > 6 && res[6].Error == "" {
		for _, row := range res[6].Rows {
			n, _ := strconv.ParseInt(Str(row[1]), 10, 64)
			sizes[Str(row[0])] = n
		}
	}
	var out []TableStat
	for _, row := range res[0].Rows {
		name := Str(row[0])
		st := TableStat{Name: name, Rows: -1, Size: -1, Free: -1}
		if n, ok := sizes[name]; ok {
			st.Size = n
		}
		out = append(out, st)
	}
	pages, size, free := one(1), one(2), one(3)
	dbs := &DBStat{Size: -1, Free: -1}
	if pages >= 0 && size > 0 {
		dbs.Size = pages * size
		if free >= 0 {
			dbs.Free = free * size
		}
	}
	var note []string
	if len(res) > 4 && res[4].Error == "" && len(res[4].Rows) > 0 {
		note = append(note, "journal_mode "+Str(res[4].Rows[0][0]))
	}
	if av := one(5); av >= 0 {
		note = append(note, "auto_vacuum "+map[int64]string{0: "NONE", 1: "FULL", 2: "INCREMENTAL"}[av])
	}
	dbs.Note = strings.Join(note, " · ")
	return out, dbs, nil
}
