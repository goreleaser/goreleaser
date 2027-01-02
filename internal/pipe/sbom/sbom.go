// Package sbom creates a Software Bill of Materials (SBOM) for each artifact.
package sbom

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/gerrors"
	"github.com/goreleaser/goreleaser/v2/internal/gio"
	"github.com/goreleaser/goreleaser/v2/internal/ids"
	"github.com/goreleaser/goreleaser/v2/internal/logext"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/redact"
	"github.com/goreleaser/goreleaser/v2/internal/semerrgroup"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

// Environment variables to pass through to exec
var passthroughEnvVars = []string{"HOME", "USER", "USERPROFILE", "TMPDIR", "TMP", "TEMP", "PATH", "LOCALAPPDATA"}

// Arguments and environment variables of syft known to write no other file than
// `$document`.
var (
	independentArg = regexp.MustCompile(`^(scan|\$artifact|\$\{artifact\}|-o|--output|[\w.@-]+=(\$document|\$\{document\})|--enrich|all)$`)
	independentEnv = regexp.MustCompile(`^SYFT_[A-Z_]+_(ENABLED|LICENSES)=(true|false)$`)

	// matches the parts of a document template that always render the same for
	// an artifact, unlike e.g. `readFile` or `time`.
	constantTemplate = regexp.MustCompile(`\{\{-?(\s|[()|]|"[^"$\\]*"|\.[\w.]*|\b(if|else|end|and|or|not|eq|ne|replace|title|tolower|toupper|trim|trimprefix|trimsuffix|targetVariant)\b)*-?\}\}|\$artifact(ID)?\b|\$\{artifact(ID)?\}`)

	// matches file names that, ignoring case, are the same file only if they are
	// equal. Others might have several spellings, e.g. Windows ignores dots and
	// spaces at the end, and macOS the Unicode form.
	plainName = regexp.MustCompile(`^[\w .+~@-]*[\w+~@-]$`)
)

// Pipe that catalogs common artifacts as an SBOM.
type Pipe struct{}

func (Pipe) String() string { return "software bill of materials" }
func (Pipe) Skip(ctx *context.Context) bool {
	return skips.Any(ctx, skips.SBOM) || len(ctx.Config.SBOMs) == 0
}

func (Pipe) Dependencies(ctx *context.Context) []string {
	var cmds []string
	for _, s := range ctx.Config.SBOMs {
		cmds = append(cmds, s.Cmd)
	}
	return cmds
}

// Default sets the Pipes defaults.
func (Pipe) Default(ctx *context.Context) error {
	ids := ids.New("sboms")
	for i := range ctx.Config.SBOMs {
		cfg := &ctx.Config.SBOMs[i]
		if err := setConfigDefaults(cfg); err != nil {
			return err
		}
		ids.Inc(cfg.ID)
	}
	return ids.Validate()
}

func setConfigDefaults(cfg *config.SBOM) error {
	if cfg.Cmd == "" {
		cfg.Cmd = "syft"
	}
	if cfg.Artifacts == "" {
		cfg.Artifacts = "archive"
	}
	if len(cfg.Documents) == 0 {
		switch cfg.Artifacts {
		case "binary":
			cfg.Documents = []string{`{{ .Binary }}_{{ .Version }}_{{ .Os }}_{{ .Arch }}{{ targetVariant . }}.sbom.json`}
		case "any":
			cfg.Documents = []string{}
		default:
			cfg.Documents = []string{"{{ .ArtifactName }}.sbom.json"}
		}
	}
	if cfg.Cmd == "syft" {
		if len(cfg.Args) == 0 {
			cfg.Args = []string{"$artifact", "--output", "spdx-json=$document", "--enrich", "all"}
		}
		if len(cfg.Env) == 0 && (cfg.Artifacts == "source" || cfg.Artifacts == "archive") {
			cfg.Env = []string{
				"SYFT_FILE_METADATA_CATALOGER_ENABLED=true",
			}
		}
	}
	if cfg.ID == "" {
		cfg.ID = "default"
	}
	if cfg.Artifacts != "any" && len(cfg.Documents) > 1 {
		return fmt.Errorf("multiple SBOM outputs when artifacts=%q is unsupported", cfg.Artifacts)
	}
	return nil
}

