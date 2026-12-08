package golang

import (
	"archive/zip"
	"bytes"
	stdctx "context"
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
	"github.com/goreleaser/goreleaser/v2/internal/pipe/gomod"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	api "github.com/goreleaser/goreleaser/v2/pkg/build"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/sumdb/dirhash"
)

func TestIsTransientGoModDownloadOutput(t *testing.T) {
	t.Run("retriable diagnostics", func(t *testing.T) {
		cases := []struct {
			name   string
			output string
		}{
			{
				name:   "reported HTTP/2 stream INTERNAL_ERROR on zip read",
				output: `/home/runner/go/pkg/mod/github.com/containers/image/v5@v5.30.2/pkg/compression/compression.go:14:2: github.com/ulikunitz/xz@v0.5.11: read "https://proxy.golang.org/github.com/ulikunitz/xz/@v/v0.5.11.zip": stream error: stream ID 67; INTERNAL_ERROR; received from peer`,
			},
			{
				name:   "HTTP/2 GOAWAY on zip read",
				output: `go: github.com/foo/bar@v1.2.3: read "https://proxy.golang.org/github.com/foo/bar/@v/v1.2.3.zip": http2: server sent GOAWAY and closed the connection`,
			},
			{
				name:   "HTTP/2 client connection lost",
				output: `go: github.com/foo/bar@v1.2.3: Get "https://proxy.golang.org/github.com/foo/bar/@v/v1.2.3.zip": http2: client connection lost`,
			},
			{
				name:   "unexpected EOF reading module zip",
				output: `go: example.com/dep@v1.0.0: read "http://127.0.0.1:45678/example.com/dep/@v/v1.0.0.zip": unexpected EOF`,
			},
			{
				name:   "EOF reading module zip with CRLF",
				output: "go: downloading example.com/dep v1.0.0\r\ngo: example.com/dep@v1.0.0: read \"https://proxy.golang.org/example.com/dep/@v/v1.0.0.zip\": EOF\r\n",
			},
			{
				name:   "connection reset by peer",
				output: `go: example.com/dep@v1.0.0: Get "https://proxy.golang.org/example.com/dep/@v/v1.0.0.zip": read tcp 10.0.0.1:12345->142.250.0.1:443: read: connection reset by peer`,
			},
			{
				name:   "i/o timeout",
				output: `go: example.com/dep@v1.0.0: Get "https://proxy.golang.org/example.com/dep/@v/v1.0.0.mod": dial tcp 142.250.0.1:443: i/o timeout`,
			},
			{
				name:   "TLS handshake timeout",
				output: `go: example.com/dep@v1.0.0: Get "https://proxy.golang.org/example.com/dep/@v/v1.0.0.info": net/http: TLS handshake timeout`,
			},
			{
				name:   "timeout awaiting response headers",
				output: `go: example.com/dep@v1.0.0: Get "https://proxy.golang.org/example.com/dep/@v/v1.0.0.zip": net/http: timeout awaiting response headers`,
			},
			{
				name:   "proxy 503",
				output: `go: example.com/dep@v1.0.0: reading https://proxy.golang.org/example.com/dep/@v/v1.0.0.zip: 503 Service Unavailable`,
			},
			{
				name:   "proxy 502 with port",
				output: `go: example.com/dep@v1.0.0: reading http://127.0.0.1:8080/example.com/dep/@v/v1.0.0.zip: 502 Bad Gateway`,
			},
			{
				name:   "proxy 500",
				output: `go: example.com/dep@v1.0.0: reading https://proxy.golang.org/example.com/dep/@v/v1.0.0.zip: 500 Internal Server Error`,
			},
			{
				name:   "proxy 504",
				output: `go: example.com/dep@v1.0.0: reading https://proxy.golang.org/example.com/dep/@v/v1.0.0.zip: 504 Gateway Timeout`,
			},
			{
				name:   "proxy 429",
				output: `go: example.com/dep@v1.0.0: reading https://proxy.golang.org/example.com/dep/@v/v1.0.0.zip: 429 Too Many Requests`,
			},
			{
				name:   "sumdb lookup 503",
				output: `verifying example.com/dep@v1.0.0: reading https://sum.golang.org/lookup/example.com/dep@v1.0.0: 503 Service Unavailable`,
			},
			{
				name:   "sumdb lookup unexpected EOF",
				output: `verifying example.com/dep@v1.0.0: reading http://127.0.0.1:45678/sumdb/sum.golang.org/lookup/example.com/dep@v1.0.0: unexpected EOF`,
			},
			{
				name:   "redirected module zip Get EOF",
				output: `example.com/dep@v1.0.0: Get "http://127.0.0.1:45678/objects/download.zip": EOF`,
			},
			{
				name:   "redirected module zip 503",
				output: `example.com/dep@v1.0.0: reading http://127.0.0.1:45678/objects/download.zip: 503 Service Unavailable`,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				require.True(t, isTransientGoModDownloadOutput(tc.output))
			})
		}
	})

	t.Run("non-retriable diagnostics", func(t *testing.T) {
		cases := []struct {
			name   string
			output string
		}{
			{
				name:   "compiler output mentioning INTERNAL_ERROR",
				output: `./main.go:10:2: undefined: INTERNAL_ERROR`,
			},
			{
				name:   "compiler output mentioning stream error",
				output: `./main.go:10:2: invalid operation: "stream error: stream ID 67; INTERNAL_ERROR; received from peer" + 1`,
			},
			{
				name:   "compiler syntax unexpected EOF",
				output: `./main.go:15:1: syntax error: unexpected EOF, expected }`,
			},
			{
				name:   "compiler string literal with escaped proxy URL",
				output: `./main.go:2:11: invalid operation: "read \"https://proxy.golang.org/foo/@v/v1.0.0.zip\": stream error: stream ID 67; INTERNAL_ERROR; received from peer" + 1`,
			},
			{
				name:   "401 unauthorized",
				output: `go: example.com/dep@v1.0.0: reading https://proxy.example.com/example.com/dep/@v/v1.0.0.zip: 401 Unauthorized`,
			},
			{
				name:   "403 forbidden",
				output: `go: example.com/dep@v1.0.0: reading https://proxy.example.com/example.com/dep/@v/v1.0.0.zip: 403 Forbidden`,
			},
			{
				name:   "404 not found",
				output: `go: example.com/dep@v9.9.9: reading https://proxy.golang.org/example.com/dep/@v/v9.9.9.info: 404 Not Found`,
			},
			{
				name:   "404 not found with upstream connection refused text",
				output: `go: example.com/dep@v1.0.0: reading https://proxy.example.com/example.com/dep/@v/v1.0.0.zip: 404 Not Found: upstream connection refused`,
			},
			{
				name:   "404 not found with tab-indented server response quoting upstream 503",
				output: "go: example.com/dep@v1.0.0: reading https://proxy.example.com/example.com/dep/@v/v1.0.0.zip: 404 Not Found\n\tserver response: reading https://upstream.example.com/example.com/dep/@v/v1.0.0.zip: 503 Service Unavailable",
			},
			{
				name:   "404 not found with multi-line tab-indented server response quoting upstream 503",
				output: "go: example.com/dep@v1.0.0: reading https://proxy.example.com/example.com/dep/@v/v1.0.0.zip: 404 Not Found\n\tserver response:\n\treading https://upstream.example.com/example.com/dep/@v/v1.0.0.zip: 503 Service Unavailable",
			},
			{
				name:   "410 gone",
				output: `go: example.com/dep@v1.0.0: reading https://proxy.golang.org/example.com/dep/@v/v1.0.0.info: 410 Gone`,
			},
			{
				name:   "checksum mismatch",
				output: "verifying example.com/dep@v1.0.0: checksum mismatch\n\tdownloaded: h1:aaa\n\tgo.sum:     h1:bbb\n\nSECURITY ERROR",
			},
			{
				name:   "malformed go.mod",
				output: `go: errors parsing go.mod:\ngo.mod:3: unknown directive: bogus`,
			},
			{
				name:   "TLS certificate error",
				output: `go: example.com/dep@v1.0.0: Get "https://proxy.example.com/example.com/dep/@v/v1.0.0.zip": tls: failed to verify certificate: x509: certificate signed by unknown authority`,
			},
			{
				name:   "permanent DNS error",
				output: `go: example.com/dep@v1.0.0: Get "https://proxy.invalid/example.com/dep/@v/v1.0.0.zip": dial tcp: lookup proxy.invalid: no such host`,
			},
			{
				name:   "non-proxy URL",
				output: `Get "https://example.com/api/data": read tcp 10.0.0.1:12345: connection reset by peer`,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				require.False(t, isTransientGoModDownloadOutput(tc.output))
			})
		}
	})
}

