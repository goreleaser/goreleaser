// Package sign handles signing artifacts.
package sign

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/gerrors"
	"github.com/goreleaser/goreleaser/v2/internal/gio"
	"github.com/goreleaser/goreleaser/v2/internal/git"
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

// Pipe that signs common artifacts.
type Pipe struct{}

func (Pipe) String() string { return "signing artifacts" }

func (Pipe) Skip(ctx *context.Context) bool {
	return skips.Any(ctx, skips.Sign) || len(ctx.Config.Signs) == 0
}

func (Pipe) Dependencies(ctx *context.Context) []string {
	var cmds []string
	for _, s := range ctx.Config.Signs {
		cmds = append(cmds, s.Cmd)
	}
	return cmds
}

const defaultGpg = "gpg"

// Default sets the Pipes defaults.
func (Pipe) Default(ctx *context.Context) error {
	gpgPath := sync.OnceValue(func() string {
		if gpg, _ := git.Clean(
			git.Run(ctx, "config", "gpg.program"),
		); gpg != "" {
			return gpg
		}
		return defaultGpg
	})

	ids := ids.New("signs")
	for i := range ctx.Config.Signs {
		cfg := &ctx.Config.Signs[i]
		if cfg.Cmd == "" {
			// gpgPath is either "gpg" (default) or the user's git config gpg.program value
			cfg.Cmd = gpgPath()
		}
		if cfg.Signature == "" {
			cfg.Signature = "${artifact}.sig"
		}
		if len(cfg.Args) == 0 {
			cfg.Args = []string{"--output", "$signature", "--detach-sig", "$artifact"}
		}
		if cfg.Artifacts == "" {
			cfg.Artifacts = "none"
		}
		if cfg.ID == "" {
			cfg.ID = "default"
		}
		ids.Inc(cfg.ID)
	}
	return ids.Validate()
}

// Run executes the Pipe.
func (Pipe) Run(ctx *context.Context) error {
	// skip-aware so that a config with `artifacts: none` doesn't mask the
	// errors of the other configs, and doesn't prevent the refresh below.
	g := semerrgroup.NewSkipAware(semerrgroup.New(ctx.Parallelism))
	coord := newSignCoordinator()
	for i := range ctx.Config.Signs {
		cfg := ctx.Config.Signs[i]
		targets, skip, err := collectSignTargets(ctx, cfg)
		g.Go(func() error {
			if err != nil {
				return err
			}
			if skip {
				return pipe.ErrSkipSignEnabled
			}
			return sign(ctx, cfg, targets, coord)
		})
	}
	err := g.Wait()
	if err != nil && !pipe.IsSkip(err) {
		return err
	}

	if rerr := ctx.Artifacts.Refresh(); rerr != nil {
		return rerr
	}
	return err
}

func collectSignTargets(ctx *context.Context, cfg config.Sign) ([]*artifact.Artifact, bool, error) {
	var filters []artifact.Filter
	switch cfg.Artifacts {
	case "checksum":
		filters = append(filters, artifact.ByType(artifact.Checksum))
		if len(cfg.IDs) > 0 {
			log.Warn("when artifacts is `checksum`, `ids` has no effect. ignoring")
		}
	case "source":
		filters = append(filters, artifact.ByType(artifact.UploadableSourceArchive))
		if len(cfg.IDs) > 0 {
			log.Warn("when artifacts is `source`, `ids` has no effect. ignoring")
		}
	case "all":
		filters = append(
			filters,
			artifact.And(
				artifact.ByTypes(artifact.ReleaseUploadableTypes()...),
				artifact.Not(artifact.ByTypes(artifact.Signature, artifact.Certificate)),
			),
		)
	case "archive":
		filters = append(filters, artifact.ByType(artifact.UploadableArchive))
	case "binary":
		filters = append(filters, artifact.ByType(artifact.UploadableBinary))
	case "sbom":
		filters = append(filters, artifact.ByType(artifact.SBOM))
	case "package":
		filters = append(filters, artifact.ByType(artifact.LinuxPackage))
	case "none": // TODO(caarlos0): this is not very useful, lets remove it.
		return nil, true, nil
	default:
		return nil, false, fmt.Errorf("invalid list of artifacts to sign: %s", cfg.Artifacts)
	}

	filters = append(filters, artifact.ByIDs(cfg.IDs...))
	return ctx.Artifacts.Filter(artifact.And(filters...)).List(), false, nil
}

