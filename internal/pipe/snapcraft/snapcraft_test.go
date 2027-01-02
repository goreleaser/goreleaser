package snapcraft

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/gio"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/internal/yaml"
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

func TestRunPipeMissingInfo(t *testing.T) {
	for eerr, snap := range map[error]config.Snapcraft{
		ErrNoSummary: {
			Description: "dummy desc",
		},
		ErrNoDescription: {
			Summary: "dummy summary",
		},
		pipe.Skip("no summary nor description were provided"): {},
	} {
		t.Run(fmt.Sprintf("testing if %v happens", eerr), func(t *testing.T) {
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Snapcrafts: []config.Snapcraft{
					snap,
				},
			})

			require.Equal(t, eerr, Pipe{}.Run(ctx))
		})
	}
}

func TestRunPipeSomeDisabled(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")
	fakeSnapcraft(t)
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		Snapcrafts: []config.Snapcraft{
			{
				NameTemplate:     "disabled_{{.Arch}}",
				Summary:          "test summary",
				Description:      "test description",
				Publish:          true,
				IDs:              []string{"disabled"},
				ChannelTemplates: []string{"stable"},
				Disable:          "true",
			},
			{
				NameTemplate:     "enabled_{{.Arch}}",
				Summary:          "test summary",
				Description:      "test description",
				Publish:          true,
				IDs:              []string{"enabled"},
				ChannelTemplates: []string{"stable"},
			},
		},
	}, testctx.WithCurrentTag("v1.2.3"), testctx.WithVersion("1.2.3"))

	addBinaries(t, ctx, "enabled", dist)
	testlib.AssertSkipped(t, Pipe{}.Run(ctx))
	list := ctx.Artifacts.Filter(artifact.And(
		artifact.ByType(artifact.PublishableSnapcraft),
		artifact.ByGoarch("amd64"),
	)).List()
	require.Len(t, list, 1)
	require.Equal(t, "enabled_amd64.snap", list[0].Name)
}

func TestRunPipe(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")
	if os.Getenv("SKIP_SNAP") == "true" {
		t.Skip("SKIP_SNAP=true")
	}
	testlib.CheckPath(t, "snapcraft")
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		Snapcrafts: []config.Snapcraft{
			{
				NameTemplate:     "foo_{{.Arch}}",
				Summary:          "test summary {{.ProjectName}}",
				Description:      "test description {{.ProjectName}}",
				Publish:          true,
				IDs:              []string{"foo"},
				ChannelTemplates: []string{"stable"},
			},
			{
				NameTemplate:     "foo_and_bar_{{.Arch}}",
				Summary:          "test summary",
				Description:      "test description",
				Publish:          true,
				IDs:              []string{"foo", "bar"},
				ChannelTemplates: []string{"stable"},
			},
			{
				NameTemplate:     "bar_{{.Arch}}",
				Summary:          "test summary",
				Description:      "test description",
				Publish:          true,
				IDs:              []string{"bar"},
				ChannelTemplates: []string{"stable"},
			},
			{
				NameTemplate:     "bar_{{.Arch}}",
				Summary:          "test summary",
				Description:      "test description",
				Publish:          true,
				IDs:              []string{"bar"},
				ChannelTemplates: []string{"stable"},
				Disable:          "{{.Env.SKIP}}",
			},
		},
	}, testctx.WithCurrentTag("v1.2.3"), testctx.WithVersion("1.2.3"), testctx.WithEnv(map[string]string{"SKIP": "true"}))

	addBinaries(t, ctx, "foo", filepath.Join(dist, "foo"))
	addBinaries(t, ctx, "bar", filepath.Join(dist, "bar"))
	testlib.AssertSkipped(t, Pipe{}.Run(ctx))
	list := ctx.Artifacts.Filter(artifact.ByType(artifact.PublishableSnapcraft)).List()
	require.Len(t, list, 9)
}

func TestBadTemplate(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")
	// fails before packing.
	fakeSnapcraft(t)
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		Snapcrafts: []config.Snapcraft{
			{
				NameTemplate:     "foo_{{.Arch}}",
				Publish:          true,
				Builds:           []string{"foo"},
				ChannelTemplates: []string{"stable"},
			},
		},
	}, testctx.WithCurrentTag("v1.2.3"), testctx.WithVersion("1.2.3"))

	addBinaries(t, ctx, "foo", filepath.Join(dist, "foo"))

	t.Run("description", func(t *testing.T) {
		ctx.Config.Snapcrafts[0].Description = "{{.Bad}}"
		ctx.Config.Snapcrafts[0].Summary = "summary"
		require.Error(t, Pipe{}.Run(ctx))
	})

	t.Run("summary", func(t *testing.T) {
		ctx.Config.Snapcrafts[0].Description = "description"
		ctx.Config.Snapcrafts[0].Summary = "{{.Bad}}"
		require.Error(t, Pipe{}.Run(ctx))
	})
}

