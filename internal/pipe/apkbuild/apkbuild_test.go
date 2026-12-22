package apkbuild

import (
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/client"
	"github.com/goreleaser/goreleaser/v2/internal/git"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/metadata"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/snapshot"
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

func TestShellQuote(t *testing.T) {
	require.Equal(t, `'It'"'"'s "$HOME"'`, shellQuote(`It's "$HOME"`))
}

func TestToAPKArch(t *testing.T) {
	for _, tt := range []struct {
		goarch string
		goarm  string
		want   string
	}{
		{goarch: "amd64", want: "x86_64"},
		{goarch: "386", want: "x86"},
		{goarch: "arm64", want: "aarch64"},
		{goarch: "arm", goarm: "6", want: "armhf"},
		{goarch: "arm", goarm: "7", want: "armv7"},
		{goarch: "ppc64le", want: "ppc64le"},
		{goarch: "s390x", want: "s390x"},
		{goarch: "riscv64", want: "riscv64"},
		{goarch: "darwin"},
	} {
		t.Run(tt.goarch+tt.goarm, func(t *testing.T) {
			require.Equal(t, tt.want, toAPKArch(tt.goarch, tt.goarm))
		})
	}
	t.Run("default GOARM", func(t *testing.T) {
		t.Setenv("GORELEASER_EXPERIMENTAL", "")
		require.Equal(t, "armhf", toAPKArch("arm", ""))
	})
	t.Run("experimental default GOARM", func(t *testing.T) {
		t.Setenv("GORELEASER_EXPERIMENTAL", "defaultgoarm")
		require.Equal(t, "armv7", toAPKArch("arm", ""))
	})
}

func TestToAPKVersion(t *testing.T) {
	for input, expected := range map[string]string{
		"1.2.3":                "1.2.3",
		"1.2.3-rc":             "1.2.3_rc",
		"1.2.3-rc1":            "1.2.3_rc1",
		"1.2.3-beta2":          "1.2.3_beta2",
		"1.2.3-beta9":          "1.2.3_beta9",
		"1.2.3-alpha1":         "1.2.3_alpha1",
		"1.2.3-pre":            "1.2.3_pre",
		"1.2.3-rc1+build.1":    "1.2.3_rc1",
		"1.2.3-rc+build.1":     "1.2.3_rc",
		"1.2.3+build.1":        "1.2.3",
		"1.2.3+ci-SNAPSHOT-42": "1.2.3",
	} {
		t.Run(input, func(t *testing.T) {
			got, err := toAPKVersion(input, false)
			require.NoError(t, err)
			require.Equal(t, expected, got)
		})
	}

	for _, input := range []string{
		"1.2.3-dev",
		"1.2.3-dev.1",
		"1.2.3-dev.2",
		"1.2.3-dev.10",
		"1.2.3-nightly.1",
		"1.2.3-nightly.2",
		"1.2.3-preview.1",
		"1.2.3-preview1",
		"1.2.3-1",
	} {
		t.Run(input+" has an unsupported label", func(t *testing.T) {
			_, err := toAPKVersion(input, false)
			require.ErrorContains(t, err, "supported labels are alpha, beta, pre, and rc")
		})
	}

	for _, input := range []string{
		"1.2.3-dev.abc",
		"1.2.3-beta.foo",
		"1.2.3-rc.1-2",
		"1.2.3-rc-",
		"1.2.3-dev_1",
		"1.2.3-0abc",
		"1.2.3-beta.1",
		"1.2.3-rc.2",
		"1.2.3-beta.1.1",
		"1.2.3-rc-1",
		"1.2.3-rc1.1",
		"1.2.3-pre.10",
		"1.2.3-rc1-2",
		"1.2.3-rc01",
		"1.2.3-beta007",
		"1.2.3-pre10",
		"1.2.3-beta10",
		"1.2.3-rc10",
		"1.2.3-RC1",
		"1.2.3-Beta1",
	} {
		t.Run(input+" is rejected", func(t *testing.T) {
			_, err := toAPKVersion(input, false)
			require.ErrorContains(t, err, "cannot be converted to an ordered apk version")
		})
	}

	for _, input := range []string{"1.2.3-beta10", "1.2.3-rc10"} {
		t.Run(input+" requires a single digit", func(t *testing.T) {
			_, err := toAPKVersion(input, false)
			require.ErrorContains(t, err, "use at most one digit after the label")
		})
	}

	for _, input := range []string{"1.2.3-RC1", "1.2.3-Beta1"} {
		t.Run(input+" requires a lowercase label", func(t *testing.T) {
			_, err := toAPKVersion(input, false)
			require.ErrorContains(t, err, "use a lowercase label")
		})
	}

	for _, input := range []string{"1.2.3-beta.1", "1.2.3-rc-1", "1.2.3-rc1.1"} {
		t.Run(input+" suggests the undotted form", func(t *testing.T) {
			_, err := toAPKVersion(input, false)
			require.ErrorContains(t, err, `"rc1"`)
		})
	}

	valid := `^[0-9]+(?:\.[0-9]+)*(?:_(?:alpha|beta|pre|rc|cvs|svn|git|hg|p)[0-9]*)*$`
	for _, version := range []string{
		"1.2.3+build.1",
		"1.2.3-SNAPSHOT-deadbeef",
		"1.2.3-rc1-SNAPSHOT-deadbeef",
	} {
		t.Run(version+" is valid", func(t *testing.T) {
			got, err := toAPKVersion(version, true)
			require.NoError(t, err)
			require.Regexp(t, valid, got)
		})
	}

	t.Run("snapshot with an unsupported label", func(t *testing.T) {
		_, err := toAPKVersion("1.2.3-dev.1-SNAPSHOT-deadbeef", true)
		require.ErrorContains(t, err, "supported labels are alpha, beta, pre, and rc")
	})

	require.LessOrEqual(t, len(toAPKVersionNumber("SNAPSHOT-deadbeef")), 20)
}

func TestToAPKVersionOrder(t *testing.T) {
	testlib.OnlyOnLinux(t, "apk only works on linux")
	testlib.CheckPath(t, "apk")
	for _, versions := range [][]string{
		{"1.2.3-alpha1", "1.2.3-beta1", "1.2.3-rc1", "1.2.3"},
		{"1.2.3-beta1", "1.2.3-beta2", "1.2.3-beta9", "1.2.3"},
		{"1.2.3-rc", "1.2.3-rc1", "1.2.3"},
		{"1.2.3-rc+build.1", "1.2.3-rc1"},
	} {
		requireAPKVersionOrder(t, versions)
	}
}

func TestToAPKVersionRejectsUnorderedSuffixes(t *testing.T) {
	for _, versions := range [][2]string{
		{"1.2.3-beta10", "1.2.3-beta2"},
		{"1.2.3-rc10", "1.2.3-rc2"},
		{"1.2.3-RC1", "1.2.3-rc1"},
	} {
		t.Run(versions[0]+" before "+versions[1], func(t *testing.T) {
			require.True(t, semver.MustParse(versions[0]).LessThan(semver.MustParse(versions[1])))
			_, err := toAPKVersion(versions[0], false)
			require.Error(t, err)
		})
	}
}

func TestRunDefaultSnapshot(t *testing.T) {
	for version, prefix := range map[string]string{
		"1.2.3":                "1.2.3",
		"1.2.3-rc1":            "1.2.3_rc1",
		"1.2.3+ci-SNAPSHOT-42": "1.2.3",
	} {
		t.Run(version, func(t *testing.T) {
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist:        t.TempDir(),
				ProjectName: "foo",
				APKBuilds: []config.APKBuild{{
					Description: "Foo",
					Homepage:    "https://example.com",
					License:     "MIT",
					URLTemplate: "https://example.com/{{ .ArtifactName }}",
				}},
			}, testctx.Snapshot, testctx.WithVersion(version))
			ctx.Git.ShortCommit = "deadbeef"
			addArtifact(t, ctx, artifact.Artifact{
				Name: "foo", Goos: "linux", Goarch: "amd64", Goamd64: "v1", Type: artifact.UploadableBinary,
				Extra: map[string]any{artifact.ExtraFormat: "binary", artifact.ExtraBinary: "foo"},
			})

			require.NoError(t, snapshot.Pipe{}.Default(ctx))
			require.NoError(t, snapshot.Pipe{}.Run(ctx))
			require.Equal(t, version+"-SNAPSHOT-deadbeef", ctx.Version)
			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, runAll(ctx, client.NewMock()))

			content, err := os.ReadFile(filepath.Join(ctx.Config.Dist, "apkbuild", "foo.apkbuild"))
			require.NoError(t, err)
			require.Contains(t, string(content), "pkgver='"+prefix+"_git"+toAPKVersionNumber("snapshot-deadbeef")+"'")
		})
	}
}

