package aur

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/client"
	"github.com/goreleaser/goreleaser/v2/internal/git"
	"github.com/goreleaser/goreleaser/v2/internal/golden"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/stretchr/testify/require"
)

func TestContinueOnError(t *testing.T) {
	require.True(t, Pipe{}.ContinueOnError())
}

func TestDescription(t *testing.T) {
	require.NotEmpty(t, Pipe{}.String())
}

func createTemplateData() templateData {
	return templateData{
		Name:       "test-bin",
		Desc:       "Some desc",
		Homepage:   "https://example.com",
		Conflicts:  []string{"nope"},
		Depends:    []string{"nope"},
		Arches:     []string{"x86_64", "i686", "aarch64", "armv6h", "armv7h"},
		Rel:        "1",
		Provides:   []string{"test"},
		OptDepends: []string{"nfpm"},
		Backup: []string{
			"/etc/mypkg.conf",
			"/var/share/mypkg",
		},
		Maintainers: []string{
			"Ciclano <ciclano@example.com>",
			"Cicrano <cicrano@example.com>",
		},
		Contributors: []string{
			"Fulano <fulano@example.com>",
			"Beltrano <beltrano@example.com>",
		},
		License: "MIT",
		Version: "0.1.3",
		Install: "./testdata/install.sh",
		Package: `# bin
		install -Dm755 "./goreleaser" "${pkgdir}/usr/bin/goreleaser"

		# license
		install -Dm644 "./LICENSE.md" "${pkgdir}/usr/share/licenses/goreleaser/LICENSE"

		# completions
		mkdir -p "${pkgdir}/usr/share/bash-completion/completions/"
		mkdir -p "${pkgdir}/usr/share/zsh/site-functions/"
		mkdir -p "${pkgdir}/usr/share/fish/vendor_completions.d/"
		install -Dm644 "./completions/goreleaser.bash" "${pkgdir}/usr/share/bash-completion/completions/goreleaser"
		install -Dm644 "./completions/goreleaser.zsh" "${pkgdir}/usr/share/zsh/site-functions/_goreleaser"
		install -Dm644 "./completions/goreleaser.fish" "${pkgdir}/usr/share/fish/vendor_completions.d/goreleaser.fish"

		# man pages
		install -Dm644 "./manpages/goreleaser.1.gz" "${pkgdir}/usr/share/man/man1/goreleaser.1.gz"`,
		ReleasePackages: []releasePackage{
			{
				Arch:        "x86_64",
				DownloadURL: "https://github.com/caarlos0/test/releases/download/v0.1.3/test_Linux_x86_64.tar.gz",
				SHA256:      "1633f61598ab0791e213135923624eb342196b3494909c91899bcd0560f84c67",
				Format:      "tar.gz",
			},
			{
				Arch:        "armv6h",
				DownloadURL: "https://github.com/caarlos0/test/releases/download/v0.1.3/test_Linux_Arm6.tar.gz",
				SHA256:      "1633f61598ab0791e213135923624eb342196b3494909c91899bcd0560f84c67",
				Format:      "tar.gz",
			},
			{
				Arch:        "aarch64",
				DownloadURL: "https://github.com/caarlos0/test/releases/download/v0.1.3/test_Linux_Arm64.tar.gz",
				SHA256:      "1633f61598ab0791e213135923624eb342196b3494909c91899bcd0560f84c67",
				Format:      "tar.gz",
			},
			{
				Arch:        "i686",
				DownloadURL: "https://github.com/caarlos0/test/releases/download/v0.1.3/test_Linux_386.tar.gz",
				SHA256:      "1633f61598ab0791e213135923624eb342196b3494909c91899bcd0560f84c67",
				Format:      "tar.gz",
			},
			{
				Arch:        "armv7h",
				DownloadURL: "https://github.com/caarlos0/test/releases/download/v0.1.3/test_Linux_arm7.tar.gz",
				SHA256:      "1633f61598ab0791e213135923624eb342196b3494909c91899bcd0560f84c67",
				Format:      "tar.gz",
			},
		},
	}
}

func TestFullAur(t *testing.T) {
	data := createTemplateData()
	pkg, err := applyTemplate(testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foo",
	}), aurTemplateData, data)
	require.NoError(t, err)

	golden.RequireEqual(t, []byte(pkg))
}

func TestAurSimple(t *testing.T) {
	pkg, err := applyTemplate(testctx.Wrap(t.Context()), aurTemplateData, createTemplateData())
	require.NoError(t, err)
	require.Contains(t, pkg, `# Maintainer: Ciclano <ciclano@example.com>`)
	require.Contains(t, pkg, `# Maintainer: Cicrano <cicrano@example.com>`)
	require.Contains(t, pkg, `# Contributor: Fulano <fulano@example.com>`)
	require.Contains(t, pkg, `# Contributor: Beltrano <beltrano@example.com>`)
	require.Contains(t, pkg, `pkgname='test-bin'`)
	require.Contains(t, pkg, `url='https://example.com'`)
	require.Contains(t, pkg, `source_x86_64=("${pkgname}_${pkgver}_x86_64.tar.gz::https://github.com/caarlos0/test/releases/download/v${pkgver}/test_Linux_x86_64.tar.gz")`)
	require.Contains(t, pkg, `sha256sums_x86_64=('1633f61598ab0791e213135923624eb342196b3494909c91899bcd0560f84c67')`)
	require.Contains(t, pkg, `pkgver=0.1.3`)
}

func TestFullSrcInfo(t *testing.T) {
	data := createTemplateData()
	data.License = "MIT"
	pkg, err := applyTemplate(testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foo",
	}), srcInfoTemplate, data)
	require.NoError(t, err)

	golden.RequireEqual(t, []byte(pkg))
}

