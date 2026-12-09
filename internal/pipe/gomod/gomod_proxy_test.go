package gomod

import (
	"archive/zip"
	"bytes"
	stdctx "context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/build"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/sumdb/dirhash"
)

func TestString(t *testing.T) {
	require.NotEmpty(t, CheckGoModPipe{}.String())
	require.NotEmpty(t, ProxyPipe{}.String())
}

func TestCheckGoMod(t *testing.T) {
	t.Run("replace on snapshot", func(t *testing.T) {
		dir := testlib.Mktmp(t)
		dist := filepath.Join(dir, "dist")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: "go",
			},
			Builds: []config.Build{
				{
					ID:     "foo",
					Goos:   []string{runtime.GOOS},
					Goarch: []string{runtime.GOARCH},
					Main:   ".",
					Dir:    ".",
				},
			},
		}, testctx.Snapshot, withTestModulePath)

		fakeGoModAndSum(t, ctx.ModulePath)
		require.NoError(t, exec.CommandContext(t.Context(), "go", "mod", "edit", "-replace", "foo=../bar").Run())
		require.NoError(t, CheckGoModPipe{}.Run(ctx))
	})
	t.Run("replace block on snapshot", func(t *testing.T) {
		dir := testlib.Mktmp(t)
		dist := filepath.Join(dir, "dist")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: "go",
			},
			Builds: []config.Build{
				{
					ID:     "foo",
					Goos:   []string{runtime.GOOS},
					Goarch: []string{runtime.GOARCH},
					Main:   ".",
					Dir:    ".",
				},
			},
		}, testctx.Snapshot, withTestModulePath)

		require.NoError(t, os.WriteFile("go.mod", fmt.Appendf(nil, `module %s

replace (
	example.invalid/dependency => example.invalid/fork v1.0.0
	example.invalid/other => ../other
)
`, ctx.ModulePath), 0o666))
		require.NoError(t, CheckGoModPipe{}.Run(ctx))
	})
	t.Run("no go mod", func(t *testing.T) {
		dir := testlib.Mktmp(t)
		dist := filepath.Join(dir, "dist")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: "go",
			},
			Builds: []config.Build{
				{
					ID:     "foo",
					Goos:   []string{runtime.GOOS},
					Goarch: []string{runtime.GOARCH},
					Main:   ".",
					Dir:    ".",
				},
			},
		}, withTestModulePath)

		require.NoError(t, CheckGoModPipe{}.Run(ctx))
	})
	t.Run("unreadable go mod", func(t *testing.T) {
		dir := testlib.Mktmp(t)
		dist := filepath.Join(dir, "dist")
		// Create a directory named "go.mod" so ReadFile fails with a
		// non-ErrNotExist error.
		require.NoError(t, os.Mkdir(filepath.Join(dir, "go.mod"), 0o755))

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: "go",
			},
			Builds: []config.Build{
				{
					ID:     "foo",
					Goos:   []string{runtime.GOOS},
					Goarch: []string{runtime.GOARCH},
					Main:   ".",
					Dir:    ".",
				},
			},
		}, withTestModulePath)

		require.Error(t, CheckGoModPipe{}.Run(ctx))
	})
	t.Run("replace", func(t *testing.T) {
		dir := testlib.Mktmp(t)
		dist := filepath.Join(dir, "dist")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: "go",
			},
			Builds: []config.Build{
				{
					ID:     "foo",
					Goos:   []string{runtime.GOOS},
					Goarch: []string{runtime.GOARCH},
					Main:   ".",
					Dir:    ".",
				},
			},
		}, withTestModulePath)

		fakeGoModAndSum(t, ctx.ModulePath)
		require.NoError(t, exec.CommandContext(t.Context(), "go", "mod", "edit", "-replace", "foo=../bar").Run())
		require.ErrorIs(t, CheckGoModPipe{}.Run(ctx), ErrReplaceWithProxy)
	})
	t.Run("replace in configured module dir", func(t *testing.T) {
		dir := testlib.Mktmp(t)
		dist := filepath.Join(dir, "dist")
		require.NoError(t, os.Mkdir("src", 0o755))
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: "go",
				Dir:      "src",
			},
			Builds: []config.Build{
				{
					ID:      "foo",
					Builder: "go",
					Goos:    []string{runtime.GOOS},
					Goarch:  []string{runtime.GOARCH},
					Main:    ".",
					Dir:     "src",
				},
			},
		}, withTestModulePath)

		require.NoError(t, os.WriteFile(filepath.Join("src", "go.mod"), fmt.Appendf(nil, `module %s

replace example.invalid/dependency => example.invalid/fork v1.0.0
`, ctx.ModulePath), 0o666))
		require.ErrorIs(t, CheckGoModPipe{}.Run(ctx), ErrReplaceWithProxy)
	})
	t.Run("clean configured module dir ignores root replacement", func(t *testing.T) {
		dir := testlib.Mktmp(t)
		dist := filepath.Join(dir, "dist")
		require.NoError(t, os.Mkdir("src", 0o755))
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: "go",
				Dir:      "src",
			},
			Builds: []config.Build{
				{
					ID:      "foo",
					Builder: "go",
					Goos:    []string{runtime.GOOS},
					Goarch:  []string{runtime.GOARCH},
					Main:    ".",
					Dir:     "src",
				},
			},
		}, withTestModulePath)

		require.NoError(t, os.WriteFile("go.mod", []byte(`module example.invalid/root

replace example.invalid/dependency => example.invalid/fork v1.0.0
`), 0o666))
		require.NoError(t, os.WriteFile(filepath.Join("src", "go.mod"), fmt.Appendf(nil, `module %s
`, ctx.ModulePath), 0o666))
		require.NoError(t, CheckGoModPipe{}.Run(ctx))
	})
	t.Run("replace block", func(t *testing.T) {
		dir := testlib.Mktmp(t)
		dist := filepath.Join(dir, "dist")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: "go",
			},
			Builds: []config.Build{
				{
					ID:     "foo",
					Goos:   []string{runtime.GOOS},
					Goarch: []string{runtime.GOARCH},
					Main:   ".",
					Dir:    ".",
				},
			},
		}, withTestModulePath)

		require.NoError(t, os.WriteFile("go.mod", fmt.Appendf(nil, `module %s

replace (
	example.invalid/dependency => example.invalid/fork v1.0.0
	example.invalid/other => ../other
)
`, ctx.ModulePath), 0o666))
		require.ErrorIs(t, CheckGoModPipe{}.Run(ctx), ErrReplaceWithProxy)
	})
}

