package app

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"dbx/internal/db"
)

type Job struct {
	ID      string     `json:"id"`
	Kind    string     `json:"kind"` // export | dump | import | transfer
	Title   string     `json:"title"`
	State   string     `json:"state"` // running | done | error | cancelled
	Done    int64      `json:"done"`
	Total   int64      `json:"total"`
	Unit    string     `json:"unit"`
	Message string     `json:"message"`
	Errors  []string   `json:"errors,omitempty"`
	Path    string     `json:"path"`
	Started time.Time  `json:"started"`
	Ended   *time.Time `json:"ended,omitempty"`
	Conn    string     `json:"conn"`
	DB      string     `json:"db"`

	cancel context.CancelFunc
}

type jobs struct {
	mu sync.Mutex
	m  map[string]*Job
}

func newJobs() *jobs { return &jobs{m: map[string]*Job{}} }

func (j *jobs) start(kind, title, path, conn, database string, total int64, unit string, fn func(ctx context.Context, job *Job) error) string {
	ctx, cancel := context.WithCancel(context.Background())
	job := &Job{ID: fmt.Sprintf("%d", time.Now().UnixNano()), Kind: kind, Title: title, State: "running", Total: total, Unit: unit, Path: path, Started: time.Now(), cancel: cancel, Conn: conn, DB: database}
	j.mu.Lock()
	j.m[job.ID] = job
	j.mu.Unlock()
	go func() {
		defer cancel()
		err := fn(ctx, job)
		now := time.Now()
		j.mu.Lock()
		defer j.mu.Unlock()
		job.Ended = &now
		switch {
		case ctx.Err() != nil:
			job.State, job.Message = "cancelled", "หยุดแล้ว"
		case err != nil:
			job.State, job.Message = "error", err.Error()
		default:
			job.State = "done"
		}
	}()
	return job.ID
}

func (j *jobs) update(job *Job, fn func(*Job)) {
	j.mu.Lock()
	fn(job)
	j.mu.Unlock()
}

func (a *App) Job(id string) (*Job, error) {
	a.jobs.mu.Lock()
	defer a.jobs.mu.Unlock()
	job := a.jobs.m[id]
	if job == nil {
		return nil, errors.New("ไม่พบงาน")
	}
	cp := *job
	cp.Errors = append([]string{}, job.Errors...)
	return &cp, nil
}

func (a *App) Jobs() []Job {
	a.jobs.mu.Lock()
	defer a.jobs.mu.Unlock()
	out := []Job{}
	for _, job := range a.jobs.m {
		cp := *job
		cp.Errors = append([]string{}, job.Errors...)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Started.After(out[k].Started) })
	return out
}

func (a *App) CancelJob(id string) {
	a.jobs.mu.Lock()
	job := a.jobs.m[id]
	a.jobs.mu.Unlock()
	if job != nil {
		job.cancel()
	}
}

func (a *App) ClearJobs() {
	a.jobs.mu.Lock()
	defer a.jobs.mu.Unlock()
	for id, job := range a.jobs.m {
		if job.State != "running" {
			delete(a.jobs.m, id)
		}
	}
}

// ---- paging through a table ----

func pageSize(l *live) int {
	if l.ex.Stateful() {
		return 5000
	}
	return 2000
}