type signCoordinator struct {
	refreshMu sync.RWMutex
	artMu     sync.Mutex
	artLocks  map[*artifact.Artifact]*sync.Mutex
}

func newSignCoordinator() *signCoordinator {
	return &signCoordinator{
		artLocks: map[*artifact.Artifact]*sync.Mutex{},
	}
}

func (c *signCoordinator) lockArtifact(a *artifact.Artifact) *sync.Mutex {
	c.artMu.Lock()
	mu, ok := c.artLocks[a]
	if !ok {
		mu = &sync.Mutex{}
		c.artLocks[a] = mu
	}
	c.artMu.Unlock()
	mu.Lock()
	return mu
}

func sign(ctx *context.Context, cfg config.Sign, artifacts []*artifact.Artifact, coord *signCoordinator) error {
	if len(artifacts) == 0 {
		log.Warn("no artifacts matching the given filters found")
		return nil
	}
	for _, a := range artifacts {
		signed, err := signArtifact(ctx, cfg, a, coord)
		if err != nil {
			return err
		}
		for _, artifact := range signed {
			ctx.Artifacts.Add(artifact)
		}
	}
	return nil
}

func signArtifact(ctx *context.Context, cfg config.Sign, a *artifact.Artifact, coord *signCoordinator) ([]*artifact.Artifact, error) {
	mu := coord.lockArtifact(a)
	defer mu.Unlock()

	if a.Type == artifact.Checksum {
		coord.refreshMu.Lock()
		err := a.Refresh()
		coord.refreshMu.Unlock()
		if err != nil {
			return nil, err
		}
		coord.refreshMu.RLock()
		defer coord.refreshMu.RUnlock()
		return signone(ctx, cfg, a)
	}

	coord.refreshMu.RLock()
	defer coord.refreshMu.RUnlock()
	if err := a.Refresh(); err != nil {
		return nil, err
	}
	return signone(ctx, cfg, a)
}

func relativeToDist(dist, f string) (string, error) {
	af, err := filepath.Abs(f)
	if err != nil {
		return "", err
	}
	df, err := filepath.Abs(dist)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(af, df) {
		return f, nil
	}
	return filepath.Join(dist, f), nil
}

func tmplPath(ctx *context.Context, env map[string]string, a *artifact.Artifact, s string) (string, error) {
	result, err := tmpl.New(ctx).WithArtifact(a).WithEnv(env).Apply(expand(s, env))
	if err != nil {
		return "", redact.Error(err, context.Env(env).Strings())
	}
	if result == "" {
		return "", nil
	}
	return relativeToDist(ctx.Config.Dist, result)
}