func TestGoModProxy(t *testing.T) {
	t.Run("testmod", func(t *testing.T) {
		dir := testlib.Mktmp(t)
		dist := filepath.Join(dir, "dist")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: "go",
			},
			Builds: []config.Build{
				{
					ID:     "foo",
					Goos:   []string{runtime.GOOS},
					Goarch: []string{runtime.GOARCH},
					Main:   "./cmd/fake",
				},
			},
		}, testctx.WithCurrentTag("v0.1.1"), func(ctx *context.Context) {
			ctx.ModulePath = "github.com/goreleaser/test-mod"
		})

		fakeGoModAndSum(t, ctx.ModulePath)
		require.NoError(t, ProxyPipe{}.Run(ctx))
		requireGoMod(t)
		require.Equal(t, ctx.ModulePath+"/cmd/fake", ctx.Config.Builds[0].Main)
		require.Equal(t, filepath.Join(dist, "proxy", "foo"), ctx.Config.Builds[0].Dir)
	})

	t.Run("testmod variadic main", func(t *testing.T) {
		dir := testlib.Mktmp(t)
		dist := filepath.Join(dir, "dist")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: "go",
			},
			Builds: []config.Build{
				{
					ID:     "foo",
					Goos:   []string{runtime.GOOS},
					Goarch: []string{runtime.GOARCH},
					Main:   "./...",
				},
			},
		}, testctx.WithCurrentTag("v0.1.1"), func(ctx *context.Context) {
			ctx.ModulePath = "github.com/goreleaser/test-mod"
		})

		fakeGoModAndSum(t, ctx.ModulePath)
		require.NoError(t, ProxyPipe{}.Run(ctx))
		requireGoMod(t)
		require.Equal(t, ctx.ModulePath+"/...", ctx.Config.Builds[0].Main)
		require.Equal(t, filepath.Join(dist, "proxy", "foo"), ctx.Config.Builds[0].Dir)
	})

	// this repo does not have a go.sum file, which is ok, a project might not have any dependencies
	t.Run("no go.sum", func(t *testing.T) {
		dir := testlib.Mktmp(t)
		dist := filepath.Join(dir, "dist")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: "go",
			},
			Builds: []config.Build{
				{
					ID:     "foo",
					Goos:   []string{runtime.GOOS},
					Goarch: []string{runtime.GOARCH},
				},
			},
		}, testctx.WithCurrentTag("v0.0.1"), func(ctx *context.Context) {
			ctx.ModulePath = "github.com/goreleaser/example-mod-proxy"
		})

		fakeGoMod(t, ctx.ModulePath)
		require.NoError(t, ProxyPipe{}.Run(ctx))
		requireGoMod(t)
		require.Equal(t, ctx.ModulePath, ctx.Config.Builds[0].Main)
		require.Equal(t, filepath.Join(dist, "proxy", "foo"), ctx.Config.Builds[0].Dir)
	})

	t.Run("goreleaser with main.go", func(t *testing.T) {
		dir := testlib.Mktmp(t)
		dist := filepath.Join(dir, "dist")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: "go",
			},
			Builds: []config.Build{
				{
					ID:     "foo",
					Goos:   []string{runtime.GOOS},
					Goarch: []string{runtime.GOARCH},
					Main:   "main.go",
				},
			},
		}, withTestModulePath, testctx.WithCurrentTag("v0.1.1"))

		fakeGoModAndSum(t, ctx.ModulePath)
		require.NoError(t, ProxyPipe{}.Run(ctx))
		requireGoMod(t)
		require.Equal(t, ctx.ModulePath, ctx.Config.Builds[0].Main)
		require.Equal(t, filepath.Join(dist, "proxy", "foo"), ctx.Config.Builds[0].Dir)
	})

	t.Run("mixed builders", func(t *testing.T) {
		dir := testlib.Mktmp(t)
		dist := filepath.Join(dir, "dist")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: fakeGoBinary(t),
			},
			Builds: []config.Build{
				{
					ID:      "go-app",
					Builder: "go",
					Goos:    []string{runtime.GOOS},
					Goarch:  []string{runtime.GOARCH},
					Main:    "./cmd/fake",
				},
				{
					ID:      "rust-app",
					Builder: "rust",
					Dir:     "rust",
					Main:    ".",
				},
			},
		}, withTestModulePath, testctx.WithCurrentTag("v0.1.1"))

		fakeGoModAndSum(t, ctx.ModulePath)
		require.NoError(t, ProxyPipe{}.Run(ctx))
		require.Equal(t, ctx.ModulePath+"/cmd/fake", ctx.Config.Builds[0].Main)
		require.Equal(t, filepath.Join(dist, "proxy", "go-app"), ctx.Config.Builds[0].Dir)
		require.Equal(t, "./cmd/fake", ctx.Config.Builds[0].UnproxiedMain)
		require.Empty(t, ctx.Config.Builds[0].UnproxiedDir)
		require.Equal(t, "rust", ctx.Config.Builds[1].Dir)
		require.Equal(t, ".", ctx.Config.Builds[1].Main)
		require.Empty(t, ctx.Config.Builds[1].UnproxiedDir)
		require.Empty(t, ctx.Config.Builds[1].UnproxiedMain)
	})

	t.Run("uses configured env precedence", func(t *testing.T) {
		t.Setenv("GOPROXY", "off")
		dir := testlib.Mktmp(t)
		dist := filepath.Join(dir, "dist")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Env: []string{
				"GOPROXY=https://root.example",
				"VERIFY_ROOT=from-root",
				"VERIFY_OVERRIDE=root",
			},
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: fakeGoBinaryExpectingEnv(t),
				Env: []string{
					"GOPROXY=https://gomod.example",
					"VERIFY_OVERRIDE=gomod",
				},
			},
			Builds: []config.Build{
				{
					ID:      "foo",
					Builder: "go",
					Goos:    []string{runtime.GOOS},
					Goarch:  []string{runtime.GOARCH},
					Main:    ".",
				},
			},
		}, withTestModulePath, testctx.WithCurrentTag("v0.1.1"))

		fakeGoModAndSum(t, ctx.ModulePath)
		require.NoError(t, ProxyPipe{}.Run(ctx))
	})
}