func TestRunPipeInvalidNameTemplate(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")
	// fails before packing.
	fakeSnapcraft(t)
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foo",
		Dist:        dist,
		Snapcrafts: []config.Snapcraft{
			{
				NameTemplate:     "foo_{{.Arch}",
				Summary:          "test summary",
				Description:      "test description",
				Builds:           []string{"foo"},
				ChannelTemplates: []string{"stable"},
			},
		},
	}, testctx.WithCurrentTag("v1.2.3"), testctx.WithVersion("1.2.3"))

	addBinaries(t, ctx, "foo", dist)
	testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
}

func TestRunPipeWithName(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")
	// metadata-only, see TestRunPipeMetadata.
	fakeSnapcraft(t)
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "testprojectname",
		Dist:        dist,
		Snapcrafts: []config.Snapcraft{
			{
				NameTemplate:     "foo_{{.Arch}}",
				Name:             "testsnapname",
				Base:             "core18",
				License:          "MIT",
				Summary:          "test summary",
				Description:      "test description",
				Builds:           []string{"foo"},
				ChannelTemplates: []string{"stable"},
			},
		},
	}, testctx.WithCurrentTag("v1.2.3"), testctx.WithVersion("1.2.3"))

	addBinaries(t, ctx, "foo", dist)
	require.NoError(t, Pipe{}.Run(ctx))
	yamlFile, err := os.ReadFile(filepath.Join(dist, "foo_amd64", "prime", "meta", "snap.yaml"))
	require.NoError(t, err)
	var metadata Metadata
	err = yaml.Unmarshal(yamlFile, &metadata)
	require.NoError(t, err)
	require.Equal(t, "testsnapname", metadata.Name)
	require.Equal(t, "core18", metadata.Base)
	require.Equal(t, "MIT", metadata.License)
	require.Equal(t, "foo", metadata.Apps["testsnapname"].Command)
}

func TestRunPipeMetadata(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")
	// only the metadata goreleaser generates is asserted here, and the pipe
	// does not check the packed file, so a real snapcraft is not needed.
	fakeSnapcraft(t)
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "testprojectname",
		Dist:        dist,
		Snapcrafts: []config.Snapcraft{
			{
				Name:         "testprojectname",
				NameTemplate: "foo_{{.Arch}}",
				Summary:      "test summary",
				Description:  "test description",
				Layout: map[string]config.SnapcraftLayoutMetadata{
					"/etc/testprojectname": {Bind: "$SNAP_DATA/etc"},
				},
				Apps: map[string]config.SnapcraftAppMetadata{
					"before-foo": {
						Before:  []string{"foo"},
						Command: "foo",
						Daemon:  "notify",
					},
					"after-foo": {
						After:   []string{"foo"},
						Command: "foo",
						Daemon:  "notify",
					},
					"foo": {
						Args:         "--foo --bar",
						Adapter:      "foo_adapter",
						Aliases:      []string{"dummy_alias"},
						Autostart:    "foobar.desktop",
						BusName:      "foo_busname",
						CommandChain: []string{"foo_cmd_chain"},
						CommonID:     "foo_common_id",
						Completer:    "",
						Daemon:       "simple",
						Desktop:      "foo_desktop",
						Environment: map[string]any{
							"foo": "bar",
						},
						Extensions:  []string{"foo_extension"},
						InstallMode: "disable",
						Passthrough: map[string]any{
							"planet": "saturn",
						},
						Plugs:            []string{"home", "network", "network-bind", "personal-files"},
						PostStopCommand:  "foo",
						RefreshMode:      "endure",
						ReloadCommand:    "foo",
						RestartCondition: "always",
						RestartDelay:     "42ms",
						Slots:            []string{"foo_slot"},
						Sockets: map[string]any{
							"sock": map[string]any{
								"listen-stream": "$SNAP_COMMON/socket",
								"socket-group":  "socket-group",
								"socket-mode":   0o640,
							},
						},
						StartTimeout:    "43ms",
						StopCommand:     "foo",
						StopMode:        "sigterm",
						StopTimeout:     "44ms",
						Timer:           "00:00-24:00/24",
						WatchdogTimeout: "45ms",
					},
				},
				Plugs: map[string]any{
					"personal-files": map[string]any{
						"read": []string{"$HOME/test"},
					},
				},
				Builds:           []string{"foo"},
				ChannelTemplates: []string{"stable"},
			},
		},
	}, testctx.WithCurrentTag("v1.2.3"), testctx.WithVersion("1.2.3"))

	addBinaries(t, ctx, "foo", dist)
	require.NoError(t, Pipe{}.Run(ctx))
	yamlFile, err := os.ReadFile(filepath.Join(dist, "foo_amd64", "prime", "meta", "snap.yaml"))
	require.NoError(t, err)
	var metadata Metadata
	err = yaml.Unmarshal(yamlFile, &metadata)
	require.NoError(t, err)
	require.Equal(t, map[string]AppMetadata{
		"before-foo": {
			Before:  []string{"foo"},
			Command: "foo",
			Daemon:  "notify",
		},
		"after-foo": {
			After:   []string{"foo"},
			Command: "foo",
			Daemon:  "notify",
		},
		"foo": {
			Adapter:      "foo_adapter",
			Aliases:      []string{"dummy_alias"},
			Autostart:    "foobar.desktop",
			BusName:      "foo_busname",
			Command:      "foo --foo --bar",
			CommandChain: []string{"foo_cmd_chain"},
			CommonID:     "foo_common_id",
			Completer:    "",
			Daemon:       "simple",
			Desktop:      "foo_desktop",
			Environment: map[string]any{
				"foo": "bar",
			},
			Extensions:  []string{"foo_extension"},
			InstallMode: "disable",
			Passthrough: map[string]any{
				"planet": "saturn",
			},
			Plugs:            []string{"home", "network", "network-bind", "personal-files"},
			PostStopCommand:  "foo",
			RefreshMode:      "endure",
			ReloadCommand:    "foo",
			RestartCondition: "always",
			RestartDelay:     "42ms",
			Slots:            []string{"foo_slot"},
			Sockets: map[string]any{
				"sock": map[string]any{
					"listen-stream": "$SNAP_COMMON/socket",
					"socket-group":  "socket-group",
					"socket-mode":   0o640,
				},
			},
			StartTimeout:    "43ms",
			StopCommand:     "foo",
			StopMode:        "sigterm",
			StopTimeout:     "44ms",
			Timer:           "00:00-24:00/24",
			WatchdogTimeout: "45ms",
		},
	}, metadata.Apps)
	require.Equal(t, map[string]any{"read": []any{"$HOME/test"}}, metadata.Plugs["personal-files"])
	require.Equal(t, "$SNAP_DATA/etc", metadata.Layout["/etc/testprojectname"].Bind)
}

