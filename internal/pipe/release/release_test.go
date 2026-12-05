package release

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/client"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/checksums"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/dockerdigest"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/packslip"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/stretchr/testify/require"
)

func TestPipeDescription(t *testing.T) {
	require.NotEmpty(t, Pipe{}.String())
}

func TestAddReleaseSummary(t *testing.T) {
	run := func(t *testing.T, ctx *context.Context, assets int) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "summary.md")
		t.Setenv("GITHUB_STEP_SUMMARY", path)
		addReleaseSummary(ctx, assets)
		bts, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		require.NoError(t, err)
		return string(bts)
	}

	t.Run("published records an entry", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"))
		require.Equal(t, "- Published 1.2.3 to GitHub with 3 assets\n", run(t, ctx, 3))
	})
	t.Run("draft records nothing", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{Draft: true},
		}, testctx.GitHubTokenType)
		require.Empty(t, run(t, ctx, 3))
	})
	t.Run("gitea reports draft", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{Draft: true},
		}, testctx.GiteaTokenType)
		require.Empty(t, run(t, ctx, 3))
	})
	t.Run("gitlab ignores draft", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{Draft: true},
		}, testctx.GitLabTokenType, testctx.WithVersion("1.2.3"))
		require.Equal(t, "- Published 1.2.3 to GitLab with 3 assets\n", run(t, ctx, 3))
	})
}

func TestReleaseRepo(t *testing.T) {
	t.Run("github", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{
				GitHub: config.Repo{Owner: "gh-owner", Name: "gh-repo"},
			},
		}, testctx.GitHubTokenType)
		require.Equal(t, "gh-owner/gh-repo", releaseRepo(ctx).String())
	})
	t.Run("gitlab", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{
				GitLab: config.Repo{Owner: "gl-owner", Name: "gl-repo"},
			},
		}, testctx.GitLabTokenType)
		require.Equal(t, "gl-owner/gl-repo", releaseRepo(ctx).String())
	})
	t.Run("gitea", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{
				Gitea: config.Repo{Owner: "gt-owner", Name: "gt-repo"},
			},
		}, testctx.GiteaTokenType)
		require.Equal(t, "gt-owner/gt-repo", releaseRepo(ctx).String())
	})
}

func TestReleaseClient(t *testing.T) {
	t.Run("no custom token", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{
				GitHub: config.Repo{Owner: "foo", Name: "bar"},
			},
		}, testctx.GitHubTokenType)
		c, err := releaseClient(ctx)
		require.NoError(t, err)
		require.NotNil(t, c)
	})

	t.Run("custom token", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Env: []string{"TK=token"},
			Release: config.Release{
				GitHub: config.Repo{
					Owner: "foo",
					Name:  "bar",
					Token: "{{ .Env.TK }}",
				},
			},
		}, testctx.GitHubTokenType)
		c, err := releaseClient(ctx)
		require.NoError(t, err)
		require.NotNil(t, c)
	})

	t.Run("invalid custom token", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{
				GitHub: config.Repo{
					Owner: "foo",
					Name:  "bar",
					Token: "plain-text-token",
				},
			},
		}, testctx.GitHubTokenType)
		_, err := releaseClient(ctx)
		require.Error(t, err)
	})
}

func createTmpFile(tb testing.TB, folder, path string) string {
	tb.Helper()
	f, err := os.Create(filepath.Join(folder, path))
	require.NoError(tb, err)
	require.NoError(tb, f.Close())
	return f.Name()
}

func TestRunPipeWithoutIDsThenDoesNotFilter(t *testing.T) {
	folder := t.TempDir()
	tarfile := createTmpFile(t, folder, "bin.tar.gz")
	srcfile := createTmpFile(t, folder, "source.tar.gz")
	debfile := createTmpFile(t, folder, "bin.deb")
	metafile := createTmpFile(t, folder, "metadata.json")
	checksumfile := createTmpFile(t, folder, "checksum")
	checksumsigfile := createTmpFile(t, folder, "checksum.sig")
	checksumpemfile := createTmpFile(t, folder, "checksum.pem")
	filteredtarfile := createTmpFile(t, folder, "filtered.tar.gz")
	filtereddebfile := createTmpFile(t, folder, "filtered.deb")

	config := config.Project{
		Dist: folder,
		Release: config.Release{
			GitHub: config.Repo{
				Owner: "test",
				Name:  "test",
			},
			IncludeMeta: true,
		},
	}
	ctx := testctx.WrapWithCfg(t.Context(), config, testctx.WithCurrentTag("v1.0.0"))
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.UploadableArchive,
		Name: "bin.tar.gz",
		Path: tarfile,
		Extra: map[string]any{
			artifact.ExtraID: "foo",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.LinuxPackage,
		Name: "bin.deb",
		Path: debfile,
		Extra: map[string]any{
			artifact.ExtraID: "foo",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.UploadableArchive,
		Name: "filtered.tar.gz",
		Path: filteredtarfile,
		Extra: map[string]any{
			artifact.ExtraID: "bar",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.LinuxPackage,
		Name: "filtered.deb",
		Path: filtereddebfile,
		Extra: map[string]any{
			artifact.ExtraID: "bar",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.UploadableSourceArchive,
		Name: "source.tar.gz",
		Path: srcfile,
		Extra: map[string]any{
			artifact.ExtraFormat: "tar.gz",
		},
	})

	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.Checksum,
		Name: "checksum",
		Path: checksumfile,
		Extra: map[string]any{
			artifact.ExtraID: "doesnt-matter",
		},
	})

	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.Metadata,
		Name: "metadata.json",
		Path: metafile,
		Extra: map[string]any{
			artifact.ExtraID: "doesnt-matter",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.Signature,
		Name: "checksum.sig",
		Path: checksumsigfile,
		Extra: map[string]any{
			artifact.ExtraID: "bar",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.Certificate,
		Name: "checksum.pem",
		Path: checksumpemfile,
		Extra: map[string]any{
			artifact.ExtraID: "bar",
		},
	})
	client := &client.Mock{}
	require.NoError(t, doPublish(ctx, client))
	require.True(t, client.CreatedRelease)
	require.True(t, client.UploadedFile)
	require.True(t, client.ReleasePublished)
	require.Contains(t, client.UploadedFileNames, "source.tar.gz")
	require.Contains(t, client.UploadedFileNames, "bin.deb")
	require.Contains(t, client.UploadedFileNames, "bin.tar.gz")
	require.Contains(t, client.UploadedFileNames, "filtered.deb")
	require.Contains(t, client.UploadedFileNames, "filtered.tar.gz")
	require.Contains(t, client.UploadedFileNames, "metadata.json")
	require.Contains(t, client.UploadedFileNames, "checksum")
	require.Contains(t, client.UploadedFileNames, "checksum.pem")
	require.Contains(t, client.UploadedFileNames, "checksum.sig")
}

func TestRunPipeWithIDsThenFilters(t *testing.T) {
	folder := t.TempDir()
	tarfile, err := os.Create(filepath.Join(folder, "bin.tar.gz"))
	require.NoError(t, err)
	require.NoError(t, tarfile.Close())
	debfile, err := os.Create(filepath.Join(folder, "bin.deb"))
	require.NoError(t, err)
	require.NoError(t, debfile.Close())
	filteredtarfile, err := os.Create(filepath.Join(folder, "filtered.tar.gz"))
	require.NoError(t, err)
	require.NoError(t, filteredtarfile.Close())
	filtereddebfile, err := os.Create(filepath.Join(folder, "filtered.deb"))
	require.NoError(t, err)
	require.NoError(t, filtereddebfile.Close())

	config := config.Project{
		Dist: folder,
		Release: config.Release{
			GitHub: config.Repo{
				Owner: "test",
				Name:  "test",
			},
			IDs: []string{"foo"},
			ExtraFiles: []config.ExtraFile{
				{Glob: "./testdata/**/*"},
			},
		},
	}
	ctx := testctx.WrapWithCfg(t.Context(), config, testctx.WithCurrentTag("v1.0.0"))
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.UploadableArchive,
		Name: "bin.tar.gz",
		Path: tarfile.Name(),
		Extra: map[string]any{
			artifact.ExtraID: "foo",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.LinuxPackage,
		Name: "bin.deb",
		Path: debfile.Name(),
		Extra: map[string]any{
			artifact.ExtraID: "foo",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.UploadableArchive,
		Name: "filtered.tar.gz",
		Path: filteredtarfile.Name(),
		Extra: map[string]any{
			artifact.ExtraID: "bar",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.LinuxPackage,
		Name: "filtered.deb",
		Path: filtereddebfile.Name(),
		Extra: map[string]any{
			artifact.ExtraID: "bar",
		},
	})
	client := &client.Mock{}
	require.NoError(t, doPublish(ctx, client))
	require.True(t, client.CreatedRelease)
	require.True(t, client.UploadedFile)
	require.True(t, client.ReleasePublished)
	require.Contains(t, client.UploadedFileNames, "bin.deb")
	require.Contains(t, client.UploadedFileNames, "bin.tar.gz")
	require.Contains(t, client.UploadedFileNames, "f1")
	require.NotContains(t, client.UploadedFileNames, "filtered.deb")
	require.NotContains(t, client.UploadedFileNames, "filtered.tar.gz")
}

func TestRunPipeReleaseCreationFailed(t *testing.T) {
	config := config.Project{
		Release: config.Release{
			GitHub: config.Repo{
				Owner: "test",
				Name:  "test",
			},
		},
	}
	ctx := testctx.WrapWithCfg(t.Context(), config, testctx.WithCurrentTag("v1.0.0"))
	client := &client.Mock{
		FailToCreateRelease: true,
	}
	require.Error(t, doPublish(ctx, client))
	require.False(t, client.CreatedRelease)
	require.False(t, client.UploadedFile)
	require.False(t, client.ReleasePublished)
}

func TestRunPipeWithFileThatDontExist(t *testing.T) {
	config := config.Project{
		Release: config.Release{
			GitHub: config.Repo{
				Owner: "test",
				Name:  "test",
			},
		},
	}
	ctx := testctx.WrapWithCfg(t.Context(), config, testctx.WithCurrentTag("v1.0.0"))
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.UploadableArchive,
		Name: "bin.tar.gz",
		Path: "/nope/nope/nope",
	})
	client := &client.Mock{}
	require.Error(t, doPublish(ctx, client))
	require.True(t, client.CreatedRelease)
	require.False(t, client.UploadedFile)
}

