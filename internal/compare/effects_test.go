package compare

import (
	"strings"
	"testing"

	"github.com/JoshFransix/replay-diff/internal/gateway"
	"github.com/JoshFransix/replay-diff/internal/trace"
)

func ran(n int, sql string, rows int64) []gateway.Query {
	out := make([]gateway.Query, n)
	for i := range out {
		out[i] = gateway.Query{SQL: sql, Rows: rows}
	}
	return out
}

func sql(groups ...[]gateway.Query) trace.Outside {
	var o trace.Outside
	for _, g := range groups {
		o.Queries = append(o.Queries, g...)
	}
	return o
}

func called(method, url string, bodies ...string) trace.Outside {
	var o trace.Outside
	for _, b := range bodies {
		o.Calls = append(o.Calls, trace.Call{Method: method, URL: url, Body: trace.NewBody([]byte(b), "application/json", trace.NewScrubber(trace.NewKey()))})
	}
	return o
}

func mailed(to, subject string, texts ...string) trace.Outside {
	m := trace.Mail{From: "shop@example.test", To: []string{to}, Subject: subject}
	for _, t := range texts {
		m.Parts = append(m.Parts, trace.MailPart{Body: trace.NewBody([]byte(t), "text/plain", trace.NewScrubber(trace.NewKey()))})
	}
	return trace.Outside{Mails: []trace.Mail{m}}
}

func twice(o trace.Outside) trace.Outside {
	o.Mails = append(o.Mails, o.Mails...)
	return o
}

func TestEffects(t *testing.T) {
	const pay = "https://pay.test/charges"
	failed := sql([]gateway.Query{{SQL: "select a", Error: "42703 no such column"}})
	cases := map[string]struct {
		base, head trace.Outside
		want       string
	}{
		"same, other values":   {sql(ran(1, "select * from t where id = 1", 1)), sql(ran(1, "select * from t where id = 2", 1)), ""},
		"query in a loop":      {sql(ran(1, "select a", 1)), sql(ran(5, "select a", 1)), "medium query_count select a x1"},
		"once more of many":    {sql(ran(4, "select a", 1)), sql(ran(5, "select a", 1)), "low query_count select a x1"},
		"new query in a loop":  {sql(), sql(ran(5, "select a", 1)), "medium query_count select a x1"},
		"new query, run once":  {sql(), sql(ran(1, "select a", 1)), "low queries_changed  x1"},
		"rewritten in a loop":  {sql(ran(5, "select a", 1)), sql(ran(5, "select a, b", 1)), "low queries_changed  x1"},
		"more transactions":    {sql(ran(1, "BEGIN", 0), ran(1, "DEALLOCATE s1", 0)), sql(ran(2, "begin", 0), ran(1, "DEALLOCATE s2", 0)), ""},
		"query fails":          {sql(ran(1, "select a", 1)), failed, "medium query_failed select a x1"},
		"row written twice":    {sql(ran(1, "insert into audit (n) values (1)", 1)), sql(ran(2, "insert into audit (n) values (1)", 1)), "medium writes_changed insert into audit x1"},
		"row no longer saved":  {sql(ran(1, "update t set a = 1", 1)), sql(), "medium writes_changed update t x1"},
		"insert gets a column": {sql(ran(1, "insert into t (a) values (1)", 1)), sql(ran(1, "insert into t (a, b) values (1, 2)", 1)), "low queries_changed  x1"},
		"polling":              {sql(), sql(ran(5, "select * from jobs", 0)), ""},

		"called twice":             {called("POST", pay, `{}`), called("POST", pay, `{}`, `{}`), "high call_count POST " + pay + " x1"},
		"no longer called":         {called("POST", pay, `{}`), called("POST", pay), "high call_count POST " + pay + " x1"},
		"new call":                 {called("POST", pay), called("POST", pay, `{}`), "medium call_count POST " + pay + " x1"},
		"read twice":               {called("GET", pay, ``), called("GET", pay, ``, ``), "medium call_count GET " + pay + " x1"},
		"call body changed":        {called("POST", pay, `{"amount":1,"currency":"eur"}`), called("POST", pay, `{"amount":100}`), "high field_missing POST " + pay + " $.currency x1; medium value_changed POST " + pay + " $.amount x1"},
		"call query":               {called("GET", pay+"?a=1", ``), called("GET", pay+"?a=2", ``), "medium value_changed GET " + pay + " query x1"},
		"calls in any order":       {called("POST", pay, `{"n":1}`, `{"n":2}`), called("POST", pay, `{"n":2}`, `{"n":1}`), ""},
		"one of two calls changed": {called("POST", pay, `{"n":1}`, `{"n":2}`), called("POST", pay, `{"n":2}`, `{"n":3}`), "medium value_changed POST " + pay + " $.n x1"},

		"mail twice":    {mailed("ana@b.test", "Hi", "a"), twice(mailed("ana@b.test", "Hi", "a")), "high mail_count ana@b.test x1"},
		"mail missing":  {mailed("ana@b.test", "Hi", "a"), trace.Outside{}, "high mail_count ana@b.test x1"},
		"mail is new":   {trace.Outside{}, mailed("ana@b.test", "Hi", "a"), "medium mail_count ana@b.test x1"},
		"subject":       {mailed("ana@b.test", "Hi", "a"), mailed("ana@b.test", "Ho", "a"), "medium value_changed mail ana@b.test subject x1"},
		"mail text":     {mailed("ana@b.test", "Hi", "a"), mailed("ana@b.test", "Hi", "b"), "medium body_changed mail ana@b.test part 1  x1"},
		"no attachment": {mailed("ana@b.test", "Hi", "a", "b"), mailed("ana@b.test", "Hi", "a"), "medium length_changed mail ana@b.test parts x1"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			base, head := side(jsonBody(`{}`)), side(jsonBody(`{}`))
			// Learned on one side only, and it must count for both.
			base.Run.Background = []string{"select * from jobs"}
			base.Steps[0].Outside, head.Steps[0].Outside = c.base, c.head
			r, err := Traces(base, head)
			if err != nil {
				t.Fatal(err)
			}
			if got := summary(r.Findings); got != c.want {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
		})
	}
}

