package packslip

import (
	stdctx "context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	upstream "github.com/jdx/packslip/go"
	"github.com/stretchr/testify/require"
)

func fakeToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	require.NoError(t, err)
	return "e30." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func makePublishArchive(t *testing.T, dir, name string, data []byte) *artifact.Artifact {
	t.Helper()
	return makeArchiveArtifact(t, dir, name, "tar.gz", "tool", "linux", artifact.GoTarget{GOARCH: "amd64"}, data)
}

func testGitHubContext(t *testing.T, dist string, opts ...testctx.Opt) *context.Context {
	t.Helper()
	baseOpts := []testctx.Opt{
		testctx.GitHubTokenType,
		testctx.WithVersion("1.2.3"),
		testctx.WithCurrentTag("v1.2.3"),
		testctx.WithCommit("0123456789abcdef0123456789abcdef01234567"),
	}
	baseOpts = append(baseOpts, opts...)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		Release: config.Release{
			GitHub: config.Repo{Owner: "acme", Name: "tool"},
		},
		Packslips: []config.Packslip{{}},
	}, baseOpts...)
	ctx.Git.URL = "git@github.com:acme/tool.git"
	return ctx
}

func TestEnabled(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context())
		ok, err := Enabled(ctx)
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("single enabled entry", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Packslips: []config.Packslip{{}},
		})
		ok, err := Enabled(ctx)
		require.NoError(t, err)
		require.True(t, ok)
	})

	t.Run("all disabled", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Packslips: []config.Packslip{{Disable: "true"}},
		})
		ok, err := Enabled(ctx)
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("disabled sibling allowed alongside enabled entry", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Packslips: []config.Packslip{
				{Disable: "true"},
				{Disable: "false"},
			},
		})
		ok, err := Enabled(ctx)
		require.NoError(t, err)
		require.True(t, ok)
	})

	t.Run("multiple enabled entries rejected", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Packslips: []config.Packslip{{}, {}},
		})
		ok, err := Enabled(ctx)
		require.ErrorContains(t, err, "at most one enabled entry")
		require.False(t, ok)
	})

	t.Run("invalid disable template attributed to index", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Packslips: []config.Packslip{
				{Disable: "true"},
				{Disable: "{{ .Nope }}"},
			},
		})
		ok, err := Enabled(ctx)
		require.ErrorContains(t, err, "packslips[1].disable")
		require.False(t, ok)
	})

	t.Run("guards skip template evaluation", func(t *testing.T) {
		for name, opt := range map[string]testctx.Opt{
			"skip packslip": testctx.Skip(skips.Packslip),
			"skip publish":  testctx.Skip(skips.Publish),
			"snapshot":      testctx.Snapshot,
		} {
			t.Run(name, func(t *testing.T) {
				ctx := testctx.WrapWithCfg(t.Context(), config.Project{
					Packslips: []config.Packslip{{Disable: "{{ .Nope }}"}},
				}, opt)
				ok, err := Enabled(ctx)
				require.NoError(t, err)
				require.False(t, ok)
			})
		}
	})

	t.Run("skip sign does not imply skip packslip", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Packslips: []config.Packslip{{}},
		}, testctx.Skip(skips.Sign))
		ok, err := Enabled(ctx)
		require.NoError(t, err)
		require.True(t, ok)
	})
}

