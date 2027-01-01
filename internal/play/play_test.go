package play

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JoshFransix/replay-diff/internal/gateway"
	"github.com/JoshFransix/replay-diff/internal/trace"
)

const orders = `
name: customer places an order
steps:
  - request: POST /api/login
    json: { email: "ana@example.test", password: "secret" }
    save: { token: $.token }
  - request: POST /api/orders
    headers: { Authorization: "Bearer {{token}}" }
    json: { product_id: 1, quantity: 2 }
    save: { order_id: "$.data[0].id" }
  - request: GET /api/orders/{{order_id}}?for={{token}}
  - request: POST /api/refunds
    json: { order: "{{order_id}}", note: "order {{order_id}}" }
`

type silent struct{}

func (silent) Drain(context.Context) (gateway.Activity, error) { return gateway.Activity{}, nil }

type scripted []gateway.Activity

func (s *scripted) Drain(context.Context) (gateway.Activity, error) {
	next := (*s)[0]
	*s = (*s)[1:]
	return next, nil
}

func TestPlayAssignsCallsToSteps(t *testing.T) {
	const token = "saved-in-step-two"
	target := serve(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintf(w, `{"token":%q}`, token) })
	call := func(url string) gateway.Activity {
		return gateway.Activity{Calls: []gateway.Call{{Method: "GET", URL: url}}}
	}
	rec := &scripted{call("https://a.test/start"), call("https://a.test/one"), call("https://a.test/two?t=" + token)}
	s := parse(t, "name: x\nsteps:\n  - request: GET /1\n  - request: GET /2\n    save: { token: $.token }")
	got, err := Play(context.Background(), s, target, rec, 10*time.Second, trace.NewKey())
	if err != nil {
		t.Fatal(err)
	}
	if u := got.Startup.Outside.Calls[0].URL; u != "https://a.test/start" {
		t.Errorf("startup call = %s", u)
	}
	if u := got.Steps[0].Outside.Calls[0].URL; u != "https://a.test/one" {
		t.Errorf("first step call = %s", u)
	}
	if u := trace.SameSaved(got.Steps[1].Outside.Calls[0].URL); u != "https://a.test/two?t=[saved:token]" {
		t.Errorf("second step call = %s", u)
	}
}

func parse(t *testing.T, text string) Scenario {
	t.Helper()
	s, err := Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return *s
}

func serve(t *testing.T, h http.HandlerFunc) Target {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return Target{Addr: srv.Listener.Addr().String(), Port: 8080}
}

