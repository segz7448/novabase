package pgwire

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/segz7448/novabase/core"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const textOID = 25

type sqlError struct{ code, text string }

func (e *sqlError) Error() string { return e.text }

type prepared struct {
	stmt  statement // zero value for an empty query
	types []int
}

type result struct {
	columns []string // nil when the statement returns no rows
	rows    [][][]byte
	tag     string
	sent    int
}

type portal struct {
	prepared *prepared
	args     []any
	res      *result
}

type session struct {
	s    *server
	w    *bufio.Writer
	db   *sql.DB
	conn *sql.Conn

	adminID, tokenKey string

	tx       byte // I idle, T in transaction, E failed transaction
	skip     bool // after an extended protocol error, until Sync
	prepared map[string]*prepared
	portals  map[string]*portal

	mu     sync.Mutex
	cancel context.CancelFunc
}

// newSession opens a private connection that the operating system holds
// read-only, so no statement can write whatever it says.
func (s *server) newSession(admin *core.Record, w *bufio.Writer) (*session, error) {
	path, err := filepath.Abs(filepath.Join(s.app.DataDir(), "data.db"))
	if err != nil {
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String() +
		"?mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)&_defensive=1"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	conn, err := db.Conn(s.ctx)
	if err == nil {
		// no other database file can be attached
		_, err = sqlite.Limit(conn, sqlite3.SQLITE_LIMIT_ATTACHED, 0)
	}
	if err == nil {
		// one value can be no larger than a whole result
		_, err = sqlite.Limit(conn, sqlite3.SQLITE_LIMIT_LENGTH, maxResultBytes)
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &session{s: s, w: w, db: db, conn: conn, adminID: admin.Id, tokenKey: admin.TokenKey(), tx: 'I',
		prepared: map[string]*prepared{}, portals: map[string]*portal{}}, nil
}

func (x *session) close() {
	_ = x.conn.Close()
	_ = x.db.Close()
}

func (x *session) interrupt() {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.cancel != nil {
		x.cancel()
	}
}

func (x *session) ready() { newMessage('Z').bytes([]byte{x.tx}).send(x.w) }

func sendError(w *bufio.Writer, severity, code, text string) {
	m := newMessage('E')
	m.bytes([]byte{'S'}).str(severity).bytes([]byte{'V'}).str(severity)
	m.bytes([]byte{'C'}).str(code).bytes([]byte{'M'}).str(text).bytes([]byte{0}).send(w)
}

func (x *session) fail(err error) {
	code := "42601"
	var known *sqlError
	if errors.As(err, &known) {
		code = known.code
	}
	if x.tx == 'T' {
		x.tx = 'E'
	}
	sendError(x.w, "ERROR", code, err.Error())
}

// current ends sessions whose superuser was removed or changed password.
func (x *session) current() bool {
	r, err := x.s.app.FindRecordById(core.CollectionNameSuperusers, x.adminID)
	return err == nil && r.TokenKey() == x.tokenKey
}

func (x *session) handle(kind byte, body []byte) bool {
	if (kind == 'Q' || kind == 'E' || kind == 'D') && !x.current() {
		sendError(x.w, "FATAL", "28000", "this login is no longer valid")
		return false
	}
	r := &reader{b: body}
	switch kind {
	case 'Q':
		x.skip = false
		x.query(r.str())
		return !r.bad
	case 'S':
		x.skip = false
		if x.tx == 'I' {
			clear(x.portals)
		}
		x.ready()
		return true
	case 'H':
		return x.w.Flush() == nil
	}
	if x.skip {
		return true
	}
	var err error
	switch kind {
	case 'P':
		err = x.parse(r)
	case 'B':
		err = x.bind(r)
	case 'D':
		err = x.describe(r)
	case 'E':
		err = x.execute(r)
	case 'C':
		what := r.take(1)
		name := r.str()
		if !r.bad {
			if what[0] == 'S' {
				delete(x.prepared, name)
			} else {
				delete(x.portals, name)
			}
			newMessage('3').send(x.w)
		}
	default:
		err = &sqlError{"0A000", "this protocol message is not supported"}
	}
	if r.bad {
		return false
	}
	if err != nil {
		x.fail(err)
		x.skip = true
	}
	return true
}

func (x *session) query(text string) {
	defer x.ready()
	statements := split(text)
	if len(statements) == 0 {
		newMessage('I').send(x.w)
		return
	}
	for _, st := range statements {
		res, err := x.run(st, nil)
		if err != nil {
			x.fail(err)
			return
		}
		if res.columns != nil {
			x.rowDescription(res.columns)
			for _, row := range res.rows {
				x.dataRow(row)
			}
		}
		newMessage('C').str(res.tag).send(x.w)
	}
}

func (x *session) parse(r *reader) error {
	name, text := r.str(), r.str()
	types := make([]int, 0)
	for range r.int16() {
		types = append(types, r.int32())
	}
	if r.bad {
		return nil
	}
	statements := split(text)
	if len(statements) > 1 {
		return &sqlError{"42601", "send one statement per prepared query"}
	}
	p := &prepared{}
	if len(statements) == 1 {
		p.stmt = statements[0]
	}
	if p.stmt.params > 100 {
		return &sqlError{"54023", "too many parameters"}
	}
	for len(types) < p.stmt.params {
		types = append(types, 0)
	}
	p.types = types
	if _, exists := x.prepared[name]; exists && name != "" {
		return &sqlError{"42P05", "a prepared statement with that name exists"}
	}
	if len(x.prepared) >= maxPrepared && x.prepared[name] == nil {
		return &sqlError{"54000", "too many prepared statements"}
	}
	x.prepared[name] = p
	newMessage('1').send(x.w)
	return nil
}

func (x *session) bind(r *reader) error {
	name, source := r.str(), r.str()
	formats := make([]int, 0)
	for range r.int16() {
		formats = append(formats, r.int16())
	}
	count := r.int16()
	if r.bad {
		return nil
	}
	p := x.prepared[source]
	if p == nil {
		return &sqlError{"26000", "unknown prepared statement"}
	}
	if count != len(p.types) {
		return &sqlError{"08P01", "wrong number of parameters"}
	}
	args := make([]any, 0, count)
	for i := range count {
		format := 0
		if len(formats) == 1 {
			format = formats[0]
		} else if i < len(formats) {
			format = formats[i]
		}
		var value any
		if size := r.int32(); size >= 0 {
			data := r.take(size)
			if r.bad {
				return nil
			}
			var err error
			if value, err = decode(p.types[i], format, data); err != nil {
				return err
			}
		}
		args = append(args, value) // $N binds to ordinal N
	}
	// Result formats are accepted as sent: every column is text, whose binary
	// and text encodings are the same bytes.
	for range r.int16() {
		r.int16()
	}
	if r.bad {
		return nil
	}
	if len(x.portals) >= maxPrepared && x.portals[name] == nil {
		return &sqlError{"54000", "too many open portals"}
	}
	x.portals[name] = &portal{prepared: p, args: args}
	newMessage('2').send(x.w)
	return nil
}

func decode(oid, format int, data []byte) (any, error) {
	bad := &sqlError{"22P02", "invalid parameter value"}
	if format == 1 {
		switch {
		case oid == 16 && len(data) == 1:
			return int64(data[0]), nil
		case oid == 21 && len(data) == 2:
			return int64(int16(binary.BigEndian.Uint16(data))), nil
		case oid == 23 && len(data) == 4:
			return int64(int32(binary.BigEndian.Uint32(data))), nil
		case oid == 20 && len(data) == 8:
			return int64(binary.BigEndian.Uint64(data)), nil
		case oid == 700 && len(data) == 4:
			return float64(math.Float32frombits(binary.BigEndian.Uint32(data))), nil
		case oid == 701 && len(data) == 8:
			return math.Float64frombits(binary.BigEndian.Uint64(data)), nil
		case oid == 0 || oid == textOID || oid == 1043:
			return string(data), nil
		case oid == 17:
			return append([]byte{}, data...), nil
		}
		return nil, &sqlError{"0A000", "unsupported binary parameter type"}
	}
	s := string(data)
	switch oid {
	case 16:
		switch strings.ToLower(s) {
		case "t", "true", "1", "on", "yes":
			return int64(1), nil
		case "f", "false", "0", "off", "no":
			return int64(0), nil
		}
		return nil, bad
	case 20, 21, 23:
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, bad
		}
		return v, nil
	case 700, 701, 1700:
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, bad
		}
		return v, nil
	case 17:
		v, err := hex.DecodeString(strings.TrimPrefix(s, `\x`))
		if err != nil {
			return nil, bad
		}
		return v, nil
	}
	return s, nil
}