func TestRunPipeMetadataWithoutApps(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")
	fakeSnapcraft(t)
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "testprojectname",
		Dist:        dist,
		Snapcrafts: []config.Snapcraft{
			{
				NameTemplate: "foo_{{.Arch}}",
				Summary:      "test summary",
				Description:  "test description",
				Assumes:      []string{"snapd2.38"},
				Hooks: map[string]any{
					"install": []string{"network"},
				},
				Plugs: map[string]any{
					"personal-files": map[string]any{
						"read": []string{"$HOME/test"},
					},
				},
				IDs:              []string{"foo"},
				ChannelTemplates: []string{"stable"},
			},
		},
	}, testctx.WithCurrentTag("v1.2.3"), testctx.WithVersion("1.2.3"))

	addBinaries(t, ctx, "foo", dist)
	require.NoError(t, Pipe{}.Run(ctx))
	yamlFile, err := os.ReadFile(filepath.Join(dist, "foo_amd64", "prime", "meta", "snap.yaml"))
	require.NoError(t, err)
	var metadata Metadata
	err = yaml.Unmarshal(yamlFile, &metadata)
	require.NoError(t, err)
	require.Equal(t, []string{"snapd2.38"}, metadata.Assumes)
	require.Equal(t, map[string]any{"install": []any{"network"}}, metadata.Hooks)
	require.Equal(t, map[string]any{"read": []any{"$HOME/test"}}, metadata.Plugs["personal-files"])
}

// fakeSnapcraft puts a no-op `snapcraft` executable in the PATH, so tests that
// only care about the generated metadata don't need a real snapcraft install.
func fakeSnapcraft(tb testing.TB) {
	tb.Helper()
	dir := tb.TempDir()
	require.NoError(tb, os.WriteFile(
		filepath.Join(dir, "snapcraft"),
		[]byte("#!/bin/sh\nexit 0\n"),
		0o755,
	))
	tb.Setenv("PATH", dir)
}

