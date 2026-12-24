package poetry

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/builders/base"
	"github.com/goreleaser/goreleaser/v2/internal/gio"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	api "github.com/goreleaser/goreleaser/v2/pkg/build"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestDependencies(t *testing.T) {
	require.NotEmpty(t, Default.Dependencies())
}

func TestParse(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		got, err := Default.Parse(defaultTarget)
		require.NoError(t, err)
		require.IsType(t, Target{}, got)
	})
	t.Run("invalid", func(t *testing.T) {
		got, err := Default.Parse(defaultTarget)
		require.NoError(t, err)
		require.IsType(t, Target{}, got)
	})
}

func TestWithDefaults(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		build, err := Default.WithDefaults(config.Build{
			Dir: "./testdata",
			InternalDefaults: config.BuildInternalDefaults{
				Binary: true,
			},
		})
		require.NoError(t, err)
		require.Equal(t, config.Build{
			Tool:    "poetry",
			Command: "build",
			Dir:     "./testdata",
			Targets: []string{defaultTarget},
			InternalDefaults: config.BuildInternalDefaults{
				Binary: true,
			},
		}, build)
	})

	t.Run("user set binary", func(t *testing.T) {
		_, err := Default.WithDefaults(config.Build{
			Dir:    "./testdata",
			Binary: "a",
		})
		require.ErrorIs(t, err, errSetBinary)
	})

	t.Run("invalid target", func(t *testing.T) {
		_, err := Default.WithDefaults(config.Build{
			Dir:     "./testdata",
			Targets: []string{"a-b"},
		})
		require.ErrorIs(t, err, errTargets)
	})

	t.Run("invalid config option", func(t *testing.T) {
		_, err := Default.WithDefaults(config.Build{
			Dir:  "./testdata",
			Main: "something",
		})
		require.Error(t, err)
	})
}

func TestArtifactNames(t *testing.T) {
	options := api.Options{
		Path:   filepath.Join("dist", "my-pkg-all-all", "my-pkg"),
		Target: Target{},
	}
	build := config.Build{ID: "my-pkg"}

	testlib.RequireEqualArtifacts(t, []*artifact.Artifact{
		{
			Name:   "my_pkg-0.1.0-py3-none-any.whl",
			Path:   filepath.Join("dist", "my-pkg-all-all", "my_pkg-0.1.0-py3-none-any.whl"),
			Goos:   "all",
			Goarch: "all",
			Target: "none-any",
			Type:   artifact.PyWheel,
			Extra: artifact.Extras{
				artifact.ExtraBuilder: "poetry",
				artifact.ExtraExt:     ".whl",
				artifact.ExtraID:      "my-pkg",
			},
		},
		{
			Name:   "my_pkg-0.1.0.tar.gz",
			Path:   filepath.Join("dist", "my-pkg-all-all", "my_pkg-0.1.0.tar.gz"),
			Goos:   "all",
			Goarch: "all",
			Target: "none-any",
			Type:   artifact.PySdist,
			Extra: artifact.Extras{
				artifact.ExtraBuilder: "poetry",
				artifact.ExtraExt:     ".tar.gz",
				artifact.ExtraID:      "my-pkg",
			},
		},
	}, []*artifact.Artifact{
		wheel("my_pkg-0.1.0-py3-none-any.whl", build, options),
		sdist("my_pkg-0.1.0.tar.gz", build, options),
	})
}

func TestBuildLegacyPoetryProject(t *testing.T) {
	folder := testlib.Mktmp(t)
	createFakePoetry(t)

	modTime := time.Now().AddDate(-1, 0, 0).Round(time.Second).UTC()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        filepath.Join(folder, "dist"),
		ProjectName: "testdata",
		Builds: []config.Build{
			{
				ID:           "testdata-wheel",
				Dir:          poetryTestdataDir(t),
				ModTimestamp: fmt.Sprintf("%d", modTime.Unix()),
				Buildmode:    "wheel",
			},
			{
				ID:           "testdata-sdist",
				Dir:          poetryTestdataDir(t),
				ModTimestamp: fmt.Sprintf("%d", modTime.Unix()),
				Buildmode:    "sdist",
			},
		},
	})

	dir := filepath.Join(folder, "dist", "testdata-all-all", "testdata")
	require.NoError(t, os.MkdirAll(filepath.Dir(dir), 0o755)) // this happens on internal/pipe/build/ when in prod
	for _, build := range ctx.Config.Builds {
		build, err := Default.WithDefaults(build)
		require.NoError(t, err)
		opts := api.Options{
			Path:   dir,
			Target: Target{},
		}
		require.NoError(t, Default.Build(ctx, build, opts))
	}

	builds := ctx.Artifacts.List()
	require.Len(t, builds, 2)
	testlib.RequireEqualArtifacts(t, []*artifact.Artifact{
		{
			Name:   "testdata-0.1.0-py3-none-any.whl",
			Path:   filepath.ToSlash(filepath.Join("dist", "testdata-all-all", "testdata-0.1.0-py3-none-any.whl")),
			Goos:   "all",
			Goarch: "all",
			Target: "none-any",
			Type:   artifact.PyWheel,
			Extra: artifact.Extras{
				artifact.ExtraBuilder: "poetry",
				artifact.ExtraExt:     ".whl",
				artifact.ExtraID:      "testdata-wheel",
			},
		},
		{
			Name:   "testdata-0.1.0.tar.gz",
			Path:   filepath.ToSlash(filepath.Join("dist", "testdata-all-all", "testdata-0.1.0.tar.gz")),
			Goos:   "all",
			Goarch: "all",
			Target: "none-any",
			Type:   artifact.PySdist,
			Extra: artifact.Extras{
				artifact.ExtraBuilder: "poetry",
				artifact.ExtraExt:     ".tar.gz",
				artifact.ExtraID:      "testdata-sdist",
			},
		},
	}, builds)

	for _, art := range builds {
		_, err := art.Checksum("sha256")
		require.NoError(t, err)
		fi, err := os.Stat(art.Path)
		require.NoError(t, err)
		require.True(t, modTime.Equal(fi.ModTime()))
	}
}

