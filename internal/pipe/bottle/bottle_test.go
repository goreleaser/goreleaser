package bottle

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"debug/macho"
	"encoding/binary"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/client"
	"github.com/goreleaser/goreleaser/v2/internal/golden"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/universalbinary"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/stretchr/testify/require"
)

func TestTagsFor(t *testing.T) {
	for in, want := range map[string][]string{
		"darwin/arm64":  {"arm64_monterey"},
		"darwin/amd64":  {"monterey"},
		"darwin/all":    nil,
		"linux/arm64":   {"arm64_linux"},
		"linux/amd64":   {"x86_64_linux"},
		"linux/arm":     nil,
		"windows/amd64": nil,
	} {
		goos, goarch, _ := cut(in)
		require.Equal(t, want, tagsFor(goos, goarch, "monterey"), in)
	}
}

func cut(s string) (string, string, bool) {
	for i := range s {
		if s[i] == '/' {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

func TestFormulaClass(t *testing.T) {
	// Same expectations as Homebrew's Formulary.class_s.
	for in, want := range map[string]string{
		"foo":               "Foo",
		"foo-bar":           "FooBar",
		"foo_bar.baz":       "FooBarBaz",
		"foo@1":             "FooAT1",
		"foo@bar":           "Foo@bar",
		"c++":               "Cxx",
		"Some-Thing":        "SomeThing",
		"foo_bar@v6.0.0-rc": "FooBar@v600Rc",
	} {
		require.Equal(t, want, formulaClass(in), in)
	}
}

func TestExplicitVersion(t *testing.T) {
	// The version is left out exactly when Homebrew's Version.detect reads
	// it from the URL; every case was checked against Homebrew 7.0.19.
	for url, want := range map[string]string{
		"https://x/v1.2.3/foo-1.2.3.tar.gz":     "",
		"https://x/v1.2.3/foo_1.2.3.tgz":        "",
		"https://x/v1.2.3/foo-v1.2.3.zip":       "",
		"https://x/v1.2.3/foo-cli-1.2.3.tar.xz": "",
		// Homebrew reads the release directory, /v1.2.3/.
		"https://x/v1.2.3/foo.tar.gz":                        "",
		"https://x/v1.2.3/1.2.3.tar.gz":                      "",
		"https://x/foo.tar.gz":                               "1.2.3",
		"https://x/v1.2.3/foo-1.2.3-SNAPSHOT-abc1234.tar.gz": "1.2.3",
		"https://x/v1.2.3/foo-1.2.3.tar":                     "",
		"https://x/v1.2.3/foo-11.2.3.tar.gz":                 "1.2.3",
		"https://x/v1.2.3/k9s-1.2.3.tar.gz":                  "",
		// Homebrew reads a date in the name before the release version.
		"https://x/v1.2.3/foo-2024-01-02-1.2.3.tar.gz": "1.2.3",
		// ...and two dash-joined numbers ("2-1").
		"https://x/v1.2.3/foo-2-1.2.3.tar.gz": "1.2.3",
		// ...and a GitHub release tag in the path.
		"https://github.com/o/foo/releases/download/v1.2.3/foo-1.2.3.tar.gz": "",
		"https://github.com/o/foo/releases/download/v2.0.0/foo-1.2.3.tar.gz": "1.2.3",
		// Homebrew 7.0 reads 1.2.3 from the release path, but Homebrew 4.6
		// has no release path parser and reads 0.9.0 from the file name.
		"https://github.com/o/foo/releases/download/v1.2.3/foo-0.9.0.tar.gz": "1.2.3",
	} {
		require.Equal(t, want, explicitVersion(url, "1.2.3"), url)
	}
	// a prerelease always states its version.
	require.Equal(t, "1.2.3-rc.1", explicitVersion("https://x/foo-1.2.3-rc.1.tar.gz", "1.2.3-rc.1"))
}

func TestStripLinkerStrip(t *testing.T) {
	for in, want := range map[string]string{
		`-s -w -X 'main.label=alpha -w beta'`: `-X 'main.label=alpha -w beta'`,
		`-s -X "main.label=alpha -s -w" -w`:   `-X "main.label=alpha -s -w"`,
		`-X main.a=1 '-w'`:                    `-X main.a=1 '-w'`,
		`-s -X 'main.label=unterminated -w`:   `-s -X 'main.label=unterminated -w`,
		"-s -w -X main.version=1.2.3":         "-X main.version=1.2.3",
		"-X main.version=1.2.3 -s -w":         "-X main.version=1.2.3",
		"-w":                                  "",
		"-X main.a=1 -X main.b=2":             "-X main.a=1 -X main.b=2",
		"-extldflags -s -X main.a=1":          "-extldflags -s -X main.a=1",
		"-s -w -extldflags -w":                "-extldflags -w",
	} {
		require.Equal(t, want, stripLinkerStrip(in), in)
	}
}

func TestFormulaOutputOnlyWhenNotFormulaName(t *testing.T) {
	cfg := baseConfig()
	cfg.Name = "foo-cli"
	ctx := setup(t, cfg, true)
	require.NoError(t, Archive{}.Run(ctx))
	out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.NoError(t, err)
	require.Contains(t, out, `system "go", "build", *std_go_args(ldflags:, output: bin/"foo"), "./cmd/foo"`)
}

func TestRubyQuote(t *testing.T) {
	require.Equal(t, `"a \"b\" \\ \#{x}\n"`, rubyQuote("a \"b\" \\ #{x}\n"))
}

// setup builds a context with binaries for every bottle platform plus a
// windows one that must be ignored, and a source archive.
func setup(t *testing.T, cfg config.HomebrewBottle, withSource bool) *context.Context {
	t.Helper()
	return setupIn(t, cfg, withSource, t.TempDir())
}

// setupIn is setup with its dist in the given directory. A dist inside the
// working directory gets relative artifact paths, as in a real checkout.
func setupIn(t *testing.T, cfg config.HomebrewBottle, withSource bool, dist string) *context.Context {
	t.Helper()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foo",
		Dist:        dist,
		Builds: []config.Build{{
			ID:     "foo",
			Binary: "foo",
			Main:   "./cmd/foo",
			BuildDetails: config.BuildDetails{
				Ldflags: []string{"-s -w -X main.version={{ .Version }}"},
				Env:     []string{"CGO_ENABLED=0"},
			},
		}},
		HomebrewBottles: []config.HomebrewBottle{cfg},
	}, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))

	for _, p := range []struct{ goos, goarch string }{
		{"darwin", "arm64"},
		{"darwin", "amd64"},
		{"linux", "arm64"},
		{"linux", "amd64"},
		{"windows", "amd64"},
	} {
		path := filepath.Join(dist, p.goos+"_"+p.goarch, "foo")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(p.goos+p.goarch), 0o755))
		art := &artifact.Artifact{
			Type:   artifact.Binary,
			Name:   "foo",
			Path:   path,
			Goos:   p.goos,
			Goarch: p.goarch,
			Target: p.goos + "_" + p.goarch,
			Extra: map[string]any{
				artifact.ExtraID:     "foo",
				artifact.ExtraBinary: "foo",
			},
		}
		if p.goarch == "amd64" {
			art.Goamd64 = "v1"
			art.Target += "_v1"
		}
		ctx.Artifacts.Add(art)
	}
	if withSource {
		path := filepath.Join(dist, "foo-1.2.3.tar.gz")
		require.NoError(t, os.WriteFile(path, []byte("source"), 0o644))
		ctx.Artifacts.Add(&artifact.Artifact{
			Type: artifact.UploadableSourceArchive,
			Name: "foo-1.2.3.tar.gz",
			Path: path,
		})
	}
	require.NoError(t, Archive{}.Default(ctx))
	return ctx
}

