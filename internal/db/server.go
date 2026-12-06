package db

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Server administration: what is running, how the server is set up, and
// the few commands a DBA issues to the server itself.

// ServerItem is one line of the overview. Kind tells the window how to
// format Value: bytes, seconds, count, percent or text.
type ServerItem struct {
	Group string `json:"group"`
	Name  string `json:"name"`
	Value string `json:"value"`
	Kind  string `json:"kind,omitempty"`
	Hint  string `json:"hint,omitempty"`
}

type ServerSetting struct {
	Name     string   `json:"name"`
	Value    string   `json:"value"`
	Unit     string   `json:"unit,omitempty"`
	Category string   `json:"category,omitempty"`
	Desc     string   `json:"desc,omitempty"`
	Kind     string   `json:"kind,omitempty"` // bool | int | real | enum | string
	Options  []string `json:"options,omitempty"`
	Editable bool     `json:"editable"`
	Restart  bool     `json:"restart,omitempty"` // takes effect after a restart
	Pending  bool     `json:"pending,omitempty"` // changed, waiting for a restart
}

// Processes is the list of sessions: a result set plus which column holds
// the id to kill.
type Processes struct {
	StmtResult
	IDCol    string   `json:"idCol"`
	SQLCol   string   `json:"sqlCol"`
	TimeCol  string   `json:"timeCol"`
	IdleCol  string   `json:"idleCol"` // column whose value IdleValue means "doing nothing"
	IdleVals []string `json:"idleVals"`
	CanQuery bool     `json:"canQuery"` // can stop just the statement, keeping the session
}

type ServerAdmin interface {
	ServerOverview(ctx context.Context, ex Executor) ([]ServerItem, error)
	Processes(ctx context.Context, ex Executor) (*Processes, error)
	KillSQL(id string, session bool) (string, error)
	ServerSettings(ctx context.Context, ex Executor) ([]ServerSetting, error)
	SettingSQL(s ServerSetting, value string) ([]string, error)
	ServerActions() []Tool
	ServerActionSQL(id string) ([]string, error)
}