func TestRunPipeUploadFailure(t *testing.T) {
	folder := t.TempDir()
	tarfile, err := os.Create(filepath.Join(folder, "bin.tar.gz"))
	require.NoError(t, err)
	require.NoError(t, tarfile.Close())
	config := config.Project{
		Release: config.Release{
			GitHub: config.Repo{
				Owner: "test",
				Name:  "test",
			},
		},
	}
	ctx := testctx.WrapWithCfg(t.Context(), config, testctx.WithCurrentTag("v1.0.0"))
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.UploadableArchive,
		Name: "bin.tar.gz",
		Path: tarfile.Name(),
	})
	client := &client.Mock{
		FailToUpload: true,
	}
	require.EqualError(t, doPublish(ctx, client), "failed to upload bin.tar.gz: upload failed")
	require.True(t, client.CreatedRelease)
	require.False(t, client.UploadedFile)
	require.False(t, client.ReleasePublished)
}

func TestRunPipeExtraFileNotFound(t *testing.T) {
	config := config.Project{
		Release: config.Release{
			GitHub: config.Repo{
				Owner: "test",
				Name:  "test",
			},
			ExtraFiles: []config.ExtraFile{
				{Glob: "./testdata/f1.txt"},
				{Glob: "./nope"},
			},
		},
	}
	ctx := testctx.WrapWithCfg(t.Context(), config, testctx.WithCurrentTag("v1.0.0"))
	client := &client.Mock{}
	require.EqualError(t, doPublish(ctx, client), "globbing failed for pattern ./nope: matching \"./nope\": file does not exist")
	require.True(t, client.CreatedRelease)
	require.False(t, client.UploadedFile)
}

func TestRunPipeExtraOverride(t *testing.T) {
	config := config.Project{
		Release: config.Release{
			GitHub: config.Repo{
				Owner: "test",
				Name:  "test",
			},
			ExtraFiles: []config.ExtraFile{
				{Glob: "./testdata/**/*"},
				{Glob: "./testdata/upload_same_name/f1"},
			},
		},
	}
	ctx := testctx.WrapWithCfg(t.Context(), config, testctx.WithCurrentTag("v1.0.0"))
	client := &client.Mock{}
	require.NoError(t, doPublish(ctx, client))
	require.True(t, client.CreatedRelease)
	require.True(t, client.UploadedFile)
	require.Contains(t, client.UploadedFileNames, "f1")
	require.True(t, strings.HasSuffix(client.UploadedFilePaths["f1"], "testdata/upload_same_name/f1"))
}

func TestDefault(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:goreleaser/goreleaser.git")

	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			GitHubURLs: config.GitHubURLs{
				Download: "https://github.com",
			},
		},
		testctx.GitHubTokenType,
		testctx.WithCurrentTag("v1.0.0"))

	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, "goreleaser", ctx.Config.Release.GitHub.Name)
	require.Equal(t, "goreleaser", ctx.Config.Release.GitHub.Owner)
	require.Equal(t, "https://github.com/goreleaser/goreleaser/releases/tag/v1.0.0", ctx.ReleaseURL)
}

func TestDefaultInvalidURL(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:goreleaser.git")
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			GitHubURLs: config.GitHubURLs{
				Download: "https://github.com",
			},
		},
		testctx.GitHubTokenType,
		testctx.WithCurrentTag("v1.0.0"))

	require.Error(t, Pipe{}.Default(ctx))
}

func TestDefaultWithGitlab(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@gitlab.com:gitlabowner/gitlabrepo.git")

	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			GitLabURLs: config.GitLabURLs{
				Download: "https://gitlab.com",
			},
		},
		testctx.GitLabTokenType,
		testctx.WithCurrentTag("v1.0.0"))

	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, "gitlabrepo", ctx.Config.Release.GitLab.Name)
	require.Equal(t, "gitlabowner", ctx.Config.Release.GitLab.Owner)
	require.Equal(t, "https://gitlab.com/gitlabowner/gitlabrepo/-/releases/v1.0.0", ctx.ReleaseURL)
}

func TestDefaultWithGitlabInvalidURL(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@gitlab.com:gitlabrepo.git")
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			GitLabURLs: config.GitLabURLs{
				Download: "https://gitlab.com",
			},
		},
		testctx.GiteaTokenType,
		testctx.WithCurrentTag("v1.0.0"))

	require.Error(t, Pipe{}.Default(ctx))
}

func TestDefaultWithGitea(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@gitea.example.com:giteaowner/gitearepo.git")

	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			GiteaURLs: config.GiteaURLs{
				Download: "https://git.honk.com",
			},
		},
		testctx.GiteaTokenType,
		testctx.WithCurrentTag("v1.0.0"))

	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, "gitearepo", ctx.Config.Release.Gitea.Name)
	require.Equal(t, "giteaowner", ctx.Config.Release.Gitea.Owner)
	require.Equal(t, "https://git.honk.com/giteaowner/gitearepo/releases/tag/v1.0.0", ctx.ReleaseURL)
}

func TestDefaultWithGiteaInvalidURL(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@gitea.example.com:gitearepo.git")
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			GiteaURLs: config.GiteaURLs{
				Download: "https://git.honk.com",
			},
		},
		testctx.GiteaTokenType,
		testctx.WithCurrentTag("v1.0.0"))

	require.Error(t, Pipe{}.Default(ctx))
}

func TestDefaultPreRelease(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:goreleaser/goreleaser.git")

	t.Run("prerelease", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{
				Prerelease: "true",
			},
		})

		ctx.TokenType = context.TokenTypeGitHub
		ctx.Semver = context.Semver{
			Major: 1,
			Minor: 0,
			Patch: 0,
		}
		require.NoError(t, Pipe{}.Default(ctx))
		require.True(t, ctx.PreRelease)
	})

	t.Run("release", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{},
		})

		ctx.TokenType = context.TokenTypeGitHub
		ctx.Semver = context.Semver{
			Major:      1,
			Minor:      0,
			Patch:      0,
			Prerelease: "rc1",
		}
		require.NoError(t, Pipe{}.Default(ctx))
		require.False(t, ctx.PreRelease)
	})

	t.Run("auto-release", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(),
			config.Project{
				Release: config.Release{
					Prerelease: "auto",
				},
			},
			testctx.GitHubTokenType,
			testctx.WithSemver(1, 0, 0, ""))

		require.NoError(t, Pipe{}.Default(ctx))
		require.False(t, ctx.PreRelease)
	})

	t.Run("auto-rc", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(),
			config.Project{
				Release: config.Release{
					Prerelease: "auto",
				},
			},
			testctx.GitHubTokenType,
			testctx.WithSemver(1, 0, 0, "rc1"))

		require.NoError(t, Pipe{}.Default(ctx))
		require.True(t, ctx.PreRelease)
	})

	t.Run("auto-rc-github-setup", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(),
			config.Project{
				Release: config.Release{
					GitHub: config.Repo{
						Name:  "foo",
						Owner: "foo",
					},
					Prerelease: "auto",
				},
			},
			testctx.GitHubTokenType,
			testctx.WithSemver(1, 0, 0, "rc1"))

		require.NoError(t, Pipe{}.Default(ctx))
		require.True(t, ctx.PreRelease)
	})
}

