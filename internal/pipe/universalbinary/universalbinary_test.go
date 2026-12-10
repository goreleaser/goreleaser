package universalbinary

import (
	"bytes"
	"debug/macho"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/pkg/build"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/stretchr/testify/require"
)

func TestRunHookRedactsEffectiveEnv(t *testing.T) {
	testlib.SkipIfWindows(t, "uses sh")

	var logs bytes.Buffer
	previous := log.Log
	log.Log = log.New(&logs)
	log.SetLevel(log.DebugLevel)
	t.Cleanup(func() { log.Log = previous })

	const global = "synthetic-global-token"
	const hook = "synthetic-hook-passphrase"
	result := filepath.Join(t.TempDir(), "received")
	ctx := testctx.Wrap(t.Context(), testctx.WithEnv(map[string]string{
		"GLOBAL_TOKEN":        global,
		"NFPM_APP_PASSPHRASE": "synthetic-overridden-passphrase",
		"HOOK_RESULT":         result,
	}))
	err := runHook(ctx, &build.Options{Target: unitarget{}}, config.Hooks{{
		Cmd:    `sh -c 'printf "%s" "{{ .Env.GLOBAL_TOKEN }} {{ .Env.NFPM_APP_PASSPHRASE }}" > "{{ .Env.HOOK_RESULT }}"; echo "diagnostic {{ .Env.NFPM_APP_PASSPHRASE }}"'`,
		Env:    []string{"NFPM_APP_PASSPHRASE=" + hook},
		Output: true,
	}})
	require.NoError(t, err)
	received, err := os.ReadFile(result)
	require.NoError(t, err)
	require.Equal(t, global+" "+hook, string(received))
	require.Contains(t, logs.String(), "running hook")
	require.Contains(t, logs.String(), "diagnostic $NFPM_APP_PASSPHRASE")
	require.Contains(t, logs.String(), "$GLOBAL_TOKEN")
	require.NotContains(t, logs.String(), global)
	require.NotContains(t, logs.String(), hook)
}

func TestDescription(t *testing.T) {
	require.NotEmpty(t, Pipe{}.String())
}

func TestDefault(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			ProjectName: "proj",
			UniversalBinaries: []config.UniversalBinary{
				{},
			},
		})

		require.NoError(t, Pipe{}.Default(ctx))
		require.Equal(t, config.UniversalBinary{
			ID:           "proj",
			IDs:          []string{"proj"},
			NameTemplate: "{{ .ProjectName }}",
		}, ctx.Config.UniversalBinaries[0])
	})

	t.Run("given ids", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			ProjectName: "proj",
			UniversalBinaries: []config.UniversalBinary{
				{IDs: []string{"foo"}},
			},
		})

		require.NoError(t, Pipe{}.Default(ctx))
		require.Equal(t, config.UniversalBinary{
			ID:           "proj",
			IDs:          []string{"foo"},
			NameTemplate: "{{ .ProjectName }}",
		}, ctx.Config.UniversalBinaries[0])
	})

	t.Run("given id", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			ProjectName: "proj",
			UniversalBinaries: []config.UniversalBinary{
				{ID: "foo"},
			},
		})

		require.NoError(t, Pipe{}.Default(ctx))
		require.Equal(t, config.UniversalBinary{
			ID:           "foo",
			IDs:          []string{"foo"},
			NameTemplate: "{{ .ProjectName }}",
		}, ctx.Config.UniversalBinaries[0])
	})

	t.Run("given name", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			ProjectName: "proj",
			UniversalBinaries: []config.UniversalBinary{
				{NameTemplate: "foo"},
			},
		})

		require.NoError(t, Pipe{}.Default(ctx))
		require.Equal(t, config.UniversalBinary{
			ID:           "proj",
			IDs:          []string{"proj"},
			NameTemplate: "foo",
		}, ctx.Config.UniversalBinaries[0])
	})

	t.Run("duplicated ids", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			ProjectName: "proj",
			UniversalBinaries: []config.UniversalBinary{
				{ID: "foo"},
				{ID: "foo"},
			},
		})

		require.EqualError(t, Pipe{}.Default(ctx), `found 2 universal_binaries with the ID 'foo', please fix your config`)
	})
}

