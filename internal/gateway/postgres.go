package gateway

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

const (
	PostgresPort = 5432

	pgCancel     = 80877102
	pgTLS        = 80877103
	pgGSS        = 80877104
	maxPGStartup = 10000

	tlsHandshake = 0x16
)

// Postgres says where the real database is and by which name the app knows it.
type Postgres struct {
	Name     string `json:"name"`
	Upstream string `json:"upstream"`
}

type pgProxy struct {
	Postgres
	certs *issuer
	rec   *recorder
}

func (p pgProxy) serve(l net.Listener) error {
	for {
		conn, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		if err != nil {
			return err
		}
		go p.handle(conn)
	}
}

// peekConn lets us look at the first byte without taking it from the stream.
type peekConn struct {
	net.Conn
	r *bufio.Reader
}

func (c peekConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func (p pgProxy) handle(raw net.Conn) {
	defer raw.Close()
	raw.SetDeadline(time.Now().Add(handshakeTimeout))
	plain := peekConn{raw, bufio.NewReader(raw)}
	var app net.Conn = plain
	first, err := plain.r.Peek(1)
	if err != nil {
		return
	}
	if first[0] == tlsHandshake {
		if app = p.secure(app); app == nil {
			return
		}
	}
	for {
		head := make([]byte, 8)
		if _, err := io.ReadFull(app, head); err != nil {
			return
		}
		size, code := binary.BigEndian.Uint32(head), binary.BigEndian.Uint32(head[4:])
		if size < 8 || size > maxPGStartup {
			p.rec.problem("something that is not PostgreSQL connected to the database port")
			return
		}
		rest := make([]byte, size-8)
		if _, err := io.ReadFull(app, rest); err != nil {
			return
		}
		switch code {
		case pgTLS:
			// Always yes. Some drivers refuse to go on without it, and for the others
			// it makes no difference.
			if _, err := app.Write([]byte("S")); err != nil {
				return
			}
			if app = p.secure(app); app == nil {
				return
			}
		case pgGSS:
			if _, err := app.Write([]byte("N")); err != nil {
				return
			}
		case pgCancel:
			p.cancel(append(head, rest...))
			return
		default:
			raw.SetDeadline(time.Time{})
			p.relay(app, append(head, rest...))
			return
		}
	}
}

func (p pgProxy) secure(conn net.Conn) net.Conn {
	t := tls.Server(conn, &tls.Config{
		NextProtos: []string{"postgresql"},
		GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if h.ServerName == "" {
				return p.certs.certificate(p.Name)
			}
			return p.certs.certificate(h.ServerName)
		},
	})
	if err := t.HandshakeContext(context.Background()); err != nil {
		p.rec.problem("a secure PostgreSQL connection failed: " + err.Error())
		return nil
	}
	return t
}

// cancel returns once the server has closed the connection, which is how the app
// knows that the request was handled.
func (p pgProxy) cancel(request []byte) {
	db, err := net.DialTimeout("tcp", p.Upstream, appDialTime)
	if err != nil {
		return
	}
	defer db.Close()
	db.SetDeadline(time.Now().Add(handshakeTimeout))
	if _, err := db.Write(request); err == nil {
		io.Copy(io.Discard, db)
	}
}

func (p pgProxy) relay(app net.Conn, startup []byte) {
	db, err := net.DialTimeout("tcp", p.Upstream, appDialTime)
	if err != nil {
		p.rec.problem("the gateway could not reach PostgreSQL: " + err.Error())
		return
	}
	defer db.Close()
	s := newPGSession(p.rec)
	defer s.close()
	if _, err := db.Write(startup); err != nil {
		return
	}
	var wg sync.WaitGroup
	wg.Go(func() { copyWith(db, app, s.fromApp) })
	wg.Go(func() { copyWith(app, db, s.fromDB) })
	wg.Wait()
}

// copyWith shows each chunk to see before passing it on, so a query is in the record
// before the app can act on its result.
func copyWith(to, from net.Conn, see func([]byte)) {
	defer to.Close()
	defer from.Close()
	buf := make([]byte, 32<<10)
	for {
		n, err := from.Read(buf)
		if n > 0 {
			see(buf[:n])
			if _, err := to.Write(buf[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}
