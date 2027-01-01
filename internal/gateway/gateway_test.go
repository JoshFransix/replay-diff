package gateway

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func match(t *testing.T, s string) Stub {
	t.Helper()
	out, err := ParseMatch(s)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestStubMatches(t *testing.T) {
	for _, c := range []struct {
		match, method, url string
		want               bool
	}{
		{"POST https://api.test/v1/charges", "POST", "https://api.test/v1/charges", true},
		{"POST https://api.test/v1/charges", "POST", "https://api.test/v1/charges?a=1", true},
		{"POST https://api.test/v1/charges", "GET", "https://api.test/v1/charges", false},
		{"POST https://api.test/v1/charges", "POST", "http://api.test/v1/charges", false},
		{"POST https://api.test/v1/charges", "POST", "https://api.test/v1/charges/1", false},
		{"GET https://api.test/v1/*/lines", "GET", "https://api.test/v1/ch_1/lines", true},
		{"GET https://api.test/v1/*", "GET", "https://api.test/v1/a/b", false},
		{"GET https://api.test/a?x=1&y=2", "GET", "https://api.test/a?y=2&x=1", true},
		{"GET https://api.test/a?x=1", "GET", "https://api.test/a?x=2", false},
		{"GET http://payments:3000/a", "GET", "http://payments:3000/a", true},
		{"GET http://payments:3000/a", "GET", "http://payments/a", false},
		{"GET https://API.test", "GET", "https://api.test/", true},
	} {
		if got := match(t, c.match).matches(Call{Method: c.method, URL: c.url}); got != c.want {
			t.Errorf("%q against %s %s = %t", c.match, c.method, c.url, got)
		}
	}
	for _, s := range []string{"", "https://api.test", "get https://api.test", "GET ftp://api.test", "GET /path", "GET https://u:p@api.test/", "GET https://api.test:99999/"} {
		if _, err := ParseMatch(s); err == nil {
			t.Errorf("%q was accepted", s)
		}
	}
}

func TestPorts(t *testing.T) {
	ports, err := Ports([]Stub{match(t, "GET http://payments:3000/")})
	if err != nil || ports[3000] != "http" || ports[443] != "https" {
		t.Errorf("ports = %v, %v", ports, err)
	}
	for _, s := range []string{"GET http://a:443/", "GET http://a:7002/", "GET http://a:53/"} {
		if _, err := Ports([]Stub{match(t, s)}); err == nil {
			t.Errorf("%q was accepted", s)
		}
	}
}

func query(t *testing.T, kind dnsmessage.Type) []byte {
	t.Helper()
	m := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: 7, RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName("API.Example.test."), Type: kind, Class: dnsmessage.ClassINET}},
	}
	raw, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestAnswer(t *testing.T) {
	self := netip.MustParseAddr("172.20.0.2")
	for kind, want := range map[dnsmessage.Type]struct {
		answers int
		name    string
	}{
		dnsmessage.TypeA:    {1, "api.example.test"},
		dnsmessage.TypeAAAA: {0, "api.example.test"},
		dnsmessage.TypeMX:   {0, ""},
	} {
		raw, name := answer(query(t, kind), self)
		var m dnsmessage.Message
		if err := m.Unpack(raw); err != nil {
			t.Fatal(err)
		}
		if !m.Response || m.ID != 7 || m.RCode != dnsmessage.RCodeSuccess || len(m.Answers) != want.answers || name != want.name {
			t.Errorf("%v: %+v, name %q", kind, m, name)
		}
		if want.answers == 1 && m.Answers[0].Body.(*dnsmessage.AResource).A != self.As4() {
			t.Errorf("address = %v", m.Answers[0].Body)
		}
		if again, _ := answer(raw, self); again != nil {
			t.Error("a response was answered")
		}
	}
	if raw, _ := answer([]byte("junk"), self); raw != nil {
		t.Error("junk was answered")
	}
}

func FuzzAnswer(f *testing.F) {
	f.Add([]byte("junk"))
	f.Fuzz(func(_ *testing.T, raw []byte) { answer(raw, netip.MustParseAddr("10.0.0.1")) })
}

func TestServeDNS(t *testing.T) {
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	done := make(chan error, 1)
	go func() { done <- serveDNS(conn, rec) }()
	r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "udp4", conn.LocalAddr().String())
	}}
	addrs, err := r.LookupHost(context.Background(), "api.example.test.")
	if err != nil || len(addrs) != 1 || addrs[0] != "127.0.0.1" {
		t.Errorf("addrs = %v, %v", addrs, err)
	}
	if got := rec.drain(context.Background(), 0, 0).Lookups; len(got) != 1 || got[0] != "api.example.test" {
		t.Errorf("lookups = %v", got)
	}
	conn.Close()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// secure starts an HTTPS listener and returns a client that reaches it for any host.
