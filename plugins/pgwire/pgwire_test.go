package pgwire

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
)

func TestSplitCannotHideStatements(t *testing.T) {
	for query, want := range map[string]string{
		"select ';', \"a;b\", [c;d], `e;f`":  "SELECT",
		"select 1 -- ; attach 'x' as y":      "SELECT",
		"/* ; */ (select 1)":                 "SELECT",
		"select 1; attach 'x' as y":          "SELECT,ATTACH",
		"select 'a''; drop table t; --'":     "SELECT",
		"  ;; -- nothing\n":                  "",
		"with x as (select 1) select $2, $1": "WITH",
		"select 1;vacuum into '/tmp/x'":      "SELECT,VACUUM",
	} {
		var got []string
		for _, s := range split(query) {
			got = append(got, s.keyword)
		}
		if strings.Join(got, ",") != want {
			t.Fatalf("%q: %v", query, got)
		}
	}
	if n := split("select $2, '$9', $1")[0].params; n != 2 {
		t.Fatal(n)
	}
}

type client struct {
	t *testing.T
	c net.Conn
	r *bufio.Reader
}

const testEmail, testPassword = "test@example.com", "1234567890"

func start(t *testing.T) (*server, *tests.TestApp) {
	t.Helper()
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	s, err := listen(app, Config{Address: "127.0.0.1:0", StatementTimeout: 2 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.close(); app.Cleanup() })
	return s, app
}