func TestPlayCarriesSavedValuesAndHidesThem(t *testing.T) {
	const token = "tok en/0123456789"
	var refund string
	target := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Host != "localhost:8080" {
			t.Errorf("host = %q", r.Host)
		}
		switch r.URL.Path {
		case "/api/login":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "cookie-value"})
			fmt.Fprintf(w, `{"token":%q}`, token)
		case "/api/orders":
			if r.Header.Get("Authorization") != "Bearer "+token {
				t.Errorf("authorization = %q", r.Header.Get("Authorization"))
			}
			if c, err := r.Cookie("session"); err != nil || c.Value != "cookie-value" {
				t.Errorf("cookie = %v, %v", c, err)
			}
			fmt.Fprint(w, `{"data":[{"id":7}]}`)
		case "/api/orders/7":
			if r.URL.Query().Get("for") != token {
				t.Errorf("query = %q", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"id":7}`)
		case "/api/refunds":
			b, _ := io.ReadAll(r.Body)
			refund = string(b)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})

	played, err := Play(context.Background(), parse(t, orders), target, silent{}, 10*time.Second, trace.NewKey())
	if err != nil {
		t.Fatal(err)
	}
	steps := played.Steps
	if want := `{"note":"order 7","order":7}`; refund != want {
		t.Errorf("refund body = %s, want %s", refund, want)
	}
	for _, s := range steps {
		if s.Error != "" || s.Skipped != "" || s.Response == nil {
			t.Errorf("step %d: %+v", s.Index, s)
		}
	}
	raw, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"0123456789", "cookie-value"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("%q reached the trace: %s", secret, raw)
		}
	}
	if steps[2].Name != "GET /api/orders/{{order_id}}?for={{token}}" {
		t.Errorf("name = %q", steps[2].Name)
	}
}

func TestPlaySkipsStepsThatNeedAMissingValue(t *testing.T) {
	target := serve(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	played, err := Play(context.Background(), parse(t, orders), target, silent{}, 10*time.Second, trace.NewKey())
	if err != nil {
		t.Fatal(err)
	}
	steps := played.Steps
	if steps[0].Response.Status != 500 || steps[0].Skipped != "" {
		t.Errorf("first step = %+v", steps[0])
	}
	if !strings.Contains(steps[1].Skipped, "could not save token") || steps[1].Response != nil {
		t.Errorf("second step = %+v", steps[1])
	}
}

func TestPlayRecordsACrash(t *testing.T) {
	target := serve(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	played, err := Play(context.Background(), parse(t, "name: x\nsteps:\n  - request: GET /"), target, silent{}, 10*time.Second, trace.NewKey())
	if err != nil {
		t.Fatal(err)
	}
	steps := played.Steps
	if steps[0].Error == "" || steps[0].Response != nil {
		t.Errorf("step = %+v", steps[0])
	}
}

func TestPlayLimits(t *testing.T) {
	release := make(chan struct{})
	target := serve(t, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer close(release)
	s := parse(t, "name: x\nsteps:\n  - request: GET /")

	played, err := Play(context.Background(), s, target, silent{}, 50*time.Millisecond, trace.NewKey())
	if err != nil || !strings.Contains(played.Steps[0].Error, "limit of 50ms") {
		t.Errorf("slow step = %+v, %v", played, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := Play(ctx, s, target, silent{}, time.Minute, trace.NewKey()); err == nil {
		t.Error("a cancelled run must return an error, not a failed step")
	}
}

func TestParseRejects(t *testing.T) {
	cases := map[string]struct{ yaml, want string }{
		"no name":        {"steps:\n  - request: GET /", "name is missing"},
		"no steps":       {"name: x", "steps is empty"},
		"bad request":    {"name: x\nsteps:\n  - request: FETCH /", "must look like"},
		"unknown key":    {"name: x\nsteps:\n  - request: GET /\n    form: { a: b }", "form"},
		"unsaved value":  {"name: x\nsteps:\n  - request: GET /{{id}}", "{{id}} is used before"},
		"unsaved nested": {"name: x\nsteps:\n  - request: POST /\n    json: { a: [{ b: \"{{id}}\" }] }", "{{id}} is used before"},
		"bad path":       {"name: x\nsteps:\n  - request: GET /\n    save: { id: data.id }", "must start with $"},
		"host header":    {"name: x\nsteps:\n  - request: GET /\n    headers: { host: a.test }", "Host header"},
		"bad save name":  {"name: x\nsteps:\n  - request: GET /\n    save: { \"a b\": $.id }", "saved name"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(c.yaml))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want it to mention %q", err, c.want)
			}
		})
	}
}

func TestPathLookup(t *testing.T) {
	doc, err := trace.DecodeJSON([]byte(`{"a":{"b.c":[10,{"d":null}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"$.a['b.c'][0]":   "10 true",
		"$.a['b.c'][1].d": "<nil> true",
		"$.a['b.c'][9]":   "<nil> false",
		"$.a.missing":     "<nil> false",
		"$.a[0]":          "<nil> false",
	} {
		p, err := parsePath(path)
		if err != nil {
			t.Fatal(err)
		}
		v, ok := p.lookup(doc)
		if got := fmt.Sprintf("%v %t", v, ok); got != want {
			t.Errorf("%s = %s, want %s", path, got, want)
		}
	}
	for _, path := range []string{"a", "$a", "$.", "$..a", "$[x]", "$[-1]", "$['a", "$[0", "$.*"} {
		if _, err := parsePath(path); err == nil {
			t.Errorf("%q was accepted", path)
		}
	}
}