func (x *session) describe(r *reader) error {
	what := r.take(1)
	name := r.str()
	if r.bad {
		return nil
	}
	if what[0] == 'P' {
		p := x.portals[name]
		if p == nil {
			return &sqlError{"34000", "unknown portal"}
		}
		// Statements without rows wait for Execute: COMMIT closes portals.
		if returnsRows(p.prepared.stmt) {
			if err := x.fill(p); err != nil {
				return err
			}
		}
		if p.res == nil || p.res.columns == nil {
			newMessage('n').send(x.w)
		} else {
			x.rowDescription(p.res.columns)
		}
		return nil
	}
	p := x.prepared[name]
	if p == nil {
		return &sqlError{"26000", "unknown prepared statement"}
	}
	m := newMessage('t').int16(len(p.types))
	for _, oid := range p.types {
		if oid == 0 {
			oid = textOID
		}
		m.int32(oid)
	}
	m.send(x.w)
	// Column names come from running the statement with empty parameters.
	var columns []string
	if returnsRows(p.stmt) {
		args := make([]any, len(p.types))
		res, err := x.run(p.stmt, args)
		if err != nil {
			return err
		}
		columns = res.columns
	}
	if columns == nil {
		newMessage('n').send(x.w)
	} else {
		x.rowDescription(columns)
	}
	return nil
}

