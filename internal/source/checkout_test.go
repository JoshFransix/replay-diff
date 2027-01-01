package source

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type fixture struct {
	t   *testing.T
	dir string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	f := fixture{t, t.TempDir()}
	f.git("init", "-q", "-b", "main")
	f.git("config", "user.name", "Test")
	f.git("config", "user.email", "test@example.test")
	f.git("config", "commit.gpgsign", "false")
	f.git("config", "core.autocrlf", "false")
	return f
}

func (f fixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = f.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f fixture) commit(files map[string]string) string {
	f.t.Helper()
	for name, body := range files {
		path := filepath.Join(f.dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	f.git("add", "-A")
	f.git("commit", "-q", "-m", "change")
	return f.git("rev-parse", "HEAD")
}

func TestExportLeavesTheWorkingTreeAlone(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	first := f.commit(map[string]string{
		"app.txt":        "one\n",
		"tests/seed.sql": "select 1;\n",
		".gitattributes": "tests export-ignore\n",
	})
	f.commit(map[string]string{"app.txt": "two\n"})
	if err := os.WriteFile(filepath.Join(f.dir, "app.txt"), []byte("unsaved work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := f.git("status", "--porcelain")

	r, err := Open(ctx, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "base")
	if err := r.Export(ctx, first, dest); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"app.txt": "one\n", "tests/seed.sql": "select 1;\n"} {
		got, err := os.ReadFile(filepath.Join(dest, name))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}
	if after := f.git("status", "--porcelain"); after != before {
		t.Errorf("status was %q, now %q", before, after)
	}
}

func TestMergeBaseIsNotTheTipOfMain(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	fork := f.commit(map[string]string{"a": "1"})
	f.git("switch", "-q", "-c", "feature")
	head := f.commit(map[string]string{"b": "1"})
	f.git("switch", "-q", "main")
	tip := f.commit(map[string]string{"a": "2"})

	r, err := Open(ctx, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.MergeBase(ctx, tip, head)
	if err != nil || got != fork {
		t.Errorf("merge base = %s, %v, want %s", got, err, fork)
	}
}

func TestResolveRejects(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.commit(map[string]string{"a": "1"})
	r, err := Open(ctx, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, rev := range []string{"", "--all", "missing", "0000000000000000000000000000000000000001"} {
		if sha, err := r.Resolve(ctx, rev); err == nil {
			t.Errorf("%q resolved to %s", rev, sha)
		}
	}
}

func TestExportRefusesSubmodules(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sha := f.commit(map[string]string{"a": "1"})
	f.git("update-index", "--add", "--cacheinfo", "160000,"+sha+",vendor/lib")
	f.git("commit", "-q", "-m", "submodule")
	r, err := Open(ctx, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	err = r.Export(ctx, f.git("rev-parse", "HEAD"), filepath.Join(t.TempDir(), "x"))
	if err == nil || !strings.Contains(err.Error(), "vendor/lib") {
		t.Errorf("error = %v", err)
	}
}