func TestProxiedBuildRetryWithFakeGo(t *testing.T) {
	testlib.SkipIfWindows(t, "uses sh fake go binary")

	const reportedHTTP2Err = `/home/runner/go/pkg/mod/github.com/containers/image/v5@v5.30.2/pkg/compression/compression.go:14:2: github.com/ulikunitz/xz@v0.5.11: read "https://proxy.golang.org/github.com/ulikunitz/xz/@v/v0.5.11.zip": stream error: stream ID 67; INTERNAL_ERROR; received from peer`

	setup := func(t *testing.T, script string) (string, string, string, string) {
		t.Helper()
		folder := testlib.Mktmp(t)
		writeGoodMain(t, folder)
		proxied := filepath.Join(folder, "dist", "proxy", "app")
		require.NoError(t, os.MkdirAll(proxied, 0o755))
		fakeGo := filepath.Join(t.TempDir(), "fake-go")
		require.NoError(t, os.WriteFile(fakeGo, []byte(script), 0o755))
		outPath := filepath.Join(folder, "dist", "app_"+runtimeTarget, "app")
		require.NoError(t, os.MkdirAll(filepath.Dir(outPath), 0o755))
		return folder, proxied, fakeGo, outPath
	}

	t.Run("retries reported HTTP/2 error and preserves flags env and policy", func(t *testing.T) {
		attemptsFile := filepath.Join(t.TempDir(), "attempts")
		metaFile := filepath.Join(t.TempDir(), "meta")
		const secret = "ghp_proxy_build_retry_secret_12345"
		script := fmt.Sprintf(`#!/bin/sh
echo x >> %q
count=$(wc -l < %q | tr -d ' ')
if [ "$count" -eq 1 ]; then
	echo %q >&2
	echo "secret=%s" >&2
	exit 1
fi
printf 'PWD=%%s\nGOPROXY=%%s\nGOSUMDB=%%s\nARGS=%%s\n' "$PWD" "$GOPROXY" "$GOSUMDB" "$*" > %q
out=""
while [ $# -gt 0 ]; do
	if [ "$1" = "-o" ]; then
		out="$2"
		shift 2
		continue
	fi
	shift
done
printf '#!/bin/sh\n' > "$out"
exit 0
`, attemptsFile, attemptsFile, reportedHTTP2Err, secret, metaFile)

		folder, proxied, fakeGo, outPath := setup(t, script)
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: filepath.Join(folder, "dist"),
			Retry: config.Retry{
				Attempts: 3,
				Delay:    time.Millisecond,
				MaxDelay: time.Millisecond,
			},
			GoMod: config.GoMod{
				Proxy: true,
			},
		}, testctx.WithEnv(map[string]string{
			"GOPROXY":      "https://proxy.golang.org",
			"GOSUMDB":      "sum.golang.org",
			"PROXY_SECRET": secret,
		}))

		build := config.Build{
			ID:            "app",
			Binary:        "app",
			Tool:          fakeGo,
			Command:       "build",
			Main:          "example.com/app",
			Dir:           proxied,
			UnproxiedMain: ".",
			UnproxiedDir:  folder,
			Flags:         []string{"-trimpath"},
			Tags:          []string{"netgo"},
		}

		var logs bytes.Buffer
		prev := log.Log
		log.Log = log.New(&logs)
		t.Cleanup(func() { log.Log = prev })

		err := Default.Build(ctx, build, api.Options{
			Name:   "app",
			Path:   outPath,
			Target: mustParse(t, runtimeTarget),
		})
		require.NoError(t, err)
		require.FileExists(t, outPath)

		attempts, readErr := os.ReadFile(attemptsFile)
		require.NoError(t, readErr)
		require.Equal(t, "x\nx\n", string(attempts))

		meta, readErr := os.ReadFile(metaFile)
		require.NoError(t, readErr)
		metaStr := string(meta)
		proxiedAbs, evalErr := filepath.EvalSymlinks(proxied)
		require.NoError(t, evalErr)
		require.Contains(t, metaStr, "PWD="+proxiedAbs)
		require.Contains(t, metaStr, "GOPROXY=https://proxy.golang.org")
		require.NotContains(t, metaStr, "direct")
		require.Contains(t, metaStr, "GOSUMDB=sum.golang.org")
		require.Contains(t, metaStr, "-trimpath")
		require.Contains(t, metaStr, "-tags=netgo")

		require.Contains(t, logs.String(), "retrying")
		require.Contains(t, logs.String(), "$PROXY_SECRET")
		require.NotContains(t, logs.String(), secret)
	})

	t.Run("attempts 1 fails without retrying", func(t *testing.T) {
		attemptsFile := filepath.Join(t.TempDir(), "attempts")
		script := fmt.Sprintf("#!/bin/sh\necho x >> %q\necho %q >&2\nexit 1\n", attemptsFile, reportedHTTP2Err)
		folder, proxied, fakeGo, outPath := setup(t, script)

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: filepath.Join(folder, "dist"),
			Retry: config.Retry{
				Attempts: 1,
				Delay:    time.Millisecond,
				MaxDelay: time.Millisecond,
			},
			GoMod: config.GoMod{Proxy: true},
		})
		build := config.Build{
			ID:            "app",
			Binary:        "app",
			Tool:          fakeGo,
			Command:       "build",
			Main:          "example.com/app",
			Dir:           proxied,
			UnproxiedMain: ".",
			UnproxiedDir:  folder,
		}

		err := Default.Build(ctx, build, api.Options{
			Name:   "app",
			Path:   outPath,
			Target: mustParse(t, runtimeTarget),
		})
		require.ErrorContains(t, err, "INTERNAL_ERROR")

		attempts, readErr := os.ReadFile(attemptsFile)
		require.NoError(t, readErr)
		require.Equal(t, "x\n", string(attempts))
	})

	t.Run("retry exhaustion stops after configured attempts", func(t *testing.T) {
		attemptsFile := filepath.Join(t.TempDir(), "attempts")
		script := fmt.Sprintf("#!/bin/sh\necho x >> %q\necho %q >&2\nexit 1\n", attemptsFile, reportedHTTP2Err)
		folder, proxied, fakeGo, outPath := setup(t, script)

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: filepath.Join(folder, "dist"),
			Retry: config.Retry{
				Attempts: 3,
				Delay:    time.Millisecond,
				MaxDelay: time.Millisecond,
			},
			GoMod: config.GoMod{Proxy: true},
		})
		build := config.Build{
			ID:            "app",
			Binary:        "app",
			Tool:          fakeGo,
			Command:       "build",
			Main:          "example.com/app",
			Dir:           proxied,
			UnproxiedMain: ".",
			UnproxiedDir:  folder,
		}

		err := Default.Build(ctx, build, api.Options{
			Name:   "app",
			Path:   outPath,
			Target: mustParse(t, runtimeTarget),
		})
		require.ErrorContains(t, err, "INTERNAL_ERROR")

		attempts, readErr := os.ReadFile(attemptsFile)
		require.NoError(t, readErr)
		require.Equal(t, "x\nx\nx\n", string(attempts))
	})

	t.Run("context cancellation returns promptly without retrying", func(t *testing.T) {
		attemptsFile := filepath.Join(t.TempDir(), "attempts")
		script := fmt.Sprintf("#!/bin/sh\necho x >> %q\necho %q >&2\nexit 1\n", attemptsFile, reportedHTTP2Err)
		folder, proxied, fakeGo, outPath := setup(t, script)

		cctx, cancel := stdctx.WithCancel(t.Context())
		ctx := testctx.WrapWithCfg(cctx, config.Project{
			Dist: filepath.Join(folder, "dist"),
			Retry: config.Retry{
				Attempts: 5,
				Delay:    10 * time.Second,
				MaxDelay: 10 * time.Second,
			},
			GoMod: config.GoMod{Proxy: true},
		})
		build := config.Build{
			ID:            "app",
			Binary:        "app",
			Tool:          fakeGo,
			Command:       "build",
			Main:          "example.com/app",
			Dir:           proxied,
			UnproxiedMain: ".",
			UnproxiedDir:  folder,
		}

		go func() {
			for range 200 {
				if _, err := os.Stat(attemptsFile); err == nil {
					time.Sleep(20 * time.Millisecond)
					cancel()
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			cancel()
		}()

		start := time.Now()
		err := Default.Build(ctx, build, api.Options{
			Name:   "app",
			Path:   outPath,
			Target: mustParse(t, runtimeTarget),
		})
		require.ErrorIs(t, err, stdctx.Canceled)
		require.Less(t, time.Since(start), 3*time.Second)

		attempts, readErr := os.ReadFile(attemptsFile)
		require.NoError(t, readErr)
		require.Equal(t, "x\n", string(attempts))
	})

	t.Run("non-proxied build does not retry", func(t *testing.T) {
		attemptsFile := filepath.Join(t.TempDir(), "attempts")
		script := fmt.Sprintf("#!/bin/sh\necho x >> %q\necho %q >&2\nexit 1\n", attemptsFile, reportedHTTP2Err)
		folder, _, fakeGo, outPath := setup(t, script)

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: filepath.Join(folder, "dist"),
			Retry: config.Retry{
				Attempts: 3,
				Delay:    time.Millisecond,
				MaxDelay: time.Millisecond,
			},
			GoMod: config.GoMod{Proxy: false},
		})
		build := config.Build{
			ID:      "app",
			Binary:  "app",
			Tool:    fakeGo,
			Command: "build",
			Main:    ".",
			Dir:     folder,
		}

		err := Default.Build(ctx, build, api.Options{
			Name:   "app",
			Path:   outPath,
			Target: mustParse(t, runtimeTarget),
		})
		require.ErrorContains(t, err, "INTERNAL_ERROR")

		attempts, readErr := os.ReadFile(attemptsFile)
		require.NoError(t, readErr)
		require.Equal(t, "x\n", string(attempts))
	})

	t.Run("snapshot build with gomod proxy enabled does not retry", func(t *testing.T) {
		attemptsFile := filepath.Join(t.TempDir(), "attempts")
		script := fmt.Sprintf("#!/bin/sh\necho x >> %q\necho %q >&2\nexit 1\n", attemptsFile, reportedHTTP2Err)
		folder, proxied, fakeGo, outPath := setup(t, script)

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: filepath.Join(folder, "dist"),
			Retry: config.Retry{
				Attempts: 3,
				Delay:    time.Millisecond,
				MaxDelay: time.Millisecond,
			},
			GoMod: config.GoMod{Proxy: true},
		}, testctx.Snapshot)
		build := config.Build{
			ID:            "app",
			Binary:        "app",
			Tool:          fakeGo,
			Command:       "build",
			Main:          "example.com/app",
			Dir:           proxied,
			UnproxiedMain: ".",
			UnproxiedDir:  folder,
		}

		err := Default.Build(ctx, build, api.Options{
			Name:   "app",
			Path:   outPath,
			Target: mustParse(t, runtimeTarget),
		})
		require.ErrorContains(t, err, "INTERNAL_ERROR")

		attempts, readErr := os.ReadFile(attemptsFile)
		require.NoError(t, readErr)
		require.Equal(t, "x\n", string(attempts))
	})

	t.Run("permanent errors do not retry", func(t *testing.T) {
		cases := []struct {
			name string
			msg  string
		}{
			{
				name: "checksum mismatch",
				msg:  `verifying github.com/ulikunitz/xz@v0.5.11: checksum mismatch`,
			},
			{
				name: "401 unauthorized",
				msg:  `go: example.com/dep@v1.0.0: reading https://proxy.example.com/example.com/dep/@v/v1.0.0.zip: 401 Unauthorized`,
			},
			{
				name: "403 forbidden",
				msg:  `go: example.com/dep@v1.0.0: reading https://proxy.example.com/example.com/dep/@v/v1.0.0.zip: 403 Forbidden`,
			},
			{
				name: "404 with upstream connection refused text",
				msg:  `go: example.com/dep@v1.0.0: reading https://proxy.example.com/example.com/dep/@v/v1.0.0.zip: 404 Not Found: upstream connection refused`,
			},
			{
				name: "404 with server response quoting upstream 503",
				msg:  "go: example.com/dep@v1.0.0: reading https://proxy.example.com/example.com/dep/@v/v1.0.0.zip: 404 Not Found\n\tserver response: reading https://upstream.example.com/example.com/dep/@v/v1.0.0.zip: 503 Service Unavailable",
			},
			{
				name: "malformed go.mod",
				msg:  `go.mod:3: unknown directive: invalid`,
			},
			{
				name: "TLS certificate error",
				msg:  `go: example.com/dep@v1.0.0: Get "https://proxy.example.com/example.com/dep/@v/v1.0.0.zip": tls: failed to verify certificate: x509: certificate signed by unknown authority`,
			},
			{
				name: "permanent DNS error",
				msg:  `go: example.com/dep@v1.0.0: Get "https://proxy.invalid/example.com/dep/@v/v1.0.0.zip": dial tcp: lookup proxy.invalid: no such host`,
			},
			{
				name: "compiler output with trigger words",
				msg:  `./main.go:4:2: undefined: INTERNAL_ERROR`,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				attemptsFile := filepath.Join(t.TempDir(), "attempts")
				script := fmt.Sprintf("#!/bin/sh\necho x >> %q\necho %q >&2\nexit 1\n", attemptsFile, tc.msg)
				folder, proxied, fakeGo, outPath := setup(t, script)

				ctx := testctx.WrapWithCfg(t.Context(), config.Project{
					Dist: filepath.Join(folder, "dist"),
					Retry: config.Retry{
						Attempts: 3,
						Delay:    time.Millisecond,
						MaxDelay: time.Millisecond,
					},
					GoMod: config.GoMod{Proxy: true},
				})
				build := config.Build{
					ID:            "app",
					Binary:        "app",
					Tool:          fakeGo,
					Command:       "build",
					Main:          "example.com/app",
					Dir:           proxied,
					UnproxiedMain: ".",
					UnproxiedDir:  folder,
				}

				err := Default.Build(ctx, build, api.Options{
					Name:   "app",
					Path:   outPath,
					Target: mustParse(t, runtimeTarget),
				})
				require.Error(t, err)

				attempts, readErr := os.ReadFile(attemptsFile)
				require.NoError(t, readErr)
				require.Equal(t, "x\n", string(attempts))
			})
		}
	})
}

