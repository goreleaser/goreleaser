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

	t.Run("multiple enabled entries allowed", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Packslips: []config.Packslip{{}, {}},
		})
		ok, err := Enabled(ctx)
		require.NoError(t, err)
		require.True(t, ok)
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

	t.Run("rejects gitlab without release.gitlab even when release.github is populated", func(t *testing.T) {
		ctx := testGitHubContext(t, dist, testctx.GitLabTokenType)
		_, err := pub.publish(ctx, []*artifact.Artifact{archive})
		require.ErrorContains(t, err, "release.gitlab owner and name must be set")
		require.Zero(t, tokenCalls)
	})

	t.Run("rejects gitea", func(t *testing.T) {
		ctx := testGitHubContext(t, dist, testctx.GiteaTokenType)
		_, err := pub.publish(ctx, []*artifact.Artifact{archive})
		require.ErrorContains(t, err, "Gitea releases are not supported")
		require.Zero(t, tokenCalls)
	})

	t.Run("rejects unknown forge", func(t *testing.T) {
		ctx := testGitHubContext(t, dist)
		ctx.TokenType = context.TokenType("bitbucket")
		_, err := pub.publish(ctx, []*artifact.Artifact{archive})
		require.ErrorContains(t, err, "unsupported release forge")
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
		require.Len(t, got, 1)
		require.Equal(t, artifact.UploadableFile, got[0].Type)
		require.Equal(t, "packslip.sigstore.json", got[0].Name)
		require.Equal(t, filepath.Join(dist, "packslip.sigstore.json"), got[0].Path)
		require.Empty(t, got[0].Extra)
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

		written, err := os.ReadFile(got[0].Path)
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

func makePublishArchiveWithID(t *testing.T, dir, name, id, bin string, data []byte) *artifact.Artifact {
	t.Helper()
	a := makeArchiveArtifact(t, dir, name, "tar.gz", bin, "linux", artifact.GoTarget{GOARCH: "amd64"}, data)
	a.Extra[artifact.ExtraID] = id
	return a
}

func makePublishBinaryWithID(t *testing.T, dir, name, id, bin string, data []byte) *artifact.Artifact {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(p, data, 0o644))
	return &artifact.Artifact{
		Type: artifact.UploadableBinary,
		Name: name,
		Path: p,
		Extra: map[string]any{
			artifact.ExtraID:     id,
			artifact.ExtraFormat: "binary",
		},
		ArchiveOutput: &artifact.ArchiveOutput{
			Members: []artifact.ArchiveMember{{
				GOOS:        "linux",
				Target:      artifact.GoTarget{GOARCH: "amd64"},
				RawBasename: bin,
			}},
		},
	}
}

func TestPublishMonorepoAndProjectValidation(t *testing.T) {
	validToken := fakeToken(t, map[string]any{
		"iss":              "https://token.actions.githubusercontent.com",
		"repository":       "acme/tools",
		"job_workflow_ref": "acme/tools/.github/workflows/release.yml@refs/tags/v1.2.3",
	})

	t.Run("two tools with same install selector sign once per tool with one OIDC token", func(t *testing.T) {
		dist := t.TempDir()
		fooBytes := []byte("foo-archive-bytes")
		barBytes := []byte("bar-archive-bytes")
		fooSum := sha256.Sum256(fooBytes)
		barSum := sha256.Sum256(barBytes)
		foo := makePublishArchiveWithID(t, dist, "foo_linux_amd64.tar.gz", "foo", "foo", fooBytes)
		bar := makePublishArchiveWithID(t, dist, "bar_linux_amd64.tar.gz", "bar", "bar", barBytes)

		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Git.URL = "git@github.com:acme/tools.git"
		ctx.Config.Packslips = []config.Packslip{
			{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
			{Project: "github.com/acme/tools/cmd/bar", IDs: []string{"bar"}},
		}

		tokenCalls := 0
		var signedStatements []upstream.Statement
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return validToken, nil
			},
			signKeyless: func(_ stdctx.Context, s upstream.Statement, tok string) ([]byte, error) {
				require.Equal(t, validToken, tok)
				signedStatements = append(signedStatements, s)
				return []byte(`{"project":"` + s.Predicate.Project + `"}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		got, err := pub.publish(ctx, []*artifact.Artifact{foo, bar})
		require.NoError(t, err)
		require.Equal(t, 1, tokenCalls)
		require.Len(t, signedStatements, 2)
		require.Len(t, got, 2)

		require.Equal(t, "packslip.foo.sigstore.json", got[0].Name)
		require.Equal(t, filepath.Join(dist, "packslip.foo.sigstore.json"), got[0].Path)
		require.Equal(t, "packslip.cmd-bar.sigstore.json", got[1].Name)
		require.Equal(t, filepath.Join(dist, "packslip.cmd-bar.sigstore.json"), got[1].Path)

		require.Equal(t, "github.com/acme/tools/foo", signedStatements[0].Predicate.Project)
		require.Len(t, signedStatements[0].Predicate.Artifacts, 1)
		require.Equal(t, "https://github.com/acme/tools/releases/download/v1.2.3/foo_linux_amd64.tar.gz", signedStatements[0].Predicate.Artifacts[0].URL)
		require.Equal(t, hex.EncodeToString(fooSum[:]), signedStatements[0].Subject[0].Digest.SHA256)

		require.Equal(t, "github.com/acme/tools/cmd/bar", signedStatements[1].Predicate.Project)
		require.Len(t, signedStatements[1].Predicate.Artifacts, 1)
		require.Equal(t, "https://github.com/acme/tools/releases/download/v1.2.3/bar_linux_amd64.tar.gz", signedStatements[1].Predicate.Artifacts[0].URL)
		require.Equal(t, hex.EncodeToString(barSum[:]), signedStatements[1].Subject[0].Digest.SHA256)

		b0, err := os.ReadFile(got[0].Path)
		require.NoError(t, err)
		require.JSONEq(t, `{"project":"github.com/acme/tools/foo"}`, string(b0))
		b1, err := os.ReadFile(got[1].Path)
		require.NoError(t, err)
		require.JSONEq(t, `{"project":"github.com/acme/tools/cmd/bar"}`, string(b1))
	})

	t.Run("mixed-case repo prefix canonicalizes host/owner/repo and preserves subpath case", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchiveWithID(t, dist, "bar_linux_amd64.tar.gz", "bar", "bar", []byte("bar"))
		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "Acme", Name: "Tools"}
		ctx.Config.Packslips = []config.Packslip{
			{Project: "GITHUB.COM/ACME/TOOLS/cmd/Bar", IDs: []string{"bar"}},
		}

		var signed upstream.Statement
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return validToken, nil },
			signKeyless: func(_ stdctx.Context, s upstream.Statement, _ string) ([]byte, error) {
				signed = s
				return []byte(`{"ok":true}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		got, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.Equal(t, "packslip.cmd-Bar.sigstore.json", got[0].Name)
		require.Equal(t, "github.com/acme/tools/cmd/Bar", signed.Predicate.Project)
	})

	t.Run("root default and explicit case-equivalent project collide before OIDC", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchiveWithID(t, dist, "foo_linux_amd64.tar.gz", "foo", "foo", []byte("foo"))
		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Config.Packslips = []config.Packslip{
			{},
			{Project: "GitHub.com/ACME/TOOLS"},
		}

		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return validToken, nil
			},
		}

		_, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.ErrorContains(t, err, "duplicate project")
		require.Zero(t, tokenCalls)
	})

	t.Run("disabled sibling with duplicate or invalid fields is ignored", func(t *testing.T) {
		dist := t.TempDir()
		foo := makePublishArchiveWithID(t, dist, "foo_linux_amd64.tar.gz", "foo", "foo", []byte("foo"))
		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Config.Packslips = []config.Packslip{
			{Disable: "true", Project: "https://evil.example.com/bad", IDs: []string{"nonexistent"}},
			{Disable: "true", Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
			{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
		}

		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return validToken, nil },
			signKeyless: func(stdctx.Context, upstream.Statement, string) ([]byte, error) {
				return []byte(`{"ok":true}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		got, err := pub.publish(ctx, []*artifact.Artifact{foo})
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.Equal(t, "packslip.foo.sigstore.json", got[0].Name)
	})

	t.Run("malformed, foreign, prefix-lookalike, and unsafe project names fail before OIDC even with empty uploads", func(t *testing.T) {
		badProjects := map[string]string{
			"bare owner/repo":      "acme/tools",
			"alternate host":       "gitlab.com/acme/tools",
			"schemed URL":          "https://github.com/acme/tools",
			"prefix lookalike":     "github.com/acme/tools-extra",
			"prefix lookalike sub": "github.com/acme/tools2/foo",
			"dot segment":          "github.com/acme/tools/.",
			"dot-dot segment":      "github.com/acme/tools/foo/../bar",
			"trailing slash":       "github.com/acme/tools/foo/",
			"double slash":         "github.com/acme/tools//foo",
			"leading whitespace":   " github.com/acme/tools/foo",
			"trailing whitespace":  "github.com/acme/tools/foo ",
			"url encoded":          "github.com/acme/tools/foo%20bar",
			"tilde unsafe asset":   "github.com/acme/tools/~foo",
			"backslash in subpath": `github.com/acme/tools/a\b`,
		}
		for name, proj := range badProjects {
			t.Run(name, func(t *testing.T) {
				dist := t.TempDir()
				ctx := testGitHubContext(t, dist)
				ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
				ctx.Config.Packslips = []config.Packslip{{Project: proj}}

				tokenCalls := 0
				pub := publisher{
					ambientIDToken: func(stdctx.Context) (string, error) {
						tokenCalls++
						return validToken, nil
					},
				}

				_, err := pub.publish(ctx, nil)
				require.Error(t, err)
				require.Zero(t, tokenCalls)
			})
		}
	})

	t.Run("flattened bundle name clash rejected before OIDC while underscore remains distinct", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchiveWithID(t, dist, "a_linux_amd64.tar.gz", "a", "a", []byte("a"))
		b := makePublishArchiveWithID(t, dist, "b_linux_amd64.tar.gz", "b", "b", []byte("b"))

		t.Run("cmd/tool vs cmd-tool collides", func(t *testing.T) {
			ctx := testGitHubContext(t, dist)
			ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
			ctx.Config.Packslips = []config.Packslip{
				{Project: "github.com/acme/tools/cmd/tool", IDs: []string{"a"}},
				{Project: "github.com/acme/tools/cmd-tool", IDs: []string{"b"}},
			}
			tokenCalls := 0
			pub := publisher{
				ambientIDToken: func(stdctx.Context) (string, error) {
					tokenCalls++
					return validToken, nil
				},
			}
			_, err := pub.publish(ctx, []*artifact.Artifact{a, b})
			require.ErrorContains(t, err, "packslip.cmd-tool.sigstore.json")
			require.Zero(t, tokenCalls)
		})

		t.Run("cmd/tool vs cmd_tool succeeds", func(t *testing.T) {
			subDist := t.TempDir()
			a2 := makePublishArchiveWithID(t, subDist, "a_linux_amd64.tar.gz", "a", "a", []byte("a"))
			b2 := makePublishArchiveWithID(t, subDist, "b_linux_amd64.tar.gz", "b", "b", []byte("b"))
			ctx := testGitHubContext(t, subDist)
			ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
			ctx.Config.Packslips = []config.Packslip{
				{Project: "github.com/acme/tools/cmd/tool", IDs: []string{"a"}},
				{Project: "github.com/acme/tools/cmd_tool", IDs: []string{"b"}},
			}
			pub := publisher{
				ambientIDToken: func(stdctx.Context) (string, error) { return validToken, nil },
				signKeyless: func(stdctx.Context, upstream.Statement, string) ([]byte, error) {
					return []byte(`{"ok":true}`), nil
				},
				now:      time.Now,
				openFile: defaultPublisher().openFile,
			}
			got, err := pub.publish(ctx, []*artifact.Artifact{a2, b2})
			require.NoError(t, err)
			require.Len(t, got, 2)
			require.Equal(t, "packslip.cmd-tool.sigstore.json", got[0].Name)
			require.Equal(t, "packslip.cmd_tool.sigstore.json", got[1].Name)
		})
	})

	t.Run("case-only subpath bundle name collision fails on every filesystem before OIDC", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchiveWithID(t, dist, "a_linux_amd64.tar.gz", "a", "a", []byte("a"))
		b := makePublishArchiveWithID(t, dist, "b_linux_amd64.tar.gz", "b", "b", []byte("b"))

		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Config.Packslips = []config.Packslip{
			{Project: "github.com/acme/tools/Foo", IDs: []string{"a"}},
			{Project: "github.com/acme/tools/foo", IDs: []string{"b"}},
		}

		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return validToken, nil
			},
		}

		_, err := pub.publish(ctx, []*artifact.Artifact{a, b})
		require.ErrorContains(t, err, "conflicts with")
		require.Zero(t, tokenCalls)
	})

	t.Run("non-root bundle collision with planned upload or existing dist fails before OIDC", func(t *testing.T) {
		t.Run("planned upload name collision", func(t *testing.T) {
			dist := t.TempDir()
			foo := makePublishArchiveWithID(t, dist, "foo_linux_amd64.tar.gz", "foo", "foo", []byte("foo"))
			extraPath := filepath.Join(t.TempDir(), "custom.json")
			require.NoError(t, os.WriteFile(extraPath, []byte("{}"), 0o644))

			ctx := testGitHubContext(t, dist)
			ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
			ctx.Config.Packslips = []config.Packslip{
				{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
			}
			tokenCalls := 0
			pub := publisher{
				ambientIDToken: func(stdctx.Context) (string, error) {
					tokenCalls++
					return validToken, nil
				},
			}
			_, err := pub.publish(ctx, []*artifact.Artifact{
				foo,
				{Type: artifact.UploadableFile, Name: "Packslip.FOO.Sigstore.JSON", Path: extraPath},
			})
			require.ErrorContains(t, err, "conflicts with")
			require.Zero(t, tokenCalls)
		})

		t.Run("existing dist alias collision", func(t *testing.T) {
			dist := t.TempDir()
			foo := makePublishArchiveWithID(t, dist, "foo_linux_amd64.tar.gz", "foo", "foo", []byte("foo"))
			require.NoError(t, os.WriteFile(filepath.Join(dist, "PACKSLIP.FOO.SIGSTORE.JSON"), []byte("keep"), 0o644))

			ctx := testGitHubContext(t, dist)
			ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
			ctx.Config.Packslips = []config.Packslip{
				{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
			}
			tokenCalls := 0
			pub := publisher{
				ambientIDToken: func(stdctx.Context) (string, error) {
					tokenCalls++
					return validToken, nil
				},
			}
			_, err := pub.publish(ctx, []*artifact.Artifact{foo})
			require.Error(t, err)
			require.Zero(t, tokenCalls)
		})
	})

	t.Run("bad second statement fails before OIDC or signing", func(t *testing.T) {
		dist := t.TempDir()
		foo := makePublishArchiveWithID(t, dist, "foo_linux_amd64.tar.gz", "foo", "foo", []byte("foo"))
		bad := makePublishArchiveWithID(t, dist, "bar_linux_amd64.tar.gz", "bar", "bar", []byte("bar"))
		bad.ArchiveOutput.UnsupportedReason = "multiple binaries in archive"

		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Config.Packslips = []config.Packslip{
			{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
			{Project: "github.com/acme/tools/bar", IDs: []string{"bar"}},
		}

		tokenCalls := 0
		signCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return validToken, nil
			},
			signKeyless: func(stdctx.Context, upstream.Statement, string) ([]byte, error) {
				signCalls++
				return nil, errors.New("unexpected sign call")
			},
		}

		_, err := pub.publish(ctx, []*artifact.Artifact{foo, bad})
		require.ErrorContains(t, err, "multiple binaries in archive")
		require.Zero(t, tokenCalls)
		require.Zero(t, signCalls)
	})
}

func TestPublishCaseInsensitiveFilesystemProbe(t *testing.T) {
	probeDir := t.TempDir()
	lower := filepath.Join(probeDir, "probe_case_test")
	upper := filepath.Join(probeDir, "PROBE_CASE_TEST")
	require.NoError(t, os.WriteFile(lower, []byte("probe"), 0o644))
	if _, err := os.Stat(upper); err != nil {
		t.Skip("temp volume is case-sensitive")
	}

	dist := t.TempDir()
	foo := makePublishArchiveWithID(t, dist, "foo_linux_amd64.tar.gz", "foo", "foo", []byte("foo"))
	aliasPath := filepath.Join(dist, "Packslip.Foo.Sigstore.Json")
	require.NoError(t, os.WriteFile(aliasPath, []byte("original-alias"), 0o644))

	ctx := testGitHubContext(t, dist)
	ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
	ctx.Config.Packslips = []config.Packslip{
		{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
	}

	tokenCalls := 0
	pub := publisher{
		ambientIDToken: func(stdctx.Context) (string, error) {
			tokenCalls++
			return "", errors.New("unexpected token call")
		},
	}

	_, err := pub.publish(ctx, []*artifact.Artifact{foo})
	require.Error(t, err)
	require.Zero(t, tokenCalls)

	content, readErr := os.ReadFile(aliasPath)
	require.NoError(t, readErr)
	require.Equal(t, "original-alias", string(content))
}

func TestPublishIDsSelection(t *testing.T) {
	validToken := fakeToken(t, map[string]any{
		"iss":              "https://token.actions.githubusercontent.com",
		"repository":       "acme/tools",
		"job_workflow_ref": "acme/tools/.github/workflows/release.yml@refs/tags/v1.2.3",
	})

	t.Run("nonempty unknown ids fail before OIDC with index, project, and ids", func(t *testing.T) {
		dist := t.TempDir()
		foo := makePublishArchiveWithID(t, dist, "foo_linux_amd64.tar.gz", "foo", "foo", []byte("foo"))
		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Config.Packslips = []config.Packslip{
			{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
			{Project: "github.com/acme/tools/bar", IDs: []string{"missing"}},
		}

		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return validToken, nil
			},
		}

		_, err := pub.publish(ctx, []*artifact.Artifact{foo})
		require.ErrorContains(t, err, "packslips[1]")
		require.ErrorContains(t, err, "github.com/acme/tools/bar")
		require.ErrorContains(t, err, "missing")
		require.Zero(t, tokenCalls)
	})

	t.Run("mixed ids list with at least one surviving match succeeds", func(t *testing.T) {
		dist := t.TempDir()
		foo := makePublishArchiveWithID(t, dist, "foo_linux_amd64.tar.gz", "foo", "foo", []byte("foo"))
		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Config.Packslips = []config.Packslip{
			{Project: "github.com/acme/tools/foo", IDs: []string{"foo", "filtered-out"}},
		}

		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return validToken, nil },
			signKeyless: func(stdctx.Context, upstream.Statement, string) ([]byte, error) {
				return []byte(`{"ok":true}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		got, err := pub.publish(ctx, []*artifact.Artifact{foo})
		require.NoError(t, err)
		require.Len(t, got, 1)
	})

	t.Run("matches archive ID, not build ID, and supports raw UploadableBinary", func(t *testing.T) {
		dist := t.TempDir()
		rawBin := makePublishBinaryWithID(t, dist, "bar_linux_amd64", "archive-bar", "bar", []byte("bin-bytes"))

		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Config.Packslips = []config.Packslip{
			{Project: "github.com/acme/tools/bar", IDs: []string{"build-bar"}},
		}
		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return validToken, nil
			},
			signKeyless: func(stdctx.Context, upstream.Statement, string) ([]byte, error) {
				return []byte(`{"ok":true}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}
		_, err := pub.publish(ctx, []*artifact.Artifact{rawBin})
		require.ErrorContains(t, err, "build-bar")
		require.Zero(t, tokenCalls)

		ctx.Config.Packslips = []config.Packslip{
			{Project: "github.com/acme/tools/bar", IDs: []string{"archive-bar"}},
		}
		got, err := pub.publish(ctx, []*artifact.Artifact{rawBin})
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.Equal(t, "packslip.bar.sigstore.json", got[0].Name)
	})

	t.Run("nonempty ids matching only non-subject or nil ArchiveOutput fails before OIDC", func(t *testing.T) {
		dist := t.TempDir()
		p := filepath.Join(dist, "lib.tar.gz")
		require.NoError(t, os.WriteFile(p, []byte("lib"), 0o644))
		uploads := []*artifact.Artifact{
			{Type: artifact.UploadableFile, Name: "notes.txt", Path: p, Extra: map[string]any{artifact.ExtraID: "foo"}},
			{Type: artifact.UploadableArchive, Name: "lib.tar.gz", Path: p, Extra: map[string]any{artifact.ExtraID: "foo"}, ArchiveOutput: nil},
		}
		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Config.Packslips = []config.Packslip{
			{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
		}
		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return validToken, nil
			},
		}
		_, err := pub.publish(ctx, uploads)
		require.ErrorContains(t, err, "packslips[0]")
		require.Zero(t, tokenCalls)
	})

	t.Run("unselected malformed artifact does not fail selected entry", func(t *testing.T) {
		dist := t.TempDir()
		good := makePublishArchiveWithID(t, dist, "foo_linux_amd64.tar.gz", "foo", "foo", []byte("foo"))
		bad := makePublishArchiveWithID(t, dist, "bad_linux_amd64.tar.gz", "bad", "bad", []byte("bad"))
		bad.ArchiveOutput.UnsupportedReason = "unsupported archive"

		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Config.Packslips = []config.Packslip{
			{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
		}
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return validToken, nil },
			signKeyless: func(stdctx.Context, upstream.Statement, string) ([]byte, error) {
				return []byte(`{"ok":true}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}
		got, err := pub.publish(ctx, []*artifact.Artifact{good, bad})
		require.NoError(t, err)
		require.Len(t, got, 1)
	})

	t.Run("all implicit-empty entries emit nothing and skip OIDC", func(t *testing.T) {
		dist := t.TempDir()
		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Config.Packslips = []config.Packslip{
			{Project: "github.com/acme/tools/foo"},
			{Project: "github.com/acme/tools/bar"},
		}
		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return validToken, nil
			},
		}
		got, err := pub.publish(ctx, nil)
		require.NoError(t, err)
		require.Nil(t, got)
		require.Zero(t, tokenCalls)
	})

	t.Run("valid overlapping selections across distinct projects succeed", func(t *testing.T) {
		dist := t.TempDir()
		shared := makePublishArchiveWithID(t, dist, "shared_linux_amd64.tar.gz", "shared", "shared", []byte("shared"))
		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Config.Packslips = []config.Packslip{
			{Project: "github.com/acme/tools/a", IDs: []string{"shared"}},
			{Project: "github.com/acme/tools/b", IDs: []string{"shared"}},
		}
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return validToken, nil },
			signKeyless: func(stdctx.Context, upstream.Statement, string) ([]byte, error) {
				return []byte(`{"ok":true}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}
		got, err := pub.publish(ctx, []*artifact.Artifact{shared})
		require.NoError(t, err)
		require.Len(t, got, 2)
		require.Equal(t, "packslip.a.sigstore.json", got[0].Name)
		require.Equal(t, "packslip.b.sigstore.json", got[1].Name)
	})

	t.Run("empty ids selecting multiple tools with same install selector returns duplicate selector error", func(t *testing.T) {
		dist := t.TempDir()
		foo := makePublishArchiveWithID(t, dist, "foo_linux_amd64.tar.gz", "foo", "foo", []byte("foo"))
		bar := makePublishArchiveWithID(t, dist, "bar_linux_amd64.tar.gz", "bar", "bar", []byte("bar"))
		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Config.Packslips = []config.Packslip{
			{Project: "github.com/acme/tools/foo"},
		}
		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return validToken, nil
			},
		}
		_, err := pub.publish(ctx, []*artifact.Artifact{foo, bar})
		require.ErrorContains(t, err, "duplicate install selector")
		require.Zero(t, tokenCalls)
	})
}

func TestPublishMultiEntryAuthAndPartialFailure(t *testing.T) {
	t.Run("wrong caller or issuer fails before any sign call", func(t *testing.T) {
		for name, claims := range map[string]map[string]any{
			"wrong caller repo": {
				"iss":              "https://token.actions.githubusercontent.com",
				"repository":       "other/tools",
				"job_workflow_ref": "other/tools/.github/workflows/release.yml@refs/tags/v1.2.3",
			},
			"wrong issuer": {
				"iss":               "https://gitlab.com",
				"project_path":      "acme/tools",
				"ci_config_ref_uri": "gitlab.com/acme/tools//.gitlab-ci.yml@refs/tags/v1.2.3",
			},
		} {
			t.Run(name, func(t *testing.T) {
				dist := t.TempDir()
				foo := makePublishArchiveWithID(t, dist, "foo_linux_amd64.tar.gz", "foo", "foo", []byte("foo"))
				bar := makePublishArchiveWithID(t, dist, "bar_linux_amd64.tar.gz", "bar", "bar", []byte("bar"))

				ctx := testGitHubContext(t, dist)
				ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
				ctx.Config.Packslips = []config.Packslip{
					{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
					{Project: "github.com/acme/tools/bar", IDs: []string{"bar"}},
				}

				token := fakeToken(t, claims)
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
				_, err := pub.publish(ctx, []*artifact.Artifact{foo, bar})
				require.Error(t, err)
				require.Zero(t, signCalls)
			})
		}
	})

	t.Run("matching caller with reusable workflow succeeds for multi-entry", func(t *testing.T) {
		dist := t.TempDir()
		foo := makePublishArchiveWithID(t, dist, "foo_linux_amd64.tar.gz", "foo", "foo", []byte("foo"))
		bar := makePublishArchiveWithID(t, dist, "bar_linux_amd64.tar.gz", "bar", "bar", []byte("bar"))

		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Config.Packslips = []config.Packslip{
			{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
			{Project: "github.com/acme/tools/bar", IDs: []string{"bar"}},
		}

		token := fakeToken(t, map[string]any{
			"iss":              "https://token.actions.githubusercontent.com",
			"repository":       "ACME/Tools",
			"job_workflow_ref": "org/shared-workflows/.github/workflows/release.yml@refs/tags/v2",
		})
		tokenCalls := 0
		signCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return token, nil
			},
			signKeyless: func(_ stdctx.Context, s upstream.Statement, _ string) ([]byte, error) {
				signCalls++
				require.Equal(t, "https://github.com/org/shared-workflows/.github/workflows/release.yml@refs/tags/v2", s.Predicate.Identity.KeyID)
				return []byte(`{"ok":true}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		got, err := pub.publish(ctx, []*artifact.Artifact{foo, bar})
		require.NoError(t, err)
		require.Equal(t, 1, tokenCalls)
		require.Equal(t, 2, signCalls)
		require.Len(t, got, 2)
	})

	t.Run("second sign failure writes no local bundles and warns about Rekor entries", func(t *testing.T) {
		dist := t.TempDir()
		foo := makePublishArchiveWithID(t, dist, "foo_linux_amd64.tar.gz", "foo", "foo", []byte("foo"))
		bar := makePublishArchiveWithID(t, dist, "bar_linux_amd64.tar.gz", "bar", "bar", []byte("bar"))

		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Config.Packslips = []config.Packslip{
			{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
			{Project: "github.com/acme/tools/bar", IDs: []string{"bar"}},
		}

		token := fakeToken(t, map[string]any{
			"iss":              "https://token.actions.githubusercontent.com",
			"repository":       "acme/tools",
			"job_workflow_ref": "acme/tools/.github/workflows/release.yml@refs/tags/v1.2.3",
		})
		signCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return token, nil },
			signKeyless: func(stdctx.Context, upstream.Statement, string) ([]byte, error) {
				signCalls++
				if signCalls == 2 {
					return nil, errors.New("rekor timeout")
				}
				return []byte(`{"bundle":"first"}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		got, err := pub.publish(ctx, []*artifact.Artifact{foo, bar})
		require.Nil(t, got)
		require.ErrorContains(t, err, "packslip.bar.sigstore.json")
		require.ErrorContains(t, err, "github.com/acme/tools/bar")
		require.ErrorContains(t, err, "packslip.foo.sigstore.json")
		require.ErrorContains(t, err, "Rekor")
		require.ErrorContains(t, err, "rekor timeout")

		_, err = os.Lstat(filepath.Join(dist, "packslip.foo.sigstore.json"))
		require.ErrorIs(t, err, os.ErrNotExist)
		_, err = os.Lstat(filepath.Join(dist, "packslip.bar.sigstore.json"))
		require.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("second write failure cleans up first created bundle and preserves racing file", func(t *testing.T) {
		dist := t.TempDir()
		foo := makePublishArchiveWithID(t, dist, "foo_linux_amd64.tar.gz", "foo", "foo", []byte("foo"))
		bar := makePublishArchiveWithID(t, dist, "bar_linux_amd64.tar.gz", "bar", "bar", []byte("bar"))
		barPath := filepath.Join(dist, "packslip.bar.sigstore.json")

		ctx := testGitHubContext(t, dist)
		ctx.Config.Release.GitHub = config.Repo{Owner: "acme", Name: "tools"}
		ctx.Config.Packslips = []config.Packslip{
			{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
			{Project: "github.com/acme/tools/bar", IDs: []string{"bar"}},
		}

		token := fakeToken(t, map[string]any{
			"iss":              "https://token.actions.githubusercontent.com",
			"repository":       "acme/tools",
			"job_workflow_ref": "acme/tools/.github/workflows/release.yml@refs/tags/v1.2.3",
		})
		signCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return token, nil },
			signKeyless: func(stdctx.Context, upstream.Statement, string) ([]byte, error) {
				signCalls++
				if signCalls == 2 {
					// Simulate an external writer racing on the second bundle path.
					require.NoError(t, os.WriteFile(barPath, []byte("raced-second"), 0o644))
				}
				return []byte(`{"bundle":"signed"}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		got, err := pub.publish(ctx, []*artifact.Artifact{foo, bar})
		require.Nil(t, got)
		require.ErrorIs(t, err, os.ErrExist)
		require.ErrorContains(t, err, "packslip.bar.sigstore.json")
		require.ErrorContains(t, err, "Rekor")

		// First bundle created by this batch must be removed.
		_, statErr := os.Lstat(filepath.Join(dist, "packslip.foo.sigstore.json"))
		require.ErrorIs(t, statErr, os.ErrNotExist)
		// Racing file on second path must not be deleted or overwritten.
		raced, readErr := os.ReadFile(barPath)
		require.NoError(t, readErr)
		require.Equal(t, "raced-second", string(raced))
	})
}

func testGitLabContext(t *testing.T, dist string, opts ...testctx.Opt) *context.Context {
	t.Helper()
	baseOpts := []testctx.Opt{
		testctx.GitLabTokenType,
		testctx.WithVersion("1.2.3"),
		testctx.WithCurrentTag("v1.2.3"),
		testctx.WithCommit("0123456789abcdef0123456789abcdef01234567"),
	}
	baseOpts = append(baseOpts, opts...)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "tool",
		Dist:        dist,
		Release: config.Release{
			GitLab: config.Repo{Owner: "Acme/SubGroup", Name: "Tool"},
		},
		Packslips: []config.Packslip{{}},
	}, baseOpts...)
	ctx.Git.URL = "git@gitlab.com:Acme/SubGroup/Tool.git"
	return ctx
}

func TestPublishURLTemplate(t *testing.T) {
	t.Run("renders HTTPS mirror URL per artifact and preserves escapes and query", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchive(t, dist, "tool_1.2.3_linux_amd64.tar.gz", []byte("archive-bytes"))
		a.Goos = "linux"
		ctx := testGitHubContext(t, dist, testctx.WithCurrentTag("v1.2.3/sub"))
		ctx.Config.ProjectName = "my-tool"
		ctx.Config.Packslips = []config.Packslip{{
			URLTemplate: "https://downloads.example.org/{{ urlPathEscape .ProjectName }}/{{ urlPathEscape .Tag }}/{{ urlPathEscape .ArtifactName }}?channel=stable&os={{ .Os }}",
		}}

		token := fakeToken(t, map[string]any{
			"iss":              "https://token.actions.githubusercontent.com",
			"repository":       "acme/tool",
			"job_workflow_ref": "acme/tool/.github/workflows/release.yml@refs/tags/v1.2.3/sub",
		})
		var signed upstream.Statement
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return token, nil },
			signKeyless: func(_ stdctx.Context, s upstream.Statement, _ string) ([]byte, error) {
				signed = s
				return []byte(`{"ok":true}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		got, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.Len(t, signed.Predicate.Artifacts, 1)
		require.Equal(t, "tool_1.2.3_linux_amd64.tar.gz", signed.Predicate.Artifacts[0].Name)
		require.Equal(
			t,
			"https://downloads.example.org/my-tool/v1.2.3%2Fsub/tool_1.2.3_linux_amd64.tar.gz?channel=stable&os=linux",
			signed.Predicate.Artifacts[0].URL,
		)
	})

	t.Run("rejects invalid url_template before OIDC without leaking query secrets", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("bytes"))
		const secret = "TOP_SECRET_QUERY_TOKEN"

		cases := map[string]struct {
			tpl    string
			errMsg string
		}{
			"http":            {tpl: "http://downloads.example.org/{{ .ArtifactName }}?t=" + secret, errMsg: "must use https"},
			"relative":        {tpl: "/downloads/{{ .ArtifactName }}", errMsg: "must use https"},
			"opaque":          {tpl: "https:opaque/{{ .ArtifactName }}", errMsg: "must use https"},
			"no host":         {tpl: "https:///{{ .ArtifactName }}", errMsg: "must have a host"},
			"userinfo":        {tpl: "https://user:" + secret + "@downloads.example.org/{{ .ArtifactName }}", errMsg: "userinfo"},
			"fragment":        {tpl: "https://downloads.example.org/{{ .ArtifactName }}#frag", errMsg: "fragment"},
			"bare fragment":   {tpl: "https://downloads.example.org/{{ .ArtifactName }}#", errMsg: "fragment"},
			"space":           {tpl: "https://downloads.example.org/my file/{{ .ArtifactName }}", errMsg: "invalid download URL"},
			"backslash":       {tpl: `https://downloads.example.org\{{ .ArtifactName }}`, errMsg: "invalid download URL"},
			"bad path escape": {tpl: "https://downloads.example.org/%ZZ/{{ .ArtifactName }}", errMsg: "percent-encoding"},
			"bad query escape": {
				tpl:    "https://downloads.example.org/{{ .ArtifactName }}?token=" + secret + "&x=%2G",
				errMsg: "percent-encoding",
			},
			"rendered empty":     {tpl: `{{ if false }}https://example.com/a{{ end }}`, errMsg: "must not be empty"},
			"unknown template":   {tpl: "https://downloads.example.org/{{ .UnknownField }}?token=" + secret, errMsg: "failed to render template"},
			"invalid syntax":     {tpl: "https://downloads.example.org/{{ .ArtifactName?token=" + secret, errMsg: "failed to render template"},
			"failing expression": {tpl: `https://downloads.example.org/{{ .ArtifactName }}?token={{ eq "` + secret + `" 1 }}`, errMsg: "failed to render template"},
		}

		for name, tc := range cases {
			t.Run(name, func(t *testing.T) {
				tokenCalls := 0
				pub := publisher{
					ambientIDToken: func(stdctx.Context) (string, error) {
						tokenCalls++
						return "", errors.New("unexpected token call")
					},
					now:      time.Now,
					openFile: defaultPublisher().openFile,
				}
				ctx := testGitHubContext(t, dist)
				ctx.Config.Packslips = []config.Packslip{{URLTemplate: tc.tpl}}
				_, err := pub.publish(ctx, []*artifact.Artifact{a})
				require.ErrorContains(t, err, "packslips[0].url_template")
				require.ErrorContains(t, err, a.Name)
				require.ErrorContains(t, err, tc.errMsg)
				require.NotContains(t, err.Error(), secret)
				require.Zero(t, tokenCalls)
			})
		}
	})

	t.Run("rejects duplicate rendered URLs before OIDC and redacts query", func(t *testing.T) {
		dist := t.TempDir()
		a1 := makeArchiveArtifact(t, dist, "tool_linux_amd64.tar.gz", "tar.gz", "tool", "linux", artifact.GoTarget{GOARCH: "amd64"}, []byte("a"))
		a2 := makeArchiveArtifact(t, dist, "tool_linux_arm64.tar.gz", "tar.gz", "tool", "linux", artifact.GoTarget{GOARCH: "arm64"}, []byte("b"))

		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return "", errors.New("unexpected token call")
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}
		ctx := testGitHubContext(t, dist)
		ctx.Config.Packslips = []config.Packslip{{
			URLTemplate: "https://downloads.example.org/same.tar.gz?token=SECRET_DUP",
		}}
		_, err := pub.publish(ctx, []*artifact.Artifact{a1, a2})
		require.ErrorContains(t, err, "duplicate download URL")
		require.NotContains(t, err.Error(), "SECRET_DUP")
		require.Zero(t, tokenCalls)
	})

	t.Run("url_template does not bypass GitHub asset name validation", func(t *testing.T) {
		dist := t.TempDir()
		bad := makePublishArchive(t, dist, "tool with spaces.tar.gz", []byte("bytes"))
		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return "", errors.New("unexpected token call")
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}
		ctx := testGitHubContext(t, dist)
		ctx.Config.Packslips = []config.Packslip{{
			URLTemplate: "https://downloads.example.org/clean.tar.gz",
		}}
		_, err := pub.publish(ctx, []*artifact.Artifact{bad})
		require.ErrorContains(t, err, "GitHub may rewrite")
		require.Zero(t, tokenCalls)
	})
}