func baseConfig() config.HomebrewBottle {
	return config.HomebrewBottle{
		Repository:  config.RepoRef{Owner: "blairham", Name: "homebrew-tap"},
		Description: `Run "foo" fast`,
		Homepage:    "https://example.com",
		License:     "MIT",
		Test:        `system "#{bin}/foo", "--version"`,
	}
}

func TestArchiveAndFormula(t *testing.T) {
	ctx := setup(t, baseConfig(), true)
	require.NoError(t, Archive{}.Run(ctx))

	bottles := ctx.Artifacts.Filter(artifact.ByType(artifact.HomebrewBottle)).List()
	names := make([]string, 0, len(bottles))
	for _, b := range bottles {
		names = append(names, b.Name)
	}
	require.ElementsMatch(t, []string{
		"foo-1.2.3.arm64_monterey.bottle.tar.gz",
		"foo-1.2.3.monterey.bottle.tar.gz",
		"foo-1.2.3.arm64_linux.bottle.tar.gz",
		"foo-1.2.3.x86_64_linux.bottle.tar.gz",
	}, names)

	for _, b := range bottles {
		if b.Name != "foo-1.2.3.arm64_linux.bottle.tar.gz" {
			continue
		}
		require.Equal(t, map[string]string{
			"foo/":              "",
			"foo/1.2.3/":        "",
			"foo/1.2.3/bin/":    "",
			"foo/1.2.3/bin/foo": "linuxarm64",
		}, untar(t, b.Path))
	}

	require.NoError(t, doRun(ctx, ctx.Config.HomebrewBottles[0], client.NewMock()))
	formulas := ctx.Artifacts.Filter(artifact.ByType(artifact.HomebrewBottleFormula)).List()
	require.Len(t, formulas, 1)
	content, err := os.ReadFile(formulas[0].Path)
	require.NoError(t, err)
	// checksums are of fixture bytes, so they are stable.
	golden.RequireEqualRb(t, content)
}

func TestFormulaCustomInstall(t *testing.T) {
	cfg := baseConfig()
	cfg.Install = `system "make", "install", "PREFIX=#{prefix}"`
	cfg.ExtraInstall = `generate_completions_from_executable(bin/"foo", "completion")`
	ctx := setup(t, cfg, true)
	require.NoError(t, Archive{}.Run(ctx))
	out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.NoError(t, err)
	require.Contains(t, out, `  def install
    system "make", "install", "PREFIX=#{prefix}"
    generate_completions_from_executable(bin/"foo", "completion")
  end`)
	require.NotContains(t, out, `depends_on "go"`)
}

func TestFormulaDefaultInstallNotReproducible(t *testing.T) {
	for name, tt := range map[string]struct {
		edit func(*config.Build)
		want string
	}{
		"tags":      {func(b *config.Build) { b.Tags = []string{"netgo"} }, "sets tags"},
		"flags":     {func(b *config.Build) { b.Flags = []string{"-trimpath", "-mod=vendor"} }, "sets flags"},
		"gcflags":   {func(b *config.Build) { b.Gcflags = []string{"-N"} }, "sets gcflags"},
		"asmflags":  {func(b *config.Build) { b.Asmflags = []string{"-D=X"} }, "sets asmflags"},
		"buildmode": {func(b *config.Build) { b.Buildmode = "pie" }, "sets buildmode"},
		"env":       {func(b *config.Build) { b.Env = append(b.Env, "GOFLAGS=-trimpath") }, "sets env GOFLAGS"},
		"overrides": {func(b *config.Build) {
			b.BuildDetailsOverrides = []config.BuildDetailsOverride{{Goos: "linux"}}
		}, "sets overrides"},
		"tool":    {func(b *config.Build) { b.Tool = "go1.22" }, "sets tool"},
		"command": {func(b *config.Build) { b.Command = "test" }, "sets command"},
		"several": {func(b *config.Build) {
			b.Tags = []string{"netgo"}
			b.Gcflags = []string{"-N"}
		}, "sets gcflags, tags"},
		"per-target ldflags": {func(b *config.Build) {
			b.Ldflags = []string{"-X main.os={{ .Os }}-{{ .Arch }}"}
		}, "renders different ldflags per target"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := setup(t, baseConfig(), true)
			tt.edit(&ctx.Config.Builds[0])
			require.NoError(t, Archive{}.Run(ctx))
			_, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
			require.ErrorContains(t, err, tt.want)
			require.ErrorContains(t, err, "set install")

			// a custom install is the way out.
			cfg := ctx.Config.HomebrewBottles[0]
			cfg.Install = `system "make", "install"`
			_, err = buildFormula(ctx, cfg, client.NewMock())
			require.NoError(t, err)
		})
	}
}

func TestFormulaDefaultInstallAllowedFlags(t *testing.T) {
	ctx := setup(t, baseConfig(), true)
	ctx.Config.Builds[0].Flags = []string{"-trimpath", "-v", "-x"}
	require.NoError(t, Archive{}.Run(ctx))
	out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.NoError(t, err)
	require.Contains(t, out, `system "go", "build", *std_go_args(`)
}

func TestFormulaRequiresSource(t *testing.T) {
	ctx := setup(t, baseConfig(), false)
	require.NoError(t, Archive{}.Run(ctx))
	_, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.ErrorIs(t, err, ErrNoSourceArchive)
}

func TestBottleExtraFiles(t *testing.T) {
	cfg := baseConfig()
	src := filepath.Join(t.TempDir(), "_foo")
	require.NoError(t, os.WriteFile(src, []byte("#compdef foo"), 0o644))
	cfg.IDs = []string{"foo"}
	cfg.Bottles.Files = []config.HomebrewBottleFile{{Src: src, Dst: "share/zsh/site-functions/_foo"}}
	ctx := setup(t, cfg, true)
	require.NoError(t, Archive{}.Run(ctx))
	b := ctx.Artifacts.Filter(artifact.ByType(artifact.HomebrewBottle)).List()[0]
	files := untar(t, b.Path)
	require.Equal(t, "#compdef foo", files["foo/1.2.3/share/zsh/site-functions/_foo"])
	require.Contains(t, files, "foo/1.2.3/share/zsh/")
}

func TestNoBinaries(t *testing.T) {
	cfg := baseConfig()
	cfg.IDs = []string{"nope"}
	ctx := setup(t, cfg, true)
	require.ErrorIs(t, Archive{}.Run(ctx), ErrNoBinaries)
}