// Run executes the Pipe.
func (Pipe) Run(ctx *context.Context) error {
	g := semerrgroup.NewSkipAware(semerrgroup.New(ctx.Parallelism))
	// limits the commands running at once across all configurations.
	sem := make(chan struct{}, ctx.Parallelism)
	for _, cfg := range ctx.Config.SBOMs {
		g.Go(func() error { return catalogTask(ctx, cfg, sem) })
	}
	return g.Wait()
}

func catalogTask(ctx *context.Context, cfg config.SBOM, sem chan struct{}) error {
	disabled, err := tmpl.New(ctx).Bool(cfg.Disable)
	if err != nil {
		return err
	}
	if disabled {
		return pipe.Skip("configuration is disabled")
	}
	var filters []artifact.Filter
	switch cfg.Artifacts {
	case "source":
		filters = append(filters, artifact.ByType(artifact.UploadableSourceArchive))
		if len(cfg.IDs) > 0 {
			log.Warn("when artifacts is `source`, `ids` has no effect. ignoring")
		}
	case "archive":
		filters = append(filters, artifact.ByType(artifact.UploadableArchive))
	case "binary":
		filters = append(filters, artifact.ByBinaryLikeArtifacts(ctx.Artifacts))
	case "package":
		filters = append(filters, artifact.ByType(artifact.LinuxPackage))
	case "any":
		return catalog(ctx, cfg, []*artifact.Artifact{nil}, sem)
	default:
		return fmt.Errorf("invalid list of artifacts to catalog: %s", cfg.Artifacts)
	}

	if len(cfg.IDs) > 0 {
		filters = append(filters, artifact.ByIDs(cfg.IDs...))
	}
	artifacts := ctx.Artifacts.Filter(artifact.And(filters...)).List()
	if len(artifacts) == 0 {
		log.Warn("no artifacts matching current filters")
	}
	return catalog(ctx, cfg, artifacts, sem)
}