func TestRunPipeRiscv64Variants(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")

	type bin struct{ goarch, amd64, riscv64 string }
	for name, tt := range map[string]struct {
		bins []bin
		want []string
	}{
		"several riscv64 variants": {
			bins: []bin{
				{goarch: "riscv64", riscv64: "rva20u64"},
				{goarch: "riscv64", riscv64: "rva22u64"},
				{goarch: "riscv64", riscv64: "rva23u64"},
			},
			want: []string{
				"proj_1.2.3_linux_riscv64rva20u64.snap",
				"proj_1.2.3_linux_riscv64rva22u64.snap",
				"proj_1.2.3_linux_riscv64rva23u64.snap",
			},
		},
		"single riscv64 variant": {
			bins: []bin{{goarch: "riscv64", riscv64: "rva22u64"}},
			want: []string{"proj_1.2.3_linux_riscv64rva22u64.snap"},
		},
		"single riscv64 variant next to variant-aware amd64": {
			bins: []bin{
				{goarch: "amd64", amd64: "v1"},
				{goarch: "amd64", amd64: "v3"},
				{goarch: "riscv64", riscv64: "rva22u64"},
			},
			want: []string{
				"proj_1.2.3_linux_amd64.snap",
				"proj_1.2.3_linux_amd64v3.snap",
				"proj_1.2.3_linux_riscv64rva22u64.snap",
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			fakeSnapcraft(t)
			dist := filepath.Join(t.TempDir(), "dist")
			require.NoError(t, os.Mkdir(dist, 0o755))
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				ProjectName: "proj",
				Dist:        dist,
				Snapcrafts: []config.Snapcraft{
					{
						Summary:     "test summary",
						Description: "test description",
						Publish:     true,
					},
				},
			}, testctx.WithCurrentTag("v1.2.3"), testctx.WithVersion("1.2.3"))
			require.NoError(t, Pipe{}.Default(ctx))

			for _, b := range tt.bins {
				binPath := filepath.Join(dist, "bin_"+b.goarch+b.amd64+b.riscv64, "proj")
				require.NoError(t, os.MkdirAll(filepath.Dir(binPath), 0o755))
				require.NoError(t, os.WriteFile(binPath, nil, 0o755))
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:      "proj",
					Path:      binPath,
					Goos:      "linux",
					Goarch:    b.goarch,
					Goamd64:   b.amd64,
					Goriscv64: b.riscv64,
					Type:      artifact.Binary,
					Extra:     map[string]any{artifact.ExtraID: "proj"},
				})
			}

			require.NoError(t, Pipe{}.Run(ctx))

			var got []string
			for _, snap := range ctx.Artifacts.Filter(
				artifact.ByType(artifact.PublishableSnapcraft),
			).List() {
				got = append(got, snap.Name)
				require.Equal(t, filepath.Join(dist, snap.Name), snap.Path)

				folder := strings.TrimSuffix(snap.Name, ".snap")
				yamlFile, err := os.ReadFile(filepath.Join(dist, folder, "prime", "meta", "snap.yaml"))
				require.NoError(t, err)
				var metadata Metadata
				require.NoError(t, yaml.Unmarshal(yamlFile, &metadata))
				if snap.Goarch == "riscv64" {
					require.Equal(t, []string{"riscv64"}, metadata.Architectures)
				}
			}
			require.ElementsMatch(t, tt.want, got)
		})
	}
}

func TestNoSnapcraftInPath(t *testing.T) {
	t.Setenv("PATH", "")
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Snapcrafts: []config.Snapcraft{
			{
				Summary:     "dummy",
				Description: "dummy",
			},
		},
	})

	require.EqualError(t, Pipe{}.Run(ctx), ErrNoSnapcraft.Error())
}

func TestRunNoArguments(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")
	// only the metadata goreleaser generates is asserted here, and the pipe
	// does not check the packed file, so a real snapcraft is not needed.
	fakeSnapcraft(t)
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "testprojectname",
		Dist:        dist,
		Snapcrafts: []config.Snapcraft{
			{
				NameTemplate: "foo_{{.Arch}}",
				Summary:      "test summary",
				Description:  "test description",
				Apps: map[string]config.SnapcraftAppMetadata{
					"foo": {
						Daemon: "simple",
						Args:   "",
					},
				},
				Builds:           []string{"foo"},
				ChannelTemplates: []string{"stable"},
			},
		},
	}, testctx.WithCurrentTag("v1.2.3"), testctx.WithVersion("1.2.3"))

	addBinaries(t, ctx, "foo", dist)
	require.NoError(t, Pipe{}.Run(ctx))
	yamlFile, err := os.ReadFile(filepath.Join(dist, "foo_amd64", "prime", "meta", "snap.yaml"))
	require.NoError(t, err)
	var metadata Metadata
	err = yaml.Unmarshal(yamlFile, &metadata)
	require.NoError(t, err)
	require.Equal(t, "foo", metadata.Apps["foo"].Command)
}

func TestCompleter(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")
	// only the metadata goreleaser generates is asserted here, and the pipe
	// does not check the packed file, so a real snapcraft is not needed.
	fakeSnapcraft(t)
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "testprojectname",
		Dist:        dist,
		Snapcrafts: []config.Snapcraft{
			{
				NameTemplate: "foo_{{.Arch}}",
				Summary:      "test summary",
				Description:  "test description",
				Apps: map[string]config.SnapcraftAppMetadata{
					"foo": {
						Daemon:    "simple",
						Args:      "",
						Completer: "testdata/foo-completer.bash",
					},
				},
				Builds:           []string{"foo", "bar"},
				ChannelTemplates: []string{"stable"},
			},
		},
	}, testctx.WithCurrentTag("v1.2.3"), testctx.WithVersion("1.2.3"))

	addBinaries(t, ctx, "foo", dist)
	addBinaries(t, ctx, "bar", dist)
	require.NoError(t, Pipe{}.Run(ctx))
	yamlFile, err := os.ReadFile(filepath.Join(dist, "foo_amd64", "prime", "meta", "snap.yaml"))
	require.NoError(t, err)
	var metadata Metadata
	err = yaml.Unmarshal(yamlFile, &metadata)
	require.NoError(t, err)
	require.Equal(t, "foo", metadata.Apps["foo"].Command)
	require.Equal(t, "testdata/foo-completer.bash", metadata.Apps["foo"].Completer)
}

