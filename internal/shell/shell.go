// Package shell handles shell commands.
package shell

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/gerrors"
	"github.com/goreleaser/goreleaser/v2/internal/gio"
	"github.com/goreleaser/goreleaser/v2/internal/logext"
	"github.com/goreleaser/goreleaser/v2/internal/redact"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

// Run a shell command with given arguments and envs
func Run(ctx *context.Context, dir string, command, env []string, output bool) error {
	if len(command) == 0 {
		log.Warn("skipping empty command")
		return nil
	}

	/* #nosec */
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.WaitDelay = time.Second
	cmd.Env = env

	redactEnv := slices.Concat(ctx.Env.Strings(), cmd.Environ())
	redactedCmd := redact.Strings(command, redactEnv)

	var b bytes.Buffer
	w := gio.Safe(&b)

	stderr := redact.Writer(io.MultiWriter(logext.NewConditionalWriter(output), w), redactEnv)
	stdout := redact.Writer(io.MultiWriter(logext.NewConditionalWriter(output), w), redactEnv)
	cmd.Stderr = stderr
	cmd.Stdout = stdout

	if dir != "" {
		cmd.Dir = dir
	}

	log.WithField("cmd", redactedCmd).
		WithField("dir", redact.String(dir, redactEnv)).
		Debug("running")

	start := time.Now()
	defer logext.Duration(start, time.Second*5)

	runErr := cmd.Run()
	if errors.Is(runErr, exec.ErrWaitDelay) && cmd.ProcessState.Success() {
		log.WithField("cmd", redactedCmd[0]).
			Warn("command exited successfully but left its output open: output may be incomplete")
		runErr = nil
	}
	stderrErr := stderr.Close()
	stdoutErr := stdout.Close()
	if runErr != nil {
		return gerrors.Wrap(
			redact.Error(runErr, redactEnv),
			gerrors.WithMessage("command failed"),
			gerrors.WithDetails("cmd", redactedCmd[0]),
			gerrors.WithOutput(strings.TrimSpace(b.String())),
		)
	}
	if stderrErr != nil {
		return stderrErr
	}
	if stdoutErr != nil {
		return stdoutErr
	}

	return nil
}
