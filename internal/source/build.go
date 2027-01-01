package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

type Image struct {
	Dir        string
	Context    string
	Dockerfile string
	Tag        string
	Label      string
}

// Build uses the docker command and not the API. Only the command handles
// .dockerignore, registry logins and everything a current Dockerfile may contain.
func Build(ctx context.Context, i Image) error {
	dir := filepath.Join(i.Dir, i.Context)
	cmd := exec.CommandContext(ctx, "docker", "build",
		"--progress", "plain",
		"--file", filepath.Join(dir, i.Dockerfile),
		"--label", i.Label,
		"--tag", i.Tag,
		dir)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, exec.ErrNotFound):
		return errors.New("the docker command is not installed or not on PATH")
	case err != nil:
		return fmt.Errorf("docker build failed: %w\n%s", err, tail(out.String(), 30))
	}
	return nil
}

// Pull fetches an image unless it is already here.
func Pull(ctx context.Context, image string) error {
	if exec.CommandContext(ctx, "docker", "image", "inspect", image).Run() == nil {
		return nil
	}
	out, err := exec.CommandContext(ctx, "docker", "pull", "--quiet", image).CombinedOutput()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("pull %s: %w\n%s", image, err, tail(string(out), 10))
	}
	return nil
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
