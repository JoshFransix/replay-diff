package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type Repo struct {
	Root   string
	gitDir string
}

func Open(ctx context.Context, dir string) (*Repo, error) {
	root, err := git(ctx, dir, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("%s is not a git repository: %w", dir, err)
	}
	gitDir, err := git(ctx, dir, nil, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	return &Repo{Root: filepath.FromSlash(root), gitDir: gitDir}, nil
}

func (r *Repo) Resolve(ctx context.Context, rev string) (string, error) {
	if rev == "" || strings.HasPrefix(rev, "-") {
		return "", fmt.Errorf("%q is not a commit", rev)
	}
	sha, err := git(ctx, r.Root, nil, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("commit %q is not in this clone, fetch it first", rev)
	}
	return sha, nil
}

func (r *Repo) MergeBase(ctx context.Context, a, b string) (string, error) {
	sha, err := git(ctx, r.Root, nil, "merge-base", a, b)
	if err != nil {
		return "", fmt.Errorf("no common ancestor for %.7s and %.7s, a shallow clone needs its full history fetched", a, b)
	}
	return sha, nil
}

// Export writes the files of one commit to dest through a private index. The user's
// index, working tree and hooks are not involved, and unlike git archive it does not
// drop files marked export-ignore.
func (r *Repo) Export(ctx context.Context, sha, dest string) error {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "replay-diff-index-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}
	at := []string{"--git-dir", r.gitDir, "--work-tree", dest}

	if _, err := git(ctx, dest, env, append(at, "read-tree", sha)...); err != nil {
		return fmt.Errorf("read commit %.7s: %w", sha, err)
	}
	files, err := git(ctx, dest, env, append(at, "ls-files", "--stage")...)
	if err != nil {
		return fmt.Errorf("list files of %.7s: %w", sha, err)
	}
	for line := range strings.Lines(files) {
		if strings.HasPrefix(line, "160000 ") {
			_, path, _ := strings.Cut(strings.TrimSpace(line), "\t")
			return fmt.Errorf("commit %.7s has a submodule at %s, submodules are not supported yet", sha, path)
		}
	}
	if _, err := git(ctx, dest, env, append(at, "checkout-index", "--all")...); err != nil {
		return fmt.Errorf("check out %.7s: %w", sha, err)
	}
	return nil
}

func git(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