func TestBuildGitHubDownloadURL(t *testing.T) {
	t.Run("escapes reserved segments once and preserves base path", func(t *testing.T) {
		got, err := buildGitHubDownloadURL(
			"https://github.com/prefix/",
			"acme",
			"tool",
			"v1.2/rc%20 1",
			"tool+1%20(linux).tar.gz",
		)
		require.NoError(t, err)
		require.Equal(
			t,
			"https://github.com/prefix/acme/tool/releases/download/v1.2%2Frc%2520%201/tool+1%2520%28linux%29.tar.gz",
			got,
		)
	})

	t.Run("rejects invalid base URLs", func(t *testing.T) {
		for name, base := range map[string]string{
			"empty":      "",
			"userinfo":   "https://user:pass@github.com",
			"query":      "https://github.com?foo=bar",
			"emptyquery": "https://github.com?",
			"fragment":   "https://github.com#frag",
			"emptyfrag":  "https://github.com#",
			"scheme":     "ftp://github.com",
			"nohost":     "https:///path",
			"whitespace": " https://github.com",
		} {
			t.Run(name, func(t *testing.T) {
				_, err := buildGitHubDownloadURL(base, "acme", "tool", "v1.0.0", "tool.tar.gz")
				require.Error(t, err)
			})
		}
	})
}

func TestPublishGitHubComScope(t *testing.T) {
	dist := t.TempDir()
	archive := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("archive-bytes"))

	tokenCalls := 0
	pub := publisher{
		ambientIDToken: func(stdctx.Context) (string, error) {
			tokenCalls++
			return "", errors.New("unexpected token call")
		},
	}

	t.Run("rejects gitlab even when release.github is populated", func(t *testing.T) {
		ctx := testGitHubContext(t, dist, testctx.GitLabTokenType)
		_, err := pub.publish(ctx, []*artifact.Artifact{archive})
		require.ErrorContains(t, err, "only GitHub.com releases are supported")
		require.Zero(t, tokenCalls)
	})

	t.Run("rejects gitea", func(t *testing.T) {
		ctx := testGitHubContext(t, dist, testctx.GiteaTokenType)
		_, err := pub.publish(ctx, []*artifact.Artifact{archive})
		require.ErrorContains(t, err, "only GitHub.com releases are supported")
		require.Zero(t, tokenCalls)
	})

	t.Run("rejects missing release.github", func(t *testing.T) {
		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{}
		_, err := pub.publish(ctx, []*artifact.Artifact{archive})
		require.ErrorContains(t, err, "release.github owner and name must be set")
		require.Zero(t, tokenCalls)
	})

	t.Run("rejects GitHub Enterprise URLs", func(t *testing.T) {
		for name, tc := range map[string]struct {
			urls   config.GitHubURLs
			errMsg string
		}{
			"api":           {urls: config.GitHubURLs{API: "https://ghe.example.com/api/v3/"}, errMsg: "github_urls.api must target https://api.github.com"},
			"upload":        {urls: config.GitHubURLs{Upload: "https://ghe.example.com/api/uploads/"}, errMsg: "github_urls.upload must target https://uploads.github.com"},
			"download":      {urls: config.GitHubURLs{Download: "https://ghe.example.com"}, errMsg: "github_urls.download must target https://github.com"},
			"http download": {urls: config.GitHubURLs{Download: "http://github.com"}, errMsg: "github_urls.download must target https://github.com"},
			"custom path":   {urls: config.GitHubURLs{Download: "https://github.com/enterprise"}, errMsg: "github_urls.download must target https://github.com"},
			"userinfo":      {urls: config.GitHubURLs{Download: "https://user:pass@github.com"}, errMsg: "github_urls.download: URL must not contain userinfo"},
		} {
			t.Run(name, func(t *testing.T) {
				ctx := testGitHubContext(t, dist)
				ctx.Config.GitHubURLs = tc.urls
				_, err := pub.publish(ctx, []*artifact.Artifact{archive})
				require.ErrorContains(t, err, tc.errMsg)
				require.Zero(t, tokenCalls)
			})
		}
	})

	t.Run("does not leak credentials or query values in URL validation errors", func(t *testing.T) {
		const secretUser = "SENTINEL_USERINFO_SECRET"
		const secretQuery = "SENTINEL_QUERY_SECRET"
		for name, urls := range map[string]config.GitHubURLs{
			"api userinfo":      {API: "https://u:" + secretUser + "@api.github.com"},
			"api query":         {API: "https://api.github.com?token=" + secretQuery},
			"upload userinfo":   {Upload: "https://u:" + secretUser + "@uploads.github.com"},
			"upload query":      {Upload: "https://uploads.github.com?token=" + secretQuery},
			"download userinfo": {Download: "https://u:" + secretUser + "@github.com"},
			"download query":    {Download: "https://github.com?token=" + secretQuery},
		} {
			t.Run(name, func(t *testing.T) {
				ctx := testGitHubContext(t, dist)
				ctx.Config.GitHubURLs = urls
				_, err := pub.publish(ctx, []*artifact.Artifact{archive})
				require.Error(t, err)
				require.NotContains(t, err.Error(), secretUser)
				require.NotContains(t, err.Error(), secretQuery)
				require.Zero(t, tokenCalls)
			})
		}
	})
}

