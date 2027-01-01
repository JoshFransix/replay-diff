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

func TestDatabase(t *testing.T) {
	for in, want := range map[string]Database{
		"{ engine: postgres, version: 17 }":                            {"db", "postgres:17", "app", "app", "app"},
		"{ engine: postgres, version: 17-alpine, name: shop }":         {"db", "postgres:17-alpine", "shop", "app", "app"},
		"{ engine: postgres, image: pgvector/pgvector:pg17, user: u }": {"db", "pgvector/pgvector:pg17", "app", "u", "app"},
	} {
		c, err := Parse([]byte("version: 1\napp: { port: 80 }\nservices: { db: " + in + " }"))
		if err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if got, err := c.Database(); err != nil || *got != want {
			t.Errorf("%s: got %+v, %v", in, got, err)
		}
	}
}

func TestMailNextToDatabase(t *testing.T) {
	c, err := Parse([]byte("version: 1\napp: { port: 80 }\nservices: { mail: { engine: smtp, port: 3025 }, db: { engine: postgres, version: 17 } }"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := c.Database()
	if err != nil || db.Host != "db" {
		t.Errorf("database = %+v, %v", db, err)
	}
	if ports, err := c.MailPorts(); err != nil || len(ports) != 1 || ports[0] != 3025 {
		t.Errorf("ports = %v, %v", ports, err)
	}
}

func TestStubs(t *testing.T) {
	c, err := Parse([]byte(`
version: 1
app: { port: 80 }
outbound:
  - match: POST https://api.stripe.com/v1/charges
    respond: { status: 201, json: { id: ch_test }, headers: { x-request-id: r1 } }
  - match: GET http://payments:3000/health
`))
	if err != nil {
		t.Fatal(err)
	}
	stubs, err := c.Stubs()
	if err != nil {
		t.Fatal(err)
	}
	if s := stubs[0]; s.Status != 201 || string(s.Body) != `{"id":"ch_test"}` || s.Headers["Content-Type"] != "application/json" || s.Headers["X-Request-Id"] != "r1" {
		t.Errorf("first stub = %+v", s)
	}
	if s := stubs[1]; s.Status != 200 || s.Port != 3000 || len(s.Body) != 0 {
		t.Errorf("second stub = %+v", s)
	}
}

func TestParseRejects(t *testing.T) {
	cases := map[string]struct{ yaml, want string }{
		"unknown key":      {"version: 1\napp: { port: 80, prot: 81 }", "prot"},
		"planned key":      {"version: 1\napp: { port: 80 }\nworkers: []", "workers is not supported yet"},
		"other engine":     {"version: 1\napp: { port: 80 }\nservices: { cache: { engine: redis } }", "not supported yet"},
		"two databases":    {"version: 1\napp: { port: 80 }\nservices: { a: { engine: postgres, version: 17 }, b: { engine: postgres, version: 17 } }", "only one database"},
		"mail on web port": {"version: 1\napp: { port: 80 }\nservices: { mail: { engine: smtp, port: 443 } }", "already used"},
		"old database":     {"version: 1\napp: { port: 80 }\nservices: { db: { engine: postgres, version: 12 } }", "13 is the oldest"},
		"no version":       {"version: 1\napp: { port: 80 }\nservices: { db: { engine: postgres } }", "needs a version"},
		"reserved name":    {"version: 1\napp: { port: 80 }\nservices: { db: { engine: postgres, version: 17, name: postgres } }", "used for other work"},
		"unsafe name":      {"version: 1\napp: { port: 80 }\nservices: { db: { engine: postgres, version: 17, name: \"a'b\" } }", "lowercase"},
		"migrate alone":    {"version: 1\napp: { port: 80, migrate: make db }", "need a database"},
		"database port":    {"version: 1\napp: { port: 80 }\nservices: { db: { engine: postgres, version: 17 } }\noutbound: [{ match: GET http://a.test:5432/ }]", "used by the database"},
		"settle too short": {"version: 1\napp: { port: 80 }\nlimits: { quiet: 2s, settle: 1s }", "limits.settle"},
		"bad match":        {"version: 1\napp: { port: 80 }\noutbound: [{ match: api.test }]", "outbound 1: match"},
		"two bodies":       {"version: 1\napp: { port: 80 }\noutbound: [{ match: GET http://a.test/, respond: { json: {}, text: a } }]", "not both"},
		"gateway port":     {"version: 1\napp: { port: 80 }\noutbound: [{ match: GET http://a.test:53/ }]", "used by the gateway"},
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
