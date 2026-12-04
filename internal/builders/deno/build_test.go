package deno

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	api "github.com/goreleaser/goreleaser/v2/pkg/build"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestDependencies(t *testing.T) {
	require.NotEmpty(t, Default.Dependencies())
}

func TestArchTemplateField(t *testing.T) {
	// the .Arch template field must expose the Go arch (e.g. amd64, arm64),
	// like the go/rust/zig builders do, and not the raw target triple arch
	// (x86_64, aarch64). This is what gets templated into binary names and
	// build hooks before the artifact exists.
	for target, want := range map[string]string{
		"x86_64-apple-darwin":  "amd64",
		"aarch64-apple-darwin": "arm64",
	} {
		t.Run(target, func(t *testing.T) {
			parsed, err := Default.Parse(target)
			require.NoError(t, err)
			rendered, err := tmpl.New(testctx.Wrap(t.Context())).
				WithBuildOptions(api.Options{Target: parsed}).
				Apply("{{ .Arch }}")
			require.NoError(t, err)
			require.Equal(t, want, rendered)
		})
	}
}

func TestParse(t *testing.T) {
	for target, dst := range map[string]Target{
		"x86_64-pc-windows-msvc": {
			Target: "x86_64-pc-windows-msvc",
			Os:     "windows",
			Arch:   "amd64",
			Abi:    "msvc",
			Vendor: "pc",
		},
		"aarch64-apple-darwin": {
			Target: "aarch64-apple-darwin",
			Os:     "darwin",
			Arch:   "arm64",
			Vendor: "apple",
		},
	} {
		t.Run(target, func(t *testing.T) {
			got, err := Default.Parse(target)
			require.NoError(t, err)
			require.IsType(t, Target{}, got)
			require.Equal(t, dst, got.(Target))
		})
	}
	t.Run("invalid", func(t *testing.T) {
		_, err := Default.Parse("linux")
		require.Error(t, err)
	})
}

func TestWithDefaults(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		build, err := Default.WithDefaults(config.Build{})
		require.NoError(t, err)
		require.Equal(t, config.Build{
			Tool:    "deno",
			Command: "compile",
			Dir:     ".",
			Main:    "main.ts",
			Targets: defaultTargets(),
		}, build)
	})

	t.Run("invalid target", func(t *testing.T) {
		_, err := Default.WithDefaults(config.Build{
			Targets: []string{"a-b"},
		})
		require.Error(t, err)
	})

	t.Run("empty target", func(t *testing.T) {
		_, err := Default.WithDefaults(config.Build{
			Targets: []string{""},
		})
		require.ErrorContains(t, err, "invalid target")
	})
}

func TestBuild(t *testing.T) {
	testlib.CheckPath(t, "deno")
	folder := testlib.Mktmp(t)
	require.NoError(t, os.WriteFile("main.ts", []byte("console.log('fixture');\n"), 0o644))

	modTime := time.Now().AddDate(-1, 0, 0).Round(time.Second).UTC()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        "dist",
		ProjectName: "proj",
		Builds: []config.Build{
			{
				ID:           "default",
				Dir:          ".",
				ModTimestamp: fmt.Sprintf("%d", modTime.Unix()),
			},
		},
	})

	build, err := Default.WithDefaults(ctx.Config.Builds[0])
	require.NoError(t, err)

	options := api.Options{
		Name:   "proj",
		Path:   filepath.Join("dist", "proj-darwin-arm64", "proj"),
		Target: nil,
	}
	options.Target, err = Default.Parse("aarch64-apple-darwin")
	require.NoError(t, err)

	require.NoError(t, Default.Build(ctx, build, options))

	list := ctx.Artifacts
	require.NoError(t, list.Visit(func(a *artifact.Artifact) error {
		s, err := filepath.Rel(folder, a.Path)
		if err == nil {
			a.Path = s
		}
		return nil
	}))

	bins := list.List()
	require.Len(t, bins, 1)

	bin := bins[0]
	require.Equal(t, artifact.Artifact{
		Name:   "proj",
		Path:   filepath.ToSlash(options.Path),
		Goos:   "darwin",
		Goarch: "arm64",
		Target: "aarch64-apple-darwin",
		Type:   artifact.Binary,
		Extra: artifact.Extras{
			artifact.ExtraBinary:  "proj",
			artifact.ExtraBuilder: "deno",
			artifact.ExtraExt:     "",
			artifact.ExtraID:      "default",
			keyAbi:                "",
		},
	}, *bin)

	require.FileExists(t, bin.Path)
	fi, err := os.Stat(bin.Path)
	require.NoError(t, err)
	require.True(t, modTime.Equal(fi.ModTime()))
}

func TestIsValid(t *testing.T) {
	for _, target := range []string{
		"x86_64-pc-windows-msvc",
		"x86_64-apple-darwin",
		"aarch64-apple-darwin",
		"x86_64-unknown-linux-gnu",
		"aarch64-unknown-linux-gnu",
	} {
		t.Run(target, func(t *testing.T) {
			require.True(t, isValid(target))
		})
	}

	t.Run("invalid", func(t *testing.T) {
		require.False(t, isValid("foo-bar"))
	})
}

func TestBuildRecordsLinuxExecutable(t *testing.T) {
	folder := testlib.Mktmp(t)
	fixture := filepath.Join(t.TempDir(), "fixture")
	testlib.WriteDynamicELF(t, fixture, "amd64", "/lib64/ld-linux-x86-64.so.2")

	outPath := filepath.Join(folder, "dist", "proj_x86_64-unknown-linux-gnu", "proj")
	fakeDeno := testlib.WriteFakeCopyScript(t, "fake-deno", fixture, outPath, "")

	build, err := Default.WithDefaults(config.Build{
		ID:      "default",
		Tool:    fakeDeno,
		Targets: []string{"x86_64-unknown-linux-gnu"},
	})
	require.NoError(t, err)

	parsed, err := Default.Parse("x86_64-unknown-linux-gnu")
	require.NoError(t, err)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{Dist: "dist", ProjectName: "proj", Builds: []config.Build{build}})
	require.NoError(t, Default.Build(ctx, build, api.Options{
		Name:   "proj",
		Path:   outPath,
		Target: parsed,
	}))

	bins := ctx.Artifacts.List()
	require.Len(t, bins, 1)
	require.NotNil(t, bins[0].LinuxExecutable)
	require.Equal(t, artifact.LinuxRuntime{
		Executable:  true,
		GOARCH:      "amd64",
		Linkage:     artifact.LinuxLinkageDynamicGNU,
		Interpreter: "/lib64/ld-linux-x86-64.so.2",
	}, bins[0].LinuxExecutable.Producer)
	require.True(t, artifact.ExtraOr(*bins[0], artifact.ExtranDynLink, false))
}
