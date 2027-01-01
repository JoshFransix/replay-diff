package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

	Services map[string]Service `yaml:"services"`
	Outbound []Outbound         `yaml:"outbound"`
}

type Service struct {
	Engine   string `yaml:"engine"`
	Version  string `yaml:"version"`
	Port     int    `yaml:"port"`
	Image    string `yaml:"image"`
	Name     string `yaml:"name"`
	User     string `yaml:"user"`
	Password string `yaml:"password"`
}

// Database is a service with its defaults filled in. Host is the name the app uses.
type Database struct {
	Host, Image, Name, User, Password string
}

// CleanDatabase is the name of the prepared copy that scenarios start from.
const CleanDatabase = "replay_diff_clean"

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
	// Migrate runs on both sides, and on head it runs over the data of base.
	Migrate string `yaml:"migrate"`
	// Seed runs on base only.
	Seed string `yaml:"seed"`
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
	// A step is finished once the app did nothing for Quiet. Settle caps the wait.
	Quiet  time.Duration `yaml:"quiet"`
	Settle time.Duration `yaml:"settle"`
	// Idle is how long the app is watched before the first scenario to learn what it
	// does on its own. Zero turns that off.
	Idle time.Duration `yaml:"idle"`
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
		Limits: Limits{Scenario: 60 * time.Second, Run: 15 * time.Minute, Memory: 2 << 30, Quiet: 250 * time.Millisecond, Settle: 10 * time.Second, Idle: 3 * time.Second},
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
	for _, key := range []string{"workers", "compare", "reset"} {
		if _, ok := doc[key]; ok {
			return fmt.Errorf("%s is not supported yet, remove it to run", key)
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
	if c.Limits.Quiet <= 0 || c.Limits.Settle < c.Limits.Quiet {
		return errors.New("limits.quiet must be above zero and limits.settle at least as long")
	}
	if c.Limits.Idle < 0 {
		return errors.New("limits.idle cannot be negative")
	}
	for host := range c.Services {
		if !hostName.MatchString(host) || host == "app" || host == "localhost" {
			return fmt.Errorf("services.%s cannot be used as a host name", host)
		}
	}
	db, err := c.Database()
	if err != nil {
		return err
	}
	mail, err := c.MailPorts()
	if err != nil {
		return err
	}
	if db == nil && (c.App.Migrate != "" || c.App.Seed != "") {
		return errors.New("app.migrate and app.seed need a database under services")
	}
	stubs, err := c.Stubs()
	if err != nil {
		return err
	}
	ports, err := gateway.Ports(stubs)
	if err != nil {
		return err
	}
	if _, taken := ports[gateway.PostgresPort]; taken && db != nil {
		return fmt.Errorf("outbound port %d is used by the database", gateway.PostgresPort)
	}
	for _, p := range mail {
		if _, taken := ports[p]; taken || p == gateway.EntryPort || p == gateway.ControlPort || p == gateway.PostgresPort {
			return fmt.Errorf("mail port %d is already used for something else", p)
		}
	}
	return nil
}

// MailPorts returns the ports of mail services that set one. The usual mail ports are
// always open.
func (c *Config) MailPorts() ([]int, error) {
	var ports []int
	for host, s := range c.Services {
		if s.Engine != "smtp" || s.Port == 0 {
			continue
		}
		if s.Port < 1 || s.Port > 65535 {
			return nil, fmt.Errorf("services.%s.port %d is not valid", host, s.Port)
		}
		ports = append(ports, s.Port)
	}
	slices.Sort(ports)
	return slices.Compact(ports), nil
}

var (
	hostName   = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
	identifier = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
	pgVersion  = regexp.MustCompile(`^(\d+)[a-z0-9.-]*$`)
)

// Database returns nil when the app has none.
func (c *Config) Database() (*Database, error) {
	var found *Database
	for _, host := range slices.Sorted(maps.Keys(c.Services)) {
		s, at := c.Services[host], "services."+host
		if s.Engine == "smtp" {
			continue
		}
		if s.Engine != "postgres" {
			return nil, fmt.Errorf("%s.engine %q is not supported yet, use postgres or smtp", at, s.Engine)
		}
		if found != nil {
			return nil, fmt.Errorf("%s: only one database is supported for now", at)
		}
		if s.Port != 0 {
			return nil, fmt.Errorf("%s.port cannot be set, the database is always on %d", at, gateway.PostgresPort)
		}
		db := Database{Host: host, Image: s.Image, Name: s.Name, User: s.User, Password: s.Password}
		if db.Image == "" {
			m := pgVersion.FindStringSubmatch(s.Version)
			if m == nil {
				return nil, fmt.Errorf("%s needs a version such as \"17\", or an image", at)
			}
			if major, err := strconv.Atoi(m[1]); err != nil || major < 13 {
				return nil, fmt.Errorf("%s.version is %s, 13 is the oldest that works", at, s.Version)
			}
			db.Image = "postgres:" + s.Version
		}
		for _, v := range []*string{&db.Name, &db.User, &db.Password} {
			if *v == "" {
				*v = "app"
			}
		}
		switch db.Name {
		case "postgres", "template0", "template1", CleanDatabase:
			return nil, fmt.Errorf("%s.name cannot be %s, that database is used for other work", at, db.Name)
		}
		if !identifier.MatchString(db.Name) || !identifier.MatchString(db.User) {
			return nil, fmt.Errorf("%s: name and user may only use lowercase letters, digits and underscores", at)
		}
		found = &db
	}
	return found, nil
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
