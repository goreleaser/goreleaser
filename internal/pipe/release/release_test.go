package release

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/client"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/checksums"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/sign"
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

// A Packslip bundle is signed after checksums. It cannot be part of those
// checksums without changing the bytes a checksum signature was made over
// during the publish-time refresh.
func TestPublishRefreshKeepsSignedChecksumStableAfterPackslip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the test signer uses cp")
	}
	// with a name_template the glob must match one file, and the bundle is a
	// second match by the time the checksums are refreshed.
	for name, nameTemplate := range map[string]string{
		"glob":         "",
		"renamed glob": "meta.json",
	} {
		t.Run(name, func(t *testing.T) {
			testPublishRefreshAfterPackslip(t, nameTemplate)
		})
	}
}

func testPublishRefreshAfterPackslip(t *testing.T, nameTemplate string) {
	t.Helper()
	distPath := t.TempDir()
	workingDir, err := os.Getwd()
	require.NoError(t, err)
	dist, err := filepath.Rel(workingDir, distPath)
	require.NoError(t, err)
	archive := filepath.Join(distPath, "tool.tar.gz")
	metadata := filepath.Join(distPath, "metadata.json")
	require.NoError(t, os.WriteFile(archive, []byte("final archive bytes"), 0o644))
	require.NoError(t, os.WriteFile(metadata, []byte(`{"metadata":true}`), 0o644))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        dist,
		ProjectName: "tool",
		Checksum: config.Checksum{
			NameTemplate: "checksums.txt",
			ExtraFiles: []config.ExtraFile{{
				Glob:         filepath.Join(dist, "*.json"),
				NameTemplate: nameTemplate,
			}},
		},
		Signs: []config.Sign{{
			Cmd:       "cp",
			Args:      []string{"$artifact", "$signature"},
			Artifacts: "checksum",
			Signature: "${artifact}.sig",
		}},
		Release: config.Release{GitHub: config.Repo{Owner: "acme", Name: "tool"}},
	}, testctx.WithCurrentTag("v1.0.0"))
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.UploadableArchive,
		Name: "tool.tar.gz",
		Path: archive,
	})
	require.NoError(t, checksums.Pipe{}.Default(ctx))
	require.NoError(t, checksums.Pipe{}.Run(ctx))
	require.NoError(t, sign.Pipe{}.Default(ctx))
	require.NoError(t, sign.Pipe{}.Run(ctx))

	checksum := ctx.Artifacts.Filter(artifact.ByType(artifact.Checksum)).List()[0]
	signature := ctx.Artifacts.Filter(artifact.ByType(artifact.Signature)).List()[0]
	before, err := os.ReadFile(checksum.Path)
	require.NoError(t, err)
	require.Equal(t, before, mustReadFile(t, signature.Path))
	extraName := "metadata.json"
	if nameTemplate != "" {
		extraName = nameTemplate
	}
	require.Contains(t, string(before), "  "+extraName+"\n")

	manifest := filepath.Join(dist, "packslip.sigstore.json")
	require.NoError(t, os.WriteFile(manifest, []byte(`{"bundle":true}`), 0o644))
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.UploadableFile,
		Name: "packslip.sigstore.json",
		Path: manifest,
		Extra: map[string]any{
			artifact.ExtraSkipChecksum: true,
		},
	})

	require.NoError(t, doPublish(ctx, &client.Mock{}))
	after, err := os.ReadFile(checksum.Path)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.Equal(t, after, mustReadFile(t, signature.Path))
	require.NotContains(t, string(after), "packslip.sigstore.json")
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return b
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

