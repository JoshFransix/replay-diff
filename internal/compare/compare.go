package compare

import (
	"errors"
	"fmt"
	"slices"

	"github.com/JoshFransix/replay-diff/internal/finding"
	"github.com/JoshFransix/replay-diff/internal/trace"
)

type Result struct {
	Base, Head string
	Scenarios  int
	Compared   int
	Findings   []finding.Finding
	NotTested  []string
	// Unseen lists traffic to other services that we could not answer or read.
	Unseen []string
	// Background lists work left out because the app also does it when idle.
	Background []string
}

// Traces compares two recorded sides. An error means the base side cannot serve as a
// reference, so there is no result to trust.
func Traces(base, head *trace.Trace) (*Result, error) {
	if base.StartFailure != nil {
		return nil, fmt.Errorf("the base app did not start: %s", base.StartFailure.Reason)
	}
	r := &Result{Base: base.Run.Commit, Head: head.Run.Commit}
	headSteps := map[string]trace.Step{}
	for _, s := range head.Steps {
		headSteps[key(s)] = s
	}
	r.Background = slices.Compact(slices.Sorted(slices.Values(slices.Concat(base.Run.Background, head.Run.Background))))
	background := map[string]bool{}
	for _, key := range r.Background {
		background[key] = true
	}
	scenarios := map[string]bool{}
	var found []finding.Finding
	if f := head.StartFailure; f != nil {
		found = append(found, finding.Finding{
			Type: finding.NoStart, Level: finding.High,
			Message: "the app no longer starts: " + f.Reason, Before: "started", After: f.Logs,
		})
		for _, name := range f.NotPlayed {
			r.NotTested = append(r.NotTested, name+": not played, the head app did not start")
		}
	}
	for _, b := range base.Steps {
		scenarios[b.Scenario] = true
		where := fmt.Sprintf("%s, step %d, %s", b.Scenario, b.Index, b.Name)
		if b.Skipped != "" {
			return nil, fmt.Errorf("the scenario does not work on base: %s: %s", where, b.Skipped)
		}
		if b.Response == nil {
			return nil, fmt.Errorf("base gave no response: %s: %s", where, b.Error)
		}
		h, ok := headSteps[key(b)]
		switch {
		case !ok && head.StartFailure != nil:
			r.NotTested = append(r.NotTested, where+": the head app did not start")
			continue
		case !ok:
			return nil, fmt.Errorf("head has no record of %s", where)
		case h.Skipped != "":
			r.NotTested = append(r.NotTested, where+": on head, "+h.Skipped)
			continue
		case h.Response != nil && h.Response.Status >= 500 && b.Response.Status >= 500:
			r.NotTested = append(r.NotTested, fmt.Sprintf("%s: both sides failed, base with %d and head with %d", where, b.Response.Status, h.Response.Status))
			continue
		}
		r.Compared++
		for _, f := range step(b, h, background) {
			f.Scenario, f.Step, f.Request = b.Scenario, b.Index, b.Name
			found = append(found, f)
		}
	}
	if r.Compared == 0 && len(found) == 0 {
		return nil, errors.New("no step could be compared, every step failed on both sides")
	}
	r.Scenarios = len(scenarios)
	r.Unseen = unseen(base, head)
	r.Findings = finding.Group(found)
	return r, nil
}

func key(s trace.Step) string { return fmt.Sprintf("%s\x00%d", s.Scenario, s.Index) }

