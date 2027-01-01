package report

import (
	"strings"
	"testing"

	"github.com/JoshFransix/replay-diff/internal/compare"
	"github.com/JoshFransix/replay-diff/internal/finding"
)

func TestTerminal(t *testing.T) {
	f := finding.Finding{
		Type: finding.FieldMissing, Level: finding.High, Scenario: "orders", Step: 2, Path: "$.customer", Places: 1,
		Message: "GET /api/orders/{{id}} no longer returns $.customer", Before: "\x1b[31m{}", After: "missing",
	}
	var b strings.Builder
	err := Terminal(&b, &compare.Result{
		Base: "4f2a91c0000", Head: "8be03d70000", Scenarios: 1, Compared: 3,
		Findings: []finding.Finding{f}, NotTested: []string{"orders, step 4"},
		Unseen:     []string{"GET https://api.test/ has no stub and got a 502, on both sides"},
		Background: []string{"select * from jobs"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `Replay Diff compared 4f2a91c with 8be03d7. 1 scenario, 3 requests.

1 change found

1. High. GET /api/orders/{{id}} no longer returns $.customer
   Before: [31m{}
   After: missing
   Scenario: orders, step 2
   ID: ` + f.ID() + `

Not tested
- orders, step 4

What the recorder could not answer or read
- GET https://api.test/ has no stub and got a 502, on both sides

Background work, left out of the comparison
- select * from jobs
`
	if b.String() != want {
		t.Errorf("got\n%s\nwant\n%s", b.String(), want)
	}
}

func TestTerminalNoChanges(t *testing.T) {
	var b strings.Builder
	if err := Terminal(&b, &compare.Result{Scenarios: 2, Compared: 1}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "2 scenarios, 1 request.") || !strings.Contains(b.String(), "No changes found.") {
		t.Errorf("got %s", b.String())
	}
}
