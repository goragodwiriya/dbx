package db

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// User administration: accounts (MySQL users, PostgreSQL roles, SQL Server
// logins), their options, role membership and privileges per scope. The
// window edits a UserDetail and sends back only what changed (UserChange);
// the dialect turns that into a Plan the user reviews before it runs.

type DBUser struct {
	Key    string `json:"key"` // the account as SQL names it: 'u'@'h' on MySQL, the name elsewhere
	Name   string `json:"name"`
	Host   string `json:"host,omitempty"`
	Login  bool   `json:"login"`
	Locked bool   `json:"locked"`
	Super  bool   `json:"super"`
	System bool   `json:"system,omitempty"` // built-in account: shown, better left alone
	Note   string `json:"note,omitempty"`
}

type UserOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Help  string `json:"help,omitempty"`
	On    bool   `json:"on"`
}

// PrivScope is one place privileges apply: the whole server, a database,
// a schema … Privs lists what can be ticked there.
type PrivScope struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Privs   []string `json:"privs"`
	Granted []string `json:"granted"`
	Partial []string `json:"partial,omitempty"` // PostgreSQL: on some tables of the schema only
	Help    string   `json:"help,omitempty"`
}

type UserDetail struct {
	User     DBUser       `json:"user"`
	Options  []UserOption `json:"options"`
	Roles    []string     `json:"roles"`    // roles the account belongs to
	AllRoles []string     `json:"allRoles"` // roles it could join; empty = not editable here
	Scopes   []PrivScope  `json:"scopes"`
	Extra    []string     `json:"extra,omitempty"` // grants shown but not edited here (tables, columns …)
	HasHost  bool         `json:"hasHost"`
	// DBPrivs, when set, lets the window add a scope by database name
	// pattern (MySQL: user\_% matches every database starting with user_).
	DBPrivs []string `json:"dbPrivs,omitempty"`
	Notes   []string `json:"notes,omitempty"`
}

type UserChange struct {
	Key       string              `json:"key"` // empty = a new account
	Name      string              `json:"name"`
	Host      string              `json:"host"`
	Password  string              `json:"password"` // empty = keep
	Options   map[string]bool     `json:"options"`  // changed options only
	Grant     map[string][]string `json:"grant"`    // scope id → privileges to add
	Revoke    map[string][]string `json:"revoke"`
	AddRoles  []string            `json:"addRoles"`
	DropRoles []string            `json:"dropRoles"`
	Future    bool                `json:"future"` // PostgreSQL: also tables created later
	// CreateDB names a database to create in the same plan, the account
	// getting every privilege on it (owner on PostgreSQL, db_owner on SQL Server).
	CreateDB string `json:"createDB"`
}

