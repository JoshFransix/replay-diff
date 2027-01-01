package source

import (
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// BuildGateway packs this very program into an image, so the gateway is always the
// same version as the engine.
func BuildGateway(ctx context.Context, tag, label string) error {
	if runtime.GOOS != "linux" {
		return errors.New("the gateway runs in a Linux container and this is a " + runtime.GOOS + " binary, run Replay Diff on Linux or in WSL 2")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := checkStatic(self); err != nil {
		return err
	}
	raw, err := os.ReadFile(self)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "replay-diff-gateway-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "replay-diff"), raw, 0o755); err != nil {
		return err
	}
	dockerfile := "FROM scratch\nCOPY replay-diff /replay-diff\nENTRYPOINT [\"/replay-diff\"]\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o644); err != nil {
		return err
	}
	return Build(ctx, Image{Dir: dir, Context: ".", Dockerfile: "Dockerfile", Tag: tag, Label: label})
}

// A binary linked against the C library cannot start in an empty image, and the error
// Docker gives for it says only that a file is missing.
func checkStatic(path string) error {
	f, err := elf.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			return fmt.Errorf("%s needs the C library of this machine, install it again with CGO_ENABLED=0", path)
		}
	}
	return nil
}