func requireAPKVersionOrder(t *testing.T, versions []string) {
	t.Helper()
	for i := 1; i < len(versions); i++ {
		require.Truef(t, semver.MustParse(versions[i-1]).LessThan(semver.MustParse(versions[i])), "%s should sort before %s", versions[i-1], versions[i])
		older, err := toAPKVersion(versions[i-1], false)
		require.NoError(t, err)
		newer, err := toAPKVersion(versions[i], false)
		require.NoError(t, err)
		output, err := exec.CommandContext(t.Context(), "apk", "version", "--test", older, newer).CombinedOutput()
		require.NoError(t, err, string(output))
		require.Equalf(t, "<", strings.TrimSpace(string(output)), "%s should sort before %s", older, newer)
	}
}

func TestDefaultPackage(t *testing.T) {
	for name, tt := range map[string]struct {
		artifact artifact.Artifact
		expect   string
	}{
		"binary path": {
			artifact: artifact.Artifact{
				Type: artifact.UploadableBinary,
				Extra: map[string]any{
					artifact.ExtraBinary: "bin/foo",
				},
			},
			expect: `install -Dm755 "$srcdir/$_source" "$pkgdir"/usr/bin/'foo'`,
		},
		"archive path": {
			artifact: artifact.Artifact{
				Type: artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraWrappedIn: "wrapped",
					artifact.ExtraBinaries:  []string{"bin/foo"},
				},
			},
			expect: `install -Dm755 "$srcdir"/'wrapped/bin/foo' "$pkgdir"/usr/bin/'foo'`,
		},
		"stripped archive path": {
			artifact: artifact.Artifact{
				Type: artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraWrappedIn: "wrapped",
					artifact.ExtraBinaries:  []string{"foo"},
				},
			},
			expect: `install -Dm755 "$srcdir"/'wrapped/foo' "$pkgdir"/usr/bin/'foo'`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := defaultPackage(&tt.artifact)
			require.NoError(t, err)
			require.Equal(t, tt.expect, got)
		})
	}
}

func TestDefault(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foo",
		APKBuilds: []config.APKBuild{
			{},
			{Options: []string{"!strip"}},
		},
	})
	require.NoError(t, Pipe{}.Default(ctx))

	got := ctx.Config.APKBuilds[0]
	require.Equal(t, "foo", got.Name)
	require.Equal(t, "0", got.Rel)
	require.Equal(t, []string{"!check"}, got.Options)
	require.Equal(t, "v1", got.Goamd64)
	require.Equal(t, defaultCommitMsg, got.CommitMessageTemplate)
	require.Equal(t, "goreleaserbot", got.CommitAuthor.Name)
	require.Equal(t, "bot@goreleaser.com", got.CommitAuthor.Email)
	require.Equal(t, []string{"!strip", "!check"}, ctx.Config.APKBuilds[1].Options)
}

func TestSkip(t *testing.T) {
	t.Run("no config", func(t *testing.T) {
		require.True(t, Pipe{}.Skip(testctx.Wrap(t.Context())))
	})
	t.Run("skip flag", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			APKBuilds: []config.APKBuild{{}},
		}, testctx.Skip(skips.APKBuild))
		require.True(t, Pipe{}.Skip(ctx))
	})
	t.Run("configured", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			APKBuilds: []config.APKBuild{{}},
		})
		require.False(t, Pipe{}.Skip(ctx))
	})
}

func TestRunAllArchitectures(t *testing.T) {
	dist := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        dist,
			ProjectName: "foo",
			APKBuilds: []config.APKBuild{{
				IDs:         []string{"foo"},
				Description: `It's "$HOME"`,
				Homepage:    "https://example.com",
				License:     "MIT",
				Depends:     []string{"ca-certificates"},
				MakeDepends: []string{"tar"},
				Provides:    []string{"foo-cli"},
				Replaces:    []string{"old-foo"},
				URLTemplate: "https://example.com/releases/{{ .ArtifactName }}",
			}},
		},
		testctx.WithCurrentTag("v1.2.3"),
		testctx.WithVersion("1.2.3"),
	)

	architectures := []struct {
		goarch string
		goarm  string
		goamd  string
		alpine string
	}{
		{goarch: "amd64", goamd: "v1", alpine: "x86_64"},
		{goarch: "386", alpine: "x86"},
		{goarch: "arm64", alpine: "aarch64"},
		{goarch: "arm", goarm: "6", alpine: "armhf"},
		{goarch: "arm", goarm: "7", alpine: "armv7"},
		{goarch: "ppc64le", alpine: "ppc64le"},
		{goarch: "s390x", alpine: "s390x"},
		{goarch: "riscv64", alpine: "riscv64"},
	}
	for _, arch := range architectures {
		name := fmt.Sprintf("foo_%s%s.tar.gz", arch.goarch, arch.goarm)
		addArtifact(t, ctx, artifact.Artifact{
			Name:    name,
			Goos:    "linux",
			Goarch:  arch.goarch,
			Goarm:   arch.goarm,
			Goamd64: arch.goamd,
			Type:    artifact.UploadableArchive,
			Extra: map[string]any{
				artifact.ExtraID:        "foo",
				artifact.ExtraFormat:    "tar.gz",
				artifact.ExtraWrappedIn: "wrapped-" + arch.alpine,
				artifact.ExtraBinaries:  []string{"foo"},
			},
		})
	}
	addArtifact(t, ctx, artifact.Artifact{
		Name:    "ignored_v3.tar.gz",
		Goos:    "linux",
		Goarch:  "amd64",
		Goamd64: "v3",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:       "foo",
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"foo"},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, runAll(ctx, client.NewMock()))

	file := filepath.Join(dist, "apkbuild", "foo.apkbuild")
	require.FileExists(t, file)
	content, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Contains(t, string(content), `pkgdesc='It'"'"'s "$HOME"'`)
	require.Contains(t, string(content), `arch='aarch64 armhf armv7 ppc64le riscv64 s390x x86 x86_64'`)
	require.Contains(t, string(content), `options='!check' # prebuilt binaries`)
	require.Contains(t, string(content), `install -Dm755 "$srcdir"/'wrapped-x86_64/foo' "$pkgdir"/usr/bin/'foo'`)
	require.Contains(t, string(content), "\t\tx86_64)\n\t\t\tinstall -Dm755")
	require.NotContains(t, string(content), "ignored_v3")

	testlib.SkipIfWindows(t, "APKBUILD is a POSIX shell script")
	testlib.CheckPath(t, "sh")
	cmd := exec.CommandContext(t.Context(), "sh", "-n", file)
	require.NoError(t, cmd.Run())

	for _, arch := range architectures {
		t.Run(arch.alpine, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "sh", "-c", `. "$1"; printf '%s\n%s\n%s\n' "$_source" "$_url" "$sha512sums"`, "sh", file)
			cmd.Env = append(os.Environ(), "CARCH="+arch.alpine)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			require.Len(t, lines, 3)
			require.Equal(t, "foo-1.2.3-"+arch.alpine+".tar.gz", lines[0])
			require.Contains(t, lines[1], "https://example.com/releases/foo_")
			require.Len(t, strings.Fields(lines[2])[0], 128)
			require.Equal(t, lines[0], strings.Fields(lines[2])[1])

			cmd = exec.CommandContext(t.Context(), "sh", "-c", `. "$1"; install() { printf '%s\n' "$@"; }; package`, "sh", file)
			cmd.Env = append(os.Environ(), "CARCH="+arch.alpine, "srcdir=/src", "pkgdir=/pkg")
			out, err = cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			require.Equal(t, []string{
				"-Dm755",
				"/src/wrapped-" + arch.alpine + "/foo",
				"/pkg/usr/bin/foo",
			}, strings.Split(strings.TrimSpace(string(out)), "\n"))
		})
	}

	generated := ctx.Artifacts.Filter(artifact.ByType(artifact.APKBuild)).List()
	require.Len(t, generated, 1)
	require.Equal(t, "APKBUILD", generated[0].Name)
}