func (x *session) fill(p *portal) error {
	if p.res != nil {
		return nil
	}
	if p.prepared.stmt.keyword == "" {
		p.res = &result{}
		return nil
	}
	res, err := x.run(p.prepared.stmt, p.args)
	if err != nil {
		return err
	}
	p.res = res
	return nil
}

func (x *session) execute(r *reader) error {
	name, limit := r.str(), r.int32()
	if r.bad {
		return nil
	}
	p := x.portals[name]
	if p == nil {
		return &sqlError{"34000", "unknown portal"}
	}
	if p.prepared.stmt.keyword == "" {
		newMessage('I').send(x.w)
		return nil
	}
	if err := x.fill(p); err != nil {
		return err
	}
	res := p.res
	end := len(res.rows)
	if limit > 0 && res.sent+limit < end {
		end = res.sent + limit
	}
	for ; res.sent < end; res.sent++ {
		x.dataRow(res.rows[res.sent])
	}
	if res.sent < len(res.rows) {
		newMessage('s').send(x.w) // more rows remain in this portal
		return nil
	}
	newMessage('C').str(res.tag).send(x.w)
	return nil
}

func (x *session) rowDescription(columns []string) {
	m := newMessage('T').int16(len(columns))
	for _, name := range columns {
		m.str(name).int32(0).int16(0).int32(textOID).int16(-1).int32(-1).int16(0)
	}
	m.send(x.w)
}

func (x *session) dataRow(row [][]byte) {
	m := newMessage('D').int16(len(row))
	for _, v := range row {
		if v == nil {
			m.int32(-1)
		} else {
			m.int32(len(v)).bytes(v)
		}
	}
	m.send(x.w)
}

func returnsRows(st statement) bool {
	switch st.keyword {
	case "SELECT", "WITH", "VALUES", "EXPLAIN", "SHOW":
		return true
	}
	return false
}

// Session questions clients ask that SQLite cannot answer itself.
var answers = map[string][2]string{
	"select version()":                 {"version", "PostgreSQL 16.0 compatible protocol, NovaBase on SQLite"},
	"select current_database()":        {"current_database", "novabase"},
	"select current_schema()":          {"current_schema", "main"},
	"show transaction_read_only":       {"transaction_read_only", "on"},
	"show transaction isolation level": {"transaction_isolation", "serializable"},
	"show server_version":              {"server_version", "16.0"},
	"show standard_conforming_strings": {"standard_conforming_strings", "on"},
}

