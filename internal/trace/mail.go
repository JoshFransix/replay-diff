package trace

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"strings"

	"github.com/JoshFransix/replay-diff/internal/gateway"
)

const maxMailDepth = 10

type Mail struct {
	Host    string              `json:"host,omitempty"`
	From    string              `json:"from"`
	To      []string            `json:"to"`
	Subject string              `json:"subject,omitempty"`
	Headers map[string][]string `json:"headers,omitempty"`
	Parts   []MailPart          `json:"parts,omitempty"`
	// Error says why the message could not be split into parts. It is then kept whole.
	Error string `json:"error,omitempty"`
}

// MailPart is a text version or an attachment.
type MailPart struct {
	Name string `json:"name,omitempty"`
	Body Body   `json:"body"`
}

func newMail(m gateway.Mail, s *Scrubber) Mail {
	out := Mail{Host: m.Host, From: s.Text(m.From)}
	for _, to := range m.To {
		out.To = append(out.To, s.Text(to))
	}
	message, err := mail.ReadMessage(bytes.NewReader(m.Data))
	if err != nil {
		return out.whole(m.Data, err, s)
	}
	words := mime.WordDecoder{}
	headers := http.Header{}
	for name, values := range message.Header {
		for _, v := range values {
			if decoded, err := words.DecodeHeader(v); err == nil {
				v = decoded
			}
			headers.Add(name, v)
		}
	}
	out.Subject = s.Text(headers.Get("Subject"))
	out.Headers = s.Headers(headers)
	if out.Parts, err = mailParts(message.Header.Get, message.Body, s, 0); err != nil {
		return out.whole(m.Data, err, s)
	}
	return out
}

func (m Mail) whole(data []byte, err error, s *Scrubber) Mail {
	m.Error = err.Error()
	m.Parts = []MailPart{{Body: NewBody(data, "message/rfc822", s)}}
	return m
}

func mailParts(header func(string) string, body io.Reader, s *Scrubber, depth int) ([]MailPart, error) {
	contentType := header("Content-Type")
	if contentType == "" {
		contentType = "text/plain"
	}
	media, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(media, "multipart/") {
		if depth == maxMailDepth {
			return nil, errors.New("too many nested parts")
		}
		var out []MailPart
		for r := multipart.NewReader(body, params["boundary"]); ; {
			p, err := r.NextRawPart()
			if errors.Is(err, io.EOF) {
				if len(out) == 0 {
					return nil, errors.New("a multipart message without parts")
				}
				return out, nil
			}
			if err != nil {
				return nil, err
			}
			inner, err := mailParts(p.Header.Get, p, s, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, inner...)
		}
	}
	switch strings.ToLower(strings.TrimSpace(header("Content-Transfer-Encoding"))) {
	case "base64":
		body = base64.NewDecoder(base64.StdEncoding, body)
	case "quoted-printable":
		body = quotedprintable.NewReader(body)
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	name := params["name"]
	if _, p, err := mime.ParseMediaType(header("Content-Disposition")); err == nil && p["filename"] != "" {
		name = p["filename"]
	}
	return []MailPart{{Name: s.Text(name), Body: NewBody(raw, contentType, s)}}, nil
}