func TestSkip(t *testing.T) {
	t.Run("skip", func(t *testing.T) {
		require.True(t, Pipe{}.Skip(testctx.Wrap(t.Context())))
	})

	t.Run("dont skip", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			UniversalBinaries: []config.UniversalBinary{{}},
		})

		require.False(t, Pipe{}.Skip(ctx))
	})
}

func TestRun(t *testing.T) {
	dist := t.TempDir()

	src := filepath.Join("testdata", "fake", "main.go")
	paths := map[string]string{
		"amd64": filepath.Join(dist, "fake_darwin_amd64/fake"),
		"arm64": filepath.Join(dist, "fake_darwin_arm64/fake"),
	}

	pre := filepath.Join(dist, "pre")
	post := filepath.Join(dist, "post")
	cfg := config.Project{
		Dist: dist,
		UniversalBinaries: []config.UniversalBinary{
			{
				ID:           "foo",
				IDs:          []string{"foo"},
				NameTemplate: "foo",
				Replace:      true,
			},
		},
	}
	ctx1 := testctx.WrapWithCfg(t.Context(), cfg)

	ctx2 := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		UniversalBinaries: []config.UniversalBinary{
			{
				ID:           "foo",
				IDs:          []string{"foo"},
				NameTemplate: "foo",
			},
		},
	})

	ctx3 := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		UniversalBinaries: []config.UniversalBinary{
			{
				ID:           "notfoo",
				IDs:          []string{"notfoo", "notbar"},
				NameTemplate: "notfoo",
			},
		},
	})

	ctx4 := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		UniversalBinaries: []config.UniversalBinary{
			{
				ID:           "foo",
				IDs:          []string{"foo"},
				NameTemplate: "foo",
			},
		},
	})

	ctx5 := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		UniversalBinaries: []config.UniversalBinary{
			{
				ID:           "foo",
				IDs:          []string{"foo"},
				NameTemplate: "foo",
				Hooks: config.BuildHookConfig{
					Pre: []config.Hook{
						{Cmd: testlib.Touch(pre)},
					},
					Post: []config.Hook{
						{Cmd: testlib.Touch(post)},
						{Cmd: testlib.ShC(`echo "{{ .Name }} {{ .Os }} {{ .Arch }} {{ .Target }} {{ .Ext }}" > {{ .Path }}.post`), Output: true},
					},
				},
			},
		},
	})

	ctx6 := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		UniversalBinaries: []config.UniversalBinary{
			{
				ID:           "foobar",
				IDs:          []string{"foo"},
				NameTemplate: "foo",
			},
		},
	})

	modTime := time.Now().AddDate(-1, 0, 0).Round(time.Second).UTC()
	ctx7 := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		UniversalBinaries: []config.UniversalBinary{
			{
				ID:           "foo",
				IDs:          []string{"foo"},
				NameTemplate: "foo",
				ModTimestamp: fmt.Sprintf("%d", modTime.Unix()),
				Hooks: config.BuildHookConfig{
					Pre: []config.Hook{
						{Cmd: testlib.Touch(pre)},
					},
					Post: []config.Hook{
						{Cmd: testlib.Touch(post)},
						{
							Cmd:    testlib.ShC(`echo "{{ .Name }} {{ .Os }} {{ .Arch }} {{ .Target }} {{ .Ext }}" > {{ .Path }}.post`),
							Output: true,
						},
					},
				},
			},
		},
	})

	for arch, path := range paths {
		cmd := exec.CommandContext(t.Context(), "go", "build", "-ldflags=-s -w", "-o", path, src)
		cmd.Env = append(os.Environ(), "GOOS=darwin", "GOARCH="+arch)
		_, err := cmd.CombinedOutput()
		require.NoError(t, err)

		modTime := time.Unix(0, 0)
		require.NoError(t, os.Chtimes(path, modTime, modTime))

		art := artifact.Artifact{
			Name:   "fake",
			Path:   path,
			Goos:   "darwin",
			Goarch: arch,
			Type:   artifact.Binary,
			Extra: map[string]any{
				artifact.ExtraBinary: "fake",
				artifact.ExtraID:     "foo",
			},
		}
		ctx1.Artifacts.Add(&art)
		ctx2.Artifacts.Add(&art)
		ctx5.Artifacts.Add(&art)
		ctx6.Artifacts.Add(&art)
		ctx7.Artifacts.Add(&art)
		ctx4.Artifacts.Add(&artifact.Artifact{
			Name:   "fake",
			Path:   path + "wrong",
			Goos:   "darwin",
			Goarch: arch,
			Type:   artifact.Binary,
			Extra: map[string]any{
				artifact.ExtraBinary: "fake",
				artifact.ExtraID:     "foo",
			},
		})
	}

	t.Run("ensure new artifact id", func(t *testing.T) {
		require.NoError(t, Pipe{}.Run(ctx6))
		unis := ctx6.Artifacts.Filter(artifact.ByType(artifact.UniversalBinary)).List()
		require.Len(t, unis, 1)
		checkUniversalBinary(t, unis[0])
		require.Equal(t, "foobar", unis[0].ID())
	})

	t.Run("replacing", func(t *testing.T) {
		require.NoError(t, Pipe{}.Run(ctx1))
		require.Empty(t, ctx1.Artifacts.Filter(artifact.ByType(artifact.Binary)).List())
		unis := ctx1.Artifacts.Filter(artifact.ByType(artifact.UniversalBinary)).List()
		require.Len(t, unis, 1)
		checkUniversalBinary(t, unis[0])
		require.True(t, artifact.MustExtra[bool](*unis[0], artifact.ExtraReplaces))
	})

	t.Run("keeping", func(t *testing.T) {
		require.NoError(t, Pipe{}.Run(ctx2))
		require.Len(t, ctx2.Artifacts.Filter(artifact.ByType(artifact.Binary)).List(), 2)
		unis := ctx2.Artifacts.Filter(artifact.ByType(artifact.UniversalBinary)).List()
		require.Len(t, unis, 1)
		checkUniversalBinary(t, unis[0])
		require.False(t, artifact.MustExtra[bool](*unis[0], artifact.ExtraReplaces))
	})

	t.Run("bad template", func(t *testing.T) {
		testlib.RequireTemplateError(t, Pipe{}.Run(testctx.WrapWithCfg(t.Context(), config.Project{
			UniversalBinaries: []config.UniversalBinary{
				{
					NameTemplate: "{{.Name}",
				},
			},
		})))
	})

	t.Run("no darwin builds", func(t *testing.T) {
		require.EqualError(t, Pipe{}.Run(ctx3), `no darwin binaries found with ids: notfoo, notbar`)
	})

	t.Run("fail to open", func(t *testing.T) {
		require.ErrorIs(t, Pipe{}.Run(ctx4), os.ErrNotExist)
	})

	t.Run("hooks", func(t *testing.T) {
		require.NoError(t, Pipe{}.Run(ctx5))
		require.FileExists(t, pre)
		require.FileExists(t, post)
		post := filepath.Join(dist, "foo_darwin_all/foo.post")
		require.FileExists(t, post)
		bts, err := os.ReadFile(post)
		require.NoError(t, err)
		require.Contains(t, string(bts), "foo darwin all darwin_all")
	})

	t.Run("failing pre-hook", func(t *testing.T) {
		ctx := ctx5
		ctx.Config.UniversalBinaries[0].Hooks.Pre = []config.Hook{{Cmd: "exit 1"}}
		ctx.Config.UniversalBinaries[0].Hooks.Post = []config.Hook{{Cmd: "doesnt-matter"}}
		err := Pipe{}.Run(ctx)
		require.ErrorIs(t, err, exec.ErrNotFound)
		require.ErrorContains(t, err, "pre hook failed")
	})

	t.Run("failing post-hook", func(t *testing.T) {
		ctx := ctx5
		ctx.Config.UniversalBinaries[0].Hooks.Pre = []config.Hook{{Cmd: testlib.Echo("pre")}}
		ctx.Config.UniversalBinaries[0].Hooks.Post = []config.Hook{{Cmd: "exit 1"}}
		err := Pipe{}.Run(ctx)
		require.ErrorIs(t, err, exec.ErrNotFound)
		require.ErrorContains(t, err, "post hook failed")
	})

	t.Run("skipping post-hook", func(t *testing.T) {
		ctx := ctx5
		skips.Set(ctx, skips.PostBuildHooks)
		ctx.Config.UniversalBinaries[0].Hooks.Post = []config.Hook{{Cmd: "exit 1"}}
		require.NoError(t, Pipe{}.Run(ctx))
	})

	t.Run("skipping pre-hook", func(t *testing.T) {
		ctx := ctx5
		skips.Set(ctx, skips.PreBuildHooks)
		ctx.Config.UniversalBinaries[0].Hooks.Pre = []config.Hook{{Cmd: "exit 1"}}
		require.NoError(t, Pipe{}.Run(ctx))
	})

	t.Run("hook with env tmpl", func(t *testing.T) {
		ctx := ctx5
		ctx.Skips[string(skips.PostBuildHooks)] = false
		ctx.Skips[string(skips.PreBuildHooks)] = false
		ctx.Config.UniversalBinaries[0].Hooks.Pre = []config.Hook{{
			Cmd: testlib.Echo("{{.Env.FOO}}"),
			Env: []string{"FOO=foo-{{.Tag}}"},
		}}
		ctx.Config.UniversalBinaries[0].Hooks.Post = []config.Hook{}
		require.NoError(t, Pipe{}.Run(ctx))
	})

	t.Run("hook with bad env tmpl", func(t *testing.T) {
		ctx := ctx5
		ctx.Skips[string(skips.PostBuildHooks)] = false
		ctx.Skips[string(skips.PreBuildHooks)] = false
		ctx.Config.UniversalBinaries[0].Hooks.Pre = []config.Hook{{
			Cmd: testlib.Echo("blah"),
			Env: []string{"FOO=foo-{{.Tag}"},
		}}
		ctx.Config.UniversalBinaries[0].Hooks.Post = []config.Hook{}
		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})

	t.Run("hook with bad dir tmpl", func(t *testing.T) {
		ctx := ctx5
		ctx.Config.UniversalBinaries[0].Hooks.Pre = []config.Hook{{
			Cmd: testlib.Echo("blah"),
			Dir: "{{.Tag}",
		}}
		ctx.Config.UniversalBinaries[0].Hooks.Post = []config.Hook{}
		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})

	t.Run("hook with bad cmd tmpl", func(t *testing.T) {
		ctx := ctx5
		ctx.Config.UniversalBinaries[0].Hooks.Pre = []config.Hook{{
			Cmd: testlib.Echo("blah-{{.Tag }"),
		}}
		ctx.Config.UniversalBinaries[0].Hooks.Post = []config.Hook{}
		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})

	t.Run("mod timestamp", func(t *testing.T) {
		ctx := ctx7
		require.NoError(t, Pipe{}.Run(ctx))
		unibins := ctx.Artifacts.Filter(artifact.ByType(artifact.UniversalBinary)).List()
		require.Len(t, unibins, 1)
		stat, err := os.Stat(unibins[0].Path)
		require.NoError(t, err)
		require.Equal(t, modTime.Unix(), stat.ModTime().Unix())
	})

	t.Run("bad mod timestamp", func(t *testing.T) {
		ctx := ctx5
		ctx.Config.UniversalBinaries[0].ModTimestamp = "not a number"
		ctx.Config.UniversalBinaries[0].Hooks.Pre = []config.Hook{}
		ctx.Config.UniversalBinaries[0].Hooks.Post = []config.Hook{}
		require.ErrorIs(t, Pipe{}.Run(ctx), strconv.ErrSyntax)
	})
}