func (x *session) run(st statement, args []any) (*result, error) {
	ending := st.keyword == "COMMIT" || st.keyword == "END" || st.keyword == "ROLLBACK" || st.keyword == "ABORT"
	if x.tx == 'E' && !ending {
		return nil, &sqlError{"25P02", "the transaction failed, roll it back first"}
	}
	if a, ok := answers[strings.ToLower(strings.Join(strings.Fields(st.text), " "))]; ok {
		return &result{columns: []string{a[0]}, rows: [][][]byte{{[]byte(a[1])}}, tag: "SELECT 1"}, nil
	}
	ctx, cancel := context.WithTimeout(x.s.ctx, x.s.cfg.StatementTimeout)
	defer cancel()
	x.mu.Lock()
	x.cancel = cancel
	x.mu.Unlock()
	defer func() {
		x.mu.Lock()
		x.cancel = nil
		x.mu.Unlock()
	}()

	switch {
	case st.keyword == "BEGIN" || st.keyword == "START":
		if x.tx == 'I' {
			if _, err := x.conn.ExecContext(ctx, "BEGIN"); err != nil {
				return nil, err
			}
			x.tx = 'T'
		}
		return &result{tag: "BEGIN"}, nil
	case ending:
		// savepoints are not supported, so ROLLBACK TO must not pass as ROLLBACK
		if fields := strings.Fields(strings.ToUpper(st.text)); len(fields) > 1 && fields[len(fields)-1] != "TRANSACTION" && fields[len(fields)-1] != "WORK" {
			return nil, &sqlError{"0A000", "savepoints and chained transactions are not supported"}
		}
		tag := "COMMIT"
		if st.keyword == "ROLLBACK" || st.keyword == "ABORT" || x.tx == 'E' {
			tag = "ROLLBACK"
		}
		if x.tx != 'I' {
			if _, err := x.conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
				return nil, err
			}
			x.tx = 'I'
			clear(x.portals)
		}
		return &result{tag: tag}, nil
	case st.keyword == "SET" || st.keyword == "RESET" || st.keyword == "DISCARD":
		// driver housekeeping: accepted and ignored, nothing here is tunable
		return &result{tag: st.keyword}, nil
	case st.keyword == "SHOW":
		return nil, &sqlError{"42704", "unknown setting"}
	case !returnsRows(st):
		return nil, &sqlError{"25006", "this connection is read-only: use SELECT, WITH, VALUES or EXPLAIN"}
	}

	res, err := x.read(ctx, st.text, args)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, &sqlError{"57014", "statement timed out"}
		}
		if ctx.Err() != nil {
			return nil, &sqlError{"57014", "statement canceled"}
		}
		if strings.Contains(err.Error(), "readonly") {
			return nil, &sqlError{"25006", "this connection is read-only"}
		}
		return nil, err
	}
	return res, nil
}

// read collects the whole result before anything is sent, so a client never
// mistakes a failed or truncated result for a complete one.
func (x *session) read(ctx context.Context, query string, args []any) (*result, error) {
	rows, err := x.conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	if len(columns) > 1600 {
		return nil, &sqlError{"54011", "too many columns"}
	}
	res := &result{columns: columns}
	values := make([]any, len(columns))
	targets := make([]any, len(columns))
	for i := range values {
		targets[i] = &values[i]
	}
	size := 0
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		row := make([][]byte, len(columns))
		for i, v := range values {
			row[i] = encode(v)
			size += len(row[i]) + 4
		}
		if len(res.rows) >= maxRows || size > maxResultBytes {
			return nil, &sqlError{"54000", "result is over 10000 rows or 16 MB, add a LIMIT"}
		}
		res.rows = append(res.rows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	res.tag = "SELECT " + strconv.Itoa(len(res.rows))
	return res, nil
}

func encode(v any) []byte {
	switch t := v.(type) {
	case nil:
		return nil
	case int64:
		return strconv.AppendInt([]byte{}, t, 10)
	case float64:
		return strconv.AppendFloat([]byte{}, t, 'g', -1, 64)
	case bool:
		if t {
			return []byte("t")
		}
		return []byte("f")
	case string:
		return append([]byte{}, t...)
	case []byte:
		return append([]byte(`\x`), hex.EncodeToString(t)...)
	case time.Time:
		return []byte(t.Format("2006-01-02 15:04:05.999999999Z07:00"))
	}
	return []byte{}
}
