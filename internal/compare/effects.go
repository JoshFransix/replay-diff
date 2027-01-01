package compare

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/JoshFransix/replay-diff/internal/finding"
	"github.com/JoshFransix/replay-diff/internal/gateway"
	"github.com/JoshFransix/replay-diff/internal/sqltext"
	"github.com/JoshFransix/replay-diff/internal/trace"
)

// A query that is new and runs this often in one step is most likely in a loop.
const loopSize = 3

// effects compares what a step did besides answering. Background holds the keys of work
// that either side does on its own.
func effects(request string, b, h trace.Outside, background map[string]bool) []finding.Finding {
	out := queries(request, statementsOf(b, background), statementsOf(h, background))
	out = append(out, calls(request, callsOf(b, background), callsOf(h, background))...)
	return append(out, mails(request, mailsOf(b), mailsOf(h))...)
}

// groups keeps the order in which keys were first seen, so reports are stable.
type groups[T any] struct {
	keys  []string
	items map[string][]T
}

func (g *groups[T]) add(key string, v T) {
	if g.items == nil {
		g.items = map[string][]T{}
	}
	if _, ok := g.items[key]; !ok {
		g.keys = append(g.keys, key)
	}
	g.items[key] = append(g.items[key], v)
}

func allKeys[T any](a, b groups[T]) []string {
	out := slices.Clone(a.keys)
	for _, k := range b.keys {
		if _, ok := a.items[k]; !ok {
			out = append(out, k)
		}
	}
	return out
}

var (
	// Drivers send these around the real work, and how many depends on the driver.
	housekeeping = regexp.MustCompile(`^(begin|start transaction|commit|rollback|savepoint|release|deallocate|discard|close|set|reset)\b`)
	write        = regexp.MustCompile(`^(insert into|update(?: only)?|delete from(?: only)?) ([^\s(]+)`)
)

type statements struct {
	byText groups[gateway.Query]
	// written counts rows by what was done to which table, such as "insert into orders".
	written groups[int64]
}

func statementsOf(o trace.Outside, background map[string]bool) statements {
	var s statements
	for _, q := range o.Queries {
		text := sqltext.Normalize(q.SQL)
		if background[text] || housekeeping.MatchString(text) && q.Error == "" {
			continue
		}
		s.byText.add(text, q)
		if m := write.FindStringSubmatch(text); m != nil {
			s.written.add(m[1]+" "+m[2], q.Rows)
		}
	}
	return s
}

func (s statements) rows(key string) int64 {
	var n int64
	for _, rows := range s.written.items[key] {
		n += rows
	}
	return n
}

func queries(request string, b, h statements) []finding.Finding {
	var out []finding.Finding
	add := func(t finding.Type, l finding.Level, path, message, before, after string) {
		out = append(out, finding.Finding{Type: t, Level: l, Path: path, Message: request + " " + message, Before: before, After: after})
	}

	changed := map[string]bool{}
	for _, key := range allKeys(b.written, h.written) {
		if was, now := b.rows(key), h.rows(key); was != now {
			changed[key] = true
			add(finding.WritesChanged, finding.Medium, key, fmt.Sprintf("writes %s with %q, it used to write %s", amount(now, "row"), key, amount(was, "row")), amount(was, "row"), amount(now, "row"))
		}
	}

	var gone, added []string
	for _, text := range allKeys(b.byText, h.byText) {
		was, now := b.byText.items[text], h.byText.items[text]
		if e := firstError(now); e != "" && firstError(was) == "" {
			add(finding.QueryFailed, finding.Medium, text, "runs a query that now fails", "no error", e+": "+shorten(text))
			continue
		}
		if m := write.FindStringSubmatch(text); m != nil && changed[m[1]+" "+m[2]] {
			continue
		}
		switch {
		case len(was) == 0:
			added = append(added, text)
		case len(now) == 0:
			gone = append(gone, text)
		case len(now) >= 2*len(was):
			add(finding.QueryCount, finding.Medium, text, fmt.Sprintf("runs one query %s, it used to run it %s", times(len(now)), times(len(was))), times(len(was)), times(len(now))+": "+shorten(text))
		case len(now) != len(was):
			add(finding.QueryCount, finding.Low, text, fmt.Sprintf("runs one query %s, it used to run it %s", times(len(now)), times(len(was))), times(len(was)), times(len(now))+": "+shorten(text))
		}
	}

	var single []string
	for _, text := range added {
		n := len(h.byText.items[text])
		// A query in a loop that only changed its text was already repeated before.
		replaces := slices.ContainsFunc(gone, func(g string) bool { return len(b.byText.items[g]) >= n })
		if n >= loopSize && !replaces {
			add(finding.QueryCount, finding.Medium, text, "runs a new query "+times(n), "not run", times(n)+": "+shorten(text))
		} else {
			single = append(single, text)
		}
	}
	if len(single)+len(gone) > 0 {
		add(finding.QueriesChanged, finding.Low, "", "runs different queries", list(gone), list(single))
	}
	return out
}

func firstError(qs []gateway.Query) string {
	for _, q := range qs {
		if q.Error != "" {
			return q.Error
		}
	}
	return ""
}

func list(texts []string) string {
	if len(texts) == 0 {
		return "none of these"
	}
	out := make([]string, len(texts))
	for i, t := range texts {
		out[i] = shorten(t)
	}
	return strings.Join(out, "\n")
}

