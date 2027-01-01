package finding

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
)

type Level int

const (
	Low Level = iota + 1
	Medium
	High
)

var levels = map[Level]string{Low: "low", Medium: "medium", High: "high"}

func (l Level) String() string { return levels[l] }

func ParseLevel(s string) (Level, error) {
	for l, name := range levels {
		if name == s {
			return l, nil
		}
	}
	return 0, fmt.Errorf("level %q must be low, medium or high", s)
}

type Type string

const (
	NoStart       Type = "no_start"
	NoResponse    Type = "no_response"
	ServerError   Type = "server_error"
	StatusChanged Type = "status_changed"
	AccessOpened  Type = "access_opened"
	TypeChanged   Type = "content_type_changed"
	BodyEmpty     Type = "body_empty"
	BodyChanged   Type = "body_changed"
	FieldMissing  Type = "field_missing"
	FieldNull     Type = "field_null"
	FieldAdded    Type = "field_added"
	ValueChanged  Type = "value_changed"
	LengthChanged Type = "length_changed"

	QueryCount     Type = "query_count"
	QueryFailed    Type = "query_failed"
	QueriesChanged Type = "queries_changed"
	WritesChanged  Type = "writes_changed"
	CallCount      Type = "call_count"
	MailCount      Type = "mail_count"
)

type Finding struct {
	Type     Type
	Level    Level
	Scenario string
	Step     int
	Request  string
	// Path is where the change is: a place in a body with list positions replaced by *,
	// a query, a call or a recipient.
	Path    string
	Message string
	Before  string
	After   string
	// Places counts how many times the same finding came up in this step.
	Places int
}

// ID does not depend on values or commits, so an accepted change keeps its ID when
// the pull request is updated.
func (f Finding) ID() string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%d\x00%s", f.Type, f.Scenario, f.Step, f.Path))
	return "RD-" + hex.EncodeToString(sum[:])[:6]
}

// Group merges findings with the same ID and puts the most serious first.
func Group(all []Finding) []Finding {
	var out []Finding
	at := map[string]int{}
	for _, f := range all {
		f.Places = max(f.Places, 1)
		if i, ok := at[f.ID()]; ok {
			out[i].Places += f.Places
			continue
		}
		at[f.ID()] = len(out)
		out = append(out, f)
	}
	slices.SortStableFunc(out, func(a, b Finding) int {
		return cmp.Or(
			cmp.Compare(b.Level, a.Level),
			strings.Compare(a.Scenario, b.Scenario),
			cmp.Compare(a.Step, b.Step),
			strings.Compare(a.Path, b.Path),
		)
	})
	return out
}

func AtLeast(all []Finding, level Level) int {
	n := 0
	for _, f := range all {
		if f.Level >= level {
			n++
		}
	}
	return n
}
