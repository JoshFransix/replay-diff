package trace

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Short values are usually ids or counts. Hiding every "42" in a body would
// destroy the evidence and protect nothing.
const minSecretLength = 8

var hiddenHeaders = map[string]bool{
	"Authorization":       true,
	"Proxy-Authorization": true,
	"Cookie":              true,
	"X-Api-Key":           true,
	"X-Auth-Token":        true,
}

var mark = regexp.MustCompile(`\[saved:(\w+):[0-9a-f]{12}\]`)

// Scrubber hides secrets before a trace reaches disk. Both sides of a run share
// one key, so equal secrets still have equal hashes.
type Scrubber struct {
	key     []byte
	secrets []secret
}

type secret struct{ value, mark string }

func NewKey() []byte {
	key := make([]byte, 32)
	rand.Read(key)
	return key
}

func NewScrubber(key []byte) *Scrubber { return &Scrubber{key: key} }

func (s *Scrubber) hash(v string) string {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(v))
	return hex.EncodeToString(m.Sum(nil))[:12]
}

// Hide registers a value a scenario saved. Call it for every saved value before
// scrubbing, because a secret can show up in a step earlier than the one that saved it.
func (s *Scrubber) Hide(name, value string) {
	if len(value) < minSecretLength {
		return
	}
	m := "[saved:" + name + ":" + s.hash(value) + "]"
	for _, v := range []string{value, url.QueryEscape(value), url.PathEscape(value)} {
		if !slices.ContainsFunc(s.secrets, func(x secret) bool { return x.value == v }) {
			s.secrets = append(s.secrets, secret{v, m})
		}
	}
	slices.SortStableFunc(s.secrets, func(a, b secret) int { return len(b.value) - len(a.value) })
}

func (s *Scrubber) Text(v string) string {
	for _, x := range s.secrets {
		v = strings.ReplaceAll(v, x.value, x.mark)
	}
	return v
}

func (s *Scrubber) Value(v any) any {
	switch v := v.(type) {
	case string:
		return s.Text(v)
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = s.Value(v[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k := range v {
			out[s.Text(k)] = s.Value(v[k])
		}
		return out
	}
	return v
}

func (s *Scrubber) Headers(h http.Header) map[string][]string {
	out := make(map[string][]string, len(h))
	for name, values := range h {
		for _, v := range values {
			switch {
			case hiddenHeaders[name]:
				v = "[hidden:" + s.hash(v) + "]"
			case name == "Set-Cookie":
				v = s.cookie(v)
			default:
				v = s.Text(v)
			}
			out[name] = append(out[name], v)
		}
	}
	return out
}

func (s *Scrubber) cookie(v string) string {
	pair, attributes, hasAttributes := strings.Cut(v, ";")
	name, value, _ := strings.Cut(pair, "=")
	out := name + "=[hidden:" + s.hash(value) + "]"
	if hasAttributes {
		out += ";" + attributes
	}
	return out
}

// SameSaved drops the hash from hidden values, so a token that each side
// generated for itself compares as equal.
func SameSaved(v string) string { return mark.ReplaceAllString(v, "[saved:$1]") }
