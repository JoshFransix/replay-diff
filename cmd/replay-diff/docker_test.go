//go:build docker

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/JoshFransix/replay-diff/internal/trace"
)

const (
	fixtures = "../../testdata/apps"
	orders   = "node-orders/app"
	dropped  = "node-orders/changes/drop-customer"
	crashing = "node-orders/changes/crash-on-start"
	slow     = "node-orders/changes/slow-start"
)

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "replay-diff-bin-")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "replay-diff")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func must(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// repository creates a clone with one commit per entry. Each commit copies its folders
// over the files of the one before.
func repository(t *testing.T, commits ...[]string) (dir string, shas []string) {
	t.Helper()
	dir = t.TempDir()
	must(t, dir, "git", "init", "-q", "-b", "main")
	must(t, dir, "git", "config", "user.name", "Test")
	must(t, dir, "git", "config", "user.email", "test@example.test")
	for _, folders := range commits {
		for _, from := range folders {
			if err := copyOver(dir, filepath.Join(fixtures, from)); err != nil {
				t.Fatal(err)
			}
		}
		must(t, dir, "git", "add", "-A")
		must(t, dir, "git", "commit", "-q", "-m", strings.Join(folders, ", "))
		shas = append(shas, must(t, dir, "git", "rev-parse", "HEAD"))
	}
	return dir, shas
}

func copyOver(to, from string) error {
	return filepath.WalkDir(from, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o755)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), raw, 0o644)
	})
}

func resources(t *testing.T) string {
	t.Helper()
	filter := "label=replay-diff.run"
	return must(t, ".", "docker", "ps", "-aq", "--filter", filter) +
		must(t, ".", "docker", "network", "ls", "-q", "--filter", filter) +
		must(t, ".", "docker", "volume", "ls", "-q", "--filter", filter) +
		must(t, ".", "docker", "image", "ls", "-q", "--filter", filter)
}

func exitCode(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return exit.ExitCode()
}

func TestRun(t *testing.T) {
	cases := map[string]struct {
		commits [][]string
		same    bool
		code    int
		want    []string
	}{
		"removed field": {
			commits: [][]string{{orders}, {dropped}}, code: exitFindings,
			want: []string{
				"2 changes found",
				"High. POST /api/orders no longer returns $.data.customer",
				"High. GET /api/orders/{{order_id}} no longer returns $.data.customer",
				`Before: {"name":"ana"}`,
			},
		},
		"same commit": {
			commits: [][]string{{orders}}, same: true, code: exitClean,
			want: []string{"2 scenarios, 4 requests.", "No changes found."},
		},
		"head does not start": {
			commits: [][]string{{orders}, {crashing}}, code: exitFindings,
			want: []string{"High. the app no longer starts: the container exited with code 1", "missing setting PAYMENT_KEY", "signed out visitor is refused: not played"},
		},
		"base does not start": {
			commits: [][]string{{orders}, {crashing}, {orders}}, code: exitFailed,
			want: []string{"the base app did not start", "missing setting PAYMENT_KEY"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir, commits := repository(t, c.commits...)
			head := commits[len(commits)-1]
			base := head
			if !c.same {
				base = commits[len(commits)-2]
			}
			out, err := exec.Command(binary, "run", "--repo", dir, "--base", base, "--head", head).CombinedOutput()
			t.Logf("output:\n%s", out)
			if code := exitCode(t, err); code != c.code {
				t.Errorf("exit code %d, want %d", code, c.code)
			}
			for _, want := range c.want {
				if !strings.Contains(string(out), want) {
					t.Errorf("output does not mention %q", want)
				}
			}
			if left := resources(t); left != "" {
				t.Errorf("left behind: %s", left)
			}
			if status := must(t, dir, "git", "status", "--porcelain"); status != "" {
				t.Errorf("the repository changed: %s", status)
			}
		})
	}
}

func runOnce(t *testing.T, dir, base, head string, code int) string {
	t.Helper()
	out, err := exec.Command(binary, "run", "--repo", dir, "--base", base, "--head", head).CombinedOutput()
	t.Logf("output:\n%s", out)
	if got := exitCode(t, err); got != code {
		t.Fatalf("exit code %d, want %d", got, code)
	}
	return string(out)
}