func callsOf(o trace.Outside, background map[string]bool) groups[trace.Call] {
	var g groups[trace.Call]
	for _, c := range o.Calls {
		// Calls that could not be read are listed in the report on their own.
		if key := gateway.CallKey(c.Method, trace.SameSaved(c.URL)); c.Error == "" && !background[key] {
			g.add(key, c)
		}
	}
	return g
}

func calls(request string, b, h groups[trace.Call]) []finding.Finding {
	var out []finding.Finding
	for _, key := range allKeys(b, h) {
		was, now := b.items[key], h.items[key]
		if len(was) != len(now) {
			// Reading twice is waste. Doing something twice, or not at all, is worse.
			level := finding.High
			if strings.HasPrefix(key, "GET ") || strings.HasPrefix(key, "HEAD ") || len(was) == 0 {
				level = finding.Medium
			}
			out = append(out, finding.Finding{
				Type: finding.CallCount, Level: level, Path: key,
				Message: fmt.Sprintf("%s calls %s %s, it used to call it %s", request, key, times(len(now)), times(len(was))),
				Before:  callEvidence(was), After: callEvidence(now),
			})
			continue
		}
		out = append(out, pairUp(was, now, func(x, y trace.Call) []finding.Finding { return sameCall(request, key, x, y) })...)
	}
	return out
}

func callEvidence(cs []trace.Call) string {
	if len(cs) == 0 {
		return "not called"
	}
	return times(len(cs)) + ", first with " + preview(cs[0].Body)
}

func sameCall(request, key string, b, h trace.Call) []finding.Finding {
	var out []finding.Finding
	_, was, _ := strings.Cut(trace.SameSaved(b.URL), "?")
	_, now, _ := strings.Cut(trace.SameSaved(h.URL), "?")
	where := " in its call to " + key
	if was != now {
		out = append(out, finding.Finding{
			Type: finding.ValueChanged, Level: finding.Medium, Path: key + " query",
			Message: request + " sends other query values" + where, Before: "?" + was, After: "?" + now,
		})
	}
	return append(out, bodies(subject{request: request, verb: "send", where: where, path: key + " "}, b.Body, h.Body)...)
}

func mailsOf(o trace.Outside) groups[trace.Mail] {
	var g groups[trace.Mail]
	for _, m := range o.Mails {
		to := slices.Clone(m.To)
		slices.Sort(to)
		g.add(strings.Join(to, ", "), m)
	}
	return g
}

func mails(request string, b, h groups[trace.Mail]) []finding.Finding {
	var out []finding.Finding
	for _, to := range allKeys(b, h) {
		was, now := b.items[to], h.items[to]
		if len(was) != len(now) {
			level := finding.High
			if len(was) == 0 {
				level = finding.Medium
			}
			out = append(out, finding.Finding{
				Type: finding.MailCount, Level: level, Path: to,
				Message: fmt.Sprintf("%s sends %s to %s, it used to send %d", request, amount(int64(len(now)), "email"), to, len(was)),
				Before:  subjects(was), After: subjects(now),
			})
			continue
		}
		out = append(out, pairUp(was, now, func(x, y trace.Mail) []finding.Finding { return sameMail(request, to, x, y) })...)
	}
	return out
}

func subjects(ms []trace.Mail) string {
	if len(ms) == 0 {
		return "no email"
	}
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = show(m.Subject)
	}
	return strings.Join(out, ", ")
}

func sameMail(request, to string, b, h trace.Mail) []finding.Finding {
	var out []finding.Finding
	where := " in its email to " + to
	for _, f := range []struct{ name, was, now string }{{"sender", b.From, h.From}, {"subject", b.Subject, h.Subject}} {
		if !equal(f.was, f.now) {
			out = append(out, finding.Finding{
				Type: finding.ValueChanged, Level: finding.Medium, Path: "mail " + to + " " + f.name,
				Message: request + " changed the " + f.name + where, Before: show(f.was), After: show(f.now),
			})
		}
	}
	if len(b.Parts) != len(h.Parts) {
		return append(out, finding.Finding{
			Type: finding.LengthChanged, Level: finding.Medium, Path: "mail " + to + " parts",
			Message: request + " sends other parts" + where, Before: parts(b), After: parts(h),
		})
	}
	for i := range b.Parts {
		part := fmt.Sprintf("part %d", i+1)
		if name := b.Parts[i].Name; name != "" {
			part = name
		}
		s := subject{request: request, verb: "send", where: " as " + part + where, path: "mail " + to + " " + part + " "}
		out = append(out, bodies(s, b.Parts[i].Body, h.Parts[i].Body)...)
	}
	return out
}

func parts(m trace.Mail) string {
	out := make([]string, len(m.Parts))
	for i, p := range m.Parts {
		out[i] = strings.TrimSpace(describe(p.Body) + " " + p.Name)
	}
	return strings.Join(out, ", ")
}

// pairUp compares two lists of equal length. Work done at the same time can finish in
// any order, so equal items are matched first and only the rest is compared in order.
func pairUp[T any](b, h []T, diff func(T, T) []finding.Finding) []finding.Finding {
	rest := slices.Clone(h)
	var unmatched []T
	for _, x := range b {
		if i := slices.IndexFunc(rest, func(y T) bool { return len(diff(x, y)) == 0 }); i >= 0 {
			rest = slices.Delete(rest, i, i+1)
		} else {
			unmatched = append(unmatched, x)
		}
	}
	var out []finding.Finding
	for i, x := range unmatched {
		out = append(out, diff(x, rest[i])...)
	}
	return out
}

func times(n int) string {
	switch n {
	case 0:
		return "0 times"
	case 1:
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}

func amount(n int64, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