// A glob that also matches a file an earlier pipe registered for upload, such
// as a signed manifest in dist, must not upload that file twice.
func TestRunPipeExtraFileAlreadyRegistered(t *testing.T) {
	setup := func(t *testing.T, rel config.Release) (*context.Context, string) {
		t.Helper()
		distPath := t.TempDir()
		workingDir, err := os.Getwd()
		require.NoError(t, err)
		dist, err := filepath.Rel(workingDir, distPath)
		require.NoError(t, err)
		manifest := filepath.Join(distPath, "packslip.sigstore.json")
		require.NoError(t, os.WriteFile(manifest, []byte(`{"bundle":true}`), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(distPath, "metadata.json"), []byte(`{}`), 0o644))
		rel.GitHub = config.Repo{Owner: "test", Name: "test"}
		rel.ExtraFiles = []config.ExtraFile{{Glob: filepath.Join(dist, "*.json")}}
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist:    dist,
			Release: rel,
		}, testctx.WithCurrentTag("v1.0.0"))
		ctx.Artifacts.Add(&artifact.Artifact{
			Type: artifact.UploadableFile,
			Name: "packslip.sigstore.json",
			Path: manifest,
			Extra: map[string]any{
				artifact.ExtraID:           "packslip",
				artifact.ExtraSkipChecksum: true,
			},
		})
		return ctx, manifest
	}
	count := func(names []string, name string) int {
		return len(slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n != name }))
	}

	t.Run("same name and file is uploaded once", func(t *testing.T) {
		ctx, _ := setup(t, config.Release{})
		client := &client.Mock{}
		require.NoError(t, doPublish(ctx, client))
		require.Equal(t, 1, count(client.UploadedFileNames, "packslip.sigstore.json"))
		// metadata is not uploaded by default, so the glob is how it gets there.
		require.Equal(t, 1, count(client.UploadedFileNames, "metadata.json"))
	})

	t.Run("same name from another file is kept", func(t *testing.T) {
		ctx, manifest := setup(t, config.Release{})
		other := filepath.Join(t.TempDir(), "packslip.sigstore.json")
		require.NoError(t, os.WriteFile(other, []byte(`{"other":true}`), 0o644))
		ctx.Config.Release.ExtraFiles = []config.ExtraFile{{Glob: other}}
		client := &client.Mock{}
		require.NoError(t, doPublish(ctx, client))
		require.Equal(t, 2, count(client.UploadedFileNames, "packslip.sigstore.json"))
		require.NotEqual(t, manifest, other)
	})
}

// An extra file named with stray whitespace is registered under its trimmed
// name, so it is the same upload as the artifact that already has that name.
func TestRunPipeExtraFileWhitespaceAlias(t *testing.T) {
	distPath := t.TempDir()
	workingDir, err := os.Getwd()
	require.NoError(t, err)
	dist, err := filepath.Rel(workingDir, distPath)
	require.NoError(t, err)
	manifest := filepath.Join(distPath, "packslip.sigstore.json")
	require.NoError(t, os.WriteFile(manifest, []byte(`{"bundle":true}`), 0o644))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		Release: config.Release{
			GitHub: config.Repo{Owner: "test", Name: "test"},
			ExtraFiles: []config.ExtraFile{{
				Glob:         filepath.Join(dist, "packslip.sigstore.json"),
				NameTemplate: " packslip.sigstore.json",
			}},
		},
	}, testctx.WithCurrentTag("v1.0.0"))
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.UploadableFile,
		Name: "packslip.sigstore.json",
		Path: manifest,
	})

	client := &client.Mock{}
	require.NoError(t, doPublish(ctx, client))
	require.Equal(t, []string{"packslip.sigstore.json"}, client.UploadedFileNames)
}