// eachPage walks a table in primary-key order with keyset paging, so page
// 500 is as cheap as page 1. Tables without a key fall back to OFFSET.
func eachPage(ctx context.Context, l *live, database string, t *db.TableInfo, where string, fn func(r *db.StmtResult) error) error {
	size := pageSize(l)
	ref := l.d.Ref(database, t.Schema, t.Name)
	var last []any
	offset := 0
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var q string
		var params []any
		if kp, ok := l.d.(keysetPager); ok && len(t.PK) > 0 {
			q, params = kp.KeysetPage(t, where, last, size)
		} else if len(t.PK) > 0 {
			conds := []string{}
			if w := strings.TrimSpace(where); w != "" {
				conds = append(conds, "("+w+")")
			}
			if last != nil {
				cols := joinQ(l.d, t.PK)
				ph := strings.TrimSuffix(strings.Repeat("?, ", len(t.PK)), ", ")
				conds = append(conds, "("+cols+") > ("+ph+")")
				params = last
			}
			q = "SELECT * FROM " + ref
			if len(conds) > 0 {
				q += " WHERE " + strings.Join(conds, " AND ")
			}
			q += " ORDER BY " + joinQ(l.d, t.PK) + fmt.Sprintf(" LIMIT %d", size)
		} else {
			q = l.d.SelectPage(database, t, db.RowIdent{}, where, nil, size, offset)
		}
		res, err := l.ex.Exec(ctx, database, []db.Stmt{{SQL: q, Params: params}}, db.ExecOptions{Limit: size, MaxBytes: pageBytes(l), FullBinary: true})
		if err != nil {
			return err
		}
		r := res[0]
		if r.Error != "" {
			return errors.New(r.Error)
		}
		if len(r.Rows) == 0 {
			return nil
		}
		if err := fn(&r); err != nil {
			return err
		}
		if len(r.Rows) < size && !r.More {
			return nil
		}
		lastRow := r.Rows[len(r.Rows)-1]
		last = make([]any, len(t.PK))
		for i, c := range t.PK {
			last[i] = lastRow[r.Col(c)]
		}
		offset += len(r.Rows)
	}
}

// serverStamped reports a column the server fills itself and refuses in an
// INSERT (SQL Server rowversion).
func serverStamped(d db.Driver, c db.ColumnInfo) bool {
	return d == db.MSSQL && (strings.EqualFold(c.Type, "timestamp") || strings.EqualFold(c.Type, "rowversion"))
}

// keysetPager is a dialect that writes its own keyset query (SQL Server has
// neither LIMIT nor (a, b) > (x, y)).
type keysetPager interface {
	KeysetPage(t *db.TableInfo, where string, last []any, size int) (string, []any)
}

// pageBytes caps one page of rows. A PHP host holds the whole page in memory
// (often 128 MB), so pages through the tunnel stay small.
func pageBytes(l *live) int {
	if l.ex.Stateful() {
		return 64 << 20
	}
	return 8 << 20
}

func joinQ(d db.Dialect, cols []string) string {
	q := make([]string, len(cols))
	for i, c := range cols {
		q[i] = d.Quote(c)
	}
	return strings.Join(q, ", ")
}

// ---- export ----

type ExportReq struct {
	Conn   string `json:"conn"`
	DB     string `json:"db"`
	Schema string `json:"schema"`
	Table  string `json:"table"`
	SQL    string `json:"sql"` // export a query result instead of a table
	Where  string `json:"where"`
	Format string `json:"format"` // csv | tsv | json | sql | html
	Path   string `json:"path"`
	BOM    bool   `json:"bom"`
}

type rowWriter interface {
	head(cols []db.Column) error
	row(cells []any) error
	close() error
}

func numericType(t string) bool {
	t = strings.ToUpper(t)
	for _, k := range []string{"INT", "DECIMAL", "NUMERIC", "FLOAT", "DOUBLE", "REAL", "SERIAL"} {
		if strings.Contains(t, k) && !strings.Contains(t, "INTERVAL") && !strings.Contains(t, "POINT") {
			return true
		}
	}
	return false
}

func cellText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case db.Bin:
		b, _ := base64.StdEncoding.DecodeString(t.B)
		return "0x" + hex.EncodeToString(b)
	}
	return fmt.Sprint(v)
}

type csvWriter struct {
	w *csv.Writer
}

func (c *csvWriter) head(cols []db.Column) error {
	names := make([]string, len(cols))
	for i, col := range cols {
		names[i] = col.Name
	}
	return c.w.Write(names)
}

func (c *csvWriter) row(cells []any) error {
	rec := make([]string, len(cells))
	for i, v := range cells {
		rec[i] = cellText(v)
	}
	return c.w.Write(rec)
}

func (c *csvWriter) close() error { c.w.Flush(); return c.w.Error() }

type jsonWriter struct {
	w     *bufio.Writer
	cols  []db.Column
	count int
}

func (j *jsonWriter) head(cols []db.Column) error {
	j.cols = cols
	_, err := j.w.WriteString("[\n")
	return err
}

