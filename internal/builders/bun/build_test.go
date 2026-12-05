package bun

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

func TestAllowConcurrentBuilds(t *testing.T) {
	require.False(t, Default.AllowConcurrentBuilds())
}

func TestArchTemplateField(t *testing.T) {
	// the .Arch template field must expose the Go arch (amd64), like the
	// other builders do, and not bun's own name for it (x64). It's what gets
	// templated into binary names and build hooks before the artifact exists.
	for target, want := range map[string]string{
		"linux-x64-modern":      "amd64",
		"bun-windows-x64":       "amd64",
		"darwin-arm64":          "arm64",
		"bun-linux-arm64-musl":  "arm64",
		"linux-x64-musl-modern": "amd64",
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
		"linux-x64-modern": {
			Target: "bun-linux-x64-modern",
			Os:     "linux",
			Arch:   "amd64",
			Type:   "modern",
		},
		"darwin-arm64": {
			Target: "bun-darwin-arm64",
			Os:     "darwin",
			Arch:   "arm64",
		},
		"bun-linux-arm64": {
			Target: "bun-linux-arm64",
			Os:     "linux",
			Arch:   "arm64",
		},
		"bun-linux-arm64-musl": {
			Target: "bun-linux-arm64-musl",
			Os:     "linux",
			Arch:   "arm64",
			Abi:    "musl",
		},
		"linux-arm64-musl": {
			Target: "bun-linux-arm64-musl",
			Os:     "linux",
			Arch:   "arm64",
			Abi:    "musl",
		},
		"bun-linux-x64-musl-modern": {
			Target: "bun-linux-x64-musl-modern",
			Os:     "linux",
			Arch:   "amd64",
			Abi:    "musl",
			Type:   "modern",
		},
		"linux-x64-musl-modern": {
			Target: "bun-linux-x64-musl-modern",
			Os:     "linux",
			Arch:   "amd64",
			Abi:    "musl",
			Type:   "modern",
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
	t.Run("invalid with prefix", func(t *testing.T) {
		_, err := Default.Parse("bun-x")
		require.Error(t, err)
		require.Contains(t, err.Error(), "bun-x")
	})
}

func TestWithDefaults(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		build, err := Default.WithDefaults(config.Build{})
		require.NoError(t, err)
		require.Equal(t, config.Build{
			Tool:    "bun",
			Command: "build",
			Dir:     ".",
			Main:    ".",
			Targets: defaultTargets(),
			Flags:   []string{"--compile"},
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
	testlib.CheckPath(t, "bun")
	folder := testlib.Mktmp(t)
	require.NoError(t, os.WriteFile("package.json", []byte(`{"name":"proj","module":"index.ts","type":"module"}`), 0o644))
	require.NoError(t, os.WriteFile("index.ts", []byte("console.log('fixture');\n"), 0o644))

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
	options.Target, err = Default.Parse("darwin-arm64")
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
		Target: "bun-darwin-arm64",
		Type:   artifact.Binary,
		Extra: artifact.Extras{
			artifact.ExtraBinary:  "proj",
			artifact.ExtraBuilder: "bun",
			artifact.ExtraExt:     "",
			artifact.ExtraID:      "default",
		},
	}, *bin)

	require.FileExists(t, bin.Path)
	fi, err := os.Stat(bin.Path)
	require.NoError(t, err)
	require.True(t, modTime.Equal(fi.ModTime()))
}

func TestIsValid(t *testing.T) {
	for _, target := range []string{
		"darwin-arm64",
		"darwin-x64",
		"linux-arm64",
		"linux-arm64-musl",
		"linux-x64-modern",
		"linux-x64-musl",
		"linux-x64-musl-baseline",
		"linux-x64-musl-modern",
		"windows-x64-modern",
	} {
		t.Run(target, func(t *testing.T) {
			require.True(t, isValid(target))
		})
		t.Run(target, func(t *testing.T) {
			require.True(t, isValid("bun-"+target))
		})
	}

	t.Run("invalid", func(t *testing.T) {
		require.False(t, isValid("bun-foo-bar"))
	})
}

func TestBuildRecordsLinuxExecutable(t *testing.T) {
	cases := []struct {
		name    string
		target  string
		prepare func(tb testing.TB, path string)
		want    artifact.LinuxRuntime
		dynLink bool
	}{
		{
			name:   "GNU ELF",
			target: "bun-linux-x64",
			prepare: func(tb testing.TB, p string) {
				tb.Helper()
				testlib.WriteDynamicELF(tb, p, "amd64", "/lib64/ld-linux-x86-64.so.2")
			},
			want: artifact.LinuxRuntime{
				Executable:  true,
				GOARCH:      "amd64",
				Linkage:     artifact.LinuxLinkageDynamicGNU,
				Interpreter: "/lib64/ld-linux-x86-64.so.2",
			},
			dynLink: true,
		},
		{
			name:   "musl dynamic ELF",
			target: "bun-linux-arm64-musl",
			prepare: func(tb testing.TB, p string) {
				tb.Helper()
				testlib.WriteDynamicELF(tb, p, "arm64", "/lib/ld-musl-aarch64.so.1")
			},
			want: artifact.LinuxRuntime{
				Executable:  true,
				GOARCH:      "arm64",
				Linkage:     artifact.LinuxLinkageDynamicMusl,
				Interpreter: "/lib/ld-musl-aarch64.so.1",
			},
			dynLink: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			folder := testlib.Mktmp(t)
			fixture := filepath.Join(t.TempDir(), "fixture")
			tc.prepare(t, fixture)

			outPath := filepath.Join(folder, "dist", "proj_"+tc.target, "proj")
			fakeBun := testlib.WriteFakeCopyScript(t, "fake-bun", fixture, outPath, "")

			build, err := Default.WithDefaults(config.Build{
				ID:      "default",
				Tool:    fakeBun,
				Targets: []string{tc.target},
			})
			require.NoError(t, err)

			parsed, err := Default.Parse(tc.target)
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
			require.Equal(t, tc.want, bins[0].LinuxExecutable.Producer)
			require.Equal(t, tc.dynLink, artifact.ExtraOr(*bins[0], artifact.ExtranDynLink, false))
		})
	}
}