func TestSkip(t *testing.T) {
	require.True(t, Archive{}.Skip(testctx.Wrap(t.Context())))
	require.True(t, Formula{}.Skip(testctx.Wrap(t.Context())))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{HomebrewBottles: []config.HomebrewBottle{{}}})
	require.False(t, Archive{}.Skip(ctx))
	require.False(t, Formula{}.Skip(ctx))
}

func untar(t *testing.T, path string) map[string]string {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()
	gr, err := gzip.NewReader(f)
	require.NoError(t, err)
	tr := tar.NewReader(gr)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		require.NoError(t, err)
		b, err := io.ReadAll(tr)
		require.NoError(t, err)
		if h.Typeflag == tar.TypeReg {
			want := int64(0o644)
			if filepath.Base(filepath.Dir(h.Name)) == "bin" {
				want = 0o755
			}
			require.Equal(t, want, h.Mode, h.Name)
		}
		out[h.Name] = string(b)
	}
}

func TestBottleArm64BaselineOnly(t *testing.T) {
	ctx := setup(t, baseConfig(), true)
	// the same build also targets ARM64 with LSE, which the generic
	// arm64 tags cannot carry: Homebrew pours them on CPUs without it.
	for _, goos := range []string{"darwin", "linux"} {
		path := filepath.Join(ctx.Config.Dist, goos+"_arm64_v8.0_lse", "foo")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(goos+"lse"), 0o755))
		ctx.Artifacts.Add(&artifact.Artifact{
			Type:    artifact.Binary,
			Name:    "foo",
			Path:    path,
			Goos:    goos,
			Goarch:  "arm64",
			Goarm64: "v8.0,lse",
			Target:  goos + "_arm64_v8.0,lse",
			Extra: map[string]any{
				artifact.ExtraID:     "foo",
				artifact.ExtraBinary: "foo",
			},
		})
	}
	require.NoError(t, Archive{}.Run(ctx))

	got := map[string]string{}
	for _, b := range ctx.Artifacts.Filter(artifact.ByType(artifact.HomebrewBottle)).List() {
		got[b.Name] = untar(t, b.Path)["foo/1.2.3/bin/foo"]
	}
	require.Equal(t, "darwinarm64", got["foo-1.2.3.arm64_monterey.bottle.tar.gz"])
	require.Equal(t, "linuxarm64", got["foo-1.2.3.arm64_linux.bottle.tar.gz"])
}

func TestBottleRejectsDuplicateKegPaths(t *testing.T) {
	dir := t.TempDir()
	var bins []*artifact.Artifact
	for _, name := range []string{"a", "b"} {
		path := filepath.Join(dir, name, "foo")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(name), 0o755))
		bins = append(bins, &artifact.Artifact{Name: "foo", Path: path})
	}
	dst := filepath.Join(dir, "foo.bottle.tar.gz")
	err := writeBottle(dst, "foo", "1.2.3", time.Time{}, bins, nil)
	require.ErrorContains(t, err, "would both be installed at foo/1.2.3/bin/foo")
	require.NoFileExists(t, dst)
}

// writeModule writes a module with one command and one library, the case
// where "./..." builds a single binary from a pattern matching two packages.
func writeModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":          "module example.com/foo\n\ngo 1.22\n",
		"cmd/foo/main.go": "package main\n\nfunc main() {}\n",
		"lib/lib.go":      "package lib\n\nfunc Lib() {}\n",
	} {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	}
	return dir
}

func TestFormulaEllipsisMain(t *testing.T) {
	t.Chdir(writeModule(t))
	ctx := setup(t, baseConfig(), true)
	ctx.Config.Builds[0].Main = "./..."
	require.NoError(t, Archive{}.Run(ctx))
	out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.NoError(t, err)
	require.Contains(t, out, `system "go", "build", *std_go_args(ldflags:), "./cmd/foo"`)
	require.NotContains(t, out, `"./..."`)
}

func TestFormulaEllipsisMainNoMatch(t *testing.T) {
	dir := writeModule(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "cmd", "bar"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cmd", "bar", "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644))
	t.Chdir(dir)
	ctx := setup(t, baseConfig(), true)
	ctx.Config.Builds[0].Main = "./cmd/bar/..."
	require.NoError(t, Archive{}.Run(ctx))
	_, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.ErrorContains(t, err, `"./cmd/bar/..." matches no main package named "foo"`)
	require.ErrorContains(t, err, "set install")
}

func TestLdflagsLines(t *testing.T) {
	short := "-X main.version=1.2.3"
	require.Equal(t, []string{`ldflags = "-X main.version=1.2.3"`}, ldflagsLines(short))

	long := "-X github.com/blairham/k4a/internal/version.Version=0.3.1-next" +
		" -X github.com/blairham/k4a/internal/version.Commit=037d3913fa46ac90187d0f5d6e6c6a0aff0ca237" +
		" -X 'main.label=alpha -w beta' -extldflags=-static"
	lines := ldflagsLines(long)
	require.Equal(t, []string{
		"ldflags = [",
		`  "-X github.com/blairham/k4a/internal/version.Version=0.3.1-next",`,
		`  "-X github.com/blairham/k4a/internal/version.Commit=037d3913fa46ac90187d0f5d6e6c6a0aff0ca237",`,
		`  "-X 'main.label=alpha -w beta'",`,
		`  "-extldflags=-static",`,
		"]",
	}, lines)
	// std_go_args joins the array with spaces: go build gets the same flags.
	var elems []string
	for _, l := range lines[1 : len(lines)-1] {
		elems = append(elems, strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(l), `"`), `",`))
	}
	require.Equal(t, long, strings.Join(elems, " "))
}

func TestFormulaLongLdflagsFitsAuditLineLength(t *testing.T) {
	ctx := setup(t, baseConfig(), true)
	ctx.Config.Builds[0].Ldflags = []string{
		"-s -w",
		"-X github.com/example/foo/internal/version.Version={{ .Version }}",
		"-X github.com/example/foo/internal/version.Commit=037d3913fa46ac90187d0f5d6e6c6a0aff0ca237",
		"-X github.com/example/foo/internal/version.Date=2026-12-04T01:35:58Z",
	}
	require.NoError(t, Archive{}.Run(ctx))
	out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.NoError(t, err)
	require.Contains(t, out, "    ldflags = [\n")
	// Homebrew's .rubocop.yml exempts these from Layout/LineLength.
	exempt := []string{` url "`, ` homepage "`, "    sha256 cellar: "}
	for line := range strings.SplitSeq(out, "\n") {
		if slices.ContainsFunc(exempt, func(p string) bool { return strings.Contains(line, p) }) {
			continue
		}
		require.LessOrEqual(t, len(line), formulaMaxLine, line)
	}
}