func TestRunAndPublish(t *testing.T) {
	summaryFile := filepath.Join(t.TempDir(), "summary.md")
	t.Setenv("GITHUB_STEP_SUMMARY", summaryFile)
	repoURL := testlib.GitMakeBareRepository(t)
	key := testlib.MakeNewSSHKey(t, "")
	dist := t.TempDir()
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        dist,
			ProjectName: "foo",
			APKBuilds: []config.APKBuild{{
				Description: "Foo command",
				Homepage:    "https://example.com",
				License:     "MIT",
				URLTemplate: "https://example.com/{{ .ArtifactName }}",
				GitURL:      repoURL,
				PrivateKey:  key,
				Directory:   "testing/foo",
			}},
		},
		testctx.WithCurrentTag("v1.0.0"),
		testctx.WithSemver(1, 0, 0, ""),
		testctx.WithVersion("1.0.0"),
		testctx.WithEnv(map[string]string{"APKBUILD_REPO_TOKEN": repoURL}),
	)
	addArtifact(t, ctx, artifact.Artifact{
		Name:    "foo_linux_amd64",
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
	require.NoError(t, runAll(ctx, client.NewMock()))
	require.NoError(t, Pipe{}.Publish(ctx))

	cloneDir := t.TempDir()
	_, err := git.Run(t.Context(), "-C", cloneDir, "clone", repoURL, "repo")
	require.NoError(t, err)
	published := filepath.Join(cloneDir, "repo", "testing", "foo", "APKBUILD")
	require.FileExists(t, published)
	content, err := os.ReadFile(published)
	require.NoError(t, err)
	require.Contains(t, string(content), `install -Dm755 "$srcdir/$_source" "$pkgdir"/usr/bin/'foo'`)
	summary, err := os.ReadFile(summaryFile)
	require.NoError(t, err)
	require.Contains(t, string(summary), "Pushed Alpine Linux package `foo` to `$APKBUILD_REPO_TOKEN`")
	require.NotContains(t, string(summary), repoURL)
}

func TestDuplicateNamesPublishIndependentlyToDefaultBranches(t *testing.T) {
	masterRepo := testlib.GitMakeBareRepository(t)
	mainRepo := testlib.GitMakeBareRepository(t)
	_, err := git.Run(t.Context(), "--git-dir", mainRepo, "symbolic-ref", "HEAD", "refs/heads/main")
	require.NoError(t, err)

	key := testlib.MakeNewSSHKey(t, "")
	ctx := testctx.WrapWithCfg(
		t.Context(),
		config.Project{
			Dist:        t.TempDir(),
			ProjectName: "foo",
			APKBuilds: []config.APKBuild{
				{
					Description: "Master package",
					Homepage:    "https://example.com/master",
					License:     "MIT",
					URLTemplate: "https://example.com/{{ .ArtifactName }}",
					GitURL:      masterRepo,
					PrivateKey:  key,
					Directory:   "testing/foo",
				},
				{
					Description: "Main package",
					Homepage:    "https://example.com/main",
					License:     "Apache-2.0",
					URLTemplate: "https://example.com/{{ .ArtifactName }}",
					GitURL:      mainRepo,
					PrivateKey:  key,
					Directory:   "community/foo",
				},
			},
		},
		testctx.WithCurrentTag("v1.0.0"),
		testctx.WithVersion("1.0.0"),
	)
	addArtifact(t, ctx, artifact.Artifact{
		Name:    "foo_linux_amd64",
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
	require.NoError(t, runAll(ctx, client.NewMock()))
	generated := ctx.Artifacts.Filter(artifact.ByType(artifact.APKBuild)).List()
	require.Len(t, generated, 2)
	require.NotEqual(t, generated[0].Path, generated[1].Path)
	require.NoError(t, Pipe{}.Publish(ctx))

	require.Contains(t, catBareFile(t, masterRepo, "master", "testing/foo/APKBUILD"), `pkgdesc='Master package'`)
	require.Contains(t, catBareFile(t, mainRepo, "main", "community/foo/APKBUILD"), `pkgdesc='Main package'`)
}

func TestPublishSharedRepository(t *testing.T) {
	const (
		tmplURL = "{{ .Env.APKBUILD_REPO }}"
		credURL = "https://user:dummy-secret@example.com/repo.git"
	)
	for name, tc := range map[string]struct {
		urls, dirs [2]string
		space      bool
		posix      bool
		windows    bool
	}{
		"same path":                  {urls: [2]string{"", ""}},
		"same path templated":        {urls: [2]string{"", tmplURL}},
		"different dirs":             {dirs: [2]string{"testing/foo", "testing/bar"}},
		"first not uploaded":         {urls: [2]string{"-", ""}},
		"first skip_upload":          {urls: [2]string{"skip", ""}},
		"same path with credentials": {urls: [2]string{credURL, credURL}},
		"same path file url":         {urls: [2]string{"", "file"}},
		"same path file url slashes": {urls: [2]string{"", "file slashes"}},
		"same path relative":         {urls: [2]string{"", "relative"}},
		"first without key":          {urls: [2]string{"nokey", ""}},
		"same path escaped file url": {urls: [2]string{"", "escaped"}, space: true},
		"same path localhost url":    {urls: [2]string{"", "localhost"}, space: true, posix: true},
		"same path uppercase host":   {urls: [2]string{"", "LOCALHOST"}, space: true, posix: true},
		"same path other host":       {urls: [2]string{"", "example.invalid"}, space: true, posix: true},
		"same path without .git":     {urls: [2]string{"nosuffix", "escaped"}, space: true},
		"same path symlink":          {urls: [2]string{"symlink", ""}},
		"same path symlink parent":   {urls: [2]string{"symlink parent", ""}, posix: true},
		"dir is a file":              {dirs: [2]string{"testing", "testing/APKBUILD"}},
		"same path backslash dir":    {dirs: [2]string{"testing/foo", `testing\foo`}, windows: true},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.posix {
				testlib.SkipIfWindows(t, "windows resolves file url hosts and .. differently")
			}
			if tc.windows && !testlib.IsWindows() {
				t.Skip("backslash is only a separator on windows")
			}
			repo := testlib.GitMakeBareRepository(t)
			if tc.space {
				repo = filepath.ToSlash(filepath.Join(t.TempDir(), "pkg dir.git"))
				_, err := git.Run(t.Context(), "-c", "init.defaultBranch=master", "init", "--bare", repo)
				require.NoError(t, err)
			}
			dist := t.TempDir()
			key := testlib.MakeNewSSHKey(t, "")
			apk := func(name, url, dir string) config.APKBuild {
				var skip string
				pkey := key
				switch url {
				case "":
					url = repo
				case "file":
					url = "file://" + repo
				case "file slashes":
					url = "file:///" + strings.TrimPrefix(repo, "/")
				case "relative":
					// Git resolves it from the directory that contains the checkouts.
					rel, err := filepath.Rel(filepath.Join(dist, "git"), repo)
					require.NoError(t, err)
					url = filepath.ToSlash(rel)
				case "escaped":
					url = "file://" + strings.ReplaceAll(repo, " ", "%20")
				case "localhost", "LOCALHOST", "example.invalid":
					url = "file://" + url + strings.ReplaceAll(repo, " ", "%20")
				case "nosuffix":
					url = strings.TrimSuffix(repo, ".git")
				case "symlink":
					url = filepath.ToSlash(filepath.Join(t.TempDir(), "link.git"))
					require.NoError(t, os.Symlink(repo, url))
				case "symlink parent":
					link := filepath.Join(t.TempDir(), "link")
					require.NoError(t, os.Symlink(repo, link))
					url = link + "/../" + filepath.Base(repo)
				case "nokey":
					url = repo
					pkey = ""
				case "-":
					url = ""
				case "skip":
					url = "{{ .Env.APKBUILD_UNSET }}"
					skip = "true"
				}
				return config.APKBuild{
					SkipUpload:  skip,
					Name:        name,
					Description: name + " package",
					Homepage:    "https://example.com",
					License:     "MIT",
					URLTemplate: "https://example.com/{{ .ArtifactName }}",
					GitURL:      url,
					PrivateKey:  pkey,
					Directory:   dir,
				}
			}
			ctx := testctx.WrapWithCfg(
				t.Context(),
				config.Project{
					Dist:        dist,
					ProjectName: "foo",
					APKBuilds: []config.APKBuild{
						apk("foo", tc.urls[0], tc.dirs[0]),
						apk("bar", tc.urls[1], tc.dirs[1]),
					},
				},
				testctx.WithCurrentTag("v1.0.0"),
				testctx.WithVersion("1.0.0"),
				testctx.WithEnv(map[string]string{"APKBUILD_REPO": repo}),
			)
			addArtifact(t, ctx, artifact.Artifact{
				Name:    "foo_linux_amd64",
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
			require.NoError(t, runAll(ctx, client.NewMock()))

			err := Pipe{}.Publish(ctx)
			switch name {
			case "same path", "same path templated", "same path file url", "same path file url slashes", "same path relative", "same path escaped file url",
				"same path localhost url", "same path uppercase host", "same path other host", "same path without .git",
				"same path symlink", "same path symlink parent", "same path backslash dir":
				require.ErrorContains(t, err, fmt.Sprintf(`apkbuilds "foo" and "bar" both publish %s to `, path.Join(tc.dirs[0], "APKBUILD")))
				if tc.urls[1] != "relative" {
					require.Contains(t, err.Error(), strings.ReplaceAll(repo, " ", "%20"))
				}
				_, err = git.Run(t.Context(), "--git-dir", repo, "rev-parse", "--verify", "master")
				require.Error(t, err, "nothing should be pushed")
			case "dir is a file":
				require.ErrorContains(t, err, `apkbuild "bar" cannot publish testing/APKBUILD/APKBUILD to `+repo)
				_, err = git.Run(t.Context(), "--git-dir", repo, "rev-parse", "--verify", "master")
				require.Error(t, err, "nothing should be pushed")
			case "same path with credentials":
				require.ErrorContains(t, err, `apkbuilds "foo" and "bar" both publish APKBUILD to https://example.com/repo.git`)
				require.NotContains(t, err.Error(), "dummy-secret")
			case "first not uploaded", "first skip_upload", "first without key":
				testlib.AssertSkipped(t, err)
				require.Contains(t, catBareFile(t, repo, "master", "APKBUILD"), `pkgdesc='bar package'`)
			default:
				require.NoError(t, err)
				require.Contains(t, catBareFile(t, repo, "master", "testing/foo/APKBUILD"), `pkgdesc='foo package'`)
				require.Contains(t, catBareFile(t, repo, "master", "testing/bar/APKBUILD"), `pkgdesc='bar package'`)
			}
		})
	}
}

func TestPublishDirectoryOutsideRepository(t *testing.T) {
	for dir, wantErr := range map[string]bool{
		"../esc":            true,
		"testing/../../esc": true,
		"/../ok":            false,
		"testing/../ok":     false,
		"/ok":               false,
	} {
		t.Run(dir, func(t *testing.T) {
			repo := testlib.GitMakeBareRepository(t)
			ctx := testctx.WrapWithCfg(
				t.Context(),
				config.Project{
					Dist:        t.TempDir(),
					ProjectName: "foo",
					APKBuilds: []config.APKBuild{{
						Name:        "foo",
						Description: "foo package",
						Homepage:    "https://example.com",
						License:     "MIT",
						URLTemplate: "https://example.com/{{ .ArtifactName }}",
						GitURL:      repo,
						PrivateKey:  testlib.MakeNewSSHKey(t, ""),
						Directory:   dir,
					}},
				},
				testctx.WithCurrentTag("v1.0.0"),
				testctx.WithVersion("1.0.0"),
			)
			addArtifact(t, ctx, artifact.Artifact{
				Name:    "foo_linux_amd64",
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
			require.NoError(t, runAll(ctx, client.NewMock()))

			err := Pipe{}.Publish(ctx)
			if wantErr {
				require.EqualError(t, err, fmt.Sprintf("directory %q is outside the repository", dir))
				require.NoDirExists(t, filepath.Join(ctx.Config.Dist, "git"))
				return
			}
			require.NoError(t, err)
			require.Contains(t, catBareFile(t, repo, "master", "ok/APKBUILD"), `pkgdesc='foo package'`)
		})
	}
}

func TestPublishPathAliases(t *testing.T) {
	for name, tc := range map[string]struct {
		dirs, repos [2]string
		relative    bool
	}{
		"directory case":           {dirs: [2]string{"Testing", "testing"}, repos: [2]string{"pkg.git", "pkg.git"}},
		"directory unicode":        {dirs: [2]string{"caf\u00e9", "cafe\u0301"}, repos: [2]string{"pkg.git", "pkg.git"}},
		"repository case":          {dirs: [2]string{"testing", "testing"}, repos: [2]string{"pkg.git", "PKG.git"}},
		"relative repository case": {dirs: [2]string{"testing", "testing"}, repos: [2]string{"pkg.git", "PKG.git"}, relative: true},
	} {
		t.Run(name, func(t *testing.T) {
			root := filepath.ToSlash(t.TempDir())
			// The filesystem decides whether both entries name the same file.
			require.NoError(t, os.MkdirAll(filepath.Join(root, "probe", tc.repos[0], tc.dirs[0]), 0o755))
			_, err := os.Stat(filepath.Join(root, "probe", tc.repos[1], tc.dirs[1]))
			aliased := err == nil

			dist := t.TempDir()
			key := testlib.MakeNewSSHKey(t, "")
			var apks []config.APKBuild
			for i, repo := range tc.repos {
				_, err := git.Run(t.Context(), "-c", "init.defaultBranch=master", "init", "--bare", root+"/"+repo)
				require.NoError(t, err)
				url := root + "/" + repo
				if tc.relative {
					rel, err := filepath.Rel(filepath.Join(dist, "git"), url)
					require.NoError(t, err)
					url = filepath.ToSlash(rel)
				}
				apks = append(apks, config.APKBuild{
					Name:        fmt.Sprintf("foo%d", i),
					Description: fmt.Sprintf("Package %d", i),
					Homepage:    "https://example.com",
					License:     "MIT",
					URLTemplate: "https://example.com/{{ .ArtifactName }}",
					GitURL:      url,
					PrivateKey:  key,
					Directory:   tc.dirs[i],
				})
			}
			ctx := testctx.WrapWithCfg(
				t.Context(),
				config.Project{Dist: dist, ProjectName: "foo", APKBuilds: apks},
				testctx.WithCurrentTag("v1.0.0"),
				testctx.WithVersion("1.0.0"),
			)
			addArtifact(t, ctx, artifact.Artifact{
				Name:    "foo_linux_amd64",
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
			require.NoError(t, runAll(ctx, client.NewMock()))

			err = Pipe{}.Publish(ctx)
			if aliased {
				require.ErrorContains(t, err, `apkbuilds "foo0" and "foo1" both publish `)
				_, err = git.Run(t.Context(), "--git-dir", root+"/"+tc.repos[0], "rev-parse", "--verify", "master")
				require.Error(t, err, "nothing should be pushed")
				return
			}
			require.NoError(t, err)
			for i, repo := range tc.repos {
				require.Contains(t, catBareFile(t, root+"/"+repo, "master", tc.dirs[i]+"/APKBUILD"), fmt.Sprintf("pkgdesc='Package %d'", i))
			}
		})
	}
}

func TestPublishTrackedSymlink(t *testing.T) {
	testlib.SkipIfWindows(t, "git for windows checks out symlinks as plain files by default")
	for name, tc := range map[string]struct {
		link, target string
		dirs         []string
		wantErr      string
	}{
		"directory":        {link: "current", target: "testing/foo", dirs: []string{"testing/foo", "current"}, wantErr: `"current" is a symbolic link`},
		"parent directory": {link: "current", target: "testing", dirs: []string{"testing/foo", "current/foo"}, wantErr: `"current" is a symbolic link`},
		"file":             {link: "current/APKBUILD", target: "../testing/foo/APKBUILD", dirs: []string{"testing/foo", "current"}, wantErr: `"current/APKBUILD" is a symbolic link`},
		"unrelated":        {link: "current", target: "testing/foo", dirs: []string{"testing/foo", "testing/bar"}},
	} {
		t.Run(name, func(t *testing.T) {
			repo := testlib.GitMakeBareRepository(t)
			work := filepath.Join(t.TempDir(), "work")
			gitRun := func(args ...string) {
				t.Helper()
				_, err := git.Run(t.Context(), args...)
				require.NoError(t, err)
			}
			gitRun("clone", repo, work)
			require.NoError(t, os.MkdirAll(filepath.Join(work, "testing/foo"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(work, "testing/foo/APKBUILD"), []byte("original"), 0o644))
			link := filepath.Join(work, tc.link)
			require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o755))
			require.NoError(t, os.Symlink(tc.target, link))
			gitRun("-C", work, "add", "-A")
			gitRun("-C", work, "-c", "user.name=foo", "-c", "user.email=foo@example.com", "-c", "commit.gpgSign=false", "commit", "-m", "init")
			gitRun("-C", work, "push", "origin", "HEAD:master")

			key := testlib.MakeNewSSHKey(t, "")
			var apks []config.APKBuild
			for i, dir := range tc.dirs {
				apks = append(apks, config.APKBuild{
					Name:        fmt.Sprintf("foo%d", i),
					Description: fmt.Sprintf("Package %d", i),
					Homepage:    "https://example.com",
					License:     "MIT",
					URLTemplate: "https://example.com/{{ .ArtifactName }}",
					GitURL:      repo,
					PrivateKey:  key,
					Directory:   dir,
				})
			}
			ctx := testctx.WrapWithCfg(
				t.Context(),
				config.Project{Dist: t.TempDir(), ProjectName: "foo", APKBuilds: apks},
				testctx.WithCurrentTag("v1.0.0"),
				testctx.WithVersion("1.0.0"),
			)
			addArtifact(t, ctx, artifact.Artifact{
				Name:    "foo_linux_amd64",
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
			require.NoError(t, runAll(ctx, client.NewMock()))

			err := Pipe{}.Publish(ctx)
			require.Contains(t, catBareFile(t, repo, "master", "testing/foo/APKBUILD"), `pkgdesc='Package 0'`)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Contains(t, catBareFile(t, repo, "master", "testing/bar/APKBUILD"), `pkgdesc='Package 1'`)
		})
	}
}

func TestPublishLocalRepositories(t *testing.T) {
	for name, repos := range map[string][]string{
		"template characters in path": {"pkg{{.git"},
		"names differ only by .git":   {"pkg", "pkg.git"},
		"trailing space in path":      {"pkg", "pkg "},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "trailing space in path" {
				testlib.SkipIfWindows(t, "windows drops trailing spaces from paths")
			}
			root := filepath.ToSlash(t.TempDir())
			key := testlib.MakeNewSSHKey(t, "")
			env := map[string]string{}
			var apks []config.APKBuild
			for i, repo := range repos {
				_, err := git.Run(t.Context(), "-c", "init.defaultBranch=master", "init", "--bare", root+"/"+repo)
				require.NoError(t, err)
				envName := fmt.Sprintf("APKBUILD_REPO_%d", i)
				env[envName] = root + "/" + repo
				apks = append(apks, config.APKBuild{
					Name:        fmt.Sprintf("foo%d", i),
					Description: fmt.Sprintf("Package %d", i),
					Homepage:    "https://example.com",
					License:     "MIT",
					URLTemplate: "https://example.com/{{ .ArtifactName }}",
					GitURL:      "{{ .Env." + envName + " }}",
					PrivateKey:  key,
				})
			}
			ctx := testctx.WrapWithCfg(
				t.Context(),
				config.Project{Dist: t.TempDir(), ProjectName: "foo", APKBuilds: apks},
				testctx.WithCurrentTag("v1.0.0"),
				testctx.WithVersion("1.0.0"),
				testctx.WithEnv(env),
			)
			addArtifact(t, ctx, artifact.Artifact{
				Name:    "foo_linux_amd64",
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
			require.NoError(t, runAll(ctx, client.NewMock()))
			require.NoError(t, Pipe{}.Publish(ctx))
			for i, repo := range repos {
				require.Contains(t, catBareFile(t, root+"/"+repo, "master", "APKBUILD"), fmt.Sprintf("pkgdesc='Package %d'", i))
			}
		})
	}
}

func TestPublishRewrittenURLs(t *testing.T) {
	testlib.SkipIfWindows(t, "the git wrapper is a shell script")
	gitBin, err := exec.LookPath("git")
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		system, global string // git config, {{root}} is the parent of both repositories and of the checkouts.
		urls           [2]string
		dist           string // defaults to "dist", which is the name on disk.
		shared         bool
	}{
		"insteadOf": {
			system: "[url \"file://{{root}}/\"]\n\tinsteadOf = packages://\n",
			urls:   [2]string{"{{root}}/one.git", "packages://one.git"},
			shared: true,
		},
		"pushInsteadOf": {
			system: "[url \"{{root}}/one.git\"]\n\tpushInsteadOf = {{root}}/two.git\n",
			urls:   [2]string{"{{root}}/one.git", "{{root}}/two.git"},
			shared: true,
		},
		"insteadOf another repository": {
			system: "[url \"file://{{root}}/\"]\n\tinsteadOf = packages://\n",
			urls:   [2]string{"{{root}}/one.git", "packages://two.git"},
		},
		// The clone records the absolute path of a relative URL.
		"pushInsteadOf of the absolute path of a relative url": {
			system: "[url \"{{root}}/two.git\"]\n\tpushInsteadOf = {{root}}/one.git\n",
			urls:   [2]string{"one.git", "{{root}}/two.git"},
			shared: true,
		},
		"pushInsteadOf with another case in dist": {
			system: "[url \"{{root}}/two.git\"]\n\tpushInsteadOf = {{root}}/one.git\n",
			urls:   [2]string{"one.git", "{{root}}/two.git"},
			dist:   "DIST",
			shared: true,
		},
		"pushInsteadOf of a relative url": {
			system: "[url \"{{root}}/two.git\"]\n\tpushInsteadOf = one.git\n",
			urls:   [2]string{"one.git", "{{root}}/two.git"},
		},
		// The push runs in the checkout, so a relative path starts there.
		"pushInsteadOf to a relative path": {
			system: "[url \"../two.git\"]\n\tpushInsteadOf = {{root}}/one.git\n",
			urls:   [2]string{"{{root}}/one.git", "{{root}}/two.git"},
			shared: true,
		},
		// The git client does not pass HOME to git, so the clone ignores this file.
		"insteadOf in the global config": {
			global: "[url \"{{root}}/one.git\"]\n\tinsteadOf = {{root}}/two.git\n",
			urls:   [2]string{"{{root}}/one.git", "{{root}}/two.git"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			tmp, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			root := filepath.Join(tmp, "dist", "git")
			for _, repo := range []string{"one.git", "two.git"} {
				_, err := git.Run(t.Context(), "-c", "init.defaultBranch=master", "init", "--bare", filepath.Join(root, repo))
				require.NoError(t, err)
			}
			dist := filepath.Join(tmp, cmp.Or(tc.dist, "dist"))
			if _, err := os.Stat(dist); err != nil {
				t.Skip("the filesystem is case-sensitive")
			}
			expand := func(s string) string { return strings.ReplaceAll(s, "{{root}}", root) }

			// The git client drops the environment, so a wrapper sets the system config.
			bin := t.TempDir()
			system := filepath.Join(bin, "system")
			require.NoError(t, os.WriteFile(system, []byte(expand(tc.system)), 0o644))
			wrapper := fmt.Sprintf("#!/bin/sh\nexport GIT_CONFIG_SYSTEM=%s\nexec %s \"$@\"\n", shellQuote(system), shellQuote(gitBin))
			require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755))
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			home := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(expand(tc.global)), 0o644))
			t.Setenv("HOME", home)

			key := testlib.MakeNewSSHKey(t, "")
			var apks []config.APKBuild
			for i, url := range tc.urls {
				apks = append(apks, config.APKBuild{
					Name:        fmt.Sprintf("foo%d", i),
					Description: fmt.Sprintf("Package %d", i),
					Homepage:    "https://example.com",
					License:     "MIT",
					URLTemplate: "https://example.com/{{ .ArtifactName }}",
					GitURL:      expand(url),
					PrivateKey:  key,
					Directory:   "testing/foo",
				})
			}
			ctx := testctx.WrapWithCfg(
				t.Context(),
				config.Project{Dist: dist, ProjectName: "foo", APKBuilds: apks},
				testctx.WithCurrentTag("v1.0.0"),
				testctx.WithVersion("1.0.0"),
			)
			addArtifact(t, ctx, artifact.Artifact{
				Name:    "foo_linux_amd64",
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
			require.NoError(t, runAll(ctx, client.NewMock()))

			err = Pipe{}.Publish(ctx)
			if tc.shared {
				require.ErrorContains(t, err, `apkbuilds "foo0" and "foo1" both publish testing/foo/APKBUILD to `)
				for _, repo := range []string{"one.git", "two.git"} {
					_, err = git.Run(t.Context(), "--git-dir", filepath.Join(root, repo), "rev-parse", "--verify", "master")
					require.Error(t, err, "nothing should be pushed")
				}
				return
			}
			require.NoError(t, err)
			for i, repo := range []string{"one.git", "two.git"} {
				require.Contains(t, catBareFile(t, filepath.Join(root, repo), "master", "testing/foo/APKBUILD"), fmt.Sprintf("pkgdesc='Package %d'", i))
			}
		})
	}
}

func TestDefaultURLUsesReleaseIDs(t *testing.T) {
	for name, urlTemplate := range map[string]string{
		"release url": "",
		"mirror url":  "https://mirror.example.com/{{ .ArtifactName }}",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist:        t.TempDir(),
				ProjectName: "foo",
				Release:     config.Release{IDs: []string{"public"}},
				APKBuilds: []config.APKBuild{{
					IDs:         []string{"alpine"},
					Description: "Foo",
					Homepage:    "https://example.com",
					License:     "MIT",
					URLTemplate: urlTemplate,
				}},
			}, testctx.WithCurrentTag("v1.0.0"), testctx.WithVersion("1.0.0"))
			addArtifact(t, ctx, artifact.Artifact{
				Name:    "foo_linux_amd64.tar.gz",
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:       "alpine",
					artifact.ExtraFormat:   "tar.gz",
					artifact.ExtraBinaries: []string{"foo"},
				},
			})
			require.NoError(t, Pipe{}.Default(ctx))

			err := runAll(ctx, client.NewMock())
			generated := ctx.Artifacts.Filter(artifact.ByType(artifact.APKBuild)).List()
			if urlTemplate == "" {
				require.ErrorIs(t, err, ErrNoArchivesFound)
				require.ErrorContains(t, err, "url_template")
				require.Empty(t, generated)
				return
			}
			require.NoError(t, err)
			require.Len(t, generated, 1)
			content, err := os.ReadFile(generated[0].Path)
			require.NoError(t, err)
			require.Contains(t, string(content), "https://mirror.example.com/foo_linux_amd64.tar.gz")
		})
	}
}

