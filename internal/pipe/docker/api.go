package docker

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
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

const maxMarkerOverlap = 128

// streamMatcher evaluates substring predicates incrementally across Write calls
// while retaining at most maxMarkerOverlap trailing bytes.
type streamMatcher struct {
	tail    []byte
	checks  []func(string) bool
	matched []bool
}

func newOutputMatcher() *streamMatcher {
	return &streamMatcher{
		checks: []func(string) bool{
			func(s string) bool { return v2.IsRetriableBuild(errors.New(s)) },
			func(s string) bool { return isRetriablePush(errors.New(s)) },
			func(s string) bool { return isRetriableManifestCreate(errors.New(s)) },
		},
		matched: make([]bool, 3),
	}
}

func (m *streamMatcher) Write(p []byte) (int, error) {
	if len(p) == 0 || !slices.Contains(m.matched, false) {
		return len(p), nil
	}
	window := make([]byte, len(m.tail)+len(p))
	copy(window, m.tail)
	copy(window[len(m.tail):], p)
	s := string(window)
	for i, check := range m.checks {
		if !m.matched[i] && check(s) {
			m.matched[i] = true
		}
	}
	if !slices.Contains(m.matched, false) {
		m.tail = nil
		return len(p), nil
	}
	if len(window) > maxMarkerOverlap {
		window = window[len(window)-maxMarkerOverlap:]
	}
	m.tail = append(m.tail[:0], window...)
	return len(p), nil
}

type cmdError struct {
	err               error
	retriableBuild    bool
	retriablePush     bool
	retriableManifest bool
}

func (e cmdError) Error() string { return e.err.Error() }
func (e cmdError) Unwrap() error { return e.err }

func newCmdError(rawErr, redactedErr error, redactedOut string, matchers ...*streamMatcher) error {
	ce := cmdError{
		err:               fmt.Errorf("%w: %s", redactedErr, redactedOut),
		retriableBuild:    v2.IsRetriableBuild(rawErr),
		retriablePush:     isRetriablePush(rawErr),
		retriableManifest: isRetriableManifestCreate(rawErr),
	}
	for _, m := range matchers {
		ce.retriableBuild = ce.retriableBuild || m.matched[0]
		ce.retriablePush = ce.retriablePush || m.matched[1]
		ce.retriableManifest = ce.retriableManifest || m.matched[2]
	}
	return ce
}

func runCommand(ctx *context.Context, dir, binary string, args ...string) error {
	/* #nosec */
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), ctx.Env.Strings()...)

	var b bytes.Buffer
	w := gio.Safe(&b)
	stdoutMatch := newOutputMatcher()
	stderrMatch := newOutputMatcher()
	stderr := redact.Writer(io.MultiWriter(logext.NewWriter(), w), cmd.Env)
	stdout := redact.Writer(io.MultiWriter(logext.NewWriter(), w), cmd.Env)
	cmd.Stderr = io.MultiWriter(stderr, stderrMatch)
	cmd.Stdout = io.MultiWriter(stdout, stdoutMatch)

	log.
		WithField("cmd", redact.Strings([]string{binary, args[0]}, cmd.Env)).
		WithField("cwd", redact.String(dir, cmd.Env)).
		WithField("args", redact.Strings(args[1:], cmd.Env)).
		Debug("running")
	runErr := cmd.Run()
	stderrErr := stderr.Close()
	stdoutErr := stdout.Close()
	if runErr != nil {
		return newCmdError(runErr, redact.Error(runErr, cmd.Env), b.String(), stdoutMatch, stderrMatch)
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

	var b bytes.Buffer
	w := gio.Safe(&b)
	stderrMatch := newOutputMatcher()
	stderr := redact.Writer(io.MultiWriter(logext.NewWriter(), w), cmd.Env)
	cmd.Stderr = io.MultiWriter(stderr, stderrMatch)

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
		stdoutMatch := newOutputMatcher()
		_, _ = stdoutMatch.Write(out)
		return nil, newCmdError(err, redact.Error(err, cmd.Env), b.String(), stdoutMatch, stderrMatch)
	}

	return out, nil
}
