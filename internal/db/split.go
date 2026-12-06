package db

import (
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Piece is one statement found in a script. Start and End are byte offsets
// of the statement text inside the script (leading/trailing comments and
// the delimiter are not included).
type Piece struct {
	SQL   string `json:"sql"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

// lexer rules differ per engine; these flags are the whole difference.
type lexOpts struct {
	backslash bool // backslash escapes inside quotes (MySQL)
	hash      bool // # starts a comment, ` quotes identifiers (MySQL)
	dashSpace bool // -- starts a comment only when followed by whitespace (MySQL)
	dollar    bool // $tag$ ... $tag$ quoting, nested block comments, E'' strings (PostgreSQL)
	brackets  bool // [identifier] and ` identifiers (SQLite)
	delimiter bool // the mysql client's DELIMITER command
}

func optsFor(d Driver) lexOpts {
	switch d {
	case MySQL:
		return lexOpts{backslash: true, hash: true, dashSpace: true, delimiter: true}
	case Postgres:
		return lexOpts{dollar: true}
	default:
		return lexOpts{brackets: true}
	}
}

const (
	kindQuote   = 'q' // string or quoted identifier
	kindComment = 'c' // comment, not content
	kindExec    = 'x' // MySQL /*! ... */ — a comment the server executes
)

// skip returns where the quoted string or comment that starts at i ends,
// or -1 when nothing special starts at i.
func (o lexOpts) skip(s string, i int) (int, byte) {
	n := len(s)
	c := s[i]
	next := byte(0)
	if i+1 < n {
		next = s[i+1]
	}
	switch {
	case c == '\'':
		esc := o.backslash
		if o.dollar && i > 0 && (s[i-1] == 'E' || s[i-1] == 'e') && (i < 2 || !isIdentByte(s[i-2])) {
			esc = true
		}
		return skipQuote(s, i, '\'', esc), kindQuote
	case c == '"':
		return skipQuote(s, i, '"', o.backslash), kindQuote
	case c == '`' && (o.hash || o.brackets):
		return skipQuote(s, i, '`', false), kindQuote
	case c == '[' && o.brackets:
		if j := strings.IndexByte(s[i+1:], ']'); j >= 0 {
			return i + j + 2, kindQuote
		}
		return n, kindQuote
	case c == '-' && next == '-' && (!o.dashSpace || i+2 >= n || s[i+2] <= ' '):
		return lineEnd(s, i), kindComment
	case c == '#' && o.hash:
		return lineEnd(s, i), kindComment
	case c == '/' && next == '*':
		kind := byte(kindComment)
		if o.hash && i+2 < n && (s[i+2] == '!' || (s[i+2] == 'M' && i+3 < n && s[i+3] == '!')) {
			kind = kindExec
		}
		depth, j := 1, i+2
		for j < n {
			if s[j] == '*' && j+1 < n && s[j+1] == '/' {
				depth--
				j += 2
				if depth == 0 || !o.dollar {
					return j, kind
				}
				continue
			}
			if o.dollar && s[j] == '/' && j+1 < n && s[j+1] == '*' {
				depth++
				j += 2
				continue
			}
			j++
		}
		return n, kind
	case c == '$' && o.dollar && (i == 0 || !isIdentByte(s[i-1])):
		j := i + 1
		for j < n && s[j] != '$' && isIdentByte(s[j]) && !(j == i+1 && s[j] >= '0' && s[j] <= '9') {
			j++
		}
		if j < n && s[j] == '$' {
			tag := s[i : j+1]
			if k := strings.Index(s[j+1:], tag); k >= 0 {
				return j + 1 + k + len(tag), kindQuote
			}
			return n, kindQuote
		}
	}
	return -1, 0
}

func skipQuote(s string, i int, q byte, backslash bool) int {
	n := len(s)
	for j := i + 1; j < n; j++ {
		switch {
		case backslash && s[j] == '\\':
			j++
		case s[j] == q:
			if j+1 < n && s[j+1] == q {
				j++
				continue
			}
			return j + 1
		}
	}
	return n
}

func lineEnd(s string, i int) int {
	if j := strings.IndexByte(s[i:], '\n'); j >= 0 {
		return i + j
	}
	return len(s)
}

func isIdentByte(c byte) bool {
	return c == '_' || c == '$' || c >= 0x80 || ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}

// Split breaks a script into statements, honouring each engine's quoting and
// comment rules, PostgreSQL dollar quotes and the mysql DELIMITER command.
func Split(src string, d Driver) []Piece {
	o := optsFor(d)
	delim := ";"
	var out []Piece
	cs, ce := -1, -1 // content start/end of the statement being collected
	flush := func() {
		if cs >= 0 {
			out = append(out, Piece{SQL: src[cs:ce], Start: cs, End: ce})
		}
		cs, ce = -1, -1
	}
	lineStart := true
	n := len(src)
	for i := 0; i < n; {
		c := src[i]
		if c == '\n' {
			lineStart = true
			i++
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\f' {
			i++
			continue
		}
		if o.delimiter && lineStart && cs < 0 && isDelimiterCmd(src, i) {
			eol := lineEnd(src, i)
			if f := strings.Fields(src[i+9 : eol]); len(f) > 0 {
				delim = f[0]
			}
			i = eol
			continue
		}
		lineStart = false
		if strings.HasPrefix(src[i:], delim) {
			flush()
			i += len(delim)
			continue
		}
		if end, kind := o.skip(src, i); end >= 0 {
			if kind != kindComment {
				if cs < 0 {
					cs = i
				}
				ce = end
			}
			i = end
			continue
		}
		if cs < 0 {
			cs = i
		}
		_, size := utf8.DecodeRuneInString(src[i:])
		i += size
		ce = i
	}
	flush()
	return out
}

func isDelimiterCmd(s string, i int) bool {
	return len(s) > i+9 && strings.EqualFold(s[i:i+9], "DELIMITER") && (s[i+9] == ' ' || s[i+9] == '\t')
}

// StatementAt picks the statement under a cursor (byte offset): the last
// statement that starts at or before it, or the first one.
func StatementAt(pieces []Piece, cursor int) int {
	best := -1
	for i, p := range pieces {
		if p.Start <= cursor {
			best = i
		}
	}
	if best < 0 && len(pieces) > 0 {
		best = 0
	}
	return best
}

// token is one bare word outside quotes and comments, upper-cased, with the
// parenthesis depth it was found at.
type token struct {
	Up    string
	Depth int
}

func words(sql string, d Driver) []token {
	o := optsFor(d)
	var out []token
	depth := 0
	n := len(sql)
	for i := 0; i < n; {
		c := sql[i]
		switch {
		case c == '(':
			depth++
			i++
			continue
		case c == ')':
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if end, _ := o.skip(sql, i); end >= 0 {
			i = end
			continue
		}
		if isIdentByte(c) && c != '$' {
			j := i
			for j < n && isIdentByte(sql[j]) {
				j++
			}
			out = append(out, token{Up: strings.ToUpper(sql[i:j]), Depth: depth})
			i = j
			continue
		}
		i++
	}
	return out
}

// FirstKeyword returns the statement's leading keyword, upper-cased.
func FirstKeyword(sql string, d Driver) string {
	for _, t := range words(sql, d) {
		return t.Up
	}
	return ""
}

func hasWord(toks []token, depth0 bool, ws ...string) bool {
	for _, t := range toks {
		if depth0 && t.Depth != 0 {
			continue
		}
		for _, w := range ws {
			if t.Up == w {
				return true
			}
		}
	}
	return false
}

// ReturnsRows guesses whether a statement produces a result set.
func ReturnsRows(sql string, d Driver) bool {
	toks := words(sql, d)
	if len(toks) == 0 {
		return false
	}
	switch toks[0].Up {
	case "SELECT", "SHOW", "WITH", "EXPLAIN", "DESCRIBE", "DESC", "PRAGMA", "VALUES", "TABLE", "CALL", "HELP":
		return true
	case "CHECK", "ANALYZE", "OPTIMIZE", "REPAIR", "CHECKSUM":
		return d == MySQL
	}
	return hasWord(toks, true, "RETURNING")
}

// IsReadOnly reports whether a statement only reads. Unknown statements are
// treated as writes, so a read-only connection refuses them.
func IsReadOnly(sql string, d Driver) bool {
	toks := words(sql, d)
	if len(toks) == 0 {
		return true
	}
	switch toks[0].Up {
	case "SELECT", "SHOW", "DESCRIBE", "DESC", "VALUES", "TABLE", "HELP", "USE",
		"BEGIN", "START", "COMMIT", "ROLLBACK", "SAVEPOINT", "RELEASE":
		return !hasWord(toks, false, "INTO") || toks[0].Up != "SELECT"
	case "WITH", "EXPLAIN":
		return !hasWord(toks, false, "INSERT", "UPDATE", "DELETE", "MERGE", "REPLACE", "INTO")
	case "PRAGMA":
		return !strings.Contains(sql, "=")
	}
	return false
}

// Danger classifies what a statement could destroy.
func Danger(sql string, d Driver) string {
	toks := words(sql, d)
	if len(toks) == 0 {
		return ""
	}
	first := toks[0].Up
	if first == "WITH" {
		for _, t := range toks {
			if t.Depth == 0 && (t.Up == "UPDATE" || t.Up == "DELETE") {
				first = t.Up
				break
			}
		}
	}
	switch first {
	case "UPDATE", "DELETE":
		if !hasWord(toks, true, "WHERE") {
			return "nowhere"
		}
		return "write"
	case "DROP", "TRUNCATE":
		return "drop"
	case "CREATE", "ALTER", "RENAME", "GRANT", "REVOKE":
		return "ddl"
	}
	if IsReadOnly(sql, d) {
		return ""
	}
	return "write"
}

// AppendLimit adds LIMIT/OFFSET to a plain SELECT that has none, so a stray
// "SELECT * FROM big_table" returns quickly instead of streaming everything.
func AppendLimit(sql string, d Driver, limit, offset int) (string, bool) {
	toks := words(sql, d)
	if len(toks) == 0 || limit <= 0 {
		return sql, false
	}
	switch toks[0].Up {
	case "SELECT":
	case "WITH":
		if hasWord(toks, false, "INSERT", "UPDATE", "DELETE", "MERGE") {
			return sql, false
		}
	default:
		return sql, false
	}
	if hasWord(toks, true, "LIMIT", "FETCH", "OFFSET", "INTO", "FOR", "LOCK", "PROCEDURE") {
		return sql, false
	}
	out := sql + "\nLIMIT " + strconv.Itoa(limit)
	if offset > 0 {
		out += " OFFSET " + strconv.Itoa(offset)
	}
	return out, true
}

// RebindDollar turns ? placeholders into $1, $2 … for PostgreSQL drivers.
func RebindDollar(sql string) string {
	if !strings.Contains(sql, "?") {
		return sql
	}
	o := optsFor(Postgres)
	var b strings.Builder
	n := 0
	for i := 0; i < len(sql); {
		if end, _ := o.skip(sql, i); end >= 0 {
			b.WriteString(sql[i:end])
			i = end
			continue
		}
		if sql[i] == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			i++
			continue
		}
		b.WriteByte(sql[i])
		i++
	}
	return b.String()
}

// UTF16ToByte converts an editor offset (UTF-16 units) to a byte offset.
func UTF16ToByte(s string, u int) int {
	units := 0
	for i, r := range s {
		if units >= u {
			return i
		}
		if r >= 0x10000 {
			units += 2
		} else {
			units++
		}
	}
	return len(s)
}

// ByteToUTF16 converts a byte offset to an editor offset (UTF-16 units).
func ByteToUTF16(s string, b int) int {
	if b > len(s) {
		b = len(s)
	}
	return len(utf16.Encode([]rune(s[:b])))
}
