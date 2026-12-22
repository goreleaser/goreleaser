package nix

import (
	"crypto/sha256"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/client"
	"github.com/goreleaser/goreleaser/v2/internal/golden"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestContinueOnError(t *testing.T) {
	require.True(t, Pipe{}.ContinueOnError())
}

func TestString(t *testing.T) {
	require.NotEmpty(t, Pipe{}.String())
}

func TestSkip(t *testing.T) {
	t.Run("no-nix", func(t *testing.T) {
		require.True(t, Pipe{}.Skip(testctx.Wrap(t.Context())))
	})
	t.Run("skip flag", func(t *testing.T) {
		require.True(t, New().Skip(testctx.WrapWithCfg(t.Context(), config.Project{
			Nix: []config.Nix{{}},
		}, testctx.Skip(skips.Nix))))
	})
	t.Run("nix-all-good", func(t *testing.T) {
		require.False(t, New().Skip(testctx.WrapWithCfg(t.Context(), config.Project{
			Nix: []config.Nix{{}},
		})))
	})
}

func TestHasher(t *testing.T) {
	t.Run("reference vector", func(t *testing.T) {
		// produced by `nix-hash --type sha256 --flat --base32 testdata/file.bin`.
		sha, err := realHasher.Hash("./testdata/file.bin")
		require.NoError(t, err)
		require.Equal(t, "1n7yy95h81rziah4ppi64kr6fphwxjiq8cl70fpfrqvr0ml1xbcl", sha)
	})

	t.Run("all zeroes", func(t *testing.T) {
		require.Equal(t, zeroHash, nixBase32(make([]byte, sha256.Size)))
	})

	// the vectors above only emit 27 of the 32 characters; with this one, a
	// typo anywhere in the alphabet fails the test.
	t.Run("full alphabet", func(t *testing.T) {
		// printf goreleaser > f && nix-hash --type sha256 --flat --base32 f
		sum := sha256.Sum256([]byte("goreleaser"))
		require.Equal(t, "19a48kbsv6pr8x1bnbbs61f80wilnc2dcgahb70xbmb73pr0s7sk", nixBase32(sum[:]))
	})

	t.Run("missing file", func(t *testing.T) {
		_, err := realHasher.Hash("./testdata/does-not-exist.bin")
		require.Error(t, err)
	})
}

func TestRunPipe(t *testing.T) {
	for _, tt := range []struct {
		name                 string
		expectDefaultErrorIs error
		expectRunError       func(testing.TB, error)
		expectPublishErrorIs error
		nix                  config.Nix
	}{
		{
			name: "minimal",
			nix: config.Nix{
				IDs: []string{"foo"},
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name:                 "invalid license",
			expectDefaultErrorIs: errInvalidLicense,
			nix: config.Nix{
				IDs:     []string{"foo"},
				License: "mitt",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name: "deps",
			nix: config.Nix{
				IDs: []string{"foo"},
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
				Dependencies: []config.NixDependency{
					{Name: "fish"},
					{Name: "bash"},
					linuxDep("ttyd"),
					darwinDep("chromium"),
				},
			},
		},
		{
			name: "extra-install",
			nix: config.Nix{
				IDs: []string{"foo"},
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
				Dependencies: []config.NixDependency{
					{Name: "fish"},
					{Name: "bash"},
					linuxDep("ttyd"),
					darwinDep("chromium"),
				},
				ExtraInstall: "installManPage ./manpages/foo.1.gz",
			},
		},
		{
			name: "open-pr",
			nix: config.Nix{
				Name:        "foo",
				IDs:         []string{"foo"},
				Description: "my test",
				Homepage:    "https://goreleaser.com",
				License:     "mit",
				Path:        "pkgs/foo.nix",
				Repository: config.RepoRef{
					Owner:  "foo",
					Name:   "bar",
					Branch: "update-{{.Version}}",
					PullRequest: config.PullRequest{
						Enabled: true,
					},
				},
			},
		},
		{
			name: "wrapped-in-dir",
			nix: config.Nix{
				Name:        "wrapped-in-dir",
				IDs:         []string{"wrapped-in-dir"},
				Description: "my test",
				Homepage:    "https://goreleaser.com",
				License:     "mit",
				PostInstall: `
					echo "do something"
				`,
				Install: `
					mkdir -p $out/bin
					cp foo $out/bin/foo
				`,
				ExtraInstall: "installManPage ./manpages/foo.1.gz",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name: "main-program",
			nix: config.Nix{
				Name:        "main-program",
				IDs:         []string{"foo"},
				Description: "my test",
				Homepage:    "https://goreleaser.com",
				License:     "mit",
				MainProgram: "drumroll-{{ .Version }}",
				Install: `
					mkdir -p $out/bin
					cp foo $out/bin/foo
				`,
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name:           "bad-main-program-tmpl",
			expectRunError: testlib.RequireTemplateError,
			nix: config.Nix{
				Name:        "foo",
				MainProgram: "{{ .Nope }}",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name: "zip",
			nix: config.Nix{
				Name:        "foozip",
				IDs:         []string{"foo-zip"},
				Description: "my test",
				Homepage:    "https://goreleaser.com",
				License:     "mit",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name: "zip-with-dependencies",
			nix: config.Nix{
				Name:        "foozip",
				IDs:         []string{"foo-zip"},
				Description: "my test",
				Homepage:    "https://goreleaser.com",
				License:     "mit",
				Dependencies: []config.NixDependency{
					{Name: "git"},
				},
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name: "zip-and-tar",
			nix: config.Nix{
				Name:        "foozip",
				IDs:         []string{"zip-and-tar"},
				Description: "my test",
				Homepage:    "https://goreleaser.com",
				License:     "mit",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name:           "unibin",
			expectRunError: requireErrorIs(ErrMultipleArchivesSamePlatform),
			nix: config.Nix{
				Name:        "unibin",
				IDs:         []string{"unibin"},
				Description: "my test",
				Homepage:    "https://goreleaser.com",
				License:     "mit",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name: "no-archives",
			expectRunError: func(tb testing.TB, err error) {
				tb.Helper()
				var notFound errNoArchivesFound
				require.ErrorAs(tb, err, &notFound)
				require.Equal(tb, errNoArchivesFound{
					goamd64: "v2",
					ids:     []string{"nopenopenope"},
				}, notFound)
			},
			nix: config.Nix{
				Name:    "no-archives",
				IDs:     []string{"nopenopenope"},
				Goamd64: "v2",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name: "unibin-replaces",
			nix: config.Nix{
				Name:        "unibin-replaces",
				IDs:         []string{"unibin-replaces"},
				Description: "my test",
				Homepage:    "https://goreleaser.com",
				License:     "mit",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name: "partial",
			nix: config.Nix{
				Name: "partial",
				IDs:  []string{"partial"},
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name:           "no-repo-name",
			expectRunError: requireErrorIs(errNoRepoName),
			nix: config.Nix{
				Name: "doesnotmatter",
				Repository: config.RepoRef{
					Owner: "foo",
				},
			},
		},
		{
			name:           "bad-name-tmpl",
			expectRunError: testlib.RequireTemplateError,
			nix: config.Nix{
				Name: "{{ .Nope }}",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name:           "bad-description-tmpl",
			expectRunError: testlib.RequireTemplateError,
			nix: config.Nix{
				Description: "{{ .Nope }}",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name:           "bad-homepage-tmpl",
			expectRunError: testlib.RequireTemplateError,
			nix: config.Nix{
				Homepage: "{{ .Nope }}",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name:           "bad-repo-tmpl",
			expectRunError: testlib.RequireTemplateError,
			nix: config.Nix{
				Name: "doesnotmatter",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "{{ .Nope }}",
				},
			},
		},
		{
			name:           "bad-skip-upload-tmpl",
			expectRunError: testlib.RequireTemplateError,
			nix: config.Nix{
				Name:       "doesnotmatter",
				SkipUpload: "{{ .Nope }}",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name:           "bad-install-tmpl",
			expectRunError: testlib.RequireTemplateError,
			nix: config.Nix{
				Name:    "foo",
				Install: `{{.NoInstall}}`,
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name:           "bad-post-install-tmpl",
			expectRunError: testlib.RequireTemplateError,
			nix: config.Nix{
				Name:        "foo",
				PostInstall: `{{.NoPostInstall}}`,
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name:           "bad-path-tmpl",
			expectRunError: testlib.RequireTemplateError,
			nix: config.Nix{
				Name: "foo",
				Path: `{{.Foo}}/bar/foo.nix`,
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name:           "bad-release-url-tmpl",
			expectRunError: testlib.RequireTemplateError,
			nix: config.Nix{
				Name:        "foo",
				URLTemplate: "{{.BadURL}}",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name:                 "skip-upload",
			expectPublishErrorIs: errSkipUpload,
			nix: config.Nix{
				Name:       "doesnotmatter",
				SkipUpload: "true",
				IDs:        []string{"foo"},
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
		{
			name:                 "skip-upload-auto",
			expectPublishErrorIs: errSkipUploadAuto,
			nix: config.Nix{
				Name:       "doesnotmatter",
				SkipUpload: "auto",
				IDs:        []string{"foo"},
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			folder := t.TempDir()
			ctx := testctx.WrapWithCfg(t.Context(),
				config.Project{
					Dist:        folder,
					ProjectName: "foo",
					Nix:         []config.Nix{tt.nix},
				},
				testctx.WithVersion("1.2.1"),
				testctx.WithCurrentTag("v1.2.1"),
				testctx.WithSemver(1, 2, 1, "rc1"))

			createFakeArtifact := func(id, goos, goarch, goamd64, goarm, format string, extra map[string]any) {
				if goarch != "arm" {
					goarm = ""
				}
				if goarch != "amd64" {
					goamd64 = ""
				}
				name := "foo_" + goos + "_" + goarch + goamd64 + goarm + "." + format
				path := filepath.Join(folder, "dist", name)
				art := artifact.Artifact{
					Name:    name,
					Path:    path,
					Goos:    goos,
					Goarch:  goarch,
					Goarm:   goarm,
					Goamd64: goamd64,
					Type:    artifact.UploadableArchive,
					Extra: map[string]any{
						artifact.ExtraID:        id,
						artifact.ExtraFormat:    format,
						artifact.ExtraBinaries:  []string{"foo"},
						artifact.ExtraWrappedIn: "",
					},
				}
				maps.Copy(art.Extra, extra)
				ctx.Artifacts.Add(&art)
			}

			createFakeArtifact("unibin-replaces", "darwin", "all", "", "", "tar.gz", map[string]any{artifact.ExtraReplaces: true})
			createFakeArtifact("unibin", "darwin", "all", "", "", "tgz", nil)
			for _, goos := range []string{"linux", "darwin", "windows"} {
				for _, goarch := range []string{"amd64", "arm64", "386", "arm"} {
					if goos+goarch == "darwin386" {
						continue
					}
					if goarch == "amd64" {
						createFakeArtifact("partial", goos, goarch, "v1", "", "tar.xz", nil)
						createFakeArtifact("foo", goos, goarch, "v1", "", "txz", nil)
						createFakeArtifact("unibin", goos, goarch, "v1", "", "tar.zst", nil)
						if goos != "darwin" {
							createFakeArtifact("unibin-replaces", goos, goarch, "v1", "", "tzst", nil)
						}
						createFakeArtifact("wrapped-in-dir", goos, goarch, "v1", "", "tar", map[string]any{artifact.ExtraWrappedIn: "./foo_" + goarch})
						createFakeArtifact("foo-zip", goos, goarch, "v1", "", "zip", nil)
						continue
					}
					if goarch == "arm" {
						if goos != "linux" {
							continue
						}
						createFakeArtifact("foo", goos, goarch, "", "6", "tar.gz", nil)
						createFakeArtifact("foo", goos, goarch, "", "7", "tar.gz", nil)
						createFakeArtifact("foo-zip", goos, goarch, "", "", "zip", nil)
						createFakeArtifact("unibin-replaces", goos, goarch, "", "", "tar.gz", nil)
						continue
					}
					createFakeArtifact("foo", goos, goarch, "", "", "tar.gz", nil)
					createFakeArtifact("unibin", goos, goarch, "", "", "tar.gz", nil)
					if goos != "darwin" {
						createFakeArtifact("unibin-replaces", goos, goarch, "", "", "tar.gz", nil)
					}
					createFakeArtifact("wrapped-in-dir", goos, goarch, "", "", "tar.gz", map[string]any{artifact.ExtraWrappedIn: "./foo_" + goarch})
					createFakeArtifact("foo-zip", goos, goarch, "v1", "", "zip", nil)
					if goos == "darwin" {
						createFakeArtifact("zip-and-tar", goos, goarch, "v1", "", "zip", nil)
					} else {
						createFakeArtifact("zip-and-tar", goos, goarch, "v1", "", "tar.gz", nil)
					}
				}
			}

			readSummary := testlib.CaptureSummary(t)
			client := client.NewMock()
			bpipe := Pipe{
				alwaysZeroHasher{},
			}
			ppipe := Pipe{
				fakeHasher{
					"foo_linux_amd64v1.txz":     "sha1",
					"foo_linux_amd64v1.tzst":    "sha1",
					"foo_linux_amd64v1.tar.xz":  "sha1",
					"foo_linux_amd64v1.tar":     "sha1",
					"foo_linux_amd64v1.tar.gz":  "sha1",
					"foo_linux_arm64.tar.gz":    "sha2",
					"foo_darwin_amd64v1.txz":    "sha3",
					"foo_darwin_amd64v1.tar":    "sha3",
					"foo_darwin_amd64v1.tar.xz": "sha3",
					"foo_darwin_arm64.tar.gz":   "sha4",
					"foo_darwin_all.tgz":        "sha5",
					"foo_darwin_all.tar.gz":     "sha5",
					"foo_linux_arm6.tar.gz":     "sha6",
					"foo_linux_arm7.tar.gz":     "sha7",
					"foo_linux_amd64v1.zip":     "sha8",
					"foo_linux_arm64.zip":       "sha9",
					"foo_darwin_amd64v1.zip":    "sha10",
					"foo_darwin_arm64.zip":      "sha11",
					"foo_darwin_all.zip":        "sha12",
					"foo_linux_arm6.zip":        "sha13",
					"foo_linux_arm7.zip":        "sha14",
					"foo_linux_386.zip":         "sha15",
					"foo_linux_386.tar.gz":      "sha16",
					"foo_linux_arm.zip":         "sha17",
					"foo_linux_arm.tar.gz":      "sha18",
				},
			}

			// default
			if tt.expectDefaultErrorIs != nil {
				err := bpipe.Default(ctx)
				require.ErrorIs(t, err, tt.expectDefaultErrorIs)
				return
			}
			require.NoError(t, bpipe.Default(ctx))

			// run
			if tt.expectRunError != nil {
				tt.expectRunError(t, bpipe.runAll(ctx, client))
				return
			}
			require.NoError(t, bpipe.runAll(ctx, client))
			bts, err := os.ReadFile(ctx.Artifacts.Filter(artifact.ByType(artifact.Nixpkg)).Paths()[0])
			require.NoError(t, err)
			golden.RequireEqualExt(t, bts, "_build.nix")

			// publish
			if tt.expectPublishErrorIs != nil {
				err := ppipe.publishAll(ctx, client)
				require.ErrorIs(t, err, tt.expectPublishErrorIs)
				return
			}
			require.NoError(t, ppipe.publishAll(ctx, client))
			require.True(t, client.CreatedFile)
			golden.RequireEqualExt(t, []byte(client.Content), "_publish.nix")
			require.NotContains(t, client.Content, strings.Repeat("0", 52))

			if tt.nix.Repository.PullRequest.Enabled {
				require.True(t, client.OpenedPullRequest)
				require.True(t, client.SyncedFork)
				require.Contains(t, strings.Join(readSummary(), "\n"), "): https://github.com/goreleaser/goreleaser/pull/1")
			}
			if tt.nix.Path != "" {
				require.Equal(t, tt.nix.Path, client.Path)
			} else {
				if tt.nix.Name == "" {
					tt.nix.Name = "foo"
				}
				require.Equal(t, "pkgs/"+tt.nix.Name+"/default.nix", client.Path)
			}
		})
	}
}

func TestRunPipeSomeSkipped(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			Nix: []config.Nix{
				{
					// no repository.name: gets skipped.
					Name: "skipped",
				},
				{
					Name: "bar",
					IDs:  []string{"foo"},
					Repository: config.RepoRef{
						Owner: "foo",
						Name:  "bar",
					},
				},
			},
		},
		testctx.WithVersion("1.0.0"),
		testctx.WithCurrentTag("v1.0.0"),
	)

	for _, goarch := range []string{"amd64", "arm64"} {
		name := "foo_linux_" + goarch + ".tar.gz"
		path := filepath.Join(folder, "dist", name)
		ctx.Artifacts.Add(&artifact.Artifact{
			Name:   name,
			Path:   path,
			Goos:   "linux",
			Goarch: goarch,
			Type:   artifact.UploadableArchive,
			Extra: map[string]any{
				artifact.ExtraID:        "foo",
				artifact.ExtraFormat:    "tar.gz",
				artifact.ExtraBinaries:  []string{"foo"},
				artifact.ExtraWrappedIn: "",
			},
		})
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		f, err := os.Create(path)
		require.NoError(t, err)
		require.NoError(t, f.Close())
	}

	p := Pipe{alwaysZeroHasher{}}
	require.NoError(t, p.Default(ctx))
	testlib.AssertSkipped(t, p.runAll(ctx, client.NewMock()))
	require.Len(
		t,
		ctx.Artifacts.Filter(artifact.ByType(artifact.Nixpkg)).List(),
		1,
		"second nix package should have run",
	)
}

func TestPublishFormatsContent(t *testing.T) {
	testlib.SkipIfWindows(t, "nix.format won't work on Windows")

	for _, formatter := range []string{"alejandra", "nixfmt"} {
		t.Run(formatter, func(t *testing.T) {
			bin := t.TempDir()
			require.NoError(t, os.WriteFile(
				filepath.Join(bin, formatter),
				[]byte("#!/bin/sh\nprintf '\\n# formatted by "+formatter+"\\n' >> \"$1\"\n"),
				0o755,
			))
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			folder := t.TempDir()
			ctx := testctx.WrapWithCfg(
				t.Context(),
				config.Project{
					Dist:        folder,
					ProjectName: "foo",
				},
				testctx.WithVersion("1.2.1"),
				testctx.WithCurrentTag("v1.2.1"),
			)

			archiveName := "foo_linux_amd64v1.txz"
			archivePath := filepath.Join(folder, "dist", archiveName)
			require.NoError(t, os.MkdirAll(filepath.Dir(archivePath), 0o755))
			require.NoError(t, os.WriteFile(archivePath, nil, 0o644))
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:    archiveName,
				Path:    archivePath,
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:        "foo",
					artifact.ExtraFormat:    "txz",
					artifact.ExtraBinaries:  []string{"foo"},
					artifact.ExtraWrappedIn: "",
				},
			})

			nix := config.Nix{
				Name:                  "foo",
				Path:                  "pkgs/foo/default.nix",
				IDs:                   []string{"foo"},
				Goamd64:               "v1",
				Formatter:             formatter,
				CommitAuthor:          config.CommitAuthor{Name: "goreleaserbot", Email: "bot@goreleaser.com"},
				CommitMessageTemplate: "publish",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			}
			pkg := &artifact.Artifact{
				Name: "default.nix",
				Type: artifact.Nixpkg,
				Extra: map[string]any{
					nixConfigExtra: nix,
				},
			}
			client := client.NewMock()

			require.NoError(t, doPublish(ctx, fakeHasher{archiveName: "publication-sha"}, client, pkg))
			require.Contains(t, client.Content, `x86_64-linux = "publication-sha";`)
			require.Contains(t, client.Content, "# formatted by "+formatter)
		})
	}
}

func TestPreparePkgEscapesDescription(t *testing.T) {
	for name, tt := range map[string]struct {
		description string
		expect      string
	}{
		"quotes and interpolation": {
			description: `Say "hello" from C:\tools and ${system}`,
			expect:      `description = "Say \"hello\" from C:\\tools and \${system}";`,
		},
		// Control characters need escaping because doBuildPkg sanitizes the
		// rendered derivation line by line, trimming trailing spaces and
		// dropping carriage returns, which would otherwise silently mangle a
		// multi-line description.
		"control characters": {
			description: "line1\nline2\twith  \r\ntrailing",
			expect:      `description = "line1\nline2\twith  \r\ntrailing";`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			ctx := testctx.WrapWithCfg(
				t.Context(),
				config.Project{
					Dist:        folder,
					ProjectName: "foo",
				},
				testctx.WithVersion("1.2.1"),
				testctx.WithCurrentTag("v1.2.1"),
			)

			archiveName := "foo_linux_amd64v1.txz"
			archivePath := filepath.Join(folder, "dist", archiveName)
			require.NoError(t, os.MkdirAll(filepath.Dir(archivePath), 0o755))
			require.NoError(t, os.WriteFile(archivePath, nil, 0o644))
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:    archiveName,
				Path:    archivePath,
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:        "foo",
					artifact.ExtraFormat:    "txz",
					artifact.ExtraBinaries:  []string{"foo"},
					artifact.ExtraWrappedIn: "",
				},
			})

			content, err := preparePkg(ctx, config.Nix{
				Name:        "foo",
				IDs:         []string{"foo"},
				Goamd64:     "v1",
				Description: tt.description,
			}, client.NewMock(), fakeHasher{archiveName: "sha"})
			require.NoError(t, err)
			require.Contains(t, content, tt.expect)
		})
	}
}

// The whole rendered derivation goes through the template engine once more,
// so a description that renders to text containing `{{` must survive that
// pass as a literal instead of being evaluated again.
func TestPreparePkgDescriptionIsTemplatedOnce(t *testing.T) {
	for name, tt := range map[string]struct {
		description string
		expect      string
	}{
		"from env": {
			description: `{{ .Env.DESCRIPTION }}`,
			expect:      `description = "Render {{example}} templates";`,
		},
		"needs escaping too": {
			description: `Say "hi" from {{ "{{example}}" }}`,
			expect:      `description = "Say \"hi\" from {{example}}";`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			ctx := testctx.WrapWithCfg(
				t.Context(),
				config.Project{
					Dist:        folder,
					ProjectName: "foo",
				},
				testctx.WithEnv(map[string]string{"DESCRIPTION": "Render {{example}} templates"}),
				testctx.WithVersion("1.2.1"),
				testctx.WithCurrentTag("v1.2.1"),
			)

			archiveName := "foo_linux_amd64v1.txz"
			archivePath := filepath.Join(folder, "dist", archiveName)
			require.NoError(t, os.MkdirAll(filepath.Dir(archivePath), 0o755))
			require.NoError(t, os.WriteFile(archivePath, nil, 0o644))
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:    archiveName,
				Path:    archivePath,
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:        "foo",
					artifact.ExtraFormat:    "txz",
					artifact.ExtraBinaries:  []string{"foo"},
					artifact.ExtraWrappedIn: "",
				},
			})

			nix := config.Nix{
				Name:        "foo",
				IDs:         []string{"foo"},
				Goamd64:     "v1",
				Description: tt.description,
			}
			require.NoError(t, tmpl.New(ctx).ApplyAll(&nix.Description))

			content, err := preparePkg(ctx, nix, client.NewMock(), fakeHasher{archiveName: "sha"})
			require.NoError(t, err)
			require.Contains(t, content, tt.expect)
		})
	}
}

func TestPreparePkgInstallPhaseRunsHooks(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
		},
		testctx.WithVersion("1.2.1"),
		testctx.WithCurrentTag("v1.2.1"),
	)

	archiveName := "foo_linux_amd64v1.txz"
	archivePath := filepath.Join(folder, "dist", archiveName)
	require.NoError(t, os.MkdirAll(filepath.Dir(archivePath), 0o755))
	require.NoError(t, os.WriteFile(archivePath, nil, 0o644))
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    archiveName,
		Path:    archivePath,
		Goos:    "linux",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:        "foo",
			artifact.ExtraFormat:    "txz",
			artifact.ExtraBinaries:  []string{"foo"},
			artifact.ExtraWrappedIn: "",
		},
	})

	content, err := preparePkg(ctx, config.Nix{
		Name:        "foo",
		IDs:         []string{"foo"},
		Goamd64:     "v1",
		PostInstall: `printf 'post-install ran\n' > "$out/post-install.marker"`,
	}, client.NewMock(), fakeHasher{archiveName: "sha"})
	require.NoError(t, err)
	require.Contains(t, content, `  installPhase = ''
    runHook preInstall
    mkdir -p $out/bin
    cp -vr ./foo $out/bin/foo
    runHook postInstall
  '';`)
	require.Contains(t, content, `  postInstall = ''
    printf 'post-install ran\n' > "$out/post-install.marker"
  '';`)
}

func TestPreparePkgBinaryInSubdirectory(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
		},
		testctx.WithVersion("1.2.1"),
		testctx.WithCurrentTag("v1.2.1"),
	)

	archiveName := "foo_linux_amd64v1.tar.gz"
	archivePath := filepath.Join(folder, "dist", archiveName)
	require.NoError(t, os.MkdirAll(filepath.Dir(archivePath), 0o755))
	require.NoError(t, os.WriteFile(archivePath, nil, 0o644))
	art := &artifact.Artifact{
		Name:    archiveName,
		Path:    archivePath,
		Goos:    "linux",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:       "foo",
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"bin/foo"},
		},
	}
	ctx.Artifacts.Add(art)

	cfg := config.Nix{
		Name:         "foo",
		IDs:          []string{"foo"},
		Goamd64:      "v1",
		Dependencies: []config.NixDependency{{Name: "fish"}},
	}
	content, err := preparePkg(ctx, cfg, client.NewMock(), fakeHasher{archiveName: "sha"})
	require.NoError(t, err)
	require.Contains(t, content, `
    mkdir -p $out/bin
    cp -vr ./bin/foo $out/bin/foo
    wrapProgram $out/bin/foo --prefix PATH : ${lib.makeBinPath ([ fish ])}
`)

	t.Run("same name", func(t *testing.T) {
		art.Extra[artifact.ExtraBinaries] = []string{"bin/foo", "libexec/foo"}
		_, err := preparePkg(ctx, cfg, client.NewMock(), fakeHasher{archiveName: "sha"})
		require.ErrorContains(t, err, `binaries "bin/foo" and "libexec/foo" would both be installed as $out/bin/foo`)
	})
}