func (j *jsonWriter) row(cells []any) error {
	if j.count > 0 {
		j.w.WriteString(",\n")
	}
	j.count++
	j.w.WriteString("  {")
	for i, v := range cells {
		if i > 0 {
			j.w.WriteString(", ")
		}
		k, _ := json.Marshal(j.cols[i].Name)
		j.w.Write(k)
		j.w.WriteString(": ")
		switch t := v.(type) {
		case nil:
			j.w.WriteString("null")
		case string:
			if numericType(j.cols[i].Type) && json.Valid([]byte(t)) {
				j.w.WriteString(t)
			} else {
				b, _ := json.Marshal(t)
				j.w.Write(b)
			}
		case db.Bin:
			b, _ := json.Marshal(t.B)
			j.w.Write(b)
		}
	}
	_, err := j.w.WriteString("}")
	return err
}

func (j *jsonWriter) close() error {
	j.w.WriteString("\n]\n")
	return j.w.Flush()
}

type sqlWriter struct {
	w     *bufio.Writer
	d     db.Dialect
	table string
	cols  string
	skip  map[int]bool
	bin   map[int]bool // SQL Server binary columns: text must be written as 0x…
	batch []string
	extra string
}

func (s *sqlWriter) head(cols []db.Column) error {
	var names []string
	for i, c := range cols {
		if s.skip[i] {
			continue
		}
		names = append(names, s.d.Quote(c.Name))
	}
	s.cols = strings.Join(names, ", ")
	return nil
}

func (s *sqlWriter) row(cells []any) error {
	var vals []string
	for i, v := range cells {
		if s.skip[i] {
			continue
		}
		if db.Truncated(v) {
			return errTruncated
		}
		if s.bin[i] {
			v = db.AsBinary(v)
		}
		vals = append(vals, s.d.Lit(v))
	}
	s.batch = append(s.batch, "("+strings.Join(vals, ", ")+")")
	if len(s.batch) >= 100 {
		return s.flush()
	}
	return nil
}

func (s *sqlWriter) flush() error {
	if len(s.batch) == 0 {
		return nil
	}
	_, err := s.w.WriteString("INSERT INTO " + s.table + " (" + s.cols + ")" + s.extra + " VALUES\n" + strings.Join(s.batch, ",\n") + ";\n")
	s.batch = s.batch[:0]
	return err
}

func (s *sqlWriter) close() error {
	if err := s.flush(); err != nil {
		return err
	}
	return s.w.Flush()
}

type htmlWriter struct{ w *bufio.Writer }

func (h *htmlWriter) head(cols []db.Column) error {
	h.w.WriteString("<!DOCTYPE html>\n<html><head><meta charset=\"utf-8\"><style>table{border-collapse:collapse;font:13px sans-serif}td,th{border:1px solid #ccc;padding:3px 6px}th{background:#f3f3f3}</style></head><body><table>\n<tr>")
	for _, c := range cols {
		h.w.WriteString("<th>" + htmlEsc(c.Name) + "</th>")
	}
	_, err := h.w.WriteString("</tr>\n")
	return err
}

func (h *htmlWriter) row(cells []any) error {
	h.w.WriteString("<tr>")
	for _, v := range cells {
		if v == nil {
			h.w.WriteString("<td><i>NULL</i></td>")
			continue
		}
		h.w.WriteString("<td>" + htmlEsc(cellText(v)) + "</td>")
	}
	_, err := h.w.WriteString("</tr>\n")
	return err
}

func (h *htmlWriter) close() error {
	h.w.WriteString("</table></body></html>\n")
	return h.w.Flush()
}

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

func htmlEsc(s string) string { return htmlEscaper.Replace(s) }

