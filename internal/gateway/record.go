package gateway

import (
	"net/http"
	"slices"
	"sync"
)

// Activity is what the app did towards the outside since the last drain.
type Activity struct {
	Calls   []Call   `json:"calls,omitempty"`
	Lookups []string `json:"lookups,omitempty"`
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

type recorder struct {
	mu  sync.Mutex
	now Activity
}

func (r *recorder) call(c Call) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now.Calls = append(r.now.Calls, c)
}

func (r *recorder) lookup(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(r.now.Lookups, name) {
		r.now.Lookups = append(r.now.Lookups, name)
	}
}

func (r *recorder) drain() Activity {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.now
	r.now = Activity{}
	return out
}