var reSettingName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*$`)

func numericID(id string) (string, error) {
	if _, err := strconv.ParseUint(strings.TrimSpace(id), 10, 64); err != nil {
		return "", fmt.Errorf("รหัสการเชื่อมต่อ %q ไม่ถูกต้อง", id)
	}
	return strings.TrimSpace(id), nil
}

// queries runs several read statements and keeps the ones that worked:
// some need privileges the account may not have.
func queries(ctx context.Context, ex Executor, db string, sqls ...string) []*StmtResult {
	stmts := make([]Stmt, len(sqls))
	for i, s := range sqls {
		stmts[i] = Stmt{SQL: s}
	}
	out := make([]*StmtResult, len(sqls))
	res, err := ex.Exec(ctx, db, stmts, ExecOptions{Limit: -1})
	if err != nil {
		return out
	}
	for i := range res {
		if res[i].Error == "" && i < len(out) {
			out[i] = &res[i]
		}
	}
	return out
}

func pick(list []Tool, id string) ([]string, error) {
	for _, t := range list {
		if t.ID == id {
			return nil, nil
		}
	}
	return nil, fmt.Errorf("ไม่รู้จักคำสั่ง %s", id)
}

// ---- MySQL / MariaDB ----

func (m *mysqlDialect) ServerOverview(ctx context.Context, ex Executor) ([]ServerItem, error) {
	r := queries(ctx, ex, "",
		"SELECT VERSION() AS version, @@hostname AS host, @@port AS port, @@datadir AS datadir, @@character_set_server AS charset, @@collation_server AS coll, @@default_storage_engine AS engine, @@max_connections AS maxconn, @@innodb_buffer_pool_size AS pool, @@system_time_zone AS tz",
		"SHOW GLOBAL STATUS",
		"SELECT TABLE_SCHEMA, SUM(DATA_LENGTH + INDEX_LENGTH) FROM information_schema.TABLES GROUP BY TABLE_SCHEMA ORDER BY 2 DESC")
	if r[0] == nil {
		return nil, errors.New("อ่านข้อมูลเซิร์ฟเวอร์ไม่ได้")
	}
	var out []ServerItem
	add := func(g, n, v, k string) { out = append(out, ServerItem{Group: g, Name: n, Value: v, Kind: k}) }
	row := r[0].Rows[0]
	g := "เซิร์ฟเวอร์"
	add(g, "รุ่น", r[0].Get(row, "version"), "")
	add(g, "เครื่อง", r[0].Get(row, "host")+":"+r[0].Get(row, "port"), "")
	add(g, "โฟลเดอร์ข้อมูล", r[0].Get(row, "datadir"), "")
	add(g, "ชุดอักขระ / collation", r[0].Get(row, "charset")+" / "+r[0].Get(row, "coll"), "")
	add(g, "engine เริ่มต้น", r[0].Get(row, "engine"), "")
	add(g, "เขตเวลา", r[0].Get(row, "tz"), "")
	add(g, "เชื่อมต่อได้สูงสุด", r[0].Get(row, "maxconn"), "count")
	add(g, "InnoDB buffer pool", r[0].Get(row, "pool"), "bytes")
	if st := r[1]; st != nil {
		v := map[string]string{}
		for _, row := range st.Rows {
			v[strings.ToLower(Str(row[0]))] = Str(row[1])
		}
		u := "การใช้งาน"
		add(u, "ทำงานมาแล้ว", v["uptime"], "seconds")
		add(u, "เชื่อมต่ออยู่ / กำลังทำงาน", v["threads_connected"]+" / "+v["threads_running"], "")
		add(u, "การเชื่อมต่อทั้งหมด (สะสม)", v["connections"], "count")
		add(u, "เชื่อมต่อไม่สำเร็จ (สะสม)", v["aborted_connects"], "count")
		add(u, "คำสั่งทั้งหมด (สะสม)", v["questions"], "count")
		if up, _ := strconv.ParseFloat(v["uptime"], 64); up > 0 {
			q, _ := strconv.ParseFloat(v["questions"], 64)
			add(u, "คำสั่งต่อวินาที (เฉลี่ย)", strconv.FormatFloat(q/up, 'f', 1, 64), "")
		}
		add(u, "SELECT / INSERT / UPDATE / DELETE", v["com_select"]+" / "+v["com_insert"]+" / "+v["com_update"]+" / "+v["com_delete"], "")
		add(u, "คิวรีช้า (slow queries)", v["slow_queries"], "count")
		add(u, "รับ / ส่งข้อมูล", fmtBytesShort(v["bytes_received"])+" / "+fmtBytesShort(v["bytes_sent"]), "")
		if req, _ := strconv.ParseFloat(v["innodb_buffer_pool_read_requests"], 64); req > 0 {
			miss, _ := strconv.ParseFloat(v["innodb_buffer_pool_reads"], 64)
			add(u, "อ่านจากหน่วยความจำ (buffer pool hit)", strconv.FormatFloat(100*(1-miss/req), 'f', 2, 64), "percent")
		}
		add(u, "ตารางชั่วคราวบนดิสก์", v["created_tmp_disk_tables"], "count")
	}
	if d := r[2]; d != nil {
		for _, row := range d.Rows {
			add("ขนาดฐานข้อมูล", Str(row[0]), Str(row[1]), "bytes")
		}
	}
	return out, nil
}

func fmtBytesShort(s string) string {
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return s
	}
	u := []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	for n >= 1024 && i < len(u)-1 {
		n /= 1024
		i++
	}
	return strconv.FormatFloat(n, 'f', 1, 64) + " " + u[i]
}

func (m *mysqlDialect) Processes(ctx context.Context, ex Executor) (*Processes, error) {
	r, err := Query(ctx, ex, "", "SELECT ID, USER, HOST, DB, COMMAND, TIME, STATE, INFO FROM information_schema.PROCESSLIST WHERE ID <> CONNECTION_ID() ORDER BY COMMAND = 'Sleep', TIME DESC")
	if err != nil {
		return nil, err
	}
	return &Processes{StmtResult: *r, IDCol: "ID", SQLCol: "INFO", TimeCol: "TIME", IdleCol: "COMMAND", IdleVals: []string{"Sleep", "Daemon"}, CanQuery: true}, nil
}

func (m *mysqlDialect) KillSQL(id string, session bool) (string, error) {
	n, err := numericID(id)
	if err != nil {
		return "", err
	}
	if session {
		return "KILL " + n, nil
	}
	return "KILL QUERY " + n, nil
}

func (m *mysqlDialect) ServerSettings(ctx context.Context, ex Executor) ([]ServerSetting, error) {
	r, err := Query(ctx, ex, "", "SHOW GLOBAL VARIABLES")
	if err != nil {
		return nil, err
	}
	var out []ServerSetting
	for _, row := range r.Rows {
		s := ServerSetting{Name: Str(row[0]), Value: Str(row[1]), Editable: true}
		switch up := strings.ToUpper(s.Value); {
		case up == "ON" || up == "OFF":
			s.Kind, s.Options = "bool", []string{"ON", "OFF"}
		case reNumber.MatchString(s.Value):
			s.Kind = "int"
		default:
			s.Kind = "string"
		}
		if i := strings.IndexByte(s.Name, '_'); i > 0 {
			s.Category = s.Name[:i]
		}
		out = append(out, s)
	}
	return out, nil
}

func (m *mysqlDialect) SettingSQL(s ServerSetting, value string) ([]string, error) {
	if !reSettingName.MatchString(s.Name) {
		return nil, fmt.Errorf("ชื่อค่าตั้ง %q ไม่ถูกต้อง", s.Name)
	}
	v := strings.TrimSpace(value)
	switch {
	case v == "":
		v = "''"
	case reNumber.MatchString(v), strings.EqualFold(v, "ON"), strings.EqualFold(v, "OFF"), strings.EqualFold(v, "DEFAULT"):
	default:
		v = m.Lit(v)
	}
	return []string{"SET GLOBAL " + s.Name + " = " + v}, nil
}

func (m *mysqlDialect) ServerActions() []Tool {
	return []Tool{
		{ID: "flush_privileges", Label: "โหลดสิทธิ์ผู้ใช้ใหม่ (FLUSH PRIVILEGES)", Help: "ใช้หลังแก้ตาราง mysql.* ด้วยมือ"},
		{ID: "flush_tables", Label: "ปิดตารางที่เปิดค้าง (FLUSH TABLES)", Help: "ล้างแคชตารางที่เปิดไว้"},
		{ID: "flush_logs", Label: "ขึ้นไฟล์ log ใหม่ (FLUSH LOGS)", Help: "ปิดแล้วเปิดไฟล์ log ใหม่ (binary log, error log ฯลฯ)"},
		{ID: "flush_status", Label: "รีเซ็ตตัวนับสถานะ (FLUSH STATUS)", Help: "เริ่มนับค่า SHOW STATUS ของ session ใหม่"},
		{ID: "flush_hosts", Label: "ล้างรายการเครื่องที่ถูกบล็อก (FLUSH HOSTS)", Help: "ปลดเครื่องที่ถูกบล็อกเพราะเชื่อมต่อผิดพลาดบ่อย"},
		{ID: "shutdown", Label: "ปิดเซิร์ฟเวอร์ (SHUTDOWN)", Help: "หยุดเซิร์ฟเวอร์ฐานข้อมูล ทุกการเชื่อมต่อจะหลุด ต้องเปิดใหม่ที่เครื่องเซิร์ฟเวอร์", Danger: true},
	}
}

func (m *mysqlDialect) ServerActionSQL(id string) ([]string, error) {
	if _, err := pick(m.ServerActions(), id); err != nil {
		return nil, err
	}
	if id == "shutdown" {
		return []string{"SHUTDOWN"}, nil
	}
	return []string{"FLUSH " + strings.ToUpper(strings.TrimPrefix(id, "flush_"))}, nil
}

// ---- PostgreSQL ----

func (p *pgDialect) ServerOverview(ctx context.Context, ex Executor) ([]ServerItem, error) {
	r := queries(ctx, ex, "",
		"SELECT version() AS version, COALESCE(host(inet_server_addr()), 'socket') AS host, COALESCE(inet_server_port(), 0) AS port, current_setting('server_encoding') AS enc, current_setting('TimeZone') AS tz, current_setting('max_connections') AS maxconn, pg_size_bytes(current_setting('shared_buffers')) AS shared, to_char(pg_postmaster_start_time(), 'YYYY-MM-DD HH24:MI:SS') AS started, EXTRACT(EPOCH FROM now() - pg_postmaster_start_time())::bigint AS uptime",
		"SELECT current_setting('data_directory')",
		"SELECT count(*) AS total, count(*) FILTER (WHERE state = 'active') AS active, count(*) FILTER (WHERE state LIKE 'idle in transaction%') AS idletx, count(*) FILTER (WHERE wait_event_type = 'Lock') AS waiting FROM pg_stat_activity WHERE backend_type = 'client backend'",
		"SELECT sum(xact_commit) AS commits, sum(xact_rollback) AS rollbacks, sum(blks_hit) AS hit, sum(blks_read) AS rd, sum(deadlocks) AS deadlocks, sum(temp_bytes) AS temp FROM pg_stat_database",
		"SELECT datname, pg_database_size(datname) FROM pg_database WHERE datallowconn ORDER BY 2 DESC")
	if r[0] == nil {
		return nil, errors.New("อ่านข้อมูลเซิร์ฟเวอร์ไม่ได้")
	}
	var out []ServerItem
	add := func(g, n, v, k string) { out = append(out, ServerItem{Group: g, Name: n, Value: v, Kind: k}) }
	a := r[0]
	row := a.Rows[0]
	g := "เซิร์ฟเวอร์"
	add(g, "รุ่น", a.Get(row, "version"), "")
	add(g, "เครื่อง", a.Get(row, "host")+":"+a.Get(row, "port"), "")
	if r[1] != nil && len(r[1].Rows) > 0 {
		add(g, "โฟลเดอร์ข้อมูล", Str(r[1].Rows[0][0]), "")
	}
	add(g, "encoding / เขตเวลา", a.Get(row, "enc")+" / "+a.Get(row, "tz"), "")
	add(g, "เชื่อมต่อได้สูงสุด", a.Get(row, "maxconn"), "count")
	add(g, "shared_buffers", a.Get(row, "shared"), "bytes")
	add(g, "เริ่มทำงานเมื่อ", a.Get(row, "started"), "")
	u := "การใช้งาน"
	add(u, "ทำงานมาแล้ว", a.Get(row, "uptime"), "seconds")
	if c := r[2]; c != nil {
		row := c.Rows[0]
		add(u, "การเชื่อมต่อ / กำลังทำงาน", c.Get(row, "total")+" / "+c.Get(row, "active"), "")
		add(u, "ค้างอยู่ในทรานแซกชัน (idle in transaction)", c.Get(row, "idletx"), "count")
		add(u, "รอ lock", c.Get(row, "waiting"), "count")
	}
	if s := r[3]; s != nil {
		row := s.Rows[0]
		add(u, "commit / rollback (สะสม)", s.Get(row, "commits")+" / "+s.Get(row, "rollbacks"), "")
		hit, _ := strconv.ParseFloat(s.Get(row, "hit"), 64)
		rd, _ := strconv.ParseFloat(s.Get(row, "rd"), 64)
		if hit+rd > 0 {
			add(u, "อ่านจากหน่วยความจำ (cache hit)", strconv.FormatFloat(100*hit/(hit+rd), 'f', 2, 64), "percent")
		}
		add(u, "deadlock (สะสม)", s.Get(row, "deadlocks"), "count")
		add(u, "ไฟล์ชั่วคราว (สะสม)", s.Get(row, "temp"), "bytes")
	}
	if d := r[4]; d != nil {
		for _, row := range d.Rows {
			add("ขนาดฐานข้อมูล", Str(row[0]), Str(row[1]), "bytes")
		}
	}
	return out, nil
}

func (p *pgDialect) Processes(ctx context.Context, ex Executor) (*Processes, error) {
	r, err := Query(ctx, ex, "", `SELECT pid, usename AS user, COALESCE(host(client_addr), 'local') AS client, datname AS db, application_name AS app, state,
  COALESCE(EXTRACT(EPOCH FROM now() - COALESCE(query_start, backend_start))::bigint, 0) AS secs, wait_event_type || COALESCE(': ' || wait_event, '') AS waiting, query