func (a *App) StartExport(req ExportReq) (string, error) {
	l, err := a.open(req.Conn)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(req.Path) == "" {
		return "", errors.New("ยังไม่ได้เลือกไฟล์ปลายทาง")
	}
	var t *db.TableInfo
	title := "ส่งออกผลลัพธ์คำสั่ง"
	var total int64 = -1
	if req.Table != "" {
		if t, err = a.tableInfo(l, req.DB, req.Schema, req.Table, true); err != nil {
			return "", err
		}
		title = "ส่งออก " + req.Table
		if req.Where == "" {
			total = t.Rows
		}
	} else if strings.TrimSpace(req.SQL) == "" {
		return "", errors.New("ไม่มีคำสั่งให้ส่งออก")
	}
	return a.jobs.start("export", title, req.Path, req.Conn, req.DB, total, "แถว", func(ctx context.Context, job *Job) error {
		f, err := os.Create(req.Path)
		if err != nil {
			return err
		}
		defer f.Close()
		bw := bufio.NewWriterSize(f, 1<<20)
		var w rowWriter
		switch req.Format {
		case "json":
			w = &jsonWriter{w: bw}
		case "sql":
			name := req.Table
			if name == "" {
				name = "query_result"
			}
			sw := &sqlWriter{w: bw, d: l.d, table: l.d.Quote(name), skip: map[int]bool{}}
			w = sw
		case "html":
			w = &htmlWriter{w: bw}
		default:
			if req.BOM {
				bw.WriteString("\uFEFF")
			}
			cw := csv.NewWriter(bw)
			if req.Format == "tsv" {
				cw.Comma = '\t'
			}
			w = &csvWriter{w: cw}
		}
		started := false
		var done int64
		write := func(r *db.StmtResult) error {
			if !started {
				if sw, ok := w.(*sqlWriter); ok && t != nil {
					for i, c := range r.Columns {
						if col, ok := findColumn(t, c.Name); ok && col.Generated != "" {
							sw.skip[i] = true
						}
					}
				}
				if err := w.head(r.Columns); err != nil {
					return err
				}
				started = true
			}
			for _, row := range r.Rows {
				if err := w.row(row); err != nil {
					return err
				}
			}
			done += int64(len(r.Rows))
			a.jobs.update(job, func(j *Job) { j.Done = done; j.Message = fmt.Sprintf("%d แถว", done) })
			return nil
		}
		if t != nil {
			err = eachPage(ctx, l, req.DB, t, req.Where, write)
		} else {
			err = a.queryPages(ctx, l, req.DB, req.SQL, write)
		}
		if err != nil {
			return err
		}
		if !started {
			w.head(nil)
		}
		if err := w.close(); err != nil {
			return err
		}
		a.jobs.update(job, func(j *Job) { j.Message = fmt.Sprintf("เขียน %d แถวลง %s", done, req.Path) })
		return nil
	}), nil
}

func findColumn(t *db.TableInfo, name string) (db.ColumnInfo, bool) {
	for _, c := range t.Columns {
		if c.Name == name {
			return c, true
		}
	}
	return db.ColumnInfo{}, false
}

// queryPages runs a SELECT page by page when it can take a LIMIT, otherwise in one go.
func (a *App) queryPages(ctx context.Context, l *live, database, sql string, fn func(*db.StmtResult) error) error {
	pieces := db.Split(sql, l.cfg.Driver)
	if len(pieces) != 1 {
		return errors.New("ส่งออกได้ครั้งละหนึ่งคำสั่ง")
	}
	sql = pieces[0].SQL
	if l.cfg.ReadOnly && !db.IsReadOnly(sql, l.cfg.Driver) {
		return errors.New("การเชื่อมต่อนี้ตั้งเป็นอ่านอย่างเดียว")
	}
	size := pageSize(l)
	if _, ok := db.AppendLimit(sql, l.cfg.Driver, size, 0); !ok {
		res, err := l.ex.Exec(ctx, database, []db.Stmt{{SQL: sql}}, db.ExecOptions{Limit: -1, MaxBytes: 1 << 30})
		if err != nil {
			return err
		}
		if res[0].Error != "" {
			return errors.New(res[0].Error)
		}
		if res[0].More {
			return errors.New("ผลลัพธ์เกินขีดจำกัดสำหรับคำสั่งที่แบ่งหน้าไม่ได้")
		}
		return fn(&res[0])
	}
	for offset := 0; ; {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		q, _ := db.AppendLimit(sql, l.cfg.Driver, size, offset)
		res, err := l.ex.Exec(ctx, database, []db.Stmt{{SQL: q}}, db.ExecOptions{Limit: size, MaxBytes: 64 << 20})
		if err != nil {
			return err
		}
		r := res[0]
		if r.Error != "" {
			return errors.New(r.Error)
		}
		if offset == 0 || len(r.Rows) > 0 {
			if err := fn(&r); err != nil {
				return err
			}
		}
		if len(r.Rows) < size && !r.More {
			return nil
		}
		if len(r.Rows) == 0 {
			return errors.New("แบ่งหน้าผลลัพธ์ต่อไม่ได้")
		}
		offset += len(r.Rows)
	}
}

// ---- dump (backup to .sql) ----