func TestProxyDescription(t *testing.T) {
	require.NotEmpty(t, ProxyPipe{}.String())
}

func TestSkipProxy(t *testing.T) {
	t.Run("skip false gomod.proxy", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context())
		require.True(t, ProxyPipe{}.Skip(ctx))
		require.True(t, CheckGoModPipe{}.Skip(ctx))
	})

	t.Run("skip snapshot", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			GoMod: config.GoMod{
				Proxy: true,
			},
		}, withTestModulePath, testctx.Snapshot)

		require.True(t, ProxyPipe{}.Skip(ctx))
		require.False(t, CheckGoModPipe{}.Skip(ctx))
	})

	t.Run("skip not a go module", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			GoMod: config.GoMod{
				Proxy: true,
			},
		}, func(ctx *context.Context) { ctx.ModulePath = "" })

		require.True(t, ProxyPipe{}.Skip(ctx))
		require.True(t, CheckGoModPipe{}.Skip(ctx))
	})

	t.Run("dont skip", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			GoMod: config.GoMod{
				Proxy: true,
			},
		}, withTestModulePath)

		require.False(t, ProxyPipe{}.Skip(ctx))
		require.False(t, CheckGoModPipe{}.Skip(ctx))
	})
}

func TestErrors(t *testing.T) {
	ogerr := errors.New("fake")
	t.Run("detailed", func(t *testing.T) {
		err := newDetailedErrProxy(ogerr, "some details")
		require.ErrorContains(t, err, "failed to proxy module")
		require.ErrorContains(t, err, "details")
		require.ErrorIs(t, err, ogerr)
	})

	t.Run("normal", func(t *testing.T) {
		err := newErrProxy(ogerr)
		require.ErrorContains(t, err, "failed to proxy module")
		require.ErrorIs(t, err, ogerr)
	})
}