func TestCommand(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")
	// only the metadata goreleaser generates is asserted here, and the pipe
	// does not check the packed file, so a real snapcraft is not needed.
	fakeSnapcraft(t)
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "testprojectname",
		Dist:        dist,
		Snapcrafts: []config.Snapcraft{
			{
				NameTemplate: "foo_{{.Arch}}",
				Summary:      "test summary",
				Description:  "test description",
				Apps: map[string]config.SnapcraftAppMetadata{
					"foo": {
						Daemon:  "simple",
						Args:    "--bar custom command",
						Command: "foo",
					},
				},
				Builds:           []string{"foo"},
				ChannelTemplates: []string{"stable"},
			},
		},
	}, testctx.WithCurrentTag("v1.2.3"), testctx.WithVersion("1.2.3"))

	addBinaries(t, ctx, "foo", dist)
	require.NoError(t, Pipe{}.Run(ctx))
	yamlFile, err := os.ReadFile(filepath.Join(dist, "foo_amd64", "prime", "meta", "snap.yaml"))
	require.NoError(t, err)
	var metadata Metadata
	err = yaml.Unmarshal(yamlFile, &metadata)
	require.NoError(t, err)
	require.Equal(t, "foo --bar custom command", metadata.Apps["foo"].Command)
}

func TestExtraFile(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")
	// only the prime/ contents goreleaser writes are asserted.
	fakeSnapcraft(t)
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "testprojectname",
		Dist:        dist,
		Snapcrafts: []config.Snapcraft{
			{
				NameTemplate: "foo_{{.Arch}}",
				Summary:      "test summary",
				Description:  "test description",
				Files: []config.SnapcraftExtraFiles{
					{
						Source:      "testdata/extra-file.txt",
						Destination: "a/b/c/extra-file.txt",
						Mode:        0o755,
					},
					{
						Source: "testdata/extra-file-2.txt",
					},
				},
				Builds:           []string{"foo"},
				ChannelTemplates: []string{"stable"},
			},
		},
	}, testctx.WithCurrentTag("v1.2.3"), testctx.WithVersion("1.2.3"))

	addBinaries(t, ctx, "foo", dist)
	require.NoError(t, Pipe{}.Run(ctx))

	apath := filepath.Join(dist, "foo_amd64", "prime", "a", "b", "c", "extra-file.txt")
	bpath := filepath.Join(dist, "foo_amd64", "prime", "testdata", "extra-file-2.txt")
	requireEqualFileContents(t, "testdata/extra-file.txt", apath)
	requireEqualFileContents(t, "testdata/extra-file-2.txt", bpath)
}

func TestDefault(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Snapcrafts: []config.Snapcraft{{
			Description: "hi",
			Summary:     "hi",
			Builds:      []string{"a"},
		}},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, defaultNameTemplate, ctx.Config.Snapcrafts[0].NameTemplate)
	require.Equal(t, []string{"edge", "beta", "candidate", "stable"}, ctx.Config.Snapcrafts[0].ChannelTemplates)
	require.Equal(t, "stable", ctx.Config.Snapcrafts[0].Grade)
	require.Equal(t, "strict", ctx.Config.Snapcrafts[0].Confinement)
	require.Equal(t, []string{"a"}, ctx.Config.Snapcrafts[0].IDs)
	require.True(t, ctx.Deprecated)
}

func TestDefaultNoDescription(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Builds: []config.Build{{ID: "foo"}},
		Snapcrafts: []config.Snapcraft{{
			Summary: "hi",
		}},
	})

	require.Error(t, Pipe{}.Default(ctx))
}

func TestDefaultNoSummary(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Builds: []config.Build{{ID: "foo"}},
		Snapcrafts: []config.Snapcraft{{
			Description: "hi",
		}},
	})

	require.Error(t, Pipe{}.Default(ctx))
}

func TestDefaultGradeTmpl(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Env: []string{"Grade=devel"},
		Snapcrafts: []config.Snapcraft{
			{
				Grade:       "{{.Env.Grade}}",
				Description: "hi",
				Summary:     "hi",
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, defaultNameTemplate, ctx.Config.Snapcrafts[0].NameTemplate)
	require.Equal(t, []string{"edge", "beta"}, ctx.Config.Snapcrafts[0].ChannelTemplates)
	require.Equal(t, "devel", ctx.Config.Snapcrafts[0].Grade)
}

func TestDefaultGradeTmplError(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Builds:     []config.Build{{ID: "foo"}},
		Snapcrafts: []config.Snapcraft{{Grade: "{{.Env.Grade}}"}},
	})

	testlib.RequireTemplateError(t, Pipe{}.Default(ctx))
}

