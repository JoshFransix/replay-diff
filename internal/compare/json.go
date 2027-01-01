package compare

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/JoshFransix/replay-diff/internal/finding"
	"github.com/JoshFransix/replay-diff/internal/trace"
)

const maxEvidence = 200

var plainKey = regexp.MustCompile(`^[A-Za-z_][\w-]*$`)

// Each place carries two paths: exact for the evidence, general (positions
// replaced by *) so the same change in every list item becomes one finding.
type place struct{ exact, general string }

func (p place) key(k string) place {
	part := "." + k
	if !plainKey.MatchString(k) {
		part = "['" + k + "']"
	}
	return place{p.exact + part, p.general + part}
}

func (p place) index(i int) place {
	return place{fmt.Sprintf("%s[%d]", p.exact, i), p.general + "[*]"}
}

type jsonDiff struct {
	subject

	findings []finding.Finding
}

func (d *jsonDiff) add(t finding.Type, l finding.Level, at place, message, before, after string) {
	d.findings = append(d.findings, finding.Finding{
		Type: t, Level: l, Path: at.general, Message: d.message("%s", message), Before: before, After: after,
	})
}

func (d *jsonDiff) walk(at place, base, head any) {
	if head == nil && base != nil {
		d.add(finding.FieldNull, finding.High, at, d.verb+"s null for "+at.exact, show(base), "null")
		return
	}
	switch b := base.(type) {
	case map[string]any:
		if h, ok := head.(map[string]any); ok {
			d.objects(at, b, h)
			return
		}
	case []any:
		if h, ok := head.([]any); ok {
			d.lists(at, b, h)
			return
		}
	}
	if !equal(base, head) {
		message := "changed the value of " + at.exact
		if base != nil && kind(base) != kind(head) {
			message = fmt.Sprintf("changed %s from %s to %s", at.exact, kind(base), kind(head))
		}
		d.add(finding.ValueChanged, finding.Medium, at, message, show(base), show(head))
	}
}

func (d *jsonDiff) objects(at place, base, head map[string]any) {
	for _, k := range sortedKeys(base) {
		if h, ok := head[k]; ok {
			d.walk(at.key(k), base[k], h)
		} else {
			d.add(finding.FieldMissing, finding.High, at.key(k), "no longer "+d.verb+"s "+at.key(k).exact, show(base[k]), "missing")
		}
	}
	for _, k := range sortedKeys(head) {
		if _, ok := base[k]; !ok {
			d.add(finding.FieldAdded, finding.Low, at.key(k), "now also "+d.verb+"s "+at.key(k).exact, "missing", show(head[k]))
		}
	}
}

func (d *jsonDiff) lists(at place, base, head []any) {
	if len(base) != len(head) {
		d.add(finding.LengthChanged, finding.Medium, at,
			fmt.Sprintf("%ss %d items in %s, it used to %s %d", d.verb, len(head), at.exact, d.verb, len(base)), show(base), show(head))
	}
	for i := range min(len(base), len(head)) {
		d.walk(at.index(i), base[i], head[i])
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func equal(a, b any) bool {
	switch a := a.(type) {
	case string:
		b, ok := b.(string)
		return ok && trace.SameSaved(a) == trace.SameSaved(b)
	case json.Number:
		b, ok := b.(json.Number)
		return ok && equalNumbers(string(a), string(b))
	case bool:
		return a == b
	case nil:
		return b == nil
	}
	return false
}

// 1, 1.0 and 1e0 are the same number. Two integers are compared as text, because
// large ids do not fit a float.
func equalNumbers(a, b string) bool {
	if a == b {
		return true
	}
	if !strings.ContainsAny(a, ".eE") && !strings.ContainsAny(b, ".eE") {
		return false
	}
	x, errX := strconv.ParseFloat(a, 64)
	y, errY := strconv.ParseFloat(b, 64)
	return errX == nil && errY == nil && x == y
}

func kind(v any) string {
	switch v.(type) {
	case string:
		return "text"
	case json.Number:
		return "a number"
	case bool:
		return "true or false"
	case []any:
		return "a list"
	case map[string]any:
		return "an object"
	}
	return "null"
}

func show(v any) string {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return fmt.Sprint(v)
	}
	return shorten(strings.TrimSpace(b.String()))
}

func shorten(s string) string {
	r := []rune(s)
	if len(r) <= maxEvidence {
		return s
	}
	return string(r[:maxEvidence]) + "..."
}
