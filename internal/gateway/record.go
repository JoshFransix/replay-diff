package gateway

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/JoshFransix/replay-diff/internal/sqltext"
)

// Activity is what the app did towards other services since the last drain.
type Activity struct {
	Calls   []Call   `json:"calls,omitempty"`
	Queries []Query  `json:"queries,omitempty"`
	Mails   []Mail   `json:"mails,omitempty"`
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
	// Background means the app also does this when nobody asks for anything.
	Background bool `json:"background,omitempty"`
}

// Query is one execution, not one prepared statement.
type Query struct {
	SQL        string `json:"sql"`
	Rows       int64  `json:"rows"`
	Error      string `json:"error,omitempty"`
	Background bool   `json:"background,omitempty"`
}

func queryKey(sql string) string { return sqltext.Normalize(sql) }

// CallKey names a call without its query, which often holds values that change.
func CallKey(method, url string) string {
	address, _, _ := strings.Cut(url, "?")
	return method + " " + address
}

type recorder struct {
	// own holds the names of our services. Looking one of them up is not news.
	own []string

	mu         sync.Mutex
	now        Activity
	open       int
	last       time.Time
	name       string
	background map[string]bool
	// seen counts keys while learn is watching, and is nil otherwise.
	seen map[string]int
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

func (r *recorder) mail(m Mail)      { r.change(func() { r.now.Mails = append(r.now.Mails, m) }) }
func (r *recorder) problem(p string) { r.change(func() { r.now.Problems = add(r.now.Problems, p) }) }

func (r *recorder) isBackground(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.background[key]
}

// note stores something that has a key. Background work does not hold up a step.
func (r *recorder) note(key string, store func(background bool)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen != nil {
		r.seen[key]++
	}
	background := r.background[key]
	store(background)
	if !background {
		r.last = time.Now()
	}
}

func (r *recorder) call(c Call) {
	r.note(CallKey(c.Method, c.URL), func(b bool) {
		c.Background = b
		r.now.Calls = append(r.now.Calls, c)
	})
}

func (r *recorder) query(q Query) {
	r.note(queryKey(q.SQL), func(b bool) {
		q.Background = b
		r.now.Queries = append(r.now.Queries, q)
	})
}

func (r *recorder) lookup(name string) {
	if slices.Contains(r.own, name) {
		return
	}
	r.note(name, func(b bool) {
		r.name = name
		if !b {
			r.now.Lookups = add(r.now.Lookups, name)
		}
	})
}

func (r *recorder) lastLookup() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.name
}

func add(list []string, v string) []string {
	if slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}

// settle waits until nothing is open and nothing happened for the quiet time. It
// returns with the lock held.
func (r *recorder) settle(ctx context.Context, quiet, limit time.Duration) bool {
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
			return settled
		}
		r.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// drain waits for the app to settle, then returns the record and clears it.
func (r *recorder) drain(ctx context.Context, quiet, limit time.Duration) Activity {
	settled := r.settle(ctx, quiet, limit)
	defer r.mu.Unlock()
	out := r.now
	out.Unsettled = !settled && limit > 0
	r.now = Activity{}
	return out
}

// learn watches the app while nobody sends it anything. Whatever it does then is
// background work, such as polling a queue. The record is kept for the next drain.
func (r *recorder) learn(ctx context.Context, quiet, limit, watch time.Duration) []string {
	settled := r.settle(ctx, quiet, limit)
	r.seen = map[string]int{}
	r.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-time.After(watch):
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	// An app that never settled may still be starting. Then once is not enough, or a
	// query it runs only at startup would be left out of every step.
	least := 1
	if !settled {
		least = 2
	}
	if r.background == nil {
		r.background = map[string]bool{}
	}
	for key, n := range r.seen {
		if n >= least {
			r.background[key] = true
		}
	}
	r.seen = nil
	for i, q := range r.now.Queries {
		r.now.Queries[i].Background = r.background[queryKey(q.SQL)]
	}
	for i, c := range r.now.Calls {
		r.now.Calls[i].Background = r.background[CallKey(c.Method, c.URL)]
	}
	return slices.Sorted(maps.Keys(r.background))
}