func TestPublish(t *testing.T) {
	// Exercise command-error wrapping without starting the real Snapcraft CLI.
	t.Setenv("PATH", "")
	ctx := testctx.Wrap(t.Context())
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "mybin",
		Path:   "nope.snap",
		Goarch: "amd64",
		Goos:   "linux",
		Type:   artifact.PublishableSnapcraft,
		Extra: map[string]any{
			releasesExtra: []string{"stable", "candidate"},
		},
	})
	err := Pipe{}.Publish(ctx)
	require.ErrorContains(t, err, "failed to push nope.snap package")
}

func TestDefaultSet(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Snapcrafts: []config.Snapcraft{
			{
				ID:           "devel",
				NameTemplate: "foo",
				Grade:        "devel",
				Description:  "hi",
				Summary:      "hi",
			},
			{
				ID:           "stable",
				NameTemplate: "bar",
				Grade:        "stable",
				Description:  "hi",
				Summary:      "hi",
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, "foo", ctx.Config.Snapcrafts[0].NameTemplate)
	require.Equal(t, []string{"edge", "beta"}, ctx.Config.Snapcrafts[0].ChannelTemplates)
	require.Equal(t, []string{"edge", "beta", "candidate", "stable"}, ctx.Config.Snapcrafts[1].ChannelTemplates)
}

func TestIsRetriableSnapPush(t *testing.T) {
	t.Parallel()
	for _, code := range []int{500, 502, 503, 504} {
		require.True(t, isRetriableSnapPush(fmt.Errorf("some error [%d] something", code)))
	}
	require.False(t, isRetriableSnapPush(fmt.Errorf("some other error")))
	require.False(t, isRetriableSnapPush(fmt.Errorf("[404] not found")))
}

func Test_processChannelsTemplates(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Builds: []config.Build{
				{
					ID: "default",
				},
			},
			Snapcrafts: []config.Snapcraft{
				{
					Name:        "mybin",
					Description: "hi",
					Summary:     "hi",
					ChannelTemplates: []string{
						"{{.Major}}.{{.Minor}}/stable",
						"stable",
					},
				},
			},
			Env: []string{"FOO=123"},
		},
		testctx.WithCommit("a1b2c3d4"),
		testctx.WithCurrentTag("v1.0.0"),
		testctx.WithSemver(1, 0, 0, ""),
		testctx.WithVersion("1.0.0"))

	require.NoError(t, Pipe{}.Default(ctx))
	snap := ctx.Config.Snapcrafts[0]
	require.Equal(t, "mybin", snap.Name)

	channels, err := processChannelsTemplates(ctx, snap)
	require.NoError(t, err)
	require.Equal(t, []string{
		"1.0/stable",
		"stable",
	}, channels)
}

func addBinaries(t *testing.T, ctx *context.Context, name, dist string) {
	t.Helper()
	for _, goos := range []string{"linux", "darwin"} {
		for _, goarch := range []string{"amd64", "386", "arm"} {
			binPath := filepath.Join(dist, name)
			require.NoError(t, os.MkdirAll(filepath.Dir(binPath), 0o755))
			f, err := os.Create(binPath)
			require.NoError(t, err)
			require.NoError(t, f.Close())
			switch goarch {
			case "arm":
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:   "subdir/" + name,
					Path:   binPath,
					Goarch: goarch,
					Goos:   goos,
					Goarm:  "6",
					Type:   artifact.Binary,
					Extra: map[string]any{
						artifact.ExtraID: name,
					},
				})

			case "amd64":
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:    "subdir/" + name,
					Path:    binPath,
					Goarch:  goarch,
					Goos:    goos,
					Goamd64: "v1",
					Type:    artifact.Binary,
					Extra: map[string]any{
						artifact.ExtraID: name,
					},
				})
			default:
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:   "subdir/" + name,
					Path:   binPath,
					Goarch: goarch,
					Goos:   goos,
					Type:   artifact.Binary,
					Extra: map[string]any{
						artifact.ExtraID: name,
					},
				})
			}
		}
	}
}

func TestSeveralSnapssWithTheSameID(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Snapcrafts: []config.Snapcraft{
			{
				ID:          "a",
				Description: "hi",
				Summary:     "hi",
			},
			{
				ID:          "a",
				Description: "hi",
				Summary:     "hi",
			},
		},
	})

	require.EqualError(t, Pipe{}.Default(ctx), "found 2 snapcrafts with the ID 'a', please fix your config")
}

func Test_isValidArch(t *testing.T) {
	tests := []struct {
		arch string
		want bool
	}{
		{"s390x", true},
		{"ppc64el", true},
		{"arm64", true},
		{"armhf", true},
		{"i386", true},
		{"riscv64", true},
		// variants are normalized by linuxArch, never by isValidArch.
		{"riscv64rva20u64", false},
		{"mips", false},
		{"armel", false},
		{"powerpc", false},
	}
	for _, tt := range tests {
		t.Run(tt.arch, func(t *testing.T) {
			require.Equal(t, tt.want, isValidArch(tt.arch))
		})
	}
}