// A package-scoped ldflags value has to reach go build as its own -ldflags,
// after the -ldflags=-s -w that std_go_args adds: put behind -s -w, the
// value no longer starts with its pattern, and go build hands the pattern to
// the linker as an argument.
func TestFormulaScopedLdflagsBuildFromSource(t *testing.T) {
	ctx := setup(t, baseConfig(), true)
	ctx.Config.Builds[0].Ldflags = []string{"example.com/foo/cmd/foo=-X main.version={{ .Version }}"}
	require.NoError(t, Archive{}.Run(ctx))
	out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.NoError(t, err)
	require.Contains(t, out, `system "go", "build", *std_go_args, "-ldflags=#{ldflags}", "./cmd/foo"`)
	m := regexp.MustCompile(`ldflags = "(.*)"`).FindStringSubmatch(out)
	require.NotNil(t, m, out)
	scoped := m[1]
	require.Equal(t, "example.com/foo/cmd/foo=-X main.version="+ctx.Version, scoped)

	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "cmd", "foo"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/foo\n\ngo 1.22\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cmd", "foo", "main.go"), []byte(
		"package main\n\nvar version = \"dev\"\n\nfunc main() { println(version) }\n"), 0o644))
	goBuild := func(ldflags ...string) (string, error) {
		bin := filepath.Join(t.TempDir(), "foo")
		args := []string{"build", "-trimpath", "-o=" + bin}
		for _, l := range ldflags {
			args = append(args, "-ldflags="+l)
		}
		cmd := exec.Command("go", append(args, "./cmd/foo")...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off")
		if b, err := cmd.CombinedOutput(); err != nil {
			return string(b), err
		}
		b, err := exec.Command(bin).CombinedOutput()
		return strings.TrimSpace(string(b)), err
	}

	// What std_go_args(ldflags:) would run: the pattern ends up at the linker.
	got, err := goBuild("-s -w " + scoped)
	require.Error(t, err)
	require.Contains(t, got, "usage: link")

	// What the formula runs.
	got, err = goBuild("-s -w", scoped)
	require.NoError(t, err, got)
	require.Equal(t, ctx.Version, got)
}

func TestFormulaLongScopedLdflagsJoinsTheArray(t *testing.T) {
	ctx := setup(t, baseConfig(), true)
	ctx.Config.Builds[0].Ldflags = []string{
		"example.com/foo/cmd/foo=-X example.com/foo/internal/version.Version={{ .Version }}",
		"-X example.com/foo/internal/version.Commit=037d3913fa46ac90187d0f5d6e6c6a0aff0ca237",
	}
	require.NoError(t, Archive{}.Run(ctx))
	out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.NoError(t, err)
	require.Contains(t, out, "    ldflags = [\n      \"example.com/foo/cmd/foo=-X example.com/foo/internal/version.Version=")
	require.Contains(t, out, `system "go", "build", *std_go_args, "-ldflags=#{ldflags.join(" ")}", "./cmd/foo"`)
}

func TestFormulaSameBinaryNameFromTwoBuilds(t *testing.T) {
	ctx := setup(t, baseConfig(), true)
	// a macOS build of ./cmd/foo and a Linux build of ./cmd/foo-linux, both
	// named foo, with identical ldflags.
	linux := ctx.Config.Builds[0]
	linux.ID = "foo-linux"
	linux.Main = "./cmd/foo-linux"
	ctx.Config.Builds = append(ctx.Config.Builds, linux)
	for _, a := range ctx.Artifacts.Filter(artifact.ByGoos("linux")).List() {
		a.Extra[artifact.ExtraID] = "foo-linux"
	}
	require.NoError(t, Archive{}.Run(ctx))
	_, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.ErrorContains(t, err, `binary "foo" comes from builds`)
	require.ErrorContains(t, err, `"foo-linux"`)
	require.ErrorContains(t, err, "set install")

	cfg := ctx.Config.HomebrewBottles[0]
	cfg.Install = `system "make", "install"`
	_, err = buildFormula(ctx, cfg, client.NewMock())
	require.NoError(t, err)
}

func TestFormulaTemplatedCGO(t *testing.T) {
	for name, tt := range map[string]struct {
		env     string
		mode    string
		want    string
		wantErr string
	}{
		"resolves to 0": {env: "CGO_ENABLED={{ .Env.CGO_MODE }}", mode: "0", want: `with_env(CGO_ENABLED: "0") do`},
		"resolves to 1": {env: "CGO_ENABLED={{ .Env.CGO_MODE }}", mode: "1", want: `with_env(CGO_ENABLED: "1") do`},
		"not 0 or 1":    {env: "CGO_ENABLED={{ .Env.CGO_MODE }}", mode: "auto", wantErr: "neither 0 nor 1"},
		"per target":    {env: `CGO_ENABLED={{ if eq .Os "darwin" }}1{{ else }}0{{ end }}`, wantErr: "different CGO_ENABLED per target"},
		"last one wins": {env: "CGO_ENABLED=1", want: `with_env(CGO_ENABLED: "1") do`},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := setup(t, baseConfig(), true)
			ctx.Env["CGO_MODE"] = tt.mode
			ctx.Config.Builds[0].Env = []string{"CGO_ENABLED=0", tt.env}
			require.NoError(t, Archive{}.Run(ctx))
			out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				require.ErrorContains(t, err, "set install")
				return
			}
			require.NoError(t, err)
			require.NotContains(t, out, "{{")
			require.Equal(t, 1, strings.Count(out, `CGO_ENABLED`))
			require.Contains(t, out, tt.want)
		})
	}
}

// TestFormulaCGOFreshEnv renders each target against its own copy of the
// environment: base.TemplateEnv sets what it renders on the template's env,
// and tmpl.New shares ctx.Env, so the linux target's 0 used to be read back
// as .Env.CGO_ENABLED on macOS.
func TestFormulaCGOFreshEnv(t *testing.T) {
	ctx := setup(t, baseConfig(), true)
	ctx.Env["CGO_ENABLED"] = "1"
	ctx.Config.Builds[0].Env = []string{`CGO_ENABLED={{ if eq .Os "linux" }}0{{ else }}{{ .Env.CGO_ENABLED }}{{ end }}`}
	require.NoError(t, Archive{}.Run(ctx))
	_, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.ErrorContains(t, err, "different CGO_ENABLED per target")
	require.ErrorContains(t, err, "set install")
	require.Equal(t, "1", ctx.Env["CGO_ENABLED"])
}

// TestFormulaBuildOptionsInEnv renders build.env with the build options the
// Go builder supplies (.Name, .Path, .Ext, .Target).
func TestFormulaBuildOptionsInEnv(t *testing.T) {
	for name, tt := range map[string]struct {
		env     []string
		want    string
		wantErr string
	}{
		".Name":   {env: []string{`CGO_ENABLED={{ if eq .Name "foo" }}0{{ else }}1{{ end }}`}, want: `with_env(CGO_ENABLED: "0") do`},
		".Ext":    {env: []string{`CGO_ENABLED={{ if eq .Ext "" }}0{{ else }}1{{ end }}`}, want: `with_env(CGO_ENABLED: "0") do`},
		".Path":   {env: []string{`CGO_ENABLED={{ if eq (base .Path) "foo" }}0{{ else }}1{{ end }}`}, want: `with_env(CGO_ENABLED: "0") do`},
		".Target": {env: []string{`CGO_ENABLED={{ if contains .Target "linux" }}0{{ else }}1{{ end }}`}, wantErr: "different CGO_ENABLED per target"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := setup(t, baseConfig(), true)
			ctx.Config.Builds[0].Env = tt.env
			require.NoError(t, Archive{}.Run(ctx))
			out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				require.ErrorContains(t, err, "set install")
				return
			}
			require.NoError(t, err)
			require.NotContains(t, out, "{{")
			require.Contains(t, out, tt.want)
		})
	}
}