func TestPreparePkgBinaryInSubdirectoryPerSystem(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
		},
		testctx.WithVersion("1.2.1"),
		testctx.WithCurrentTag("v1.2.1"),
	)

	hashes := fakeHasher{}
	for _, goos := range []string{"darwin", "linux"} {
		archiveName := "foo_" + goos + "_arm64.tar.gz"
		archivePath := filepath.Join(folder, "dist", archiveName)
		require.NoError(t, os.MkdirAll(filepath.Dir(archivePath), 0o755))
		require.NoError(t, os.WriteFile(archivePath, nil, 0o644))
		hashes[archiveName] = "sha-" + goos
		ctx.Artifacts.Add(&artifact.Artifact{
			Name:   archiveName,
			Path:   archivePath,
			Goos:   goos,
			Goarch: "arm64",
			Type:   artifact.UploadableArchive,
			Extra: map[string]any{
				artifact.ExtraID:       "foo",
				artifact.ExtraFormat:   "tar.gz",
				artifact.ExtraBinaries: []string{goos + "/foo"},
			},
		})
	}

	content, err := preparePkg(ctx, config.Nix{
		Name:    "foo",
		IDs:     []string{"foo"},
		Goamd64: "v1",
	}, client.NewMock(), hashes)
	require.NoError(t, err)
	golden.RequireEqualExt(t, []byte(content), ".nix")
}

