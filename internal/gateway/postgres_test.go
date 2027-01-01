package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

func msg(kind byte, parts ...string) []byte {
	body := strings.Join(parts, "")
	out := binary.BigEndian.AppendUint32([]byte{kind}, uint32(len(body)+4))
	return append(out, body...)
}

func z(s string) string { return s + "\x00" }

var (
	authOK = msg('R', "\x00\x00\x00\x00")
	idle   = msg('Z', "I")
	sync_  = msg('S')
)

func bind(portal, statement string) []byte {
	return msg('B', z(portal), z(statement), "\x00\x00\x00\x00\x00\x00")
}
func execute(portal string) []byte { return msg('E', z(portal), "\x00\x00\x00\x00") }
func done(tag string) []byte       { return msg('C', z(tag)) }

type pgStep struct {
	fromDB bool
	data   []byte
}

func app(parts ...[]byte) pgStep { return pgStep{false, bytes.Join(parts, nil)} }
func db(parts ...[]byte) pgStep  { return pgStep{true, bytes.Join(parts, nil)} }

func signedIn(rec *recorder) *pgSession {
	s := newPGSession(rec)
	s.fromDB(append(authOK, idle...))
	return s
}

func TestPostgresQueries(t *testing.T) {
	syntax := msg('E', "S", z("ERROR"), "C", z("42601"), "M", z("syntax error"), "\x00")
	cases := map[string]struct {
		steps []pgStep
		want  []Query
	}{
		"simple": {
			[]pgStep{app(msg('Q', z("select 1"))), db(msg('T', "\x00\x00"), msg('D', "row"), done("SELECT 1"), idle)},
			[]Query{{SQL: "select 1", Rows: 1}},
		},
		"several statements in one message": {
			[]pgStep{app(msg('Q', z("insert a; insert b"))), db(done("INSERT 0 2"), done("INSERT 0 3"), idle)},
			[]Query{{SQL: "insert a; insert b", Rows: 5}},
		},
		"prepared once, run three times": {
			[]pgStep{
				app(msg('P', z("s1"), z("select $1"), "\x00\x00"), sync_), db(msg('1'), idle),
				app(bind("", "s1"), execute(""), sync_), db(msg('2'), done("SELECT 1"), idle),
				app(bind("", "s1"), execute(""), bind("", "s1"), execute(""), sync_),
				db(msg('2'), done("SELECT 1"), msg('2'), done("SELECT 0"), idle),
			},
			[]Query{{SQL: "select $1", Rows: 1}, {SQL: "select $1", Rows: 1}, {SQL: "select $1"}},
		},
		"prepared but never run": {
			[]pgStep{app(msg('P', z("s1"), z("select 1"), "\x00\x00"), msg('D', "S", z("s1")), sync_), db(msg('1'), msg('t', "\x00\x00"), msg('n'), idle)},
			nil,
		},
		"result fetched in parts": {
			[]pgStep{
				app(msg('P', z(""), z("select all"), "\x00\x00"), bind("c", ""), execute("c"), sync_), db(msg('1'), msg('2'), msg('s'), idle),
				app(execute("c"), sync_), db(done("SELECT 5"), idle),
			},
			[]Query{{SQL: "select all"}},
		},
		"failed batch": {
			[]pgStep{
				app(msg('P', z(""), z("selec 1"), "\x00\x00"), bind("", ""), execute(""), sync_), db(syntax, idle),
				app(msg('Q', z("select 2"))), db(done("SELECT 1"), idle),
			},
			[]Query{{SQL: "selec 1", Error: "42601 syntax error"}, {SQL: "select 2", Rows: 1}},
		},
		"failed simple": {
			[]pgStep{app(msg('Q', z("selec 1"))), db(syntax, idle)},
			[]Query{{SQL: "selec 1", Error: "42601 syntax error"}},
		},
		"copy": {
			[]pgStep{app(msg('Q', z("copy t from stdin"))), db(msg('G', "\x00\x00\x00")), app(msg('d', "1\n"), msg('c')), db(done("COPY 1"), idle)},
			[]Query{{SQL: "copy t from stdin", Rows: 1}},
		},
		"two batches sent ahead": {
			[]pgStep{
				app(msg('P', z(""), z("a"), "\x00\x00"), bind("", ""), execute(""), sync_, msg('P', z(""), z("b"), "\x00\x00"), bind("", ""), execute(""), sync_),
				db(syntax, idle, msg('1'), msg('2'), done("UPDATE 4"), idle),
			},
			[]Query{{SQL: "a", Error: "42601 syntax error"}, {SQL: "b", Rows: 4}},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			for _, size := range []int{1, 3, 1 << 20} {
				rec := &recorder{}
				s := signedIn(rec)
				for _, step := range c.steps {
					for data := step.data; len(data) > 0; {
						n := min(size, len(data))
						if step.fromDB {
							s.fromDB(data[:n])
						} else {
							s.fromApp(data[:n])
						}
						data = data[n:]
					}
				}
				if rec.open != 0 {
					t.Errorf("chunks of %d: still %d open", size, rec.open)
				}
				if !reflect.DeepEqual(rec.now.Queries, c.want) {
					t.Errorf("chunks of %d:\ngot  %+v\nwant %+v", size, rec.now.Queries, c.want)
				}
			}
		})
	}
}