// TestFormulaReplacingUniversalBinary renders CGO_ENABLED for a universal
// binary that replaced the darwin slices. Its own target is darwin_all, so
// the formula renders the recorded target of each slice, as it was built.
func TestFormulaReplacingUniversalBinary(t *testing.T) {
	for name, tt := range map[string]struct {
		env     []string
		want    string
		wantErr string
	}{
		"literal":  {env: []string{"CGO_ENABLED=0"}, want: `with_env(CGO_ENABLED: "0") do`},
		"no env":   {},
		".Name":    {env: []string{`CGO_ENABLED={{ if eq .Name "foo" }}0{{ else }}1{{ end }}`}, want: `with_env(CGO_ENABLED: "0") do`},
		"per arch": {env: []string{`CGO_ENABLED={{ if eq .Arch "arm64" }}1{{ else }}0{{ end }}`}, wantErr: "different CGO_ENABLED per target"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := setup(t, baseConfig(), true)
			ctx.Config.Builds[0].Env = tt.env
			ctx.Config.Builds[0].Targets = []string{"darwin_amd64_v1", "darwin_arm64_v8.0", "linux_amd64_v1", "linux_arm64_v8.0", "windows_amd64_v1"}
			require.NoError(t, ctx.Artifacts.Remove(artifact.And(artifact.ByType(artifact.Binary), artifact.ByGoos("darwin"))))
			path := filepath.Join(ctx.Config.Dist, "foo_darwin_all", "foo")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, []byte("universal"), 0o755))
			ctx.Artifacts.Add(&artifact.Artifact{
				Type:   artifact.UniversalBinary,
				Name:   "foo",
				Path:   path,
				Goos:   "darwin",
				Goarch: "all",
				Extra: map[string]any{
					artifact.ExtraID:       "foo",
					artifact.ExtraBinary:   "foo",
					artifact.ExtraReplaces: true,
					artifact.ExtraSlices: []artifact.UniversalSlice{
						{Goarch: "amd64", Goamd64: "v1", Target: "darwin_amd64_v1"},
						{Goarch: "arm64", Goarm64: "v8.0", Target: "darwin_arm64_v8.0"},
					},
				},
			})
			require.NoError(t, Archive{}.Run(ctx))
			out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				require.ErrorContains(t, err, "set install")
				return
			}
			require.NoError(t, err)
			require.Contains(t, out, "arm64_monterey:")
			require.Contains(t, out, "monterey:")
			if tt.want == "" {
				require.NotContains(t, out, "with_env(")
				return
			}
			require.Contains(t, out, tt.want)
		})
	}
}

// TestFormulaUniversalBinarySliceBinary renders each rebuilt darwin slice
// with its own .Binary. The universal binary copies Extra from one slice, so
// reading its ExtraBinary gave every slice the same name, while the Go
// builder renders build.env with each slice's own.
func TestFormulaUniversalBinarySliceBinary(t *testing.T) {
	ctx := setup(t, baseConfig(), true)
	ctx.Config.Builds[0].Binary = "foo-{{ .Arch }}"
	ctx.Config.Builds[0].Env = []string{`CGO_ENABLED={{ if eq .Binary "foo-arm64" }}1{{ else }}0{{ end }}`}
	ctx.Config.Builds[0].Targets = []string{"darwin_amd64_v1", "darwin_arm64_v8.0", "linux_amd64_v1", "linux_arm64_v8.0"}
	require.NoError(t, ctx.Artifacts.Remove(artifact.And(artifact.ByType(artifact.Binary), artifact.ByGoos("darwin"))))
	path := filepath.Join(ctx.Config.Dist, "foo_darwin_all", "foo")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("universal"), 0o755))
	ctx.Artifacts.Add(&artifact.Artifact{
		Type:   artifact.UniversalBinary,
		Name:   "foo",
		Path:   path,
		Goos:   "darwin",
		Goarch: "all",
		Extra: map[string]any{
			artifact.ExtraID:       "foo",
			artifact.ExtraBinary:   "foo-amd64", // copied from the amd64 slice
			artifact.ExtraExt:      "",
			artifact.ExtraBuilder:  "go",
			artifact.ExtraReplaces: true,
			artifact.ExtraSlices: []artifact.UniversalSlice{
				{Goarch: "amd64", Goamd64: "v1", Target: "darwin_amd64_v1"},
				{Goarch: "arm64", Goarm64: "v8.0", Target: "darwin_arm64_v8.0"},
			},
		},
	})
	require.NoError(t, Archive{}.Run(ctx))
	_, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.ErrorContains(t, err, "different CGO_ENABLED per target")
	require.ErrorContains(t, err, "set install")
}

// addUniversal replaces the darwin binaries with a universal binary named
// name, merged from slices.
func addUniversal(t *testing.T, ctx *context.Context, name string, slices []artifact.UniversalSlice) {
	t.Helper()
	require.NoError(t, ctx.Artifacts.Remove(artifact.And(artifact.ByType(artifact.Binary), artifact.ByGoos("darwin"))))
	path := filepath.Join(ctx.Config.Dist, name+"_darwin_all", name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("universal"), 0o755))
	ctx.Artifacts.Add(&artifact.Artifact{
		Type:   artifact.UniversalBinary,
		Name:   name,
		Path:   path,
		Goos:   "darwin",
		Goarch: "all",
		Extra: map[string]any{
			artifact.ExtraID:       "foo",
			artifact.ExtraBinary:   name,
			artifact.ExtraExt:      "",
			artifact.ExtraBuilder:  "go",
			artifact.ExtraReplaces: true,
			artifact.ExtraSlices:   slices,
		},
	})
}

// TestFormulaUniversalBinaryUnbottledSlice checks only the slices that get a
// bottle tag. With goamd64 left at v1, a v3 Intel slice is in no bottle, so
// its ldflags and its build do not have to match the bottled slices'.
func TestFormulaUniversalBinaryUnbottledSlice(t *testing.T) {
	for name, intelBuild := range map[string]string{
		"ldflags": "",
		"build":   "other",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := setup(t, baseConfig(), true)
			ctx.Config.Builds[0].Ldflags = []string{"-X main.version={{ .Version }}", `{{ if eq .Env.GOAMD64 "v3" }}-X main.cpu=v3{{ end }}`}
			ctx.Config.Builds[0].Targets = []string{"darwin_amd64_v3", "darwin_arm64_v8.0", "linux_amd64_v1", "linux_arm64_v8.0"}
			addUniversal(t, ctx, "foo", []artifact.UniversalSlice{
				{Goarch: "amd64", Goamd64: "v3", Target: "darwin_amd64_v3", Name: "foo", BuildID: cmp.Or(intelBuild, "foo")},
				{Goarch: "arm64", Goarm64: "v8.0", Target: "darwin_arm64_v8.0", Name: "foo", BuildID: "foo"},
			})
			require.NoError(t, Archive{}.Run(ctx))
			out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
			require.NoError(t, err)
			require.Contains(t, out, " arm64_monterey:")
			require.NotContains(t, out, " monterey:")
			require.NotContains(t, out, "main.cpu")
		})
	}
}