func TestPreparePkgInstallPerSystem(t *testing.T) {
	prepare := func(tb testing.TB, nix config.Nix, binaries map[string][]string) string {
		tb.Helper()
		folder := tb.TempDir()
		ctx := testctx.WrapWithCfg(
			tb.Context(),
			config.Project{
				Dist:        folder,
				ProjectName: "foo",
			},
			testctx.WithVersion("1.2.1"),
			testctx.WithCurrentTag("v1.2.1"),
		)
		hashes := fakeHasher{}
		for _, goos := range []string{"darwin", "linux"} {
			archiveName := "foo_" + goos + "_arm64.tar.gz"
			hashes[archiveName] = "sha-" + goos
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   archiveName,
				Path:   filepath.Join(folder, archiveName),
				Goos:   goos,
				Goarch: "arm64",
				Type:   artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:       "foo",
					artifact.ExtraFormat:   "tar.gz",
					artifact.ExtraBinaries: binaries[goos],
				},
			})
		}
		nix.Name = "foo"
		nix.IDs = []string{"foo"}
		nix.Goamd64 = "v1"
		content, err := preparePkg(ctx, nix, client.NewMock(), hashes)
		require.NoError(tb, err)
		return content
	}

	t.Run("custom hooks use the same archive", func(t *testing.T) {
		content := prepare(t, config.Nix{
			Install:      `touch "$out/{{ .ArtifactName }}"`,
			ExtraInstall: `touch "$out/{{ .ArtifactName }}.extra"`,
			PostInstall:  `test -f "$out/{{ .ArtifactName }}"`,
		}, map[string][]string{
			"darwin": {"foo"},
			"linux":  {"foo"},
		})
		require.NotContains(t, content, "installMap")
		require.Contains(t, content, `touch "$out/foo_darwin_arm64.tar.gz"`)
		require.Contains(t, content, `touch "$out/foo_darwin_arm64.tar.gz.extra"`)
		require.Contains(t, content, `test -f "$out/foo_darwin_arm64.tar.gz"`)
		require.NotContains(t, content, `$out/foo_linux_arm64.tar.gz`)
	})

	t.Run("extra install with per system default commands", func(t *testing.T) {
		content := prepare(t, config.Nix{
			ExtraInstall: `touch "$out/{{ .ArtifactName }}"`,
			PostInstall:  `test -f "$out/{{ .ArtifactName }}"`,
		}, map[string][]string{
			"darwin": {"darwin/foo"},
			"linux":  {"linux/foo"},
		})
		require.Contains(t, content, "cp -vr ./darwin/foo $out/bin/foo")
		require.Contains(t, content, "cp -vr ./linux/foo $out/bin/foo")
		require.Equal(t, 2, strings.Count(content, `touch "$out/foo_darwin_arm64.tar.gz"`))
		require.NotContains(t, content, `$out/foo_linux_arm64.tar.gz`)
	})

	t.Run("hooks are templated once", func(t *testing.T) {
		now := `{{ time "15:04:05.000000000" }}`
		times := regexp.MustCompile(`\d{2}:\d{2}:\d{2}\.\d{9}`)

		content := prepare(t, config.Nix{
			Install: "echo " + now,
		}, map[string][]string{
			"darwin": {"foo"},
			"linux":  {"foo"},
		})
		require.NotContains(t, content, "installMap")
		require.Len(t, times.FindAllString(content, -1), 1)

		content = prepare(t, config.Nix{
			ExtraInstall: "echo " + now,
		}, map[string][]string{
			"darwin": {"darwin/foo"},
			"linux":  {"linux/foo"},
		})
		found := times.FindAllString(content, -1)
		require.Len(t, found, 2)
		require.Equal(t, found[0], found[1])
	})

	t.Run("blank custom install", func(t *testing.T) {
		content := prepare(t, config.Nix{
			Install: "{{ if false }}foo{{ end }}\n",
		}, map[string][]string{
			"darwin": {"foo"},
			"linux":  {"foo"},
		})
		require.NotContains(t, content, "installMap")
		require.NotContains(t, content, "$out/bin")
	})

	t.Run("binaries order does not matter", func(t *testing.T) {
		sorted := prepare(t, config.Nix{}, map[string][]string{
			"darwin": {"bin/bar", "bin/foo"},
			"linux":  {"bin/bar", "bin/foo"},
		})
		reversed := prepare(t, config.Nix{}, map[string][]string{
			"darwin": {"bin/bar", "bin/foo"},
			"linux":  {"bin/foo", "bin/bar"},
		})
		require.NotContains(t, sorted, "installMap")
		require.Equal(t, sorted, reversed)
	})
}