func TestBuild(t *testing.T) {
	testlib.CheckPath(t, "poetry")

	folder := t.TempDir()
	require.NoError(t, gio.Copy("testdata/proj", filepath.Join(folder, "proj")))
	t.Chdir(filepath.Join(folder, "proj"))

	modTime := time.Now().AddDate(-1, 0, 0).Round(time.Second).UTC()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        filepath.Join(folder, "dist"),
		ProjectName: "proj",
		Builds: []config.Build{
			{
				ID:           "proj-wheel",
				ModTimestamp: fmt.Sprintf("%d", modTime.Unix()),
				Buildmode:    "wheel",
			},
			{
				ID:           "proj-sdist",
				ModTimestamp: fmt.Sprintf("%d", modTime.Unix()),
				Buildmode:    "sdist",
			},
		},
	})

	dir := filepath.Join("dist", "proj-all-all", "proj")
	require.NoError(t, os.MkdirAll(filepath.Dir(dir), 0o755)) // this happens on internal/pipe/build/ when in prod
	for _, build := range ctx.Config.Builds {
		build, err := Default.WithDefaults(build)
		require.NoError(t, err)
		opts := api.Options{
			Path:   dir,
			Target: Target{},
		}
		require.NoError(t, Default.Build(ctx, build, opts))
	}

	list := ctx.Artifacts
	require.NoError(t, list.Visit(func(a *artifact.Artifact) error {
		s, err := filepath.Rel(folder, a.Path)
		if err == nil {
			a.Path = s
		}
		return nil
	}))

	builds := list.List()
	require.Len(t, builds, 2)

	testlib.RequireEqualArtifacts(t, []*artifact.Artifact{
		{
			Name:   "proj-0.1.0-py3-none-any.whl",
			Path:   "dist/proj-all-all/proj-0.1.0-py3-none-any.whl",
			Goos:   "all",
			Goarch: "all",
			Target: "none-any",
			Type:   artifact.PyWheel,
			Extra: artifact.Extras{
				artifact.ExtraBuilder: "poetry",
				artifact.ExtraExt:     ".whl",
				artifact.ExtraID:      "proj-wheel",
			},
		},
		{
			Name:   "proj-0.1.0.tar.gz",
			Path:   "dist/proj-all-all/proj-0.1.0.tar.gz",
			Goos:   "all",
			Goarch: "all",
			Target: "none-any",
			Type:   artifact.PySdist,
			Extra: artifact.Extras{
				artifact.ExtraBuilder: "poetry",
				artifact.ExtraExt:     ".tar.gz",
				artifact.ExtraID:      "proj-sdist",
			},
		},
	}, builds)

	for _, art := range builds {
		require.FileExists(t, art.Path)
		fi, err := os.Stat(art.Path)
		require.NoError(t, err)
		require.True(t, modTime.Equal(fi.ModTime()))
	}
}