func step(b, h trace.Step, background map[string]bool) []finding.Finding {
	one := func(t finding.Type, l finding.Level, message, before, after string) []finding.Finding {
		return []finding.Finding{{Type: t, Level: l, Message: b.Name + " " + message, Before: before, After: after}}
	}
	if h.Response == nil {
		return one(finding.NoResponse, finding.High, "no longer responds", fmt.Sprintf("status %d", b.Response.Status), h.Error)
	}
	was, now := b.Response.Status, h.Response.Status
	before, after := fmt.Sprintf("status %d", was), fmt.Sprintf("status %d", now)
	switch {
	case was == now:
	case now >= 500:
		return one(finding.ServerError, finding.High, fmt.Sprintf("fails with %d", now), before, after+" "+preview(h.Response.Body))
	case (was == 401 || was == 403) && now < 400:
		return one(finding.AccessOpened, finding.High, fmt.Sprintf("used to refuse with %d and now allows the request", was), before, after)
	case was < 400 && now >= 400:
		return one(finding.StatusChanged, finding.High, fmt.Sprintf("is now refused with %d", now), before, after+" "+preview(h.Response.Body))
	case was >= 400 || now >= 400:
		// A success and an error carry different bodies by design, comparing them adds nothing.
		return one(finding.StatusChanged, finding.Medium, fmt.Sprintf("returns %d, it used to return %d", now, was), before, after)
	}
	var out []finding.Finding
	if was != now {
		out = one(finding.StatusChanged, finding.Medium, fmt.Sprintf("returns %d, it used to return %d", now, was), before, after)
	}
	out = append(out, bodies(subject{request: b.Name, verb: "return"}, b.Response.Body, h.Response.Body)...)
	return append(out, effects(b.Name, b.Outside, h.Outside, background)...)
}

// subject says whose body is compared, so that answers, calls and emails share one
// comparison and still read well.
type subject struct {
	request string
	verb    string // return or send
	where   string
	path    string
}

func (s subject) message(format string, args ...any) string {
	return s.request + " " + fmt.Sprintf(format, args...) + s.where
}

func bodies(s subject, b, h trace.Body) []finding.Finding {
	one := func(t finding.Type, l finding.Level, message string) []finding.Finding {
		before, after := previews(b, h)
		return []finding.Finding{{Type: t, Level: l, Path: s.path, Message: message, Before: before, After: after}}
	}
	otherType := func() []finding.Finding {
		return one(finding.TypeChanged, finding.Medium, s.message("%ss %s, it used to %s %s", s.verb, describe(h), s.verb, describe(b)))
	}
	switch {
	case b.Kind == trace.Empty && h.Kind == trace.Empty:
		return nil
	case h.Kind == trace.Empty:
		return one(finding.BodyEmpty, finding.High, s.message("%ss an empty body", s.verb))
	case b.Kind == trace.Empty:
		return one(finding.BodyChanged, finding.Medium, s.message("%ss a body, it used to be empty", s.verb))
	case b.Kind != h.Kind:
		return otherType()
	case b.Kind == trace.JSON:
		d := &jsonDiff{subject: s}
		if b.Type != h.Type {
			d.findings = otherType()
		}
		d.walk(place{"$", s.path + "$"}, b.JSON, h.JSON)
		return d.findings
	case b.Type != h.Type:
		return otherType()
	case b.SHA256 == h.SHA256:
		return nil
	}
	return one(finding.BodyChanged, finding.Medium, s.message("%ss a different body", s.verb))
}

func describe(b trace.Body) string {
	if b.Type == "" {
		return "a body with no content type"
	}
	return b.Type
}

func preview(b trace.Body) string {
	switch {
	case b.Kind == trace.Empty:
		return "empty"
	case b.Kind == trace.JSON:
		return show(b.JSON)
	case b.Text != "":
		return shorten(b.Text)
	}
	return fmt.Sprintf("%s, %d bytes, sha256 %.12s", describe(b), b.Size, b.SHA256)
}

// previews shows two texts from just before the place where they part ways.
func previews(b, h trace.Body) (before, after string) {
	if b.Kind != trace.Opaque || h.Kind != trace.Opaque || b.Text == "" || h.Text == "" {
		return preview(b), preview(h)
	}
	x, y := []rune(b.Text), []rune(h.Text)
	same := 0
	for same < min(len(x), len(y)) && x[same] == y[same] {
		same++
	}
	const lead = 40
	if same <= lead {
		return preview(b), preview(h)
	}
	cut := func(r []rune) string { return "..." + shorten(string(r[same-lead:])) }
	return cut(x), cut(y)
}