type DumpReq struct {
	Conn      string      `json:"conn"`
	DB        string      `json:"db"`
	Objects   []db.Object `json:"objects"` // empty = everything
	Structure bool        `json:"structure"`
	Data      bool        `json:"data"`
	Drop      bool        `json:"drop"`
	Path      string      `json:"path"`
}

func (a *App) StartDump(req DumpReq) (string, error) {
	l, err := a.open(req.Conn)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(req.Path) == "" {
		return "", errors.New("ยังไม่ได้เลือกไฟล์ปลายทาง")
	}
	if !req.Structure && !req.Data {
		return "", errors.New("เลือกอย่างน้อยหนึ่งอย่าง: โครงสร้าง หรือ ข้อมูล")
	}
	objs := req.Objects
	if len(objs) == 0 {
		ctx, cancel := bg()
		objs, err = l.d.Objects(ctx, l.ex, req.DB)
		cancel()
		if err != nil {
			return "", err
		}
	}
	var tables, later []db.Object
	for _, o := range objs {
		switch o.Kind {
		case "table":
			tables = append(tables, o)
		case "schema", "sequence":
		default:
			later = append(later, o)
		}
	}
	return a.jobs.start("dump", "สำรอง "+req.DB, req.Path, req.Conn, req.DB, int64(len(tables)), "ตาราง", func(ctx context.Context, job *Job) error {
		var out io.Writer
		f, err := os.Create(req.Path)
		if err != nil {
			return err
		}
		defer f.Close()
		out = f
		var gz *gzip.Writer
		if strings.HasSuffix(strings.ToLower(req.Path), ".gz") {
			gz = gzip.NewWriter(f)
			out = gz
		}
		w := bufio.NewWriterSize(out, 1<<20)
		d := l.d
		fmt.Fprintf(w, "-- DBX %s dump\n-- database: %s\n-- server: %s\n-- created: %s\n\n", Version, req.DB, strings.Join(strings.Fields(l.version), " "), time.Now().Format("2006-01-02 15:04:05"))
		for _, s := range d.DumpHeader() {
			w.WriteString(s + ";\n")
		}
		w.WriteString("\n")
		var after []string
		for i, o := range tables {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			a.jobs.update(job, func(j *Job) { j.Done = int64(i); j.Message = o.Name })
			t, err := d.TableInfo(ctx, l.ex, req.DB, o.Schema, o.Name)
			if err != nil {
				return fmt.Errorf("%s: %w", o.Name, err)
			}
			ref := d.Ref("", t.Schema, t.Name)
			w.WriteString("--\n-- " + o.Name + "\n--\n")
			if req.Drop {
				w.WriteString("DROP TABLE IF EXISTS " + ref + ";\n")
			}
			if req.Structure {
				create, aft, err := d.DumpTable(ctx, l.ex, req.DB, t)
				if err != nil {
					return fmt.Errorf("%s: %w", o.Name, err)
				}
				for _, s := range create {
					w.WriteString(strings.TrimRight(s, ";\n ") + ";\n")
				}
				after = append(after, aft...)
			}
			if req.Data {
				skip := map[int]bool{}
				extra := ""
				for _, c := range t.Columns {
					if strings.Contains(c.Extra, "ALWAYS AS IDENTITY") {
						extra = " OVERRIDING SYSTEM VALUE"
					}
				}
				sw := &sqlWriter{w: w, d: d, table: ref, skip: skip, extra: extra}
				var identOff string
				if ii, ok := d.(interface {
					IdentityInsert(*db.TableInfo) (string, string)
				}); ok {
					on, off := ii.IdentityInsert(t)
					if on != "" {
						w.WriteString(on + ";\n")
						identOff = off
					}
				}
				var rows int64
				first := true
				err := eachPage(ctx, l, req.DB, t, "", func(r *db.StmtResult) error {
					if first {
						for i, c := range r.Columns {
							if col, ok := findColumn(t, c.Name); ok && (col.Generated != "" || serverStamped(l.cfg.Driver, col)) {
								skip[i] = true
							} else if ok && db.IsBinaryColumn(l.cfg.Driver, col.Type) {
								if sw.bin == nil {
									sw.bin = map[int]bool{}
								}
								sw.bin[i] = true
							}
						}
						sw.head(r.Columns)
						first = false
					}
					for _, row := range r.Rows {
						if err := sw.row(row); err != nil {
							return err
						}
					}
					rows += int64(len(r.Rows))
					a.jobs.update(job, func(j *Job) { j.Message = fmt.Sprintf("%s — %d แถว", o.Name, rows) })
					return nil
				})
				if err != nil {
					return fmt.Errorf("%s: %w", o.Name, err)
				}
				if err := sw.flush(); err != nil {
					return err
				}
				if identOff != "" {
					w.WriteString(identOff + ";\n")
				}
			}
			w.WriteString("\n")
		}
		if req.Structure {
			for _, o := range later {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				ddl, err := d.DDL(ctx, l.ex, req.DB, o)
				if err != nil {
					a.jobs.update(job, func(j *Job) { j.Errors = append(j.Errors, o.Name+": "+err.Error()) })
					continue
				}
				ddl = strings.TrimRight(ddl, ";\n ")
				w.WriteString("--\n-- " + o.Kind + " " + o.Name + "\n--\n")
				if l.cfg.Driver == db.MySQL {
					ddl = db.StripDefiner(ddl)
					if req.Drop {
						word := map[string]string{"view": "VIEW", "procedure": "PROCEDURE", "function": "FUNCTION", "trigger": "TRIGGER", "event": "EVENT"}[o.Kind]
						w.WriteString("DROP " + word + " IF EXISTS " + d.Quote(o.Name) + ";\n")
					}
					if o.Kind == "view" {
						w.WriteString(ddl + ";\n\n")
					} else {
						w.WriteString("DELIMITER ;;\n" + ddl + ";;\nDELIMITER ;\n\n")
					}
					continue
				}
				if l.cfg.Driver == db.SQLite && o.Kind == "trigger" {
					continue // written with its table below
				}
				if l.cfg.Driver == db.MSSQL {
					// A view, routine or trigger must be alone in its batch.
					if req.Drop {
						word := map[string]string{"view": "VIEW", "procedure": "PROCEDURE", "function": "FUNCTION", "trigger": "TRIGGER"}[o.Kind]
						if word != "" {
							w.WriteString("DROP " + word + " IF EXISTS " + d.Ref("", o.Schema, o.Name) + ";\n")
						}
					}
					w.WriteString("GO\n" + ddl + "\nGO\n\n")
					continue
				}
				w.WriteString(ddl + ";\n\n")
			}
		}
		for _, s := range after {
			w.WriteString(strings.TrimRight(s, ";\n ") + ";\n")
		}
		for _, s := range d.DumpFooter() {
			w.WriteString(s + ";\n")
		}
		if err := w.Flush(); err != nil {
			return err
		}
		if gz != nil {
			if err := gz.Close(); err != nil {
				return err
			}
		}
		a.jobs.update(job, func(j *Job) { j.Done = int64(len(tables)); j.Message = "บันทึกที่ " + req.Path })
		return nil
	}), nil
}

