package gomod

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"dario.cat/mergo"
	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/builders/base"
	"github.com/goreleaser/goreleaser/v2/internal/builders/golang"
	"github.com/goreleaser/goreleaser/v2/internal/logext"
	"github.com/goreleaser/goreleaser/v2/internal/redact"
	"github.com/goreleaser/goreleaser/v2/internal/retryx"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"golang.org/x/mod/modfile"
)

// ErrReplaceWithProxy happens when the configuration has gomod.proxy enabled,
// and the go.mod file contains replace directives.
//
// Replaces does not work with proxying, nor with go installs,
// and are made for development only.
var ErrReplaceWithProxy = errors.New("cannot use the go.mod replace directive with go mod proxy enabled")

type CheckGoModPipe struct{}

func (CheckGoModPipe) String() string { return "checking go.mod" }
func (CheckGoModPipe) Skip(ctx *context.Context) bool {
	return ctx.ModulePath == "" || !ctx.Config.GoMod.Proxy
}

// Run the ReplaceCheckPipe.
func (CheckGoModPipe) Run(ctx *context.Context) error {
	for i := range ctx.Config.Builds {
		build := &ctx.Config.Builds[i]
		if build.Builder != "" && build.Builder != "go" {
			continue
		}
		path := goModPath(ctx, build)
		mod, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("could not check %q: %w", path, err)
		}
		file, err := modfile.Parse(path, mod, nil)
		if err != nil {
			return fmt.Errorf("could not parse %q: %w", path, err)
		}
		for _, replace := range file.Replace {
			log.Warnf(
				"your %[2]s file has %[1]s directive in it, and go mod proxying is enabled - "+
					"this does not work, and you need to either disable it or remove the %[1]s directive",
				logext.Keyword("replace"),
				logext.Keyword("go.mod"),
			)
			log.Warnf("the offending line is %s", logext.Keyword(formatReplace(replace)))
			if ctx.Snapshot {
				// only warn on snapshots
				break
			}
			return ErrReplaceWithProxy
		}
	}

	return nil
}

func goModPath(ctx *context.Context, build *config.Build) string {
	dir := build.UnproxiedDir
	if dir == "" {
		dir = ctx.Config.GoMod.Dir
	}
	if dir == "" {
		dir = build.Dir
	}
	if dir == "" {
		dir = "."
	}

	for {
		path := filepath.Join(dir, "go.mod")
		if _, err := os.Stat(path); err == nil || !errors.Is(err, os.ErrNotExist) {
			return path
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return path
		}
		dir = parent
	}
}

func formatReplace(replace *modfile.Replace) string {
	oldPath := replace.Old.Path
	if replace.Old.Version != "" {
		oldPath += " " + replace.Old.Version
	}
	newPath := replace.New.Path
	if replace.New.Version != "" {
		newPath += " " + replace.New.Version
	}
	return strings.TrimSpace(fmt.Sprintf("replace %s => %s", oldPath, newPath))
}

// ProxyPipe for gomod proxy.
type ProxyPipe struct{}

func (ProxyPipe) String() string { return "proxying go module" }

func (ProxyPipe) Skip(ctx *context.Context) bool {
	return ctx.ModulePath == "" || !ctx.Config.GoMod.Proxy || ctx.Snapshot
}

// Run the ProxyPipe.
func (ProxyPipe) Run(ctx *context.Context) error {
	for i := range ctx.Config.Builds {
		build := &ctx.Config.Builds[i]
		if build.Builder != "" && build.Builder != "go" {
			continue
		}
		if err := proxyBuild(ctx, build); err != nil {
			return err
		}
	}

	return nil
}

const goModTpl = `module {{ .BuildID }}`

// ErrProxy happens when something goes wrong while proxying the current go module.
type ErrProxy struct {
	err       error
	details   string
	retriable bool
}

func newErrProxy(err error) error {
	return newDetailedErrProxy(err, "")
}

func newDetailedErrProxy(err error, details string) error {
	return ErrProxy{
		err:       err,
		details:   details,
		retriable: isRetriableProxyOutput(details),
	}
}

func (e ErrProxy) Error() string {
	out := fmt.Sprintf("failed to proxy module: %v", e.err)
	if e.details != "" {
		return fmt.Sprintf("%s: %s", out, e.details)
	}
	return out
}

func (e ErrProxy) Unwrap() error {
	return e.err
}