func TestIsProxyRetriable(t *testing.T) {
	t.Run("404 not found", func(t *testing.T) {
		err := newDetailedErrProxy(errors.New("exit status 1"), "go: downloading github.com/foo/bar v1.0.0\nreading https://sum.golang.org/lookup/github.com/foo/bar@v1.0.0: 404 Not Found\n\tserver response: not found: github.com/foo/bar@v1.0.0: invalid version: unknown revision v1.0.0")
		require.True(t, isProxyRetriable(err))
	})

	t.Run("http2 stream internal error", func(t *testing.T) {
		err := newDetailedErrProxy(errors.New("exit status 1"), `github.com/ulikunitz/xz@v0.5.11: read "https://proxy.golang.org/github.com/ulikunitz/xz/@v/v0.5.11.zip": stream error: stream ID 67; INTERNAL_ERROR; received from peer`)
		require.True(t, isProxyRetriable(err))
	})

	t.Run("unexpected EOF", func(t *testing.T) {
		err := newDetailedErrProxy(errors.New("exit status 1"), `example.com/dep@v1.0.0: read "https://proxy.golang.org/example.com/dep/@v/v1.0.0.zip": unexpected EOF`)
		require.True(t, isProxyRetriable(err))
	})

	t.Run("503 service unavailable", func(t *testing.T) {
		err := newDetailedErrProxy(errors.New("exit status 1"), `go: example.com/dep@v1.0.0: reading https://proxy.golang.org/example.com/dep/@v/v1.0.0.zip: 503 Service Unavailable`)
		require.True(t, isProxyRetriable(err))
	})

	t.Run("tls handshake timeout", func(t *testing.T) {
		err := newDetailedErrProxy(errors.New("exit status 1"), `go: example.com/dep@v1.0.0: Get "https://proxy.golang.org/example.com/dep/@v/v1.0.0.zip": net/http: TLS handshake timeout`)
		require.True(t, isProxyRetriable(err))
	})

	t.Run("403 forbidden", func(t *testing.T) {
		err := newDetailedErrProxy(errors.New("exit status 1"), `go: example.com/dep@v1.0.0: reading https://proxy.example.com/example.com/dep/@v/v1.0.0.zip: 403 Forbidden`)
		require.False(t, isProxyRetriable(err))
	})

	t.Run("checksum mismatch", func(t *testing.T) {
		err := newDetailedErrProxy(errors.New("exit status 1"), "verifying example.com/dep@v1.0.0: checksum mismatch\nSECURITY ERROR")
		require.False(t, isProxyRetriable(err))
	})

	t.Run("other error", func(t *testing.T) {
		err := newDetailedErrProxy(errors.New("exit status 1"), "go: some other error")
		require.False(t, isProxyRetriable(err))
	})

	t.Run("non-proxy error", func(t *testing.T) {
		err := errors.New("some random error")
		require.False(t, isProxyRetriable(err))
	})

	t.Run("no details", func(t *testing.T) {
		err := newErrProxy(errors.New("exit status 1"))
		require.False(t, isProxyRetriable(err))
	})
}

func requireGoMod(tb testing.TB) {
	tb.Helper()

	mod, err := os.ReadFile("dist/proxy/foo/go.mod")
	require.NoError(tb, err)
	require.Contains(tb, string(mod), fmt.Sprintf(`module foo

go %s
`, testlib.GoVersion))
}

func fakeGoModAndSum(tb testing.TB, module string) {
	tb.Helper()

	fakeGoMod(tb, module)
	require.NoError(tb, os.WriteFile("go.sum", []byte("\n"), 0o666))
}

func fakeGoMod(tb testing.TB, module string) {
	tb.Helper()
	require.NoError(tb, os.WriteFile("go.mod", fmt.Appendf(nil, "module %s\n", module), 0o666))
}

func fakeGoBinary(tb testing.TB) string {
	tb.Helper()
	bin := filepath.Join(tb.TempDir(), "go.bin")
	content := []byte("#!/bin/sh\nexit 0")
	if testlib.IsWindows() {
		bin = strings.Replace(bin, ".bin", ".bat", 1)
		content = []byte("@echo off\r\nexit /b 0")
	}
	require.NoError(tb, os.WriteFile(bin, content, 0o755))
	return bin
}

func fakeGoBinaryExpectingEnv(tb testing.TB) string {
	tb.Helper()
	bin := filepath.Join(tb.TempDir(), "go.bin")
	content := []byte(strings.Join([]string{
		"#!/bin/sh",
		`[ "$VERIFY_ROOT" = "from-root" ] || { echo "VERIFY_ROOT=$VERIFY_ROOT"; exit 1; }`,
		`if [ "$1" = "get" ]; then`,
		`  [ "$GOPROXY" = "https://gomod.example" ] || { echo "GOPROXY=$GOPROXY"; exit 1; }`,
		`  [ "$VERIFY_OVERRIDE" = "gomod" ] || { echo "VERIFY_OVERRIDE=$VERIFY_OVERRIDE"; exit 1; }`,
		`else`,
		`  [ "$GOPROXY" = "https://root.example" ] || { echo "GOPROXY=$GOPROXY"; exit 1; }`,
		`  [ "$VERIFY_OVERRIDE" = "root" ] || { echo "VERIFY_OVERRIDE=$VERIFY_OVERRIDE"; exit 1; }`,
		`fi`,
		"exit 0",
	}, "\n"))
	if testlib.IsWindows() {
		bin = strings.Replace(bin, ".bin", ".bat", 1)
		content = []byte(strings.Join([]string{
			"@echo off",
			`if not "%VERIFY_ROOT%"=="from-root" (`,
			`  echo VERIFY_ROOT=%VERIFY_ROOT%`,
			`  exit /b 1`,
			`)`,
			`if "%1"=="get" (`,
			`  if not "%GOPROXY%"=="https://gomod.example" (`,
			`    echo GOPROXY=%GOPROXY%`,
			`    exit /b 1`,
			`  )`,
			`  if not "%VERIFY_OVERRIDE%"=="gomod" (`,
			`    echo VERIFY_OVERRIDE=%VERIFY_OVERRIDE%`,
			`    exit /b 1`,
			`  )`,
			`) else (`,
			`  if not "%GOPROXY%"=="https://root.example" (`,
			`    echo GOPROXY=%GOPROXY%`,
			`    exit /b 1`,
			`  )`,
			`  if not "%VERIFY_OVERRIDE%"=="root" (`,
			`    echo VERIFY_OVERRIDE=%VERIFY_OVERRIDE%`,
			`    exit /b 1`,
			`  )`,
			`)`,
			"exit /b 0",
		}, "\r\n"))
	}
	require.NoError(tb, os.WriteFile(bin, content, 0o755))
	return bin
}

