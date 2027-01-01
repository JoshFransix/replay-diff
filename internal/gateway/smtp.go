package gateway

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/textproto"
	"slices"
	"strings"
	"time"
)

const (
	maxMail         = 25 << 20
	smtpIdle        = 5 * time.Minute
	smtpsPort       = 465
	defaultMailName = "mail"
)

// Mail is one accepted message. Nothing is ever delivered.
type Mail struct {
	// Host is the name the app most likely connected to. SMTP does not tell, so this
	// is the last name it looked up.
	Host string   `json:"host,omitempty"`
	From string   `json:"from"`
	To   []string `json:"to"`
	Data []byte   `json:"data"`
}

// MailPorts returns the ports to take mail on. The usual ones are always open, so an app
// needs no config for its mail to be seen. A stub on one of them wins.
func MailPorts(http map[int]string, extra []int) []int {
	ports := map[int]bool{}
	for _, p := range []int{25, smtpsPort, 587, 1025, 2525} {
		if _, taken := http[p]; !taken {
			ports[p] = true
		}
	}
	for _, p := range extra {
		ports[p] = true
	}
	return slices.Sorted(maps.Keys(ports))
}

type smtpServer struct {
	certs *issuer
	rec   *recorder
	// secure means the connection starts with TLS, as on port 465.
	secure bool
}

func (s smtpServer) serve(l net.Listener) error {
	for {
		conn, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		if err != nil {
			return err
		}
		go s.handle(conn)
	}
}

type smtpSession struct {
	server smtpServer
	conn   net.Conn
	text   *textproto.Conn
	secure bool
	mail   *Mail
	host   string
}

func (s smtpServer) handle(raw net.Conn) {
	defer raw.Close()
	c := &smtpSession{server: s, host: s.rec.lastLookup()}
	defer c.reset()
	c.use(raw)
	if s.secure && !c.startTLS() {
		return
	}
	if c.say(220, "replay-diff ready") != nil {
		return
	}
	for {
		raw.SetDeadline(time.Now().Add(smtpIdle))
		line, err := c.text.ReadLine()
		if err != nil || !c.command(line) {
			return
		}
	}
}

func (c *smtpSession) use(conn net.Conn) { c.conn, c.text = conn, textproto.NewConn(conn) }

func (c *smtpSession) say(code int, lines ...string) error {
	for i, l := range lines {
		mark := "-"
		if i == len(lines)-1 {
			mark = " "
		}
		if err := c.text.Writer.PrintfLine("%d%s%s", code, mark, l); err != nil {
			return err
		}
	}
	return nil
}

func (c *smtpSession) startTLS() bool {
	t := tls.Server(c.conn, &tls.Config{GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
		for _, name := range []string{h.ServerName, c.host} {
			if name != "" {
				return c.server.certs.certificate(name)
			}
		}
		return c.server.certs.certificate(defaultMailName)
	}})
	ctx, cancel := context.WithTimeout(context.Background(), handshakeTimeout)
	defer cancel()
	if err := t.HandshakeContext(ctx); err != nil {
		if !errors.Is(err, io.EOF) {
			c.server.rec.problem("a secure mail connection failed: " + err.Error())
		}
		return false
	}
	// A new reader, so nothing sent before the handshake is taken for a command.
	c.use(t)
	c.secure = true
	return true
}

// begin and reset keep the step open while a message is under way.
func (c *smtpSession) begin(from string) {
	c.reset()
	c.mail = &Mail{Host: c.host, From: from}
	c.server.rec.begin()
}

func (c *smtpSession) reset() {
	if c.mail != nil {
		c.mail = nil
		c.server.rec.end()
	}
}

// command handles one line and returns false when the connection is over.
func (c *smtpSession) command(line string) bool {
	verb, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
	var err error
	switch strings.ToUpper(verb) {
	case "HELO":
		c.reset()
		err = c.say(250, "replay-diff")
	case "EHLO":
		c.reset()
		features := []string{"replay-diff", "PIPELINING", "8BITMIME", "SMTPUTF8", fmt.Sprintf("SIZE %d", maxMail), "AUTH PLAIN LOGIN"}
		if !c.secure {
			features = append(features, "STARTTLS")
		}
		err = c.say(250, features...)
	case "STARTTLS":
		if c.secure {
			err = c.say(503, "already secure")
			break
		}
		c.reset()
		return c.say(220, "go ahead") == nil && c.startTLS()
	case "AUTH":
		err = c.auth(rest)
	case "MAIL":
		address, ok := path(rest, "FROM:")
		if !ok {
			err = c.say(501, "expected MAIL FROM:<address>")
			break
		}
		c.begin(address)
		err = c.say(250, "ok")
	case "RCPT":
		address, ok := path(rest, "TO:")
		switch {
		case c.mail == nil:
			err = c.say(503, "send MAIL first")
		case !ok || address == "":
			err = c.say(501, "expected RCPT TO:<address>")
		default:
			c.mail.To = append(c.mail.To, address)
			err = c.say(250, "ok")
		}
	case "DATA":
		if c.mail == nil || len(c.mail.To) == 0 {
			err = c.say(503, "send MAIL and RCPT first")
			break
		}
		err = c.data()
	case "RSET":
		c.reset()
		err = c.say(250, "ok")
	case "NOOP":
		err = c.say(250, "ok")
	case "VRFY":
		err = c.say(252, "cannot check")
	case "QUIT":
		c.say(221, "bye")
		return false
	default:
		err = c.say(502, "unknown command")
	}
	return err == nil
}

// auth accepts any login. The app's real credentials have no place in the record.
func (c *smtpSession) auth(rest string) error {
	mechanism, initial, _ := strings.Cut(rest, " ")
	var prompts []string
	switch strings.ToUpper(mechanism) {
	case "PLAIN":
		if initial == "" {
			prompts = []string{""}
		}
	case "LOGIN":
		prompts = []string{"Username:", "Password:"}
		if initial != "" {
			prompts = prompts[1:]
		}
	default:
		return c.say(504, "use PLAIN or LOGIN")
	}
	for _, p := range prompts {
		if err := c.say(334, base64.StdEncoding.EncodeToString([]byte(p))); err != nil {
			return err
		}
		if line, err := c.text.ReadLine(); err != nil {
			return err
		} else if line == "*" {
			return c.say(501, "login cancelled")
		}
	}
	return c.say(235, "ok")
}

func (c *smtpSession) data() error {
	if err := c.say(354, "end with a single dot"); err != nil {
		return err
	}
	body := c.text.DotReader()
	data, err := io.ReadAll(io.LimitReader(body, maxMail+1))
	if err != nil {
		return err
	}
	if len(data) > maxMail {
		if _, err := io.Copy(io.Discard, body); err != nil {
			return err
		}
		c.server.rec.problem(fmt.Sprintf("a mail larger than %d MB was refused", maxMail>>20))
		c.reset()
		return c.say(552, "too large")
	}
	c.mail.Data = data
	// Recorded before the answer, as with outbound calls.
	c.server.rec.mail(*c.mail)
	c.reset()
	return c.say(250, "ok")
}

// path reads "FROM:<a@b.test> SIZE=10". The brackets are required by the standard, but
// not everyone sends them.
func path(s, prefix string) (string, bool) {
	s = strings.TrimSpace(s)
	if len(s) < len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
		return "", false
	}
	s = strings.TrimSpace(s[len(prefix):])
	if inside, ok := strings.CutPrefix(s, "<"); ok {
		address, _, closed := strings.Cut(inside, ">")
		return address, closed
	}
	address, _, _ := strings.Cut(s, " ")
	return address, address != ""
}
