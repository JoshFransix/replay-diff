package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestCommandExitCodes(t *testing.T) {
	cases := map[string]struct {
		args []string
		code int
		want string
	}{
		"no command":      {nil, exitFailed, "Usage"},
		"unknown command": {[]string{"replay"}, exitFailed, `unknown command "replay"`},
		"help":            {[]string{"--help"}, exitClean, "Usage"},
		"run help":        {[]string{"run", "-h"}, exitClean, "-fail-on"},
		"no base":         {[]string{"run"}, exitFailed, "--base is required"},
		"bad level":       {[]string{"run", "--base", "main", "--fail-on", "huge"}, exitFailed, "low, medium or high"},
		"extra argument":  {[]string{"run", "--base", "main", "other"}, exitFailed, "unexpected argument"},
		"not a repo":      {[]string{"run", "--base", "main", "--repo", t.TempDir()}, exitFailed, "not a git repository"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			if code := command(context.Background(), c.args, &out, &out); code != c.code {
				t.Errorf("exit code %d, want %d", code, c.code)
			}
			if !strings.Contains(out.String(), c.want) {
				t.Errorf("output %q does not mention %q", out.String(), c.want)
			}
		})
	}
}