func TestPostgresCloses(t *testing.T) {
	rec := &recorder{}
	s := signedIn(rec)
	s.fromApp(msg('Q', z("select pg_sleep(9)")))
	if rec.open != 1 {
		t.Errorf("open = %d while a query runs", rec.open)
	}
	s.close()
	if rec.open != 0 || len(rec.now.Queries) != 1 || rec.now.Queries[0].Error == "" {
		t.Errorf("open %d, queries %+v", rec.open, rec.now.Queries)
	}

	refused := &recorder{}
	s = newPGSession(refused)
	s.fromDB(msg('E', "C", z("28P01"), "M", z("password authentication failed"), "\x00"))
	s.close()
	if len(refused.now.Problems) != 1 || !strings.Contains(refused.now.Problems[0], "password authentication failed") {
		t.Errorf("problems = %q", refused.now.Problems)
	}

	garbled := &recorder{}
	s = signedIn(garbled)
	s.fromApp([]byte("Q\x00\x00\x00\x01"))
	s.fromApp(msg('Q', z("select 1")))
	s.close()
	if len(garbled.now.Problems) != 1 || garbled.open != 0 {
		t.Errorf("problems %q, open %d", garbled.now.Problems, garbled.open)
	}
}

// Batch imports send many messages before they read an answer.
func TestManyWaitingMessagesStayFast(t *testing.T) {
	s := signedIn(&recorder{})
	start := time.Now()
	for in := bytes.Repeat(sync_, 200_000); len(in) > 0; in = in[1:] {
		s.fromApp(in[:1])
		if time.Since(start) > 20*time.Second {
			t.Fatalf("%d bytes still unread after %s", len(in), time.Since(start))
		}
	}
}

func TestFramerDropsWhatItDoesNotNeed(t *testing.T) {
	var f framer
	big := msg('Q', strings.Repeat("x", 3*maxSQL))
	var got int
	if err := f.feed(big, func(_ byte, body []byte) { got = len(body) }); err != nil || got != maxSQL {
		t.Errorf("kept %d bytes, %v", got, err)
	}
	if err := f.feed(msg('d', strings.Repeat("x", 100)), func(_ byte, body []byte) { got = len(body) }); err != nil || got != 0 {
		t.Errorf("kept %d bytes of copy data, %v", got, err)
	}
}

// Any bytes must leave the session usable, and how the network cuts them into chunks
// must not change the record.
func FuzzPGSession(f *testing.F) {
	f.Add(bytes.Join([][]byte{msg('P', z("s"), z("select 1")), bind("", "s"), execute(""), sync_}, nil), bytes.Join([][]byte{msg('1'), msg('2'), done("SELECT 1"), idle}, nil), uint8(3))
	f.Add(msg('Q', z("select 1")), append(msg('E', "C", z("1")), idle...), uint8(1))
	f.Fuzz(func(t *testing.T, fromApp, fromDB []byte, size uint8) {
		play := func(n int) Activity {
			rec := &recorder{}
			s := signedIn(rec)
			for p := fromApp; len(p) > 0; p = p[min(n, len(p)):] {
				s.fromApp(p[:min(n, len(p))])
			}
			for p := fromDB; len(p) > 0; p = p[min(n, len(p)):] {
				s.fromDB(p[:min(n, len(p))])
			}
			s.close()
			if rec.open != 0 {
				t.Fatalf("%d still open after close", rec.open)
			}
			return rec.now
		}
		if whole, cut := play(1<<30), play(int(size)+1); !reflect.DeepEqual(whole, cut) {
			t.Errorf("whole %+v\ncut   %+v", whole, cut)
		}
	})
}

// A stand-in server that checks the startup message and answers one query.
func fakePostgres(t *testing.T, startup []byte) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		got := make([]byte, len(startup))
		io.ReadFull(conn, got)
		if !bytes.Equal(got, startup) {
			t.Errorf("startup = %q", got)
		}
		conn.Write(append(bytes.Clone(authOK), idle...))
		query := make([]byte, len(msg('Q', z("select 1"))))
		io.ReadFull(conn, query)
		conn.Write(append(done("SELECT 1"), idle...))
		io.Copy(io.Discard, conn)
	}()
	return l.Addr().String()
}