func TestPreparePkgArmWithoutGoarm(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
		},
		testctx.WithVersion("1.2.1"),
		testctx.WithCurrentTag("v1.2.1"),
	)

	// non-go builders (e.g. zig) do not set Goarm.
	archiveName := "foo_linux_arm.tar.gz"
	archivePath := filepath.Join(folder, "dist", archiveName)
	require.NoError(t, os.MkdirAll(filepath.Dir(archivePath), 0o755))
	require.NoError(t, os.WriteFile(archivePath, nil, 0o644))
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   archiveName,
		Path:   archivePath,
		Goos:   "linux",
		Goarch: "arm",
		Type:   artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:        "foo",
			artifact.ExtraFormat:    "tar.gz",
			artifact.ExtraBinaries:  []string{"foo"},
			artifact.ExtraBuilder:   "zig",
			artifact.ExtraWrappedIn: "",
		},
	})

	content, err := preparePkg(ctx, config.Nix{
		Name:        "foo",
		IDs:         []string{"foo"},
		URLTemplate: "https://example.com/{{ .ArtifactName }}",
	}, client.NewMock(), fakeHasher{archiveName: "sha"})
	require.NoError(t, err)
	require.Contains(t, content, `armv6l-linux = "sha";`)
	require.Contains(t, content, `armv6l-linux = "https://example.com/foo_linux_arm.tar.gz";`)
	require.Contains(t, content, `"armv6l-linux"`)
}

