// Package git provides an integration with the git command
package git

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/redact"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

// IsRepo returns true if current folder is a git repository.
func IsRepo(ctx *context.Context) bool {
	out, err := Run(ctx, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		log.WithError(err).Warn("git repository check failed")
		return false
	}
	return strings.TrimSpace(out) == "true"
}

func RunWithEnv(ctx *context.Context, env []string, args ...string) (string, error) {
	stdout, _, err := run(ctx, env, args...)
	return stdout, err
}

// run is RunWithEnv that also returns the raw stderr, for classifying a
// failure; only the redacted text is ever logged or returned as the error.
func run(ctx *context.Context, env []string, args ...string) (string, string, error) {
	extraArgs := []string{
		"-c", "log.showSignature=false",
		"-c", "column.ui=never",
	}
	args = append(extraArgs, args...)
	/* #nosec */
	cmd := exec.CommandContext(ctx, "git", args...)

	stdout := bytes.Buffer{}
	stderr := bytes.Buffer{}

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.Env = append(cmd.Env, env...)

	err := cmd.Run()

	redactEnv := slices.Concat(ctx.Env.Strings(), os.Environ(), cmd.Environ())

	logArgs := make([]string, len(args))
	for i, arg := range args {
		logArgs[i] = redact.String(RedactURLCredentials(arg), redactEnv)
	}
	stdoutText := redact.String(RedactURLCredentials(stdout.String()), redactEnv)
	stderrText := redact.String(RedactURLCredentials(stderr.String()), redactEnv)
	log.WithField("args", logArgs).
		WithField("stdout", strings.TrimSpace(stdoutText)).
		WithField("stderr", strings.TrimSpace(stderrText)).
		Debug("git command result")

	if err != nil {
		return "", stderr.String(), errors.New(stderrText)
	}

	return stdout.String(), stderr.String(), nil
}

// ErrNoDefaultRemote means Git has no default remote to resolve a URL from.
var ErrNoDefaultRemote = errors.New("git has no default remote")

// noDefaultRemote is the last stderr line of `git ls-remote --get-url` when Git
// has no default remote. The message is not translated, but the "fatal: "
// prefix is, hence the C locale below; exit-time tracing would print after it.
const noDefaultRemote = "fatal: No remote configured to list refs from."

// RemoteURL returns the default remote's URL as Git resolves it, or
// ErrNoDefaultRemote. Git's own verdict decides: its remote selection is too
// subtle to mirror. The raw stderr is classified before it is redacted.
func RemoteURL(ctx *context.Context) (string, error) {
	env := append(
		os.Environ(),
		"LC_ALL=C", "LANGUAGE=C",
		"GIT_TRACE2=0", "GIT_TRACE2_EVENT=0", "GIT_TRACE2_PERF=0", "GIT_TRACE_PERFORMANCE=0",
	)
	stdout, stderr, err := run(ctx, env, "ls-remote", "--get-url")
	if err != nil {
		lines := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
		if lines[len(lines)-1] == noDefaultRemote {
			return "", ErrNoDefaultRemote
		}
	}
	return Clean(stdout, err)
}

var urlCredentials = regexp.MustCompile(`((?:[a-zA-Z][a-zA-Z0-9+.-]*:)?//)[^\s/]*@`)

// RedactURLCredentials removes URL user information from diagnostic text.
func RedactURLCredentials(s string) string {
	return urlCredentials.ReplaceAllString(s, "${1}")
}

// Run runs a git command and returns its output or errors.
func Run(ctx *context.Context, args ...string) (string, error) {
	return RunWithEnv(ctx, []string{}, args...)
}

// Clean the output.
func Clean(output string, err error) (string, error) {
	output = strings.ReplaceAll(strings.Split(output, "\n")[0], "'", "")
	if err != nil {
		err = errors.New(strings.TrimSuffix(err.Error(), "\n"))
	}
	return output, err
}

// CleanAllLines returns all the non empty lines of the output, cleaned up.
func CleanAllLines(output string, err error) ([]string, error) {
	var result []string
	for line := range strings.SplitSeq(output, "\n") {
		l := strings.TrimSpace(strings.ReplaceAll(line, "'", ""))
		if l == "" {
			continue
		}
		result = append(result, l)
	}
	// TODO: maybe check for exec.ExitError only?
	if err != nil {
		err = errors.New(strings.TrimSuffix(err.Error(), "\n"))
	}
	return result, err
}
