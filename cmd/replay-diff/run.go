package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/JoshFransix/replay-diff/internal/compare"
	"github.com/JoshFransix/replay-diff/internal/config"
	"github.com/JoshFransix/replay-diff/internal/finding"
	"github.com/JoshFransix/replay-diff/internal/gateway"
	"github.com/JoshFransix/replay-diff/internal/play"
	"github.com/JoshFransix/replay-diff/internal/report"
	"github.com/JoshFransix/replay-diff/internal/side"
	"github.com/JoshFransix/replay-diff/internal/source"
	"github.com/JoshFransix/replay-diff/internal/trace"
)

const cleanupLimit = 30 * time.Second

type options struct {
	repo, base, head, config, out string
	failOn                        finding.Level
}

func parseRun(args []string, stderr io.Writer) (options, error) {
	o := options{failOn: finding.Medium}
	f := flag.NewFlagSet("run", flag.ContinueOnError)
	f.SetOutput(stderr)
	f.StringVar(&o.base, "base", "", "branch or commit to compare against")
	f.StringVar(&o.head, "head", "HEAD", "commit with the change")
	f.StringVar(&o.repo, "repo", ".", "path to the git repository")
	f.StringVar(&o.config, "config", "", "config file (default "+config.File+" in the repository root)")
	f.StringVar(&o.out, "out", "", "folder for the traces (default .replay-diff in the repository root)")
	f.Func("fail-on", "lowest level that makes the exit code 1: low, medium or high (default medium)", func(s string) (err error) {
		o.failOn, err = finding.ParseLevel(s)
		return err
	})
	if err := f.Parse(args); err != nil {
		return o, err
	}
	if f.NArg() > 0 {
		return o, fmt.Errorf("unexpected argument %q", f.Arg(0))
	}
	if o.base == "" {
		return o, errors.New("--base is required, for example --base main")
	}
	return o, nil
}

type version struct{ name, commit, image string }

func run(ctx context.Context, o options, stdout, stderr io.Writer) (found bool, err error) {
	repo, err := source.Open(ctx, o.repo)
	if err != nil {
		return false, err
	}
	if o.config == "" {
		o.config = filepath.Join(repo.Root, config.File)
	}
	cfg, err := config.Load(o.config)
	if err != nil {
		return false, err
	}
	scenarios, err := play.LoadDir(filepath.Join(repo.Root, config.Tool, "scenarios"))
	if err != nil {
		return false, err
	}
	base, head, err := commits(ctx, repo, o)
	if err != nil {
		return false, err
	}

	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, cfg.Limits.Run)
	defer cancel()
	defer func() {
		if errors.Is(err, context.DeadlineExceeded) && parent.Err() == nil {
			err = fmt.Errorf("it passed limits.run, which is %s", cfg.Limits.Run)
		}
	}()

	docker, err := side.Connect(ctx)
	if err != nil {
		return false, err
	}
	defer docker.Close()
	runID := newRunID()
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
		defer cancel()
		if e := docker.Cleanup(clean, runID); e != nil {
			fmt.Fprintf(stderr, "could not remove everything, look for the Docker label %s: %v\n", side.Label(runID), e)
		}
	}()

	versions := []version{{name: "base", commit: base}, {name: "head", commit: head}}
	if err := build(ctx, repo, cfg, runID, versions, stderr); err != nil {
		return false, err
	}
	gate, err := buildGateway(ctx, cfg, runID)
	if err != nil {
		return false, err
	}
	specs := make([]side.Spec, len(versions))
	for i, v := range versions {
		specs[i] = side.Spec{
			RunID: runID, Name: v.name, Image: v.image, App: cfg.App, Memory: int64(cfg.Limits.Memory), Gateway: gate,
			Quiet: cfg.Limits.Quiet, Settle: cfg.Limits.Settle,
		}
	}
	failed, err := prepareData(ctx, docker, cfg, specs, stderr)
	if err != nil {
		return false, err
	}
	traces, err := playAll(ctx, docker, cfg, specs, versions, failed, scenarios, stderr)
	if err != nil {
		return false, err
	}
	result, err := compareSaved(repo, o.out, traces)
	if err != nil {
		return false, err
	}
	if err := report.Terminal(stdout, result); err != nil {
		return false, err
	}
	return finding.AtLeast(result.Findings, o.failOn) > 0, nil
}

func commits(ctx context.Context, repo *source.Repo, o options) (base, head string, err error) {
	tip, err := repo.Resolve(ctx, o.base)
	if err != nil {
		return "", "", err
	}
	if head, err = repo.Resolve(ctx, o.head); err != nil {
		return "", "", err
	}
	if base, err = repo.MergeBase(ctx, tip, head); err != nil {
		return "", "", err
	}
	if base == head && tip != head {
		return "", "", fmt.Errorf("%.7s is already part of %s, there is nothing to compare", head, o.base)
	}
	return base, head, nil
}