func readHead(t *testing.T, dir string) *trace.Trace {
	t.Helper()
	head, err := trace.ReadFile(filepath.Join(dir, ".replay-diff", "head.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return head
}

// compareWithItself runs the newest commit against itself and returns what head did.
func compareWithItself(t *testing.T, folders ...string) *trace.Trace {
	t.Helper()
	dir, shas := repository(t, folders)
	runOnce(t, dir, shas[0], shas[0], exitClean)
	return readHead(t, dir)
}

func TestLanguagesTrustTheGateway(t *testing.T) {
	for _, language := range []string{"node", "php", "python", "go", "java", "csharp"} {
		t.Run(language, func(t *testing.T) {
			t.Parallel()
			step := compareWithItself(t, "languages/shared", "languages/"+language).Steps[0]
			if step.Response.Status != 201 {
				t.Errorf("the app answered %d: %+v", step.Response.Status, step.Response.Body)
			}
			if len(step.Outside.Calls) != 1 {
				t.Fatalf("calls = %+v", step.Outside.Calls)
			}
			c := step.Outside.Calls[0]
			body, _ := c.Body.JSON.(map[string]any)
			if c.URL != "https://api.payments.test/v1/charges" || !c.Stubbed || fmt.Sprint(body["amount"]) != "100" {
				t.Errorf("call = %+v", c)
			}
		})
	}
}

func TestAppReachesOnlyTheGateway(t *testing.T) {
	head := compareWithItself(t, "languages/shared", "languages/node", "isolation")
	got := map[string]string{}
	for _, s := range head.Steps {
		if s.Response != nil {
			got[s.Name] = fmt.Sprint(s.Response.Body.JSON)
		}
	}
	for name, want := range map[string]string{
		"GET /unstubbed": "map[status:502]",
		"GET /direct":    "map[reachable:false]",
		"GET /control":   "map[status:403]",
	} {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
	for _, s := range head.Steps {
		if s.Name == "GET /late" && (len(s.Outside.Calls) != 1 || s.Outside.Unsettled) {
			t.Errorf("a call made after the response was not counted under its step: %+v", s.Outside)
		}
	}
}

func queries(s trace.Step) map[string]int {
	count := map[string]int{}
	for _, q := range s.Outside.Queries {
		if !q.Background {
			count[q.SQL]++
		}
	}
	return count
}

func TestPostgresSameCommit(t *testing.T) {
	// The oldest that works and the newest, which moved its data folder.
	for _, version := range []string{"13-alpine", "18-alpine"} {
		t.Run(version, func(t *testing.T) {
			dir, shas := repository(t, []string{"node-shop/app"})
			path := filepath.Join(dir, "replay-diff.yml")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, bytes.ReplaceAll(raw, []byte("17-alpine"), []byte(version)), 0o644); err != nil {
				t.Fatal(err)
			}
			out := runOnce(t, dir, shas[0], shas[0], exitClean)
			for _, want := range []string{"No changes found.", "2 scenarios, 4 requests."} {
				if !strings.Contains(out, want) {
					t.Errorf("output does not mention %q", want)
				}
			}
			if !strings.Contains(out, "- select id from jobs where due < ? order by id") {
				t.Error("the polling query was not recognised as background work")
			}
			if strings.Contains(out, "could not answer or read") {
				t.Error("the recorder had a problem")
			}

			steps := readHead(t, dir).Steps
			if got := queries(steps[0]); got["select * from products order by id"] != 1 || got["select count(*)::int as n from orders where product_id = $1"] != 5 {
				t.Errorf("product list queries = %v", got)
			}
			if got := queries(steps[1]); got["insert into audit (note) values ('order placed')"] != 1 || len(got) != 2 {
				t.Errorf("order queries, one of them after the response = %v", got)
			}
			if mails := steps[1].Outside.Mails; len(mails) != 1 || mails[0].Subject != "Order 1 confirmed" || fmt.Sprint(mails[0].To) != "[ana@example.test]" || len(mails[0].Parts) != 2 {
				t.Errorf("mails = %+v", mails)
			}
			if got := fmt.Sprint(steps[2].Response.Body.JSON); got != "map[statement_timeout:7s]" {
				t.Errorf("database settings were lost in the reset: %s", got)
			}
			if got := fmt.Sprint(steps[3].Response.Body.JSON); got != "map[orders:0]" {
				t.Errorf("the second scenario sees data of the first: %s", got)
			}
			if left := resources(t); left != "" {
				t.Errorf("left behind: %s", left)
			}
		})
	}
}

func TestPostgresMigrations(t *testing.T) {
	t.Run("new column", func(t *testing.T) {
		dir, shas := repository(t, []string{"node-shop/app"}, []string{"node-shop/changes/add-column"})
		out := runOnce(t, dir, shas[0], shas[1], exitClean)
		for _, want := range []string{"1 change found", "Low. GET /products now also returns $[0].sku", "In 5 places"} {
			if !strings.Contains(out, want) {
				t.Errorf("output does not mention %q", want)
			}
		}
	})
	t.Run("broken migration", func(t *testing.T) {
		dir, shas := repository(t, []string{"node-shop/app"}, []string{"node-shop/changes/broken-migration"})
		out := runOnce(t, dir, shas[0], shas[1], exitFindings)
		for _, want := range []string{`High. the app no longer starts: "node migrate.js" exited with code 1`, `the last failed query got 42P07 relation "products" already exists`, "not played"} {
			if !strings.Contains(out, want) {
				t.Errorf("output does not mention %q", want)
			}
		}
		if left := resources(t); left != "" {
			t.Errorf("left behind: %s", left)
		}
	})
}

func TestSideEffects(t *testing.T) {
	const pay = "POST https://api.payments.test/v1/charges"
	for app, want := range map[string][]string{
		"node-shop": {
			"4 changes found",
			"High. POST /orders no longer sends $.currency in its call to " + pay,
			"High. POST /orders sends 2 emails to ana@example.test, it used to send 1",
			"Medium. GET /products runs a new query 5 times",
			"Medium. POST /orders changed the value of $.amount in its call to " + pay,
		},
		"php-shop": {
			"5 changes found",
			"High. POST /orders no longer sends $.currency in its call to " + pay,
			"High. POST /orders sends 2 emails to customer1@example.test, it used to send 1",
			"Medium. POST /orders changed the value of $.amount in its call to " + pay,
			"Medium. GET /orders runs a new query 5 times",
			"Low. GET /orders runs different queries",
		},
	} {
		t.Run(app, func(t *testing.T) {
			t.Parallel()
			dir, shas := repository(t, []string{app + "/app"}, []string{app + "/changes/side-effects"})
			out := runOnce(t, dir, shas[0], shas[1], exitFindings)
			for _, w := range want {
				if !strings.Contains(out, w) {
					t.Errorf("output does not mention %q", w)
				}
			}
			if out := runOnce(t, dir, shas[1], shas[1], exitClean); !strings.Contains(out, "No changes found.") || strings.Contains(out, "could not answer or read") {
				t.Error("the same commit twice is not clean")
			}
		})
	}
}

func TestInterruptCleansUp(t *testing.T) {
	dir, commits := repository(t, []string{orders}, []string{slow})
	cmd := exec.Command(binary, "run", "--repo", dir, "--base", commits[1], "--head", commits[1])
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()

	deadline := time.Now().Add(90 * time.Second)
	for must(t, ".", "docker", "ps", "-q", "--filter", "label=replay-diff.run") == "" {
		if time.Now().After(deadline) {
			t.Fatalf("no container appeared:\n%s", out.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	t.Logf("output:\n%s", out.String())
	if code := exitCode(t, err); code != exitFailed {
		t.Errorf("exit code %d, want %d", code, exitFailed)
	}
	if !strings.Contains(out.String(), "the run was interrupted") {
		t.Error("the output does not say the run was interrupted")
	}
	if left := resources(t); left != "" {
		t.Errorf("left behind: %s", left)
	}
}