// ---- import ----

type ImportReq struct {
	Conn        string   `json:"conn"`
	DB          string   `json:"db"`
	Path        string   `json:"path"`
	Format      string   `json:"format"` // sql | csv
	Schema      string   `json:"schema"`
	Table       string   `json:"table"`
	StopOnError bool     `json:"stopOnError"`
	Delimiter   string   `json:"delimiter"`
	Header      bool     `json:"header"`
	EmptyNull   bool     `json:"emptyNull"`
	Columns     []string `json:"columns"` // CSV column -> table column ("" = skip)
}

func readMaybeGzip(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) > 2 && b[0] == 0x1f && b[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		return io.ReadAll(zr)
	}
	return bytes.TrimPrefix(b, []byte("\xEF\xBB\xBF")), nil
}

func (a *App) StartImport(req ImportReq) (string, error) {
	l, err := a.open(req.Conn)
	if err != nil {
		return "", err
	}
	if l.cfg.ReadOnly {
		return "", errors.New("การเชื่อมต่อนี้ตั้งเป็นอ่านอย่างเดียว")
	}
	if req.Format == "csv" {
		return a.importCSV(l, req)
	}
	data, err := readMaybeGzip(req.Path)
	if err != nil {
		return "", err
	}
	pieces := db.Split(string(data), l.cfg.Driver)
	if len(pieces) == 0 {
		return "", errors.New("ไม่พบคำสั่ง SQL ในไฟล์")
	}
	return a.jobs.start("import", "นำเข้า "+baseName(req.Path), req.Path, req.Conn, req.DB, int64(len(pieces)), "คำสั่ง", func(ctx context.Context, job *Job) error {
		defer l.forget(req.DB)
		stateful := l.ex.Stateful()
		sess := "import-" + job.ID
		defer l.ex.CloseSession(sess)
		var state []db.Stmt // SET/USE statements replayed at the start of every stateless batch
		var batch []db.Stmt
		size := 0
		done := 0
		failures := 0
		send := func() error {
			if len(batch) == 0 {
				return nil
			}
			stmts := batch
			skip := 0
			if !stateful {
				stmts = append(append([]db.Stmt{}, state...), batch...)
				skip = len(state)
			}
			opt := db.ExecOptions{StopOnError: req.StopOnError, Limit: 1}
			if stateful {
				opt.Session = sess
			}
			res, err := l.ex.Exec(ctx, req.DB, stmts, opt)
			if err != nil {
				return err
			}
			for i, r := range res {
				if i < skip {
					continue
				}
				if r.Error != "" {
					failures++
					msg := fmt.Sprintf("คำสั่งที่ %d: %s — %s", done+i-skip+1, r.Error, short(r.SQL))
					if req.StopOnError {
						n := int64(done + i - skip)
						a.jobs.update(job, func(j *Job) { j.Done = n })
						return errors.New(msg)
					}
					a.jobs.update(job, func(j *Job) {
						if len(j.Errors) < 200 {
							j.Errors = append(j.Errors, msg)
						}
					})
				}
			}
			done += len(batch)
			a.jobs.update(job, func(j *Job) {
				j.Done = int64(done)
				j.Message = fmt.Sprintf("%d/%d คำสั่ง", done, len(pieces))
			})
			batch, size = batch[:0], 0
			return nil
		}
		for _, p := range pieces {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			kw := db.FirstKeyword(p.SQL, l.cfg.Driver)
			if !stateful && (kw == "SET" || kw == "USE" || strings.HasPrefix(p.SQL, "/*!")) && !strings.Contains(strings.ToUpper(p.SQL), "GLOBAL") {
				state = append(state, db.Stmt{SQL: p.SQL})
			}
			batch = append(batch, db.Stmt{SQL: p.SQL})
			size += len(p.SQL)
			if size > 512<<10 || len(batch) >= 300 {
				if err := send(); err != nil {
					return err
				}
			}
		}
		if err := send(); err != nil {
			return err
		}
		msg := fmt.Sprintf("รัน %d คำสั่ง", done)
		if failures > 0 {
			msg += fmt.Sprintf(" ผิดพลาด %d", failures)
		}
		a.jobs.update(job, func(j *Job) { j.Message = msg })
		return nil
	}), nil
}