func TestSrcInfoSimple(t *testing.T) {
	pkg, err := applyTemplate(testctx.Wrap(t.Context()), srcInfoTemplate, createTemplateData())
	require.NoError(t, err)
	require.Contains(t, pkg, `pkgbase = test-bin`)
	require.Contains(t, pkg, `pkgname = test-bin`)
	require.Contains(t, pkg, `url = https://example.com`)
	require.Contains(t, pkg, `install = test.install`)
	require.Contains(t, pkg, `backup = /etc/mypkg.conf`)
	require.Contains(t, pkg, `backup = /var/share/mypkg`)
	require.Contains(t, pkg, `source_x86_64 = test-bin_0.1.3_x86_64.tar.gz::https://github.com/caarlos0/test/releases/download/v0.1.3/test_Linux_x86_64.tar.gz`)
	require.Contains(t, pkg, `sha256sums_x86_64 = 1633f61598ab0791e213135923624eb342196b3494909c91899bcd0560f84c67`)
	require.Contains(t, pkg, `pkgver = 0.1.3`)
}

func TestFullPipe(t *testing.T) {
	type testcase struct {
		prepare                   func(ctx *context.Context)
		expectedRunError          string
		expectedRunErrorCheck     func(testing.TB, error)
		expectedPublishError      string
		expectedPublishErrorIs    error
		expectedPublishErrorCheck func(testing.TB, error)
	}
	for name, tt := range map[string]testcase{
		"default": {
			prepare: func(ctx *context.Context) {
				ctx.TokenType = context.TokenTypeGitHub
				ctx.Config.AURs[0].Homepage = "https://github.com/goreleaser"
			},
		},
		"custom-dir": {
			prepare: func(ctx *context.Context) {
				ctx.TokenType = context.TokenTypeGitHub
				ctx.Config.AURs[0].Homepage = "https://github.com/goreleaser"
				ctx.Config.AURs[0].Directory = "foo"
			},
		},
		"with-more-opts": {
			prepare: func(ctx *context.Context) {
				ctx.TokenType = context.TokenTypeGitHub
				ctx.Config.AURs[0].Homepage = "https://github.com/goreleaser"
				ctx.Config.AURs[0].Maintainers = []string{"me"}
				ctx.Config.AURs[0].Contributors = []string{"me as well"}
				ctx.Config.AURs[0].Depends = []string{"curl", "bash"}
				ctx.Config.AURs[0].OptDepends = []string{"wget: stuff", "foo: bar"}
				ctx.Config.AURs[0].Provides = []string{"git", "svn"}
				ctx.Config.AURs[0].Conflicts = []string{"libcurl", "cvs", "blah"}
				ctx.Config.AURs[0].Install = "./testdata/install.sh"
			},
		},
		"default-gitlab": {
			prepare: func(ctx *context.Context) {
				ctx.TokenType = context.TokenTypeGitLab
				ctx.Config.AURs[0].Homepage = "https://gitlab.com/goreleaser"
			},
		},
		"invalid-name-template": {
			prepare: func(ctx *context.Context) {
				ctx.Config.AURs[0].Name = "{{ .Asdsa }"
			},
			expectedRunErrorCheck: testlib.RequireTemplateError,
		},
		"invalid-package-template": {
			prepare: func(ctx *context.Context) {
				ctx.Config.AURs[0].Package = "{{ .Asdsa }"
			},
			expectedRunErrorCheck: testlib.RequireTemplateError,
		},
		"invalid-commit-template": {
			prepare: func(ctx *context.Context) {
				ctx.Config.AURs[0].CommitMessageTemplate = "{{ .Asdsa }"
			},
			expectedPublishErrorCheck: testlib.RequireTemplateError,
		},
		"invalid-key-template": {
			prepare: func(ctx *context.Context) {
				ctx.Config.AURs[0].PrivateKey = "{{ .Asdsa }"
			},
			expectedPublishErrorCheck: testlib.RequireTemplateError,
		},
		"no-key": {
			prepare: func(ctx *context.Context) {
				ctx.Config.AURs[0].PrivateKey = ""
			},
			expectedPublishError: `private_key is empty`,
		},
		"key-not-found": {
			prepare: func(ctx *context.Context) {
				ctx.Config.AURs[0].PrivateKey = "testdata/nope"
			},
			expectedPublishErrorIs: os.ErrNotExist,
		},
		"invalid-git-url-template": {
			prepare: func(ctx *context.Context) {
				ctx.Config.AURs[0].GitURL = "{{ .Asdsa }"
			},
			expectedPublishErrorCheck: testlib.RequireTemplateError,
		},
		"no-git-url": {
			prepare: func(ctx *context.Context) {
				ctx.Config.AURs[0].GitURL = ""
			},
			expectedPublishError: `url is empty`,
		},
		"invalid-ssh-cmd-template": {
			prepare: func(ctx *context.Context) {
				ctx.Config.AURs[0].GitSSHCommand = "{{ .Asdsa }"
			},
			expectedPublishErrorCheck: testlib.RequireTemplateError,
		},
		"invalid-commit-author-template": {
			prepare: func(ctx *context.Context) {
				ctx.Config.AURs[0].CommitAuthor.Name = "{{ .Asdsa }"
			},
			expectedPublishErrorCheck: testlib.RequireTemplateError,
		},
		"simple-quote-inside-description": {
			prepare: func(ctx *context.Context) {
				ctx.Config.AURs[0].Description = "Let's go"
			},
		},
		"double-quote-inside-description": {
			prepare: func(ctx *context.Context) {
				ctx.Config.AURs[0].Description = `This is a "test"`
			},
		},
		"mixed-quote-inside-description": {
			prepare: func(ctx *context.Context) {
				ctx.Config.AURs[0].Description = `Let's go, this is a "test"`
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var url, key string
			if tt.expectedRunError == "" && tt.expectedRunErrorCheck == nil {
				url = testlib.GitMakeBareRepository(t)
				key = testlib.MakeNewSSHKey(t, "")
			}

			folder := t.TempDir()
			ctx := testctx.WrapWithCfg(
				t.Context(),
				config.Project{
					Dist:        folder,
					ProjectName: name,
					AURs: []config.AUR{
						{
							Name:        name,
							IDs:         []string{"foo"},
							PrivateKey:  key,
							License:     "MIT",
							GitURL:      url,
							Description: "A run pipe test fish food and FOO={{ .Env.FOO }}",
						},
					},
					Env: []string{"FOO=foo_is_bar"},
				},
				testctx.WithCurrentTag("v1.0.1"),
				testctx.WithSemver(1, 0, 1, ""),
				testctx.WithVersion("1.0.1"),
			)

			tt.prepare(ctx)
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:    "should-be-ignored.tar.gz",
				Path:    "doesnt matter",
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v3",
				Type:    artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:       "bar",
					artifact.ExtraFormat:   "tar.gz",
					artifact.ExtraBinaries: []string{"bar"},
				},
			})
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:    "bar_bin.tar.gz",
				Path:    "doesnt matter",
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:       "bar",
					artifact.ExtraFormat:   "tar.gz",
					artifact.ExtraBinaries: []string{"bar"},
				},
			})
			path := filepath.Join(folder, "bin.tar.gz")
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:    "bin.tar.gz",
				Path:    path,
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:       "foo",
					artifact.ExtraFormat:   "tar.gz",
					artifact.ExtraBinaries: []string{"name"},
				},
			})

			f, err := os.Create(path)
			require.NoError(t, err)
			require.NoError(t, f.Close())
			client := client.NewMock()

			require.NoError(t, Pipe{}.Default(ctx))

			if tt.expectedRunError != "" {
				require.EqualError(t, runAll(ctx, client), tt.expectedRunError)
				return
			}
			if tt.expectedRunErrorCheck != nil {
				tt.expectedRunErrorCheck(t, runAll(ctx, client))
				return
			}
			require.NoError(t, runAll(ctx, client))

			if tt.expectedPublishError != "" {
				require.EqualError(t, Pipe{}.Publish(ctx), tt.expectedPublishError)
				return
			}

			if tt.expectedPublishErrorIs != nil {
				require.ErrorIs(t, Pipe{}.Publish(ctx), tt.expectedPublishErrorIs)
				return
			}

			if tt.expectedPublishErrorCheck != nil {
				tt.expectedPublishErrorCheck(t, Pipe{}.Publish(ctx))
				return
			}

			require.NoError(t, Pipe{}.Publish(ctx))

			requireEqualRepoFiles(t, folder, ctx.Config.AURs[0].Directory, name, url)
		})
	}
}