func catBareFile(tb testing.TB, repo, branch, name string) string {
	tb.Helper()
	out, err := git.Run(tb.Context(), "--git-dir", repo, "show", branch+":"+name)
	require.NoError(tb, err)
	return out
}

func TestArchiveFormats(t *testing.T) {
	for _, tt := range []struct {
		format  string
		wantErr bool
	}{
		{format: "tar"},
		{format: "tgz"},
		{format: "tar.gz"},
		{format: "tar.xz"},
		{format: "zip"},
		{format: "gz", wantErr: true},
		{format: "xz", wantErr: true},
		{format: "txz", wantErr: true},
		{format: "tzst", wantErr: true},
	} {
		t.Run(tt.format, func(t *testing.T) {
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist:        t.TempDir(),
				ProjectName: "foo",
				APKBuilds: []config.APKBuild{{
					Description: "Foo",
					Homepage:    "https://example.com",
					License:     "MIT",
					URLTemplate: "https://example.com/{{ .ArtifactName }}",
				}},
			}, testctx.WithVersion("1.0.0"))
			addArtifact(t, ctx, artifact.Artifact{
				Name:    "foo." + tt.format,
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraFormat:   tt.format,
					artifact.ExtraBinaries: []string{"foo"},
				},
			})
			require.NoError(t, Pipe{}.Default(ctx))
			err := runAll(ctx, client.NewMock())
			if tt.wantErr {
				require.ErrorIs(t, err, ErrNoArchivesFound)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestMultipleArchiveFormatsUseDeterministicChoice(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        t.TempDir(),
		ProjectName: "foo",
		APKBuilds: []config.APKBuild{{
			IDs:         []string{"foo"},
			Description: "Foo",
			Homepage:    "https://example.com",
			License:     "MIT",
			URLTemplate: "https://example.com/{{ .ArtifactName }}",
		}},
	}, testctx.WithVersion("1.0.0"))
	for _, format := range []string{"zip", "tar.gz"} {
		addArtifact(t, ctx, artifact.Artifact{
			Name:    "foo." + format,
			Goos:    "linux",
			Goarch:  "amd64",
			Goamd64: "v1",
			Type:    artifact.UploadableArchive,
			Extra: map[string]any{
				artifact.ExtraID:       "foo",
				artifact.ExtraFormat:   format,
				artifact.ExtraBinaries: []string{"foo"},
			},
		})
	}

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, runAll(ctx, client.NewMock()))
	content, err := os.ReadFile(filepath.Join(ctx.Config.Dist, "apkbuild", "foo.apkbuild"))
	require.NoError(t, err)
	require.Contains(t, string(content), "foo.tar.gz")
	require.NotContains(t, string(content), "foo.zip")
}