func TestSkip(t *testing.T) {
	t.Run("skip", func(t *testing.T) {
		require.True(t, Pipe{}.Skip(testctx.Wrap(t.Context())))
	})
	t.Run("skip flag", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Snapcrafts: []config.Snapcraft{
				{},
			},
		}, testctx.Skip(skips.Snapcraft))

		require.True(t, Pipe{}.Skip(ctx))
	})
	t.Run("dont skip", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Snapcrafts: []config.Snapcraft{
				{},
			},
		})

		require.False(t, Pipe{}.Skip(ctx))
	})
}

func TestDependencies(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Snapcrafts: []config.Snapcraft{
			{},
		},
	})

	require.Equal(t, []string{"snapcraft"}, Pipe{}.Dependencies(ctx))
}

func TestRunPipeMultipleVariants(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")
	// only the metadata goreleaser generates is asserted here, and the pipe
	// does not check the packed file, so a real snapcraft is not needed.
	fakeSnapcraft(t)
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foo",
		Dist:        dist,
		Snapcrafts: []config.Snapcraft{
			{
				NameTemplate: defaultNameTemplate,
				Summary:      "test summary",
				Description:  "test description",
				Publish:      true,
			},
		},
	}, testctx.WithCurrentTag("v1.2.3"), testctx.WithVersion("1.2.3"))

	// building more than one variant of any architecture makes
	// GroupByPlatform add all the variants to its keys.
	for _, a := range []*artifact.Artifact{
		{Goarch: "amd64", Goamd64: "v1"},
		{Goarch: "amd64", Goamd64: "v3"},
		{Goarch: "arm64", Goarm64: "v8.0"},
		{Goarch: "arm64", Goarm64: "v9.0"},
		{Goarch: "386", Go386: "sse2"},
		{Goarch: "386", Go386: "softfloat"},
		{Goarch: "ppc64le", Goppc64: "power8"},
		{Goarch: "s390x"},
		{Goarch: "arm", Goarm: "6"},
		{Goarch: "arm", Goarm: "7"},
		{Goarch: "mips", Gomips: "hardfloat"},
	} {
		variant := a.Goamd64 + a.Goarm64 + a.Go386 + a.Goppc64 + a.Goarm + a.Gomips
		a.Name = "foo"
		a.Path = filepath.Join(dist, a.Goarch+variant, "foo")
		a.Goos = "linux"
		a.Type = artifact.Binary
		a.Extra = map[string]any{
			artifact.ExtraID: "foo",
			"Variant":        variant,
		}
		require.NoError(t, os.MkdirAll(filepath.Dir(a.Path), 0o755))
		require.NoError(t, os.WriteFile(a.Path, []byte(variant), 0o755))
		ctx.Artifacts.Add(a)
	}

	require.NoError(t, Pipe{}.Run(ctx))

	// variants the name template does not tell apart are built only once.
	want := map[string]struct{ arch, variant string }{
		"foo_1.2.3_linux_amd64":   {"amd64", "v1"},
		"foo_1.2.3_linux_amd64v3": {"amd64", "v3"},
		"foo_1.2.3_linux_arm64":   {"arm64", "v8.0"},
		"foo_1.2.3_linux_386":     {"i386", "softfloat"},
		"foo_1.2.3_linux_ppc64le": {"ppc64el", "power8"},
		"foo_1.2.3_linux_s390x":   {"s390x", ""},
		"foo_1.2.3_linux_armv6":   {"armhf", "6"},
		"foo_1.2.3_linux_armv7":   {"armhf", "7"},
	}
	snaps := ctx.Artifacts.Filter(artifact.ByType(artifact.PublishableSnapcraft)).List()
	require.Len(t, snaps, len(want))
	for _, snap := range snaps {
		name := strings.TrimSuffix(snap.Name, ".snap")
		require.Contains(t, want, name)

		prime := filepath.Join(dist, name, "prime")
		yamlFile, err := os.ReadFile(filepath.Join(prime, "meta", "snap.yaml"))
		require.NoError(t, err)
		var metadata Metadata
		require.NoError(t, yaml.Unmarshal(yamlFile, &metadata))
		require.Equal(t, []string{want[name].arch}, metadata.Architectures)

		binary, err := os.ReadFile(filepath.Join(prime, "foo"))
		require.NoError(t, err)
		require.Equal(t, want[name].variant, string(binary))
	}
}

func TestRunPipeSameNameForDifferentArchs(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")
	fakeSnapcraft(t)
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foo",
		Dist:        dist,
		Snapcrafts: []config.Snapcraft{
			{
				NameTemplate: "{{ .ProjectName }}_{{ .Version }}",
				Summary:      "test summary",
				Description:  "test description",
			},
		},
	}, testctx.WithCurrentTag("v1.2.3"), testctx.WithVersion("1.2.3"))

	ctx.Parallelism = 1

	addBinaries(t, ctx, "foo", dist)
	require.ErrorContains(t, Pipe{}.Run(ctx), "failed to copy binary")
}

