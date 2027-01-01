package gateway

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Stub answers outbound calls that match it.
type Stub struct {
	Method  string            `json:"method"`
	Scheme  string            `json:"scheme"`
	Host    string            `json:"host"`
	Port    int               `json:"port"`
	Path    string            `json:"path"`
	Query   string            `json:"query,omitempty"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    []byte            `json:"body,omitempty"`
}

// ParseMatch reads "POST https://api.example.com/v1/charges". A path part that is
// only * matches any one part. The query is compared only when the match has one.
func ParseMatch(s string) (Stub, error) {
	bad := func(why string) (Stub, error) {
		return Stub{}, fmt.Errorf("match %q %s", s, why)
	}
	method, address, ok := strings.Cut(strings.TrimSpace(s), " ")
	u, err := url.Parse(strings.TrimSpace(address))
	if !ok || err != nil || method != strings.ToUpper(method) || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return bad("must look like POST https://api.example.com/path")
	}
	if u.User != nil || u.Fragment != "" {
		return bad("must not hold a login or a #fragment")
	}
	out := Stub{Method: method, Scheme: u.Scheme, Host: strings.ToLower(u.Hostname()), Port: defaultPort(u.Scheme), Path: rootPath(u.EscapedPath()), Query: u.RawQuery}
	if u.Port() != "" {
		if out.Port, err = strconv.Atoi(u.Port()); err != nil || out.Port < 1 || out.Port > 65535 {
			return bad("has a port that is not valid")
		}
	}
	return out, nil
}

func (s Stub) matches(c Call) bool {
	u, err := url.Parse(c.URL)
	if err != nil || s.Method != c.Method || s.Scheme != u.Scheme || s.Host != u.Hostname() {
		return false
	}
	port := defaultPort(u.Scheme)
	if u.Port() != "" {
		port, _ = strconv.Atoi(u.Port())
	}
	if port != s.Port || (s.Query != "" && !sameQuery(s.Query, u.RawQuery)) {
		return false
	}
	want, got := strings.Split(s.Path, "/"), strings.Split(rootPath(u.EscapedPath()), "/")
	if len(want) != len(got) {
		return false
	}
	for i := range want {
		if want[i] != "*" && want[i] != got[i] {
			return false
		}
	}
	return true
}

func sameQuery(a, b string) bool {
	x, errX := url.ParseQuery(a)
	y, errY := url.ParseQuery(b)
	return errX == nil && errY == nil && x.Encode() == y.Encode()
}

func rootPath(p string) string {
	if p == "" {
		return "/"
	}
	return p
}

func defaultPort(scheme string) int {
	if scheme == "https" {
		return 443
	}
	return 80
}

// Ports returns what the gateway must listen on, as port to scheme. Apps often call
// other services on ports such as 3000, and the stubs are the only place we learn that.
func Ports(stubs []Stub) (map[int]string, error) {
	ports := map[int]string{80: "http", 443: "https"}
	for _, s := range stubs {
		switch s.Port {
		case dnsPort, EntryPort, ControlPort:
			return nil, fmt.Errorf("outbound port %d is used by the gateway itself", s.Port)
		}
		if other, ok := ports[s.Port]; ok && other != s.Scheme {
			return nil, fmt.Errorf("outbound port %d cannot be both %s and %s", s.Port, other, s.Scheme)
		}
		ports[s.Port] = s.Scheme
	}
	return ports, nil
}

func (s Stub) write(w http.ResponseWriter) {
	for k, v := range s.Headers {
		w.Header().Set(k, v)
	}
	w.WriteHeader(s.Status)
	w.Write(s.Body)
}
