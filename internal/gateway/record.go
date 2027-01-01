package gateway

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"
)

// Activity is what the app did towards other services since the last drain.
type Activity struct {
	Calls   []Call   `json:"calls,omitempty"`
	Queries []Query  `json:"queries,omitempty"`
	Lookups []string `json:"lookups,omitempty"`
	// Problems are things the gateway saw but could not record properly.
	Problems []string `json:"problems,omitempty"`
	// Unsettled means the app was still busy when the wait ran out, so some of its
	// work may be counted under the next step.
	Unsettled bool `json:"unsettled,omitempty"`
}

type Call struct {
	Method  string      `json:"method,omitempty"`
	URL     string      `json:"url"`
	Headers http.Header `json:"headers,omitempty"`
	Body    []byte      `json:"body,omitempty"`
	Status  int         `json:"status,omitempty"`
	Stubbed bool        `json:"stubbed,omitempty"`
	// Error is set when the call could not be read, for example because the app
	// did not accept the run certificate.
	Error string `json:"error,omitempty"`
}

// Query is one execution, not one prepared statement.
type Query struct {
	SQL   string `json:"sql"`
	Rows  int64  `json:"rows"`
	Error string `json:"error,omitempty"`
}

type recorder struct {
	// own holds the names of our services. Looking one of them up is not news.
	own []string

	mu   sync.Mutex
	now  Activity
	open int
	last time.Time
}

// begin marks the start of something the app waits for. Every begin needs an end.
func (r *recorder) begin() { r.change(func() { r.open++ }) }
func (r *recorder) end()   { r.change(func() { r.open-- }) }

func (r *recorder) change(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f()
	r.last = time.Now()
}

func (r *recorder) call(c Call)      { r.change(func() { r.now.Calls = append(r.now.Calls, c) }) }
func (r *recorder) query(q Query)    { r.change(func() { r.now.Queries = append(r.now.Queries, q) }) }
func (r *recorder) problem(p string) { r.change(func() { r.now.Problems = add(r.now.Problems, p) }) }

func (r *recorder) lookup(name string) {
	if !slices.Contains(r.own, name) {
		r.change(func() { r.now.Lookups = add(r.now.Lookups, name) })
	}
}

func add(list []string, v string) []string {
	if slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}

// drain waits until nothing is open and nothing happened for the quiet time, then
// returns the record and clears it.
func (r *recorder) drain(ctx context.Context, quiet, limit time.Duration) Activity {
	start := time.Now()
	for {
		r.mu.Lock()
		last := r.last
		if last.Before(start) {
			last = start
		}
		now := time.Now()
		settled := r.open == 0 && now.Sub(last) >= quiet
		if settled || now.Sub(start) >= limit || ctx.Err() != nil {
			out := r.now
			out.Unsettled = !settled && limit > 0
			r.now = Activity{}
			r.mu.Unlock()
			return out
		}
		r.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Millisecond):
		}
	}
}