func proxyBuild(ctx *context.Context, build *config.Build) error {
	mainPackage := path.Join(ctx.ModulePath, build.Main)
	if strings.HasSuffix(build.Main, ".go") {
		pkg := path.Dir(build.Main)
		log.Warnf("guessing package of '%s' to be '%s', if this is incorrect, setup 'build.%s.main' to be the correct package", build.Main, pkg, build.ID)
		mainPackage = path.Join(ctx.ModulePath, pkg)
	}
	template := tmpl.New(ctx).WithExtraFields(tmpl.Fields{
		"Main":    mainPackage,
		"BuildID": build.ID,
	})

	log.Infof("proxying %s@%s to build %s", ctx.ModulePath, ctx.Git.CurrentTag, mainPackage)

	mod, err := template.Apply(goModTpl)
	if err != nil {
		return newErrProxy(err)
	}

	dir := filepath.Join(ctx.Config.Dist, "proxy", build.ID)

	log.Debugf("creating needed files")

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return newErrProxy(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o666); err != nil {
		return newErrProxy(err)
	}

	if err := copyGoSum("go.sum", filepath.Join(dir, "go.sum")); err != nil {
		return newErrProxy(err)
	}

	log.Debugf("tidying")
	proxyEnv := append(ctx.Env.Strings(), ctx.Config.GoMod.Env...)
	if err := runGo(ctx, ctx.Config.GoMod.GoBinary, dir, proxyEnv, false, "get", ctx.ModulePath+"@"+ctx.Git.CurrentTag); err != nil {
		return err
	}

	log.Debugf("downloading modules")
	if err := prefetchDeps(ctx, build, dir, mainPackage); err != nil {
		return err
	}

	build.UnproxiedMain = build.Main
	build.UnproxiedDir = build.Dir
	build.Main = mainPackage
	build.Dir = dir
	return nil
}

func prefetchDeps(ctx *context.Context, build *config.Build, dir, mainPackage string) error {
	targets := build.Targets
	if len(targets) == 0 {
		defaulted, err := golang.Default.WithDefaults(*build)
		if err != nil {
			return newErrProxy(err)
		}
		targets = defaulted.Targets
	}
	if ctx.Partial {
		partialTarget := golang.Default.FixTarget(ctx.PartialTarget)
		if slices.Contains(targets, partialTarget) {
			targets = []string{partialTarget}
		} else {
			targets = nil
		}
	}

	for _, target := range targets {
		parsed, err := golang.Default.Parse(target)
		if err != nil {
			return newErrProxy(err)
		}
		t := parsed.(golang.Target)

		details, err := buildDetailsForTarget(ctx, *build, t)
		if err != nil {
			return newErrProxy(err)
		}

		ext := targetExt(target, build.BuildDetails)
		opts, err := base.OptionsForTarget(ctx, *build, t, ext)
		if err != nil {
			return newErrProxy(err)
		}
		a := targetArtifact(t, *build, opts.Name, opts.Path, opts.Ext)

		env := slices.Clone(ctx.Env.Strings())
		tpl := tmpl.New(ctx).WithBuildOptions(*opts).WithEnvS(env).WithArtifact(a)
		tenv, err := base.TemplateEnv(details.Env, tpl)
		if err != nil {
			return newErrProxy(err)
		}
		env = append(env, tenv...)
		env = append(env, targetEnv(t)...)
		tpl = tpl.WithEnvS(env)

		args := []string{"list", "-e", "-f", "{{with .Error}}{{.Err}}{{end}}", "-deps"}
		flags, err := tpl.Slice(details.Flags, tmpl.NonEmpty())
		if err != nil {
			return newErrProxy(err)
		}
		for i := 0; i < len(flags); i++ {
			switch {
			case strings.HasPrefix(flags[i], "-tags="), strings.HasPrefix(flags[i], "--tags="):
				args = append(args, flags[i])
			case (flags[i] == "-tags" || flags[i] == "--tags") && i+1 < len(flags):
				args = append(args, flags[i], flags[i+1])
				i++
			}
		}
		if len(details.Tags) > 0 {
			tags, err := tpl.Slice(details.Tags, tmpl.NonEmpty())
			if err != nil {
				return newErrProxy(err)
			}
			if len(tags) > 0 {
				args = append(args, "-tags="+strings.Join(tags, ","))
			}
		}
		args = append(args, mainPackage)

		goBinary := ctx.Config.GoMod.GoBinary
		if build.Tool != "" {
			goBinary, err = tmpl.New(ctx).WithBuildOptions(*opts).Apply(build.Tool)
			if err != nil {
				return newErrProxy(err)
			}
		}

		if err := runGo(ctx, goBinary, dir, env, true, args...); err != nil {
			return err
		}
	}
	return nil
}

func buildDetailsForTarget(ctx *context.Context, build config.Build, target golang.Target) (config.BuildDetails, error) {
	for _, o := range build.BuildDetailsOverrides {
		overrideTarget, err := tmpl.New(ctx).Apply(overrideBuildTarget(o))
		if err != nil {
			return build.BuildDetails, err
		}
		if target.Target != golang.Default.FixTarget(overrideTarget) {
			continue
		}
		dets := config.BuildDetails{
			Buildmode: build.Buildmode,
			Ldflags:   build.Ldflags,
			Tags:      build.Tags,
			Flags:     build.Flags,
			Asmflags:  build.Asmflags,
			Gcflags:   build.Gcflags,
		}
		if err := mergo.Merge(&dets, o.BuildDetails, mergo.WithOverride); err != nil {
			return build.BuildDetails, err
		}
		dets.Env = slices.Concat(build.Env, o.Env)
		return dets, nil
	}
	return build.BuildDetails, nil
}