func TestErrNoArchivesFound(t *testing.T) {
	require.EqualError(t, errNoArchivesFound{
		goamd64: "v1",
		ids:     []string{"foo", "bar"},
	}, "no archives found matching goos=[darwin linux] goarch=[amd64 arm arm64 386] goarm=[6 7] goamd64=v1 ids=[foo bar]")
}

func TestBinInstallFormats(t *testing.T) {
	t.Run("no-deps", func(t *testing.T) {
		golden.RequireEqual(t, []byte(strings.Join(
			binInstallFormats(config.Nix{}),
			"\n",
		)))
	})
	t.Run("deps", func(t *testing.T) {
		golden.RequireEqual(t, []byte(strings.Join(
			binInstallFormats(config.Nix{
				Dependencies: []config.NixDependency{
					{Name: "fish"},
					{Name: "bash"},
					{Name: "zsh"},
				},
			}),
			"\n",
		)))
	})
	t.Run("linux-only-deps", func(t *testing.T) {
		golden.RequireEqual(t, []byte(strings.Join(
			binInstallFormats(config.Nix{
				Dependencies: []config.NixDependency{
					linuxDep("foo"),
					linuxDep("bar"),
				},
			}),
			"\n",
		)))
	})
	t.Run("darwin-only-deps", func(t *testing.T) {
		golden.RequireEqual(t, []byte(strings.Join(
			binInstallFormats(config.Nix{
				Dependencies: []config.NixDependency{
					darwinDep("foo"),
					darwinDep("bar"),
				},
			}),
			"\n",
		)))
	})
	t.Run("mixed-deps", func(t *testing.T) {
		golden.RequireEqual(t, []byte(strings.Join(
			binInstallFormats(config.Nix{
				Dependencies: []config.NixDependency{
					{Name: "fish"},
					linuxDep("foo"),
					darwinDep("bar"),
				},
			}),
			"\n",
		)))
	})
}