// A broad glob with a name_template matched a single file until the packslip
// pipe registered its manifest next to it. The registered manifest must not
// make the glob ambiguous, and must not be uploaded twice. The file the glob
// names is still uploaded under that name when the release uploads it under
// its own name too, as it does with include_meta.
func TestRunPipeExtraFileNameTemplateIgnoresRegisteredManifest(t *testing.T) {
	for name, tt := range map[string]struct {
		includeMeta bool
		want        []string
	}{
		"metadata is not uploaded": {
			want: []string{"packslip.sigstore.json", "meta.json"},
		},
		"metadata is uploaded": {
			includeMeta: true,
			want:        []string{"packslip.sigstore.json", "metadata.json", "meta.json"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			distPath := t.TempDir()
			workingDir, err := os.Getwd()
			require.NoError(t, err)
			dist, err := filepath.Rel(workingDir, distPath)
			require.NoError(t, err)
			manifest := filepath.Join(distPath, "packslip.sigstore.json")
			require.NoError(t, os.WriteFile(manifest, []byte(`{"bundle":true}`), 0o644))
			metadata := filepath.Join(distPath, "metadata.json")
			require.NoError(t, os.WriteFile(metadata, []byte(`{}`), 0o644))
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist: dist,
				Release: config.Release{
					GitHub:      config.Repo{Owner: "test", Name: "test"},
					IncludeMeta: tt.includeMeta,
					ExtraFiles: []config.ExtraFile{{
						Glob:         filepath.Join(dist, "*.json"),
						NameTemplate: "meta.json",
					}},
				},
			}, testctx.WithCurrentTag("v1.0.0"))
			ctx.Artifacts.Add(&artifact.Artifact{
				Type: artifact.Metadata,
				Name: "metadata.json",
				Path: metadata,
			})
			ctx.Artifacts.Add(&artifact.Artifact{
				Type:  artifact.UploadableFile,
				Name:  "packslip.sigstore.json",
				Path:  manifest,
				Extra: map[string]any{artifact.ExtraID: artifact.PackslipID},
			})

			client := &client.Mock{}
			require.NoError(t, doPublish(ctx, client))
			require.ElementsMatch(t, tt.want, client.UploadedFileNames)
		})
	}
}

// Two files that are both uploaded already, neither of them a packslip
// manifest, make a glob with a name_template ambiguous, as they always did.
func TestRunPipeExtraFileNameTemplateRegisteredFilesStayAmbiguous(t *testing.T) {
	distPath := t.TempDir()
	workingDir, err := os.Getwd()
	require.NoError(t, err)
	dist, err := filepath.Rel(workingDir, distPath)
	require.NoError(t, err)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		Release: config.Release{
			GitHub: config.Repo{Owner: "test", Name: "test"},
			ExtraFiles: []config.ExtraFile{{
				Glob:         filepath.Join(dist, "*.txt"),
				NameTemplate: "sums.txt",
			}},
		},
	}, testctx.WithCurrentTag("v1.0.0"))
	for _, name := range []string{"checksums.txt", "notes.txt"} {
		path := filepath.Join(distPath, name)
		require.NoError(t, os.WriteFile(path, []byte(name), 0o644))
		ctx.Artifacts.Add(&artifact.Artifact{
			Type: artifact.UploadableFile,
			Name: name,
			Path: path,
		})
	}

	client := &client.Mock{}
	require.ErrorContains(t, doPublish(ctx, client), "glob matches multiple files")
	require.Empty(t, client.UploadedFileNames)
}

func TestRunPipeExtraFileUploadNameCollision(t *testing.T) {
	first := filepath.Join(t.TempDir(), "first.json")
	second := filepath.Join(t.TempDir(), "second.json")
	require.NoError(t, os.WriteFile(first, []byte("first"), 0o644))
	require.NoError(t, os.WriteFile(second, []byte("second"), 0o644))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{Release: config.Release{
		GitHub: config.Repo{Owner: "test", Name: "test"},
		ExtraFiles: []config.ExtraFile{
			{Glob: first, NameTemplate: "notes.json"},
			{Glob: second, NameTemplate: " notes.json"},
		},
	}}, testctx.WithCurrentTag("v1.0.0"))
	client := &client.Mock{}
	require.ErrorContains(t, doPublish(ctx, client), `have the same upload name "notes.json"`)
	require.False(t, client.UploadedFile)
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