func catalog(ctx *context.Context, cfg config.SBOM, artifacts []*artifact.Artifact, sem chan struct{}) error {
	// Other commands, or other files written by syft, might not support running
	// concurrently, e.g. scripts that use fixed temporary files.
	parallelism := 1
	if len(artifacts) > 1 && onlyWritesDocument(cfg) && !sharesDocuments(ctx, cfg, artifacts) {
		sem <- struct{}{}
		if !hasConfigFile(ctx, cfg) {
			parallelism = ctx.Parallelism
		}
		<-sem
	}

	// Artifacts of the same project have mostly the same dependencies, so let
	// the first run fill the cache of syft before starting the others.
	g := semerrgroup.NewBlockingFirst(semerrgroup.New(parallelism))
	var failed atomic.Bool
	sboms := make([][]*artifact.Artifact, len(artifacts))
	for i, a := range artifacts {
		g.Go(func() error {
			sem <- struct{}{}
			defer func() { <-sem }()
			if failed.Load() {
				return nil
			}
			newArtifacts, err := catalogArtifact(ctx, cfg, a)
			if err != nil {
				failed.Store(true)
				return err
			}
			sboms[i] = newArtifacts
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	for _, newArtifact := range slices.Concat(sboms...) {
		ctx.Artifacts.Add(newArtifact)
	}
	return nil
}

// onlyWritesDocument reports whether the command is known to write nothing but
// `$document`. Any argument or environment variable not known here might make
// syft write another file, which the artifacts would share.
func onlyWritesDocument(cfg config.SBOM) bool {
	return cfg.Cmd == "syft" &&
		!slices.ContainsFunc(cfg.Args, func(arg string) bool { return !independentArg.MatchString(arg) }) &&
		!slices.ContainsFunc(cfg.Env, func(env string) bool { return !independentEnv.MatchString(env) })
}

// sharesDocuments reports whether cataloging one artifact might write or match
// the documents of another one, in which case they cannot run concurrently.
func sharesDocuments(ctx *context.Context, cfg config.SBOM, artifacts []*artifact.Artifact) bool {
	// The paths below are only the ones used later if nothing can change them.
	if slices.ContainsFunc(cfg.Documents, func(document string) bool {
		rest := constantTemplate.ReplaceAllString(document, "")
		return strings.Contains(rest, "{{") || strings.Contains(rest, "$")
	}) {
		return true
	}

	seen := map[string]bool{}
	for _, a := range artifacts {
		_, _, paths, err := applyTemplate(ctx, cfg, a)
		if err != nil {
			return true // the error is reported when cataloging the artifact.
		}
		for _, path := range paths {
			// Names that differ only in case, or that are in different
			// directories, might still be the same file.
			name := strings.ToLower(filepath.Base(path))
			if seen[name] || !plainName.MatchString(name) || strings.ContainsAny(path, "*?[") {
				return true
			}
			// Might be the short name of another file on Windows, e.g.
			// `REPORT~1.JSO`. Those have at most 12 characters.
			if len(name) <= 12 && strings.Contains(name, "~") {
				return true
			}
			seen[name] = true

			// A document that already exists might be a link to another one.
			if !filepath.IsAbs(path) {
				path = filepath.Join(ctx.Config.Dist, path)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				return true
			}
		}
	}
	return false
}

// hasConfigFile reports whether syft might load a configuration file, which can
// make it write other files, e.g. a log. Versions of syft that cannot list the
// locations they search count as having one.
func hasConfigFile(ctx *context.Context, cfg config.SBOM) bool {
	// #nosec
	cmd := exec.CommandContext(ctx, cfg.Cmd, "config", "locations", "--all")
	cmd.Env = passthroughEnv()
	cmd.Dir = ctx.Config.Dist
	out, err := cmd.Output()
	locations := strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n")
	if err != nil || !slices.Contains(locations, ".syft.yaml") {
		return true
	}
	return slices.ContainsFunc(locations, func(path string) bool {
		if path == "" {
			return false
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(ctx.Config.Dist, path)
		}
		_, err := os.Stat(path)
		return !errors.Is(err, os.ErrNotExist)
	})
}

func passthroughEnv() []string {
	env := []string{}
	for _, key := range passthroughEnvVars {
		if value := os.Getenv(key); value != "" {
			env = append(env, fmt.Sprintf("%s=%s", key, value))
		}
	}
	return env
}

func subprocessDistPath(distDir string, path string) (string, error) {
	distDir = filepath.Clean(distDir)
	path = filepath.Clean(path)
	if !filepath.IsAbs(distDir) {
		var err error
		distDir, err = filepath.Abs(distDir)
		if err != nil {
			return "", err
		}
	}
	if !filepath.IsAbs(path) {
		var err error
		path, err = filepath.Abs(path)
		if err != nil {
			return "", err
		}
	}
	return filepath.Rel(distDir, path)
}

func catalogArtifact(ctx *context.Context, cfg config.SBOM, a *artifact.Artifact) ([]*artifact.Artifact, error) {
	artifactDisplayName := "(any)"
	args, envs, paths, err := applyTemplate(ctx, cfg, a)
	if err != nil {
		return nil, fmt.Errorf("cataloging artifacts failed: %w", err)
	}

	if a != nil {
		artifactDisplayName = a.Path
	}

	var names []string
	for _, p := range paths {
		names = append(names, filepath.Base(p))
	}

	// The GoASTScanner flags this as a security risk.
	// However, this works as intended. The nosec annotation
	// tells the scanner to ignore this.
	// #nosec
	cmd := exec.CommandContext(ctx, cfg.Cmd, args...)
	cmd.Env = append(passthroughEnv(), envs...)
	cmd.Dir = ctx.Config.Dist

	redactEnv := slices.Concat(ctx.Env.Strings(), cmd.Env)
	redactedArgs := redact.Strings(cmd.Args, redactEnv)
	cmdName := redact.String(cfg.Cmd, redactEnv)
	redactedNames := redact.Strings(names, redactEnv)
	log.WithField("dir", redact.String(cmd.Dir, redactEnv)).
		WithField("cmd", redactedArgs).
		Debug("running")

	var b bytes.Buffer
	w := gio.Safe(&b)
	stderr := redact.Writer(io.MultiWriter(logext.NewWriter(), w), redactEnv)
	stdout := redact.Writer(io.MultiWriter(logext.NewWriter(), w), redactEnv)
	cmd.Stderr = stderr
	cmd.Stdout = stdout

	log.WithField("cmd", cmdName).
		WithField("sbom", strings.Join(redactedNames, "\n")).
		Info("cataloging")
	runErr := cmd.Run()
	stderrErr := stderr.Close()
	stdoutErr := stdout.Close()
	if runErr != nil {
		return nil, gerrors.Wrap(
			redact.Error(runErr, redactEnv),
			gerrors.WithMessage("could not catalog artifact"),
			gerrors.WithDetails(
				"cmd", cmdName,
				"artifact", redact.String(artifactDisplayName, redactEnv),
				"sbom", redactedNames,
			),
			gerrors.WithOutput(b.String()),
		)
	}
	if stderrErr != nil {
		return nil, stderrErr
	}
	if stdoutErr != nil {
		return nil, stdoutErr
	}

	var artifacts []*artifact.Artifact

	for _, path := range paths {
		if !filepath.IsAbs(path) {
			path = filepath.Join(ctx.Config.Dist, path)
		}

		matches, err := filepath.Glob(path)
		if err != nil {
			return nil, fmt.Errorf("cataloging artifacts: failed to find SBOM artifact %q: %w", path, err)
		}
		for _, match := range matches {
			artifacts = append(artifacts, &artifact.Artifact{
				Type: artifact.SBOM,
				Name: filepath.Base(match),
				Path: match,
				Extra: map[string]any{
					artifact.ExtraID: cfg.ID,
				},
			})
		}
	}

	if len(artifacts) == 0 {
		return nil, errors.New("cataloging artifacts: command did not write any files, check your configuration")
	}

	return artifacts, nil
}

func applyTemplate(ctx *context.Context, cfg config.SBOM, a *artifact.Artifact) ([]string, []string, []string, error) {
	env := ctx.Env.Copy()
	var extraEnvs []string
	templater := tmpl.New(ctx).WithEnv(env)

	if a != nil {
		procPath, err := subprocessDistPath(ctx.Config.Dist, a.Path)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("cataloging artifacts failed: cannot determine artifact path for %q: %w", a.Path, err)
		}
		extraEnvs = appendExtraEnv("artifact", procPath, extraEnvs, env)
		extraEnvs = appendExtraEnv("artifactID", a.ID(), extraEnvs, env)
		templater = templater.WithArtifact(a)
	}

	for _, keyValue := range cfg.Env {
		renderedKeyValue, err := templater.Apply(expand(keyValue, env))
		if err != nil {
			return nil, nil, nil, fmt.Errorf("env %q: invalid template: %w", keyValue, redact.Error(err, env.Strings()))
		}
		extraEnvs = append(extraEnvs, renderedKeyValue)

		k, v, _ := strings.Cut(renderedKeyValue, "=")
		env[k] = v
	}

	var paths []string
	for idx, sbom := range cfg.Documents {
		input := expand(sbom, env)
		if !filepath.IsAbs(input) {
			// assume any absolute path is handled correctly and assume that any relative path is not already
			// adjusted to reference the dist path
			input = filepath.Join(ctx.Config.Dist, input)
		}

		path, err := templater.Apply(input)
		if err != nil {
			redactEnv := env.Strings()
			return nil, nil, nil, fmt.Errorf(
				"input %q: invalid template: %w",
				redact.String(input, redactEnv),
				redact.Error(err, redactEnv),
			)
		}

		path, err = filepath.Abs(path)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("unable to create artifact path %q: %w", sbom, err)
		}

		procPath, err := subprocessDistPath(ctx.Config.Dist, path)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("cannot determine document path for %q: %w", redact.String(path, env.Strings()), err)
		}

		extraEnvs = appendExtraEnv(fmt.Sprintf("document%d", idx), procPath, extraEnvs, env)
		if idx == 0 {
			extraEnvs = appendExtraEnv("document", procPath, extraEnvs, env)
		}

		paths = append(paths, procPath)
	}

	//nolint:prealloc
	var args []string
	for _, arg := range cfg.Args {
		renderedArg, err := templater.Apply(expand(arg, env))
		if err != nil {
			return nil, nil, nil, fmt.Errorf("arg %q: invalid template: %w", arg, redact.Error(err, env.Strings()))
		}
		args = append(args, renderedArg)
	}

	return args, extraEnvs, paths, nil
}

func appendExtraEnv(key, value string, envs []string, env map[string]string) []string {
	env[key] = value
	return append(envs, fmt.Sprintf("%s=%s", key, value))
}

func expand(s string, env map[string]string) string {
	return os.Expand(s, func(key string) string {
		return env[key]
	})
}