// TestFormulaMultiCommandLinkerValues gives every command of a multi-command
// build the linker values the release build gave it. With main ./...
// finding cmd/bar and cmd/foo, the Go builder runs one go build for both and
// renders build.env and ldflags once, with the first command by package
// path, bar: foo's bottled binary has label=bar and the CGO setting bar
// rendered, so its source build must too.
func TestFormulaMultiCommandLinkerValues(t *testing.T) {
	dir := writeModule(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "cmd", "bar"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cmd", "bar", "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644))
	t.Chdir(dir)

	for name, tt := range map[string]struct {
		env  []string
		want string
	}{
		"ldflags": {want: `ldflags = "-X main.label=bar"`},
		"env":     {env: []string{`CGO_ENABLED={{ if eq .Binary "bar" }}0{{ else }}1{{ end }}`}, want: `with_env(CGO_ENABLED: "0") do`},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := setup(t, baseConfig(), true)
			ctx.Config.Builds[0].ID = "project"
			ctx.Config.Builds[0].Main = "./..."
			ctx.Config.Builds[0].InternalDefaults.ID = true
			ctx.Config.Builds[0].Env = tt.env
			ctx.Config.Builds[0].Ldflags = []string{"-X main.label={{ .Binary }}"}
			for _, foo := range ctx.Artifacts.Filter(artifact.ByType(artifact.Binary)).List() {
				foo.Extra[artifact.ExtraID] = "foo"
				foo.Extra[artifact.ExtraBuildID] = "project"
				bar := *foo
				bar.Name = "bar"
				bar.Path = filepath.Join(filepath.Dir(foo.Path), "bar")
				bar.Extra = maps.Clone(foo.Extra)
				bar.Extra[artifact.ExtraID] = "bar"
				bar.Extra[artifact.ExtraBinary] = "bar"
				require.NoError(t, os.WriteFile(bar.Path, []byte("bar"), 0o755))
				ctx.Artifacts.Add(&bar)
			}
			require.NoError(t, Archive{}.Run(ctx))
			out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
			require.NoError(t, err)
			require.Contains(t, out, `*std_go_args(ldflags:), "./cmd/foo"`)
			require.Contains(t, out, `*std_go_args(ldflags:, output: bin/"bar"), "./cmd/bar"`)
			require.Equal(t, 2, strings.Count(out, tt.want), out)
			require.NotContains(t, out, "main.label=foo")
			require.NotContains(t, out, `CGO_ENABLED: "1"`)
		})
	}
}

// TestFormulaArtifactPathInCheckout renders build.env with each binary at the
// absolute path the Go builder wrote it to. With dist inside the checkout,
// Artifacts.Add stores that path relative to it, but the builder rendered
// build.env before then, so .ArtifactPath was absolute: next to .Path.
func TestFormulaArtifactPathInCheckout(t *testing.T) {
	dir := writeModule(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "cmd", "bar"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cmd", "bar", "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644))
	t.Chdir(dir)
	// Getwd, not dir: on macOS the temporary directory is reached through a
	// symlink, and Artifacts.Add only relativizes paths under Getwd's answer.
	cwd, err := os.Getwd()
	require.NoError(t, err)

	for name, multi := range map[string]bool{"single command": false, "multi command": true} {
		t.Run(name, func(t *testing.T) {
			ctx := setupIn(t, baseConfig(), true, filepath.Join(cwd, "dist-"+strings.ReplaceAll(name, " ", "-")))
			// The lead command of a multi-command build is bar, so compare
			// directories: the builder writes every command next to .Path.
			ctx.Config.Builds[0].Env = []string{`CGO_ENABLED={{ if eq (dir .ArtifactPath) (dir .Path) }}0{{ else }}1{{ end }}`}
			if multi {
				ctx.Config.Builds[0].ID = "project"
				ctx.Config.Builds[0].Main = "./..."
				ctx.Config.Builds[0].InternalDefaults.ID = true
			}
			for _, foo := range ctx.Artifacts.Filter(artifact.ByType(artifact.Binary)).List() {
				require.False(t, filepath.IsAbs(foo.Path), "dist must be inside the checkout: %s", foo.Path)
				if !multi {
					continue
				}
				foo.Extra[artifact.ExtraID] = "foo"
				foo.Extra[artifact.ExtraBuildID] = "project"
				bar := *foo
				bar.Name = "bar"
				bar.Path = filepath.Join(filepath.Dir(foo.Path), "bar")
				bar.Extra = maps.Clone(foo.Extra)
				bar.Extra[artifact.ExtraID] = "bar"
				bar.Extra[artifact.ExtraBinary] = "bar"
				require.NoError(t, os.WriteFile(bar.Path, []byte("bar"), 0o755))
				ctx.Artifacts.Add(&bar)
			}
			require.NoError(t, Archive{}.Run(ctx))
			out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
			require.NoError(t, err)
			want := 1
			if multi {
				want = 2
			}
			require.Equal(t, want, strings.Count(out, `with_env(CGO_ENABLED: "0") do`), out)
			require.NotContains(t, out, `CGO_ENABLED: "1"`)
		})
	}
}

// TestFormulaRenamedUniversalBinary builds from source the command a
// universal binary was merged from, not the one its name_template names:
// with main ./... finding cmd/foo and cmd/bar, a universal binary of foo
// renamed to bar holds foo, so the formula builds ./cmd/foo into bin/bar.
func TestFormulaRenamedUniversalBinary(t *testing.T) {
	dir := writeModule(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "cmd", "bar"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cmd", "bar", "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644))
	t.Chdir(dir)

	for name, tt := range map[string]struct {
		armSlice string
		wantErr  string
	}{
		"renamed":           {armSlice: "foo"},
		"slices disagree":   {armSlice: "bar", wantErr: `built from commands "foo" and "bar"`},
		"no recorded names": {armSlice: ""},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := setup(t, baseConfig(), true)
			ctx.Config.Builds[0].ID = "project"
			ctx.Config.Builds[0].Main = "./..."
			ctx.Config.Builds[0].InternalDefaults.ID = true
			ctx.Config.Builds[0].Targets = []string{"darwin_amd64_v1", "darwin_arm64_v8.0", "linux_amd64_v1", "linux_arm64_v8.0"}
			for _, a := range ctx.Artifacts.Filter(artifact.ByType(artifact.Binary)).List() {
				a.Extra[artifact.ExtraBuildID] = "project"
			}
			intelSlice := "foo"
			if tt.armSlice == "" {
				intelSlice = ""
			}
			addUniversal(t, ctx, "bar", []artifact.UniversalSlice{
				{Goarch: "amd64", Goamd64: "v1", Target: "darwin_amd64_v1", Name: intelSlice, BuildID: "project"},
				{Goarch: "arm64", Goarm64: "v8.0", Target: "darwin_arm64_v8.0", Name: tt.armSlice, BuildID: "project"},
			})
			require.NoError(t, Archive{}.Run(ctx))
			out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				require.ErrorContains(t, err, "set install")
				return
			}
			require.NoError(t, err)
			if tt.armSlice == "" {
				// Without recorded names, the universal binary's own name is
				// all there is, as before slices recorded them.
				require.Contains(t, out, `*std_go_args(ldflags:, output: bin/"bar"), "./cmd/bar"`)
				return
			}
			require.Contains(t, out, `*std_go_args(ldflags:, output: bin/"bar"), "./cmd/foo"`)
			require.NotContains(t, out, `"./cmd/bar"`)
		})
	}
}