func TestDefaultPipeDisabled(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:goreleaser/goreleaser.git")

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Release: config.Release{
			Disable: "true",
		},
	})

	ctx.TokenType = context.TokenTypeGitHub
	testlib.AssertSkipped(t, Pipe{}.Default(ctx))
	require.Empty(t, ctx.Config.Release.GitHub.Name)
	require.Empty(t, ctx.Config.Release.GitHub.Owner)
}

func TestDefaultFilled(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:goreleaser/goreleaser.git")

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Release: config.Release{
			GitHub: config.Repo{
				Name:  "foo",
				Owner: "bar",
			},
		},
	})

	ctx.TokenType = context.TokenTypeGitHub
	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, "foo", ctx.Config.Release.GitHub.Name)
	require.Equal(t, "bar", ctx.Config.Release.GitHub.Owner)
}

func TestDefaultNotAGitRepo(t *testing.T) {
	testlib.Mktmp(t)
	ctx := testctx.Wrap(t.Context(), testctx.GitHubTokenType)
	require.EqualError(t, Pipe{}.Default(ctx), "current folder is not a git repository")
	require.Empty(t, ctx.Config.Release.GitHub.String())
}

func TestDefaultGitRepoWithoutOrigin(t *testing.T) {
	testlib.Mktmp(t)
	ctx := testctx.Wrap(t.Context(), testctx.GitHubTokenType)
	testlib.GitInit(t)
	require.EqualError(t, Pipe{}.Default(ctx), "no remote configured to list refs from")
	require.Empty(t, ctx.Config.Release.GitHub.String())
}

func TestDefaultNotAGitRepoSnapshot(t *testing.T) {
	testlib.Mktmp(t)
	ctx := testctx.Wrap(t.Context(), testctx.GitHubTokenType, testctx.Snapshot)
	require.NoError(t, Pipe{}.Default(ctx))
	require.Empty(t, ctx.Config.Release.GitHub.String())
}

func TestDefaultGitRepoWithoutRemote(t *testing.T) {
	testlib.Mktmp(t)
	ctx := testctx.Wrap(t.Context(), testctx.GitHubTokenType)
	require.Error(t, Pipe{}.Default(ctx))
	require.Empty(t, ctx.Config.Release.GitHub.String())
}

func TestDefaultMultipleReleasesDefined(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Release: config.Release{
			GitHub: config.Repo{
				Owner: "githubName",
				Name:  "githubName",
			},
			GitLab: config.Repo{
				Owner: "gitlabOwner",
				Name:  "gitlabName",
			},
			Gitea: config.Repo{
				Owner: "giteaOwner",
				Name:  "giteaName",
			},
		},
	})

	require.EqualError(t, Pipe{}.Default(ctx), ErrMultipleReleases.Error())
}

func TestSkip(t *testing.T) {
	t.Run("skip", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{
				Disable: "true",
			},
		})

		b, err := Pipe{}.Skip(ctx)
		require.NoError(t, err)
		require.True(t, b)
	})

	t.Run("skip tmpl", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Env: []string{"FOO=true"},
			Release: config.Release{
				Disable: "{{ .Env.FOO }}",
			},
		})

		b, err := Pipe{}.Skip(ctx)
		require.NoError(t, err)
		require.True(t, b)
	})

	t.Run("tmpl err", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{
				Disable: "{{ .Env.FOO }}",
			},
		})

		_, err := Pipe{}.Skip(ctx)
		require.Error(t, err)
	})

	t.Run("skip upload", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Env: []string{"FOO=true"},
			Release: config.Release{
				SkipUpload: "{{ .Env.FOO }}",
			},
		})

		ctx.Artifacts.Add(&artifact.Artifact{
			Name: "a",
			Path: "./doc.go",
			Type: artifact.UploadableFile,
		})
		client := &client.Mock{}
		testlib.AssertSkipped(t, doPublish(ctx, client))
		require.True(t, client.CreatedRelease)
		require.True(t, client.ReleasePublished)
		require.False(t, client.UploadedFile)
	})

	t.Run("skip upload tmpl", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{
				SkipUpload: "true",
			},
		})

		ctx.Artifacts.Add(&artifact.Artifact{
			Name: "a",
			Path: "./doc.go",
			Type: artifact.UploadableFile,
		})
		client := &client.Mock{}
		testlib.AssertSkipped(t, doPublish(ctx, client))
		require.True(t, client.CreatedRelease)
		require.True(t, client.ReleasePublished)
		require.False(t, client.UploadedFile)
	})

	t.Run("dont skip", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context())
		ctx.Artifacts.Add(&artifact.Artifact{
			Name: "a",
			Path: "./doc.go",
			Type: artifact.UploadableFile,
		})

		client := &client.Mock{}
		require.NoError(t, doPublish(ctx, client))
		require.True(t, client.CreatedRelease)
		require.True(t, client.ReleasePublished)
		require.True(t, client.UploadedFile)
	})
}

type orderedReleaseClient struct {
	*client.Mock
	events *[]string
}

func (c *orderedReleaseClient) CreateRelease(ctx *context.Context, body string) (string, error) {
	*c.events = append(*c.events, "create")
	return c.Mock.CreateRelease(ctx, body)
}

func (c *orderedReleaseClient) Upload(ctx *context.Context, releaseID string, a *artifact.Artifact) error {
	c.Lock.Lock()
	*c.events = append(*c.events, "upload:"+a.Name)
	c.Lock.Unlock()
	return c.Mock.Upload(ctx, releaseID, a)
}

func (c *orderedReleaseClient) PublishRelease(ctx *context.Context, releaseID string) error {
	*c.events = append(*c.events, "publish")
	return c.Mock.PublishRelease(ctx, releaseID)
}

type hookCreateReleaseClient struct {
	*client.Mock
	onCreate func() error
}

func (c *hookCreateReleaseClient) CreateRelease(ctx *context.Context, body string) (string, error) {
	id, err := c.Mock.CreateRelease(ctx, body)
	if err != nil {
		return "", err
	}
	if c.onCreate != nil {
		if err := c.onCreate(); err != nil {
			return "", err
		}
	}
	return id, nil
}

func makePackslipArchive(t *testing.T, dir, name, id string, data []byte) *artifact.Artifact {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(p, data, 0o644))
	return &artifact.Artifact{
		Type: artifact.UploadableArchive,
		Name: name,
		Path: p,
		Extra: map[string]any{
			artifact.ExtraID:     id,
			artifact.ExtraFormat: "tar.gz",
		},
		ArchiveOutput: &artifact.ArchiveOutput{
			Members: []artifact.ArchiveMember{{
				GOOS:      "linux",
				Target:    artifact.GoTarget{GOARCH: "amd64"},
				EntryName: "tool",
			}},
		},
	}
}