// requireErrorIs returns a check asserting that the error wraps target.
func requireErrorIs(target error) func(testing.TB, error) {
	return func(tb testing.TB, err error) {
		tb.Helper()
		require.ErrorIs(tb, err, target)
	}
}

func darwinDep(s string) config.NixDependency {
	return config.NixDependency{
		Name: s,
		OS:   "darwin",
	}
}

func linuxDep(s string) config.NixDependency {
	return config.NixDependency{
		Name: s,
		OS:   "linux",
	}
}

type fakeHasher map[string]string

func (m fakeHasher) Hash(path string) (string, error) {
	return m[filepath.Base(path)], nil
}

const zeroHash = "0000000000000000000000000000000000000000000000000000"

type alwaysZeroHasher struct{}

func (alwaysZeroHasher) Hash(string) (string, error) { return zeroHash, nil }

func TestDynamicallyLinked(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			Nix: []config.Nix{{
				IDs: []string{"dynlink"},
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
			}},
		},
		testctx.WithVersion("1.0.0"),
		testctx.WithCurrentTag("v1.0.0"),
	)

	createDynlinkArtifact := func(goos, goarch string, dynLinked bool) {
		name := "foo_" + goos + "_" + goarch + ".tar.gz"
		path := filepath.Join(folder, "dist", name)
		art := artifact.Artifact{
			Name:   name,
			Path:   path,
			Goos:   goos,
			Goarch: goarch,
			Type:   artifact.UploadableArchive,
			Extra: map[string]any{
				artifact.ExtraID:        "dynlink",
				artifact.ExtraFormat:    "tar.gz",
				artifact.ExtraBinaries:  []string{"foo"},
				artifact.ExtraWrappedIn: "",
				artifact.ExtranDynLink:  dynLinked,
			},
		}
		ctx.Artifacts.Add(&art)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		f, err := os.Create(path)
		require.NoError(t, err)
		require.NoError(t, f.Close())
	}

	// Create linux archives with dynamic linking
	createDynlinkArtifact("linux", "amd64", true)
	createDynlinkArtifact("linux", "arm64", true)
	// Darwin archives won't be dynamically linked (macOS uses different mechanism)
	createDynlinkArtifact("darwin", "amd64", false)
	createDynlinkArtifact("darwin", "arm64", false)

	client := client.NewMock()
	pipe := Pipe{alwaysZeroHasher{}}

	require.NoError(t, pipe.Default(ctx))
	require.NoError(t, pipe.runAll(ctx, client))

	nixpkgs := ctx.Artifacts.Filter(artifact.ByType(artifact.Nixpkg)).List()
	require.Len(t, nixpkgs, 1)

	content, err := os.ReadFile(nixpkgs[0].Path)
	require.NoError(t, err)

	golden.RequireEqual(t, content)
}

