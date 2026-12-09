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

	"github.com/caarlos0/log"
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
	if err := runGo(ctx, dir, proxyEnv, false, "get", ctx.ModulePath+"@"+ctx.Git.CurrentTag); err != nil {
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
	baseEnv := slices.Concat(ctx.Env.Strings(), ctx.Config.GoMod.Env, renderEnv(ctx, build.Env))
	envs := [][]string{baseEnv}
	for _, override := range build.BuildDetailsOverrides {
		if len(override.Env) == 0 {
			continue
		}
		overrideEnv := slices.Concat(baseEnv, renderEnv(ctx, override.Env))
		if override.Goos != "" {
			overrideEnv = append(overrideEnv, "GOOS="+override.Goos)
		}
		if override.Goarch != "" {
			overrideEnv = append(overrideEnv, "GOARCH="+override.Goarch)
		}
		envs = append(envs, overrideEnv)
	}

	args := []string{"list", "-e", "-f", "{{with .Error}}{{.Err}}{{end}}", "-deps", mainPackage}
	for _, env := range envs {
		if err := runGo(ctx, dir, env, true, args...); err != nil {
			return err
		}
	}
	return nil
}

func renderEnv(ctx *context.Context, env []string) []string {
	t := tmpl.New(ctx)
	out := make([]string, 0, len(env))
	for _, e := range env {
		if rendered, err := t.Apply(e); err == nil {
			out = append(out, rendered)
		}
	}
	return out
}

func runGo(ctx *context.Context, dir string, env []string, retryOnOutput bool, args ...string) error {
	return retryx.Do(
		ctx,
		ctx.Config.Retry,
		func() error {
			cmd := exec.CommandContext(ctx, ctx.Config.GoMod.GoBinary, args...)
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