func TestDoPublishPackslipOrderingAndEndToEnd(t *testing.T) {
	dist := t.TempDir()
	selected := makePackslipArchive(t, dist, "tool_linux_amd64.tar.gz", "cli", []byte("archive-bytes"))
	excluded := makePackslipArchive(t, dist, "other_linux_amd64.tar.gz", "other", []byte("other-bytes"))
	checksumPath := filepath.Join(dist, "checksums.txt")
	require.NoError(t, os.WriteFile(checksumPath, []byte("stale-checksums\n"), 0o644))

	summaryPath := filepath.Join(t.TempDir(), "summary.md")
	t.Setenv("GITHUB_STEP_SUMMARY", summaryPath)

	var events []string
	finalChecksums := []byte("refreshed-checksums\n")
	finalSum := sha256.Sum256(finalChecksums)
	checksumArt := &artifact.Artifact{
		Type: artifact.Checksum,
		Name: "checksums.txt",
		Path: checksumPath,
		Extra: map[string]any{
			artifact.ExtraRefresh: func() error {
				events = append(events, "refresh")
				return os.WriteFile(checksumPath, finalChecksums, 0o644)
			},
		},
	}

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		Release: config.Release{
			GitHub: config.Repo{Owner: "acme", Name: "tool"},
			IDs:    []string{"cli"},
		},
		Packslips: []config.Packslip{{}},
	}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
	ctx.Artifacts.Add(selected)
	ctx.Artifacts.Add(excluded)
	ctx.Artifacts.Add(checksumArt)

	var seenUploads []string
	var seenChecksumDigest string
	stubPublish := func(ctx *context.Context, _ []packslip.ActiveEntry, uploads []*artifact.Artifact) ([]*artifact.Artifact, error) {
		events = append(events, "packslip")
		for _, a := range uploads {
			seenUploads = append(seenUploads, a.Name)
			if a.Name == checksumArt.Name {
				data, err := os.ReadFile(a.Path)
				require.NoError(t, err)
				sum := sha256.Sum256(data)
				seenChecksumDigest = hex.EncodeToString(sum[:])
			}
		}
		bundlePath := filepath.Join(ctx.Config.Dist, "packslip.sigstore.json")
		require.NoError(t, os.WriteFile(bundlePath, []byte(`{"bundle":true}`), 0o644))
		return []*artifact.Artifact{{
			Type: artifact.UploadableFile,
			Name: "packslip.sigstore.json",
			Path: bundlePath,
		}}, nil
	}

	mockClient := &client.Mock{}
	cl := &orderedReleaseClient{Mock: mockClient, events: &events}
	require.NoError(t, doPublishWithPackslip(ctx, cl, stubPublish))

	require.ElementsMatch(t, []string{"tool_linux_amd64.tar.gz", "checksums.txt"}, seenUploads)
	require.Equal(t, hex.EncodeToString(finalSum[:]), seenChecksumDigest)
	require.GreaterOrEqual(t, len(events), 6)
	require.Equal(t, "refresh", events[0])
	require.Equal(t, "packslip", events[1])
	require.Equal(t, "create", events[2])
	require.Equal(t, "publish", events[len(events)-1])

	require.ElementsMatch(t, []string{"tool_linux_amd64.tar.gz", "checksums.txt", "packslip.sigstore.json"}, mockClient.UploadedFileNames)
	// Bundle must never be added to ctx.Artifacts (so it stays out of artifacts.json).
	for _, a := range ctx.Artifacts.List() {
		require.NotEqual(t, "packslip.sigstore.json", a.Name)
	}
	summaryBytes, err := os.ReadFile(summaryPath)
	require.NoError(t, err)
	require.Contains(t, string(summaryBytes), "3 assets")
}

func TestDoPublishPackslipChecksumStability(t *testing.T) {
	dist := t.TempDir()
	externalDir := t.TempDir()
	externalSameBase := filepath.Join(externalDir, "notes.txt")
	require.NoError(t, os.WriteFile(externalSameBase, []byte("external-notes"), 0o644))
	distNotes := filepath.Join(dist, "notes.txt")
	require.NoError(t, os.WriteFile(distNotes, []byte("dist-notes"), 0o644))
	metaPath := filepath.Join(dist, "metadata.json")
	require.NoError(t, os.WriteFile(metaPath, []byte(`{"meta":true}`), 0o644))

	archive := makePackslipArchive(t, dist, "tool_linux_amd64.tar.gz", "default", []byte("archive-bytes"))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		Checksum: config.Checksum{
			NameTemplate: "checksums.txt",
			Algorithm:    "sha256",
		},
		Release: config.Release{
			GitHub: config.Repo{Owner: "acme", Name: "tool"},
			ExtraFiles: []config.ExtraFile{
				{Glob: filepath.ToSlash(filepath.Join(dist, "notes.txt"))},
				{Glob: filepath.ToSlash(externalSameBase), NameTemplate: "external_notes.txt"},
				{Glob: filepath.ToSlash(filepath.Join(dist, "*.json")), NameTemplate: "meta.json"},
			},
		},
		Packslips: []config.Packslip{{}},
	}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
	ctx.Artifacts.Add(archive)
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.Metadata,
		Name: "metadata.json",
		Path: metaPath,
	})

	require.NoError(t, checksums.Pipe{}.Run(ctx))
	checksumList := ctx.Artifacts.Filter(artifact.ByType(artifact.Checksum)).List()
	require.Len(t, checksumList, 1)
	checksumArt := checksumList[0]
	beforeChecksum, err := os.ReadFile(checksumArt.Path)
	require.NoError(t, err)

	sigPath := checksumArt.Path + ".sig"
	require.NoError(t, os.WriteFile(sigPath, beforeChecksum, 0o644))
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.Signature,
		Name: checksumArt.Name + ".sig",
		Path: sigPath,
	})

	stubPublish := func(ctx *context.Context, _ []packslip.ActiveEntry, _ []*artifact.Artifact) ([]*artifact.Artifact, error) {
		bundlePath := filepath.Join(ctx.Config.Dist, "packslip.sigstore.json")
		require.NoError(t, os.WriteFile(bundlePath, []byte(`{"bundle":true}`), 0o644))
		return []*artifact.Artifact{{
			Type: artifact.UploadableFile,
			Name: "packslip.sigstore.json",
			Path: bundlePath,
		}}, nil
	}

	cl := &client.Mock{}
	require.NoError(t, doPublishWithPackslip(ctx, cl, stubPublish))

	afterChecksum, err := os.ReadFile(checksumArt.Path)
	require.NoError(t, err)
	require.Equal(t, beforeChecksum, afterChecksum)
	afterSig, err := os.ReadFile(sigPath)
	require.NoError(t, err)
	require.Equal(t, beforeChecksum, afterSig)
	require.NotContains(t, string(afterChecksum), "packslip.sigstore.json")
	require.ElementsMatch(t, []string{
		"tool_linux_amd64.tar.gz",
		"checksums.txt",
		"checksums.txt.sig",
		"notes.txt",
		"external_notes.txt",
		"meta.json",
		"packslip.sigstore.json",
	}, cl.UploadedFileNames)
}

func TestDoPublishPackslipDockerDigestCollision(t *testing.T) {
	t.Run("docker digest targeting packslip.sigstore.json fails before OIDC and CreateRelease", func(t *testing.T) {
		dist := t.TempDir()
		archive := makePackslipArchive(t, dist, "tool_linux_amd64.tar.gz", "default", []byte("archive-bytes"))
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			DockerDigest: config.DockerDigest{
				NameTemplate: "packslip.sigstore.json",
			},
			Release: config.Release{
				GitHub: config.Repo{Owner: "acme", Name: "tool"},
			},
			Packslips: []config.Packslip{{}},
		}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
		ctx.Artifacts.Add(archive)

		// dockerdigest.Pipe writes even with zero images.
		require.NoError(t, dockerdigest.Pipe{}.Publish(ctx))

		cl := &client.Mock{}
		err := doPublish(ctx, cl)
		require.ErrorContains(t, err, "already exists")
		require.False(t, cl.CreatedRelease)
	})

	t.Run("renamed docker digest extra colliding with packslip.sigstore.json fails before OIDC and CreateRelease", func(t *testing.T) {
		dist := t.TempDir()
		archive := makePackslipArchive(t, dist, "tool_linux_amd64.tar.gz", "default", []byte("archive-bytes"))
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			DockerDigest: config.DockerDigest{
				NameTemplate: "digests.txt",
			},
			Release: config.Release{
				GitHub: config.Repo{Owner: "acme", Name: "tool"},
				ExtraFiles: []config.ExtraFile{{
					Glob:         filepath.ToSlash(filepath.Join(dist, "digests.txt")),
					NameTemplate: "packslip.sigstore.json",
				}},
			},
			Packslips: []config.Packslip{{}},
		}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
		ctx.Artifacts.Add(archive)

		require.NoError(t, dockerdigest.Pipe{}.Publish(ctx))

		cl := &client.Mock{}
		err := doPublish(ctx, cl)
		require.ErrorContains(t, err, "conflicts with")
		require.False(t, cl.CreatedRelease)
	})
}

func TestDoPublishPackslipLateDigestExtra(t *testing.T) {
	dist := t.TempDir()
	archive := makePackslipArchive(t, dist, "tool_linux_amd64.tar.gz", "default", []byte("archive-bytes"))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		DockerDigest: config.DockerDigest{
			NameTemplate: "digests.txt",
		},
		Release: config.Release{
			GitHub: config.Repo{Owner: "acme", Name: "tool"},
			ExtraFiles: []config.ExtraFile{{
				Glob: filepath.ToSlash(filepath.Join(dist, "*.txt")),
			}},
		},
		Packslips: []config.Packslip{{}},
	}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
	ctx.Artifacts.Add(archive)

	require.NoError(t, dockerdigest.Pipe{}.Publish(ctx))

	var subjects []*artifact.Artifact
	stubPublish := func(ctx *context.Context, _ []packslip.ActiveEntry, uploads []*artifact.Artifact) ([]*artifact.Artifact, error) {
		for _, a := range uploads {
			if (a.Type == artifact.UploadableArchive || a.Type == artifact.UploadableBinary) && a.ArchiveOutput != nil {
				subjects = append(subjects, a)
			}
		}
		bundlePath := filepath.Join(ctx.Config.Dist, "packslip.sigstore.json")
		require.NoError(t, os.WriteFile(bundlePath, []byte(`{"bundle":true}`), 0o644))
		return []*artifact.Artifact{{
			Type: artifact.UploadableFile,
			Name: "packslip.sigstore.json",
			Path: bundlePath,
		}}, nil
	}

	cl := &client.Mock{}
	require.NoError(t, doPublishWithPackslip(ctx, cl, stubPublish))
	require.Len(t, subjects, 1)
	require.Equal(t, "tool_linux_amd64.tar.gz", subjects[0].Name)
	require.ElementsMatch(t, []string{
		"tool_linux_amd64.tar.gz",
		"digests.txt",
		"packslip.sigstore.json",
	}, cl.UploadedFileNames)
}