FROM pg_stat_activity WHERE pid <> pg_backend_pid() AND backend_type = 'client backend' ORDER BY state = 'idle', secs DESC`)
	if err != nil {
		return nil, err
	}
	return &Processes{StmtResult: *r, IDCol: "pid", SQLCol: "query", TimeCol: "secs", IdleCol: "state", IdleVals: []string{"idle", ""}, CanQuery: true}, nil
}

func (p *pgDialect) KillSQL(id string, session bool) (string, error) {
	n, err := numericID(id)
	if err != nil {
		return "", err
	}
	if session {
		return "SELECT pg_terminate_backend(" + n + ")", nil
	}
	return "SELECT pg_cancel_backend(" + n + ")", nil
}

func (p *pgDialect) ServerSettings(ctx context.Context, ex Executor) ([]ServerSetting, error) {
	r, err := Query(ctx, ex, "", "SELECT name, setting, COALESCE(unit, ''), category, short_desc, context, vartype, COALESCE(array_to_string(enumvals, ','), ''), pending_restart FROM pg_settings ORDER BY category, name")
	if err != nil {
		return nil, err
	}
	var out []ServerSetting
	for _, row := range r.Rows {
		ctxName := Str(row[5])
		s := ServerSetting{Name: Str(row[0]), Value: Str(row[1]), Unit: Str(row[2]), Category: Str(row[3]), Desc: Str(row[4]),
			Kind: Str(row[6]), Editable: ctxName != "internal", Restart: ctxName == "postmaster", Pending: isTrue(row[8])}
		switch s.Kind {
		case "bool":
			s.Options = []string{"on", "off"}
		case "integer":
			s.Kind = "int"
		case "enum":
			s.Options = strings.Split(Str(row[7]), ",")
		}
		out = append(out, s)
	}
	return out, nil
}

func (p *pgDialect) SettingSQL(s ServerSetting, value string) ([]string, error) {
	if !reSettingName.MatchString(s.Name) {
		return nil, fmt.Errorf("ชื่อค่าตั้ง %q ไม่ถูกต้อง", s.Name)
	}
	if strings.EqualFold(strings.TrimSpace(value), "DEFAULT") {
		return []string{"ALTER SYSTEM RESET " + s.Name, "SELECT pg_reload_conf()"}, nil
	}
	return []string{"ALTER SYSTEM SET " + s.Name + " = " + stdLit(value), "SELECT pg_reload_conf()"}, nil
}

func (p *pgDialect) ServerActions() []Tool {
	return []Tool{
		{ID: "reload", Label: "โหลดค่าตั้งใหม่ (pg_reload_conf)", Help: "อ่าน postgresql.conf / pg_hba.conf ใหม่โดยไม่ต้องรีสตาร์ต"},
		{ID: "checkpoint", Label: "เขียนข้อมูลลงดิสก์ทันที (CHECKPOINT)", Help: "บังคับ checkpoint (ต้องเป็น superuser หรือ pg_checkpoint)"},
		{ID: "reset_stats", Label: "รีเซ็ตสถิติของฐานข้อมูลนี้ (pg_stat_reset)", Help: "เริ่มนับสถิติการใช้งานตารางและดัชนีใหม่"},
		{ID: "rotate_log", Label: "ขึ้นไฟล์ log ใหม่ (pg_rotate_logfile)", Help: "เมื่อเปิด logging_collector"},
		{ID: "idle_tx", Label: "ตัดการเชื่อมต่อที่ค้างในทรานแซกชันเกิน 10 นาที", Help: "pg_terminate_backend กับ session ที่ idle in transaction นาน ซึ่งมักทำให้ตารางล็อกและ VACUUM ทำงานไม่ได้", Danger: true},
	}
}

func (p *pgDialect) ServerActionSQL(id string) ([]string, error) {
	if _, err := pick(p.ServerActions(), id); err != nil {
		return nil, err
	}
	return []string{map[string]string{
		"reload":      "SELECT pg_reload_conf()",
		"checkpoint":  "CHECKPOINT",
		"reset_stats": "SELECT pg_stat_reset()",
		"rotate_log":  "SELECT pg_rotate_logfile()",
		"idle_tx":     "SELECT pid, usename, pg_terminate_backend(pid) FROM pg_stat_activity WHERE state LIKE 'idle in transaction%' AND state_change < now() - interval '10 minutes' AND pid <> pg_backend_pid()",
	}[id]}, nil
}

// ---- SQL Server ----

func (m *mssqlDialect) ServerOverview(ctx context.Context, ex Executor) ([]ServerItem, error) {
	r := queries(ctx, ex, "",
		"SELECT @@VERSION AS version, @@SERVERNAME AS name, CAST(SERVERPROPERTY('Edition') AS nvarchar(128)) AS edition, CAST(SERVERPROPERTY('ProductVersion') AS nvarchar(40)) AS pv, CAST(SERVERPROPERTY('Collation') AS nvarchar(128)) AS coll, CAST(SERVERPROPERTY('InstanceDefaultDataPath') AS nvarchar(400)) AS datapath",
		"SELECT CONVERT(nvarchar(19), sqlserver_start_time, 120) AS started, DATEDIFF(SECOND, sqlserver_start_time, SYSDATETIME()) AS uptime, cpu_count, CAST(physical_memory_kb AS bigint) * 1024 AS mem, CAST(committed_kb AS bigint) * 1024 AS used FROM sys.dm_os_sys_info",
		"SELECT COUNT(*) AS total, SUM(CASE WHEN status = 'running' THEN 1 ELSE 0 END) AS running FROM sys.dm_exec_sessions WHERE is_user_process = 1",
		"SELECT COUNT(*) FROM sys.dm_exec_requests WHERE blocking_session_id <> 0",
		"SELECT CAST(value_in_use AS int) FROM sys.configurations WHERE name = 'max server memory (MB)'",
		"SELECT DB_NAME(database_id), SUM(CAST(size AS bigint)) * 8192 FROM sys.master_files GROUP BY database_id ORDER BY 2 DESC")
	if r[0] == nil {
		return nil, errors.New("อ่านข้อมูลเซิร์ฟเวอร์ไม่ได้")
	}
	var out []ServerItem
	add := func(g, n, v, k string) { out = append(out, ServerItem{Group: g, Name: n, Value: v, Kind: k}) }
	a := r[0]
	row := a.Rows[0]
	g := "เซิร์ฟเวอร์"
	add(g, "รุ่น", strings.SplitN(a.Get(row, "version"), "\n", 2)[0], "")
	add(g, "ชื่อเซิร์ฟเวอร์ / edition", a.Get(row, "name")+" / "+a.Get(row, "edition"), "")
	add(g, "product version", a.Get(row, "pv"), "")
	add(g, "collation ของเซิร์ฟเวอร์", a.Get(row, "coll"), "")
	add(g, "โฟลเดอร์ข้อมูล", a.Get(row, "datapath"), "")
	u := "การใช้งาน"
	if s := r[1]; s != nil {
		row := s.Rows[0]
		add(g, "เริ่มทำงานเมื่อ", s.Get(row, "started"), "")
		add(g, "CPU", s.Get(row, "cpu_count"), "count")
		add(g, "หน่วยความจำเครื่อง", s.Get(row, "mem"), "bytes")
		add(u, "ทำงานมาแล้ว", s.Get(row, "uptime"), "seconds")
		add(u, "หน่วยความจำที่ใช้อยู่", s.Get(row, "used"), "bytes")
	} else {
		out = append(out, ServerItem{Group: u, Name: "สถิติเซิร์ฟเวอร์", Value: "ต้องมีสิทธิ์ VIEW SERVER STATE"})
	}
	if c := r[2]; c != nil {
		row := c.Rows[0]
		add(u, "session ผู้ใช้ / กำลังทำงาน", c.Get(row, "total")+" / "+c.Get(row, "running"), "")
	}
	if b := r[3]; b != nil && len(b.Rows) > 0 {
		add(u, "คำสั่งที่ถูกบล็อก", Str(b.Rows[0][0]), "count")
	}
	if mm := r[4]; mm != nil && len(mm.Rows) > 0 {
		add(g, "max server memory (MB)", Str(mm.Rows[0][0]), "count")
	}
	if d := r[5]; d != nil {
		for _, row := range d.Rows {
			add("ขนาดฐานข้อมูล (ไฟล์)", Str(row[0]), Str(row[1]), "bytes")
		}
	}
	return out, nil
}

func (m *mssqlDialect) Processes(ctx context.Context, ex Executor) (*Processes, error) {
	r, err := Query(ctx, ex, "", `SELECT s.session_id, s.login_name AS [user], s.host_name AS client, DB_NAME(s.database_id) AS db, s.program_name AS app, COALESCE(r.status, s.status) AS status,
  DATEDIFF(SECOND, COALESCE(r.start_time, s.last_request_start_time), SYSDATETIME()) AS secs, r.wait_type AS waiting, NULLIF(r.blocking_session_id, 0) AS blocked_by, t.text AS query