func baseName(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func sniffDelimiter(line string) rune {
	best, bestN := ',', -1
	for _, d := range []rune{',', ';', '\t', '|'} {
		if n := strings.Count(line, string(d)); n > bestN {
			best, bestN = d, n
		}
	}
	return best
}

// PreviewCSV returns the first rows of a CSV file so the user can map columns.
func (a *App) PreviewCSV(path, delimiter string) ([][]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	br := bufio.NewReader(f)
	first, _ := br.Peek(4096)
	r := csv.NewReader(br)
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	if delimiter != "" {
		r.Comma = []rune(delimiter)[0]
	} else {
		r.Comma = sniffDelimiter(strings.SplitN(string(first), "\n", 2)[0])
	}
	var out [][]string
	for len(out) < 6 {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(out) == 0 && len(rec) > 0 {
			rec[0] = strings.TrimPrefix(rec[0], "\uFEFF")
		}
		out = append(out, rec)
	}
	return out, nil
}

func (a *App) importCSV(l *live, req ImportReq) (string, error) {
	t, err := a.tableInfo(l, req.DB, req.Schema, req.Table, true)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(req.Path)
	if err != nil {
		return "", err
	}
	return a.jobs.start("import", "นำเข้า "+baseName(req.Path)+" → "+req.Table, req.Path, req.Conn, req.DB, st.Size(), "ไบต์", func(ctx context.Context, job *Job) error {
		defer l.forget(req.DB)
		f, err := os.Open(req.Path)
		if err != nil {
			return err
		}
		defer f.Close()
		cr := &countingReader{r: f}
		br := bufio.NewReaderSize(cr, 1<<20)
		peek, _ := br.Peek(4096)
		r := csv.NewReader(br)
		r.FieldsPerRecord = -1
		r.LazyQuotes = true
		r.ReuseRecord = false
		if req.Delimiter != "" {
			r.Comma = []rune(req.Delimiter)[0]
		} else {
			r.Comma = sniffDelimiter(strings.SplitN(string(peek), "\n", 2)[0])
		}
		var target []string // table column for each CSV column ("" = skip)
		first := true
		var rows [][]any
		var inserted, failed int64
		var cols []int
		ref := l.d.Ref(req.DB, t.Schema, t.Name)
		flush := func() error {
			if len(rows) == 0 {
				return nil
			}
			names := make([]string, len(cols))
			for i, c := range cols {
				names[i] = l.d.Quote(target[c])
			}
			per := 999 / len(cols)
			if per > 500 {
				per = 500
			}
			if per < 1 {
				per = 1
			}
			var stmts []db.Stmt
			for i := 0; i < len(rows); i += per {
				end := i + per
				if end > len(rows) {
					end = len(rows)
				}
				ph := "(" + strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ") + ")"
				var params []any
				var vals []string
				for _, row := range rows[i:end] {
					vals = append(vals, ph)
					params = append(params, row...)
				}
				stmts = append(stmts, db.Stmt{SQL: "INSERT INTO " + ref + " (" + strings.Join(names, ", ") + ") VALUES " + strings.Join(vals, ", "), Params: params})
			}
			res, err := l.ex.Exec(ctx, req.DB, stmts, db.ExecOptions{Tx: true, StopOnError: true})
			if err != nil {
				return err
			}
			batchErr := ""
			for _, r := range res {
				if r.Error != "" {
					batchErr = r.Error
				}
			}
			if batchErr != "" {
				failed += int64(len(rows))
				msg := fmt.Sprintf("แถวที่ %d–%d: %s", inserted+failed-int64(len(rows))+1, inserted+failed, batchErr)
				if req.StopOnError {
					return errors.New(msg)
				}
				a.jobs.update(job, func(j *Job) {
					if len(j.Errors) < 200 {
						j.Errors = append(j.Errors, msg)
					}
				})
			} else {
				inserted += int64(len(rows))
			}
			rows = rows[:0]
			a.jobs.update(job, func(j *Job) {
				j.Done = cr.n - int64(br.Buffered())
				j.Message = fmt.Sprintf("เพิ่ม %d แถว", inserted)
			})
			return nil
		}
		for {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			rec, err := r.Read()
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			if first {
				first = false
				if len(rec) > 0 {
					rec[0] = strings.TrimPrefix(rec[0], "\uFEFF")
				}
				target = make([]string, len(rec))
				switch {
				case len(req.Columns) > 0:
					copy(target, req.Columns)
				case req.Header:
					for i, h := range rec {
						for _, c := range t.Columns {
							if strings.EqualFold(strings.TrimSpace(h), c.Name) && c.Generated == "" {
								target[i] = c.Name
							}
						}
					}
				default:
					k := 0
					for i := range rec {
						for k < len(t.Columns) && t.Columns[k].Generated != "" {
							k++
						}
						if k < len(t.Columns) {
							target[i] = t.Columns[k].Name
							k++
						}
					}
				}
				for i, c := range target {
					if c != "" {
						cols = append(cols, i)
					}
				}
				if len(cols) == 0 {
					return errors.New("ไม่มีคอลัมน์ใน CSV ที่ตรงกับตาราง")
				}
				if req.Header {
					continue
				}
			}
			row := make([]any, len(cols))
			for i, c := range cols {
				if c < len(rec) {
					if rec[c] == "" && req.EmptyNull {
						row[i] = nil
					} else {
						row[i] = rec[c]
					}
				}
			}
			rows = append(rows, row)
			if len(rows) >= 2000 {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		if err := flush(); err != nil {
			return err
		}
		a.jobs.update(job, func(j *Job) {
			j.Done = j.Total
			j.Message = fmt.Sprintf("เพิ่ม %d แถว", inserted)
			if failed > 0 {
				j.Message += fmt.Sprintf(" ไม่สำเร็จ %d แถว", failed)
			}
		})
		return nil
	}), nil
}