func TestRunPipe(t *testing.T) {
	url := testlib.GitMakeBareRepository(t)
	key := testlib.MakeNewSSHKey(t, "")

	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			AURs: []config.AUR{
				{
					License:     "MIT",
					Description: "A run pipe test aur and FOO={{ .Env.FOO }}",
					Homepage:    "https://github.com/goreleaser",
					IDs:         []string{"foo"},
					GitURL:      url,
					PrivateKey:  key,
					Install:     "./testdata/install.sh",
				},
			},
			GitHubURLs: config.GitHubURLs{
				Download: "https://github.com",
			},
			Release: config.Release{
				GitHub: config.Repo{
					Owner: "test",
					Name:  "test",
				},
			},
			Env: []string{"FOO=foo_is_bar"},
		},
		testctx.GitHubTokenType,
		testctx.WithCurrentTag("v1.0.1"),
		testctx.WithSemver(1, 0, 1, ""),
		testctx.WithVersion("1.0.1"),
	)

	for _, a := range []struct {
		name   string
		goos   string
		goarch string
		goarm  string
	}{
		{
			name:   "bin",
			goos:   "darwin",
			goarch: "amd64",
		},
		{
			name:   "bin",
			goos:   "darwin",
			goarch: "arm64",
		},
		{
			name:   "bin",
			goos:   "windows",
			goarch: "arm64",
		},
		{
			name:   "bin",
			goos:   "windows",
			goarch: "amd64",
		},
		{
			name:   "bin",
			goos:   "linux",
			goarch: "386",
		},
		{
			name:   "bin",
			goos:   "linux",
			goarch: "amd64",
		},
		{
			name:   "arm64",
			goos:   "linux",
			goarch: "arm64",
		},
		{
			name:   "armv5",
			goos:   "linux",
			goarch: "arm",
			goarm:  "5",
		},
		{
			name:   "armv6",
			goos:   "linux",
			goarch: "arm",
			goarm:  "6",
		},
		{
			name:   "armv7",
			goos:   "linux",
			goarch: "arm",
			goarm:  "7",
		},
	} {
		path := filepath.Join(folder, fmt.Sprintf("%s.tar.gz", a.name))
		ctx.Artifacts.Add(&artifact.Artifact{
			Name:    fmt.Sprintf("%s.tar.gz", a.name),
			Path:    path,
			Goos:    a.goos,
			Goarch:  a.goarch,
			Goarm:   a.goarm,
			Goamd64: "v1",
			Type:    artifact.UploadableArchive,
			Extra: map[string]any{
				artifact.ExtraID:       "foo",
				artifact.ExtraFormat:   "tar.gz",
				artifact.ExtraBinaries: []string{"foo"},
			},
		})
		f, err := os.Create(path)
		require.NoError(t, err)
		require.NoError(t, f.Close())
	}

	client := client.NewMock()

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, runAll(ctx, client))
	require.NoError(t, Pipe{}.Publish(ctx))

	requireEqualRepoFilesMap(t, ".", url, map[string]string{
		"PKGBUILD":    filepath.Join(folder, "aur", "foo-bin.pkgbuild"),
		".SRCINFO":    filepath.Join(folder, "aur", "foo-bin.srcinfo"),
		"foo.install": "./testdata/install.sh",
	})
}