// Builds of the same project can share a directory with no_unique_dist_dir.
func TestBuildSharedDist(t *testing.T) {
	testlib.CheckPath(t, "poetry")

	testdata := filepath.Join(poetryTestdataDir(t), "proj")
	folder := testlib.Mktmp(t)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        filepath.Join(folder, "dist"),
		ProjectName: "proj",
	})
	require.NoError(t, os.Mkdir(ctx.Config.Dist, 0o755)) // this happens on internal/pipe/build/ when in prod

	for _, version := range []string{"1.0.0", "2.0.0-rc.1"} {
		dir := filepath.Join(folder, version)
		require.NoError(t, gio.Copy(testdata, dir))

		pyproj := filepath.Join(dir, "pyproject.toml")
		content, err := os.ReadFile(pyproj)
		require.NoError(t, err)
		content = bytes.Replace(content, []byte(`"0.1.0"`), []byte(`"`+version+`"`), 1)
		require.NoError(t, os.WriteFile(pyproj, content, 0o644))

		for _, mode := range []string{"wheel", "sdist"} {
			build, err := Default.WithDefaults(config.Build{
				ID:        version + "-" + mode,
				Dir:       dir,
				Buildmode: mode,
			})
			require.NoError(t, err)
			require.NoError(t, Default.Build(ctx, build, api.Options{
				Path:   filepath.Join(ctx.Config.Dist, "proj"),
				Target: Target{},
			}))
		}
	}

	got := map[string]string{}
	for _, art := range ctx.Artifacts.List() {
		require.FileExists(t, art.Path)
		got[art.ID()] = art.Name
	}
	require.Equal(t, map[string]string{
		"1.0.0-wheel":      "proj-1.0.0-py3-none-any.whl",
		"1.0.0-sdist":      "proj-1.0.0.tar.gz",
		"2.0.0-rc.1-wheel": "proj-2.0.0rc1-py3-none-any.whl",
		"2.0.0-rc.1-sdist": "proj-2.0.0rc1.tar.gz",
	}, got)

	leftovers, err := filepath.Glob(filepath.Join(ctx.Config.Dist, "poetry-*"))
	require.NoError(t, err)
	require.Empty(t, leftovers)
}

func createFakePoetry(tb testing.TB) {
	tb.Helper()

	createFakeExecutable(
		tb,
		"poetry",
		`#!/bin/sh
output=""
format=""
while [ "$#" -gt 0 ]; do
	case "$1" in
		--output)
			shift
			output="$1"
			;;
		--format)
			shift
			format="$1"
			;;
	esac
	shift
done
mkdir -p "$output"
case "$format" in
	wheel)
		printf fake > "$output/testdata-0.1.0-py3-none-any.whl"
		;;
	sdist)
		printf fake > "$output/testdata-0.1.0.tar.gz"
		;;
esac
`,
		`@echo off
set output=
set format=
:parse
if "%1"=="" goto done
if "%1"=="--output" (
	set "output=%~2"
	shift
	shift
	goto parse
) else if "%1"=="--format" (
	set "format=%~2"
	shift
	shift
	goto parse
)
shift
goto parse
:done
if not exist "%output%" mkdir "%output%"
if "%format%"=="wheel" (
	echo fake>"%output%\testdata-0.1.0-py3-none-any.whl"
) else if "%format%"=="sdist" (
	echo fake>"%output%\testdata-0.1.0.tar.gz"
)
`,
	)
}

func poetryTestdataDir(tb testing.TB) string {
	tb.Helper()
	_, file, _, ok := runtime.Caller(0)
	require.True(tb, ok)
	return filepath.Join(filepath.Dir(file), "testdata")
}

func createFakeExecutable(tb testing.TB, name, unix, windows string) {
	tb.Helper()

	dir := tb.TempDir()
	if runtime.GOOS == "windows" {
		name += ".bat"
		unix = windows
	}
	require.NoError(tb, os.WriteFile(filepath.Join(dir, name), []byte(unix), 0o755))
	tb.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// --clean is about the final directory, unless other builds might share it.
func TestBuildClean(t *testing.T) {
	testlib.CheckPath(t, "poetry")

	testdata := filepath.Join(poetryTestdataDir(t), "proj")
	for name, tc := range map[string]struct {
		noUniqueDistDir string
		wantStale       bool
	}{
		"own dir":    {noUniqueDistDir: "false"},
		"shared dir": {noUniqueDistDir: "true", wantStale: true},
	} {
		t.Run(name, func(t *testing.T) {
			folder := testlib.Mktmp(t)
			require.NoError(t, gio.Copy(testdata, folder))

			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist:        filepath.Join(folder, "dist"),
				ProjectName: "proj",
			})
			build, err := Default.WithDefaults(config.Build{
				ID:               "proj",
				Binary:           "proj",
				InternalDefaults: config.BuildInternalDefaults{Binary: true},
				BuildDetails:     config.BuildDetails{Flags: []string{"--clean"}},
				NoUniqueDistDir:  tc.noUniqueDistDir,
			})
			require.NoError(t, err)
			opts, err := base.OptionsForTarget(ctx, build, Target{}, "")
			require.NoError(t, err)

			// this happens on internal/pipe/build/ and in a pre hook when in prod
			root := filepath.Dir(opts.Path)
			require.NoError(t, os.MkdirAll(root, 0o755))
			stale := filepath.Join(root, "stale.whl")
			require.NoError(t, os.WriteFile(stale, []byte("old"), 0o644))

			require.NoError(t, Default.Build(ctx, build, *opts))

			require.FileExists(t, filepath.Join(root, "proj-0.1.0-py3-none-any.whl"))
			if tc.wantStale {
				require.FileExists(t, stale)
			} else {
				require.NoFileExists(t, stale)
			}
		})
	}
}