// login returns nil when the server refuses the password.
func login(t *testing.T, s *server, password string) *client {
	t.Helper()
	conn, err := net.Dial("tcp", s.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	c := &client{t, conn, bufio.NewReader(conn)}
	startup := binary.BigEndian.AppendUint32(nil, 196608)
	startup = append(startup, "user\x00"+testEmail+"\x00\x00"...)
	c.raw(append(binary.BigEndian.AppendUint32(nil, uint32(len(startup)+4)), startup...))
	if kind, _ := c.next(); kind != 'R' {
		t.Fatal("no password request", string(kind))
	}
	c.send('p', []byte(password+"\x00"))
	for {
		switch kind, body := c.next(); kind {
		case 'Z':
			return c
		case 'E':
			if !strings.Contains(string(body), "28P01") {
				t.Fatalf("%q", body)
			}
			return nil
		}
	}
}

func (c *client) raw(b []byte) {
	if _, err := c.c.Write(b); err != nil {
		c.t.Fatal(err)
	}
}
func (c *client) send(kind byte, body []byte) {
	c.raw(append(binary.BigEndian.AppendUint32([]byte{kind}, uint32(len(body)+4)), body...))
}
func (c *client) next() (byte, []byte) {
	kind, err := c.r.ReadByte()
	if err != nil {
		c.t.Fatal(err)
	}
	var n [4]byte
	if _, err := io.ReadFull(c.r, n[:]); err != nil {
		c.t.Fatal(err)
	}
	body := make([]byte, binary.BigEndian.Uint32(n[:])-4)
	if _, err := io.ReadFull(c.r, body); err != nil {
		c.t.Fatal(err)
	}
	return kind, body
}

// until reads to ReadyForQuery and returns message kinds, row values and errors.
func (c *client) until() (kinds string, values []string, errText string) {
	for {
		kind, body := c.next()
		kinds += string(kind)
		switch kind {
		case 'D':
			r := &reader{b: body}
			for range r.int16() {
				if n := r.int32(); n >= 0 {
					values = append(values, string(r.take(n)))
				} else {
					values = append(values, "NULL")
				}
			}
		case 'E':
			errText = string(body)
		case 'Z':
			return
		}
	}
}
func (c *client) query(q string) (string, []string, string) {
	c.send('Q', []byte(q+"\x00"))
	return c.until()
}

func TestReadsAndRefusesWrites(t *testing.T) {
	s, app := start(t)
	c := login(t, s, testPassword)
	if c == nil {
		t.Fatal("login refused")
	}
	if _, v, e := c.query("select 1, 'two', null, x'0aff'; select version()"); e != "" || !slices.Equal(v[:4], []string{"1", "two", "NULL", `\x0aff`}) {
		t.Fatal(v, e)
	}
	count := func() int {
		var n int
		if err := app.DB().NewQuery("select count(*) from _superusers").Row(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	for _, q := range []string{
		"delete from _superusers",
		"with x as (select 1) delete from _superusers",
		"pragma query_only=0",
		"attach '" + t.TempDir() + "/other.db' as other",
		"vacuum into '" + t.TempDir() + "/copy.db'",
		"create temp table t(a)",
		"select 1; drop table _superusers",
		"rollback to somewhere",
	} {
		if _, _, e := c.query(q); e == "" {
			t.Fatalf("allowed %q", q)
		}
	}
	if count() != before {
		t.Fatal("data changed")
	}
	// a failed transaction refuses work until rolled back
	c.query("begin")
	c.query("select * from nope")
	if _, _, e := c.query("select 1"); !strings.Contains(e, "25P02") {
		t.Fatalf("%q", e)
	}
	c.query("rollback")
	if _, v, e := c.query("select 2"); e != "" || v[0] != "2" {
		t.Fatal(v, e)
	}
	// size limit and timeout report errors, never a partial result
	for q, code := range map[string]string{
		"with recursive n(i) as (select 1 union all select i+1 from n where i<20000) select i from n": "54000",
		"with recursive n(i) as (select 1 union all select i+1 from n) select count(*) from n":        "57014",
	} {
		if _, v, e := c.query(q); len(v) != 0 || !strings.Contains(e, code) {
			t.Fatalf("%q %d %q", q, len(v), e)
		}
	}
	if _, _, e := c.query("select zeroblob(100000000)"); !strings.Contains(e, "too big") {
		t.Fatalf("%q", e)
	}
	// a changed password ends the session
	admin, err := app.FindAuthRecordByEmail(core.CollectionNameSuperusers, testEmail)
	if err != nil {
		t.Fatal(err)
	}
	admin.SetPassword("another-password-77")
	if err := app.Save(admin); err != nil {
		t.Fatal(err)
	}
	c.send('Q', []byte("select 1\x00"))
	if kind, body := c.next(); kind != 'E' || !strings.Contains(string(body), "28000") {
		t.Fatalf("%c %q", kind, body)
	}
}

func TestExtendedProtocol(t *testing.T) {
	s, _ := start(t)
	c := login(t, s, testPassword)
	z := func(parts ...string) []byte { return []byte(strings.Join(parts, "\x00") + "\x00") }
	c.send('P', append(z("s", "select email, $2 from _superusers where email = $1"), 0, 0))
	c.send('D', append([]byte{'S'}, z("s")...))
	bind := append(z("", "s"), 0, 0, 0, 2)
	for _, v := range []string{testEmail, "second"} {
		bind = append(binary.BigEndian.AppendUint32(bind, uint32(len(v))), v...)
	}
	c.send('B', append(bind, 0, 0))
	c.send('D', append([]byte{'P'}, z("")...))
	c.send('E', append(z(""), 0, 0, 0, 0))
	c.send('S', nil)
	kinds, values, e := c.until()
	if e != "" || kinds != "1tT2TDCZ" || !slices.Equal(values, []string{testEmail, "second"}) {
		t.Fatal(kinds, values, e)
	}
	// drivers send COMMIT this way too, and errors skip to Sync
	for _, q := range []string{"begin", "commit"} {
		c.send('P', append(z("", q), 0, 0))
		c.send('B', append(z("", ""), 0, 0, 0, 0, 0, 0))
		c.send('D', append([]byte{'P'}, z("")...))
		c.send('E', append(z(""), 0, 0, 0, 0))
		c.send('S', nil)
		if kinds, _, e := c.until(); kinds != "12nCZ" || e != "" {
			t.Fatal(q, kinds, e)
		}
	}
	c.send('P', append(z("", "delete from _superusers"), 0, 0))
	c.send('B', append(z("", ""), 0, 0, 0, 0, 0, 0))
	c.send('E', append(z(""), 0, 0, 0, 0))
	c.send('E', append(z(""), 0, 0, 0, 0))
	c.send('S', nil)
	if kinds, _, e := c.until(); kinds != "12EZ" || !strings.Contains(e, "25006") {
		t.Fatal(kinds, e)
	}
}

func TestLoginGates(t *testing.T) {
	s, app := start(t)
	app.Settings().SuperuserIPs = []string{"10.0.0.0/8"}
	if login(t, s, testPassword) != nil {
		t.Fatal("ignored the superuser address list")
	}
	app.Settings().SuperuserIPs = nil
	col, err := app.FindCachedCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil {
		t.Fatal(err)
	}
	col.MFA.Enabled = true
	if login(t, s, testPassword) != nil {
		t.Fatal("skipped the second factor")
	}
	col.MFA.Enabled = false
	for range maxFailures {
		login(t, s, "wrong-password")
	}
	if login(t, s, testPassword) != nil {
		t.Fatal("no limit on guessing")
	}
}

func TestRefusesPlaintextBeyondLoopback(t *testing.T) {
	for _, address := range []string{"0.0.0.0:5432", ":5432", "192.168.1.5:5432"} {
		if err := Register(nil, Config{Address: address}); err == nil {
			t.Fatal("accepted", address)
		}
	}
	if err := Register(nil, Config{}); err != nil {
		t.Fatal(err)
	}
}

func TestCancelRequestStopsAQuery(t *testing.T) {
	s, _ := start(t)
	s.cfg.StatementTimeout = time.Minute
	c := login(t, s, testPassword)
	c.send('Q', []byte("with recursive n(i) as (select 1 union all select i+1 from n) select count(*) from n\x00"))
	time.Sleep(200 * time.Millisecond)
	s.mu.Lock()
	var key uint64
	for k := range s.cancels {
		key = k
	}
	s.mu.Unlock()
	for _, k := range []uint64{key ^ 1, key} { // a wrong secret does nothing
		other, err := net.Dial("tcp", s.ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		msg := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 16), cancelRequest)
		_, _ = other.Write(binary.BigEndian.AppendUint64(msg, k))
		_, _ = io.ReadAll(other)
		_ = other.Close()
	}
	if _, v, e := c.until(); len(v) != 0 || !strings.Contains(e, "canceled") {
		t.Fatal(v, e)
	}
	if _, v, e := c.query("select 3"); e != "" || v[0] != "3" {
		t.Fatal(v, e)
	}
}