func TestArchivePreferredOverBinaryForSameID(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        t.TempDir(),
		ProjectName: "foo",
		APKBuilds: []config.APKBuild{{
			IDs:         []string{"foo"},
			Description: "Foo",
			Homepage:    "https://example.com",
			License:     "MIT",
			URLTemplate: "https://example.com/{{ .ArtifactName }}",
		}},
	}, testctx.WithVersion("1.0.0"))
	for _, art := range []artifact.Artifact{
		{
			Name: "foo", Goos: "linux", Goarch: "amd64", Goamd64: "v1", Type: artifact.UploadableBinary,
			Extra: map[string]any{artifact.ExtraID: "foo", artifact.ExtraFormat: "binary", artifact.ExtraBinary: "foo"},
		},
		{
			Name: "foo.tar.gz", Goos: "linux", Goarch: "amd64", Goamd64: "v1", Type: artifact.UploadableArchive,
			Extra: map[string]any{artifact.ExtraID: "foo", artifact.ExtraFormat: "tar.gz", artifact.ExtraBinaries: []string{"foo"}},
		},
	} {
		addArtifact(t, ctx, art)
	}

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, runAll(ctx, client.NewMock()))
	content, err := os.ReadFile(filepath.Join(ctx.Config.Dist, "apkbuild", "foo.apkbuild"))
	require.NoError(t, err)
	require.Contains(t, string(content), "foo.tar.gz")
}

