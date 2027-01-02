// Package rust builds rust binaries.
package rust

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/builders/base"
	"github.com/goreleaser/goreleaser/v2/internal/cargo"
	"github.com/goreleaser/goreleaser/v2/internal/elf"
	"github.com/goreleaser/goreleaser/v2/internal/gio"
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
	_ api.Builder           = &Builder{}
	_ api.PreparedBuilder   = &Builder{}
	_ api.ConcurrentBuilder = &Builder{}
	_ api.DependingBuilder  = &Builder{}
)

//nolint:gochecknoinits
func init() {
	api.Register("rust", Default)
}

// Builder is golang builder.
type Builder struct{}

// Dependencies implements build.DependingBuilder.
func (b *Builder) Dependencies() []string {
	return []string{"cargo", "rustup", "cargo-zigbuild", "zig"}
}

// AllowConcurrentBuilds implements build.ConcurrentBuilder.
func (b *Builder) AllowConcurrentBuilds() bool { return false }

// Prepare implements build.PreparedBuilder.
func (b *Builder) Prepare(ctx *context.Context, build config.Build) error {
	for _, target := range build.Targets {
		parsed, err := b.Parse(target)
		if err != nil {
			return err
		}
		t := parsed.(Target)
		var ext string
		switch {
		case t.Arch == "wasm":
			ext = ".wasm"
		case t.Os == "windows":
			ext = ".exe"
		}
		opts, err := base.OptionsForTarget(ctx, build, t, ext)
		if err != nil {
			return err
		}
		env := ctx.Env.Strings()
		tpl := tmpl.New(ctx).
			WithBuildOptions(*opts).
			WithEnvS(env).
			WithArtifact(makeArtifact(build, *opts))
		tenv, _, err := base.TemplateEnv(build.Env, tpl)
		if err != nil {
			return err
		}
		env = append(env, tenv...)

		rustTarget := t.clean()
		if err := base.Exec(ctx, []string{"rustup", "target", "add", rustTarget}, env, build.Dir); err != nil {
			return fmt.Errorf("could not add target %s: %w", rustTarget, err)
		}
	}
	return nil
}

// Parse implements build.Builder.
func (b *Builder) Parse(target string) (api.Target, error) {
	parts := strings.Split(target, "-")
	if len(parts) < 3 {
		return nil, fmt.Errorf("%s is not a valid build target", target)
	}

	t := Target{
		Target: target,
		Os:     parts[2],
		Vendor: parts[1],
		Arch:   convertToGoarch(parts[0]),
	}

	if arm, ok := getArmVersion(parts[0]); ok {
		t.Arm = arm
	}

	if len(parts) > 3 {
		t.Abi = parts[3]
		abi, libc, ok := strings.Cut(t.Abi, ".")
		if ok {
			t.Abi = abi
			t.Libc = libc
		}
	}

	return t, nil
}

// WithDefaults implements build.Builder.
func (b *Builder) WithDefaults(build config.Build) (config.Build, error) {
	if len(build.Targets) == 0 {
		build.Targets = defaultTargets()
	}

	if build.Tool == "" {
		build.Tool = "cargo"
	}

	if build.Command == "" {
		build.Command = "zigbuild"
	}

	if len(build.Flags) == 0 {
		build.Flags = []string{"--release"}
	}

	if build.Dir == "" {
		build.Dir = "."
	}

	if build.Main != "" {
		return build, errors.New("main is not used for rust")
	}

	if err := base.ValidateNonGoConfig(build); err != nil {
		return build, err
	}

	for _, t := range build.Targets {
		if !isValid(t) {
			return build, fmt.Errorf("invalid target: %s", t)
		}
	}

	return build, nil
}

