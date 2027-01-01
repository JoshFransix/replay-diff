package gateway

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/smtp"
	"reflect"
	"strings"
	"testing"
	"time"
)

func startSMTP(t *testing.T, secure bool) (addr string, trust *tls.Config, rec *recorder) {
	t.Helper()
	ca := newCA(t)
	certs, err := newIssuer(ca)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	rec = &recorder{}
	go smtpServer{certs, rec, secure}.serve(l)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca.CertPEM)
	return l.Addr().String(), &tls.Config{RootCAs: roots, ServerName: "smtp.example.test"}, rec
}

func TestSMTP(t *testing.T) {
	for name, secure := range map[string]bool{"starttls": false, "tls from the start": true} {
		t.Run(name, func(t *testing.T) {
			addr, trust, rec := startSMTP(t, secure)
			rec.lookup("smtp.example.test")
			conn, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			conn.SetDeadline(time.Now().Add(10 * time.Second))
			if secure {
				conn = tls.Client(conn, trust)
			}
			c, err := smtp.NewClient(conn, "smtp.example.test")
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			if !secure {
				must(c.StartTLS(trust))
			}
			must(c.Auth(smtp.PlainAuth("", "user", "secret-password", "smtp.example.test")))
			for range 2 {
				must(c.Mail("shop@example.test"))
				must(c.Rcpt("ana@example.test"))
				must(c.Rcpt("log@example.test"))
				w, err := c.Data()
				must(err)
				_, err = w.Write([]byte("Subject: Hi\r\n\r\nline\r\n.dot\r\n"))
				must(err)
				must(w.Close())
			}
			must(c.Mail("half@example.test"))
			if rec.open != 1 {
				t.Errorf("open = %d while a message is under way", rec.open)
			}
			must(c.Reset())
			must(c.Quit())

			a := rec.drain(context.Background(), 0, time.Second)
			want := Mail{Host: "smtp.example.test", From: "shop@example.test", To: []string{"ana@example.test", "log@example.test"}, Data: []byte("Subject: Hi\n\nline\n.dot\n")}
			if len(a.Mails) != 2 || !reflect.DeepEqual(a.Mails[0], want) || len(a.Problems) != 0 || a.Unsettled {
				t.Errorf("activity = %+v", a)
			}
		})
	}
}

func TestSMTPRefusesBadOrder(t *testing.T) {
	addr, _, rec := startSMTP(t, false)
	c, err := smtp.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Rcpt("a@example.test"); err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("RCPT before MAIL = %v", err)
	}
	if err := c.Mail("a@example.test"); err != nil {
		t.Error(err)
	}
	if _, err := c.Data(); err == nil {
		t.Error("DATA without a recipient was accepted")
	}
	c.Close()
	if a := rec.drain(context.Background(), 0, 2*time.Second); len(a.Mails) != 0 || a.Unsettled {
		t.Errorf("activity after a dropped connection = %+v", a)
	}
}

func TestPath(t *testing.T) {
	for in, want := range map[string]string{"FROM:<a@b.test> SIZE=10": "a@b.test", "from: <a@b.test>": "a@b.test", "FROM:a@b.test": "a@b.test", "FROM:<>": ""} {
		if got, ok := path(in, "FROM:"); !ok || got != want {
			t.Errorf("%q = %q, %t", in, got, ok)
		}
	}
	for _, in := range []string{"", "TO:<a>", "FROM:", "FROM:<a"} {
		if got, ok := path(in, "FROM:"); ok {
			t.Errorf("%q was accepted as %q", in, got)
		}
	}
}

func TestMailPorts(t *testing.T) {
	got := MailPorts(map[int]string{80: "http", 2525: "http"}, []int{3025})
	if want := []int{25, 465, 587, 1025, 3025}; !reflect.DeepEqual(got, want) {
		t.Errorf("ports = %v", got)
	}
}