// TestFormulaBinaryWithoutTarget asks for install when a binary carries no
// build target to render its build options from.
func TestFormulaBinaryWithoutTarget(t *testing.T) {
	ctx := setup(t, baseConfig(), true)
	for _, a := range ctx.Artifacts.Filter(artifact.ByType(artifact.Binary)).List() {
		a.Target = ""
	}
	require.NoError(t, Archive{}.Run(ctx))
	_, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.ErrorContains(t, err, "has no build target")
	require.ErrorContains(t, err, "set install")
}

// TestFormulaCGOScopedPerBinary checks that one binary's CGO_ENABLED does
// not carry over to the next binary's go build.
func TestFormulaCGOScopedPerBinary(t *testing.T) {
	ctx := setup(t, baseConfig(), true)
	bar := ctx.Config.Builds[0]
	bar.ID = "bar"
	bar.Binary = "bar"
	bar.Main = "./cmd/bar"
	bar.Env = nil
	ctx.Config.Builds = append(ctx.Config.Builds, bar)
	for _, a := range ctx.Artifacts.Filter(artifact.ByType(artifact.Binary)).List() {
		path := filepath.Join(filepath.Dir(a.Path), "bar")
		require.NoError(t, os.WriteFile(path, []byte("bar"), 0o755))
		ctx.Artifacts.Add(&artifact.Artifact{
			Type:    artifact.Binary,
			Name:    "bar",
			Path:    path,
			Goos:    a.Goos,
			Goarch:  a.Goarch,
			Goamd64: a.Goamd64,
			Target:  a.Target,
			Extra: map[string]any{
				artifact.ExtraID:     "bar",
				artifact.ExtraBinary: "bar",
			},
		})
	}
	require.NoError(t, Archive{}.Run(ctx))
	out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.NoError(t, err)
	require.Contains(t, out, `
    with_env(CGO_ENABLED: "0") do
      system "go", "build", *std_go_args(ldflags:), "./cmd/foo"
    end
`)
	// bar's build is at the install block's own indentation, outside the
	// with_env block.
	require.Contains(t, out, `
    end
    ldflags = "-X main.version=1.2.3"
    system "go", "build", *std_go_args(ldflags:, output: bin/"bar"), "./cmd/bar"
`)
	require.Equal(t, 1, strings.Count(out, "with_env("))
	require.NotContains(t, out, `ENV["CGO_ENABLED"]`)
}

// TestFormulaBuildDir checks the cd block for a build's dir, and that a
// CGO_ENABLED override wraps it, so the setting covers the build and ends
// with it.
func TestFormulaBuildDir(t *testing.T) {
	for name, tt := range map[string]struct {
		dir  string
		env  []string
		want string
	}{
		"dir": {dir: "sub", want: `
    ldflags = "-X main.version=1.2.3"
    cd "sub" do
      system "go", "build", *std_go_args(ldflags:), "./cmd/foo"
    end
  end
`},
		"dir and cgo": {dir: "sub", env: []string{"CGO_ENABLED=0"}, want: `
    ldflags = "-X main.version=1.2.3"
    with_env(CGO_ENABLED: "0") do
      cd "sub" do
        system "go", "build", *std_go_args(ldflags:), "./cmd/foo"
      end
    end
  end
`},
		"dot dir": {dir: "./", env: []string{"CGO_ENABLED=0"}, want: `
    ldflags = "-X main.version=1.2.3"
    with_env(CGO_ENABLED: "0") do
      system "go", "build", *std_go_args(ldflags:), "./cmd/foo"
    end
  end
`},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := setup(t, baseConfig(), true)
			ctx.Config.Builds[0].Dir = tt.dir
			ctx.Config.Builds[0].Env = tt.env
			require.NoError(t, Archive{}.Run(ctx))
			out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
			require.NoError(t, err)
			require.Contains(t, out, tt.want)
		})
	}
}

// thinMachO is the start of a 64-bit Mach-O file for cpu: the magic, the CPU
// type and the subtype, which is all the universal binary pipe reads.
func thinMachO(cpu macho.Cpu) []byte {
	b := make([]byte, 32)
	binary.LittleEndian.PutUint32(b[0:], macho.Magic64)
	binary.LittleEndian.PutUint32(b[4:], uint32(cpu))
	return b
}

