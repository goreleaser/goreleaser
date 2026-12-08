package base

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestValidateNonGoConfig(t *testing.T) {
	cases := map[string]config.Build{
		"ldflags": {
			BuildDetails: config.BuildDetails{
				Ldflags: []string{"-a"},
			},
		},
		"goos": {
			Goos: []string{"a"},
		},
		"goarch": {
			Goarch: []string{"a"},
		},
		"goamd64": {
			Goamd64: []string{"a"},
		},
		"go386": {
			Go386: []string{"a"},
		},
		"goarm": {
			Goarm: []string{"a"},
		},
		"goarm64": {
			Goarm64: []string{"a"},
		},
		"gomips": {
			Gomips: []string{"a"},
		},
		"goppc64": {
			Goppc64: []string{"a"},
		},
		"goriscv64": {
			Goriscv64: []string{"a"},
		},
		"ignore": {
			Ignore: []config.IgnoredBuild{{}},
		},
		"overrides": {
			BuildDetailsOverrides: []config.BuildDetailsOverride{{}},
		},
		"buildmode": {
			BuildDetails: config.BuildDetails{
				Buildmode: "a",
			},
		},
		"tags": {
			BuildDetails: config.BuildDetails{
				Tags: []string{"a"},
			},
		},
		"asmflags": {
			BuildDetails: config.BuildDetails{
				Asmflags: []string{"a"},
			},
		},
	}
	for k, v := range cases {
		t.Run(k, func(t *testing.T) {
			require.Error(t, ValidateNonGoConfig(v))
		})
	}
}

func TestChTimes(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		modTime := time.Now().AddDate(-1, 0, 0).Round(time.Second).UTC()
		name := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(name, []byte("foo"), 0o644))
		build := config.Build{
			ModTimestamp: "{{.Env.A}}",
		}
		tpl := tmpl.New(testctx.Wrap(t.Context())).SetEnv("A=" + strconv.FormatInt(modTime.Unix(), 10))
		require.NoError(t, ChTimes(build, tpl, &artifact.Artifact{
			Path: name,
		}))

		st, err := os.Stat(name)
		require.NoError(t, err)
		require.Equal(t, modTime, st.ModTime().UTC())
	})
	t.Run("invalid template", func(t *testing.T) {
		name := filepath.Join(t.TempDir(), "file")
		build := config.Build{
			ModTimestamp: "{{.Env.A}}",
		}
		tpl := tmpl.New(testctx.Wrap(t.Context()))
		require.Error(t, ChTimes(build, tpl, &artifact.Artifact{
			Path: name,
		}))
	})
	t.Run("invalid timestamp", func(t *testing.T) {
		name := filepath.Join(t.TempDir(), "file")
		build := config.Build{
			ModTimestamp: "invalid",
		}
		tpl := tmpl.New(testctx.Wrap(t.Context()))
		require.Error(t, ChTimes(build, tpl, &artifact.Artifact{
			Path: name,
		}))
	})
	t.Run("empty", func(t *testing.T) {
		name := filepath.Join(t.TempDir(), "file")
		build := config.Build{}
		tpl := tmpl.New(testctx.Wrap(t.Context()))
		require.NoError(t, ChTimes(build, tpl, &artifact.Artifact{
			Path: name,
		}))
	})
}

func TestTemplateEnv(t *testing.T) {
	build := config.Build{
		Env: []string{
			"FOO={{.Env.FU}}",
			"BAR={{.Env.FOO}}_{{.Env.FU}}",
			`OS={{- if eq .Os "windows" -}}
					w
				{{- else if eq .Os "darwin" -}}
					d
				{{- else if eq .Os "linux" -}}
					l
				{{- end -}}`,
		},
	}
	tpl := tmpl.New(testctx.Wrap(t.Context())).SetEnv("FU=foobar").WithArtifact(&artifact.Artifact{
		Goos: "linux",
	})

	got, err := TemplateEnv(build.Env, tpl)
	require.NoError(t, err)
	require.Equal(t, []string{
		"FOO=foobar",
		"BAR=foobar_foobar",
		"OS=l",
	}, got)
}

func TestExec(t *testing.T) {
	require.NoError(t, Exec(testctx.Wrap(t.Context()), []string{"echo", "$FOO"}, []string{"FOO=foobar"}, "."))
}

func TestExecSingleElementCommand(t *testing.T) {
	require.NoError(t, Exec(testctx.Wrap(t.Context()), []string{"true"}, nil, "."))
}