func TestDoPublishPackslipExtraFilePlan(t *testing.T) {
	stubPublish := func(ctx *context.Context, _ []packslip.ActiveEntry, _ []*artifact.Artifact) ([]*artifact.Artifact, error) {
		bundlePath := filepath.Join(ctx.Config.Dist, "packslip.sigstore.json")
		if err := os.WriteFile(bundlePath, []byte(`{"bundle":true}`), 0o644); err != nil {
			return nil, err
		}
		return []*artifact.Artifact{{
			Type: artifact.UploadableFile,
			Name: "packslip.sigstore.json",
			Path: bundlePath,
		}}, nil
	}

	count := func(names []string, target string) int {
		return len(slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n != target }))
	}

	t.Run("broad glob repeating registered upload collapses same physical file", func(t *testing.T) {
		dist := t.TempDir()
		archive := makePackslipArchive(t, dist, "tool_linux_amd64.tar.gz", "default", []byte("archive"))
		notesPath := filepath.Join(dist, "notes.txt")
		require.NoError(t, os.WriteFile(notesPath, []byte("notes"), 0o644))

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Release: config.Release{
				GitHub: config.Repo{Owner: "acme", Name: "tool"},
				ExtraFiles: []config.ExtraFile{
					{Glob: filepath.ToSlash(filepath.Join(dist, "*"))},
					{Glob: filepath.ToSlash(notesPath), NameTemplate: " notes.txt"},
				},
			},
			Packslips: []config.Packslip{{}},
		}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
		ctx.Artifacts.Add(archive)
		ctx.Artifacts.Add(&artifact.Artifact{
			Type: artifact.UploadableFile,
			Name: "notes.txt",
			Path: notesPath,
		})

		cl := &client.Mock{}
		require.NoError(t, doPublishWithPackslip(ctx, cl, stubPublish))
		require.Equal(t, 1, count(cl.UploadedFileNames, "tool_linux_amd64.tar.gz"))
		require.Equal(t, 1, count(cl.UploadedFileNames, "notes.txt"))
		require.Equal(t, 1, count(cl.UploadedFileNames, "packslip.sigstore.json"))
	})

	t.Run("intentional rename of registered upload keeps both", func(t *testing.T) {
		dist := t.TempDir()
		archive := makePackslipArchive(t, dist, "tool_linux_amd64.tar.gz", "default", []byte("archive"))
		metaPath := filepath.Join(dist, "metadata.json")
		require.NoError(t, os.WriteFile(metaPath, []byte(`{}`), 0o644))

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Release: config.Release{
				GitHub:      config.Repo{Owner: "acme", Name: "tool"},
				IncludeMeta: true,
				ExtraFiles: []config.ExtraFile{{
					Glob:         filepath.ToSlash(filepath.Join(dist, "*.json")),
					NameTemplate: "meta.json",
				}},
			},
			Packslips: []config.Packslip{{}},
		}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
		ctx.Artifacts.Add(archive)
		ctx.Artifacts.Add(&artifact.Artifact{
			Type: artifact.Metadata,
			Name: "metadata.json",
			Path: metaPath,
		})

		cl := &client.Mock{}
		require.NoError(t, doPublishWithPackslip(ctx, cl, stubPublish))
		require.ElementsMatch(t, []string{
			"tool_linux_amd64.tar.gz",
			"metadata.json",
			"meta.json",
			"packslip.sigstore.json",
		}, cl.UploadedFileNames)
	})

	t.Run("different files sharing upload name fail before signing and CreateRelease", func(t *testing.T) {
		dist := t.TempDir()
		archive := makePackslipArchive(t, dist, "tool_linux_amd64.tar.gz", "default", []byte("archive"))
		first := filepath.Join(t.TempDir(), "first.json")
		second := filepath.Join(t.TempDir(), "second.json")
		require.NoError(t, os.WriteFile(first, []byte("first"), 0o644))
		require.NoError(t, os.WriteFile(second, []byte("second"), 0o644))

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Release: config.Release{
				GitHub: config.Repo{Owner: "acme", Name: "tool"},
				ExtraFiles: []config.ExtraFile{
					{Glob: filepath.ToSlash(first), NameTemplate: "notes.json"},
					{Glob: filepath.ToSlash(second), NameTemplate: " notes.json"},
				},
			},
			Packslips: []config.Packslip{{}},
		}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
		ctx.Artifacts.Add(archive)

		packslipCalled := false
		cl := &client.Mock{}
		err := doPublishWithPackslip(ctx, cl, func(*context.Context, []packslip.ActiveEntry, []*artifact.Artifact) ([]*artifact.Artifact, error) {
			packslipCalled = true
			return nil, nil
		})
		require.ErrorContains(t, err, `multiple files have the same upload name "notes.json"`)
		require.False(t, packslipCalled)
		require.False(t, cl.CreatedRelease)
	})

	t.Run("distinct extra files with identical name_template fail before signing and CreateRelease", func(t *testing.T) {
		dist := t.TempDir()
		archive := makePackslipArchive(t, dist, "tool_linux_amd64.tar.gz", "cli", []byte("archive-bytes"))
		first := filepath.Join(t.TempDir(), "first.json")
		second := filepath.Join(t.TempDir(), "second.json")
		require.NoError(t, os.WriteFile(first, []byte("first"), 0o644))
		require.NoError(t, os.WriteFile(second, []byte("second"), 0o644))

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Release: config.Release{
				GitHub: config.Repo{Owner: "acme", Name: "tool"},
				ExtraFiles: []config.ExtraFile{
					{Glob: filepath.ToSlash(first), NameTemplate: "notes.json"},
					{Glob: filepath.ToSlash(second), NameTemplate: "notes.json"},
				},
			},
			Packslips: []config.Packslip{{}},
		}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
		ctx.Artifacts.Add(archive)

		packslipCalled := false
		cl := &client.Mock{}
		err := doPublishWithPackslip(ctx, cl, func(*context.Context, []packslip.ActiveEntry, []*artifact.Artifact) ([]*artifact.Artifact, error) {
			packslipCalled = true
			return nil, nil
		})
		require.ErrorContains(t, err, `multiple files have the same upload name "notes.json"`)
		require.False(t, packslipCalled)
		require.False(t, cl.CreatedRelease)
	})

	t.Run("renamed glob matching multiple files stays ambiguous", func(t *testing.T) {
		dist := t.TempDir()
		for _, name := range []string{"checksums.txt", "notes.txt"} {
			p := filepath.Join(dist, name)
			require.NoError(t, os.WriteFile(p, []byte(name), 0o644))
		}
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Release: config.Release{
				GitHub: config.Repo{Owner: "acme", Name: "tool"},
				ExtraFiles: []config.ExtraFile{{
					Glob:         filepath.ToSlash(filepath.Join(dist, "*.txt")),
					NameTemplate: "sums.txt",
				}},
			},
			Packslips: []config.Packslip{{}},
		}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))

		cl := &client.Mock{}
		err := doPublishWithPackslip(ctx, cl, stubPublish)
		require.ErrorContains(t, err, "glob matches multiple files")
		require.False(t, cl.CreatedRelease)
	})
}