func TestRunPipeMultipleConfigurations(t *testing.T) {
	url := testlib.GitMakeBareRepository(t)
	key := testlib.MakeNewSSHKey(t, "")

	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			AURs: []config.AUR{
				{
					Name:    "disabled",
					Disable: "true",
				},
				{
					Name:        "foo",
					IDs:         []string{"foo"},
					PrivateKey:  key,
					License:     "MIT",
					GitURL:      url,
					Description: "The foo aur",
					Directory:   "foo",
				},
				{
					Name:        "bar",
					IDs:         []string{"bar"},
					PrivateKey:  key,
					License:     "MIT",
					GitURL:      url,
					Description: "The bar aur",
					Directory:   "bar",
				},
			},
		},
		testctx.WithCurrentTag("v1.0.1-foo"),
		testctx.WithSemver(1, 0, 1, "foo"),
		testctx.WithVersion("1.0.1-foo"),
	)

	path := filepath.Join(folder, "bin.tar.gz")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "bar_bin.tar.gz",
		Path:    path,
		Goos:    "linux",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:       "bar",
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"bar"},
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "bin.tar.gz",
		Path:    path,
		Goos:    "linux",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:       "foo",
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"name"},
		},
	})

	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	client := client.NewMock()

	require.NoError(t, Pipe{}.Default(ctx))
	require.True(t, pipe.IsSkip(runAll(ctx, client)), "should partial skip")
	require.NoError(t, Pipe{}.Publish(ctx))

	files, err := git.Run(ctx, "-C", url, "ls-tree", "-r", "--name-only", "master")
	require.NoError(t, err)
	require.Subset(t, strings.Split(strings.TrimSpace(files), "\n"), []string{
		"foo/.SRCINFO", "foo/PKGBUILD", "bar/.SRCINFO", "bar/PKGBUILD",
	})
}

func TestRunPipeNoBuilds(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foo",
		AURs:        []config.AUR{{}},
	}, testctx.GitHubTokenType)
	client := client.NewMock()
	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, ErrNoArchivesFound, runAll(ctx, client))
	require.False(t, client.CreatedFile)
}

func TestRunPipeRejectsDuplicateArchitectures(t *testing.T) {
	type archiveSpec struct {
		id     string
		goarch string
		format string
	}

	for name, tt := range map[string]struct {
		ids     []string
		archive []archiveSpec
		wantErr bool
	}{
		"explicit ids": {
			ids: []string{"foo", "bar"},
			archive: []archiveSpec{
				{id: "foo", goarch: "amd64"},
				{id: "bar", goarch: "amd64"},
			},
			wantErr: true,
		},
		"default ids": {
			archive: []archiveSpec{
				{id: "foo", goarch: "amd64"},
				{id: "bar", goarch: "amd64"},
			},
			wantErr: true,
		},
		"unique architectures": {
			ids: []string{"foo", "bar"},
			archive: []archiveSpec{
				{id: "foo", goarch: "amd64"},
				{id: "bar", goarch: "arm64"},
			},
		},
		"single id, multiple formats": {
			archive: []archiveSpec{
				{id: "foo", goarch: "amd64", format: "tar.gz"},
				{id: "foo", goarch: "amd64", format: "zip"},
			},
			wantErr: true,
		},
		"single id, multiple formats, filtered by ids": {
			ids: []string{"foo"},
			archive: []archiveSpec{
				{id: "foo", goarch: "amd64", format: "tar.gz"},
				{id: "foo", goarch: "amd64", format: "zip"},
			},
			wantErr: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			ctx := testctx.WrapWithCfg(
				t.Context(),
				config.Project{
					Dist:        folder,
					ProjectName: "foo",
					AURs:        []config.AUR{{IDs: tt.ids}},
				},
				testctx.GitHubTokenType,
				testctx.WithVersion("1.2.1"),
				testctx.WithCurrentTag("v1.2.1"),
				testctx.WithSemver(1, 2, 1, ""),
			)

			for _, archive := range tt.archive {
				format := archive.format
				if format == "" {
					format = "tar.gz"
				}
				name := archive.id + "." + format
				path := filepath.Join(folder, name)
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:    name,
					Path:    path,
					Goos:    "linux",
					Goarch:  archive.goarch,
					Goamd64: "v1",
					Type:    artifact.UploadableArchive,
					Extra: map[string]any{
						artifact.ExtraID:       archive.id,
						artifact.ExtraFormat:   format,
						artifact.ExtraBinaries: []string{"foo"},
					},
				})
				f, err := os.Create(path)
				require.NoError(t, err)
				require.NoError(t, f.Close())
			}

			require.NoError(t, Pipe{}.Default(ctx))
			err := runAll(ctx, client.NewMock())
			if tt.wantErr {
				require.ErrorIs(t, err, ErrMultipleArchivesSameArch)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestRunPipeWrappedInDirectory(t *testing.T) {
	url := testlib.GitMakeBareRepository(t)
	key := testlib.MakeNewSSHKey(t, "")
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			AURs: []config.AUR{{
				GitURL:     url,
				PrivateKey: key,
			}},
		},
		testctx.WithVersion("1.2.1"),
		testctx.WithCurrentTag("v1.2.1"),
		testctx.WithSemver(1, 2, 1, ""),
	)

	path := filepath.Join(folder, "dist/foo_linux_amd64/foo")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "foo.tar.gz",
		Path:    path,
		Goos:    "linux",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:        "foo",
			artifact.ExtraFormat:    "tar.gz",
			artifact.ExtraBinaries:  []string{"foo"},
			artifact.ExtraWrappedIn: "foo",
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	client := client.NewMock()
	require.NoError(t, runAll(ctx, client))
	require.NoError(t, Pipe{}.Publish(ctx))

	requireEqualRepoFiles(t, folder, ".", "foo", url)
}

