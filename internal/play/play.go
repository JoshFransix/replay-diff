package play

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"

	"github.com/JoshFransix/replay-diff/internal/gateway"
	"github.com/JoshFransix/replay-diff/internal/trace"
)

const maxBody = 32 << 20

// Target is one running side. Requests are addressed to localhost and the port the
// app listens on, and only the dialer knows the real address. Otherwise links the
// app builds from the Host header would differ between sides.
type Target struct {
	Addr string
	Port int
}

// Recorder returns what the app did towards the outside since it was last asked.
type Recorder interface {
	Drain(context.Context) (gateway.Activity, error)
}

type Result struct {
	Startup trace.Startup
	Steps   []trace.Step
}

func (t Target) Client() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{
		Jar: jar,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, network, t.Addr)
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (t Target) URL(path string) string { return fmt.Sprintf("http://localhost:%d%s", t.Port, path) }

type exchange struct {
	method, path  string
	header        http.Header
	body          []byte
	response      *http.Response
	responseBody  []byte
	err           error
	skippedReason string
	duration      time.Duration
	activity      gateway.Activity
}

// Play runs one scenario against one side. A step that fails is part of the result.
// The error means the run cannot go on: ctx ended or the record could not be read.
func Play(ctx context.Context, s Scenario, target Target, rec Recorder, limit time.Duration, key []byte) (*Result, error) {
	startup, err := rec.Drain(ctx)
	if err != nil {
		return nil, err
	}
	scenarioCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	client := target.Client()
	defer client.CloseIdleConnections()

	saved := map[string]any{}
	scrub := trace.NewScrubber(key)
	exchanges := make([]exchange, len(s.Steps))
	skip := ""
	for i, step := range s.Steps {
		if skip != "" {
			exchanges[i] = exchange{method: step.method, path: step.path, skippedReason: skip}
			continue
		}
		x := send(scenarioCtx, client, target, step, saved)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if x.activity, err = rec.Drain(ctx); err != nil {
			return nil, err
		}
		if errors.Is(x.err, context.DeadlineExceeded) {
			x.err = fmt.Errorf("the scenario passed its limit of %s", limit)
		}
		if x.err == nil {
			for name, path := range step.Save {
				v, err := save(x, path)
				if err != nil {
					skip = fmt.Sprintf("step %d could not save %s: %v", i+1, name, err)
					continue
				}
				saved[name] = v
				if text, ok := v.(string); ok {
					scrub.Hide(name, text)
				}
			}
		} else if len(step.Save) > 0 {
			skip = fmt.Sprintf("step %d got no response to save values from", i+1)
		}
		exchanges[i] = x
	}

	out := &Result{
		Startup: trace.Startup{Scenario: s.Name, Outside: trace.NewOutside(startup, scrub)},
		Steps:   make([]trace.Step, len(exchanges)),
	}
	for i, x := range exchanges {
		out.Steps[i] = x.record(s.Name, i+1, s.Steps[i], scrub)
	}
	return out, nil
}

func save(x exchange, path jsonPath) (any, error) {
	body, err := trace.DecodeJSON(x.responseBody)
	if err != nil {
		return nil, fmt.Errorf("the response with status %d is not JSON", x.response.StatusCode)
	}
	v, ok := path.lookup(body)
	if !ok || v == nil {
		return nil, fmt.Errorf("the response with status %d has no value at %s", x.response.StatusCode, path.text)
	}
	return v, nil
}

func send(ctx context.Context, client *http.Client, target Target, step Step, saved map[string]any) exchange {
	x := exchange{method: step.method, path: fill(step.path, saved, escape), header: http.Header{}}
	if step.JSON != nil {
		body, err := json.Marshal(fillValue(step.JSON, saved))
		if err != nil {
			x.err = err
			return x
		}
		x.body = body
		x.header.Set("Content-Type", "application/json")
	}
	x.header.Set("Accept", "application/json, */*;q=0.5")
	for name, v := range step.Headers {
		x.header.Set(name, fill(v, saved, nil))
	}

	req, err := http.NewRequestWithContext(ctx, x.method, target.URL(x.path), bytes.NewReader(x.body))
	if err != nil {
		x.err = err
		return x
	}
	req.Header = x.header
	start := time.Now()
	defer func() { x.duration = time.Since(start) }()
	res, err := client.Do(req)
	if err != nil {
		var wrapped *url.Error
		if errors.As(err, &wrapped) {
			err = wrapped.Err
		}
		x.err = err
		return x
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		x.err = fmt.Errorf("the response was cut off: %w", err)
		return x
	}
	if len(body) > maxBody {
		x.err = fmt.Errorf("the response is larger than %d MB", maxBody>>20)
		return x
	}
	x.response, x.responseBody = res, body
	return x
}

func (x exchange) record(scenario string, index int, step Step, s *trace.Scrubber) trace.Step {
	out := trace.Step{
		Scenario:   scenario,
		Index:      index,
		Name:       step.method + " " + step.path,
		Skipped:    x.skippedReason,
		DurationMS: x.duration.Milliseconds(),
		Outside:    trace.NewOutside(x.activity, s),
		Request: trace.Request{
			Method:  x.method,
			Path:    s.Text(x.path),
			Headers: s.Headers(x.header),
			Body:    trace.NewBody(x.body, x.header.Get("Content-Type"), s),
		},
	}
	if x.err != nil {
		out.Error = s.Text(x.err.Error())
	}
	if x.response != nil {
		out.Response = &trace.Response{
			Status:  x.response.StatusCode,
			Headers: s.Headers(x.response.Header),
			Body:    trace.NewBody(x.responseBody, x.response.Header.Get("Content-Type"), s),
		}
	}
	return out
}

// Valid in both the path and the query, where a plus would mean a space.
func escape(v string) string { return strings.ReplaceAll(url.QueryEscape(v), "+", "%20") }

func fill(text string, saved map[string]any, encode func(string) string) string {
	return placeholder.ReplaceAllStringFunc(text, func(m string) string {
		v := saved[placeholder.FindStringSubmatch(m)[1]]
		s, ok := v.(string)
		if !ok {
			raw, _ := json.Marshal(v)
			s = string(raw)
		}
		if encode != nil {
			return encode(s)
		}
		return s
	})
}

// A JSON string that is only a placeholder takes the saved value with its type,
// so a numeric id is sent as a number.
func fillValue(v any, saved map[string]any) any {
	switch v := v.(type) {
	case string:
		if m := placeholder.FindStringSubmatch(v); m != nil && m[0] == v {
			return saved[m[1]]
		}
		return fill(v, saved, nil)
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = fillValue(v[i], saved)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k := range v {
			out[k] = fillValue(v[k], saved)
		}
		return out
	}
	return v
}
