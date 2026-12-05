// Package git provides an integration with the git command
package git

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/redact"
	gcontext "github.com/goreleaser/goreleaser/v2/pkg/context"
)

// IsRepo returns true if current folder is a git repository.
func IsRepo(ctx context.Context) bool {
	out, err := Run(ctx, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		log.WithError(err).Warn("git repository check failed")
		return false
	}
	return strings.TrimSpace(out) == "true"
}

func RunWithEnv(ctx context.Context, env []string, args ...string) (string, error) {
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

	redactEnv := slices.Concat(os.Environ(), cmd.Environ())
	if gctx, ok := ctx.(*gcontext.Context); ok && gctx != nil {
		redactEnv = slices.Concat(gctx.Env.Strings(), redactEnv)
	}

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
		return "", errors.New(stderrText)
	}

	return stdout.String(), nil
}

var urlCredentials = regexp.MustCompile(`((?:[a-zA-Z][a-zA-Z0-9+.-]*:)?//)[^\s/]*@`)

// RedactURLCredentials removes URL user information from diagnostic text.
func RedactURLCredentials(s string) string {
	return urlCredentials.ReplaceAllString(s, "${1}")
}

// Run runs a git command and returns its output or errors.
func Run(ctx context.Context, args ...string) (string, error) {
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
