//go:build docker

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const fixture = "../../testdata/apps/node-orders"

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "replay-diff-bin-")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "replay-diff")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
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

// repository creates a clone with one commit per named change, each on top of the last.
func repository(t *testing.T, changes ...string) (dir string, commits []string) {
	t.Helper()
	dir = t.TempDir()
	must(t, dir, "git", "init", "-q", "-b", "main")
	must(t, dir, "git", "config", "user.name", "Test")
	must(t, dir, "git", "config", "user.email", "test@example.test")
	for _, change := range changes {
		from := filepath.Join(fixture, "app")
		if change != "app" {
			from = filepath.Join(fixture, "changes", change)
		}
		if err := copyOver(dir, from); err != nil {
			t.Fatal(err)
		}
		must(t, dir, "git", "add", "-A")
		must(t, dir, "git", "commit", "-q", "-m", change)
		commits = append(commits, must(t, dir, "git", "rev-parse", "HEAD"))
	}
	return dir, commits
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
		changes []string
		same    bool
		code    int
		want    []string
	}{
		"removed field": {
			changes: []string{"app", "drop-customer"}, code: exitFindings,
			want: []string{
				"2 changes found",
				"High. POST /api/orders no longer returns $.data.customer",
				"High. GET /api/orders/{{order_id}} no longer returns $.data.customer",
				`Before: {"name":"ana"}`,
			},
		},
		"same commit": {
			changes: []string{"app"}, same: true, code: exitClean,
			want: []string{"2 scenarios, 4 requests.", "No changes found."},
		},
		"head does not start": {
			changes: []string{"app", "crash-on-start"}, code: exitFindings,
			want: []string{"High. the app no longer starts: the container exited with code 1", "missing setting PAYMENT_KEY"},
		},
		"base does not start": {
			changes: []string{"app", "crash-on-start", "app"}, code: exitFailed,
			want: []string{"the base app did not start", "missing setting PAYMENT_KEY"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir, commits := repository(t, c.changes...)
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

func TestInterruptCleansUp(t *testing.T) {
	dir, commits := repository(t, "app", "slow-start")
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