func TestExecRedactsSecrets(t *testing.T) {
	const secret = "ghp_SECURITY_REGRESSION_SENTINEL_123456789"
	env := []string{"GITHUB_TOKEN=" + secret}

	t.Run("failing command", func(t *testing.T) {
		err := Exec(testctx.Wrap(t.Context()), []string{
			"sh", "-c", `printf '%s' "$GITHUB_TOKEN" >&2; exit 1`,
		}, env, "")
		require.Error(t, err)
		require.NotContains(t, err.Error(), secret)
		require.Contains(t, err.Error(), "$GITHUB_TOKEN")
	})

	t.Run("successful command", func(t *testing.T) {
		out := captureLogs(t, func() {
			require.NoError(t, Exec(testctx.Wrap(t.Context()), []string{
				"sh", "-c", `printf '%s\n' "$GITHUB_TOKEN"`,
			}, env, ""))
		})
		require.NotContains(t, out, secret)
		require.Contains(t, out, "$GITHUB_TOKEN")
	})

	t.Run("secret split across writes", func(t *testing.T) {
		err := Exec(testctx.Wrap(t.Context()), []string{
			"sh", "-c", `printf '%s' "${GITHUB_TOKEN%%789}"; sleep 0.2; printf '%s' 789; exit 1`,
		}, env, "")
		require.Error(t, err)
		require.NotContains(t, err.Error(), secret)
		require.Contains(t, err.Error(), "$GITHUB_TOKEN")
	})

	t.Run("secret in command line", func(t *testing.T) {
		out := captureLogs(t, func() {
			require.NoError(t, Exec(testctx.Wrap(t.Context()), []string{
				"sh", "-c", "echo hello " + secret,
			}, env, ""))
		})
		require.NotContains(t, out, secret)
		require.Contains(t, out, "$GITHUB_TOKEN")
	})

	t.Run("inherited environment", func(t *testing.T) {
		t.Setenv("GITHUB_TOKEN", secret)
		err := Exec(testctx.Wrap(t.Context()), []string{
			"sh", "-c", `printf '%s' "$GITHUB_TOKEN" >&2; exit 1`,
		}, nil, "")
		require.Error(t, err)
		require.NotContains(t, err.Error(), secret)
		require.Contains(t, err.Error(), "$GITHUB_TOKEN")
	})

	t.Run("context env and startup error", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context())
		ctx.Env["BUILD_SECRET"] = secret
		var err error
		out := captureLogs(t, func() {
			log.SetLevel(log.DebugLevel)
			err = Exec(ctx, []string{"missing-builder-" + secret, "--key=" + secret}, nil, "")
		})
		require.Error(t, err)
		require.NotContains(t, err.Error(), secret)
		require.Contains(t, err.Error(), "$BUILD_SECRET")
		require.NotContains(t, out, secret)
		require.Contains(t, out, "$BUILD_SECRET")
	})
}

func TestExecWithRetry(t *testing.T) {
	t.Run("classifies raw output and redacts retry logs", func(t *testing.T) {
		const secret = "TRANSIENT_SENTINEL"
		marker := filepath.Join(t.TempDir(), "attempted")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Retry: config.Retry{
				Attempts: 2,
				Delay:    time.Millisecond,
				MaxDelay: time.Millisecond,
			},
		})

		var err error
		out := captureLogs(t, func() {
			err = ExecWithRetry(
				ctx,
				[]string{"sh", "-c", `if [ ! -f "$MARKER" ]; then touch "$MARKER"; echo "boom $BUILD_SECRET" >&2; exit 1; fi`},
				[]string{"MARKER=" + marker, "BUILD_SECRET=" + secret},
				"",
				func(raw string) bool { return bytes.Contains([]byte(raw), []byte(secret)) },
			)
		})
		require.NoError(t, err)
		require.FileExists(t, marker)
		require.Contains(t, out, "$BUILD_SECRET")
		require.NotContains(t, out, secret)
	})

	t.Run("does not retry when redaction introduces trigger text", func(t *testing.T) {
		const secret = "ghp_synthetic_exec_secret"
		attemptsFile := filepath.Join(t.TempDir(), "attempts")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Retry: config.Retry{
				Attempts: 3,
				Delay:    time.Millisecond,
				MaxDelay: time.Millisecond,
			},
		})

		err := ExecWithRetry(
			ctx,
			[]string{"sh", "-c", `echo x >> "$ATTEMPTS"; echo "$RETRY_TRIGGER_TOKEN" >&2; exit 1`},
			[]string{"ATTEMPTS=" + attemptsFile, "RETRY_TRIGGER_TOKEN=" + secret},
			"",
			func(raw string) bool { return bytes.Contains([]byte(raw), []byte("RETRY_TRIGGER_TOKEN")) },
		)
		require.Error(t, err)
		require.Contains(t, err.Error(), "$RETRY_TRIGGER_TOKEN")
		require.NotContains(t, err.Error(), secret)

		attempts, readErr := os.ReadFile(attemptsFile)
		require.NoError(t, readErr)
		require.Equal(t, "x\n", string(attempts))
	})

	t.Run("attempts 1 does not retry", func(t *testing.T) {
		attemptsFile := filepath.Join(t.TempDir(), "attempts")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Retry: config.Retry{
				Attempts: 1,
				Delay:    time.Millisecond,
				MaxDelay: time.Millisecond,
			},
		})

		err := ExecWithRetry(
			ctx,
			[]string{"sh", "-c", `echo x >> "$ATTEMPTS"; echo "transient" >&2; exit 1`},
			[]string{"ATTEMPTS=" + attemptsFile},
			"",
			func(string) bool { return true },
		)
		require.Error(t, err)

		attempts, readErr := os.ReadFile(attemptsFile)
		require.NoError(t, readErr)
		require.Equal(t, "x\n", string(attempts))
	})
}

func captureLogs(tb testing.TB, fn func()) string {
	tb.Helper()
	var b bytes.Buffer
	previous := log.Log
	log.Log = log.New(&b)
	tb.Cleanup(func() { log.Log = previous })
	fn()
	return b.String()
}