// TestBottleUniversalBinaryTagsItsSlices runs the universal binary pipe over
// darwin builds that cannot serve both macOS tags. The result is recorded as
// darwin/all like any other universal binary, but a slice that is missing, or
// built for a newer CPU than the tag promises, must not get a bottle:
// Homebrew would pour a binary that cannot run.
func TestBottleUniversalBinaryTagsItsSlices(t *testing.T) {
	linux := []string{"arm64_linux", "x86_64_linux"}
	for name, tt := range map[string]struct {
		amd64, arm64 string // CPU level of each slice, empty for no slice
		goamd64      string
		want         []string
	}{
		"both baseline":    {amd64: "v1", arm64: "v8.0", want: []string{"arm64_monterey", "monterey"}},
		"arm64 only":       {arm64: "v8.0", want: []string{"arm64_monterey"}},
		"amd64 v3":         {amd64: "v3", arm64: "v8.0", want: []string{"arm64_monterey"}},
		"amd64 v3 chosen":  {amd64: "v3", arm64: "v8.0", goamd64: "v3", want: []string{"arm64_monterey", "monterey"}},
		"arm64 above base": {amd64: "v1", arm64: "v9.0", want: []string{"monterey"}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := baseConfig()
			cfg.Goamd64 = tt.goamd64
			ctx := setup(t, cfg, true)
			targets := []string{"linux_amd64_v1", "linux_arm64_v8.0"}
			for _, a := range ctx.Artifacts.Filter(artifact.ByType(artifact.Binary)).List() {
				if a.Goos == "linux" && a.Goarch == "amd64" && tt.goamd64 != "" {
					a.Goamd64 = tt.goamd64
				}
				if a.Goos != "darwin" {
					continue
				}
				level, cpu := tt.arm64, macho.CpuArm64
				if a.Goarch == "amd64" {
					level, cpu = tt.amd64, macho.CpuAmd64
				}
				if level == "" {
					require.NoError(t, ctx.Artifacts.Remove(artifact.And(artifact.ByGoos("darwin"), artifact.ByGoarch(a.Goarch))))
					continue
				}
				if a.Goarch == "amd64" {
					a.Goamd64 = level
				} else {
					a.Goarm64 = level
				}
				a.Target = "darwin_" + a.Goarch + "_" + level
				targets = append(targets, a.Target)
				require.NoError(t, os.WriteFile(a.Path, thinMachO(cpu), 0o755))
			}
			ctx.Config.Builds[0].Targets = targets
			ctx.Config.UniversalBinaries = []config.UniversalBinary{{Replace: true}}
			require.NoError(t, universalbinary.Pipe{}.Default(ctx))
			require.NoError(t, universalbinary.Pipe{}.Run(ctx))
			require.Len(t, ctx.Artifacts.Filter(artifact.ByType(artifact.UniversalBinary)).List(), 1)

			require.NoError(t, Archive{}.Run(ctx))
			var tags []string
			for _, b := range ctx.Artifacts.Filter(artifact.ByType(artifact.HomebrewBottle)).List() {
				tags = append(tags, artifact.MustExtra[string](*b, extraTag))
			}
			require.ElementsMatch(t, append(tt.want, linux...), tags)

			out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
			require.NoError(t, err)
			for _, tag := range []string{"arm64_monterey", "monterey"} {
				if slices.Contains(tt.want, tag) {
					require.Contains(t, out, " "+tag+":")
				} else {
					require.NotContains(t, out, " "+tag+":")
				}
			}
		})
	}
}

// TestBottleUniversalBinaryWithoutSlices rejects a universal binary that does
// not record its slices rather than guessing which tags it can serve.
func TestBottleUniversalBinaryWithoutSlices(t *testing.T) {
	ctx := setup(t, baseConfig(), true)
	require.NoError(t, ctx.Artifacts.Remove(artifact.And(artifact.ByType(artifact.Binary), artifact.ByGoos("darwin"))))
	ctx.Artifacts.Add(&artifact.Artifact{
		Type:   artifact.UniversalBinary,
		Name:   "foo",
		Path:   "foo",
		Goos:   "darwin",
		Goarch: "all",
		Extra: map[string]any{
			artifact.ExtraID:       "foo",
			artifact.ExtraReplaces: true,
		},
	})
	require.ErrorContains(t, Archive{}.Run(ctx), "does not record its slices")
}

// TestFormulaLdflagsBuildEnv renders ldflags with the environment the Go
// builder renders them with: ctx.Env, then the build's rendered env, then the
// target's GOOS, GOARCH and friends.
func TestFormulaLdflagsBuildEnv(t *testing.T) {
	for name, tt := range map[string]struct {
		ambient string
		ldflags []string
		want    string
		wantErr string
	}{
		"build env":                   {ldflags: []string{"-X main.mode={{ .Env.CGO_ENABLED }}"}, want: `ldflags = "-X main.mode=0"`},
		"build env wins over ambient": {ambient: "1", ldflags: []string{"-X main.mode={{ .Env.CGO_ENABLED }}"}, want: `ldflags = "-X main.mode=0"`},
		"one entry per target": {
			ldflags: []string{
				`{{ if eq .Env.GOOS "darwin" }}-X main.mode=release{{ end }}`,
				`{{ if eq .Env.GOOS "linux" }}-X main.mode=release{{ end }}`,
			},
			want: `ldflags = "-X main.mode=release"`,
		},
		"target env": {ldflags: []string{"-X main.os={{ .Env.GOOS }}"}, wantErr: "different ldflags per target"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := setup(t, baseConfig(), true)
			if tt.ambient != "" {
				ctx.Env["CGO_ENABLED"] = tt.ambient
			}
			ctx.Config.Builds[0].Ldflags = tt.ldflags
			require.NoError(t, Archive{}.Run(ctx))
			out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				require.ErrorContains(t, err, "set install")
				return
			}
			require.NoError(t, err)
			require.Contains(t, out, tt.want)
			if tt.ambient != "" {
				require.Equal(t, tt.ambient, ctx.Env["CGO_ENABLED"])
			}
		})
	}
}

// TestFormulaUniversalBinaryOwnID builds from source the binary a universal
// binary with its own id merged: the build is the one that produced the
// slices, not the universal binary's id.
func TestFormulaUniversalBinaryOwnID(t *testing.T) {
	ctx := setup(t, baseConfig(), true)
	targets := []string{"linux_amd64_v1", "linux_arm64_v8.0"}
	for _, a := range ctx.Artifacts.Filter(artifact.And(artifact.ByType(artifact.Binary), artifact.ByGoos("darwin"))).List() {
		cpu := macho.CpuArm64
		a.Target = "darwin_arm64_v8.0"
		if a.Goarch == "amd64" {
			cpu, a.Goamd64, a.Target = macho.CpuAmd64, "v1", "darwin_amd64_v1"
		}
		targets = append(targets, a.Target)
		require.NoError(t, os.WriteFile(a.Path, thinMachO(cpu), 0o755))
	}
	ctx.Config.Builds[0].Targets = targets
	ctx.Config.UniversalBinaries = []config.UniversalBinary{{ID: "foo-universal", IDs: []string{"foo"}, Replace: true}}
	require.NoError(t, universalbinary.Pipe{}.Default(ctx))
	require.NoError(t, universalbinary.Pipe{}.Run(ctx))
	unis := ctx.Artifacts.Filter(artifact.ByType(artifact.UniversalBinary)).List()
	require.Len(t, unis, 1)
	require.Equal(t, "foo-universal", unis[0].ID())

	require.NoError(t, Archive{}.Run(ctx))
	out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.NoError(t, err)
	require.Contains(t, out, " arm64_monterey:")
	require.Contains(t, out, `system "go", "build", *std_go_args(ldflags:), "./cmd/foo"`)
}

// TestFormulaMultiCommandBuild builds from source a binary of a build whose
// main matches several commands, which gives each binary its command's name
// as its id.
func TestFormulaMultiCommandBuild(t *testing.T) {
	t.Chdir(writeModule(t))
	ctx := setup(t, baseConfig(), true)
	ctx.Config.Builds[0].ID = "project"
	ctx.Config.Builds[0].Main = "./..."
	ctx.Config.Builds[0].InternalDefaults.ID = true
	for _, a := range ctx.Artifacts.Filter(artifact.ByType(artifact.Binary)).List() {
		a.Extra[artifact.ExtraID] = "foo" // the command's name
		a.Extra[artifact.ExtraBuildID] = "project"
	}
	require.NoError(t, Archive{}.Run(ctx))
	out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
	require.NoError(t, err)
	require.Contains(t, out, `system "go", "build", *std_go_args(ldflags:), "./cmd/foo"`)
}
