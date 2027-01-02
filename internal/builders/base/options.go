package base

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/build"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

// OptionsForTarget resolves the binary name and output path for a parsed target.
func OptionsForTarget(ctx *context.Context, cfg config.Build, target build.Target, ext string) (*build.Options, error) {
	opts := build.Options{Target: target, Ext: ext}
	bin, err := tmpl.New(ctx).WithBuildOptions(opts).Apply(cfg.Binary)
	if err != nil {
		return nil, err
	}

	opts.Name = bin + ext
	dir := fmt.Sprintf("%s_%s", cfg.ID, target)
	noUnique, err := tmpl.New(ctx).Bool(cfg.NoUniqueDistDir)
	if err != nil {
		return nil, err
	}
	if noUnique {
		dir = ""
	}
	opts.Path, err = filepath.Abs(filepath.Join(ctx.Config.Dist, dir, opts.Name))
	if err != nil {
		return nil, err
	}
	return &opts, nil
}

// ClearTargetDir removes everything in dir, the output directory of a target.
// With no_unique_dist_dir it might have files of other builds, so nothing is
// removed.
func ClearTargetDir(ctx *context.Context, cfg config.Build, dir string) error {
	noUnique, err := tmpl.New(ctx).Bool(cfg.NoUniqueDistDir)
	if err != nil || noUnique {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}
