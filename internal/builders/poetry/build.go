// Package poetry provides Python builds using Poetry.
package poetry

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/builders/base"
	"github.com/goreleaser/goreleaser/v2/internal/pyproject"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	api "github.com/goreleaser/goreleaser/v2/pkg/build"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

// Default builder instance.
//
//nolint:gochecknoglobals
var Default = &Builder{}

// type constraints
var (
	_ api.Builder          = &Builder{}
	_ api.DependingBuilder = &Builder{}

	errSetBinary = errors.New("poetry: binary name is set by poetry itself")
	errTargets   = errors.New("poetry: only target supported is 'none-any'")
)

const defaultTarget = "none-any"

//nolint:gochecknoinits
func init() {
	api.Register("poetry", Default)
}

// Builder is golang builder.
type Builder struct{}

// Dependencies implements build.DependingBuilder.
func (b *Builder) Dependencies() []string {
	return []string{"poetry"}
}

// Parse implements build.Builder.
func (b *Builder) Parse(target string) (api.Target, error) {
	if target != defaultTarget {
		log.Warn("poetry only accepts the target 'none-any'")
	}
	return Target{}, nil
}

// Target is the POETRY build target.
type Target struct{}

// Fields implements build.Target.
func (Target) Fields() map[string]string {
	return map[string]string{
		tmpl.KeyOS:   "all",
		tmpl.KeyArch: "all",
	}
}

// String implements fmt.Stringer.
func (Target) String() string {
	return defaultTarget
}

// WithDefaults implements build.Builder.
func (b *Builder) WithDefaults(build config.Build) (config.Build, error) {
	if len(build.Targets) == 0 {
		build.Targets = []string{defaultTarget}
	}

	if build.Tool == "" {
		build.Tool = "poetry"
	}

	if build.Command == "" {
		build.Command = "build"
	}

	if build.Dir == "" {
		build.Dir = "."
	}

	if build.Main != "" {
		return build, errors.New("main is not used for poetry")
	}

	if !build.InternalDefaults.Binary && build.Binary != "" {
		return build, errSetBinary
	}

	if len(build.Targets) > 1 || build.Targets[0] != defaultTarget {
		return build, fmt.Errorf("%w: %s", errTargets, strings.Join(build.Targets, ","))
	}

	if err := base.ValidateNonGoConfig(build, base.WithBuildMode); err != nil {
		return build, err
	}

	return build, nil
}

// Build implements build.Builder.
func (b *Builder) Build(ctx *context.Context, build config.Build, options api.Options) error {
	proj, err := pyproject.Open(filepath.Join(build.Dir, "pyproject.toml"))
	if err != nil {
		return fmt.Errorf("poetry: could not open pyproject.toml: %w", err)
	}

	// options.Path will be dist/projectname-all-all/projectname.

	var buildFlags []string
	var suffix string
	var toArtifact func(string, config.Build, api.Options) *artifact.Artifact
	switch build.Buildmode {
	case "wheel", "":
		buildFlags = []string{"--format", "wheel"}
		suffix = "-none-any.whl"
		toArtifact = wheel
		log.WithField("wheel", proj.Name()).
			WithField("target", options.Target.String()).
			Info("building")
	case "sdist":
		buildFlags = []string{"--format", "sdist"}
		suffix = ".tar.gz"
		toArtifact = sdist
		log.WithField("sdist", proj.Name()).
			WithField("target", options.Target.String()).
			Info("building")
	default:
		return fmt.Errorf("poetry: invalid buildmode %q", build.Buildmode)
	}

	env := []string{}
	env = append(env, ctx.Env.Strings()...)

	tpl := tmpl.New(ctx).
		WithEnvS(env)

	poetrybin, err := tpl.Apply(build.Tool)
	if err != nil {
		return err
	}

	flags, err := tpl.Slice(build.Flags, tmpl.NonEmpty())
	if err != nil {
		return err
	}

	root := filepath.Dir(options.Path)

	// poetry would only clear the directory created below.
	if slices.Contains(flags, "--clean") {
		if err := base.ClearTargetDir(ctx, build, root); err != nil {
			return err
		}
	}

	// Other builds might use the same root, e.g. with no_unique_dist_dir, so
	// this one gets its own directory to tell its files from theirs.
	out, err := os.MkdirTemp(root, "poetry-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(out)

	command := []string{
		poetrybin,
		build.Command,
		"--output", out,
		"--no-ansi",
	}
	command = append(command, buildFlags...)

	tenv, tpl, err := base.TemplateEnv(build.Env, tpl)
	if err != nil {
		return err
	}
	env = append(env, tenv...)
	command = append(command, flags...)

	if err := base.Exec(ctx, command, env, build.Dir); err != nil {
		return err
	}

	name, err := proj.MoveBuilt(out, root, suffix)
	if err != nil {
		return fmt.Errorf("poetry: could not find the built package: %w", err)
	}
	art := toArtifact(name, build, options)

	if err := base.ChTimes(build, tpl, art); err != nil {
		return err
	}

	ctx.Artifacts.Add(art)
	return nil
}

func wheel(name string, build config.Build, options api.Options) *artifact.Artifact {
	return &artifact.Artifact{
		Type:   artifact.PyWheel,
		Name:   name,
		Path:   filepath.Join(filepath.Dir(options.Path), name),
		Goos:   "all",
		Goarch: "all",
		Target: options.Target.String(),
		Extra: map[string]any{
			artifact.ExtraExt:     ".whl",
			artifact.ExtraID:      build.ID,
			artifact.ExtraBuilder: "poetry",
		},
	}
}

func sdist(name string, build config.Build, options api.Options) *artifact.Artifact {
	return &artifact.Artifact{
		Type:   artifact.PySdist,
		Name:   name,
		Path:   filepath.Join(filepath.Dir(options.Path), name),
		Goos:   "all",
		Goarch: "all",
		Target: options.Target.String(),
		Extra: map[string]any{
			artifact.ExtraExt:     ".tar.gz",
			artifact.ExtraID:      build.ID,
			artifact.ExtraBuilder: "poetry",
		},
	}
}