func TestArchivePreferredOverAllBinariesForSameID(t *testing.T) {
	dist := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        dist,
		ProjectName: "foo",
		APKBuilds: []config.APKBuild{{
			Description: "Foo",
			Homepage:    "https://example.com",
			License:     "MIT",
			URLTemplate: "https://example.com/{{ .ArtifactName }}",
		}},
	}, testctx.WithVersion("1.0.0"))
	for _, art := range []artifact.Artifact{
		{
			Name: "bar_linux_amd64", Goos: "linux", Goarch: "amd64", Goamd64: "v1", Type: artifact.UploadableBinary,
			Extra: map[string]any{artifact.ExtraID: "default", artifact.ExtraFormat: "binary", artifact.ExtraBinary: "bar"},
		},
		{
			Name: "foo_linux_amd64", Goos: "linux", Goarch: "amd64", Goamd64: "v1", Type: artifact.UploadableBinary,
			Extra: map[string]any{artifact.ExtraID: "default", artifact.ExtraFormat: "binary", artifact.ExtraBinary: "foo"},
		},
		{
			Name: "foo_linux_amd64.tar.gz", Goos: "linux", Goarch: "amd64", Goamd64: "v1", Type: artifact.UploadableArchive,
			Extra: map[string]any{artifact.ExtraID: "default", artifact.ExtraFormat: "tar.gz", artifact.ExtraBinaries: []string{"bar", "foo"}},
		},
	} {
		addArtifact(t, ctx, art)
	}

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, runAll(ctx, client.NewMock()))
	file := filepath.Join(dist, "apkbuild", "foo.apkbuild")
	content, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Contains(t, string(content), "_url='https://example.com/foo_linux_amd64.tar.gz'")
	require.NotContains(t, string(content), "https://example.com/foo_linux_amd64'")
	require.NotContains(t, string(content), "bar_linux_amd64")

	testlib.SkipIfWindows(t, "APKBUILD is a POSIX shell script")
	testlib.CheckPath(t, "sh")
	cmd := exec.CommandContext(t.Context(), "sh", "-c", `. "$1"; install() { printf '%s\n' "$@"; }; package`, "sh", file)
	cmd.Env = append(os.Environ(), "CARCH=x86_64", "srcdir=/src", "pkgdir=/pkg")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	require.Equal(t, []string{
		"-Dm755", "/src/bar", "/pkg/usr/bin/bar",
		"-Dm755", "/src/foo", "/pkg/usr/bin/foo",
	}, strings.Split(strings.TrimSpace(string(out)), "\n"))
}

