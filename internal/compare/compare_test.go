package compare

import (
	"fmt"
	"strings"
	"testing"

	"github.com/JoshFransix/replay-diff/internal/finding"
	"github.com/JoshFransix/replay-diff/internal/trace"
)

func response(status int, contentType, body string) trace.Step {
	return trace.Step{
		Scenario: "orders", Index: 1, Name: "GET /orders",
		Response: &trace.Response{Status: status, Body: trace.NewBody([]byte(body), contentType, trace.NewScrubber(trace.NewKey()))},
	}
}

func jsonBody(body string) trace.Step { return response(200, "application/json", body) }

func side(steps ...trace.Step) *trace.Trace {
	return &trace.Trace{Run: trace.Run{Schema: trace.Schema}, Steps: steps}
}

func summary(fs []finding.Finding) string {
	var out []string
	for _, f := range fs {
		out = append(out, fmt.Sprintf("%s %s %s x%d", f.Level, f.Type, f.Path, f.Places))
	}
	return strings.Join(out, "; ")
}

func TestTraces(t *testing.T) {
	text := func(body string) trace.Step { return response(200, "text/plain", body) }
	status := func(code int) trace.Step { return response(code, "application/json", `{"ok":true}`) }
	noAnswer := trace.Step{Scenario: "orders", Index: 1, Name: "GET /orders", Error: "EOF"}

	cases := map[string]struct {
		base, head trace.Step
		want       string
	}{
		"equal, other key order": {jsonBody(`{"a":1,"b":2}`), jsonBody(`{"b":2,"a":1}`), ""},
		"equal numbers":          {jsonBody(`{"a":1.0}`), jsonBody(`{"a":1}`), ""},
		"large ids differ":       {jsonBody(`{"a":9007199254740993}`), jsonBody(`{"a":9007199254740992}`), "medium value_changed $.a x1"},
		"field removed":          {jsonBody(`{"id":7,"customer":{"n":1}}`), jsonBody(`{"id":7}`), "high field_missing $.customer x1"},
		"field null":             {jsonBody(`{"customer":{"n":1}}`), jsonBody(`{"customer":null}`), "high field_null $.customer x1"},
		"null filled":            {jsonBody(`{"a":null}`), jsonBody(`{"a":1}`), "medium value_changed $.a x1"},
		"field added":            {jsonBody(`{}`), jsonBody(`{"a b":1}`), "low field_added $['a b'] x1"},
		"type changed":           {jsonBody(`{"a":1}`), jsonBody(`{"a":"1"}`), "medium value_changed $.a x1"},
		"every item":             {jsonBody(`[{"c":1},{"c":2}]`), jsonBody(`[{},{}]`), "high field_missing $[*].c x2"},
		"shorter list":           {jsonBody(`[1,2]`), jsonBody(`[1]`), "medium length_changed $ x1"},
		"server error":           {status(200), status(500), "high server_error  x1"},
		"refused":                {status(200), status(403), "high status_changed  x1"},
		"access opened":          {status(403), status(200), "high access_opened  x1"},
		"other success code":     {status(201), status(200), "medium status_changed  x1"},
		"no response":            {status(200), noAnswer, "high no_response  x1"},
		"body gone":              {status(200), response(200, "", ""), "high body_empty  x1"},
		"text equal":             {text("hi"), text("hi"), ""},
		"text changed":           {text("hi"), text("ho"), "medium body_changed  x1"},
		"became html":            {status(200), response(200, "text/html", "<p>"), "medium content_type_changed  x1"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r, err := Traces(side(c.base), side(c.head))
			if err != nil {
				t.Fatal(err)
			}
			if got := summary(r.Findings); got != c.want {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
		})
	}
}

func TestTokensGeneratedPerSideAreEqual(t *testing.T) {
	key := trace.NewKey()
	login := func(contentType, format, token string) trace.Step {
		s := trace.NewScrubber(key)
		s.Hide("token", token)
		step := jsonBody("{}")
		step.Response.Body = trace.NewBody(fmt.Appendf(nil, format, token), contentType, s)
		return step
	}
	for contentType, format := range map[string]string{
		"application/json": `{"token":%q}`,
		"text/plain":       "token %s",
		"text/html":        strings.Repeat("<p>", 64<<10) + "%s",
	} {
		r, err := Traces(side(login(contentType, format, "token-of-base")), side(login(contentType, format, "token-of-head")))
		if err != nil || len(r.Findings) != 0 {
			t.Errorf("%s: %v, %v", contentType, r, err)
		}
	}
}

func TestBaseMustWork(t *testing.T) {
	ok := jsonBody(`{}`)
	skipped := trace.Step{Scenario: "orders", Index: 1, Skipped: "step 1 could not save id"}
	failed := response(500, "text/plain", "boom")
	stopped := side()
	stopped.StartFailure = &trace.StartFailure{Reason: "exited"}
	for name, c := range map[string]struct{ base, head *trace.Trace }{
		"base did not start":    {stopped, side(ok)},
		"base skipped":          {side(skipped), side(ok)},
		"head record missing":   {side(ok), side()},
		"both failed each step": {side(failed), side(failed)},
	} {
		t.Run(name, func(t *testing.T) {
			if r, err := Traces(c.base, c.head); err == nil {
				t.Errorf("no error, result %+v", r)
			}
		})
	}
}

func TestHeadDidNotStart(t *testing.T) {
	head := side()
	head.StartFailure = &trace.StartFailure{Reason: "exited with code 1", Logs: "boom"}
	r, err := Traces(side(jsonBody(`{}`)), head)
	if err != nil {
		t.Fatal(err)
	}
	if got := summary(r.Findings); got != "high no_start  x1" || len(r.NotTested) != 1 {
		t.Errorf("findings %q, not tested %v", got, r.NotTested)
	}
}
