package gomod

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/redact"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

const (
	goPreModulesError      = "flag provided but not defined: -m"
	go115NotAGoModuleError = "go list -m: not using modules"
	go116NotAGoModuleError = "command-line-arguments"
)

// Pipe for gomod.
type Pipe struct{}

func (Pipe) String() string { return "loading go mod information" }

func (Pipe) Skip(ctx *context.Context) bool {
	for _, build := range ctx.Config.Builds {
		if build.Builder == "go" {
			return false
		}
	}
	return true
}

// Default sets the pipe defaults.
func (Pipe) Default(ctx *context.Context) error {
	if ctx.Config.GoMod.GoBinary == "" {
		ctx.Config.GoMod.GoBinary = "go"
	}
	return nil
}

// Run the pipe.
func (Pipe) Run(ctx *context.Context) error {
	flags := []string{"list", "-m"}
	if ctx.Config.GoMod.Mod != "" {
		flags = append(flags, "-mod="+ctx.Config.GoMod.Mod)
	}
	cmd := exec.CommandContext(ctx, ctx.Config.GoMod.GoBinary, flags...)
	cmd.Env = append(ctx.Env.Strings(), ctx.Config.GoMod.Env...)
	if dir := ctx.Config.GoMod.Dir; dir != "" {
		cmd.Dir = dir
	}
	// Keep stdout and stderr apart: `go` prints diagnostics, e.g. toolchain
	// download notices, to stderr, and they would otherwise corrupt the module
	// path.
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	result := strings.TrimSpace(stdout.String())
	errResult := strings.TrimSpace(stderr.String())
	if strings.HasPrefix(errResult, goPreModulesError) {
		return pipe.Skip("go version does not support modules")
	}
	if errResult == go115NotAGoModuleError || result == go116NotAGoModuleError {
		return pipe.Skip("not a go module")
	}
	if err != nil {
		redactEnv := slices.Concat(os.Environ(), cmd.Env)
		return fmt.Errorf(
			"failed to get module path: %w: %s",
			redact.Error(err, redactEnv),
			redact.String(errResult, redactEnv),
		)
	}

	// Splits and use the first line in case a `go.work` file exists with multiple modules.
	// The first module is/should be `.` in the `go.work` file, so this should be correct.
	// Running `go work sync` also always puts `.` as the first line in `use`.
	ctx.ModulePath = strings.Split(result, "\n")[0]
	return nil
}
