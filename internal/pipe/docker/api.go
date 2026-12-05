package docker

import (
	"bytes"
	"fmt"
	"io"
	"os/exec"
	"sync"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/gio"
	"github.com/goreleaser/goreleaser/v2/internal/logext"
	v2 "github.com/goreleaser/goreleaser/v2/internal/pipe/docker/v2"
	"github.com/goreleaser/goreleaser/v2/internal/redact"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

var (
	manifesters = map[string]manifester{}
	imagers     = map[string]imager{}
	lock        sync.Mutex
)

func registerManifester(use string, impl manifester) {
	lock.Lock()
	defer lock.Unlock()
	manifesters[use] = impl
}

func registerImager(use string, impl imager) {
	lock.Lock()
	defer lock.Unlock()
	imagers[use] = impl
}

// imager is something that can build and push docker images.
type imager interface {
	Build(ctx *context.Context, root string, images, flags []string) error
	Push(ctx *context.Context, image string, flags []string) (digest string, err error)
}

// manifester is something that can create and push docker manifests.
type manifester interface {
	Create(ctx *context.Context, manifest string, images, flags []string) error
	Push(ctx *context.Context, manifest string, flags []string) (digest string, err error)
}

type cmdError struct {
	err               error
	retriableBuild    bool
	retriablePush     bool
	retriableManifest bool
}

func (e cmdError) Error() string { return e.err.Error() }
func (e cmdError) Unwrap() error { return e.err }

func newCmdError(rawErr, redactedErr error, rawOut, redactedOut string) error {
	rawCombined := fmt.Errorf("%w: %s", rawErr, rawOut)
	return cmdError{
		err:               fmt.Errorf("%w: %s", redactedErr, redactedOut),
		retriableBuild:    v2.IsRetriableBuild(rawCombined),
		retriablePush:     isRetriablePush(rawCombined),
		retriableManifest: isRetriableManifestCreate(rawCombined),
	}
}

func runCommand(ctx *context.Context, dir, binary string, args ...string) error {
	/* #nosec */
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), ctx.Env.Strings()...)

	var b, raw bytes.Buffer
	w := gio.Safe(&b)
	rawW := gio.Safe(&raw)
	stderr := redact.Writer(io.MultiWriter(logext.NewWriter(), w), cmd.Env)
	stdout := redact.Writer(io.MultiWriter(logext.NewWriter(), w), cmd.Env)
	cmd.Stderr = io.MultiWriter(stderr, rawW)
	cmd.Stdout = io.MultiWriter(stdout, rawW)

	log.
		WithField("cmd", redact.Strings([]string{binary, args[0]}, cmd.Env)).
		WithField("cwd", redact.String(dir, cmd.Env)).
		WithField("args", redact.Strings(args[1:], cmd.Env)).
		Debug("running")
	runErr := cmd.Run()
	stderrErr := stderr.Close()
	stdoutErr := stdout.Close()
	if runErr != nil {
		return newCmdError(runErr, redact.Error(runErr, cmd.Env), raw.String(), b.String())
	}
	if stderrErr != nil {
		return stderrErr
	}
	if stdoutErr != nil {
		return stdoutErr
	}
	return nil
}

func runCommandWithOutput(ctx *context.Context, dir, binary string, args ...string) ([]byte, error) {
	/* #nosec */
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), ctx.Env.Strings()...)

	var b, rawStderr bytes.Buffer
	w := gio.Safe(&b)
	stderr := redact.Writer(io.MultiWriter(logext.NewWriter(), w), cmd.Env)
	cmd.Stderr = io.MultiWriter(stderr, &rawStderr)

	log.
		WithField("cmd", redact.Strings([]string{binary, args[0]}, cmd.Env)).
		WithField("cwd", redact.String(dir, cmd.Env)).
		WithField("args", redact.Strings(args[1:], cmd.Env)).
		Debug("running")
	out, err := cmd.Output()
	if out != nil {
		// regardless of command success, always print stdout for backward-compatibility with runCommand()
		stdout := redact.Writer(io.MultiWriter(logext.NewWriter(), w), cmd.Env)
		_, _ = stdout.Write(out)
		_ = stdout.Close()
	}
	if closeErr := stderr.Close(); closeErr != nil && err == nil {
		return nil, closeErr
	}
	if err != nil {
		return nil, newCmdError(err, redact.Error(err, cmd.Env), rawStderr.String()+string(out), b.String())
	}

	return out, nil
}
