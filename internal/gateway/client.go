package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Client talks to the control port of one gateway.
type Client struct {
	Addr  string
	Token string
	// Quiet is how long the app must do nothing before a drain counts as complete,
	// Settle how long to wait for that.
	Quiet  time.Duration
	Settle time.Duration
}

func (c Client) Ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return c.do(ctx, http.MethodGet, "/ready", nil)
}

// Drain waits for the app to settle, then returns what was recorded since the last
// call and clears it.
func (c Client) Drain(ctx context.Context) (Activity, error) {
	ctx, cancel := context.WithTimeout(ctx, c.Settle+30*time.Second)
	defer cancel()
	var a Activity
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf("/drain?quiet=%s&limit=%s", c.Quiet, c.Settle), &a); err != nil {
		return Activity{}, fmt.Errorf("read the gateway record: %w", err)
	}
	return a, nil
}

func (c Client) do(ctx context.Context, method, path string, into any) error {
	req, err := http.NewRequestWithContext(ctx, method, "http://"+c.Addr+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the gateway answered with status %d", res.StatusCode)
	}
	if into == nil {
		_, err = io.Copy(io.Discard, res.Body)
		return err
	}
	return json.NewDecoder(res.Body).Decode(into)
}