func TestRunPipeDefaultPackageUsesArchitectureWrapper(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			AURs:        []config.AUR{{}},
		},
		testctx.GitHubTokenType,
		testctx.WithVersion("1.2.1"),
		testctx.WithCurrentTag("v1.2.1"),
		testctx.WithSemver(1, 2, 1, ""),
	)

	for _, archive := range []struct {
		name      string
		goarch    string
		wrappedIn string
	}{
		{name: "foo_linux_amd64.tar.gz", goarch: "amd64", wrappedIn: "foo_linux_amd64"},
		{name: "foo_linux_arm64.tar.gz", goarch: "arm64", wrappedIn: "foo_linux_arm64"},
	} {
		path := filepath.Join(folder, archive.name)
		ctx.Artifacts.Add(&artifact.Artifact{
			Name:    archive.name,
			Path:    path,
			Goos:    "linux",
			Goarch:  archive.goarch,
			Goamd64: "v1",
			Type:    artifact.UploadableArchive,
			Extra: map[string]any{
				artifact.ExtraID:        "foo",
				artifact.ExtraFormat:    "tar.gz",
				artifact.ExtraBinaries:  []string{"foo"},
				artifact.ExtraWrappedIn: archive.wrappedIn,
			},
		})
		f, err := os.Create(path)
		require.NoError(t, err)
		require.NoError(t, f.Close())
	}

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, runAll(ctx, client.NewMock()))

	pkgbuild := filepath.Join(folder, "aur", "foo-bin.pkgbuild")
	runPackage(t, pkgbuild, "x86_64", "foo_linux_amd64", "amd64 payload")
	runPackage(t, pkgbuild, "aarch64", "foo_linux_arm64", "arm64 payload")
}

func TestRunPipeDefaultPackageInstallsAllBinaries(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			AURs:        []config.AUR{{}},
		},
		testctx.GitHubTokenType,
		testctx.WithVersion("1.2.1"),
		testctx.WithCurrentTag("v1.2.1"),
		testctx.WithSemver(1, 2, 1, ""),
	)

	path := filepath.Join(folder, "foo_linux_amd64.tar.gz")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "foo_linux_amd64.tar.gz",
		Path:    path,
		Goos:    "linux",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:        "foo",
			artifact.ExtraFormat:    "tar.gz",
			artifact.ExtraBinaries:  []string{"foo", "foo-helper"},
			artifact.ExtraWrappedIn: "foo_linux_amd64",
		},
	})
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, runAll(ctx, client.NewMock()))

	bts, err := os.ReadFile(filepath.Join(folder, "aur", "foo-bin.pkgbuild"))
	require.NoError(t, err)
	pkgbuild := string(bts)
	require.Contains(t, pkgbuild, `install -Dm755 "./foo_linux_amd64/foo" "${pkgdir}/usr/bin/foo"`)
	require.Contains(t, pkgbuild, `install -Dm755 "./foo_linux_amd64/foo-helper" "${pkgdir}/usr/bin/foo-helper"`)
}

func TestRunPipeDefaultPackageBinaryInSubdirectory(t *testing.T) {
	for name, tt := range map[string]struct {
		art    artifact.Artifact
		source string
	}{
		"archive": {
			art: artifact.Artifact{
				Name: "foo_linux_amd64.tar.gz",
				Type: artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:        "foo",
					artifact.ExtraFormat:    "tar.gz",
					artifact.ExtraBinaries:  []string{"bin/foo"},
					artifact.ExtraWrappedIn: "foo_linux_amd64",
				},
			},
			source: "foo_linux_amd64/bin/foo",
		},
		"binary": {
			art: artifact.Artifact{
				Name: "foo_linux_amd64",
				Type: artifact.UploadableBinary,
				Extra: map[string]any{
					artifact.ExtraID:     "foo",
					artifact.ExtraFormat: "binary",
					artifact.ExtraBinary: "bin/foo",
				},
			},
			source: "foo-bin_1.2.1_x86_64.binary",
		},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			ctx := testctx.WrapWithCfg(
				t.Context(),
				config.Project{
					Dist:        folder,
					ProjectName: "foo",
					AURs:        []config.AUR{{}},
				},
				testctx.GitHubTokenType,
				testctx.WithVersion("1.2.1"),
				testctx.WithCurrentTag("v1.2.1"),
				testctx.WithSemver(1, 2, 1, ""),
			)

			art := tt.art
			art.Path = filepath.Join(folder, art.Name)
			art.Goos = "linux"
			art.Goarch = "amd64"
			art.Goamd64 = "v1"
			ctx.Artifacts.Add(&art)
			f, err := os.Create(art.Path)
			require.NoError(t, err)
			require.NoError(t, f.Close())

			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, runAll(ctx, client.NewMock()))

			pkgbuild := filepath.Join(folder, "aur", "foo-bin.pkgbuild")
			bts, err := os.ReadFile(pkgbuild)
			require.NoError(t, err)
			require.Contains(t, string(bts), `"${pkgdir}/usr/bin/foo"`)
			runPackageWithSource(t, pkgbuild, "x86_64", tt.source, "payload")
		})
	}
}