func TestPublishGitLabCom(t *testing.T) {
	t.Run("signs subgroup release with slash tag and default alias URL", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchive(t, dist, "tool_1.2.3_linux_amd64.tar.gz", []byte("gitlab-archive"))
		ctx := testGitLabContext(t, dist, testctx.WithCurrentTag("v1.2.3/sub"))
		ctx.Config.GitLabURLs.API = "https://gitlab.com/api/v4"

		token := fakeToken(t, map[string]any{
			"iss":               "https://gitlab.com",
			"project_path":      "Acme/SubGroup/Tool",
			"ci_config_ref_uri": "gitlab.com/Acme/SubGroup/Tool//.gitlab-ci.yml@refs/tags/v1.2.3/sub",
		})
		var signed upstream.Statement
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return token, nil },
			signKeyless: func(_ stdctx.Context, s upstream.Statement, _ string) ([]byte, error) {
				signed = s
				return []byte(`{"gitlab":"bundle"}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		got, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.Equal(t, "packslip.sigstore.json", got[0].Name)
		require.Equal(t, "gitlab.com/acme/subgroup/tool", signed.Predicate.Project)
		require.Equal(t, "https://gitlab.com", signed.Predicate.Identity.Issuer)
		require.Equal(t, "https://gitlab.com/Acme/SubGroup/Tool//.gitlab-ci.yml@refs/tags/v1.2.3/sub", signed.Predicate.Identity.KeyID)
		require.Len(t, signed.Predicate.Artifacts, 1)
		require.Equal(
			t,
			"https://gitlab.com/Acme/SubGroup/Tool/-/releases/v1.2.3%2Fsub/downloads/tool_1.2.3_linux_amd64.tar.gz",
			signed.Predicate.Artifacts[0].URL,
		)
	})

	t.Run("explicit case-insensitive project and url_template succeed", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchive(t, dist, "a", []byte("short-name"))
		ctx := testGitLabContext(t, dist)
		ctx.Config.Packslips = []config.Packslip{{
			Project:     "GITLAB.COM/acme/subgroup/tool",
			URLTemplate: "https://mirror.example.org/{{ urlPathEscape .Tag }}/{{ urlPathEscape .ArtifactName }}",
		}}
		token := fakeToken(t, map[string]any{
			"iss":               "https://gitlab.com",
			"project_path":      "acme/subgroup/tool",
			"ci_config_ref_uri": "gitlab.com/acme/subgroup/tool//.gitlab-ci.yml@refs/tags/v1.2.3",
		})
		var signed upstream.Statement
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) { return token, nil },
			signKeyless: func(_ stdctx.Context, s upstream.Statement, _ string) ([]byte, error) {
				signed = s
				return []byte(`{"ok":true}`), nil
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		got, err := pub.publish(ctx, []*artifact.Artifact{a})
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.Equal(t, "gitlab.com/acme/subgroup/tool", signed.Predicate.Project)
		require.Equal(t, "https://mirror.example.org/v1.2.3/a", signed.Predicate.Artifacts[0].URL)
	})

	t.Run("rejects self-managed GitLab, numeric ID, and invalid project before OIDC", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("bytes"))
		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return "", errors.New("unexpected token call")
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		for name, mutate := range map[string]struct {
			fn     func(*context.Context)
			errMsg string
		}{
			"self-managed api": {
				fn:     func(ctx *context.Context) { ctx.Config.GitLabURLs.API = "https://gitlab.example.com/api/v4" },
				errMsg: "self-managed GitLab is not supported",
			},
			"self-managed download": {
				fn:     func(ctx *context.Context) { ctx.Config.GitLabURLs.Download = "https://gitlab.example.com" },
				errMsg: "self-managed GitLab is not supported",
			},
			"http download": {
				fn:     func(ctx *context.Context) { ctx.Config.GitLabURLs.Download = "http://gitlab.com" },
				errMsg: "must target https://gitlab.com",
			},
			"numeric project id": {
				fn:     func(ctx *context.Context) { ctx.Config.Release.GitLab = config.Repo{Name: "123456"} },
				errMsg: "numeric ID",
			},
			"monorepo subpath not supported": {
				fn: func(ctx *context.Context) {
					ctx.Config.Packslips = []config.Packslip{{Project: "gitlab.com/acme/subgroup/tool/sub"}}
				},
				errMsg: "monorepo subpaths are not supported on GitLab.com",
			},
			"wrong project": {
				fn: func(ctx *context.Context) {
					ctx.Config.Packslips = []config.Packslip{{Project: "gitlab.com/other/tool"}}
				},
				errMsg: "must match GitLab.com release repository",
			},
		} {
			t.Run(name, func(t *testing.T) {
				ctx := testGitLabContext(t, dist)
				mutate.fn(ctx)
				_, err := pub.publish(ctx, []*artifact.Artifact{a})
				require.ErrorContains(t, err, mutate.errMsg)
				require.Zero(t, tokenCalls)
			})
		}
	})

	t.Run("validates GitLab direct release link names even with url_template", func(t *testing.T) {
		dist := t.TempDir()
		tokenCalls := 0
		pub := publisher{
			ambientIDToken: func(stdctx.Context) (string, error) {
				tokenCalls++
				return "", errors.New("unexpected token call")
			},
			now:      time.Now,
			openFile: defaultPublisher().openFile,
		}

		for _, badName := range []string{
			"tool 1.tar.gz",
			"tool+1.tar.gz",
			"tool%201.tar.gz",
			"tool#1.tar.gz",
			"tool?1.tar.gz",
			".leading.tar.gz",
			"trailing.",
			"trailing-",
			"trailing_",
			"a..b.tar.gz",
			strings.Repeat("a", 128),
		} {
			t.Run(badName, func(t *testing.T) {
				ctx := testGitLabContext(t, dist)
				ctx.Config.Packslips = []config.Packslip{{
					URLTemplate: "https://mirror.example.org/clean.tar.gz",
				}}
				extra := &artifact.Artifact{
					Type: artifact.UploadableFile,
					Name: badName,
				}
				valid := makePublishArchive(t, dist, "good.tar.gz", []byte("ok"))
				_, err := pub.publish(ctx, []*artifact.Artifact{valid, extra})
				require.ErrorContains(t, err, badName)
				require.ErrorContains(t, err, "rename the asset")
				require.Zero(t, tokenCalls)
			})
		}

		// Max length 127 ("/" + 127 == 128) is valid.
		require.NoError(t, validateGitLabAssetName(strings.Repeat("a", 127)))
		require.NoError(t, validateGitLabAssetName("a"))
	})

	t.Run("rejects invalid GitLab OIDC token claims before signing", func(t *testing.T) {
		dist := t.TempDir()
		a := makePublishArchive(t, dist, "tool_linux_amd64.tar.gz", []byte("bytes"))

		for name, tc := range map[string]struct {
			claims map[string]any
			errMsg string
		}{
			"wrong issuer": {
				claims: map[string]any{
					"iss":              "https://token.actions.githubusercontent.com",
					"repository":       "acme/tool",
					"job_workflow_ref": "acme/tool/.github/workflows/release.yml@refs/tags/v1.2.3",
				},
				errMsg: "require an OIDC token from https://gitlab.com",
			},
			"missing project_path": {
				claims: map[string]any{
					"iss":               "https://gitlab.com",
					"ci_config_ref_uri": "gitlab.com/acme/subgroup/tool//.gitlab-ci.yml@refs/tags/v1.2.3",
				},
				errMsg: "no project_path claim",
			},
			"mismatched project_path": {
				claims: map[string]any{
					"iss":               "https://gitlab.com",
					"project_path":      "other/project",
					"ci_config_ref_uri": "gitlab.com/other/project//.gitlab-ci.yml@refs/tags/v1.2.3",
				},
				errMsg: "is not the GitLab CI project",
			},
			"missing ci_config_ref_uri": {
				claims: map[string]any{
					"iss":          "https://gitlab.com",
					"project_path": "acme/subgroup/tool",
					"sub":          "project_path:acme/subgroup/tool:ref_type:tag:ref:v1.2.3",
				},
				errMsg: "no usable ci_config_ref_uri claim",
			},
		} {
			t.Run(name, func(t *testing.T) {
				ctx := testGitLabContext(t, dist)
				tok := fakeToken(t, tc.claims)
				signCalls := 0
				pub := publisher{
					ambientIDToken: func(stdctx.Context) (string, error) { return tok, nil },
					signKeyless: func(stdctx.Context, upstream.Statement, string) ([]byte, error) {
						signCalls++
						return nil, errors.New("unexpected sign call")
					},
					now:      time.Now,
					openFile: defaultPublisher().openFile,
				}
				_, err := pub.publish(ctx, []*artifact.Artifact{a})
				require.ErrorContains(t, err, tc.errMsg)
				require.Zero(t, signCalls)
			})
		}
	})
}