func TestDoPublishPackslipGuards(t *testing.T) {
	t.Run("release.skip_upload true skips packslip and extras", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{
				GitHub:     config.Repo{Owner: "acme", Name: "tool"},
				SkipUpload: "true",
				ExtraFiles: []config.ExtraFile{{Glob: "{{ .BrokenExtra }}"}},
			},
			Packslips: []config.Packslip{{Disable: "{{ .BrokenPackslip }}"}},
		}, testctx.GitHubTokenType)

		packslipCalled := false
		cl := &client.Mock{}
		err := doPublishWithPackslip(ctx, cl, func(*context.Context, []packslip.ActiveEntry, []*artifact.Artifact) ([]*artifact.Artifact, error) {
			packslipCalled = true
			return nil, nil
		})
		require.True(t, pipe.IsSkip(err))
		require.False(t, packslipCalled)
		require.True(t, cl.CreatedRelease)
		require.True(t, cl.ReleasePublished)
	})

	t.Run("extra with GitHub-rewritable name fails before OIDC and CreateRelease", func(t *testing.T) {
		dist := t.TempDir()
		archive := makePackslipArchive(t, dist, "tool_linux_amd64.tar.gz", "cli", []byte("archive-bytes"))
		extraPath := filepath.Join(t.TempDir(), "notes.json")
		require.NoError(t, os.WriteFile(extraPath, []byte("extra"), 0o644))

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Release: config.Release{
				GitHub: config.Repo{Owner: "acme", Name: "tool"},
				ExtraFiles: []config.ExtraFile{{
					Glob:         filepath.ToSlash(extraPath),
					NameTemplate: "packslip sigstore json",
				}},
			},
			Packslips: []config.Packslip{{}},
		}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
		ctx.Artifacts.Add(archive)

		cl := &client.Mock{}
		err := doPublish(ctx, cl)
		require.ErrorContains(t, err, "packslip sigstore json")
		require.False(t, cl.CreatedRelease)
	})

	t.Run("disabled packslip keeps post-CreateRelease skip_upload timing", func(t *testing.T) {
		t.Run("false to true skips uploads", func(t *testing.T) {
			dist := t.TempDir()
			archive := makePackslipArchive(t, dist, "tool_linux_amd64.tar.gz", "cli", []byte("archive-bytes"))
			flagFile := filepath.Join(t.TempDir(), "skip.txt")
			require.NoError(t, os.WriteFile(flagFile, []byte("false"), 0o644))

			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist: dist,
				Release: config.Release{
					GitHub:     config.Repo{Owner: "acme", Name: "tool"},
					SkipUpload: fmt.Sprintf(`{{ readFile %q }}`, flagFile),
				},
				Packslips: []config.Packslip{{Disable: "true"}},
			}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
			ctx.Artifacts.Add(archive)

			cl := &hookCreateReleaseClient{
				Mock: &client.Mock{},
				onCreate: func() error {
					return os.WriteFile(flagFile, []byte("true"), 0o644)
				},
			}
			err := doPublish(ctx, cl)
			require.True(t, pipe.IsSkip(err))
			require.True(t, cl.CreatedRelease)
			require.True(t, cl.ReleasePublished)
			require.Empty(t, cl.UploadedFileNames)
		})

		t.Run("true to false uploads assets", func(t *testing.T) {
			dist := t.TempDir()
			archive := makePackslipArchive(t, dist, "tool_linux_amd64.tar.gz", "cli", []byte("archive-bytes"))
			flagFile := filepath.Join(t.TempDir(), "skip.txt")
			require.NoError(t, os.WriteFile(flagFile, []byte("true"), 0o644))

			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist: dist,
				Release: config.Release{
					GitHub:     config.Repo{Owner: "acme", Name: "tool"},
					SkipUpload: fmt.Sprintf(`{{ readFile %q }}`, flagFile),
				},
				Packslips: []config.Packslip{{Disable: "true"}},
			}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
			ctx.Artifacts.Add(archive)

			cl := &hookCreateReleaseClient{
				Mock: &client.Mock{},
				onCreate: func() error {
					return os.WriteFile(flagFile, []byte("false"), 0o644)
				},
			}
			require.NoError(t, doPublish(ctx, cl))
			require.True(t, cl.CreatedRelease)
			require.True(t, cl.ReleasePublished)
			require.Equal(t, []string{"tool_linux_amd64.tar.gz"}, cl.UploadedFileNames)
		})
	})

	t.Run("enabled packslip does not upload without bundle when skip_upload flips true to false", func(t *testing.T) {
		dist := t.TempDir()
		archive := makePackslipArchive(t, dist, "tool_linux_amd64.tar.gz", "cli", []byte("archive-bytes"))
		flagFile := filepath.Join(t.TempDir(), "skip.txt")
		require.NoError(t, os.WriteFile(flagFile, []byte("true"), 0o644))

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Release: config.Release{
				GitHub:     config.Repo{Owner: "acme", Name: "tool"},
				SkipUpload: fmt.Sprintf(`{{ readFile %q }}`, flagFile),
			},
			Packslips: []config.Packslip{{}},
		}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
		ctx.Artifacts.Add(archive)

		packslipCalled := false
		cl := &hookCreateReleaseClient{
			Mock: &client.Mock{},
			onCreate: func() error {
				return os.WriteFile(flagFile, []byte("false"), 0o644)
			},
		}
		err := doPublishWithPackslip(ctx, cl, func(*context.Context, []packslip.ActiveEntry, []*artifact.Artifact) ([]*artifact.Artifact, error) {
			packslipCalled = true
			return nil, nil
		})
		require.True(t, pipe.IsSkip(err))
		require.False(t, packslipCalled)
		require.True(t, cl.CreatedRelease)
		require.True(t, cl.ReleasePublished)
		require.Empty(t, cl.UploadedFileNames)
	})

	t.Run("enabled packslip does not upload without bundle when skip_upload flips error to false", func(t *testing.T) {
		dist := t.TempDir()
		archive := makePackslipArchive(t, dist, "tool_linux_amd64.tar.gz", "cli", []byte("archive-bytes"))
		flagFile := filepath.Join(t.TempDir(), "skip.txt")

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Release: config.Release{
				GitHub:     config.Repo{Owner: "acme", Name: "tool"},
				SkipUpload: fmt.Sprintf(`{{ mustReadFile %q }}`, flagFile),
			},
			Packslips: []config.Packslip{{}},
		}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
		ctx.Artifacts.Add(archive)

		packslipCalled := false
		cl := &hookCreateReleaseClient{
			Mock: &client.Mock{},
			onCreate: func() error {
				return os.WriteFile(flagFile, []byte("false"), 0o644)
			},
		}
		err := doPublishWithPackslip(ctx, cl, func(*context.Context, []packslip.ActiveEntry, []*artifact.Artifact) ([]*artifact.Artifact, error) {
			packslipCalled = true
			return nil, nil
		})
		require.True(t, pipe.IsSkip(err))
		require.False(t, packslipCalled)
		require.True(t, cl.CreatedRelease)
		require.True(t, cl.ReleasePublished)
		require.Empty(t, cl.UploadedFileNames)
	})

	t.Run("invalid release.skip_upload template retains post-CreateRelease timing", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{
				GitHub:     config.Repo{Owner: "acme", Name: "tool"},
				SkipUpload: "{{ .BadSkipUpload }}",
			},
			Packslips: []config.Packslip{{Disable: "{{ .BrokenPackslip }}"}},
		}, testctx.GitHubTokenType)

		cl := &client.Mock{}
		err := doPublishWithPackslip(ctx, cl, packslip.Publish)
		require.ErrorContains(t, err, "BadSkipUpload")
		require.True(t, cl.CreatedRelease)
		require.False(t, cl.ReleasePublished)
	})

	t.Run("skip packslip, skip publish, and snapshot do not evaluate packslip config", func(t *testing.T) {
		for name, opt := range map[string]testctx.Opt{
			"skip packslip": testctx.Skip(skips.Packslip),
			"skip publish":  testctx.Skip(skips.Publish),
			"snapshot":      testctx.Snapshot,
		} {
			t.Run(name, func(t *testing.T) {
				ctx := testctx.WrapWithCfg(t.Context(), config.Project{
					Release: config.Release{
						GitHub: config.Repo{Owner: "acme", Name: "tool"},
					},
					Packslips: []config.Packslip{{Disable: "{{ .BrokenPackslip }}"}},
				}, testctx.GitHubTokenType, opt)

				packslipCalled := false
				cl := &client.Mock{}
				err := doPublishWithPackslip(ctx, cl, func(*context.Context, []packslip.ActiveEntry, []*artifact.Artifact) ([]*artifact.Artifact, error) {
					packslipCalled = true
					return nil, nil
				})
				require.NoError(t, err)
				require.False(t, packslipCalled)
				require.True(t, cl.CreatedRelease)
			})
		}
	})

	t.Run("valid first entry and invalid second entry fail before CreateRelease", func(t *testing.T) {
		dist := t.TempDir()
		foo := makePackslipArchive(t, dist, "foo_linux_amd64.tar.gz", "foo", []byte("foo-bytes"))
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Release: config.Release{
				GitHub: config.Repo{Owner: "acme", Name: "tools"},
			},
			Packslips: []config.Packslip{
				{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
				{Project: "github.com/acme/tools/bar", IDs: []string{"missing"}},
			},
		}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
		ctx.Artifacts.Add(foo)

		cl := &client.Mock{}
		err := doPublish(ctx, cl)
		require.ErrorContains(t, err, "packslips[1]")
		require.ErrorContains(t, err, "missing")
		require.False(t, cl.CreatedRelease)
	})

	t.Run("non-root monorepo bundle collision with late digest, extra, or existing dist fails before CreateRelease", func(t *testing.T) {
		t.Run("docker digest targeting packslip.foo.sigstore.json", func(t *testing.T) {
			dist := t.TempDir()
			foo := makePackslipArchive(t, dist, "foo_linux_amd64.tar.gz", "foo", []byte("foo-bytes"))
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist: dist,
				DockerDigest: config.DockerDigest{
					NameTemplate: "packslip.foo.sigstore.json",
				},
				Release: config.Release{
					GitHub: config.Repo{Owner: "acme", Name: "tools"},
				},
				Packslips: []config.Packslip{
					{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
				},
			}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
			ctx.Artifacts.Add(foo)

			require.NoError(t, dockerdigest.Pipe{}.Publish(ctx))

			cl := &client.Mock{}
			err := doPublish(ctx, cl)
			require.ErrorContains(t, err, "already exists")
			require.False(t, cl.CreatedRelease)
		})

		t.Run("extra file targeting packslip.foo.sigstore.json", func(t *testing.T) {
			dist := t.TempDir()
			foo := makePackslipArchive(t, dist, "foo_linux_amd64.tar.gz", "foo", []byte("foo-bytes"))
			extraPath := filepath.Join(t.TempDir(), "custom.json")
			require.NoError(t, os.WriteFile(extraPath, []byte("{}"), 0o644))

			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist: dist,
				Release: config.Release{
					GitHub: config.Repo{Owner: "acme", Name: "tools"},
					ExtraFiles: []config.ExtraFile{{
						Glob:         filepath.ToSlash(extraPath),
						NameTemplate: "packslip.foo.sigstore.json",
					}},
				},
				Packslips: []config.Packslip{
					{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
				},
			}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
			ctx.Artifacts.Add(foo)

			cl := &client.Mock{}
			err := doPublish(ctx, cl)
			require.ErrorContains(t, err, "conflicts with")
			require.False(t, cl.CreatedRelease)
		})

		t.Run("existing dist file matching packslip.foo.sigstore.json", func(t *testing.T) {
			dist := t.TempDir()
			foo := makePackslipArchive(t, dist, "foo_linux_amd64.tar.gz", "foo", []byte("foo-bytes"))
			require.NoError(t, os.WriteFile(filepath.Join(dist, "packslip.foo.sigstore.json"), []byte("existing"), 0o644))

			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist: dist,
				Release: config.Release{
					GitHub: config.Repo{Owner: "acme", Name: "tools"},
				},
				Packslips: []config.Packslip{
					{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
				},
			}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
			ctx.Artifacts.Add(foo)

			cl := &client.Mock{}
			err := doPublish(ctx, cl)
			require.ErrorContains(t, err, "already exists")
			require.False(t, cl.CreatedRelease)
		})
	})

	t.Run("active unsupported forge fails before CreateRelease", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Release: config.Release{
				GitHub: config.Repo{Owner: "acme", Name: "tool"},
				Gitea:  config.Repo{Owner: "acme", Name: "tool"},
			},
			Packslips: []config.Packslip{{}},
		}, testctx.GiteaTokenType)

		cl := &client.Mock{}
		err := doPublish(ctx, cl)
		require.ErrorContains(t, err, "Gitea releases are not supported")
		require.False(t, cl.CreatedRelease)
	})

	t.Run("active self-managed GitLab release fails before CreateRelease", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			GitLabURLs: config.GitLabURLs{
				API:      "https://gitlab.example.com/api/v4",
				Download: "https://gitlab.example.com",
			},
			Release: config.Release{
				GitLab: config.Repo{Owner: "acme", Name: "tool"},
			},
			Packslips: []config.Packslip{{}},
		}, testctx.GitLabTokenType)

		cl := &client.Mock{}
		err := doPublish(ctx, cl)
		require.ErrorContains(t, err, "self-managed GitLab is not supported")
		require.False(t, cl.CreatedRelease)
	})
}