type UserAdmin interface {
	Users(ctx context.Context, ex Executor, db string) ([]DBUser, error)
	// UserDetail with key "" describes a new account (nothing granted yet).
	UserDetail(ctx context.Context, ex Executor, db, key string) (*UserDetail, error)
	UserPlan(ctx context.Context, ex Executor, db string, c UserChange) (Plan, error)
	DropUserPlan(ctx context.Context, ex Executor, db, key string) (Plan, error)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// onlyKnown keeps the request to privileges the scope offers: they are
// written into SQL as keywords.
func onlyKnown(privs, known []string) ([]string, error) {
	var out []string
	for _, p := range privs {
		if !contains(known, p) {
			return nil, fmt.Errorf("ไม่รู้จักสิทธิ์ %q", p)
		}
		out = append(out, strings.ToUpper(p))
	}
	return out, nil
}

func scopeKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ---- MySQL / MariaDB ----

var mysqlDBPrivs = []string{"SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "DROP", "ALTER", "INDEX", "REFERENCES",
	"CREATE VIEW", "SHOW VIEW", "CREATE ROUTINE", "ALTER ROUTINE", "EXECUTE", "TRIGGER", "EVENT", "LOCK TABLES", "CREATE TEMPORARY TABLES", "GRANT OPTION"}

var mysqlGlobalPrivs = append(append([]string{}, mysqlDBPrivs...), "RELOAD", "SHUTDOWN", "PROCESS", "FILE", "SHOW DATABASES", "SUPER",
	"REPLICATION CLIENT", "REPLICATION SLAVE", "CREATE USER", "CREATE TABLESPACE")

var mysqlSystemUsers = map[string]bool{"mysql.sys": true, "mysql.session": true, "mysql.infoschema": true, "mariadb.sys": true}

func (m *mysqlDialect) account(name, host string) string {
	return m.Lit(name) + "@" + m.Lit(host)
}

func (m *mysqlDialect) Users(ctx context.Context, ex Executor, _ string) ([]DBUser, error) {
	r, err := Query(ctx, ex, "", "SELECT User, Host FROM mysql.user ORDER BY User, Host")
	if err != nil {
		return nil, fmt.Errorf("อ่านรายชื่อผู้ใช้ไม่ได้ (ต้องมีสิทธิ์อ่าน mysql.user): %w", err)
	}
	var out []DBUser
	for _, row := range r.Rows {
		name, host := Str(row[0]), Str(row[1])
		u := DBUser{Key: m.account(name, host), Name: name, Host: host, Login: true, System: mysqlSystemUsers[name] || name == ""}
		u.Super = name == "root"
		out = append(out, u)
	}
	return out, nil
}

var reGrant = regexp.MustCompile(`(?is)^GRANT (.+?) ON (.+?) TO .+?( WITH GRANT OPTION)?\s*$`)

// mysqlTarget turns `db`.* into the database name; *.* is "*".
func mysqlTarget(t string) (string, bool) {
	t = strings.TrimSpace(t)
	if t == "*.*" {
		return "*", true
	}
	if !strings.HasSuffix(t, ".*") {
		return "", false
	}
	db := strings.TrimSuffix(t, ".*")
	if strings.HasPrefix(db, "`") && strings.HasSuffix(db, "`") {
		db = strings.ReplaceAll(db[1:len(db)-1], "``", "`")
	}
	return strings.ReplaceAll(db, `\_`, "_"), true
}

func (m *mysqlDialect) UserDetail(ctx context.Context, ex Executor, _ string, key string) (*UserDetail, error) {
	d := &UserDetail{HasHost: true, User: DBUser{Host: "%", Login: true}, DBPrivs: mysqlDBPrivs}
	all, err := m.Databases(ctx, ex)
	if err != nil {
		return nil, err
	}
	var dbs []string
	for _, db := range all {
		if db != "information_schema" && db != "performance_schema" {
			dbs = append(dbs, db)
		}
	}
	granted := map[string][]string{}
	if key != "" {
		res, err := ex.Exec(ctx, "", []Stmt{{SQL: "SHOW GRANTS FOR " + key}, {SQL: "SHOW CREATE USER " + key}}, ExecOptions{Limit: -1})
		if err != nil {
			return nil, err
		}
		if res[0].Error != "" {
			return nil, errors.New(res[0].Error)
		}
		if i := strings.Index(key, "@"); i > 0 {
			d.User.Name, d.User.Host = unquoteLit(key[:i]), unquoteLit(key[i+1:])
		}
		d.User.Key = key
		for _, row := range res[0].Rows {
			line := Str(row[0])
			mm := reGrant.FindStringSubmatch(line)
			if mm == nil {
				if strings.HasPrefix(strings.ToUpper(line), "GRANT ") {
					// GRANT `role` TO user
					role := strings.TrimSpace(line[6:strings.Index(strings.ToUpper(line), " TO ")])
					d.Roles = append(d.Roles, strings.Trim(role, "`'"))
				}
				continue
			}
			scope, ok := mysqlTarget(mm[2])
			privs := mm[1]
			if !ok || strings.Contains(privs, "(") {
				d.Extra = append(d.Extra, line)
				continue
			}
			if scope != "*" && !contains(dbs, scope) {
				dbs = append(dbs, scope) // a grant on a pattern or a dropped database
			}
			var list []string
			for _, p := range strings.Split(privs, ",") {
				p = strings.ToUpper(strings.TrimSpace(p))
				switch p {
				case "USAGE":
				case "ALL PRIVILEGES", "ALL":
					all := mysqlDBPrivs
					if scope == "*" {
						all = mysqlGlobalPrivs
					}
					for _, x := range all {
						if x != "GRANT OPTION" {
							list = append(list, x)
						}
					}
				default:
					list = append(list, p)
				}
			}
			if mm[3] != "" {
				list = append(list, "GRANT OPTION")
			}
			granted[scope] = append(granted[scope], list...)
		}
		if len(res) > 1 && res[1].Error == "" && len(res[1].Rows) > 0 {
			d.User.Locked = strings.Contains(strings.ToUpper(Str(res[1].Rows[0][0])), "ACCOUNT LOCK")
		}
	}
	d.Options = []UserOption{{ID: "locked", Label: "ล็อกบัญชี (ACCOUNT LOCK)", Help: "ห้ามเข้าสู่ระบบโดยไม่ต้องลบบัญชี", On: d.User.Locked}}
	d.Scopes = append(d.Scopes, PrivScope{ID: "*", Label: "ทั้งเซิร์ฟเวอร์ (*.*)", Privs: mysqlGlobalPrivs, Granted: granted["*"], Help: "สิทธิ์ที่นี่ใช้กับทุกฐานข้อมูล"})
	sort.Strings(dbs)
	for _, db := range dbs {
		s := PrivScope{ID: "db:" + db, Label: db, Privs: mysqlDBPrivs, Granted: granted[db]}
		if strings.Contains(db, "%") {
			s.Help = "ทุกฐานข้อมูลที่ชื่อตรงกับรูปแบบนี้ (% = อักขระใดก็ได้)"
		}
		d.Scopes = append(d.Scopes, s)
	}
	return d, nil
}

func (m *mysqlDialect) UserPlan(_ context.Context, _ Executor, _ string, c UserChange) (Plan, error) {
	name := strings.TrimSpace(c.Name)
	if name == "" {
		return Plan{}, errors.New("ใส่ชื่อผู้ใช้")
	}
	host := strings.TrimSpace(c.Host)
	if host == "" {
		host = "%"
	}
	acct := m.account(name, host)
	var st []string
	secret := false
	if c.Key == "" {
		s := "CREATE USER " + acct
		if c.Password != "" {
			s += " IDENTIFIED BY " + m.Lit(c.Password)
			secret = true
		}
		st = append(st, s)
	} else {
		if c.Key != acct {
			st = append(st, "RENAME USER "+c.Key+" TO "+acct)
		}
		if c.Password != "" {
			st = append(st, "ALTER USER "+acct+" IDENTIFIED BY "+m.Lit(c.Password))
			secret = true
		}
	}
	if v, ok := c.Options["locked"]; ok {
		if v {
			st = append(st, "ALTER USER "+acct+" ACCOUNT LOCK")
		} else if c.Key != "" {
			st = append(st, "ALTER USER "+acct+" ACCOUNT UNLOCK")
		}
	}
	target := func(scope string) (string, []string, error) {
		if scope == "*" {
			return "*.*", mysqlGlobalPrivs, nil
		}
		db, ok := strings.CutPrefix(scope, "db:")
		if !ok || db == "" {
			return "", nil, fmt.Errorf("ขอบเขต %q ไม่ถูกต้อง", scope)
		}
		return mysqlDBTarget(m, db), mysqlDBPrivs, nil
	}
	if db := strings.TrimSpace(c.CreateDB); db != "" {
		if strings.ContainsAny(db, "%`") {
			return Plan{}, fmt.Errorf("ชื่อฐานข้อมูล %q ใช้ไม่ได้", db)
		}
		st = append(st, m.CreateDatabase(db, "utf8mb4", "").Body...)
		st = append(st, "GRANT ALL PRIVILEGES ON "+mysqlDBTarget(m, db)+" TO "+acct)
	}
	for _, scope := range scopeKeys(c.Revoke) {
		on, known, err := target(scope)
		if err != nil {
			return Plan{}, err
		}
		privs, err := onlyKnown(c.Revoke[scope], known)
		if err != nil {
			return Plan{}, err
		}
		var plain []string
		for _, p := range privs {
			if p == "GRANT OPTION" {
				st = append(st, "REVOKE GRANT OPTION ON "+on+" FROM "+acct)
			} else {
				plain = append(plain, p)
			}
		}
		if len(plain) > 0 {
			st = append(st, "REVOKE "+strings.Join(plain, ", ")+" ON "+on+" FROM "+acct)
		}
	}
	for _, scope := range scopeKeys(c.Grant) {
		on, known, err := target(scope)
		if err != nil {
			return Plan{}, err
		}
		privs, err := onlyKnown(c.Grant[scope], known)
		if err != nil {
			return Plan{}, err
		}
		var plain []string
		withGrant := false
		for _, p := range privs {
			if p == "GRANT OPTION" {
				withGrant = true
			} else {
				plain = append(plain, p)
			}
		}
		if len(plain) == 0 {
			plain = []string{"USAGE"}
		}
		s := "GRANT " + strings.Join(plain, ", ") + " ON " + on + " TO " + acct
		if withGrant {
			s += " WITH GRANT OPTION"
		}
		st = append(st, s)
	}
	if len(st) == 0 {
		return Plan{}, errors.New("ไม่มีอะไรเปลี่ยน")
	}
	return Plan{Body: st, Secret: secret}, nil
}

// mysqlDBTarget writes `db`.* for GRANT. In a database name there _ and %
// are wildcards: _ is escaped so it means itself, % stays a wildcard so
// user_% covers every database starting with user_. An already escaped \_
// is left as it is.
func mysqlDBTarget(m *mysqlDialect, db string) string {
	db = strings.ReplaceAll(strings.ReplaceAll(db, `\_`, "_"), "_", `\_`)
	return m.Quote(db) + ".*"
}

func (m *mysqlDialect) DropUserPlan(_ context.Context, _ Executor, _ string, key string) (Plan, error) {
	return Plan{Body: []string{"DROP USER " + key}}, nil
}

// ---- PostgreSQL ----

var pgRoleOptions = []struct{ id, label, help string }{
	{"LOGIN", "เข้าสู่ระบบได้ (LOGIN)", "ไม่ติ๊ก = เป็นบทบาท (role) ไว้รวมสิทธิ์ให้ผู้ใช้อื่น"},
	{"SUPERUSER", "ผู้ดูแลระบบ (SUPERUSER)", "ทำได้ทุกอย่าง ข้ามการตรวจสิทธิ์ทั้งหมด"},
	{"CREATEDB", "สร้างฐานข้อมูลได้ (CREATEDB)", ""},
	{"CREATEROLE", "สร้าง/แก้ผู้ใช้อื่นได้ (CREATEROLE)", ""},
	{"INHERIT", "ได้สิทธิ์ของบทบาทที่เป็นสมาชิกโดยอัตโนมัติ (INHERIT)", ""},
	{"REPLICATION", "ใช้ทำ replication ได้ (REPLICATION)", ""},
	{"BYPASSRLS", "ข้าม row level security (BYPASSRLS)", ""},
}

var pgDBPrivs = []string{"CONNECT", "CREATE", "TEMPORARY"}
var pgSchemaPrivs = []string{"USAGE", "CREATE", "SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER"}
var pgTablePrivs = []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER"}

func (p *pgDialect) Users(ctx context.Context, ex Executor, db string) ([]DBUser, error) {
	r, err := Query(ctx, ex, db, "SELECT rolname, rolcanlogin, rolsuper, COALESCE(rolvaliduntil < now(), false) FROM pg_roles WHERE rolname NOT LIKE 'pg\\_%' ORDER BY rolname")
	if err != nil {
		return nil, err
	}
	var out []DBUser
	for _, row := range r.Rows {
		u := DBUser{Key: Str(row[0]), Name: Str(row[0]), Login: isTrue(row[1]), Super: isTrue(row[2]), Locked: isTrue(row[3])}
		if !u.Login {
			u.Note = "บทบาท"
		}
		out = append(out, u)
	}
	return out, nil
}

func (p *pgDialect) UserDetail(ctx context.Context, ex Executor, db, key string) (*UserDetail, error) {
	d := &UserDetail{User: DBUser{Key: key, Name: key, Login: true}}
	res, err := ex.Exec(ctx, db, []Stmt{
		{SQL: "SELECT rolcanlogin, rolsuper, rolcreatedb, rolcreaterole, rolinherit, rolreplication, rolbypassrls FROM pg_roles WHERE rolname = ?", Params: []any{key}},
		{SQL: "SELECT b.rolname FROM pg_auth_members m JOIN pg_roles b ON b.oid = m.roleid JOIN pg_roles u ON u.oid = m.member WHERE u.rolname = ? ORDER BY 1", Params: []any{key}},
		{SQL: "SELECT rolname FROM pg_roles WHERE (rolname NOT LIKE 'pg\\_%' OR rolname IN ('pg_read_all_data', 'pg_write_all_data', 'pg_monitor', 'pg_read_all_settings', 'pg_read_all_stats', 'pg_signal_backend')) AND rolname <> ? ORDER BY 1", Params: []any{key}},
		{SQL: "SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate ORDER BY 1"},
		{SQL: "SELECT d.datname, a.privilege_type FROM pg_database d, aclexplode(d.datacl) a JOIN pg_roles r ON r.oid = a.grantee WHERE r.rolname = ?", Params: []any{key}},
		{SQL: "SELECT n.nspname FROM pg_namespace n WHERE " + pgUserSchemas + " ORDER BY 1"},
		{SQL: "SELECT n.nspname, a.privilege_type FROM pg_namespace n, aclexplode(n.nspacl) a JOIN pg_roles r ON r.oid = a.grantee WHERE r.rolname = ? AND " + pgUserSchemas, Params: []any{key}},
		{SQL: "SELECT n.nspname, count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f') AND " + pgUserSchemas + " GROUP BY 1"},
		{SQL: "SELECT n.nspname, a.privilege_type, count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace, aclexplode(c.relacl) a JOIN pg_roles r ON r.oid = a.grantee WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f') AND r.rolname = ? AND " + pgUserSchemas + " GROUP BY 1, 2", Params: []any{key}},
	}, ExecOptions{Limit: -1})
	if err != nil {
		return nil, err
	}
	for _, r := range res {
		if r.Error != "" {
			return nil, errors.New(r.Error)
		}
	}
	flags := make([]bool, len(pgRoleOptions))
	if key == "" {
		flags[0], flags[4] = true, true // LOGIN, INHERIT
	} else if len(res[0].Rows) == 0 {
		return nil, fmt.Errorf("ไม่พบผู้ใช้ %s", key)
	} else {
		for i := range pgRoleOptions {
			flags[i] = isTrue(res[0].Rows[0][i])
		}
		d.User.Login, d.User.Super = flags[0], flags[1]
	}
	for i, o := range pgRoleOptions {
		d.Options = append(d.Options, UserOption{ID: o.id, Label: o.label, Help: o.help, On: flags[i]})
	}
	d.Roles = rowsToStrings(&res[1], 0)
	d.AllRoles = rowsToStrings(&res[2], 0)
	dbGrants := map[string][]string{}
	for _, row := range res[4].Rows {
		dbGrants[Str(row[0])] = append(dbGrants[Str(row[0])], Str(row[1]))
	}
	for _, name := range rowsToStrings(&res[3], 0) {
		d.Scopes = append(d.Scopes, PrivScope{ID: "db:" + name, Label: "ฐานข้อมูล " + name, Privs: pgDBPrivs, Granted: dbGrants[name], Help: "CONNECT = เชื่อมต่อได้, CREATE = สร้าง schema, TEMPORARY = สร้างตารางชั่วคราว"})
	}
	schemaGrants := map[string][]string{}
	for _, row := range res[6].Rows {
		schemaGrants[Str(row[0])] = append(schemaGrants[Str(row[0])], Str(row[1]))
	}
	tables := map[string]int64{}
	for _, row := range res[7].Rows {
		tables[Str(row[0])] = cellInt(row[1])
	}
	partial := map[string][]string{}
	for _, row := range res[8].Rows {
		s, priv, n := Str(row[0]), Str(row[1]), cellInt(row[2])
		if n >= tables[s] && n > 0 {
			schemaGrants[s] = append(schemaGrants[s], priv)
		} else if n > 0 {
			partial[s] = append(partial[s], priv)
		}
	}
	for _, s := range rowsToStrings(&res[5], 0) {
		d.Scopes = append(d.Scopes, PrivScope{ID: "schema:" + s, Label: "schema " + s + " (" + db + ")", Privs: pgSchemaPrivs, Granted: schemaGrants[s], Partial: partial[s],
			Help: fmt.Sprintf("USAGE/CREATE ใช้กับ schema · สิทธิ์อื่นใช้กับทุกตารางและวิวใน schema (%d รายการ)", tables[s])})
	}
	d.Notes = append(d.Notes, "สิทธิ์ราย schema เป็นของฐานข้อมูล "+db+" เท่านั้น — เลือกฐานข้อมูลอื่นเพื่อแก้สิทธิ์ในนั้น")
	return d, nil
}

func (p *pgDialect) UserPlan(_ context.Context, _ Executor, _ string, c UserChange) (Plan, error) {
	name := strings.TrimSpace(c.Name)
	if name == "" {
		return Plan{}, errors.New("ใส่ชื่อผู้ใช้")
	}
	role := p.Quote(name)
	var st []string
	secret := false
	var opts []string
	if _, ok := c.Options["LOGIN"]; !ok && c.Key == "" {
		opts = append(opts, "LOGIN") // a new account is for logging in unless said otherwise
	}
	for _, o := range pgRoleOptions {
		if v, ok := c.Options[o.id]; ok {
			if v {
				opts = append(opts, o.id)
			} else {
				opts = append(opts, "NO"+o.id)
			}
		}
	}
	if c.Password != "" {
		opts = append(opts, "PASSWORD "+stdLit(c.Password))
		secret = true
	}
	if c.Key == "" {
		st = append(st, strings.TrimSpace("CREATE ROLE "+role+" WITH "+strings.Join(opts, " ")))
	} else {
		if c.Key != name {
			st = append(st, "ALTER ROLE "+p.Quote(c.Key)+" RENAME TO "+role)
		}
		if len(opts) > 0 {
			st = append(st, "ALTER ROLE "+role+" WITH "+strings.Join(opts, " "))
		}
	}
	for _, r := range c.DropRoles {
		st = append(st, "REVOKE "+p.Quote(r)+" FROM "+role)
	}
	for _, r := range c.AddRoles {
		st = append(st, "GRANT "+p.Quote(r)+" TO "+role)
	}
	apply := func(grant bool, scope string, privs []string) error {
		verb, prep := "REVOKE ", " FROM "
		if grant {
			verb, prep = "GRANT ", " TO "
		}
		if db, ok := strings.CutPrefix(scope, "db:"); ok {
			list, err := onlyKnown(privs, pgDBPrivs)
			if err != nil {
				return err
			}
			st = append(st, verb+strings.Join(list, ", ")+" ON DATABASE "+p.Quote(db)+prep+role)
			return nil
		}
		s, ok := strings.CutPrefix(scope, "schema:")
		if !ok {
			return fmt.Errorf("ขอบเขต %q ไม่ถูกต้อง", scope)
		}
		list, err := onlyKnown(privs, pgSchemaPrivs)
		if err != nil {
			return err
		}
		var onSchema, onTables []string
		writes := false
		for _, x := range list {
			if x == "USAGE" || x == "CREATE" {
				onSchema = append(onSchema, x)
			} else {
				onTables = append(onTables, x)
				writes = writes || x == "INSERT" || x == "UPDATE"
			}
		}
		qs := p.Quote(s)
		if len(onSchema) > 0 {
			st = append(st, verb+strings.Join(onSchema, ", ")+" ON SCHEMA "+qs+prep+role)
		}
		if len(onTables) > 0 {
			st = append(st, verb+strings.Join(onTables, ", ")+" ON ALL TABLES IN SCHEMA "+qs+prep+role)
			if writes && grant {
				// serial/identity columns draw from sequences
				st = append(st, "GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA "+qs+" TO "+role)
			}
			if c.Future || !grant {
				st = append(st, "ALTER DEFAULT PRIVILEGES IN SCHEMA "+qs+" "+verb+strings.Join(onTables, ", ")+" ON TABLES"+prep+role)
			}
		}
		return nil
	}
	for _, scope := range scopeKeys(c.Revoke) {
		if err := apply(false, scope, c.Revoke[scope]); err != nil {
			return Plan{}, err
		}
	}
	for _, scope := range scopeKeys(c.Grant) {
		if err := apply(true, scope, c.Grant[scope]); err != nil {
			return Plan{}, err
		}
	}
	if len(st) == 0 && strings.TrimSpace(c.CreateDB) == "" {
		return Plan{}, errors.New("ไม่มีอะไรเปลี่ยน")
	}
	pl := Plan{Body: st, Tx: true, Secret: secret}
	if db := strings.TrimSpace(c.CreateDB); db != "" {
		// CREATE DATABASE cannot run inside a transaction block, so this
		// plan runs statement by statement and stops at the first error.
		pl.Body = append(pl.Body, "CREATE DATABASE "+p.Quote(db)+" OWNER "+role)
		pl.Tx = false
	}
	if c.Key != "" && c.Key != name {
		pl.Note = "PostgreSQL ล้างรหัสผ่านแบบ MD5 เมื่อเปลี่ยนชื่อ ควรตั้งรหัสผ่านใหม่ด้วย"
	}
	return pl, nil
}

func (p *pgDialect) DropUserPlan(_ context.Context, _ Executor, db, key string) (Plan, error) {
	r := p.Quote(key)
	return Plan{Body: []string{"REASSIGN OWNED BY " + r + " TO CURRENT_USER", "DROP OWNED BY " + r, "DROP ROLE " + r}, Tx: true,
		Note: "วัตถุที่ " + key + " เป็นเจ้าของในฐานข้อมูล " + db + " จะโอนให้ผู้ใช้ปัจจุบัน และสิทธิ์ของ " + key + " จะถูกลบ ถ้ายังเป็นเจ้าของของในฐานข้อมูลอื่น ต้องทำแบบเดียวกันในฐานข้อมูลนั้นก่อน"}, nil
}

// ---- SQL Server ----

var msDBRoles = []string{"ACCESS", "db_owner", "db_datareader", "db_datawriter", "db_ddladmin", "db_securityadmin", "db_accessadmin", "db_backupoperator", "db_denydatareader", "db_denydatawriter"}

func (m *mssqlDialect) Users(ctx context.Context, ex Executor, _ string) ([]DBUser, error) {
	r, err := Query(ctx, ex, "", "SELECT name, type, is_disabled, IS_SRVROLEMEMBER('sysadmin', name) FROM sys.server_principals WHERE type IN ('S', 'U', 'G') AND name NOT LIKE '##%' AND name NOT LIKE 'NT %' ORDER BY name")
	if err != nil {
		return nil, err
	}
	var out []DBUser
	for _, row := range r.Rows {
		u := DBUser{Key: Str(row[0]), Name: Str(row[0]), Login: true, Locked: isTrue(row[2]), Super: Str(row[3]) == "1"}
		switch strings.TrimSpace(Str(row[1])) {
		case "U":
			u.Note = "Windows"
		case "G":
			u.Note = "กลุ่ม Windows"
		}
		out = append(out, u)
	}
	return out, nil
}

// msInDB runs a statement inside another database without moving the
// connection there.
func (m *mssqlDialect) msInDB(db, sql string) string {
	return "EXEC " + m.Quote(db) + ".sys.sp_executesql " + msLit(sql)
}

func (m *mssqlDialect) accessibleDBs(ctx context.Context, ex Executor) ([]string, error) {
	r, err := Query(ctx, ex, "", "SELECT name FROM sys.databases WHERE state = 0 AND HAS_DBACCESS(name) = 1 AND name NOT IN ('tempdb', 'model') ORDER BY name")
	if err != nil {
		return nil, err
	}
	return rowsToStrings(r, 0), nil
}

// dbMemberships reports, per database, whether the login has a user there
// and which database roles that user holds.
func (m *mssqlDialect) dbMemberships(ctx context.Context, ex Executor, login string, dbs []string) map[string][]string {
	out := map[string][]string{}
	stmts := make([]Stmt, len(dbs))
	for i, db := range dbs {
		q := m.Quote(db)
		stmts[i] = Stmt{SQL: "SELECT r.name FROM " + q + ".sys.database_principals u LEFT JOIN " + q + ".sys.database_role_members rm ON rm.member_principal_id = u.principal_id LEFT JOIN " + q + ".sys.database_principals r ON r.principal_id = rm.role_principal_id WHERE u.sid = SUSER_SID(?)", Params: []any{login}}
	}
	res, err := ex.Exec(ctx, "", stmts, ExecOptions{Limit: -1})
	if err != nil {
		return out
	}
	for i, r := range res {
		if r.Error != "" || len(r.Rows) == 0 {
			continue
		}
		list := []string{"ACCESS"}
		for _, row := range r.Rows {
			if row[0] != nil {
				list = append(list, Str(row[0]))
			}
		}
		out[dbs[i]] = list
	}
	return out
}

func (m *mssqlDialect) UserDetail(ctx context.Context, ex Executor, _ string, key string) (*UserDetail, error) {
	d := &UserDetail{User: DBUser{Key: key, Name: key, Login: true}}
	res, err := ex.Exec(ctx, "", []Stmt{
		{SQL: "SELECT is_disabled, CAST(LOGINPROPERTY(name, 'IsLocked') AS int) FROM sys.server_principals WHERE name = ?", Params: []any{key}},
		{SQL: "SELECT r.name FROM sys.server_role_members m JOIN sys.server_principals r ON r.principal_id = m.role_principal_id JOIN sys.server_principals u ON u.principal_id = m.member_principal_id WHERE u.name = ? ORDER BY 1", Params: []any{key}},
		{SQL: "SELECT name FROM sys.server_principals WHERE type = 'R' AND name <> 'public' AND name NOT LIKE '##%' ORDER BY CASE WHEN is_fixed_role = 1 THEN 0 ELSE 1 END, name"},
		{SQL: "SELECT CAST(is_policy_checked AS int) FROM sys.sql_logins WHERE name = ?", Params: []any{key}},
	}, ExecOptions{Limit: -1})
	if err != nil {
		return nil, err
	}
	for _, r := range res {
		if r.Error != "" {
			return nil, errors.New(r.Error)
		}
	}
	disabled, policy := false, true
	if key != "" {
		if len(res[0].Rows) == 0 {
			return nil, fmt.Errorf("ไม่พบ login %s", key)
		}
		disabled = isTrue(res[0].Rows[0][0])
		d.User.Locked = disabled
		if len(res[3].Rows) > 0 {
			policy = Str(res[3].Rows[0][0]) == "1"
		}
	}
	d.Options = []UserOption{
		{ID: "disabled", Label: "ปิดการใช้งาน login (DISABLE)", Help: "ห้ามเข้าสู่ระบบโดยไม่ต้องลบ", On: disabled},
		{ID: "check_policy", Label: "บังคับนโยบายรหัสผ่านของระบบ (CHECK_POLICY)", Help: "รหัสผ่านต้องซับซ้อนตามนโยบาย", On: policy},
	}
	d.Roles = rowsToStrings(&res[1], 0)
	d.AllRoles = rowsToStrings(&res[2], 0)
	dbs, err := m.accessibleDBs(ctx, ex)
	if err != nil {
		return nil, err
	}
	var mem map[string][]string
	if key != "" {
		mem = m.dbMemberships(ctx, ex, key, dbs)
	}
	for _, db := range dbs {
		d.Scopes = append(d.Scopes, PrivScope{ID: "db:" + db, Label: db, Privs: msDBRoles, Granted: mem[db],
			Help: "ACCESS = มีผู้ใช้ในฐานข้อมูลนี้ (CREATE USER … FOR LOGIN) · db_datareader อ่านทุกตาราง · db_datawriter เขียนทุกตาราง · db_owner ทำได้ทุกอย่างในฐานข้อมูล"})
	}
	d.Notes = append(d.Notes, "บทบาทด้านบนเป็นบทบาทระดับเซิร์ฟเวอร์ (sysadmin = ทำได้ทุกอย่าง)")
	return d, nil
}

func (m *mssqlDialect) UserPlan(ctx context.Context, ex Executor, _ string, c UserChange) (Plan, error) {
	name := strings.TrimSpace(c.Name)
	if name == "" {
		return Plan{}, errors.New("ใส่ชื่อ login")
	}
	login := m.Quote(name)
	var st []string
	secret := c.Password != ""
	onOff := func(v bool) string {
		if v {
			return "ON"
		}
		return "OFF"
	}
	if c.Key == "" {
		if c.Password == "" {
			return Plan{}, errors.New("login ใหม่ต้องมีรหัสผ่าน")
		}
		s := "CREATE LOGIN " + login + " WITH PASSWORD = " + msLit(c.Password)
		if v, ok := c.Options["check_policy"]; ok {
			s += ", CHECK_POLICY = " + onOff(v)
		}
		st = append(st, s)
	} else {
		if c.Key != name {
			st = append(st, "ALTER LOGIN "+m.Quote(c.Key)+" WITH NAME = "+login)
		}
		if v, ok := c.Options["check_policy"]; ok {
			st = append(st, "ALTER LOGIN "+login+" WITH CHECK_POLICY = "+onOff(v))
		}
		if c.Password != "" {
			st = append(st, "ALTER LOGIN "+login+" WITH PASSWORD = "+msLit(c.Password))
		}
	}
	if v, ok := c.Options["disabled"]; ok {
		if v {
			st = append(st, "ALTER LOGIN "+login+" DISABLE")
		} else if c.Key != "" {
			st = append(st, "ALTER LOGIN "+login+" ENABLE")
		}
	}
	for _, r := range c.DropRoles {
		st = append(st, "ALTER SERVER ROLE "+m.Quote(r)+" DROP MEMBER "+login)
	}
	for _, r := range c.AddRoles {
		st = append(st, "ALTER SERVER ROLE "+m.Quote(r)+" ADD MEMBER "+login)
	}
	var mem map[string][]string
	if c.Key != "" {
		dbs := []string{}
		for _, s := range append(scopeKeys(c.Grant), scopeKeys(c.Revoke)...) {
			dbs = append(dbs, strings.TrimPrefix(s, "db:"))
		}
		mem = m.dbMemberships(ctx, ex, c.Key, dbs)
	}
	for _, scope := range scopeKeys(c.Revoke) {
		db, ok := strings.CutPrefix(scope, "db:")
		if !ok {
			return Plan{}, fmt.Errorf("ขอบเขต %q ไม่ถูกต้อง", scope)
		}
		roles, err := onlyKnown(c.Revoke[scope], msDBRoles)
		if err != nil {
			return Plan{}, err
		}
		if contains(roles, "ACCESS") {
			st = append(st, m.msInDB(db, "DROP USER "+login)) // takes its roles with it
			continue
		}
		for _, r := range roles {
			st = append(st, m.msInDB(db, "ALTER ROLE "+m.Quote(strings.ToLower(r))+" DROP MEMBER "+login))
		}
	}
	for _, scope := range scopeKeys(c.Grant) {
		db, ok := strings.CutPrefix(scope, "db:")
		if !ok {
			return Plan{}, fmt.Errorf("ขอบเขต %q ไม่ถูกต้อง", scope)
		}
		roles, err := onlyKnown(c.Grant[scope], msDBRoles)
		if err != nil {
			return Plan{}, err
		}
		if !contains(mem[db], "ACCESS") {
			st = append(st, m.msInDB(db, "CREATE USER "+login+" FOR LOGIN "+login))
		}
		for _, r := range roles {
			if r != "ACCESS" {
				st = append(st, m.msInDB(db, "ALTER ROLE "+m.Quote(strings.ToLower(r))+" ADD MEMBER "+login))
			}
		}
	}
	if db := strings.TrimSpace(c.CreateDB); db != "" {
		st = append(st, m.CreateDatabase(db, "", "").Body...)
		st = append(st, m.msInDB(db, "CREATE USER "+login+" FOR LOGIN "+login), m.msInDB(db, "ALTER ROLE [db_owner] ADD MEMBER "+login))
	}
	if len(st) == 0 {
		return Plan{}, errors.New("ไม่มีอะไรเปลี่ยน")
	}
	return Plan{Body: st, Secret: secret}, nil
}

func (m *mssqlDialect) DropUserPlan(ctx context.Context, ex Executor, _ string, key string) (Plan, error) {
	login := m.Quote(key)
	dbs, err := m.accessibleDBs(ctx, ex)
	if err != nil {
		return Plan{}, err
	}
	var st []string
	for db, roles := range m.dbMemberships(ctx, ex, key, dbs) {
		if contains(roles, "ACCESS") {
			st = append(st, m.msInDB(db, "DROP USER "+login))
		}
	}
	sort.Strings(st)
	return Plan{Body: append(st, "DROP LOGIN "+login)}, nil
}