func TestRunPipeDefaultPackageSameBinaryNameInSubdirectories(t *testing.T) {
	for name, pkg := range map[string]string{
		"default": "",
		"custom":  `install -Dm755 "./foo_linux_amd64/client/foo" "${pkgdir}/usr/bin/foo-client"`,
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			ctx := testctx.WrapWithCfg(
				t.Context(),
				config.Project{
					Dist:        folder,
					ProjectName: "foo",
					AURs:        []config.AUR{{Package: pkg}},
				},
				testctx.GitHubTokenType,
				testctx.WithVersion("1.2.1"),
				testctx.WithCurrentTag("v1.2.1"),
				testctx.WithSemver(1, 2, 1, ""),
			)

			path := filepath.Join(folder, "foo_linux_amd64.tar.gz")
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:    "foo_linux_amd64.tar.gz",
				Path:    path,
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:        "foo",
					artifact.ExtraFormat:    "tar.gz",
					artifact.ExtraBinaries:  []string{"client/foo", "server/foo"},
					artifact.ExtraWrappedIn: "foo_linux_amd64",
				},
			})
			f, err := os.Create(path)
			require.NoError(t, err)
			require.NoError(t, f.Close())

			require.NoError(t, Pipe{}.Default(ctx))
			err = runAll(ctx, client.NewMock())
			if pkg != "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, `foo_linux_amd64.tar.gz: binaries "client/foo" and "server/foo" would both be installed as /usr/bin/foo, set package to install them`)
		})
	}
}

func TestRunPipeBinaryRelease(t *testing.T) {
	url := testlib.GitMakeBareRepository(t)
	key := testlib.MakeNewSSHKey(t, "")
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			AURs: []config.AUR{{
				GitURL:     url,
				PrivateKey: key,
			}},
		},
		testctx.WithVersion("1.2.1"),
		testctx.WithCurrentTag("v1.2.1"),
		testctx.WithSemver(1, 2, 1, ""),
	)

	path := filepath.Join(folder, "dist/foo_linux_amd64/foo")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "foo_linux_amd64",
		Path:    path,
		Goos:    "linux",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableBinary,
		Extra: map[string]any{
			artifact.ExtraID:     "foo",
			artifact.ExtraFormat: "binary",
			artifact.ExtraBinary: "foo",
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	client := client.NewMock()
	require.NoError(t, runAll(ctx, client))
	require.NoError(t, Pipe{}.Publish(ctx))

	requireEqualRepoFiles(t, folder, ".", "foo", url)
}

func TestRunPipeBinaryReleasePackageUsesSourceAlias(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			AURs:        []config.AUR{{}},
		},
		testctx.GitHubTokenType,
		testctx.WithVersion("1.2.1"),
		testctx.WithCurrentTag("v1.2.1"),
		testctx.WithSemver(1, 2, 1, ""),
	)

	path := filepath.Join(folder, "dist/foo_linux_amd64/foo")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "foo_linux_amd64",
		Path:    path,
		Goos:    "linux",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableBinary,
		Extra: map[string]any{
			artifact.ExtraID:     "foo",
			artifact.ExtraFormat: "binary",
			artifact.ExtraBinary: "foo",
		},
	})
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, runAll(ctx, client.NewMock()))

	pkgbuild := filepath.Join(folder, "aur", "foo-bin.pkgbuild")
	runPackageWithSource(t, pkgbuild, "x86_64", "foo-bin_1.2.1_x86_64.binary", "binary payload")
}

func TestRunPipeNoUpload(t *testing.T) {
	folder := t.TempDir()
	testPublish := func(tb testing.TB, modifier func(ctx *context.Context)) {
		tb.Helper()
		ctx := testctx.WrapWithCfg(
			t.Context(),
			config.Project{
				Dist:        folder,
				ProjectName: "foo",
				Release:     config.Release{},
				AURs:        []config.AUR{{}},
			},
			testctx.GitHubTokenType,
			testctx.WithCurrentTag("v1.0.1"),
			testctx.WithSemver(1, 0, 1, ""),
		)

		path := filepath.Join(folder, "whatever.tar.gz")
		f, err := os.Create(path)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		ctx.Artifacts.Add(&artifact.Artifact{
			Name:    "bin",
			Path:    path,
			Goos:    "linux",
			Goarch:  "amd64",
			Goamd64: "v1",
			Type:    artifact.UploadableArchive,
			Extra: map[string]any{
				artifact.ExtraID:       "foo",
				artifact.ExtraFormat:   "tar.gz",
				artifact.ExtraBinaries: []string{"foo"},
			},
		})

		modifier(ctx)

		require.NoError(t, Pipe{}.Default(ctx))
		client := client.NewMock()
		require.NoError(t, runAll(ctx, client))
		t.Log(Pipe{}.Publish(ctx))
		testlib.AssertSkipped(t, Pipe{}.Publish(ctx))
		require.False(t, client.CreatedFile)
	}

	t.Run("skip upload true", func(t *testing.T) {
		testPublish(t, func(ctx *context.Context) {
			ctx.Config.AURs[0].SkipUpload = "true"
			ctx.Semver.Prerelease = ""
		})
	})
	t.Run("skip upload auto", func(t *testing.T) {
		testPublish(t, func(ctx *context.Context) {
			ctx.Config.AURs[0].SkipUpload = "auto"
			ctx.Semver.Prerelease = "beta1"
		})
	})
	t.Run("skip upload template", func(t *testing.T) {
		testPublish(t, func(ctx *context.Context) {
			ctx.Config.AURs[0].SkipUpload = "{{ .IsSnapshot }}"
			ctx.Snapshot = true
		})
	})
}

func TestRunEmptyTokenType(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			Release:     config.Release{},
			AURs: []config.AUR{
				{},
			},
		},
		testctx.WithGitInfo(context.GitInfo{CurrentTag: "v1.0.1"}),
		testctx.WithSemver(1, 0, 1, ""),
	)
	path := filepath.Join(folder, "whatever.tar.gz")
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "bin",
		Path:   path,
		Goos:   "linux",
		Goarch: "amd64",
		Type:   artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:       "foo",
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"foo"},
		},
	})
	client := client.NewMock()
	require.NoError(t, runAll(ctx, client))
}