func TestRunDuplicateCPUSlices(t *testing.T) {
	dist := t.TempDir()
	src := filepath.Join("testdata", "fake", "main.go")

	buildBinary := func(target, arch, amd64 string) artifact.Artifact {
		t.Helper()

		path := filepath.Join(dist, "fake_darwin_"+target, "fake")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		cmd := exec.CommandContext(t.Context(), "go", "build", "-ldflags=-s -w", "-o", path, src)
		cmd.Env = append(os.Environ(), "GOOS=darwin", "GOARCH="+arch)
		if amd64 != "" {
			cmd.Env = append(cmd.Env, "GOAMD64="+amd64)
		}
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, string(output))

		return artifact.Artifact{
			Name:    "fake",
			Path:    path,
			Goos:    "darwin",
			Goarch:  arch,
			Goamd64: amd64,
			Type:    artifact.Binary,
			Extra: map[string]any{
				artifact.ExtraBinary: "fake",
				artifact.ExtraID:     "foo",
			},
		}
	}

	binaries := map[string]artifact.Artifact{
		"amd64-v1": buildBinary("amd64_v1", "amd64", "v1"),
		"amd64-v2": buildBinary("amd64_v2", "amd64", "v2"),
		"arm64":    buildBinary("arm64", "arm64", ""),
	}

	newContext := func(names ...string) *context.Context {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			UniversalBinaries: []config.UniversalBinary{
				{
					ID:           "foo",
					IDs:          []string{"foo"},
					NameTemplate: "foo",
				},
			},
		})
		for _, name := range names {
			art := binaries[name]
			ctx.Artifacts.Add(&art)
		}
		return ctx
	}

	t.Run("duplicate cpu slices fail", func(t *testing.T) {
		ctx := newContext("amd64-v1", "amd64-v2", "arm64")

		err := Pipe{}.Run(ctx)
		require.Error(t, err)
		require.ErrorContains(t, err, "duplicate darwin binary slice for cpu 16777223 subtype 3")
		require.Empty(t, ctx.Artifacts.Filter(artifact.ByType(artifact.UniversalBinary)).List())
		require.NoFileExists(t, filepath.Join(dist, "foo_darwin_all", "foo"))
	})

	t.Run("distinct cpu slices pass", func(t *testing.T) {
		ctx := newContext("amd64-v1", "arm64")

		require.NoError(t, Pipe{}.Run(ctx))
		unibins := ctx.Artifacts.Filter(artifact.ByType(artifact.UniversalBinary)).List()
		require.Len(t, unibins, 1)
		checkUniversalBinary(t, unibins[0])
	})
}