func TestFormat(t *testing.T) {
	testlib.SkipIfWindows(t, "nix.format won't work on Windows")

	t.Run("invalid formatter", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context())
		require.False(t, format(ctx, "invalid-formatter", "nope.nix"))
	})

	const input = `{  foo = "bar";
							baz = "qux";	}`

	t.Run("alejandra", func(t *testing.T) {
		testlib.CheckPath(t, "alejandra")

		ctx := testctx.Wrap(t.Context())
		path := filepath.Join(t.TempDir(), "test.nix")
		require.NoError(t, os.WriteFile(path, []byte(input), 0o644))

		require.True(t, format(ctx, "alejandra", path))

		content, err := os.ReadFile(path)
		require.NoError(t, err)
		golden.RequireEqualExt(t, content, ".nix")
	})

	t.Run("nixfmt", func(t *testing.T) {
		testlib.CheckPath(t, "nixfmt")

		ctx := testctx.Wrap(t.Context())
		path := filepath.Join(t.TempDir(), "test.nix")
		require.NoError(t, os.WriteFile(path, []byte(input), 0o644))

		require.True(t, format(ctx, "nixfmt", path))

		content, err := os.ReadFile(path)
		require.NoError(t, err)
		golden.RequireEqualExt(t, content, ".nix")
	})

	t.Run("invalid file", func(t *testing.T) {
		testlib.CheckPath(t, "nixfmt")

		ctx := testctx.Wrap(t.Context())
		path := filepath.Join(t.TempDir(), "test.nix")
		require.NoError(t, os.WriteFile(path, []byte(`{ invalid file`), 0o644))

		require.False(t, format(ctx, "nixfmt", path))

		content, err := os.ReadFile(path)
		require.NoError(t, err)
		golden.RequireEqualExt(t, content, ".nix")
	})
}