func TestPublishZeroTokenSkipsAndPreOIDCFailures(t *testing.T) {
	dist := t.TempDir()
	tokenCalls := 0
	pub := publisher{
		ambientIDToken: func(stdctx.Context) (string, error) {
			tokenCalls++
			return "", errors.New("unexpected token call")
		},
	}

	t.Run("empty uploads", func(t *testing.T) {
		ctx := testGitHubContext(t, dist)
		got, err := pub.publish(ctx, nil)
		require.NoError(t, err)
		require.Nil(t, got)
		require.Zero(t, tokenCalls)
	})

	t.Run("meta and library-only uploads", func(t *testing.T) {
		ctx := testGitHubContext(t, dist)
		libPath := filepath.Join(dist, "lib.tar.gz")
		require.NoError(t, os.WriteFile(libPath, []byte("lib"), 0o644))
		uploads := []*artifact.Artifact{
			{Type: artifact.Checksum, Name: "checksums.txt", Path: libPath},
			{Type: artifact.UploadableFile, Name: "notes.txt", Path: libPath},
			{Type: artifact.UploadableArchive, Name: "lib.tar.gz", Path: libPath, ArchiveOutput: nil},
		}
		got, err := pub.publish(ctx, uploads)
		require.NoError(t, err)
		require.Nil(t, got)
		require.Zero(t, tokenCalls)
	})

	t.Run("unsupported ArchiveOutput fails before OIDC", func(t *testing.T) {
		ctx := testGitHubContext(t, dist)
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("data"))
		a.ArchiveOutput.UnsupportedReason = "multiple binaries in archive"
		_, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.ErrorContains(t, err, "multiple binaries in archive")
		require.Zero(t, tokenCalls)
	})

	t.Run("unsupported GitHub asset name fails before OIDC", func(t *testing.T) {
		for _, badName := range []string{
			"tool 1.0.tar.gz",
			"tool+1.0.tar.gz",
			"tool%201.0.tar.gz",
			".tool.tar.gz",
			"tool.tar.gz.",
		} {
			t.Run(badName, func(t *testing.T) {
				ctx := testGitHubContext(t, dist)
				a := makePublishArchive(t, dist, badName, []byte("data"))
				_, err := pub.publish(ctx, []*artifact.Artifact{a})
				require.ErrorContains(t, err, badName)
				require.Zero(t, tokenCalls)
			})
		}
	})

	t.Run("non-subject extra with GitHub-rewritable name fails before OIDC", func(t *testing.T) {
		ctx := testGitHubContext(t, dist)
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("data"))
		extraPath := filepath.Join(dist, "packslip sigstore json")
		require.NoError(t, os.WriteFile(extraPath, []byte("extra"), 0o644))
		extra := &artifact.Artifact{
			Type: artifact.UploadableFile,
			Name: "packslip sigstore json",
			Path: extraPath,
		}
		_, err := pub.publish(ctx, []*artifact.Artifact{a, extra})
		require.ErrorContains(t, err, "packslip sigstore json")
		require.Zero(t, tokenCalls)
	})

	t.Run("malformed version fails before OIDC", func(t *testing.T) {
		ctx := testGitHubContext(t, dist, testctx.WithVersion("not-a-semver"))
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("data"))
		_, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.ErrorContains(t, err, "strict semver")
		require.Zero(t, tokenCalls)
	})

	t.Run("missing selected file fails before OIDC", func(t *testing.T) {
		ctx := testGitHubContext(t, dist)
		a := makePublishArchive(t, dist, "missing.tar.gz", []byte("data"))
		require.NoError(t, os.Remove(a.Path))
		_, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.ErrorIs(t, err, os.ErrNotExist)
		require.Zero(t, tokenCalls)
	})
}

