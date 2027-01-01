package config

import (
	"strings"
	"testing"
	"time"
)

func TestParseDefaultsAndOverrides(t *testing.T) {
	c, err := Parse([]byte(`
version: 1
app:
  port: 8080
  ready: { path: /health, timeout: 90s }
  env: { APP_ENV: testing, WORKERS: 2 }
limits: { memory: 512m }
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.App.Ready.Timeout != 90*time.Second || c.App.Ready.Path != "/health" {
		t.Errorf("ready = %+v", c.App.Ready)
	}
	if c.App.Build.Context != "." || c.App.Build.Dockerfile != "Dockerfile" {
		t.Errorf("build = %+v", c.App.Build)
	}
	if c.Limits.Memory != 512<<20 || c.Limits.Scenario != time.Minute || c.Limits.Run != 15*time.Minute {
		t.Errorf("limits = %+v", c.Limits)
	}
	if c.App.Env["WORKERS"] != "2" {
		t.Errorf("env = %v", c.App.Env)
	}
}

func TestParseRejects(t *testing.T) {
	cases := map[string]struct{ yaml, want string }{
		"unknown key":      {"version: 1\napp: { port: 80, prot: 81 }", "prot"},
		"planned key":      {"version: 1\napp: { port: 80 }\nservices: { db: {} }", "services is not supported yet"},
		"planned app key":  {"version: 1\napp: { port: 80, migrate: make db }", "app.migrate is not supported yet"},
		"wrong version":    {"version: 2\napp: { port: 80 }", "version is 2"},
		"no port":          {"version: 1", "app.port"},
		"escaping context": {"version: 1\napp: { port: 80, build: { context: ../other } }", "inside the repository"},
		"bad size":         {"version: 1\napp: { port: 80 }\nlimits: { memory: lots }", "not valid"},
		"size overflow":    {"version: 1\napp: { port: 80 }\nlimits: { memory: 9223372036854775807g }", "not valid"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(c.yaml))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want it to mention %q", err, c.want)
			}
		})
	}
}
