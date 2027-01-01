package trace

import (
	"strings"
	"testing"

	"github.com/JoshFransix/replay-diff/internal/gateway"
)

const confirmation = `From: Shop <shop@example.test>
To: ana@example.test
Subject: =?UTF-8?Q?Bestellung_best=C3=A4tigt?=
Content-Type: multipart/mixed; boundary=outer

--outer
Content-Type: multipart/alternative; boundary=inner

--inner
Content-Type: text/plain; charset=utf-8
Content-Transfer-Encoding: quoted-printable

Open https://shop.test/o?t=3Dlogin-token-=
123456
--inner
Content-Type: text/html; charset=utf-8

<p>Thanks</p>
--inner--
--outer
Content-Type: application/pdf; name=invoice.pdf
Content-Transfer-Encoding: base64
Content-Disposition: attachment; filename=invoice.pdf

/////w==
--outer--
`

func TestMailIsSplitAndScrubbed(t *testing.T) {
	s := NewScrubber(NewKey())
	s.Hide("token", "login-token-123456")
	m := newMail(gateway.Mail{From: "shop@example.test", To: []string{"ana@example.test"}, Data: []byte(confirmation)}, s)
	if m.Error != "" || len(m.Parts) != 3 {
		t.Fatalf("mail = %+v", m)
	}
	if m.Subject != "Bestellung best\u00e4tigt" {
		t.Errorf("subject = %q", m.Subject)
	}
	// The token is broken over two lines in the raw message.
	if got := SameSaved(m.Parts[0].Body.Text); got != "Open https://shop.test/o?t=[saved:token]" {
		t.Errorf("text = %q", got)
	}
	if m.Parts[1].Body.Type != "text/html" || !strings.Contains(m.Parts[1].Body.Text, "Thanks") {
		t.Errorf("html = %+v", m.Parts[1])
	}
	if p := m.Parts[2]; p.Name != "invoice.pdf" || p.Body.Size != 4 || p.Body.Text != "" {
		t.Errorf("attachment = %+v", p)
	}
}

func TestBrokenMailIsKeptWhole(t *testing.T) {
	deep := "Content-Type: multipart/mixed; boundary=b\n\n" + strings.Repeat("--b\nContent-Type: multipart/mixed; boundary=b\n\n", 20)
	for name, data := range map[string]string{
		"no headers": "just text", "bad type": "Content-Type: ;;\n\nx", "cut off": "Content-Type: multipart/mixed; boundary=b\n\n--b\n", "nested": deep,
	} {
		m := newMail(gateway.Mail{From: "a@b.test", Data: []byte(data)}, NewScrubber(NewKey()))
		if m.Error == "" || len(m.Parts) != 1 || m.Parts[0].Body.Text == "" {
			t.Errorf("%s: %+v", name, m)
		}
	}
}
