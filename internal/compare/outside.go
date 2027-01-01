package compare

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/JoshFransix/replay-diff/internal/trace"
)

func unseen(base, head *trace.Trace) []string {
	onBase, onHead := gaps(base), gaps(head)
	var out []string
	for _, g := range onBase {
		if slices.Contains(onHead, g) {
			out = append(out, g+", on both sides")
		} else {
			out = append(out, g+", only on base")
		}
	}
	for _, g := range onHead {
		if !slices.Contains(onBase, g) {
			out = append(out, g+", only on head")
		}
	}
	return out
}

func gaps(t *trace.Trace) []string {
	var out []string
	add := func(g string) {
		if !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	var all []trace.Outside
	collect := func(o trace.Outside, where string) {
		all = append(all, o)
		for _, p := range o.Problems {
			add(p)
		}
		if o.Unsettled {
			add(where + " was still busy when the wait ran out, some of its work may be counted under the next step")
		}
	}
	for _, s := range t.Startups {
		collect(s.Outside, s.Scenario+", startup")
	}
	for _, s := range t.Steps {
		collect(s.Outside, fmt.Sprintf("%s, step %d", s.Scenario, s.Index))
	}
	called := map[string]bool{}
	for _, o := range all {
		for _, m := range o.Mails {
			called[m.Host] = true
		}
	}
	for _, o := range all {
		for _, c := range o.Calls {
			// The query often holds values that change, and a stub does not need it.
			address, _, _ := strings.Cut(trace.SameSaved(c.URL), "?")
			u, err := url.Parse(address)
			if err != nil {
				add("an outbound call with an address that is not valid")
				continue
			}
			called[u.Hostname()] = true
			switch {
			case c.Error != "":
				add(address + ": " + c.Error)
			case !c.Stubbed:
				add(c.Method + " " + address + " has no stub and got a 502")
			}
		}
	}
	// A name without a call means the app used a port we do not listen on.
	for _, o := range all {
		for _, name := range o.Lookups {
			if !called[name] {
				add(name + " was looked up but no call was seen (if it serves HTTP on its own port, add a stub with that port)")
			}
		}
	}
	return out
}