func TestDoPublishPackslipMonorepoBatchEndToEnd(t *testing.T) {
	dist := t.TempDir()
	foo := makePackslipArchive(t, dist, "foo_linux_amd64.tar.gz", "foo", []byte("foo-bytes"))
	bar := makePackslipArchive(t, dist, "bar_linux_amd64.tar.gz", "bar", []byte("bar-bytes"))
	excluded := makePackslipArchive(t, dist, "baz_linux_amd64.tar.gz", "baz", []byte("baz-bytes"))
	extraPath := filepath.Join(t.TempDir(), "notes.txt")
	require.NoError(t, os.WriteFile(extraPath, []byte("release-notes"), 0o644))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		Checksum: config.Checksum{
			NameTemplate: "checksums.txt",
			Algorithm:    "sha256",
		},
		Release: config.Release{
			GitHub: config.Repo{Owner: "acme", Name: "tools"},
			IDs:    []string{"foo", "bar"},
			ExtraFiles: []config.ExtraFile{{
				Glob: filepath.ToSlash(extraPath),
			}},
		},
		Packslips: []config.Packslip{
			{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
			{Project: "github.com/acme/tools/cmd/bar", IDs: []string{"bar"}},
		},
	}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
	ctx.Artifacts.Add(foo)
	ctx.Artifacts.Add(bar)
	ctx.Artifacts.Add(excluded)

	require.NoError(t, checksums.Pipe{}.Run(ctx))
	checksumArt := ctx.Artifacts.Filter(artifact.ByType(artifact.Checksum)).List()[0]
	beforeChecksum, err := os.ReadFile(checksumArt.Path)
	require.NoError(t, err)

	var events []string
	var seenUploads []string
	stubPublish := func(ctx *context.Context, _ []packslip.ActiveEntry, uploads []*artifact.Artifact) ([]*artifact.Artifact, error) {
		events = append(events, "packslip")
		for _, a := range uploads {
			seenUploads = append(seenUploads, a.Name)
		}
		var out []*artifact.Artifact
		for _, name := range []string{"packslip.foo.sigstore.json", "packslip.cmd-bar.sigstore.json"} {
			p := filepath.Join(ctx.Config.Dist, name)
			require.NoError(t, os.WriteFile(p, []byte(`{"bundle":"`+name+`"}`), 0o644))
			out = append(out, &artifact.Artifact{
				Type: artifact.UploadableFile,
				Name: name,
				Path: p,
			})
		}
		return out, nil
	}

	mockClient := &client.Mock{}
	cl := &orderedReleaseClient{Mock: mockClient, events: &events}
	require.NoError(t, doPublishWithPackslip(ctx, cl, stubPublish))

	require.ElementsMatch(t, []string{
		"foo_linux_amd64.tar.gz",
		"bar_linux_amd64.tar.gz",
		"checksums.txt",
		"notes.txt",
	}, seenUploads)
	require.Equal(t, "packslip", events[0])
	require.Equal(t, "create", events[1])
	require.Equal(t, "publish", events[len(events)-1])

	require.ElementsMatch(t, []string{
		"foo_linux_amd64.tar.gz",
		"bar_linux_amd64.tar.gz",
		"checksums.txt",
		"notes.txt",
		"packslip.foo.sigstore.json",
		"packslip.cmd-bar.sigstore.json",
	}, mockClient.UploadedFileNames)

	// Bundles must never enter ctx.Artifacts or checksums.
	for _, a := range ctx.Artifacts.List() {
		require.NotEqual(t, "packslip.foo.sigstore.json", a.Name)
		require.NotEqual(t, "packslip.cmd-bar.sigstore.json", a.Name)
	}
	afterChecksum, err := os.ReadFile(checksumArt.Path)
	require.NoError(t, err)
	require.Equal(t, beforeChecksum, afterChecksum)
}