func TestProxiedBuildColdCacheLocalProxy(t *testing.T) {
	t.Run("retries truncated dep zip", func(t *testing.T) {
		var depZipHits atomic.Int32
		runColdCacheLocalProxyBuildTest(t, func(w http.ResponseWriter, r *http.Request, depZip []byte) bool {
			if r.URL.Path != "/example.com/dep/@v/v1.0.0.zip" {
				return false
			}
			if depZipHits.Add(1) == 1 {
				// Advertise full length then abruptly close connection to trigger unexpected EOF.
				w.Header().Set("Content-Length", fmt.Sprintf("%d", len(depZip)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(depZip[:min(16, len(depZip))])
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						_ = conn.Close()
					}
				}
				return true
			}
			_, _ = w.Write(depZip)
			return true
		}, func() {
			require.Equal(t, int32(0), depZipHits.Load())
		}, func() {
			require.Equal(t, int32(2), depZipHits.Load())
		})
	})

	t.Run("retries redirected dep zip EOF before headers", func(t *testing.T) {
		var depZipHits, objectHits atomic.Int32
		var depZipBody []byte
		// Serve the redirect target on a separate server so Go opens a fresh
		// connection instead of auto-replaying GET on a reused keep-alive socket.
		objectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/objects/download.zip" {
				http.NotFound(w, r)
				return
			}
			if objectHits.Add(1) == 1 {
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						_ = conn.Close()
					}
				}
				return
			}
			_, _ = w.Write(depZipBody)
		}))
		t.Cleanup(objectSrv.Close)

		runColdCacheLocalProxyBuildTest(t, func(w http.ResponseWriter, r *http.Request, depZip []byte) bool {
			if r.URL.Path != "/example.com/dep/@v/v1.0.0.zip" {
				return false
			}
			depZipBody = depZip
			depZipHits.Add(1)
			http.Redirect(w, r, objectSrv.URL+"/objects/download.zip", http.StatusFound)
			return true
		}, func() {
			require.Equal(t, int32(0), depZipHits.Load())
			require.Equal(t, int32(0), objectHits.Load())
		}, func() {
			require.Equal(t, int32(2), depZipHits.Load())
			require.Equal(t, int32(2), objectHits.Load())
		})
	})
}

