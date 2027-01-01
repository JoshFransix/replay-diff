package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-yaml"

	"github.com/JoshFransix/replay-diff/internal/gateway"
)

const (
	Tool = "replay-diff"
	File = Tool + ".yml"
)

type Config struct {
	Version int    `yaml:"version"`
	App     App    `yaml:"app"`
	Limits  Limits `yaml:"limits"`

	Outbound []Outbound `yaml:"outbound"`
}

// Outbound is a prepared answer for a call the app makes to another service.
type Outbound struct {
	Match   string  `yaml:"match"`
	Respond Respond `yaml:"respond"`
}

type Respond struct {
	Status  int               `yaml:"status"`
	Headers map[string]string `yaml:"headers"`
	JSON    any               `yaml:"json"`
	Text    string            `yaml:"text"`
}

type App struct {
	Build Build             `yaml:"build"`
	Port  int               `yaml:"port"`
	Ready Ready             `yaml:"ready"`
	Env   map[string]string `yaml:"env"`
}

type Build struct {
	Context    string `yaml:"context"`
	Dockerfile string `yaml:"dockerfile"`
}

type Ready struct {
	Path    string        `yaml:"path"`
	Timeout time.Duration `yaml:"timeout"`
}

type Limits struct {
	Scenario time.Duration `yaml:"scenario"`
	Run      time.Duration `yaml:"run"`
	Memory   Bytes         `yaml:"memory"`
}

type Bytes int64

func (b *Bytes) UnmarshalYAML(raw []byte) error {
	s := strings.ToLower(strings.Trim(strings.TrimSpace(string(raw)), `"'`))
	units := map[string]int64{"k": 1 << 10, "m": 1 << 20, "g": 1 << 30}
	digits, unit := s, int64(1)
	if s != "" && units[s[len(s)-1:]] != 0 {
		digits, unit = s[:len(s)-1], units[s[len(s)-1:]]
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || n <= 0 || n > math.MaxInt64/unit {
		return fmt.Errorf("size %q is not valid, use a form like 512m or 2g", s)
	}
	*b = Bytes(n * unit)
	return nil
}

func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("no config at %s, create one or pass --config", path)
		}
		return nil, err
	}
	c, err := Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func Parse(raw []byte) (*Config, error) {
	if err := rejectPlanned(raw); err != nil {
		return nil, err
	}
	c := &Config{
		App: App{
			Build: Build{Context: ".", Dockerfile: "Dockerfile"},
			Ready: Ready{Path: "/", Timeout: 60 * time.Second},
		},
		Limits: Limits{Scenario: 60 * time.Second, Run: 15 * time.Minute, Memory: 2 << 30},
	}
	if err := yaml.NewDecoder(bytes.NewReader(raw), yaml.Strict()).Decode(c); err != nil {
		return nil, err
	}
	return c, c.validate()
}

// These keys are part of the format but the engine does not act on them yet.
// Ignoring them would report on an app that was set up differently than asked.
func rejectPlanned(raw []byte) error {
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	for _, key := range []string{"workers", "services", "compare", "reset"} {
		if _, ok := doc[key]; ok {
			return fmt.Errorf("%s is not supported yet, remove it to run", key)
		}
	}
	if app, ok := doc["app"].(map[string]any); ok {
		for _, key := range []string{"migrate", "seed"} {
			if _, ok := app[key]; ok {
				return fmt.Errorf("app.%s is not supported yet, remove it to run", key)
			}
		}
	}
	return nil
}

func (c *Config) validate() error {
	switch {
	case c.Version != 1:
		return fmt.Errorf("version is %d, this release reads version 1", c.Version)
	case c.App.Port < 1 || c.App.Port > 65535:
		return fmt.Errorf("app.port is %d, set the port the app listens on", c.App.Port)
	case !filepath.IsLocal(c.App.Build.Context):
		return fmt.Errorf("app.build.context %q must be inside the repository", c.App.Build.Context)
	case !filepath.IsLocal(c.App.Build.Dockerfile):
		return fmt.Errorf("app.build.dockerfile %q must be inside the build context", c.App.Build.Dockerfile)
	case !strings.HasPrefix(c.App.Ready.Path, "/"):
		return fmt.Errorf("app.ready.path %q must start with /", c.App.Ready.Path)
	case c.App.Ready.Timeout <= 0:
		return errors.New("app.ready.timeout must be above zero")
	case c.Limits.Scenario <= 0 || c.Limits.Run <= 0:
		return errors.New("limits.scenario and limits.run must be above zero")
	}
	stubs, err := c.Stubs()
	if err != nil {
		return err
	}
	_, err = gateway.Ports(stubs)
	return err
}

func (c *Config) Stubs() ([]gateway.Stub, error) {
	stubs := make([]gateway.Stub, len(c.Outbound))
	for i, o := range c.Outbound {
		s, err := gateway.ParseMatch(o.Match)
		if err != nil {
			return nil, fmt.Errorf("outbound %d: %w", i+1, err)
		}
		r := o.Respond
		if r.JSON != nil && r.Text != "" {
			return nil, fmt.Errorf("outbound %d: respond takes json or text, not both", i+1)
		}
		if r.Status == 0 {
			r.Status = 200
		}
		if r.Status < 200 || r.Status > 599 {
			return nil, fmt.Errorf("outbound %d: status %d must be between 200 and 599", i+1, r.Status)
		}
		s.Status, s.Body, s.Headers = r.Status, []byte(r.Text), map[string]string{}
		if r.JSON != nil {
			if s.Body, err = json.Marshal(r.JSON); err != nil {
				return nil, fmt.Errorf("outbound %d: %w", i+1, err)
			}
			s.Headers["Content-Type"] = "application/json"
		}
		for k, v := range r.Headers {
			s.Headers[http.CanonicalHeaderKey(k)] = v
		}
		stubs[i] = s
	}
	return stubs, nil
}