// Build implements build.Builder.
func (b *Builder) Build(ctx *context.Context, build config.Build, options api.Options) error {
	cargot, err := cargo.Open(filepath.Join(build.Dir, "Cargo.toml"))
	if err != nil {
		return err
	}
	// TODO: we should probably parse Cargo.toml and handle this better.
	// Go also has the possibility to build multiple binaries with a single
	// command, and we currently don't support that either.
	// We should build something generic enough for both cases, I think.
	//
	// The flag isn't needed if cargo builds only the root package by default.
	if len(cargot.Workspace.Members) > 0 && !isOnlyRootPackageDefault(cargot) && !isSettingPackage(build.Flags) {
		return fmt.Errorf(
			"you need to specify which workspace to build, please add '--package=[name]' to your build flags, setting name to one of the available workspaces: %v",
			cargot.Workspace.Members,
		)
	}
	t := options.Target.(Target)
	a := makeArtifact(build, options)

	env := []string{}
	env = append(env, ctx.Env.Strings()...)

	tpl := tmpl.New(ctx).
		WithBuildOptions(options).
		WithEnvS(env).
		WithArtifact(a)

	cargo, err := tpl.Apply(build.Tool)
	if err != nil {
		return err
	}

	command := []string{
		cargo,
		build.Command,
		"--target=" + t.Target,
	}

	tenv, tpl, err := base.TemplateEnv(build.Env, tpl)
	if err != nil {
		return err
	}
	env = append(env, tenv...)

	flags, err := tpl.Slice(build.Flags, tmpl.NonEmpty())
	if err != nil {
		return err
	}
	command = append(command, flags...)

	log.WithField("binary", options.Name).
		WithField("target", options.Target.String()).
		Info("building")
	if err := base.Exec(ctx, command, env, build.Dir); err != nil {
		return err
	}

	realPath := filepath.Join(build.Dir, "target", t.clean(), "release", filepath.Base(options.Name))
	if err := gio.Copy(realPath, options.Path); err != nil {
		return err
	}

	if err := base.ChTimes(build, tpl, a); err != nil {
		return err
	}

	if elf.IsDynamicallyLinked(a.Path) {
		a.Extra[artifact.ExtranDynLink] = true
	}

	ctx.Artifacts.Add(a)
	return nil
}

func makeArtifact(build config.Build, options api.Options) *artifact.Artifact {
	t := options.Target.(Target)
	a := &artifact.Artifact{
		Type:   artifact.Binary,
		Path:   options.Path,
		Name:   options.Name,
		Goos:   t.Os,
		Goarch: t.Arch,
		Goarm:  t.Arm,
		Target: t.Target,
		Extra: map[string]any{
			artifact.ExtraBinary:  strings.TrimSuffix(filepath.Base(options.Path), options.Ext),
			artifact.ExtraExt:     options.Ext,
			artifact.ExtraID:      build.ID,
			artifact.ExtraBuilder: "rust",
			keyAbi:                t.Abi,
		},
	}
	if t.Libc != "" {
		a.Extra[keyLibc] = t.Libc
	}
	return a
}

// isOnlyRootPackageDefault reports whether cargo builds the root package of the
// workspace, and nothing else, when no package is selected. That is the case if
// there is one, unless `default-members` selects anything else: other members
// could have a binary with the same name, which would end up in the same path.
func isOnlyRootPackageDefault(cargot cargo.Cargo) bool {
	if cargot.Package.Name == "" {
		return false
	}
	members := cargot.Workspace.DefaultMembers
	if members == nil {
		return true
	}
	return len(members) > 0 && !slices.ContainsFunc(members, func(member string) bool {
		return path.Clean(member) != "."
	})
}

// isSettingPackage reports whether the given flags select a package, in any of
// the forms cargo accepts: `-p foo`, `-pfoo`, `-p=foo`, `--package foo`,
// `--package=foo`, and grouped short flags such as `-rqp=foo`.
func isSettingPackage(flags []string) bool {
	for _, flag := range flags {
		if flag == "--package" || strings.HasPrefix(flag, "--package=") {
			return true
		}
		if strings.HasPrefix(flag, "--") || !strings.HasPrefix(flag, "-") {
			continue
		}
		// Valueless switches may precede -p in a group; any other option
		// takes the rest of the token as its value.
		for _, c := range flag[1:] {
			if c == 'p' {
				return true
			}
			if !strings.ContainsRune("rqvh", c) {
				break
			}
		}
	}
	return false
}
