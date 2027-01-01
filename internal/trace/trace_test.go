package trace

import (
	"bytes"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/JoshFransix/replay-diff/internal/gateway"
)

func TestRoundTrip(t *testing.T) {
	s := NewScrubber(NewKey())
	want := &Trace{
		Run: Run{Schema: Schema, Side: "base", Commit: "4f2a91c"},
		Steps: []Step{{
			Scenario: "orders", Index: 1, Name: "GET /orders",
			Request: Request{Method: "GET", Path: "/orders", Body: NewBody(nil, "", s)},
			Response: &Response{
				Status: 200,
				Body:   NewBody([]byte(`{"id": 9007199254740993, "html": "<b>", "none": null}`), "application/json; charset=utf-8", s),
			},
		}},
		Startups: []Startup{{Scenario: "orders", Outside: NewOutside(gateway.Activity{
			Lookups: []string{"api.test"},
			Queries: []gateway.Query{{SQL: "select 1", Rows: 1}},
			Calls:   []gateway.Call{{Method: "GET", URL: "https://api.test/", Headers: http.Header{"Authorization": {"x"}}, Status: 502}},
		}, s)}},
		StartFailure: &StartFailure{Reason: "exited with code 1", NotPlayed: []string{"other"}},
	}
	var buf bytes.Buffer
	if err := Write(&buf, want); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "9007199254740993") {
		t.Errorf("large id was rounded: %s", buf.String())
	}
	got, err := Read(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestReadRejects(t *testing.T) {
	for name, in := range map[string]string{
		"empty":        "",
		"no run first": `{"type":"step","step":{}}`,
		"other schema": `{"type":"run","run":{"schema":99}}`,
		"unknown type": `{"type":"run","run":{"schema":1}}` + "\n" + `{"type":"surprise"}`,
		"cut off":      `{"type":"run","run":{"schema":1}}` + "\n" + `{"type":"st`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Read(strings.NewReader(in)); err == nil {
				t.Fatal("no error")
			}
		})
	}
}

func TestScrubberHidesSavedValuesEverywhere(t *testing.T) {
	const token = "s3cret/token+value"
	s := NewScrubber(NewKey())
	s.Hide("token", token)
	s.Hide("order_id", "42")

	// PHP escapes slashes in JSON, so matching on raw bytes would miss this one.
	body := NewBody([]byte(`{"token":"s3cret\/token+value","id":"42"}`), "application/json", s)
	v := body.JSON.(map[string]any)
	if got := SameSaved(v["token"].(string)); got != "[saved:token]" {
		t.Errorf("token = %q", got)
	}
	if v["id"] != "42" {
		t.Errorf("short value was hidden: %v", v["id"])
	}
	for _, text := range []string{"/next?t=s3cret%2Ftoken%2Bvalue", "Bearer " + token} {
		if got := s.Text(text); strings.Contains(got, "s3cret") {
			t.Errorf("leaked in %q", got)
		}
	}
}

func TestScrubberHeaders(t *testing.T) {
	s := NewScrubber(NewKey())
	got := s.Headers(http.Header{
		"Authorization": {"Bearer abc"},
		"Set-Cookie":    {"session=abc123; Path=/; HttpOnly"},
		"X-Plain":       {"kept"},
	})
	if strings.Contains(got["Authorization"][0], "abc") {
		t.Errorf("authorization leaked: %v", got)
	}
	cookie := got["Set-Cookie"][0]
	if strings.Contains(cookie, "abc123") || !strings.HasPrefix(cookie, "session=[hidden:") || !strings.HasSuffix(cookie, "; Path=/; HttpOnly") {
		t.Errorf("cookie = %q", cookie)
	}
	if got["X-Plain"][0] != "kept" {
		t.Errorf("plain header changed: %v", got)
	}
}

func TestInvalidJSONIsOpaque(t *testing.T) {
	b := NewBody([]byte(`{"id": 1} trailing`), "application/json", NewScrubber(NewKey()))
	if b.Kind != Opaque || b.SHA256 == "" {
		t.Errorf("body = %+v", b)
	}
}