func withTestModulePath(ctx *context.Context) {
	ctx.ModulePath = "github.com/goreleaser/test-mod"
}

func TestGoModProxyRetriesMasked404(t *testing.T) {
	testlib.SkipIfWindows(t, "uses sh fake go binary")

	dir := testlib.Mktmp(t)
	dist := filepath.Join(dir, "dist")
	marker := filepath.Join(dir, "attempted")
	bin := filepath.Join(t.TempDir(), "go.bin")
	script := fmt.Sprintf(`#!/bin/sh
if [ ! -f %q ]; then
	touch %q
	echo "reading https://sum.golang.org/lookup/mod@v1.0.0: 404 Not Found" >&2
	exit 1
fi
exit 0
`, marker, marker)
	require.NoError(t, os.WriteFile(bin, []byte(script), 0o755))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		Retry: config.Retry{
			Attempts: 2,
			Delay:    time.Millisecond,
			MaxDelay: time.Millisecond,
		},
		GoMod: config.GoMod{
			Proxy:    true,
			GoBinary: bin,
		},
		Builds: []config.Build{
			{
				ID:     "foo",
				Goos:   []string{runtime.GOOS},
				Goarch: []string{runtime.GOARCH},
			},
		},
	}, testctx.WithCurrentTag("v1.0.0"), testctx.WithEnv(map[string]string{
		"PROXY_TOKEN": "404",
	}), withTestModulePath)

	fakeGoMod(t, ctx.ModulePath)

	var logs bytes.Buffer
	log.Log = log.New(&logs)
	t.Cleanup(func() { log.Log = log.New(os.Stderr) })

	require.NoError(t, ProxyPipe{}.Run(ctx))
	require.FileExists(t, marker)
	require.Contains(t, logs.String(), "$PROXY_TOKEN Not Found")
	require.NotContains(t, logs.String(), "404")
}

func TestGoModProxyDoesNotRetryPermanentError(t *testing.T) {
	testlib.SkipIfWindows(t, "uses sh fake go binary")

	dir := testlib.Mktmp(t)
	dist := filepath.Join(dir, "dist")
	attemptsFile := filepath.Join(dir, "attempts")
	bin := filepath.Join(t.TempDir(), "go.bin")
	script := fmt.Sprintf(`#!/bin/sh
echo x >> %q
echo "403 Forbidden" >&2
exit 1
`, attemptsFile)
	require.NoError(t, os.WriteFile(bin, []byte(script), 0o755))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		Retry: config.Retry{
			Attempts: 3,
			Delay:    time.Millisecond,
			MaxDelay: time.Millisecond,
		},
		GoMod: config.GoMod{
			Proxy:    true,
			GoBinary: bin,
		},
		Builds: []config.Build{
			{
				ID:     "foo",
				Goos:   []string{runtime.GOOS},
				Goarch: []string{runtime.GOARCH},
			},
		},
	}, testctx.WithCurrentTag("v1.0.0"), withTestModulePath)

	fakeGoMod(t, ctx.ModulePath)

	err := ProxyPipe{}.Run(ctx)
	require.ErrorContains(t, err, "403 Forbidden")
	attempts, readErr := os.ReadFile(attemptsFile)
	require.NoError(t, readErr)
	require.Equal(t, "x\n", string(attempts))
}

