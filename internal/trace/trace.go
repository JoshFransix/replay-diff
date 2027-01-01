package trace

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/JoshFransix/replay-diff/internal/gateway"
)

const Schema = 1

const maxText = 64 << 10

type Trace struct {
	Run          Run
	Startups     []Startup
	Steps        []Step
	StartFailure *StartFailure
}

type Run struct {
	Schema int    `json:"schema"`
	Side   string `json:"side"`
	Commit string `json:"commit"`
	// Background is the work this side does when nobody asks for anything.
	Background []string `json:"background,omitempty"`
}

// StartFailure means the app never became ready, so later steps were not played.
type StartFailure struct {
	Reason string `json:"reason"`
	Logs   string `json:"logs,omitempty"`
	// NotPlayed names the scenarios that were given up because of this.
	NotPlayed []string `json:"not_played,omitempty"`
}

// Startup is what the app did while it started, before the first step.
type Startup struct {
	Scenario string  `json:"scenario"`
	Outside  Outside `json:"outside"`
}

// Outside is what the app did towards other services.
type Outside struct {
	Calls     []Call          `json:"calls,omitempty"`
	Queries   []gateway.Query `json:"queries,omitempty"`
	Mails     []Mail          `json:"mails,omitempty"`
	Lookups   []string        `json:"lookups,omitempty"`
	Problems  []string        `json:"problems,omitempty"`
	Unsettled bool            `json:"unsettled,omitempty"`
}

type Call struct {
	Method  string              `json:"method,omitempty"`
	URL     string              `json:"url"`
	Headers map[string][]string `json:"headers,omitempty"`
	Body    Body                `json:"body"`
	Status  int                 `json:"status,omitempty"`
	Stubbed bool                `json:"stubbed,omitempty"`
	Error   string              `json:"error,omitempty"`

	Background bool `json:"background,omitempty"`
}

func NewOutside(a gateway.Activity, s *Scrubber) Outside {
	out := Outside{Unsettled: a.Unsettled}
	for _, p := range a.Problems {
		out.Problems = append(out.Problems, s.Text(p))
	}
	for _, q := range a.Queries {
		out.Queries = append(out.Queries, gateway.Query{SQL: s.Text(q.SQL), Rows: q.Rows, Error: s.Text(q.Error), Background: q.Background})
	}
	for _, m := range a.Mails {
		out.Mails = append(out.Mails, newMail(m, s))
	}
	for _, name := range a.Lookups {
		out.Lookups = append(out.Lookups, s.Text(name))
	}
	for _, c := range a.Calls {
		out.Calls = append(out.Calls, Call{
			Method: c.Method, URL: s.Text(c.URL), Headers: s.Headers(c.Headers),
			Body: NewBody(c.Body, c.Headers.Get("Content-Type"), s), Status: c.Status, Stubbed: c.Stubbed, Error: s.Text(c.Error), Background: c.Background,
		})
	}
	return out
}

type Step struct {
	Scenario string `json:"scenario"`
	Index    int    `json:"index"`
	// Name is the request as written in the scenario, before saved values are
	// filled in. It is the same on both sides.
	Name       string    `json:"name"`
	Request    Request   `json:"request"`
	Response   *Response `json:"response,omitempty"`
	Error      string    `json:"error,omitempty"`
	Skipped    string    `json:"skipped,omitempty"`
	Outside    Outside   `json:"outside"`
	DurationMS int64     `json:"duration_ms"`
}

type Request struct {
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Headers map[string][]string `json:"headers,omitempty"`
	Body    Body                `json:"body"`
}

type Response struct {
	Status  int                 `json:"status"`
	Headers map[string][]string `json:"headers,omitempty"`
	Body    Body                `json:"body"`
}

const (
	Empty  = "empty"
	JSON   = "json"
	Opaque = "opaque"
)

type Body struct {
	Kind string `json:"kind"`
	Type string `json:"type,omitempty"`
	JSON any    `json:"json,omitempty"`
	Text string `json:"text,omitempty"`
	Size int    `json:"size,omitempty"`
	// SHA256 is taken after saved values are hidden, so it is equal on both sides
	// when only a generated token differs.
	SHA256 string `json:"sha256,omitempty"`
}

func NewBody(raw []byte, contentType string, s *Scrubber) Body {
	media, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		media = strings.ToLower(strings.TrimSpace(contentType))
	}
	if len(raw) == 0 {
		return Body{Kind: Empty, Type: media}
	}
	if media == "application/json" || strings.HasSuffix(media, "+json") {
		if v, err := DecodeJSON(raw); err == nil {
			return Body{Kind: JSON, Type: media, JSON: s.Value(v)}
		}
	}
	b := Body{Kind: Opaque, Type: media, Size: len(raw)}
	if utf8.Valid(raw) {
		text := s.Text(string(raw))
		if len(text) <= maxText {
			b.Text = text
		}
		raw = []byte(SameSaved(text))
	}
	sum := sha256.Sum256(raw)
	b.SHA256 = hex.EncodeToString(sum[:])
	return b
}

// DecodeJSON keeps numbers as written, so large ids survive.
func DecodeJSON(raw []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more data after the JSON value")
	}
	return v, nil
}

type line struct {
	Type         string        `json:"type"`
	Run          *Run          `json:"run,omitempty"`
	Startup      *Startup      `json:"startup,omitempty"`
	Step         *Step         `json:"step,omitempty"`
	StartFailure *StartFailure `json:"start_failure,omitempty"`
}

func Write(w io.Writer, t *Trace) error {
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	run := t.Run
	run.Schema = Schema
	if err := e.Encode(line{Type: "run", Run: &run}); err != nil {
		return err
	}
	for i := range t.Startups {
		if err := e.Encode(line{Type: "startup", Startup: &t.Startups[i]}); err != nil {
			return err
		}
	}
	for i := range t.Steps {
		if err := e.Encode(line{Type: "step", Step: &t.Steps[i]}); err != nil {
			return err
		}
	}
	if t.StartFailure != nil {
		return e.Encode(line{Type: "start_failure", StartFailure: t.StartFailure})
	}
	return nil
}

func Read(r io.Reader) (*Trace, error) {
	d := json.NewDecoder(bufio.NewReader(r))
	d.UseNumber()
	t := &Trace{}
	for n := 1; ; n++ {
		var l line
		if err := d.Decode(&l); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("event %d: %w", n, err)
		}
		if n == 1 {
			if l.Type != "run" || l.Run == nil {
				return nil, errors.New("the first event must describe the run")
			}
			if l.Run.Schema != Schema {
				return nil, fmt.Errorf("trace uses schema %d, this release reads schema %d", l.Run.Schema, Schema)
			}
			t.Run = *l.Run
			continue
		}
		switch {
		case l.Type == "startup" && l.Startup != nil:
			t.Startups = append(t.Startups, *l.Startup)
		case l.Type == "step" && l.Step != nil:
			t.Steps = append(t.Steps, *l.Step)
		case l.Type == "start_failure" && l.StartFailure != nil:
			t.StartFailure = l.StartFailure
		default:
			return nil, fmt.Errorf("event %d has unknown type %q", n, l.Type)
		}
	}
	if t.Run.Schema == 0 {
		return nil, errors.New("trace is empty")
	}
	return t, nil
}

func WriteFile(path string, t *Trace) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(Write(f, t), f.Close())
}

func ReadFile(path string) (*Trace, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	t, err := Read(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return t, nil
}
