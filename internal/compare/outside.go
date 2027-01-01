package compare

import (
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
	var all []trace.Outside
	for _, s := range t.Startups {
		all = append(all, s.Outside)
	}
	for _, s := range t.Steps {
		all = append(all, s.Outside)
	}
	called := map[string]bool{}
	var out []string
	add := func(g string) {
		if !slices.Contains(out, g) {
			out = append(out, g)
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
