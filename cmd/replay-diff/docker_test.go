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

// compareWithItself runs the newest commit against itself and returns what head did.
func compareWithItself(t *testing.T, folders ...string) *trace.Trace {
	t.Helper()
	dir, shas := repository(t, folders)
	out, err := exec.Command(binary, "run", "--repo", dir, "--base", shas[0], "--head", shas[0]).CombinedOutput()
	t.Logf("output:\n%s", out)
	if code := exitCode(t, err); code != exitClean {
		t.Fatalf("exit code %d, want %d", code, exitClean)
	}
	head, err := trace.ReadFile(filepath.Join(dir, ".replay-diff", "head.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return head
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