func TestEffectsAreSkippedWhenTheRequestFails(t *testing.T) {
	base, head := side(jsonBody(`{}`)), side(response(500, "text/plain", "boom"))
	base.Steps[0].Outside = mailed("ana@b.test", "Hi", "a")
	r, err := Traces(base, head)
	if err != nil {
		t.Fatal(err)
	}
	if got := summary(r.Findings); got != "high server_error  x1" {
		t.Errorf("got %q", got)
	}
}

func TestEffectMessages(t *testing.T) {
	base, head := side(jsonBody(`{}`)), side(jsonBody(`{}`))
	base.Steps[0].Outside = called("POST", "https://pay.test/charges", `{"currency":"eur"}`)
	head.Steps[0].Outside = called("POST", "https://pay.test/charges", `{}`)
	head.Steps[0].Outside.Mails = twice(mailed("ana@b.test", "Hi", "a")).Mails
	head.Steps[0].Outside.Queries = ran(5, "select a", 1)
	r, err := Traces(base, head)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /orders no longer sends $.currency in its call to POST https://pay.test/charges",
		"GET /orders sends 2 emails to ana@b.test, it used to send 0",
		"GET /orders runs a new query 5 times",
	}
	var got []string
	for _, f := range r.Findings {
		got = append(got, f.Message)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s", strings.Join(got, "\n"))
	}
}

func TestPreviewShowsWhereTextsDiffer(t *testing.T) {
	long := strings.Repeat("same ", 200)
	before, after := previews(
		trace.NewBody([]byte(long+"old end"), "text/plain", trace.NewScrubber(nil)),
		trace.NewBody([]byte(long+"new end"), "text/plain", trace.NewScrubber(nil)),
	)
	if !strings.Contains(before, "old end") || !strings.Contains(after, "new end") || len(before) > maxEvidence+10 {
		t.Errorf("before %q, after %q", before, after)
	}
}
