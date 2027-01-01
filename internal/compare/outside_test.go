package compare

import (
	"reflect"
	"testing"

	"github.com/JoshFransix/replay-diff/internal/trace"
)

func TestUnseen(t *testing.T) {
	base, head := side(jsonBody(`{}`)), side(jsonBody(`{}`))
	base.Startups = []trace.Startup{{Outside: trace.Outside{Calls: []trace.Call{{Method: "GET", URL: "https://flags.test/all?t=1", Status: 502}}}}}
	head.Startups = []trace.Startup{{Outside: trace.Outside{Calls: []trace.Call{{Method: "GET", URL: "https://flags.test/all?t=2", Status: 502}}}}}
	base.Steps[0].Outside = trace.Outside{
		Lookups: []string{"pay.test", "redis"},
		Calls:   []trace.Call{{Method: "POST", URL: "https://pay.test/a", Status: 200, Stubbed: true}},
	}
	head.Steps[0].Outside = trace.Outside{
		Lookups: []string{"pinned.test"},
		Calls:   []trace.Call{{URL: "https://pinned.test", Error: "the secure connection failed"}},
	}
	r, err := Traces(base, head)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET https://flags.test/all has no stub and got a 502, on both sides",
		"redis was looked up but no call was seen (if it serves HTTP on its own port, add a stub with that port), only on base",
		"https://pinned.test: the secure connection failed, only on head",
	}
	if !reflect.DeepEqual(r.Unseen, want) {
		t.Errorf("got %q", r.Unseen)
	}
}