func TestDoPublishPackslipResolvesDisableOnce(t *testing.T) {
	dist := t.TempDir()
	foo := makePackslipArchive(t, dist, "foo_linux_amd64.tar.gz", "foo", []byte("foo-bytes"))
	flagFile := filepath.Join(t.TempDir(), "disable.txt")
	require.NoError(t, os.WriteFile(flagFile, []byte("false"), 0o644))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		Release: config.Release{
			GitHub: config.Repo{Owner: "acme", Name: "tools"},
		},
		Packslips: []config.Packslip{
			{
				Disable: fmt.Sprintf(`{{ mustReadFile %q }}`, flagFile),
				Project: "github.com/acme/tools/foo",
				IDs:     []string{"missing"},
			},
		},
	}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
	ctx.Artifacts.Add(foo)

	cl := &client.Mock{}
	err := doPublishWithPackslip(ctx, cl, func(ctx *context.Context, entries []packslip.ActiveEntry, uploads []*artifact.Artifact) ([]*artifact.Artifact, error) {
		// Flip the flag file after ResolveActive and planReleaseUploads have run;
		// packslip.Publish must use the resolved entries without re-evaluating disable.
		require.NoError(t, os.WriteFile(flagFile, []byte("true"), 0o644))
		return packslip.Publish(ctx, entries, uploads)
	})
	require.ErrorContains(t, err, `packslips[0]`)
	require.ErrorContains(t, err, `match no eligible release archives`)
	require.False(t, cl.CreatedRelease)
}

func TestDoPublishPackslipLayer4PreOIDCAndIsolation(t *testing.T) {
	makeFormatArchive := func(t *testing.T, dist, name, id, format string) *artifact.Artifact {
		t.Helper()
		a := makePackslipArchive(t, dist, name, id, []byte(name))
		a.Extra[artifact.ExtraFormat] = format
		return a
	}

	t.Run("duplicate canonical format aliases fail before OIDC and CreateRelease", func(t *testing.T) {
		dist := t.TempDir()
		tarGz := makeFormatArchive(t, dist, "tool_linux_amd64.tar.gz", "cli", "tar.gz")
		tgz := makeFormatArchive(t, dist, "tool_linux_amd64.tgz", "cli", "tgz")

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Release: config.Release{
				GitHub: config.Repo{Owner: "acme", Name: "tool"},
			},
			Packslips: []config.Packslip{{}},
		}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
		ctx.Artifacts.Add(tarGz)
		ctx.Artifacts.Add(tgz)

		cl := &client.Mock{}
		err := doPublish(ctx, cl)
		require.ErrorContains(t, err, "duplicate install selector")
		require.ErrorContains(t, err, "format tar.gz")
		require.False(t, cl.CreatedRelease)
	})

	t.Run("unsupported selected archive fails before OIDC and CreateRelease", func(t *testing.T) {
		dist := t.TempDir()
		bad := makeFormatArchive(t, dist, "tool_linux_amd64.tar.bz2", "cli", "tar.bz2")

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Release: config.Release{
				GitHub: config.Repo{Owner: "acme", Name: "tool"},
			},
			Packslips: []config.Packslip{{}},
		}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
		ctx.Artifacts.Add(bad)

		cl := &client.Mock{}
		err := doPublish(ctx, cl)
		require.ErrorContains(t, err, "unsupported archive format")
		require.False(t, cl.CreatedRelease)
	})

	t.Run("filtered unsupported sibling does not fail selected alias archive", func(t *testing.T) {
		dist := t.TempDir()
		good := makeFormatArchive(t, dist, "foo_linux_amd64.tgz", "foo", "tgz")
		badSibling := makeFormatArchive(t, dist, "bar_linux_amd64.tar.bz2", "bar", "tar.bz2")

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Release: config.Release{
				GitHub: config.Repo{Owner: "acme", Name: "tools"},
			},
			Packslips: []config.Packslip{
				{Project: "github.com/acme/tools/foo", IDs: []string{"foo"}},
			},
		}, testctx.GitHubTokenType, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))
		ctx.Artifacts.Add(good)
		ctx.Artifacts.Add(badSibling)

		// Verify statement preparation succeeds for the selected entry while preserving the .tgz upload name.
		var preparedName, preparedFormat string
		cl := &client.Mock{}
		err := doPublishWithPackslip(ctx, cl, func(ctx *context.Context, _ []packslip.ActiveEntry, uploads []*artifact.Artifact) ([]*artifact.Artifact, error) {
			var candidates []packslip.StatementCandidate
			for _, u := range uploads {
				if u.Extra[artifact.ExtraID] != "foo" {
					continue
				}
				candidates = append(candidates, packslip.StatementCandidate{
					Artifact:    u,
					UploadName:  u.Name,
					DownloadURL: "https://github.com/acme/tools/releases/download/v1.2.3/" + u.Name,
				})
			}
			prepared, err := packslip.PrepareStatement(candidates)
			require.NoError(t, err)
			require.False(t, prepared.Empty())
			preparedName = candidates[0].UploadName
			preparedFormat = candidates[0].Artifact.Format()
			p := filepath.Join(ctx.Config.Dist, "packslip.foo.sigstore.json")
			require.NoError(t, os.WriteFile(p, []byte(`{"bundle":"foo"}`), 0o644))
			return []*artifact.Artifact{{
				Type: artifact.UploadableFile,
				Name: "packslip.foo.sigstore.json",
				Path: p,
			}}, nil
		})
		require.NoError(t, err)
		require.Equal(t, "foo_linux_amd64.tgz", preparedName)
		require.Equal(t, "tgz", preparedFormat)
		require.ElementsMatch(t, []string{
			"foo_linux_amd64.tgz",
			"bar_linux_amd64.tar.bz2",
			"packslip.foo.sigstore.json",
		}, cl.UploadedFileNames)
	})
}

func TestRunReleaseDisable(t *testing.T) {
	t.Run("disabled release with url_template skips cleanly without evaluating template or writing bundle", func(t *testing.T) {
		dist := t.TempDir()
		a := makePackslipArchive(t, dist, "foo_linux_amd64.tar.gz", "foo", []byte("foo-bytes"))
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Release: config.Release{
				Disable: "true",
				GitHub:  config.Repo{Owner: "acme", Name: "tools"},
			},
			Packslips: []config.Packslip{{
				IDs:         []string{"foo"},
				Project:     "github.com/acme/tools/foo",
				URLTemplate: "https://dl.example.com/{{ .DoesNotExist }}",
			}},
		}, testctx.GitHubTokenType, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))
		ctx.Artifacts.Add(a)

		skip, err := Pipe{}.Skip(ctx)
		require.NoError(t, err)
		require.True(t, skip)
		require.NoFileExists(t, filepath.Join(dist, "packslip.foo.sigstore.json"))
	})

	t.Run("templated release.disable skips cleanly", func(t *testing.T) {
		for tpl, disabled := range map[string]bool{
			`{{ eq .Version "1.0.0" }}`: true,
			"{{ .IsSnapshot }}":         false,
		} {
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Release: config.Release{
					Disable: tpl,
					GitHub:  config.Repo{Owner: "acme", Name: "tools"},
				},
				Packslips: []config.Packslip{{
					IDs:         []string{"foo"},
					Project:     "github.com/acme/tools/foo",
					URLTemplate: "https://dl.example.com/{{ .ArtifactName }}",
				}},
			}, testctx.GitHubTokenType, testctx.WithVersion("1.0.0"))
			skip, err := Pipe{}.Skip(ctx)
			require.NoError(t, err, tpl)
			require.Equal(t, disabled, skip, tpl)
		}
	})
}

func TestRunSkipUpload(t *testing.T) {
	for name, skipTpl := range map[string]string{
		"literal true":   "true",
		"templated true": `{{ eq .Version "1.0.0" }}`,
	} {
		t.Run(name+" with url_template skips packslip and publishes release without uploads", func(t *testing.T) {
			dist := t.TempDir()
			a := makePackslipArchive(t, dist, "foo_linux_amd64.tar.gz", "foo", []byte("foo-bytes"))
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist: dist,
				Release: config.Release{
					SkipUpload: skipTpl,
					GitHub:     config.Repo{Owner: "acme", Name: "tools"},
					ExtraFiles: []config.ExtraFile{{Glob: filepath.Join(t.TempDir(), "missing.txt")}},
				},
				Packslips: []config.Packslip{{
					IDs:         []string{"foo"},
					Project:     "github.com/acme/tools/foo",
					URLTemplate: "https://dl.example.com/{{ .MalformedTemplateVar }}",
				}},
			}, testctx.GitHubTokenType, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))
			ctx.Artifacts.Add(a)

			cl := &client.Mock{}
			packslipCalled := false
			err := doPublishWithPackslip(ctx, cl, func(*context.Context, []packslip.ActiveEntry, []*artifact.Artifact) ([]*artifact.Artifact, error) {
				packslipCalled = true
				return nil, errors.New("unexpected packslip call")
			})
			testlib.AssertSkipped(t, err)
			require.False(t, packslipCalled)
			require.True(t, cl.CreatedRelease)
			require.True(t, cl.ReleasePublished)
			require.Empty(t, cl.UploadedFileNames)
			require.NoFileExists(t, filepath.Join(dist, "packslip.foo.sigstore.json"))
		})
	}
}