func TestDefault(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			ProjectName: "myproject",
			AURs:        []config.AUR{{}},
		}, testctx.GitHubTokenType)
		require.NoError(t, Pipe{}.Default(ctx))
		require.Equal(t, config.AUR{
			Name:                  "myproject-bin",
			Conflicts:             []string{"myproject"},
			Provides:              []string{"myproject"},
			Rel:                   "1",
			CommitMessageTemplate: defaultCommitMsg,
			Goamd64:               "v1",
			CommitAuthor: config.CommitAuthor{
				Name:  "goreleaserbot",
				Email: "bot@goreleaser.com",
			},
		}, ctx.Config.AURs[0])
	})

	t.Run("name-without-bin-suffix", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			ProjectName: "myproject",
			AURs: []config.AUR{
				{
					Name: "foo",
				},
			},
		}, testctx.GitHubTokenType)
		require.NoError(t, Pipe{}.Default(ctx))
		require.Equal(t, config.AUR{
			Name:                  "foo-bin",
			Conflicts:             []string{"myproject"},
			Provides:              []string{"myproject"},
			Rel:                   "1",
			CommitMessageTemplate: defaultCommitMsg,
			Goamd64:               "v1",
			CommitAuthor: config.CommitAuthor{
				Name:  "goreleaserbot",
				Email: "bot@goreleaser.com",
			},
		}, ctx.Config.AURs[0])
	})

	t.Run("partial", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			ProjectName: "myproject",
			AURs: []config.AUR{
				{
					Conflicts: []string{"somethingelse"},
					Goamd64:   "v3",
				},
			},
		}, testctx.GitHubTokenType)
		require.NoError(t, Pipe{}.Default(ctx))
		require.Equal(t, config.AUR{
			Name:                  "myproject-bin",
			Conflicts:             []string{"somethingelse"},
			Provides:              []string{"myproject"},
			Rel:                   "1",
			CommitMessageTemplate: defaultCommitMsg,
			Goamd64:               "v3",
			CommitAuthor: config.CommitAuthor{
				Name:  "goreleaserbot",
				Email: "bot@goreleaser.com",
			},
		}, ctx.Config.AURs[0])
	})
}

func TestSkip(t *testing.T) {
	t.Run("skip", func(t *testing.T) {
		require.True(t, Pipe{}.Skip(testctx.Wrap(t.Context())))
	})
	t.Run("skip flag", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			AURs: []config.AUR{
				{},
			},
		}, testctx.Skip(skips.AUR))
		require.True(t, Pipe{}.Skip(ctx))
	})
	t.Run("dont skip", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			AURs: []config.AUR{
				{},
			},
		})
		require.False(t, Pipe{}.Skip(ctx))
	})
}

func requireEqualRepoFilesMap(tb testing.TB, repoDir, url string, files map[string]string) {
	tb.Helper()
	dir := tb.TempDir()
	_, err := git.Run(testctx.Wrap(tb.Context()), "-C", dir, "clone", url, "repo")
	require.NoError(tb, err)

	for reponame, distpath := range files {
		bts, err := os.ReadFile(distpath)
		require.NoError(tb, err)
		ext := filepath.Ext(distpath)
		golden.RequireEqualExt(tb, bts, ext)

		bts, err = os.ReadFile(filepath.Join(dir, "repo", repoDir, reponame))
		require.NoError(tb, err)
		golden.RequireEqualExt(tb, bts, ext)
	}
}

func requireEqualRepoFiles(tb testing.TB, distDir, repoDir, name, url string) {
	tb.Helper()
	requireEqualRepoFilesMap(tb, repoDir, url, map[string]string{
		"PKGBUILD": filepath.Join(distDir, "aur", name+"-bin.pkgbuild"),
		".SRCINFO": filepath.Join(distDir, "aur", name+"-bin.srcinfo"),
	})
}

func TestRunPipeTemplatedDescriptionWithQuotes(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			AURs: []config.AUR{{
				Description: "{{ .Env.DESC }}",
				Homepage:    "https://example.com/~o'brien",
				License:     "Nobody's",
				Provides:    []string{"fo'o", "bar"},
			}},
			Env: []string{`DESC=Let's go`},
		},
		testctx.GitHubTokenType,
		testctx.WithVersion("1.2.1"),
		testctx.WithCurrentTag("v1.2.1"),
		testctx.WithSemver(1, 2, 1, ""),
	)

	path := filepath.Join(folder, "foo_linux_amd64")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "foo_linux_amd64",
		Path:    path,
		Goos:    "linux",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableBinary,
		Extra: map[string]any{
			artifact.ExtraID:     "foo",
			artifact.ExtraFormat: "binary",
			artifact.ExtraBinary: "foo",
		},
	})
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, runAll(ctx, client.NewMock()))

	bts, err := os.ReadFile(filepath.Join(folder, "aur", "foo-bin.pkgbuild"))
	require.NoError(t, err)
	require.Contains(t, string(bts), `pkgdesc='Let'\''s go'`)
	require.Contains(t, string(bts), `url='https://example.com/~o'\''brien'`)
	require.Contains(t, string(bts), `license=('Nobody'\''s')`)
	require.Contains(t, string(bts), `provides=('fo'\''o' 'bar')`)
}