func signone(ctx *context.Context, cfg config.Sign, art *artifact.Artifact) ([]*artifact.Artifact, error) {
	env := ctx.Env.Copy()
	env["artifactName"] = art.Name // shouldn't be used
	env["artifact"] = art.Path
	env["artifactID"] = art.ID()
	env["digest"] = artifact.ExtraOr(*art, artifact.ExtraDigest, "")

	tmplEnv, err := templateEnvS(ctx, cfg.Env)
	if err != nil {
		return nil, fmt.Errorf("sign failed: %s: %w", art.Name, err)
	}

	maps.Copy(env, context.ToEnv(tmplEnv))

	name, err := tmplPath(ctx, env, art, cfg.Signature)
	if err != nil {
		return nil, fmt.Errorf("sign failed: %s: %w", art.Name, err)
	}
	env["signature"] = name

	cert, err := tmplPath(ctx, env, art, cfg.Certificate)
	if err != nil {
		return nil, fmt.Errorf("sign failed: %s: %w", art.Name, err)
	}
	env["certificate"] = cert

	//nolint:prealloc
	var args []string
	for _, a := range cfg.Args {
		arg, err := tmpl.New(ctx).WithEnv(env).Apply(expand(a, env))
		if err != nil {
			return nil, fmt.Errorf("sign failed: %s: %w", art.Name, redact.Error(err, env.Strings()))
		}
		args = append(args, arg)
	}

	var stdin io.Reader
	if cfg.Stdin != nil {
		s, err := tmpl.New(ctx).WithEnv(env).Apply(expand(*cfg.Stdin, env))
		if err != nil {
			return nil, redact.Error(err, env.Strings())
		}
		stdin = strings.NewReader(s)
	} else if cfg.StdinFile != "" {
		f, err := os.Open(cfg.StdinFile)
		if err != nil {
			return nil, fmt.Errorf("sign failed: cannot open file %s: %w", cfg.StdinFile, err)
		}
		defer f.Close()

		stdin = f
	}

	redactEnv := env.Strings()
	cmdName := redact.String(cfg.Cmd, redactEnv)
	log := log.WithField("cmd", cmdName).WithField("artifact", art.Name)
	if name != "" {
		log = log.WithField("signature", redact.String(name, redactEnv))
	}
	if cert != "" {
		log = log.WithField("certificate", redact.String(cert, redactEnv))
	}

	output, err := tmpl.New(ctx).WithEnv(env).Bool(cfg.Output)
	if err != nil {
		return nil, fmt.Errorf("sign failed: %s: %w", art.Name, redact.Error(err, redactEnv))
	}

	// The GoASTScanner flags this as a security risk.
	// However, this works as intended. The nosec annotation
	// tells the scanner to ignore this.
	// #nosec
	cmd := exec.CommandContext(ctx, cfg.Cmd, args...)
	cmd.Env = redactEnv

	var b bytes.Buffer
	w := gio.Safe(&b)
	stderr := redact.Writer(io.MultiWriter(logext.NewConditionalWriter(output), w), cmd.Env)
	stdout := redact.Writer(io.MultiWriter(logext.NewConditionalWriter(output), w), cmd.Env)
	cmd.Stderr = stderr
	cmd.Stdout = stdout
	if stdin != nil {
		cmd.Stdin = stdin
	}
	log.Info("signing")
	runErr := cmd.Run()
	stderrErr := stderr.Close()
	stdoutErr := stdout.Close()
	if runErr != nil {
		return nil, gerrors.Wrap(
			redact.Error(runErr, cmd.Env),
			gerrors.WithMessage("could not sign artifact"),
			gerrors.WithDetails(
				"cmd", cmdName,
				"artifact", art.Name,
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

	var result []*artifact.Artifact

	// re-execute template results, using artifact desc as artifact so they eval to the actual needed file desc.
	env["artifact"] = art.Name
	name, err = tmpl.New(ctx).WithArtifact(art).WithEnv(env).Apply(expand(cfg.Signature, env))
	if err != nil {
		return nil, fmt.Errorf("sign failed: %s: %w", art.Name, redact.Error(err, env.Strings()))
	}
	cert, err = tmpl.New(ctx).WithArtifact(art).WithEnv(env).Apply(expand(cfg.Certificate, env))
	if err != nil {
		return nil, fmt.Errorf("sign failed: %s: %w", art.Name, redact.Error(err, env.Strings()))
	}

	if cfg.Signature != "" {
		checkWritten(log, env["signature"])
		result = append(result, &artifact.Artifact{
			Type: artifact.Signature,
			Name: name,
			Path: env["signature"],
			Extra: map[string]any{
				artifact.ExtraID: cfg.ID,
			},
		})
	}

	if cert != "" {
		checkWritten(log, env["certificate"])
		result = append(result, &artifact.Artifact{
			Type: artifact.Certificate,
			Name: cert,
			Path: env["certificate"],
			Extra: map[string]any{
				artifact.ExtraID: cfg.ID,
			},
		})
	}

	return result, nil
}

// TODO(v3): fail instead of warning, and do not record the artifact.
//
// checkWritten warns when the signer did not write the file it was configured
// to write. The artifact is recorded anyway, pointing to a file that does not
// exist, which only fails much later, while uploading it.
func checkWritten(logger *log.Entry, path string) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		logger.Warnf("the signer did not write %s: this will be an error in v3", path)
	}
}

func expand(s string, env map[string]string) string {
	return os.Expand(s, func(key string) string {
		return env[key]
	})
}

func templateEnvS(ctx *context.Context, s []string) ([]string, error) {
	var out []string
	tpl := tmpl.New(ctx).WithEnv(ctx.Env.Copy())
	for _, s := range s {
		ts, err := tpl.Apply(s)
		if err != nil {
			return nil, err
		}
		out = append(out, ts)
		tpl = tpl.SetEnv(ts)
	}
	return out, nil
}