func checkUniversalBinary(tb testing.TB, unibin *artifact.Artifact) {
	tb.Helper()

	require.True(tb, strings.HasSuffix(unibin.Path, unibin.ID()+"_darwin_all/foo"))
	f, err := macho.OpenFat(unibin.Path)
	require.NoError(tb, err)
	tb.Cleanup(func() {
		require.NoError(tb, f.Close())
	})
	require.Len(tb, f.Arches, 2)
}

func writeFakeMachO(t *testing.T, p string, cpu, subcpu uint32) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	buf := make([]byte, 32)
	binary.LittleEndian.PutUint32(buf[0:4], macho.Magic64)
	binary.LittleEndian.PutUint32(buf[4:8], cpu)
	binary.LittleEndian.PutUint32(buf[8:12], subcpu)
	require.NoError(t, os.WriteFile(p, buf, 0o755))
}

func TestUniversalOutputMetadata(t *testing.T) {
	t.Run("records baseline slice facts independent of order and Replace mode", func(t *testing.T) {
		for _, replace := range []bool{false, true} {
			for _, armFirst := range []bool{false, true} {
				name := fmt.Sprintf("replace=%v/armFirst=%v", replace, armFirst)
				t.Run(name, func(t *testing.T) {
					dist := t.TempDir()
					amdPath := filepath.Join(dist, "amd64", "tool")
					armPath := filepath.Join(dist, "arm64", "tool")
					writeFakeMachO(t, amdPath, uint32(macho.CpuAmd64), 3)
					writeFakeMachO(t, armPath, uint32(macho.CpuArm64), 0)

					amdArt := &artifact.Artifact{
						Type:    artifact.Binary,
						Name:    "tool-amd64",
						Path:    amdPath,
						Goos:    "darwin",
						Goarch:  "amd64",
						Goamd64: "v1",
						GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
						Extra:   map[string]any{artifact.ExtraID: "app", artifact.ExtraBuilder: "go"},
					}
					armArt := &artifact.Artifact{
						Type:    artifact.Binary,
						Name:    "tool-arm64",
						Path:    armPath,
						Goos:    "darwin",
						Goarch:  "arm64",
						Goarm64: "v8.0",
						GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
						Extra:   map[string]any{artifact.ExtraID: "app", artifact.ExtraBuilder: "go"},
					}

					ctx := testctx.WrapWithCfg(t.Context(), config.Project{
						Dist: dist,
						UniversalBinaries: []config.UniversalBinary{{
							ID:           "app",
							IDs:          []string{"app"},
							NameTemplate: "tool",
							Replace:      replace,
						}},
					})
					if armFirst {
						ctx.Artifacts.Add(armArt)
						ctx.Artifacts.Add(amdArt)
					} else {
						ctx.Artifacts.Add(amdArt)
						ctx.Artifacts.Add(armArt)
					}

					require.NoError(t, Pipe{}.Run(ctx))

					unibins := ctx.Artifacts.Filter(artifact.ByType(artifact.UniversalBinary)).List()
					require.Len(t, unibins, 1)
					require.NotNil(t, unibins[0].UniversalOutput)
					require.ElementsMatch(t, []artifact.UniversalSlice{
						{
							Name:   "tool-amd64",
							CPU:    uint32(macho.CpuAmd64),
							SubCPU: 3,
							GOOS:   "darwin",
							Target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"},
						},
						{
							Name:   "tool-arm64",
							CPU:    uint32(macho.CpuArm64),
							SubCPU: 0,
							GOOS:   "darwin",
							Target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.0"},
						},
					}, unibins[0].UniversalOutput.Slices)

					remainingThin := ctx.Artifacts.Filter(artifact.ByType(artifact.Binary)).List()
					if replace {
						require.Empty(t, remainingThin)
					} else {
						require.Len(t, remainingThin, 2)
					}
				})
			}
		}
	})

	t.Run("lipo still succeeds while recording non-baseline, non-Go, single-slice, specialized subtype, and symlink slice facts", func(t *testing.T) {
		dist := t.TempDir()
		amdPath := filepath.Join(dist, "amd64", "tool")
		armPath := filepath.Join(dist, "arm64", "tool")
		writeFakeMachO(t, amdPath, uint32(macho.CpuAmd64), 8) // specialized x86_64h subtype
		writeFakeMachO(t, armPath, uint32(macho.CpuArm64), 0)

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			UniversalBinaries: []config.UniversalBinary{{
				ID:           "app",
				IDs:          []string{"app"},
				NameTemplate: "tool",
			}},
		})
		ctx.Artifacts.Add(&artifact.Artifact{
			Type:    artifact.Binary,
			Name:    "tool-amd64-v3",
			Path:    amdPath,
			Goos:    "darwin",
			Goarch:  "amd64",
			Goamd64: "v3",
			GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
			Extra:   map[string]any{artifact.ExtraID: "app", artifact.ExtraBuilder: "go"},
		})
		ctx.Artifacts.Add(&artifact.Artifact{
			Type:    artifact.Binary,
			Name:    "tool-arm64-rust",
			Path:    armPath,
			Goos:    "darwin",
			Goarch:  "arm64",
			Goarm64: "v8.2,lse",
			Extra:   map[string]any{artifact.ExtraID: "app", artifact.ExtraBuilder: "rust"},
		})

		require.NoError(t, Pipe{}.Run(ctx))
		unibins := ctx.Artifacts.Filter(artifact.ByType(artifact.UniversalBinary)).List()
		require.Len(t, unibins, 1)
		require.NotNil(t, unibins[0].UniversalOutput)
		require.Len(t, unibins[0].UniversalOutput.Slices, 2)
		require.Equal(t, uint32(8), unibins[0].UniversalOutput.Slices[0].SubCPU)
		require.Equal(t, "v3", unibins[0].UniversalOutput.Slices[0].Target.GOAMD64)
		require.Empty(t, unibins[0].UniversalOutput.Slices[0].UnsupportedReason)
		require.Contains(t, unibins[0].UniversalOutput.Slices[1].UnsupportedReason, `"rust"`)

		t.Run("symlink slice", func(t *testing.T) {
			d := t.TempDir()
			realPath := filepath.Join(d, "real")
			linkPath := filepath.Join(d, "link")
			writeFakeMachO(t, realPath, uint32(macho.CpuAmd64), 3)
			if err := os.Symlink(realPath, linkPath); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink creation unavailable on windows: %v", err)
				}
				require.NoError(t, err)
			}
			c := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist: d,
				UniversalBinaries: []config.UniversalBinary{{
					ID:           "app",
					IDs:          []string{"app"},
					NameTemplate: "tool",
				}},
			})
			c.Artifacts.Add(&artifact.Artifact{
				Type:    artifact.Binary,
				Name:    "tool-link",
				Path:    linkPath,
				Goos:    "darwin",
				Goarch:  "amd64",
				Goamd64: "v1",
				GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
				Extra:   map[string]any{artifact.ExtraID: "app", artifact.ExtraBuilder: "go"},
			})
			require.NoError(t, Pipe{}.Run(c))
			got := c.Artifacts.Filter(artifact.ByType(artifact.UniversalBinary)).List()
			require.Len(t, got, 1)
			require.Len(t, got[0].UniversalOutput.Slices, 1)
			require.Contains(t, got[0].UniversalOutput.Slices[0].UnsupportedReason, "not a regular file")
		})
	})
}