func TestDefaultPackageQuotesLiteralPaths(t *testing.T) {
	dist := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        dist,
		ProjectName: "foo",
		APKBuilds: []config.APKBuild{{
			Description: "Foo",
			Homepage:    "https://example.com",
			License:     "MIT",
			URLTemplate: "https://example.com/{{ .ArtifactName }}",
		}},
	}, testctx.WithVersion("1.0.0"))
	addArtifact(t, ctx, artifact.Artifact{
		Name: "foo_linux_amd64.tar.gz", Goos: "linux", Goarch: "amd64", Goamd64: "v1", Type: artifact.UploadableArchive,
		Extra: map[string]any{artifact.ExtraID: "default", artifact.ExtraFormat: "tar.gz", artifact.ExtraWrappedIn: "release-$channel", artifact.ExtraBinaries: []string{"foo"}},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, runAll(ctx, client.NewMock()))
	file := filepath.Join(dist, "apkbuild", "foo.apkbuild")

	testlib.SkipIfWindows(t, "APKBUILD is a POSIX shell script")
	testlib.CheckPath(t, "sh")
	cmd := exec.CommandContext(t.Context(), "sh", "-c", `. "$1"; install() { printf '%s\n' "$@"; }; package`, "sh", file)
	cmd.Env = append(os.Environ(), "CARCH=x86_64", "srcdir=/src", "pkgdir=/pkg", "channel=wrong")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	require.Equal(t, []string{"-Dm755", "/src/release-$channel/foo", "/pkg/usr/bin/foo"}, strings.Split(strings.TrimSpace(string(out)), "\n"))
}

func TestCustomPackageIsEmittedVerbatim(t *testing.T) {
	dist := t.TempDir()
	payload := "[main]\n  indented = true  \n   \n\ttabbed = true\n"
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        dist,
		ProjectName: "foo",
		APKBuilds: []config.APKBuild{{
			Description: "Foo",
			Homepage:    "https://example.com",
			License:     "MIT",
			URLTemplate: "https://example.com/{{ .ArtifactName }}",
			Package:     "mkdir -p \"$pkgdir\"\ncat > \"$pkgdir/config\" <<EOF\n" + payload + "EOF\n",
		}},
	}, testctx.WithVersion("1.0.0"))
	addArtifact(t, ctx, artifact.Artifact{
		Name: "foo", Goos: "linux", Goarch: "amd64", Goamd64: "v1", Type: artifact.UploadableBinary,
		Extra: map[string]any{artifact.ExtraFormat: "binary", artifact.ExtraBinary: "foo"},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, runAll(ctx, client.NewMock()))
	file := filepath.Join(dist, "apkbuild", "foo.apkbuild")
	content, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Contains(t, string(content), "package() {\nmkdir -p \"$pkgdir\"\ncat > \"$pkgdir/config\" <<EOF\n"+payload+"EOF\n}\n")

	testlib.SkipIfWindows(t, "APKBUILD is a POSIX shell script")
	testlib.CheckPath(t, "sh")
	require.NoError(t, exec.CommandContext(t.Context(), "sh", "-n", file).Run())

	pkgdir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", `. "$1"; package`, "sh", file)
	cmd.Env = append(os.Environ(), "CARCH=x86_64", "srcdir="+t.TempDir(), "pkgdir="+pkgdir)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	written, err := os.ReadFile(filepath.Join(pkgdir, "config"))
	require.NoError(t, err)
	require.Equal(t, payload, string(written))
}

func TestConfiguredGoamd64(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        t.TempDir(),
		ProjectName: "foo",
		APKBuilds: []config.APKBuild{{
			Goamd64:     "v3",
			Description: "Foo",
			Homepage:    "https://example.com",
			License:     "MIT",
			URLTemplate: "https://example.com/{{ .ArtifactName }}",
		}},
	}, testctx.WithVersion("1.0.0"))
	addArtifact(t, ctx, artifact.Artifact{
		Name: "foo-v3.tar.gz", Goos: "linux", Goarch: "amd64", Goamd64: "v3", Type: artifact.UploadableArchive,
		Extra: map[string]any{artifact.ExtraFormat: "tar.gz", artifact.ExtraBinaries: []string{"foo"}},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, runAll(ctx, client.NewMock()))
}

func TestWhitespacePackageUsesInferredInstructions(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        t.TempDir(),
		ProjectName: "foo",
		APKBuilds: []config.APKBuild{{
			Description: "Foo",
			Homepage:    "https://example.com",
			License:     "MIT",
			URLTemplate: "https://example.com/{{ .ArtifactName }}",
			Package:     "{{ if .IsSnapshot }}custom{{ else }} \n\t {{ end }}",
		}},
	}, testctx.WithVersion("1.0.0"))
	addArtifact(t, ctx, artifact.Artifact{
		Name:    "foo",
		Goos:    "linux",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableBinary,
		Extra: map[string]any{
			artifact.ExtraFormat: "binary",
			artifact.ExtraBinary: "foo",
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, runAll(ctx, client.NewMock()))
	content, err := os.ReadFile(filepath.Join(ctx.Config.Dist, "apkbuild", "foo.apkbuild"))
	require.NoError(t, err)
	require.Contains(t, string(content), `install -Dm755 "$srcdir/$_source" "$pkgdir"/usr/bin/'foo'`)
}

func TestRequiredMetadata(t *testing.T) {
	for name, tt := range map[string]struct {
		setup   func(*config.APKBuild)
		wantErr string
	}{
		"description": {
			setup:   func(cfg *config.APKBuild) { cfg.Description = "" },
			wantErr: "apkbuild.description is required",
		},
		"homepage": {
			setup:   func(cfg *config.APKBuild) { cfg.Homepage = "" },
			wantErr: "apkbuild.homepage is required",
		},
		"license": {
			setup:   func(cfg *config.APKBuild) { cfg.License = "" },
			wantErr: "apkbuild.license is required",
		},
		"maintainers": {
			setup: func(cfg *config.APKBuild) {
				cfg.Maintainers = []string{"One <one@example.com>", "Two <two@example.com>"}
			},
			wantErr: "apkbuild.maintainers must contain at most one entry",
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config.APKBuild{
				Description: "Foo",
				Homepage:    "https://example.com",
				License:     "MIT",
				URLTemplate: "https://example.com/{{ .ArtifactName }}",
			}
			tt.setup(&cfg)
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist:        t.TempDir(),
				ProjectName: "foo",
				APKBuilds:   []config.APKBuild{cfg},
			}, testctx.WithVersion("1.0.0"))
			addArtifact(t, ctx, artifact.Artifact{
				Name:    "foo",
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableBinary,
				Extra: map[string]any{
					artifact.ExtraFormat: "binary",
					artifact.ExtraBinary: "foo",
				},
			})
			require.NoError(t, Pipe{}.Default(ctx))
			require.EqualError(t, runAll(ctx, client.NewMock()), tt.wantErr)
		})
	}
}

func TestRunErrors(t *testing.T) {
	t.Run("no artifacts", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			ProjectName: "foo",
			APKBuilds:   []config.APKBuild{{}},
		})
		require.NoError(t, Pipe{}.Default(ctx))
		require.ErrorIs(t, runAll(ctx, client.NewMock()), ErrNoArchivesFound)
	})

	t.Run("duplicate architecture", func(t *testing.T) {
		dist := t.TempDir()
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist:        dist,
			ProjectName: "foo",
			APKBuilds: []config.APKBuild{{
				Description: "Foo",
				Homepage:    "https://example.com",
				License:     "MIT",
				URLTemplate: "https://example.com/{{ .ArtifactName }}",
			}},
		}, testctx.WithVersion("1.0.0"))
		for i := range 2 {
			addArtifact(t, ctx, artifact.Artifact{
				Name:    fmt.Sprintf("foo-%d.tar.gz", i),
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraFormat:   "tar.gz",
					artifact.ExtraBinaries: []string{"foo"},
				},
			})
		}
		require.NoError(t, Pipe{}.Default(ctx))
		require.ErrorContains(t, runAll(ctx, client.NewMock()), "multiple artifacts found for Alpine architecture x86_64")
	})

	t.Run("invalid name template", func(t *testing.T) {
		dist := t.TempDir()
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist:        dist,
			ProjectName: "foo",
			APKBuilds: []config.APKBuild{{
				Name:        "{{ .Invalid }",
				URLTemplate: "https://example.com/{{ .ArtifactName }}",
			}},
		}, testctx.WithVersion("1.0.0"))
		addArtifact(t, ctx, artifact.Artifact{
			Name:    "foo.tar.gz",
			Goos:    "linux",
			Goarch:  "amd64",
			Goamd64: "v1",
			Type:    artifact.UploadableArchive,
			Extra: map[string]any{
				artifact.ExtraFormat:   "tar.gz",
				artifact.ExtraBinaries: []string{"foo"},
			},
		})
		require.NoError(t, Pipe{}.Default(ctx))
		testlib.RequireTemplateError(t, runAll(ctx, client.NewMock()))
	})
}