func TestRunPipeDescriptionIsTemplatedOnce(t *testing.T) {
	for _, description := range []string{
		`It's {{ "{{ .Env.SECRET }}" }} and {{ "{{ .Tag }}" }}`,
		`{{ .Env.DESCRIPTION }}`,
		`{{ .TagSubject }}`,
	} {
		t.Run(description, func(t *testing.T) {
			folder := t.TempDir()
			ctx := testctx.WrapWithCfg(
				t.Context(),
				config.Project{
					Dist:        folder,
					ProjectName: "foo",
					AURs: []config.AUR{{
						Description: description,
					}},
					Env: []string{
						`DESCRIPTION=It's {{ .Env.SECRET }} and {{ .Tag }}`,
						`SECRET=do-not-expand`,
					},
				},
				testctx.GitHubTokenType,
				testctx.WithVersion("1.2.1"),
				testctx.WithCurrentTag("v1.2.1"),
				testctx.WithSemver(1, 2, 1, ""),
			)
			ctx.Git.TagSubject = `It's {{ .Env.SECRET }} and {{ .Tag }}`

			path := filepath.Join(folder, "foo_linux_amd64")
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:    "foo_linux_amd64",
				Path:    path,
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableBinary,
				Extra: map[string]any{
					artifact.ExtraID:     "foo",
					artifact.ExtraFormat: "binary",
					artifact.ExtraBinary: "foo",
				},
			})
			f, err := os.Create(path)
			require.NoError(t, err)
			require.NoError(t, f.Close())

			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, runAll(ctx, client.NewMock()))

			pkgbuild, err := os.ReadFile(filepath.Join(folder, "aur", "foo-bin.pkgbuild"))
			require.NoError(t, err)
			require.NotContains(t, string(pkgbuild), "do-not-expand")
			require.Contains(t, string(pkgbuild), "pkgdesc='It'\\''s {{ .Env.SECRET }} and {{ .Tag }}'\n")

			srcinfo, err := os.ReadFile(filepath.Join(folder, "aur", "foo-bin.srcinfo"))
			require.NoError(t, err)
			require.NotContains(t, string(srcinfo), "do-not-expand")
			require.Contains(t, string(srcinfo), "\tpkgdesc = It's {{ .Env.SECRET }} and {{ .Tag }}\n")
		})
	}
}

func TestRunPipeMetadataQuotingIsLossless(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			AURs: []config.AUR{{
				Description: `Let's inspect $HOME and this is a "test"`,
			}},
		},
		testctx.GitHubTokenType,
		testctx.WithVersion("1.2.1"),
		testctx.WithCurrentTag("v1.2.1"),
		testctx.WithSemver(1, 2, 1, ""),
	)

	path := filepath.Join(folder, "foo_linux_amd64")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "foo_linux_amd64",
		Path:    path,
		Goos:    "linux",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableBinary,
		Extra: map[string]any{
			artifact.ExtraID:     "foo",
			artifact.ExtraFormat: "binary",
			artifact.ExtraBinary: "foo",
		},
	})
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, runAll(ctx, client.NewMock()))

	desc := sourcePkgDesc(t, filepath.Join(folder, "aur", "foo-bin.pkgbuild"))
	require.Equal(t, `Let's inspect $HOME and this is a "test"`, desc)
}

func sourcePkgDesc(tb testing.TB, pkgbuild string) string {
	tb.Helper()
	cmd := exec.CommandContext(tb.Context(), "bash", "-c", `source "$1"; printf '%s' "$pkgdesc"`, "bash", pkgbuild)
	cmd.Env = append(os.Environ(), "HOME=/expanded-home")
	out, err := cmd.Output()
	require.NoError(tb, err)
	return string(out)
}

func runPackage(tb testing.TB, pkgbuild, carch, sourceDir, payload string) {
	tb.Helper()
	runPackageWithSource(tb, pkgbuild, carch, filepath.Join(sourceDir, "foo"), payload)
}

func runPackageWithSource(tb testing.TB, pkgbuild, carch, sourcePath, payload string) {
	tb.Helper()
	workdir := tb.TempDir()
	source := filepath.Join(workdir, sourcePath)
	require.NoError(tb, os.MkdirAll(filepath.Dir(source), 0o755))
	require.NoError(tb, os.WriteFile(source, []byte(payload), 0o644))

	fakebin := tb.TempDir()
	install := filepath.Join(fakebin, "install")
	require.NoError(tb, os.WriteFile(install, []byte(`#!/bin/sh
set -e
src=
dst=
for arg do
	case "$arg" in
		-*) ;;
		*) if [ -z "$src" ]; then src="$arg"; else dst="$arg"; fi ;;
	esac
done
mkdir -p "$(dirname "$dst")"
cp "$src" "$dst"
`), 0o755))

	pkgdir := filepath.Join(workdir, "pkg")
	cmd := exec.CommandContext(tb.Context(), "bash", "-c", `source "$1"; pkgdir="$2"; CARCH="$3"; package`, "bash", pkgbuild, pkgdir, carch)
	cmd.Dir = workdir
	cmd.Env = append(os.Environ(), "PATH="+fakebin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	require.NoError(tb, err, string(out))

	bts, err := os.ReadFile(filepath.Join(pkgdir, "usr/bin/foo"))
	require.NoError(tb, err)
	require.Equal(tb, payload, string(bts))
}

func TestDefaultDuplicateNames(t *testing.T) {
	newCtx := func(names ...string) *context.Context {
		cfg := config.Project{ProjectName: "tool"}
		for _, name := range names {
			cfg.AURs = append(cfg.AURs, config.AUR{Name: name})
		}
		return testctx.WrapWithCfg(t.Context(), cfg)
	}

	t.Run("duplicate", func(t *testing.T) {
		require.ErrorContains(
			t,
			Pipe{}.Default(newCtx("tool", "tool")),
			"found 2 aurs with the ID 'tool-bin', please fix your config",
		)
	})

	t.Run("duplicate default name", func(t *testing.T) {
		require.ErrorContains(
			t,
			Pipe{}.Default(newCtx("", "")),
			"found 2 aurs with the ID 'tool-bin', please fix your config",
		)
	})

	t.Run("duplicate even if disabled", func(t *testing.T) {
		cfg := config.Project{ProjectName: "tool"}
		cfg.AURs = []config.AUR{
			{Name: "tool", Disable: "true"},
			{Name: "tool"},
		}
		require.ErrorContains(
			t,
			Pipe{}.Default(testctx.WrapWithCfg(t.Context(), cfg)),
			"found 2 aurs with the ID 'tool-bin', please fix your config",
		)
	})

	t.Run("unique", func(t *testing.T) {
		require.NoError(t, Pipe{}.Default(newCtx("tool", "other-tool")))
	})
}
