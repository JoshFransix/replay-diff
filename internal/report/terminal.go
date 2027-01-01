package report

import (
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/JoshFransix/replay-diff/internal/compare"
	"github.com/JoshFransix/replay-diff/internal/finding"
)

func Terminal(w io.Writer, r *compare.Result) error {
	var b strings.Builder
	fmt.Fprintf(&b, "Replay Diff compared %.7s with %.7s. %s, %s.\n\n",
		r.Base, r.Head, count(r.Scenarios, "scenario"), count(r.Compared, "request"))
	if len(r.Findings) == 0 {
		b.WriteString("No changes found.\n")
	} else {
		fmt.Fprintf(&b, "%s found\n", count(len(r.Findings), "change"))
	}
	for i, f := range r.Findings {
		level := f.Level.String()
		fmt.Fprintf(&b, "\n%d. %s. %s\n", i+1, strings.ToUpper(level[:1])+level[1:], clean(f.Message))
		if f.Places > 1 {
			fmt.Fprintf(&b, "   In %d list items, the first one is shown\n", f.Places)
		}
		evidence(&b, "Before", f.Before)
		evidence(&b, "After", f.After)
		if f.Type != finding.NoStart {
			fmt.Fprintf(&b, "   Scenario: %s, step %d\n", clean(f.Scenario), f.Step)
		}
		fmt.Fprintf(&b, "   ID: %s\n", f.ID())
	}
	if len(r.NotTested) > 0 {
		b.WriteString("\nNot tested\n")
		for _, n := range r.NotTested {
			fmt.Fprintf(&b, "- %s\n", clean(n))
		}
	}
	if len(r.Unseen) > 0 {
		b.WriteString("\nWhat the recorder could not answer or read\n")
		for _, n := range r.Unseen {
			fmt.Fprintf(&b, "- %s\n", clean(n))
		}
	}
	if len(r.Background) > 0 {
		b.WriteString("\nBackground work, left out of the comparison\n")
		for _, n := range r.Background {
			fmt.Fprintf(&b, "- %s\n", clean(n))
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func evidence(b *strings.Builder, name, v string) {
	if v == "" {
		return
	}
	lines := strings.Split(clean(v), "\n")
	fmt.Fprintf(b, "   %s: %s\n", name, lines[0])
	for _, l := range lines[1:] {
		fmt.Fprintf(b, "     %s\n", l)
	}
}

// Evidence comes from the app under test and may hold terminal escape codes.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			return r
		}
		return -1
	}, s)
}

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
