package play

import (
	"fmt"
	"strconv"
	"strings"
)

// jsonPath covers the part of JSONPath that names exactly one value:
// $.data.items[0].id and $['odd key'].
type jsonPath struct {
	text string
	keys []any
}

func (p *jsonPath) UnmarshalYAML(unmarshal func(any) error) error {
	var s string
	if err := unmarshal(&s); err != nil {
		return err
	}
	parsed, err := parsePath(s)
	if err != nil {
		return err
	}
	*p = parsed
	return nil
}

func parsePath(s string) (jsonPath, error) {
	bad := func(why string) (jsonPath, error) {
		return jsonPath{}, fmt.Errorf("path %q: %s", s, why)
	}
	rest, ok := strings.CutPrefix(s, "$")
	if !ok {
		return bad("must start with $")
	}
	p := jsonPath{text: s}
	for rest != "" {
		if name, ok := strings.CutPrefix(rest, "."); ok {
			end := strings.IndexAny(name, ".[")
			if end < 0 {
				end = len(name)
			}
			if end == 0 || name[:end] == "*" {
				return bad("needs a field name after each dot")
			}
			p.keys = append(p.keys, name[:end])
			rest = name[end:]
			continue
		}
		if quoted, ok := strings.CutPrefix(rest, "['"); ok {
			name, after, found := strings.Cut(quoted, "']")
			if !found {
				return bad("has an unclosed ['")
			}
			p.keys = append(p.keys, name)
			rest = after
			continue
		}
		if index, ok := strings.CutPrefix(rest, "["); ok {
			digits, after, found := strings.Cut(index, "]")
			n, err := strconv.Atoi(digits)
			if !found || err != nil || n < 0 {
				return bad("needs a list position such as [0]")
			}
			p.keys = append(p.keys, n)
			rest = after
			continue
		}
		return bad("expected . or [ after " + strings.TrimSuffix(s, rest))
	}
	return p, nil
}

func (p jsonPath) lookup(v any) (any, bool) {
	for _, key := range p.keys {
		switch key := key.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				return nil, false
			}
			if v, ok = m[key]; !ok {
				return nil, false
			}
		case int:
			list, ok := v.([]any)
			if !ok || key >= len(list) {
				return nil, false
			}
			v = list[key]
		}
	}
	return v, true
}