func TestPostgresProxy(t *testing.T) {
	body := "\x00\x03\x00\x00" + z("user") + z("app") + "\x00"
	startup := append(binary.BigEndian.AppendUint32(nil, uint32(len(body)+4)), body...)
	ca := newCA(t)
	certs, err := newIssuer(ca)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca.CertPEM)
	settings := &tls.Config{RootCAs: roots, ServerName: "db", NextProtos: []string{"postgresql"}}
	ask := func(t *testing.T, conn net.Conn, code uint32, want string) {
		conn.Write(binary.BigEndian.AppendUint32([]byte{0, 0, 0, 8}, code))
		got := make([]byte, 1)
		if io.ReadFull(conn, got); string(got) != want {
			t.Fatalf("answer = %q, want %q", got, want)
		}
	}
	for name, connect := range map[string]func(*testing.T, net.Conn) net.Conn{
		"plain": func(_ *testing.T, c net.Conn) net.Conn { return c },
		"tls after asking": func(t *testing.T, c net.Conn) net.Conn {
			ask(t, c, pgGSS, "N")
			ask(t, c, pgTLS, "S")
			return tls.Client(c, settings)
		},
		"tls from first byte": func(_ *testing.T, c net.Conn) net.Conn { return tls.Client(c, settings) },
	} {
		t.Run(name, func(t *testing.T) {
			rec := &recorder{}
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			go pgProxy{Postgres{"db", fakePostgres(t, startup)}, certs, rec}.serve(l)
			raw, err := net.Dial("tcp", l.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			raw.SetDeadline(time.Now().Add(10 * time.Second))
			conn := connect(t, raw)
			defer conn.Close()
			for _, x := range []struct{ send, want []byte }{
				{startup, append(bytes.Clone(authOK), idle...)},
				{msg('Q', z("select 1")), append(done("SELECT 1"), idle...)},
			} {
				if _, err := conn.Write(x.send); err != nil {
					t.Fatal(err)
				}
				got := make([]byte, len(x.want))
				if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, x.want) {
					t.Fatalf("got %q, %v", got, err)
				}
			}
			a := rec.drain(context.Background(), 0, time.Second)
			if want := []Query{{SQL: "select 1", Rows: 1}}; !reflect.DeepEqual(a.Queries, want) || len(a.Problems) != 0 {
				t.Errorf("activity = %+v", a)
			}
		})
	}
}

func TestLearnFindsBackgroundWork(t *testing.T) {
	rec := &recorder{}
	s := signedIn(rec)
	stop, stopped := make(chan struct{}), make(chan struct{})
	poll := func(n int) {
		s.fromApp(msg('Q', z(fmt.Sprintf("select * from jobs where due < %d", n))))
		s.fromDB(append(done("SELECT 0"), idle...))
	}
	rec.query(Query{SQL: "select settings"})
	go func() {
		defer close(stopped)
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				poll(n)
			}
		}
	}()
	keys := rec.learn(context.Background(), 30*time.Millisecond, 60*time.Millisecond, 60*time.Millisecond)
	if want := []string{"select * from jobs where due < ?"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("learned %q", keys)
	}
	rec.query(Query{SQL: "select real work"})
	a := rec.drain(context.Background(), 30*time.Millisecond, 2*time.Second)
	close(stop)
	<-stopped
	if a.Unsettled {
		t.Error("polling still keeps the app busy")
	}
	var real []string
	for _, q := range a.Queries {
		if !q.Background {
			real = append(real, q.SQL)
		}
	}
	if want := []string{"select settings", "select real work"}; !reflect.DeepEqual(real, want) {
		t.Errorf("not background: %q", real)
	}
}

func TestDrainWaitsForQuiet(t *testing.T) {
	rec := &recorder{}
	rec.begin()
	go func() {
		time.Sleep(60 * time.Millisecond)
		rec.query(Query{SQL: "late"})
		rec.end()
	}()
	start := time.Now()
	a := rec.drain(context.Background(), 40*time.Millisecond, 5*time.Second)
	if len(a.Queries) != 1 || a.Unsettled || time.Since(start) < 100*time.Millisecond {
		t.Errorf("after %s: %+v", time.Since(start), a)
	}
	rec.begin()
	if a := rec.drain(context.Background(), 10*time.Millisecond, 50*time.Millisecond); !a.Unsettled {
		t.Error("a busy app was called settled")
	}
}