func TestGoModProxyDownloadsTransitiveDepsWithRetry(t *testing.T) {
	targetOS := "windows"
	excludedOS := "linux"
	if runtime.GOOS == "windows" {
		targetOS = "linux"
		excludedOS = "windows"
	}

	appMod := "module example.com/app\n\ngo 1.22\n\nrequire (\n\texample.com/dep v1.0.0\n\texample.com/taggeddep v1.0.0\n\texample.com/excludedos v1.0.0\n\texample.com/unused v1.0.0\n)\n"
	appZip := makeModuleZip(t, "example.com/app@v1.0.0", map[string]string{
		"go.mod":            appMod,
		"cmd/app/main.go":   "package main\n\nimport (\n\t\"fmt\"\n\t\"example.com/dep\"\n)\n\nfunc main() { fmt.Println(dep.Msg, extraMsg()) }\n",
		"cmd/app/tagged.go": "//go:build release\n\npackage main\n\nimport \"example.com/taggeddep\"\n\nfunc extraMsg() string { return taggeddep.Msg }\n",
		"cmd/app/excl.go":   fmt.Sprintf("//go:build %s\n\npackage main\n\nimport _ \"example.com/excludedos\"\n", excludedOS),
		"cmd/other/main.go": "package main\n\nimport (\n\t\"fmt\"\n\t\"example.com/unused\"\n)\n\nfunc main() { fmt.Println(unused.Msg) }\n",
	})
	depMod := "module example.com/dep\n\ngo 1.22\n"
	depZip := makeModuleZip(t, "example.com/dep@v1.0.0", map[string]string{
		"go.mod": depMod,
		"dep.go": "package dep\n\nconst Msg = \"ok\"\n",
	})
	taggedMod := "module example.com/taggeddep\n\ngo 1.22\n"
	taggedZip := makeModuleZip(t, "example.com/taggeddep@v1.0.0", map[string]string{
		"go.mod":       taggedMod,
		"taggeddep.go": "package taggeddep\n\nconst Msg = \"release\"\n",
	})
	excludedMod := "module example.com/excludedos\n\ngo 1.22\n"
	unusedMod := "module example.com/unused\n\ngo 1.22\n"

	hashZip := func(data []byte) string {
		t.Helper()
		f := filepath.Join(t.TempDir(), "mod.zip")
		require.NoError(t, os.WriteFile(f, data, 0o644))
		h, err := dirhash.HashZip(f, dirhash.DefaultHash)
		require.NoError(t, err)
		return h
	}
	hashMod := func(mod string) string {
		t.Helper()
		h, err := dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(mod)), nil
		})
		require.NoError(t, err)
		return h
	}

	truncateOnce := func(hits *atomic.Int32, w http.ResponseWriter, data []byte) {
		if hits.Add(1) == 1 {
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data[:min(16, len(data))])
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
			return
		}
		_, _ = w.Write(data)
	}

	var depZipHits, taggedZipHits, excludedZipHits, unusedZipHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/example.com/app/@v/v1.0.0.info":
			_, _ = w.Write([]byte(`{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`))
		case "/example.com/app/@v/v1.0.0.mod":
			_, _ = w.Write([]byte(appMod))
		case "/example.com/app/@v/v1.0.0.zip":
			_, _ = w.Write(appZip)
		case "/example.com/dep/@v/v1.0.0.info":
			_, _ = w.Write([]byte(`{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`))
		case "/example.com/dep/@v/v1.0.0.mod":
			_, _ = w.Write([]byte(depMod))
		case "/example.com/dep/@v/v1.0.0.zip":
			truncateOnce(&depZipHits, w, depZip)
		case "/example.com/taggeddep/@v/v1.0.0.info":
			_, _ = w.Write([]byte(`{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`))
		case "/example.com/taggeddep/@v/v1.0.0.mod":
			_, _ = w.Write([]byte(taggedMod))
		case "/example.com/taggeddep/@v/v1.0.0.zip":
			truncateOnce(&taggedZipHits, w, taggedZip)
		case "/example.com/excludedos/@v/v1.0.0.info":
			_, _ = w.Write([]byte(`{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`))
		case "/example.com/excludedos/@v/v1.0.0.mod":
			_, _ = w.Write([]byte(excludedMod))
		case "/example.com/excludedos/@v/v1.0.0.zip":
			excludedZipHits.Add(1)
			http.NotFound(w, r)
		case "/example.com/unused/@v/v1.0.0.info":
			_, _ = w.Write([]byte(`{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`))
		case "/example.com/unused/@v/v1.0.0.mod":
			_, _ = w.Write([]byte(unusedMod))
		case "/example.com/unused/@v/v1.0.0.zip":
			unusedZipHits.Add(1)
			http.Error(w, "forbidden", http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	dir := testlib.Mktmp(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "cmd", "app"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cmd", "app", "main.go"), []byte("package main\nfunc main() {}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n\ngo 1.22\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.sum"), fmt.Appendf(nil,
		"example.com/dep v1.0.0 %s\nexample.com/dep v1.0.0/go.mod %s\n"+
			"example.com/taggeddep v1.0.0 %s\nexample.com/taggeddep v1.0.0/go.mod %s\n"+
			"example.com/excludedos v1.0.0/go.mod %s\nexample.com/unused v1.0.0/go.mod %s\n",
		hashZip(depZip), hashMod(depMod),
		hashZip(taggedZip), hashMod(taggedMod),
		hashMod(excludedMod), hashMod(unusedMod),
	), 0o644))

	proxyModCache := filepath.Join(t.TempDir(), "proxy-gomodcache")
	buildCacheRoot := filepath.Join(t.TempDir(), "build-gomodcache")
	expectedExt := ""
	if targetOS == "windows" {
		expectedExt = ".exe"
	}
	buildModCache := filepath.Join(buildCacheRoot, "app"+expectedExt+expectedExt)
	goCache := filepath.Join(t.TempDir(), "gocache")
	for _, mc := range []string{proxyModCache, buildModCache} {
		t.Cleanup(func() {
			//nolint:usetesting // t.Context() is already canceled when t.Cleanup runs.
			cmd := exec.CommandContext(stdctx.Background(), "go", "clean", "-modcache")
			cmd.Env = append(os.Environ(), "GOMODCACHE="+mc)
			_ = cmd.Run()
		})
	}

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: filepath.Join(dir, "dist"),
		Retry: config.Retry{
			Attempts: 3,
			Delay:    time.Millisecond,
			MaxDelay: time.Millisecond,
		},
		GoMod: config.GoMod{
			Proxy:    true,
			GoBinary: "go",
			Env:      []string{"GOMODCACHE=" + proxyModCache},
		},
		Builds: []config.Build{
			{
				ID:      "app",
				Builder: "go",
				Binary:  "app",
				Main:    "./cmd/app",
				Goos:    []string{targetOS, excludedOS},
				Goarch:  []string{"amd64"},
				Tags:    []string{"release"},
				Env:     []string{"CGO_ENABLED=0", "GOMODCACHE=" + filepath.Join(buildCacheRoot, "{{ .ArtifactName }}{{ .Ext }}")},
			},
		},
	}, testctx.WithCurrentTag("v1.0.0"), testctx.WithEnv(map[string]string{
		"GOPROXY": srv.URL,
		"GOSUMDB": "off",
		"GOCACHE": goCache,
	}), func(ctx *context.Context) {
		ctx.ModulePath = "example.com/app"
		ctx.Partial = true
		ctx.PartialTarget = targetOS + "_amd64"
	})

	require.NoError(t, build.Pipe{}.Default(ctx))
	require.NoError(t, ProxyPipe{}.Run(ctx))
	require.Equal(t, int32(2), depZipHits.Load())
	require.Equal(t, int32(2), taggedZipHits.Load())
	require.Equal(t, int32(0), excludedZipHits.Load())
	require.Equal(t, int32(0), unusedZipHits.Load())

	// Running the real build pipe offline proves ProxyPipe warmed the selected
	// target's artifact/ext-templated GOMODCACHE (not gomod.env's) including
	// release-tagged deps while skipping excluded partial-build targets.
	ctx.Env["GOPROXY"] = "off"
	require.NoError(t, build.Pipe{}.Run(ctx))
	require.Len(t, ctx.Artifacts.List(), 1)
	require.FileExists(t, ctx.Artifacts.List()[0].Path)
}