func runColdCacheLocalProxyBuildTest(
	t *testing.T,
	depZipHandler func(w http.ResponseWriter, r *http.Request, depZip []byte) bool,
	afterProxy func(),
	afterBuild func(),
) {
	t.Helper()

	appZip := makeModuleZip(t, "example.com/app@v1.0.0", map[string]string{
		"go.mod":          "module example.com/app\n\ngo 1.22\n\nrequire example.com/dep v1.0.0\n",
		"cmd/app/main.go": "package main\n\nimport (\n\t\"fmt\"\n\t\"example.com/dep\"\n)\n\nfunc main() { fmt.Println(dep.Msg) }\n",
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
		if depZipHandler(w, r, depZip) {
			return
		}
		switch r.URL.Path {
		case "/example.com/app/@v/v1.0.0.info":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`))
		case "/example.com/app/@v/v1.0.0.mod":
			_, _ = w.Write([]byte("module example.com/app\n\ngo 1.22\n\nrequire example.com/dep v1.0.0\n"))
		case "/example.com/app/@v/v1.0.0.zip":
			_, _ = w.Write(appZip)
		case "/example.com/dep/@v/v1.0.0.info":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`))
		case "/example.com/dep/@v/v1.0.0.mod":
			_, _ = w.Write([]byte("module example.com/dep\n\ngo 1.22\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	folder := testlib.Mktmp(t)
	writeGoodMain(t, filepath.Join(folder, "cmd", "app"))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "go.mod"), []byte("module example.com/app\n\ngo 1.22\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "go.sum"), fmt.Appendf(nil,
		"example.com/dep v1.0.0 %s\nexample.com/dep v1.0.0/go.mod %s\n",
		depZipHash, depModHash,
	), 0o644))

	modCache := filepath.Join(t.TempDir(), "gomodcache")
	goCache := filepath.Join(t.TempDir(), "gocache")
	t.Cleanup(func() {
		//nolint:usetesting // t.Context() is already canceled when t.Cleanup runs.
		cmd := exec.CommandContext(stdctx.Background(), "go", "clean", "-modcache")
		cmd.Env = append(os.Environ(), "GOMODCACHE="+modCache)
		_ = cmd.Run()
	})

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: filepath.Join(folder, "dist"),
		Retry: config.Retry{
			Attempts: 3,
			Delay:    time.Millisecond,
			MaxDelay: time.Millisecond,
		},
		GoMod: config.GoMod{
			Proxy:    true,
			GoBinary: "go",
		},
		Builds: []config.Build{
			{
				ID:      "app",
				Builder: "go",
				Binary:  "app",
				Tool:    "go",
				Command: "build",
				Main:    "./cmd/app",
				Dir:     folder,
				Goos:    []string{runtime.GOOS},
				Goarch:  []string{runtime.GOARCH},
			},
		},
	}, testctx.WithCurrentTag("v1.0.0"), testctx.WithEnv(map[string]string{
		"GOPROXY":    srv.URL,
		"GOSUMDB":    "off",
		"GOMODCACHE": modCache,
		"GOCACHE":    goCache,
	}), func(ctx *context.Context) {
		ctx.ModulePath = "example.com/app"
	})

	// Step 1: ProxyPipe runs go get, which succeeds without downloading dep's zip.
	require.NoError(t, gomod.ProxyPipe{}.Run(ctx))
	afterProxy()

	// Step 2: Default.Build runs go build; first dep zip download fails, retry succeeds.
	outPath := filepath.Join(folder, "dist", "app_"+runtimeTarget, "app")
	if runtime.GOOS == "windows" {
		outPath += ".exe"
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(outPath), 0o755))

	err = Default.Build(ctx, ctx.Config.Builds[0], api.Options{
		Name:   filepath.Base(outPath),
		Path:   outPath,
		Target: mustParse(t, runtimeTarget),
	})
	require.NoError(t, err)
	require.FileExists(t, outPath)
	afterBuild()
}

func makeModuleZip(tb testing.TB, prefix string, files map[string]string) []byte {
	tb.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(strings.TrimSuffix(prefix, "/") + "/" + name)
		require.NoError(tb, err)
		_, err = w.Write([]byte(body))
		require.NoError(tb, err)
	}
	require.NoError(tb, zw.Close())
	return buf.Bytes()
}