func overrideBuildTarget(o config.BuildDetailsOverride) string {
	target := o.Goos + "_" + o.Goarch
	if extra := o.Goamd64 + o.Go386 + o.Goarm + o.Goarm64 + o.Gomips + o.Goppc64 + o.Goriscv64; extra != "" {
		target += "_" + extra
	}
	return target
}

func targetExt(target string, details config.BuildDetails) string {
	isWin := strings.Contains(target, "windows")
	switch details.Buildmode {
	case "c-shared":
		if strings.Contains(target, "darwin") {
			return ".dylib"
		}
		if isWin {
			return ".dll"
		}
		if strings.Contains(target, "wasm") {
			return ".wasm"
		}
		return ".so"
	case "c-archive":
		if isWin {
			return ".lib"
		}
		return ".a"
	}
	if strings.Contains(target, "wasm") {
		return ".wasm"
	}
	if isWin {
		return ".exe"
	}
	return ""
}

func targetArtifact(t golang.Target, build config.Build, name, artPath, ext string) *artifact.Artifact {
	typ := artifact.Binary
	switch build.Buildmode {
	case "c-archive":
		typ = artifact.CArchive
	case "c-shared":
		if !strings.Contains(t.Target, "wasm") {
			typ = artifact.CShared
		}
	}
	a := &artifact.Artifact{
		Type:      typ,
		Path:      artPath,
		Name:      name,
		Goos:      t.Goos,
		Goarch:    t.Goarch,
		Goamd64:   t.Goamd64,
		Go386:     t.Go386,
		Goarm:     t.Goarm,
		Goarm64:   t.Goarm64,
		Gomips:    t.Gomips,
		Goppc64:   t.Goppc64,
		Goriscv64: t.Goriscv64,
		Target:    t.Target,
		Extra: map[string]any{
			artifact.ExtraBinary:  strings.TrimSuffix(filepath.Base(name), ext),
			artifact.ExtraExt:     ext,
			artifact.ExtraID:      build.ID,
			artifact.ExtraBuilder: "go",
		},
	}
	if t.Abi != "" {
		a.Extra["Abi"] = t.Abi
	}
	return a
}

func targetEnv(t golang.Target) []string {
	goarm := t.Goarm
	if t.Abi != "" {
		goarm += "," + t.Abi
	}
	return []string{
		"GOOS=" + t.Goos,
		"GOARCH=" + t.Goarch,
		"GOAMD64=" + t.Goamd64,
		"GO386=" + t.Go386,
		"GOARM=" + goarm,
		"GOARM64=" + t.Goarm64,
		"GOMIPS=" + t.Gomips,
		"GOMIPS64=" + t.Gomips,
		"GOPPC64=" + t.Goppc64,
		"GORISCV64=" + t.Goriscv64,
	}
}

func runGo(ctx *context.Context, goBinary, dir string, env []string, retryOnOutput bool, args ...string) error {
	return retryx.Do(
		ctx,
		ctx.Config.Retry,
		func() error {
			cmd := exec.CommandContext(ctx, goBinary, args...)
			cmd.Dir = dir
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			rawOut := string(out)
			retriable := isRetriableProxyOutput(rawOut)
			if err != nil || (retryOnOutput && retriable) {
				if err == nil {
					err = errors.New("transient module download error")
				}
				redactEnv := slices.Concat(os.Environ(), cmd.Env)
				return ErrProxy{
					err:       redact.Error(err, redactEnv),
					details:   redact.String(rawOut, redactEnv),
					retriable: retriable,
				}
			}
			return nil
		},
		isProxyRetriable,
	)
}

func copyGoSum(src, dst string) error {
	r, err := os.OpenFile(src, os.O_RDONLY, 0o666)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer r.Close()

	w, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer w.Close()

	_, err = io.Copy(w, r)
	return err
}

func isProxyRetriable(err error) bool {
	var e ErrProxy
	return errors.As(err, &e) && e.retriable
}

func isRetriableProxyOutput(out string) bool {
	if strings.Contains(out, "404 Not Found") {
		return true
	}
	if retryx.IsNetworkError(errors.New(out)) {
		return true
	}
	if strings.Contains(out, "stream error:") && strings.Contains(out, "INTERNAL_ERROR") {
		return true
	}
	return strings.Contains(out, "http2: server sent GOAWAY") ||
		strings.Contains(out, "http2: client connection lost") ||
		strings.Contains(out, "unexpected EOF") ||
		strings.Contains(out, ": EOF") ||
		strings.Contains(out, "429 Too Many Requests") ||
		strings.Contains(out, "500 Internal Server Error") ||
		strings.Contains(out, "502 Bad Gateway") ||
		strings.Contains(out, "503 Service Unavailable") ||
		strings.Contains(out, "504 Gateway Timeout") ||
		strings.Contains(out, "wsarecv: an existing connection was forcibly closed")
}
