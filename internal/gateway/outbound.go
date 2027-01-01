package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	maxCallBody      = 10 << 20
	handshakeTimeout = 10 * time.Second
)

// outbound plays the part of every host the app calls.
type outbound struct {
	scheme string
	stubs  []Stub
	rec    *recorder
}

func (o outbound) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c := Call{Method: r.Method, URL: o.scheme + "://" + o.host(r.Host) + r.URL.RequestURI(), Headers: r.Header}
	if !o.rec.isBackground(CallKey(c.Method, c.URL)) {
		o.rec.begin()
		defer o.rec.end()
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxCallBody+1))
	switch {
	case err != nil:
		c.Error = "the request body was cut off: " + err.Error()
	case len(body) > maxCallBody:
		c.Error = fmt.Sprintf("the request body is larger than %d MB", maxCallBody>>20)
	default:
		c.Body = body
		for _, s := range o.stubs {
			if s.matches(c) {
				c.Status, c.Stubbed = s.Status, true
				// Recorded before the answer goes out. The app may finish its own
				// request, and the step with it, as soon as it has the answer.
				o.rec.call(c)
				s.write(w)
				return
			}
		}
	}
	c.Status = http.StatusBadGateway
	o.rec.call(c)
	http.Error(w, "replay-diff: no stub for "+c.Method+" "+c.URL, c.Status)
}

func (o outbound) host(h string) string {
	return strings.ToLower(strings.TrimSuffix(h, fmt.Sprintf(":%d", defaultPort(o.scheme))))
}

func (o outbound) serve(ctx context.Context, l net.Listener) error {
	srv := &http.Server{Handler: o, ReadHeaderTimeout: 30 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// tlsListener does the handshake itself. http.Server would only log a failed one, and
// an app that refuses our certificate has to show up in the report.
type tlsListener struct {
	net.Listener
	config *tls.Config
	rec    *recorder
	ready  chan net.Conn
	failed chan error
	closed chan struct{}
	once   sync.Once
}

func newTLSListener(l net.Listener, certs *issuer, rec *recorder) *tlsListener {
	t := &tlsListener{
		Listener: l,
		rec:      rec,
		ready:    make(chan net.Conn),
		failed:   make(chan error, 1),
		closed:   make(chan struct{}),
		config: &tls.Config{
			NextProtos:     []string{"h2", "http/1.1"},
			GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) { return certs.certificate(h.ServerName) },
		},
	}
	go t.accept()
	return t
}

func (t *tlsListener) accept() {
	for {
		conn, err := t.Listener.Accept()
		if err != nil {
			t.failed <- err
			return
		}
		go t.handshake(conn)
	}
}

func (t *tlsListener) handshake(raw net.Conn) {
	conn := tls.Server(raw, t.config)
	ctx, cancel := context.WithTimeout(context.Background(), handshakeTimeout)
	defer cancel()
	err := conn.HandshakeContext(ctx)
	if err == nil {
		select {
		case t.ready <- conn:
		case <-t.closed:
			conn.Close()
		}
		return
	}
	conn.Close()
	host := conn.ConnectionState().ServerName
	if host == "" && errors.Is(err, io.EOF) {
		return // a port check, nothing was asked for
	}
	if host == "" {
		host = "unknown"
	}
	t.rec.call(Call{URL: "https://" + host, Error: "the secure connection failed: " + err.Error()})
}

func (t *tlsListener) Accept() (net.Conn, error) {
	select {
	case c := <-t.ready:
		return c, nil
	case err := <-t.failed:
		t.failed <- err
		return nil, err
	case <-t.closed:
		return nil, net.ErrClosed
	}
}

func (t *tlsListener) Close() error {
	t.once.Do(func() { close(t.closed) })
	return t.Listener.Close()
}