func TestGoModProxyPrefetchMatchesBuildCacheTemplates(t *testing.T) {
	appMod := "module example.com/app\n\ngo 1.22\n\nrequire example.com/dep v1.0.0\n"
	appZip := makeModuleZip(t, "example.com/app@v1.0.0", map[string]string{
		"go.mod":  appMod,
		"main.go": "package main\n\nimport (\n\t\"fmt\"\n\t\"example.com/dep\"\n)\n\nfunc main() { fmt.Println(dep.Msg) }\n",
	})
	depMod := "module example.com/dep\n\ngo 1.22\n"
	depZip := makeModuleZip(t, "example.com/dep@v1.0.0", map[string]string{
		"go.mod": depMod,
		"dep.go": "package dep\n\nconst Msg = \"ok\"\n",
	})
	depZipFile := filepath.Join(t.TempDir(), "dep.zip")
	require.NoError(t, os.WriteFile(depZipFile, depZip, 0o644))
	depZipHash, err := dirhash.HashZip(depZipFile, dirhash.DefaultHash)
	require.NoError(t, err)
	depModHash, err := dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(depMod)), nil
	})
	require.NoError(t, err)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/example.com/app/@v/v1.0.0.info":
			_, _ = w.Write([]byte(`{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`))
		case "/example.com/app/@v/v1.0.0.mod":
			_, _ = w.Write([]byte(appMod))
		case "/example.com/app/@v/v1.0.0.zip":
			_, _ = w.Write(appZip)
		case "/example.com/dep/@v/v1.0.0.info":
			_, _ = w.Write([]byte(`{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`))
		case "/example.com/dep/@v/v1.0.0.mod":
			_, _ = w.Write([]byte(depMod))
		case "/example.com/dep/@v/v1.0.0.zip":
			_, _ = w.Write(depZip)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	cleanModCache := func(t *testing.T, mc string) {
		t.Helper()
		t.Cleanup(func() {
			//nolint:usetesting // t.Context() is already canceled when t.Cleanup runs.
			cmd := exec.CommandContext(stdctx.Background(), "go", "clean", "-modcache")
			cmd.Env = append(os.Environ(), "GOMODCACHE="+mc)
			_ = cmd.Run()
		})
	}

	setupDir := func(t *testing.T) string {
		t.Helper()
		dir := testlib.Mktmp(t)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n\ngo 1.22\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go.sum"), fmt.Appendf(nil,
			"example.com/dep v1.0.0 %s\nexample.com/dep v1.0.0/go.mod %s\n",
			depZipHash, depModHash,
		), 0o644))
		return dir
	}

	t.Run("arm abi template", func(t *testing.T) {
		dir := setupDir(t)
		proxyModCache := filepath.Join(t.TempDir(), "proxy-gomodcache")
		buildCacheRoot := filepath.Join(t.TempDir(), "build-gomodcache")
		buildModCache := filepath.Join(buildCacheRoot, "modules-softfloat")
		goCache := filepath.Join(t.TempDir(), "gocache")
		cleanModCache(t, proxyModCache)
		cleanModCache(t, buildModCache)

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: filepath.Join(dir, "dist"),
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: "go",
				Env:      []string{"GOMODCACHE=" + proxyModCache},
			},
			Builds: []config.Build{
				{
					ID:      "app",
					Builder: "go",
					Binary:  "app",
					Main:    ".",
					Targets: []string{"linux_arm_7,softfloat"},
					Env:     []string{"CGO_ENABLED=0", "GOMODCACHE=" + filepath.Join(buildCacheRoot, "modules-{{ .Abi }}")},
				},
			},
		}, testctx.WithCurrentTag("v1.0.0"), testctx.WithEnv(map[string]string{
			"GOPROXY": srv.URL,
			"GOSUMDB": "off",
			"GOCACHE": goCache,
		}), func(ctx *context.Context) {
			ctx.ModulePath = "example.com/app"
		})

		require.NoError(t, build.Pipe{}.Default(ctx))
		require.NoError(t, ProxyPipe{}.Run(ctx))

		ctx.Env["GOPROXY"] = "off"
		require.NoError(t, build.Pipe{}.Run(ctx))
		require.Len(t, ctx.Artifacts.List(), 1)
		require.FileExists(t, ctx.Artifacts.List()[0].Path)
	})

	t.Run("buildmode override uses base ext", func(t *testing.T) {
		dir := setupDir(t)
		proxyModCache := filepath.Join(t.TempDir(), "proxy-gomodcache")
		buildCacheRoot := filepath.Join(t.TempDir(), "build-gomodcache")
		buildModCache := filepath.Join(buildCacheRoot, "modules")
		goCache := filepath.Join(t.TempDir(), "gocache")
		cleanModCache(t, proxyModCache)
		cleanModCache(t, buildModCache)

		// Wrap go so `list` runs real go while `build` verifies GOMODCACHE matches
		// the base-ext cache warmed by ProxyPipe without needing a C cross-compiler.
		goPath, err := exec.LookPath("go")
		require.NoError(t, err)
		logFile := filepath.Join(t.TempDir(), "gomodcache.log")
		wrapper := filepath.Join(t.TempDir(), "go-wrap.sh")
		script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"build\" ]; then\n  printf '%%s' \"$GOMODCACHE\" > %q\n  exit 0\nfi\nexec %q \"$@\"\n", logFile, goPath)
		if testlib.IsWindows() {
			wrapper = filepath.Join(t.TempDir(), "go-wrap.bat")
			script = fmt.Sprintf("@echo off\r\nif \"%%1\"==\"build\" (\r\n  <nul set /p=%%GOMODCACHE%%>%q\r\n  exit /b 0\r\n)\r\n%q %%*\r\n", logFile, goPath)
		}
		require.NoError(t, os.WriteFile(wrapper, []byte(script), 0o755))

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: filepath.Join(dir, "dist"),
			GoMod: config.GoMod{
				Proxy:    true,
				GoBinary: "go",
				Env:      []string{"GOMODCACHE=" + proxyModCache},
			},
			Builds: []config.Build{
				{
					ID:      "app",
					Builder: "go",
					Binary:  "app",
					Main:    ".",
					Tool:    wrapper,
					Targets: []string{"linux_amd64_v1"},
					Env:     []string{"GOMODCACHE=" + filepath.Join(buildCacheRoot, "modules{{ .Ext }}")},
					BuildDetailsOverrides: []config.BuildDetailsOverride{
						{
							Goos:      "linux",
							Goarch:    "amd64",
							Buildmode: "c-shared",
						},
					},
				},
			},
		}, testctx.WithCurrentTag("v1.0.0"), testctx.WithEnv(map[string]string{
			"GOPROXY": srv.URL,
			"GOSUMDB": "off",
			"GOCACHE": goCache,
		}), func(ctx *context.Context) {
			ctx.ModulePath = "example.com/app"
		})

		require.NoError(t, build.Pipe{}.Default(ctx))
		require.NoError(t, ProxyPipe{}.Run(ctx))
		require.DirExists(t, buildModCache)
		require.NoDirExists(t, buildModCache+".so")

		ctx.Env["GOPROXY"] = "off"
		require.NoError(t, build.Pipe{}.Run(ctx))
		gotCache, err := os.ReadFile(logFile)
		require.NoError(t, err)
		require.Equal(t, buildModCache, string(gotCache))
	})
}