func TestPublishSkip(t *testing.T) {
	for name, setup := range map[string]func(*context.Context){
		"true": func(ctx *context.Context) {
			ctx.Config.APKBuilds[0].SkipUpload = "true"
		},
		"auto prerelease": func(ctx *context.Context) {
			ctx.Config.APKBuilds[0].SkipUpload = "auto"
			ctx.Semver.Prerelease = "beta1"
		},
		"template": func(ctx *context.Context) {
			ctx.Config.APKBuilds[0].SkipUpload = "{{ .IsSnapshot }}"
			ctx.Snapshot = true
		},
	} {
		t.Run(name, func(t *testing.T) {
			dist := t.TempDir()
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist:        dist,
				ProjectName: "foo",
				APKBuilds: []config.APKBuild{{
					Description: "Foo",
					Homepage:    "https://example.com",
					License:     "MIT",
					URLTemplate: "https://example.com/{{ .ArtifactName }}",
				}},
			}, testctx.WithVersion("1.0.0"), testctx.WithSemver(1, 0, 0, ""))
			setup(ctx)
			addArtifact(t, ctx, artifact.Artifact{
				Name:    "foo",
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableBinary,
				Extra: map[string]any{
					artifact.ExtraFormat: "binary",
					artifact.ExtraBinary: "foo",
				},
			})
			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, runAll(ctx, client.NewMock()))
			testlib.AssertSkipped(t, Pipe{}.Publish(ctx))
		})
	}
}

func TestArtifactsManifestOmitsPrivateKey(t *testing.T) {
	const key = "fake-inline-private-key-marker"
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        t.TempDir(),
		ProjectName: "foo",
		APKBuilds: []config.APKBuild{{
			Description: "Foo",
			Homepage:    "https://example.com",
			License:     "MIT",
			URLTemplate: "https://example.com/{{ .ArtifactName }}",
			PrivateKey:  key,
			SkipUpload:  "true",
		}},
	}, testctx.WithVersion("1.0.0"), testctx.WithSemver(1, 0, 0, ""))
	addArtifact(t, ctx, artifact.Artifact{
		Name: "foo", Goos: "linux", Goarch: "amd64", Goamd64: "v1", Type: artifact.UploadableBinary,
		Extra: map[string]any{artifact.ExtraFormat: "binary", artifact.ExtraBinary: "foo"},
	})
	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, runAll(ctx, client.NewMock()))
	require.NoError(t, metadata.ArtifactsPipe{}.Run(ctx))

	manifest, err := os.ReadFile(filepath.Join(ctx.Config.Dist, "artifacts.json"))
	require.NoError(t, err)
	require.Contains(t, string(manifest), `"type":"APKBUILD"`)
	require.NotContains(t, string(manifest), key)
}

func TestPartialSkip(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		APKBuilds: []config.APKBuild{
			{Disable: "true"},
			{Disable: "true"},
		},
	})
	require.NoError(t, Pipe{}.Default(ctx))
	require.True(t, pipe.IsSkip(runAll(ctx, client.NewMock())))
}

func addArtifact(tb testing.TB, ctx *context.Context, art artifact.Artifact) {
	tb.Helper()
	art.Path = filepath.Join(ctx.Config.Dist, "artifacts", art.Name)
	require.NoError(tb, os.MkdirAll(filepath.Dir(art.Path), 0o755))
	require.NoError(tb, os.WriteFile(art.Path, []byte(art.Name), 0o644))
	ctx.Artifacts.Add(&art)
}

func TestFieldsAreTemplatedOnce(t *testing.T) {
	for name, field := range map[string]struct {
		set    func(*config.APKBuild, string)
		render string
	}{
		"description":  {func(c *config.APKBuild, v string) { c.Description = v }, "pkgdesc='%s'"},
		"homepage":     {func(c *config.APKBuild, v string) { c.Homepage = v }, "url='%s'"},
		"license":      {func(c *config.APKBuild, v string) { c.License = v }, "license='%s'"},
		"maintainers":  {func(c *config.APKBuild, v string) { c.Maintainers = []string{v} }, "# Maintainer: %s"},
		"contributors": {func(c *config.APKBuild, v string) { c.Contributors = []string{v} }, "# Contributor: %s"},
		"provides":     {func(c *config.APKBuild, v string) { c.Provides = []string{v} }, "provides='%s'"},
		"depends":      {func(c *config.APKBuild, v string) { c.Depends = []string{v} }, "depends='%s'"},
		"makedepends":  {func(c *config.APKBuild, v string) { c.MakeDepends = []string{v} }, "makedepends='%s'"},
		"replaces":     {func(c *config.APKBuild, v string) { c.Replaces = []string{v} }, "replaces='%s'"},
		"options":      {func(c *config.APKBuild, v string) { c.Options = []string{v} }, "options='%s !check'"},
		"rel":          {func(c *config.APKBuild, v string) { c.Rel = v }, "pkgrel='%s'"},
		"package":      {func(c *config.APKBuild, v string) { c.Package = "echo " + v }, "package() {\necho %s\n}"},
	} {
		for input, expected := range map[string]string{
			`{{ "{{ .Version }}" }}`: "{{ .Version }}",
			`{{ "{{ .Nope }}" }}`:    "{{ .Nope }}",
			"{{ .Version }}":         "1.0.0",
		} {
			t.Run(name+" "+input, func(t *testing.T) {
				cfg := config.APKBuild{
					Description: "Foo",
					Homepage:    "https://example.com",
					License:     "MIT",
					URLTemplate: "https://example.com/{{ .ArtifactName }}",
				}
				field.set(&cfg, input)
				ctx := testctx.WrapWithCfg(t.Context(), config.Project{
					Dist:        t.TempDir(),
					ProjectName: "foo",
					APKBuilds:   []config.APKBuild{cfg},
				}, testctx.WithVersion("1.0.0"))
				addArtifact(t, ctx, artifact.Artifact{
					Name: "foo", Goos: "linux", Goarch: "amd64", Goamd64: "v1", Type: artifact.UploadableBinary,
					Extra: map[string]any{artifact.ExtraFormat: "binary", artifact.ExtraBinary: "foo"},
				})

				require.NoError(t, Pipe{}.Default(ctx))
				require.NoError(t, runAll(ctx, client.NewMock()))
				content, err := os.ReadFile(filepath.Join(ctx.Config.Dist, "apkbuild", "foo.apkbuild"))
				require.NoError(t, err)
				require.Contains(t, string(content), fmt.Sprintf(field.render, expected))
			})
		}
	}
}

func TestDuplicateBinaryNames(t *testing.T) {
	setup := func(t *testing.T, pkg string) *context.Context {
		t.Helper()
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist:        t.TempDir(),
			ProjectName: "foo",
			APKBuilds: []config.APKBuild{{
				Description: "Foo",
				Homepage:    "https://example.com",
				License:     "MIT",
				URLTemplate: "https://example.com/{{ .ArtifactName }}",
				Package:     pkg,
			}},
		}, testctx.WithVersion("1.0.0"))
		addArtifact(t, ctx, artifact.Artifact{
			Name: "foo.tar.gz", Goos: "linux", Goarch: "amd64", Goamd64: "v1", Type: artifact.UploadableArchive,
			Extra: map[string]any{
				artifact.ExtraFormat:    "tar.gz",
				artifact.ExtraWrappedIn: "",
				artifact.ExtraBinaries:  []string{"client/tool", "server/tool"},
			},
		})
		require.NoError(t, Pipe{}.Default(ctx))
		return ctx
	}

	t.Run("inferred instructions", func(t *testing.T) {
		ctx := setup(t, "")
		err := runAll(ctx, client.NewMock())
		require.ErrorContains(t, err, `"tool"`)
		require.ErrorContains(t, err, "package")
		require.NoFileExists(t, filepath.Join(ctx.Config.Dist, "apkbuild", "foo.apkbuild"))
		require.Empty(t, ctx.Artifacts.Filter(artifact.ByType(artifact.APKBuild)).List())
	})

	t.Run("custom package", func(t *testing.T) {
		ctx := setup(t, `install -Dm755 "$srcdir/client/tool" "$pkgdir/usr/bin/tool-client"`)
		require.NoError(t, runAll(ctx, client.NewMock()))
		content, err := os.ReadFile(filepath.Join(ctx.Config.Dist, "apkbuild", "foo.apkbuild"))
		require.NoError(t, err)
		require.Contains(t, string(content), "package() {\n"+`install -Dm755 "$srcdir/client/tool" "$pkgdir/usr/bin/tool-client"`+"\n}")
	})
}