FROM sys.dm_exec_sessions s
LEFT JOIN sys.dm_exec_requests r ON r.session_id = s.session_id
OUTER APPLY sys.dm_exec_sql_text(r.sql_handle) t
WHERE s.is_user_process = 1 AND s.session_id <> @@SPID
ORDER BY CASE WHEN r.session_id IS NULL THEN 1 ELSE 0 END, secs DESC`)
	if err != nil {
		return nil, err
	}
	return &Processes{StmtResult: *r, IDCol: "session_id", SQLCol: "query", TimeCol: "secs", IdleCol: "status", IdleVals: []string{"sleeping", "dormant"}}, nil
}

func (m *mssqlDialect) KillSQL(id string, _ bool) (string, error) {
	n, err := numericID(id)
	if err != nil {
		return "", err
	}
	return "KILL " + n, nil
}

func (m *mssqlDialect) ServerSettings(ctx context.Context, ex Executor) ([]ServerSetting, error) {
	r, err := Query(ctx, ex, "", "SELECT name, CAST(value_in_use AS nvarchar(40)), CAST(value AS nvarchar(40)), CAST(minimum AS nvarchar(40)), CAST(maximum AS nvarchar(40)), CAST(description AS nvarchar(400)), is_dynamic, is_advanced FROM sys.configurations ORDER BY name")
	if err != nil {
		return nil, err
	}
	var out []ServerSetting
	for _, row := range r.Rows {
		s := ServerSetting{Name: Str(row[0]), Value: Str(row[1]), Desc: Str(row[5]) + " (" + Str(row[3]) + " – " + Str(row[4]) + ")", Kind: "int", Editable: true, Restart: !isTrue(row[6])}
		if Str(row[2]) != Str(row[1]) {
			s.Pending = true
			s.Desc += " · ตั้งไว้ " + Str(row[2]) + " รอรีสตาร์ต"
		}
		if isTrue(row[7]) {
			s.Category = "advanced"
		} else {
			s.Category = "basic"
		}
		out = append(out, s)
	}
	return out, nil
}

func (m *mssqlDialect) SettingSQL(s ServerSetting, value string) ([]string, error) {
	v := strings.TrimSpace(value)
	if _, err := strconv.ParseInt(v, 10, 64); err != nil {
		return nil, errors.New("ค่าตั้งของ SQL Server ต้องเป็นตัวเลข")
	}
	q := "EXEC sp_configure " + msLit(s.Name) + ", " + v + "; RECONFIGURE"
	if s.Category == "advanced" {
		q = "EXEC sp_configure N'show advanced options', 1; RECONFIGURE; " + q
	}
	return []string{q}, nil
}

func (m *mssqlDialect) ServerActions() []Tool {
	return []Tool{
		{ID: "checkpoint", Label: "เขียนข้อมูลลงดิสก์ทันที (CHECKPOINT)", Help: "ของฐานข้อมูลที่เลือกอยู่"},
		{ID: "logspace", Label: "ดูขนาด transaction log (DBCC SQLPERF)", Help: "ขนาดและเปอร์เซ็นต์ที่ใช้ของ log ทุกฐานข้อมูล"},
		{ID: "freeproccache", Label: "ล้างแผนคิวรีที่แคชไว้ (DBCC FREEPROCCACHE)", Help: "คิวรีต่อจากนี้จะถูกคอมไพล์ใหม่ อาจช้าลงชั่วครู่"},
		{ID: "shutdown", Label: "ปิดเซิร์ฟเวอร์ (SHUTDOWN)", Help: "หยุด SQL Server ทุกการเชื่อมต่อจะหลุด ต้องเปิดใหม่ที่เครื่องเซิร์ฟเวอร์", Danger: true},
	}
}

func (m *mssqlDialect) ServerActionSQL(id string) ([]string, error) {
	if _, err := pick(m.ServerActions(), id); err != nil {
		return nil, err
	}
	return []string{map[string]string{
		"checkpoint":    "CHECKPOINT",
		"logspace":      "DBCC SQLPERF(LOGSPACE)",
		"freeproccache": "DBCC FREEPROCCACHE WITH NO_INFOMSGS",
		"shutdown":      "SHUTDOWN",
	}[id]}, nil
}