func makeModuleZip(tb testing.TB, prefix string, files map[string]string) []byte {
	tb.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(prefix + "/" + name)
		require.NoError(tb, err)
		_, err = w.Write([]byte(body))
		require.NoError(tb, err)
	}
	require.NoError(tb, zw.Close())
	return buf.Bytes()
}

func TestGoModProxyDoesNotRetryWhenMaskingIntroduces404(t *testing.T) {
	testlib.SkipIfWindows(t, "uses sh fake go binary")

	dir := testlib.Mktmp(t)
	dist := filepath.Join(dir, "dist")
	attemptsFile := filepath.Join(dir, "attempts")
	bin := filepath.Join(t.TempDir(), "go.bin")
	secret := "ghp_synthetic_proxy_secret"
	script := fmt.Sprintf(`#!/bin/sh
echo x >> %q
echo "%s Not Found" >&2
exit 1
`, attemptsFile, secret)
	require.NoError(t, os.WriteFile(bin, []byte(script), 0o755))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		Retry: config.Retry{
			Attempts: 3,
			Delay:    time.Millisecond,
			MaxDelay: time.Millisecond,
		},
		GoMod: config.GoMod{
			Proxy:    true,
			GoBinary: bin,
		},
		Builds: []config.Build{
			{
				ID:     "foo",
				Goos:   []string{runtime.GOOS},
				Goarch: []string{runtime.GOARCH},
			},
		},
	}, testctx.WithCurrentTag("v1.0.0"), testctx.WithEnv(map[string]string{
		"PROXY404": secret,
	}), withTestModulePath)

	fakeGoMod(t, ctx.ModulePath)

	err := ProxyPipe{}.Run(ctx)
	require.Error(t, err)
	require.Contains(t, err.Error(), "$PROXY404 Not Found")
	require.NotContains(t, err.Error(), secret)
	attempts, readErr := os.ReadFile(attemptsFile)
	require.NoError(t, readErr)
	require.Equal(t, "x\n", string(attempts))
}