func build(ctx context.Context, repo *source.Repo, cfg *config.Config, runID string, versions []version, stderr io.Writer) error {
	tmp, err := os.MkdirTemp("", "replay-diff-source-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for i := range versions {
		v := &versions[i]
		v.image = side.ImageTag(runID, v.name)
		dir := filepath.Join(tmp, v.name)
		if err := repo.Export(ctx, v.commit, dir); err != nil {
			return err
		}
		fmt.Fprintf(stderr, "Building %s from %.7s\n", v.name, v.commit)
		err := source.Build(ctx, source.Image{
			Dir:        dir,
			Context:    cfg.App.Build.Context,
			Dockerfile: cfg.App.Build.Dockerfile,
			Tag:        v.image,
			Label:      side.Label(runID),
		})
		if err != nil {
			return fmt.Errorf("build %s: %w", v.name, err)
		}
	}
	return nil
}

func buildGateway(ctx context.Context, cfg *config.Config, runID string) (side.Gateway, error) {
	g := side.Gateway{Image: side.ImageTag(runID, "gateway")}
	var err error
	if g.Stubs, err = cfg.Stubs(); err != nil {
		return g, err
	}
	if g.MailPorts, err = cfg.MailPorts(); err != nil {
		return g, err
	}
	g.Services = slices.Sorted(maps.Keys(cfg.Services))
	if g.CA, err = gateway.NewCA(); err != nil {
		return g, err
	}
	if err := source.BuildGateway(ctx, g.Image, side.Label(runID)); err != nil {
		return g, fmt.Errorf("build the gateway: %w", err)
	}
	return g, nil
}

// prepareData returns a StartError when only head's migrations failed. That is a
// finding, not a failed run.
func prepareData(ctx context.Context, docker *side.Docker, cfg *config.Config, specs []side.Spec, stderr io.Writer) (*side.StartError, error) {
	db, err := cfg.Database()
	if err != nil || db == nil {
		return nil, err
	}
	fmt.Fprintf(stderr, "Preparing the database with %s\n", db.Image)
	if err := source.Pull(ctx, db.Image); err != nil {
		return nil, err
	}
	err = docker.PrepareDatabases(ctx, &specs[0], &specs[1], *db)
	var failed *side.StartError
	if errors.As(err, &failed) && failed.Side == "head" {
		return failed, nil
	}
	return nil, err
}

func playAll(ctx context.Context, docker *side.Docker, cfg *config.Config, specs []side.Spec, versions []version, failed *side.StartError, scenarios []play.Scenario, stderr io.Writer) ([]*trace.Trace, error) {
	key := trace.NewKey()
	traces := make([]*trace.Trace, len(versions))
	for i, v := range versions {
		traces[i] = &trace.Trace{Run: trace.Run{Side: v.name, Commit: v.commit}}
	}
	headFailed := func(e *side.StartError, scenario string) {
		traces[1].StartFailure = &trace.StartFailure{Reason: e.Reason, Logs: e.Logs}
		traces[1].Startups = append(traces[1].Startups, trace.Startup{
			Scenario: scenario, Outside: trace.NewOutside(e.Activity, trace.NewScrubber(key)),
		})
	}
	if failed != nil {
		headFailed(failed, "migrations")
	}
	for n, s := range scenarios {
		if f := traces[1].StartFailure; f != nil {
			f.NotPlayed = append(f.NotPlayed, s.Name)
			continue
		}
		for i, v := range versions {
			fmt.Fprintf(stderr, "Playing %q on %s\n", s.Name, v.name)
			if db := specs[i].Database; db != nil {
				if err := db.Reset(ctx); err != nil {
					return nil, fmt.Errorf("reset %s: %w", v.name, err)
				}
			}
			app, err := docker.Start(ctx, specs[i])
			var failed *side.StartError
			if errors.As(err, &failed) && v.name == "head" {
				headFailed(failed, s.Name)
				continue
			}
			if err != nil {
				return nil, err
			}
			if n == 0 && cfg.Limits.Idle > 0 {
				if specs[i].Background, err = app.Record.Learn(ctx, cfg.Limits.Idle); err != nil {
					return nil, err
				}
				traces[i].Run.Background = specs[i].Background
			}
			played, err := play.Play(ctx, s, app.Target, app.Record, cfg.Limits.Scenario, key)
			if err != nil {
				return nil, err
			}
			traces[i].Startups = append(traces[i].Startups, played.Startup)
			traces[i].Steps = append(traces[i].Steps, played.Steps...)
			if err := app.Stop(ctx); err != nil {
				return nil, err
			}
		}
	}
	return traces, nil
}

// The comparison reads the files it just wrote. A trace that cannot be read back
// should fail here and not in a later replay.
func compareSaved(repo *source.Repo, out string, traces []*trace.Trace) (*compare.Result, error) {
	if out == "" {
		out = filepath.Join(repo.Root, "."+config.Tool)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	// Keeps the traces out of the user's commits without touching their own .gitignore.
	if err := os.WriteFile(filepath.Join(out, ".gitignore"), []byte("*\n"), 0o644); err != nil {
		return nil, err
	}
	read := make([]*trace.Trace, len(traces))
	for i, t := range traces {
		path := filepath.Join(out, t.Run.Side+".jsonl")
		if err := trace.WriteFile(path, t); err != nil {
			return nil, err
		}
		var err error
		if read[i], err = trace.ReadFile(path); err != nil {
			return nil, err
		}
	}
	return compare.Traces(read[0], read[1])
}

func newRunID() string {
	b := make([]byte, 5)
	rand.Read(b)
	return hex.EncodeToString(b)
}