func TestLinuxArch(t *testing.T) {
	for key, want := range map[string]string{
		// direct mapping via archToSnap
		"linux386":     "i386",
		"linuxarm":     "armhf",
		"linuxarm6":    "armhf",
		"linuxarm7":    "armhf",
		"linuxppc64le": "ppc64el",

		// pass-through (not in archToSnap)
		"linuxamd64":   "amd64",
		"linuxarm64":   "arm64",
		"linuxriscv64": "riscv64",
		"linuxs390x":   "s390x",
		"linuxmips":    "mips",

		// real platform keys with variant suffixes
		// (from GroupByPlatform: goos + goarch + one variant field)
		//
		// linuxArch only strips: hardfloat, softfloat, v1-v4, and any
		// riscv64 variant. Other suffixes (sse2, power8, v8.0) pass through.
		"linuxamd64v1":         "amd64",
		"linuxamd64v2":         "amd64",
		"linuxamd64v3":         "amd64",
		"linuxamd64v4":         "amd64",
		"linuxmipssoftfloat":   "mips",
		"linuxmipshardfloat":   "mips",
		"linux386softfloat":    "i386",      // softfloat stripped, 386 mapped
		"linux386sse2":         "386sse2",   // sse2 not stripped, no map hit
		"linuxarm64v8.0":       "arm64v8.0", // v8.0 not stripped (not v1-v4)
		"linuxarm64v9.0":       "arm64v9.0",
		"linuxppc64power8":     "ppc64power8", // power8 not stripped
		"linuxppc64power9":     "ppc64power9",
		"linuxriscv64rva20u64": "riscv64", // riscv64 variants stripped
		"linuxriscv64rva22u64": "riscv64",
		"linuxriscv64rva23u64": "riscv64",

		// edge cases
		"linux": "", // prefix only, no arch
	} {
		t.Run(key, func(t *testing.T) {
			require.Equal(t, want, linuxArch(key))
		})
	}
}

func requireEqualFileContents(tb testing.TB, a, b string) {
	tb.Helper()
	eq, err := gio.EqualFileContents(a, b)
	require.NoError(tb, err)
	require.True(tb, eq, "%s != %s", a, b)
}

func TestSnapcraftPushRetriesMasked503(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")

	dir := t.TempDir()
	marker := filepath.Join(dir, "attempted")
	script := fmt.Sprintf(`#!/bin/sh
if [ ! -f %q ]; then
	: > %q
	echo "Store error [503] temporary outage" >&2
	exit 1
fi
exit 0
`, marker, marker)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "snapcraft"), []byte(script), 0o755))
	t.Setenv("PATH", dir)

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Retry: config.Retry{
			Attempts: 2,
			Delay:    time.Millisecond,
			MaxDelay: time.Millisecond,
		},
	}, testctx.WithEnv(map[string]string{
		"SNAP_API_TOKEN": "503",
	}))

	snap := &artifact.Artifact{
		Name: "foo.snap",
		Path: filepath.Join(dir, "foo.snap"),
		Type: artifact.PublishableSnapcraft,
		Extra: map[string]any{
			releasesExtra: []string{"stable"},
		},
	}

	var logs bytes.Buffer
	log.Log = log.New(&logs)
	t.Cleanup(func() { log.Log = log.New(os.Stderr) })

	require.NoError(t, push(ctx, snap))
	require.FileExists(t, marker)
	require.Contains(t, logs.String(), "[$SNAP_API_TOKEN]")
	require.NotContains(t, logs.String(), "503")
}

func TestSnapcraftPushDoesNotRetryNetworkPhraseWithout5xx(t *testing.T) {
	testlib.SkipIfWindows(t, "snap doesn't work in windows")

	dir := t.TempDir()
	attemptsFile := filepath.Join(dir, "attempts")
	script := fmt.Sprintf(`#!/bin/sh
echo x >> %q
echo "tls handshake timeout" >&2
exit 1
`, attemptsFile)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "snapcraft"), []byte(script), 0o755))
	t.Setenv("PATH", dir)

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Retry: config.Retry{
			Attempts: 3,
			Delay:    time.Millisecond,
			MaxDelay: time.Millisecond,
		},
	})

	snap := &artifact.Artifact{
		Name: "foo.snap",
		Path: filepath.Join(dir, "foo.snap"),
		Type: artifact.PublishableSnapcraft,
		Extra: map[string]any{
			releasesExtra: []string{"stable"},
		},
	}

	err := push(ctx, snap)
	require.ErrorContains(t, err, "tls handshake timeout")
	attempts, readErr := os.ReadFile(attemptsFile)
	require.NoError(t, readErr)
	require.Equal(t, "x\n", string(attempts))
}