func TestPublishSignerIdentityAndSuccess(t *testing.T) {
	t.Run("signs with real caller identity and verifies digest", func(t *testing.T) {
		dist := t.TempDir()
		content := []byte("final-archive-bytes")
		sum := sha256.Sum256(content)
		a := makePublishArchive(t, dist, "tool_1.2_linux_amd64.tar.gz", content)

		ctx := testGitHubContext(
			t, dist,
			testctx.WithVersion("1.2"),
			testctx.WithCurrentTag("v1.2"),
		)
		ctx.Config.GitHubURLs = config.GitHubURLs{
			API:      "https://api.github.com/",
			Upload:   "https://uploads.github.com/",
			Download: "https://github.com/",
		}

		token := fakeToken(t, map[string]any{
			"iss":              "https://token.actions.githubusercontent.com",
			"repository":       "acme/tool",
			"job_workflow_ref": "acme/tool/.github/workflows/release.yml@refs/tags/v1.2",
		})

		fixedTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		var signedStatement upstream.Statement
		var signedToken string
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return token, nil },
			signKeyless: func(_ stdctx.Context, s upstream.Statement, tok string) ([]byte, error) {
				signedStatement = s
				signedToken = tok
				return []byte(`{"bundle":"signed"}`), nil
			},
			now:      func() time.Time { return fixedTime },
			openFile: defaultPublisher().openFile,
		}

		got, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Equal(t, artifact.UploadableFile, got.Type)
		require.Equal(t, "packslip.sigstore.json", got.Name)
		require.Equal(t, filepath.Join(dist, "packslip.sigstore.json"), got.Path)
		require.Empty(t, got.Extra)
		require.Equal(t, token, signedToken)

		require.Equal(t, "github.com/acme/tool", signedStatement.Predicate.Project)
		require.Equal(t, "1.2.0", signedStatement.Predicate.Version)
		require.Equal(t, fixedTime, signedStatement.Predicate.PublishedAt)
		require.Equal(t, "https://github.com/acme/tool/.github/workflows/release.yml@refs/tags/v1.2", signedStatement.Predicate.Identity.KeyID)
		require.Equal(t, "https://token.actions.githubusercontent.com", signedStatement.Predicate.Identity.Issuer)
		require.NotNil(t, signedStatement.Predicate.Source)
		require.Equal(t, "https://github.com/acme/tool", signedStatement.Predicate.Source.Repo)
		require.Equal(t, "v1.2", signedStatement.Predicate.Source.Tag)
		require.Len(t, signedStatement.Predicate.Artifacts, 1)
		require.Equal(t, "https://github.com/acme/tool/releases/download/v1.2/tool_1.2_linux_amd64.tar.gz", signedStatement.Predicate.Artifacts[0].URL)
		require.Len(t, signedStatement.Subject, 1)
		require.Equal(t, hex.EncodeToString(sum[:]), signedStatement.Subject[0].Digest.SHA256)

		written, err := os.ReadFile(got.Path)
		require.NoError(t, err)
		require.JSONEq(t, `{"bundle":"signed"}`, string(written))
	})

	t.Run("reusable workflow from another repo is allowed for matching caller repo", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("bytes"))
		ctx := testGitHubContext(t, dist)

		token := fakeToken(t, map[string]any{
			"iss":              "https://token.actions.githubusercontent.com",
			"repository":       "Acme/Tool",
			"job_workflow_ref": "org/shared-workflows/.github/workflows/goreleaser.yml@refs/tags/v2",
		})

		var signedStatement upstream.Statement
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return token, nil },
			signKeyless: func(_ stdctx.Context, s upstream.Statement, _ string) ([]byte, error) {
				signedStatement = s
				return []byte(`{"bundle":"reusable"}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		got, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Equal(t, "https://github.com/org/shared-workflows/.github/workflows/goreleaser.yml@refs/tags/v2", signedStatement.Predicate.Identity.KeyID)
	})

	t.Run("wrong GitHub caller repository fails before signing", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("bytes"))
		ctx := testGitHubContext(t, dist)

		token := fakeToken(t, map[string]any{
			"iss":              "https://token.actions.githubusercontent.com",
			"repository":       "other/repo",
			"job_workflow_ref": "other/repo/.github/workflows/release.yml@refs/tags/v1.2.3",
		})

		signCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return token, nil },
			signKeyless: func(stdctx.Context, upstream.Statement, string) ([]byte, error) {
				signCalls++
				return nil, errors.New("unexpected sign call")
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		_, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.Error(t, err)
		require.Zero(t, signCalls)
	})
}

func TestPublishCollisionsAndFileSafety(t *testing.T) {
	validToken := fakeToken(t, map[string]any{
		"iss":              "https://token.actions.githubusercontent.com",
		"repository":       "acme/tool",
		"job_workflow_ref": "acme/tool/.github/workflows/release.yml@refs/tags/v1.2.3",
	})

	t.Run("case-folded upload name collision fails before OIDC", func(t *testing.T) {
		dist := t.TempDir()
		otherDir := t.TempDir()
		otherFile := filepath.Join(otherDir, "custom.json")
		require.NoError(t, os.WriteFile(otherFile, []byte("{}"), 0o644))
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("data"))

		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return validToken, nil
			},
		}

		ctx := testGitHubContext(t, dist)
		_, err := pub.publish(ctx, []*artifact.Artifact{
			a,
			{Type: artifact.UploadableFile, Name: "Packslip.Sigstore.JSON", Path: otherFile},
		})
		require.ErrorContains(t, err, "conflicts with")
		require.Zero(t, tokenCalls)
	})

	t.Run("upload targeting dist bundle path under different upload name fails before OIDC", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("data"))
		targetPath := filepath.Join(dist, "packslip.sigstore.json")

		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return validToken, nil
			},
		}

		ctx := testGitHubContext(t, dist)
		_, err := pub.publish(ctx, []*artifact.Artifact{
			a,
			{Type: artifact.UploadableFile, Name: "renamed.json", Path: targetPath},
		})
		require.ErrorContains(t, err, "would overwrite")
		require.Zero(t, tokenCalls)
	})

	t.Run("same basename in another directory with different upload name is allowed", func(t *testing.T) {
		dist := t.TempDir()
		otherDir := t.TempDir()
		otherFile := filepath.Join(otherDir, "packslip.sigstore.json")
		require.NoError(t, os.WriteFile(otherFile, []byte("other"), 0o644))
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("data"))

		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return validToken, nil },
			signKeyless: func(stdctx.Context, upstream.Statement, string) ([]byte, error) {
				return []byte(`{"bundle":true}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		ctx := testGitHubContext(t, dist)
		got, err := pub.publish(ctx, []*artifact.Artifact{
			a,
			{Type: artifact.UploadableFile, Name: "other.json", Path: otherFile},
		})
		require.NoError(t, err)
		require.NotNil(t, got)
	})

	t.Run("existing file in dist fails before OIDC", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("data"))
		require.NoError(t, os.WriteFile(filepath.Join(dist, "packslip.sigstore.json"), []byte("existing"), 0o644))

		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return validToken, nil
			},
		}

		ctx := testGitHubContext(t, dist)
		_, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.ErrorContains(t, err, "already exists")
		require.Zero(t, tokenCalls)
	})

	t.Run("existing case-fold alias in dist fails before OIDC", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("data"))
		require.NoError(t, os.WriteFile(filepath.Join(dist, "PACKSLIP.SIGSTORE.JSON"), []byte("existing"), 0o644))

		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return validToken, nil
			},
		}

		ctx := testGitHubContext(t, dist)
		_, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.Error(t, err)
		require.True(t, strings.Contains(err.Error(), "already exists") || strings.Contains(err.Error(), "conflicts with existing"))
		require.Zero(t, tokenCalls)
	})

	t.Run("dangling symlink in dist fails before OIDC", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks may require elevated privileges on Windows")
		}
		dist := t.TempDir()
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("data"))
		require.NoError(t, os.Symlink(filepath.Join(dist, "nonexistent"), filepath.Join(dist, "packslip.sigstore.json")))

		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return validToken, nil
			},
		}

		ctx := testGitHubContext(t, dist)
		_, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.ErrorContains(t, err, "already exists")
		require.Zero(t, tokenCalls)
	})

	t.Run("racing file created during signing is preserved by O_EXCL", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("data"))
		target := filepath.Join(dist, "packslip.sigstore.json")

		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return validToken, nil },
			signKeyless: func(stdctx.Context, upstream.Statement, string) ([]byte, error) {
				require.NoError(t, os.WriteFile(target, []byte("raced-content"), 0o644))
				return []byte(`{"bundle":"new"}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		ctx := testGitHubContext(t, dist)
		_, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.ErrorIs(t, err, os.ErrExist)

		got, readErr := os.ReadFile(target)
		require.NoError(t, readErr)
		require.Equal(t, "raced-content", string(got))
	})

	t.Run("write failure cleans up partial file", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("data"))
		target := filepath.Join(dist, "packslip.sigstore.json")

		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return validToken, nil },
			signKeyless: func(stdctx.Context, upstream.Statement, string) ([]byte, error) {
				return []byte(`{"bundle":"new"}`), nil
			},
			now: time.Now,
			openFile: func(name string, flag int, perm os.FileMode) (io.WriteCloser, error) {
				f, err := os.OpenFile(name, flag, perm)
				if err != nil {
					return nil, err
				}
				return &failingWriteCloser{File: f, writeErr: errors.New("disk full")}, nil
			},
		}

		ctx := testGitHubContext(t, dist)
		_, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.ErrorContains(t, err, "disk full")
		_, statErr := os.Lstat(target)
		require.ErrorIs(t, statErr, os.ErrNotExist)
	})

	t.Run("close failure cleans up partial file", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("data"))
		target := filepath.Join(dist, "packslip.sigstore.json")

		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return validToken, nil },
			signKeyless: func(stdctx.Context, upstream.Statement, string) ([]byte, error) {
				return []byte(`{"bundle":"new"}`), nil
			},
			now: time.Now,
			openFile: func(name string, flag int, perm os.FileMode) (io.WriteCloser, error) {
				f, err := os.OpenFile(name, flag, perm)
				if err != nil {
					return nil, err
				}
				return &failingWriteCloser{File: f, closeErr: errors.New("flush failed")}, nil
			},
		}

		ctx := testGitHubContext(t, dist)
		_, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.ErrorContains(t, err, "flush failed")
		_, statErr := os.Lstat(target)
		require.ErrorIs(t, statErr, os.ErrNotExist)
	})
}

type failingWriteCloser struct {
	*os.File
	writeErr error
	closeErr error
}

func (f *failingWriteCloser) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.File.Write(p)
}

func (f *failingWriteCloser) Close() error {
	_ = f.File.Close()
	return f.closeErr
}