func secure(t *testing.T, ca CA, trust bool, stubs ...Stub) (*http.Client, *recorder) {
	t.Helper()
	certs, err := newIssuer(ca)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- outbound{"https", stubs, rec}.serve(ctx, newTLSListener(l, certs, rec)) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	roots := x509.NewCertPool()
	if trust {
		roots.AppendCertsFromPEM(ca.CertPEM)
	}
	return &http.Client{Transport: &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{RootCAs: roots},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, l.Addr().String())
		},
	}}, rec
}

func newCA(t *testing.T) CA {
	t.Helper()
	ca, err := NewCA()
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func TestOutboundHTTPS(t *testing.T) {
	stub := match(t, "POST https://api.test/v1/charges")
	stub.Status, stub.Body, stub.Headers = 201, []byte(`{"id":"ch_1"}`), map[string]string{"Content-Type": "application/json"}
	client, rec := secure(t, newCA(t), true, stub)

	res, err := client.Post("https://api.test/v1/charges", "application/json", strings.NewReader(`{"amount":100}`))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 201 || string(body) != `{"id":"ch_1"}` || res.ProtoMajor != 2 {
		t.Errorf("got %d %s over HTTP/%d", res.StatusCode, body, res.ProtoMajor)
	}
	res, err = client.Get("https://other.test/a?b=c")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadGateway {
		t.Errorf("status without a stub = %d", res.StatusCode)
	}

	calls := rec.drain(context.Background(), 0, 0).Calls
	if len(calls) != 2 {
		t.Fatalf("calls = %+v", calls)
	}
	if c := calls[0]; c.URL != "https://api.test/v1/charges" || string(c.Body) != `{"amount":100}` || !c.Stubbed || c.Status != 201 {
		t.Errorf("first call = %+v", c)
	}
	if c := calls[1]; c.URL != "https://other.test/a?b=c" || c.Stubbed || c.Status != 502 {
		t.Errorf("second call = %+v", c)
	}
	if left := rec.drain(context.Background(), 0, 0); len(left.Calls) != 0 {
		t.Errorf("drain did not clear: %+v", left)
	}
}

func TestRefusedCertificateIsRecorded(t *testing.T) {
	client, rec := secure(t, newCA(t), false)
	if _, err := client.Get("https://pinned.test/"); err == nil {
		t.Fatal("the client accepted an unknown CA")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if calls := rec.drain(context.Background(), 0, 0).Calls; len(calls) > 0 {
			if calls[0].URL != "https://pinned.test" || calls[0].Error == "" {
				t.Errorf("call = %+v", calls[0])
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("nothing was recorded")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestForwardKeepsTheHostHeader(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.Host) }))
	defer app.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go forward(l, app.Listener.Addr().String())
	req, _ := http.NewRequest(http.MethodGet, "http://"+l.Addr().String(), nil)
	req.Host = "localhost:8080"
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if body, _ := io.ReadAll(res.Body); string(body) != "localhost:8080" {
		t.Errorf("host = %q", body)
	}
}

func TestControlNeedsTheToken(t *testing.T) {
	rec := &recorder{}
	rec.lookup("api.test")
	srv := httptest.NewServer(controlHandler("right", rec))
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	if _, err := (Client{Addr: addr, Token: "wrong"}).Drain(context.Background()); err == nil {
		t.Error("the wrong token was accepted")
	}
	good := Client{Addr: addr, Token: "right"}
	if err := good.Ready(context.Background()); err != nil {
		t.Error(err)
	}
	if a, err := good.Drain(context.Background()); err != nil || len(a.Lookups) != 1 {
		t.Errorf("activity = %+v, %v", a, err)
	}
}

func TestTrustStoreOpensInJava(t *testing.T) {
	ca := newCA(t)
	store, err := ca.TrustStore()
	if err != nil {
		t.Fatal(err)
	}
	keytool, err := exec.LookPath("keytool")
	if err != nil {
		t.Skip("keytool is not installed")
	}
	path := filepath.Join(t.TempDir(), "store.jks")
	if err := os.WriteFile(path, store, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(keytool, "-list", "-storetype", "JKS", "-keystore", path, "-storepass", TrustStorePassword).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "trustedCertEntry") {
		t.Errorf("keytool: %v\n%s", err, out)
	}
}
