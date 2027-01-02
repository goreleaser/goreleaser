package sbom

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/gerrors"
	"github.com/goreleaser/goreleaser/v2/internal/gio"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/archive"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSBOMRedactsCredentials(t *testing.T) {
	testlib.SkipIfWindows(t, "uses /bin/sh")
	const token = "synthetic-sbom-api-token"
	const configToken = "synthetic-sbom-config-token"
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: t.TempDir(),
	}, testctx.WithEnv(map[string]string{"SBOM_API_TOKEN": token}))
	script := filepath.Join(t.TempDir(), "sbom.sh")
	require.NoError(t, os.WriteFile(script, []byte(
		`printf '%s\n' "$1" "$2" > "$3"; printf '%s\n' "$1" "$2"; printf '%s\n' "$1" "$2" >&2; test -z "$SBOM_API_TOKEN"`,
	), 0o644))
	cfg := config.SBOM{
		Cmd: "/bin/sh",
		Args: []string{
			script,
			"Authorization: Bearer {{ .Env.SBOM_API_TOKEN }}",
			"$SBOM_CONFIG_TOKEN",
			"$document",
		},
		Env:       []string{"SBOM_CONFIG_TOKEN=" + configToken},
		Documents: []string{"test.sbom.json"},
	}
	var logs bytes.Buffer
	previous := log.Log
	log.Log = log.New(gio.Safe(&logs))
	log.SetLevel(log.DebugLevel)
	t.Cleanup(func() { log.Log = previous })

	artifacts, err := catalogArtifact(ctx, cfg, nil)
	require.NoError(t, err)
	require.Len(t, artifacts, 1)
	content, err := os.ReadFile(artifacts[0].Path)
	require.NoError(t, err)
	require.Equal(t, "Authorization: Bearer "+token+"\n"+configToken+"\n", string(content))
	require.Contains(t, logs.String(), "running")
	require.Contains(t, logs.String(), "Authorization: Bearer $SBOM_API_TOKEN")
	require.Contains(t, logs.String(), "$SBOM_CONFIG_TOKEN")
	require.NotContains(t, logs.String(), token)
	require.NotContains(t, logs.String(), configToken)
}

func TestDescription(t *testing.T) {
	require.NotEmpty(t, Pipe{}.String())
}

func TestSBOMCatalogDefault(t *testing.T) {
	defaultArgs := []string{"$artifact", "--output", "spdx-json=$document", "--enrich", "all"}
	defaultSboms := []string{
		"{{ .ArtifactName }}.sbom.json",
	}
	defaultCmd := "syft"
	tests := []struct {
		configs  []config.SBOM
		artifact string
		cmd      string
		sboms    []string
		args     []string
		env      []string
		err      bool
	}{
		{
			configs: []config.SBOM{
				{
					// empty
				},
			},
			artifact: "archive",
			cmd:      defaultCmd,
			sboms:    defaultSboms,
			args:     defaultArgs,
			env: []string{
				"SYFT_FILE_METADATA_CATALOGER_ENABLED=true",
			},
		},
		{
			configs: []config.SBOM{
				{
					Artifacts: "package",
				},
			},
			artifact: "package",
			cmd:      defaultCmd,
			sboms:    defaultSboms,
			args:     defaultArgs,
		},
		{
			configs: []config.SBOM{
				{
					Artifacts: "archive",
				},
			},
			artifact: "archive",
			cmd:      defaultCmd,
			sboms:    defaultSboms,
			args:     defaultArgs,
			env: []string{
				"SYFT_FILE_METADATA_CATALOGER_ENABLED=true",
			},
		},
		{
			configs: []config.SBOM{
				{
					Artifacts: "archive",
					Env: []string{
						"something=something-else",
					},
				},
			},
			artifact: "archive",
			cmd:      defaultCmd,
			sboms:    defaultSboms,
			args:     defaultArgs,
			env: []string{
				"something=something-else",
			},
		},
		{
			configs: []config.SBOM{
				{
					Artifacts: "any",
				},
			},
			artifact: "any",
			cmd:      defaultCmd,
			sboms:    []string{},
			args:     defaultArgs,
		},
		{
			configs: []config.SBOM{
				{
					Artifacts: "binary",
				},
			},
			artifact: "binary",
			cmd:      defaultCmd,
			sboms:    []string{`{{ .Binary }}_{{ .Version }}_{{ .Os }}_{{ .Arch }}{{ targetVariant . }}.sbom.json`},
			args:     defaultArgs,
		},
		{
			configs: []config.SBOM{
				{
					Artifacts: "source",
				},
			},
			artifact: "source",
			cmd:      defaultCmd,
			sboms:    defaultSboms,
			args:     defaultArgs,
			env: []string{
				"SYFT_FILE_METADATA_CATALOGER_ENABLED=true",
			},
		},
		{
			// multiple documents are not allowed when artifacts != "any"
			configs: []config.SBOM{
				{
					Artifacts: "binary",
					Documents: []string{
						"doc1",
						"doc2",
					},
				},
			},
			err: true,
		},
	}

	for _, test := range tests {
		t.Run(fmt.Sprintf("artifact=%q", test.configs[0].Artifacts), func(t *testing.T) {
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				SBOMs: test.configs,
			})

			err := Pipe{}.Default(ctx)
			if test.err {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, ctx.Config.SBOMs[0].Cmd, test.cmd)
			require.Equal(t, ctx.Config.SBOMs[0].Documents, test.sboms)
			require.Equal(t, ctx.Config.SBOMs[0].Args, test.args)
			require.Equal(t, ctx.Config.SBOMs[0].Env, test.env)
			require.Equal(t, ctx.Config.SBOMs[0].Artifacts, test.artifact)
		})
	}
}

func TestSBOMCatalogInvalidArtifacts(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		SBOMs: []config.SBOM{{Artifacts: "foo"}},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	err := Pipe{}.Run(ctx)
	require.EqualError(t, err, "invalid list of artifacts to catalog: foo")
}

func TestSeveralSBOMsWithTheSameID(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		SBOMs: []config.SBOM{
			{
				ID: "a",
			},
			{
				ID: "a",
			},
		},
	})

	require.EqualError(t, Pipe{}.Default(ctx), "found 2 sboms with the ID 'a', please fix your config")
}

func TestSkipCataloging(t *testing.T) {
	t.Run("skip", func(t *testing.T) {
		require.True(t, Pipe{}.Skip(testctx.Wrap(t.Context())))
	})

	t.Run("skip SBOM cataloging", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			SBOMs: []config.SBOM{
				{
					Artifacts: "all",
				},
			},
		}, testctx.Skip(skips.SBOM))

		require.True(t, Pipe{}.Skip(ctx))
	})

	t.Run("dont skip", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			SBOMs: []config.SBOM{
				{
					Artifacts: "all",
				},
			},
		})

		require.False(t, Pipe{}.Skip(ctx))
	})
}

func TestDisable(t *testing.T) {
	t.Run("enabled", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			SBOMs: []config.SBOM{
				{Disable: "false"},
			},
		})

		require.NoError(t, Pipe{}.Default(ctx))
		require.NoError(t, Pipe{}.Run(ctx))
	})

	t.Run("disabled", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			SBOMs: []config.SBOM{
				{Disable: "true"},
			},
		})

		testlib.AssertSkipped(t, Pipe{}.Run(ctx))
	})

	t.Run("enabled template", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			SBOMs: []config.SBOM{
				{Disable: `{{ eq .Env.SBOM_DISABLED "1" }}`},
			},
		}, testctx.WithEnv(map[string]string{"SBOM_DISABLED": "0"}))

		require.NoError(t, Pipe{}.Default(ctx))
		require.NoError(t, Pipe{}.Run(ctx))
	})

	t.Run("disabled template", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			SBOMs: []config.SBOM{
				{Disable: `{{ eq .Env.SBOM_DISABLED "1" }}`},
			},
		}, testctx.WithEnv(map[string]string{"SBOM_DISABLED": "1"}))

		testlib.AssertSkipped(t, Pipe{}.Run(ctx))
	})

	t.Run("enabled invalid template", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			SBOMs: []config.SBOM{
				{Disable: "{{ .Invalid }}"},
			},
		})

		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})
}

func TestSBOMCatalogArtifacts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		desc           string
		ctx            *context.Context
		sbomPaths      []string
		sbomNames      []string
		expectedErrAs  any
		expectedErrMsg string
	}{
		{
			desc:           "catalog errors",
			expectedErrMsg: "could not catalog artifact",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				SBOMs: []config.SBOM{
					{
						Artifacts: "binary",
						Cmd:       "exit",
						Args:      []string{"1"},
					},
				},
			}),
		},
		{
			desc:          "invalid args template",
			expectedErrAs: &tmpl.Error{},
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				SBOMs: []config.SBOM{
					{
						Artifacts: "binary",
						Cmd:       "exit",
						Args:      []string{"${FOO}-{{ .foo }{{}}{"},
					},
				},
				Env: []string{
					"FOO=BAR",
				},
			}),
		},
		{
			desc: "catalog source archives",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				SBOMs: []config.SBOM{
					{Artifacts: "source"},
				},
			}),

			sbomPaths: []string{"artifact5.tar.gz.sbom.json"},
			sbomNames: []string{"artifact5.tar.gz.sbom.json"},
		},
		{
			desc: "catalog archives",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				SBOMs: []config.SBOM{
					{Artifacts: "archive"},
				},
			}),

			sbomPaths: []string{"artifact1.sbom.json", "artifact2.sbom.json"},
			sbomNames: []string{"artifact1.sbom.json", "artifact2.sbom.json"},
		},
		{
			desc: "catalog linux packages",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				SBOMs: []config.SBOM{
					{Artifacts: "package"},
				},
			}),

			sbomPaths: []string{"package1.deb.sbom.json"},
			sbomNames: []string{"package1.deb.sbom.json"},
		},
		{
			desc: "catalog binaries",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				SBOMs: []config.SBOM{
					{Artifacts: "binary"},
				},
			}),

			sbomPaths: []string{
				"artifact3-name_1.2.2_linux_amd64.sbom.json",
				"artifact4-name_1.2.2_linux_amd64.sbom.json",
			},
			sbomNames: []string{
				"artifact3-name_1.2.2_linux_amd64.sbom.json",
				"artifact4-name_1.2.2_linux_amd64.sbom.json",
			},
		},
		{
			desc: "manual cataloging",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				SBOMs: []config.SBOM{
					{
						Artifacts: "any",
						Args: []string{
							"--output",
							"spdx-json=$document0",
							"artifact5.tar.gz",
						},
						Documents: []string{
							"final.sbom.json",
						},
					},
				},
			}),

			sbomPaths: []string{"final.sbom.json"},
			sbomNames: []string{"final.sbom.json"},
		},
		{
			desc: "multiple SBOM configs",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				Env: []string{
					"SBOM_SUFFIX=s2-ish",
				},
				SBOMs: []config.SBOM{
					{
						ID:        "s1",
						Artifacts: "binary",
					},
					{
						ID:        "s2",
						Artifacts: "archive",
						Documents: []string{"{{ .ArtifactName }}.{{ .Env.SBOM_SUFFIX }}.sbom.json"},
					},
				},
			}),

			sbomPaths: []string{
				"artifact1.s2-ish.sbom.json",
				"artifact2.s2-ish.sbom.json",
				"artifact3-name_1.2.2_linux_amd64.sbom.json",
				"artifact4-name_1.2.2_linux_amd64.sbom.json",
			},
			sbomNames: []string{
				"artifact1.s2-ish.sbom.json",
				"artifact2.s2-ish.sbom.json",
				"artifact3-name_1.2.2_linux_amd64.sbom.json",
				"artifact4-name_1.2.2_linux_amd64.sbom.json",
			},
		},
		{
			desc: "catalog artifacts with filtered by ID",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				SBOMs: []config.SBOM{
					{
						Artifacts: "binary",
						IDs:       []string{"foo"},
					},
				},
			}),

			sbomPaths: []string{
				"artifact3-name_1.2.2_linux_amd64.sbom.json",
			},
			sbomNames: []string{
				"artifact3-name_1.2.2_linux_amd64.sbom.json",
			},
		},
		{
			desc: "catalog binary artifacts with env in arguments",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				SBOMs: []config.SBOM{
					{
						Artifacts: "binary",
						Args: []string{
							"--output",
							"spdx-json=$document",
							"$artifact",
						},
						Documents: []string{
							"{{ .ArtifactName }}.{{ .Env.TEST_USER }}.sbom.json",
						},
					},
				},
				Env: []string{
					"TEST_USER=test-user-name",
				},
			}),

			sbomPaths: []string{
				"artifact3-name.test-user-name.sbom.json",
				"artifact4.test-user-name.sbom.json",
			},
			sbomNames: []string{
				"artifact3-name.test-user-name.sbom.json",
				"artifact4.test-user-name.sbom.json",
			},
		},
		{
			desc: "cataloging 'any' artifacts fails",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				SBOMs: []config.SBOM{
					{
						Artifacts: "any",
						Cmd:       "false",
					},
				},
			}),

			expectedErrMsg: "could not catalog artifact",
		},
		{
			desc: "catalog wrong command",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				SBOMs: []config.SBOM{
					{Cmd: "go", Args: []string{"version"}},
				},
			}),

			expectedErrMsg: "cataloging artifacts: command did not write any files, check your configuration",
		},
		{
			desc: "no matches",
			ctx: testctx.WrapWithCfg(t.Context(), config.Project{
				SBOMs: []config.SBOM{
					{IDs: []string{"nopenopenope"}},
				},
			}),
		},
	}

	for _, test := range tests {
		t.Run(test.desc, func(t *testing.T) {
			t.Parallel()
			testSBOMCataloging(
				t,
				test.ctx,
				test.sbomPaths,
				test.sbomNames,
				test.expectedErrAs,
				test.expectedErrMsg,
			)
		})
	}
}

func TestSBOMCatalogRealSyft(t *testing.T) {
	testlib.CheckPath(t, "syft")
	tmp := t.TempDir()

	bin := filepath.Join(tmp, "fake_bin")
	require.NoError(t, os.WriteFile(bin, []byte("fake"), 0o644))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: tmp,
		SBOMs: []config.SBOM{
			{
				Artifacts: "binary",
				Args:      []string{"$artifact", "--output", "spdx-json=$document"},
			},
		},
	})

	ctx.Version = "1.0.0"
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "fake_bin",
		Path:   bin,
		Goos:   "linux",
		Goarch: "amd64",
		Type:   artifact.UploadableBinary,
		Extra: map[string]any{
			artifact.ExtraID:     "test",
			artifact.ExtraBinary: "fake_bin",
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Run(ctx))

	sboms := ctx.Artifacts.Filter(artifact.ByType(artifact.SBOM)).List()
	require.Len(t, sboms, 1)
	require.Equal(t, "fake_bin_1.0.0_linux_amd64.sbom.json", sboms[0].Name)
}

func TestSBOMCatalogBinaryVariants(t *testing.T) {
	testlib.SkipIfWindows(t, "uses /bin/sh")

	amd64Variants := []artifact.Artifact{
		{Name: "demo-v1", Goos: "linux", Goarch: "amd64", Goamd64: "v1"},
		{Name: "demo-v2", Goos: "linux", Goarch: "amd64", Goamd64: "v2"},
	}
	armVariants := []artifact.Artifact{
		{Name: "demo-v6", Goos: "linux", Goarch: "arm", Goarm: "6"},
		{Name: "demo-v7", Goos: "linux", Goarch: "arm", Goarm: "7"},
	}
	mipsVariants := []artifact.Artifact{
		{Name: "demo-soft", Goos: "linux", Goarch: "mips", Gomips: "softfloat"},
		{Name: "demo-hard", Goos: "linux", Goarch: "mips", Gomips: "hardfloat"},
	}

	for name, cfg := range map[string]struct {
		sbom             config.SBOM
		artifacts        []artifact.Artifact
		expectedContents map[string]string
	}{
		"default documents include non-v1 goamd64": {
			sbom:      config.SBOM{Artifacts: "binary"},
			artifacts: amd64Variants,
			expectedContents: map[string]string{
				"demo_1.2.3_linux_amd64.sbom.json":   "demo-v1",
				"demo_1.2.3_linux_amd64v2.sbom.json": "demo-v2",
			},
		},
		"default documents include goarm": {
			sbom:      config.SBOM{Artifacts: "binary"},
			artifacts: armVariants,
			expectedContents: map[string]string{
				"demo_1.2.3_linux_armv6.sbom.json": "demo-v6",
				"demo_1.2.3_linux_armv7.sbom.json": "demo-v7",
			},
		},
		"default documents include gomips": {
			sbom:      config.SBOM{Artifacts: "binary"},
			artifacts: mipsVariants,
			expectedContents: map[string]string{
				"demo_1.2.3_linux_mips_softfloat.sbom.json": "demo-soft",
				"demo_1.2.3_linux_mips_hardfloat.sbom.json": "demo-hard",
			},
		},
		"custom documents are left alone": {
			sbom: config.SBOM{
				Artifacts: "binary",
				Documents: []string{"{{ .ArtifactName }}.sbom.json"},
			},
			artifacts: amd64Variants,
			expectedContents: map[string]string{
				"demo-v1.sbom.json": "demo-v1",
				"demo-v2.sbom.json": "demo-v2",
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			dist := t.TempDir()
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist: dist,
				SBOMs: []config.SBOM{
					cfg.sbom,
				},
			}, testctx.WithVersion("1.2.3"))

			for _, a := range cfg.artifacts {
				a.Path = filepath.Join(dist, a.Name)
				a.Type = artifact.Binary
				a.Extra = map[string]any{
					artifact.ExtraBinary: "demo",
					artifact.ExtraID:     "demo",
				}
				require.NoError(t, os.WriteFile(a.Path, []byte("binary"), 0o644))
				ctx.Artifacts.Add(&a)
			}

			require.NoError(t, Pipe{}.Default(ctx))
			ctx.Config.SBOMs[0].Cmd = "/bin/sh"
			ctx.Config.SBOMs[0].Args = []string{
				"-c",
				`printf "%s" "$artifact" > "$document"`,
			}
			require.NoError(t, Pipe{}.Run(ctx))

			sboms := ctx.Artifacts.Filter(artifact.ByType(artifact.SBOM)).List()
			names := make([]string, 0, len(sboms))
			for _, sbom := range sboms {
				names = append(names, sbom.Name)
				content, err := os.ReadFile(sbom.Path)
				require.NoError(t, err)
				require.Equal(t, cfg.expectedContents[sbom.Name], string(content))
			}
			require.ElementsMatch(t, slices.Collect(maps.Keys(cfg.expectedContents)), names)
		})
	}
}

func TestSBOMCatalogConcurrency(t *testing.T) {
	testlib.SkipIfWindows(t, "uses /bin/sh")
	t.Setenv("HOME", t.TempDir())

	// runs the given script as syft, which searches for its configuration in
	// the home directory. Syft counts as running meanwhile.
	run := func(tb testing.TB, script string, sboms ...config.SBOM) (*context.Context, error) {
		tb.Helper()
		bin := tb.TempDir()
		require.NoError(tb, os.WriteFile(filepath.Join(bin, "syft"), []byte(`#!/bin/sh
			if [ "$1" = config ]; then
				touch "running.$$"
				sleep 0.1
				set -- running.*
				[ $# -le 2 ] || touch too-many
				rm "running.$$"
				printf "%s\n" .syft.yaml "$HOME/.syft.yaml"
				exit
			fi
			`+script), 0o755))
		tb.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		dist := tb.TempDir()
		ctx := testctx.WrapWithCfg(tb.Context(), config.Project{Dist: dist, SBOMs: sboms})
		ctx.Parallelism = 2
		for _, name := range []string{"a", "b", "c"} {
			path := filepath.Join(dist, name)
			require.NoError(tb, os.WriteFile(path, []byte(name), 0o644))
			ctx.Artifacts.Add(&artifact.Artifact{
				Name: name,
				Path: path,
				Type: artifact.UploadableArchive,
			})
		}
		require.NoError(tb, Pipe{}.Default(ctx))
		return ctx, Pipe{}.Run(ctx)
	}

	sbomNames := func(ctx *context.Context) []string {
		var names []string
		for _, sbom := range ctx.Artifacts.Filter(artifact.ByType(artifact.SBOM)).List() {
			names = append(names, sbom.Name)
		}
		return names
	}

	// fails if another command is running.
	const alone = `mkdir running || exit 1; sleep 0.1; rmdir running; `

	t.Run("first runs alone, others concurrently", func(t *testing.T) {
		// b only finishes after c, and c only after b started.
		waitFor := func(name string) string {
			return "for _ in " + strings.Repeat("_ ", 100) + "; do [ -e " + name + " ] && break; sleep 0.1; done; [ -e " + name + " ] || exit 1"
		}
		ctx, err := run(t, `
			case "$artifact" in
				a) sleep 0.2; [ ! -e b.started ] && [ ! -e c.started ] || exit 1 ;;
				b) [ -e a.sbom.json ] || exit 1; touch b.started; `+waitFor("c.sbom.json")+` ;;
				c) [ -e a.sbom.json ] || exit 1; touch c.started; `+waitFor("b.started")+` ;;
			esac
			touch "$document"`, config.SBOM{})
		require.NoError(t, err)
		require.Equal(t, []string{"a.sbom.json", "b.sbom.json", "c.sbom.json"}, sbomNames(ctx))
	})

	t.Run("configurations share the limit", func(t *testing.T) {
		var sboms []config.SBOM
		for _, id := range []string{"1", "2", "3"} {
			sboms = append(sboms, config.SBOM{ID: id, Documents: []string{"$artifact." + id + ".json"}})
		}
		ctx, err := run(t, `
			touch "running.$$"
			sleep 0.1
			set -- running.*
			[ $# -le 2 ] && [ ! -e too-many ] || exit 1
			touch "$document"
			rm "running.$$"`, sboms...)
		require.NoError(t, err)
		require.Len(t, sbomNames(ctx), 9)
	})

	t.Run("other commands run one at a time", func(t *testing.T) {
		ctx, err := run(t, "", config.SBOM{
			Cmd:  "/bin/sh",
			Args: []string{"-c", alone + `touch "$document"`},
		})
		require.NoError(t, err)
		require.Equal(t, []string{"a.sbom.json", "b.sbom.json", "c.sbom.json"}, sbomNames(ctx))
	})

	t.Run("other output files", func(t *testing.T) {
		ctx, err := run(t, alone+`cp "$artifact" "$document"; cp "$artifact" latest.json`, config.SBOM{
			Args: []string{"$artifact", "-o", "spdx-json=$document", "-o", "cyclonedx-json=latest.json"},
		})
		require.NoError(t, err)
		require.Equal(t, []string{"a.sbom.json", "b.sbom.json", "c.sbom.json"}, sbomNames(ctx))
		content, err := os.ReadFile(filepath.Join(ctx.Config.Dist, "latest.json"))
		require.NoError(t, err)
		require.Equal(t, "c", string(content))
	})

	t.Run("configuration file in home", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		require.NoError(t, os.WriteFile(filepath.Join(home, ".syft.yaml"), []byte("log: {file: syft.log}"), 0o644))
		ctx, err := run(t, alone+`cp "$artifact" "$document"; cp "$artifact" syft.log`, config.SBOM{})
		require.NoError(t, err)
		content, err := os.ReadFile(filepath.Join(ctx.Config.Dist, "syft.log"))
		require.NoError(t, err)
		require.Equal(t, "c", string(content))
	})

	t.Run("stops after the first failure", func(t *testing.T) {
		ctx, err := run(t, `echo "$artifact" >> calls; exit 1`, config.SBOM{})
		require.Error(t, err)
		calls, err := os.ReadFile(filepath.Join(ctx.Config.Dist, "calls"))
		require.NoError(t, err)
		require.Equal(t, "a\n", string(calls))
	})

	t.Run("shared document", func(t *testing.T) {
		ctx, err := run(t, alone+`cp "$artifact" "$document"`, config.SBOM{Documents: []string{"sbom.json"}})
		require.NoError(t, err)
		require.Equal(t, []string{"sbom.json", "sbom.json", "sbom.json"}, sbomNames(ctx))
		content, err := os.ReadFile(filepath.Join(ctx.Config.Dist, "sbom.json"))
		require.NoError(t, err)
		require.Equal(t, "c", string(content))
	})

	t.Run("documents that differ only in case", func(t *testing.T) {
		ctx, err := run(t, alone+`touch "$document"`, config.SBOM{
			Documents: []string{`{{ if eq .ArtifactName "b" }}Report{{ else if eq .ArtifactName "c" }}report{{ else }}a{{ end }}.json`},
		})
		require.NoError(t, err)
		require.Equal(t, []string{"a.json", "Report.json", "report.json"}, sbomNames(ctx))
	})

	t.Run("documents that depend on a file", func(t *testing.T) {
		// all names differ until a is cataloged.
		names := filepath.Join(t.TempDir(), "names")
		ctx, err := run(t, alone+`cp "$artifact" "$document"; echo shared > "`+names+`"`, config.SBOM{
			Documents: []string{`{{ with readFile "` + names + `" }}{{ . }}{{ else }}{{ .ArtifactName }}{{ end }}.json`},
		})
		require.NoError(t, err)
		require.Equal(t, []string{"a.json", "shared.json", "shared.json"}, sbomNames(ctx))
		content, err := os.ReadFile(filepath.Join(ctx.Config.Dist, "shared.json"))
		require.NoError(t, err)
		require.Equal(t, "c", string(content))
	})

	t.Run("linked documents", func(t *testing.T) {
		dist := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dist, "b.sbom.json"), nil, 0o644))
		require.NoError(t, os.Link(filepath.Join(dist, "b.sbom.json"), filepath.Join(dist, "c.sbom.json")))
		ctx, err := run(t, alone+`cat "$artifact" > "$document"`, config.SBOM{
			Documents: []string{filepath.Join(dist, "{{ .ArtifactName }}.sbom.json")},
		})
		require.NoError(t, err)
		require.Equal(t, []string{"a.sbom.json", "b.sbom.json", "c.sbom.json"}, sbomNames(ctx))
		content, err := os.ReadFile(filepath.Join(dist, "b.sbom.json"))
		require.NoError(t, err)
		require.Equal(t, "c", string(content))
	})

	t.Run("glob document", func(t *testing.T) {
		ctx, err := run(t, alone+`touch "$artifact.json"`, config.SBOM{Documents: []string{"{{ .ArtifactName }}*.json"}})
		require.NoError(t, err)
		require.Equal(t, []string{"a.json", "b.json", "c.json"}, sbomNames(ctx))
	})
}

func TestSBOMRedactsStartupError(t *testing.T) {
	const secret = "sbom-secret-token-123456"
	dir := t.TempDir()
	artPath := filepath.Join(dir, "artifact.bin")
	require.NoError(t, os.WriteFile(artPath, []byte("bin"), 0o644))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dir,
		Env:  []string{"SBOM_API_TOKEN=" + secret},
		SBOMs: []config.SBOM{{
			Artifacts: "binary",
			Cmd:       "missing-sbom-" + secret,
			Args:      []string{"--token=" + secret},
			Documents: []string{"doc-" + secret + ".json"},
		}},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "artifact.bin",
		Path: artPath,
		Type: artifact.Binary,
	})

	var logs bytes.Buffer
	previous := log.Log
	log.Log = log.New(&logs)
	log.SetLevel(log.DebugLevel)
	t.Cleanup(func() { log.Log = previous })

	err := Pipe{}.Run(ctx)
	require.Error(t, err)
	require.NotContains(t, err.Error(), secret)
	require.Contains(t, err.Error(), "$SBOM_API_TOKEN")
	require.NotContains(t, logs.String(), secret)
	require.Contains(t, logs.String(), "$SBOM_API_TOKEN")
}

func testSBOMCataloging(
	tb testing.TB,
	ctx *context.Context,
	sbomPaths, sbomNames []string,
	expectedErrAs any,
	expectedErrMsg string,
) {
	tb.Helper()

	// the pipe runs the command with its working directory set to dist, so the
	// tool path has to be absolute.
	fakesyft := "./testdata/fakesyft"
	if testlib.IsWindows() {
		fakesyft += ".bat"
	}
	fakesyft, err := filepath.Abs(fakesyft)
	require.NoError(tb, err)

	tmpdir := tb.TempDir()

	ctx.Config.Dist = tmpdir
	ctx.Version = "1.2.2"

	// create some fake artifacts
	artifacts := []string{"artifact1", "artifact2", "artifact3", "package1.deb"}
	require.NoError(tb, os.Mkdir(filepath.Join(tmpdir, "linux_amd64"), os.ModePerm))
	for _, f := range artifacts {
		file := filepath.Join(tmpdir, f)
		require.NoError(tb, os.WriteFile(file, []byte("foo"), 0o644))
	}

	require.NoError(tb, os.WriteFile(filepath.Join(tmpdir, "linux_amd64", "artifact4"), []byte("foo"), 0o644))
	artifacts = append(artifacts, "linux_amd64/artifact4")

	tgz, err := os.OpenFile(filepath.Join(tmpdir, "artifact5.tar.gz"), os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0o644)
	require.NoError(tb, err)
	a, err := archive.New(tgz, "tar.gz", config.Archive{})
	require.NoError(tb, err)
	require.NoError(tb, a.Add(config.File{
		Source:      filepath.Join(tmpdir, "linux_amd64", "artifact4"),
		Destination: "artifact",
	}))
	require.NoError(tb, a.Close())
	require.NoError(tb, tgz.Close())

	artifacts = append(artifacts, "artifact5.tar.gz")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "artifact1",
		Path: filepath.Join(tmpdir, "artifact1"),
		Type: artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID: "foo",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "artifact2",
		Path: filepath.Join(tmpdir, "artifact2"),
		Type: artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID: "foo3",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "artifact3-name",
		Path:   filepath.Join(tmpdir, "artifact3"),
		Goos:   "linux",
		Goarch: "amd64",
		Type:   artifact.UploadableBinary,
		Extra: map[string]any{
			artifact.ExtraID:     "foo",
			artifact.ExtraBinary: "artifact3-name",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "artifact4",
		Path:   filepath.Join(tmpdir, "linux_amd64", "artifact4"),
		Goos:   "linux",
		Goarch: "amd64",
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraID:     "foo3",
			artifact.ExtraBinary: "artifact4-name",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "artifact5.tar.gz",
		Path: filepath.Join(tmpdir, "artifact5.tar.gz"),
		Type: artifact.UploadableSourceArchive,
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name: "package1.deb",
		Path: filepath.Join(tmpdir, "package1.deb"),
		Type: artifact.LinuxPackage,
		Extra: map[string]any{
			artifact.ExtraID: "foo",
		},
	})

	// configure the pipeline
	require.NoError(tb, Pipe{}.Default(ctx))

	// use fakesyft for tests that rely on the default cmd
	for i, cfg := range ctx.Config.SBOMs {
		if cfg.Cmd == "syft" {
			ctx.Config.SBOMs[i].Cmd = fakesyft
		}
	}

	// run the pipeline
	if expectedErrMsg != "" {
		err := Pipe{}.Run(ctx)
		require.Error(tb, err)

		de, ok := errors.AsType[gerrors.ErrDetailed](err)
		if ok {
			require.Contains(tb, de.Messages(), expectedErrMsg)
		} else {
			require.ErrorContains(tb, err, expectedErrMsg)
		}
		return
	}
	if expectedErrAs != nil {
		require.ErrorAs(tb, Pipe{}.Run(ctx), expectedErrAs)
		return
	}

	require.NoError(tb, Pipe{}.Run(ctx))

	// ensure all artifacts have an ID
	for _, arti := range ctx.Artifacts.Filter(artifact.ByType(artifact.SBOM)).List() {
		require.NotEmptyf(tb, arti.ID(), ".Extra.ID on %s", arti.Path)
	}

	// verify that only the artifacts and the sboms are in the dist dir
	gotFiles := []string{}

	require.NoError(
		tb, filepath.Walk(tmpdir,
			func(path string, info os.FileInfo, err error) error {
				if err != nil {
					return err
				}
				if info.IsDir() {
					return nil
				}
				relPath, err := filepath.Rel(filepath.FromSlash(tmpdir), filepath.FromSlash(path))
				if err != nil {
					return err
				}
				gotFiles = append(gotFiles, filepath.ToSlash(relPath))
				return nil
			}),
	)

	wantFiles := append(artifacts, sbomPaths...)
	require.ElementsMatch(tb, wantFiles, gotFiles, "SBOM paths differ")

	var sbomArtifacts []string
	for _, sig := range ctx.Artifacts.Filter(artifact.ByType(artifact.SBOM)).List() {
		sbomArtifacts = append(sbomArtifacts, sig.Name)
	}

	require.ElementsMatch(tb, sbomArtifacts, sbomNames, "SBOM names differ")
}

func Test_subprocessDistPath(t *testing.T) {
	cwd, err := os.Getwd()
	require.NoError(t, err)

	tests := []struct {
		name    string
		distDir string
		path    string
		expects string
	}{
		{
			name:    "relative dist with anchor",
			distDir: "./dist",
			path:    "dist/my.sbom",
			expects: "my.sbom",
		},
		{
			name:    "relative dist without anchor",
			distDir: "dist",
			path:    "dist/my.sbom",
			expects: "my.sbom",
		},
		{
			name:    "relative dist with nested resource",
			distDir: "dist",
			path:    "dist/something/my.sbom",
			expects: "something/my.sbom",
		},
		{
			name:    "absolute dist with nested resource",
			distDir: filepath.Join(cwd, "dist/"),
			path:    filepath.Join(cwd, "dist/something/my.sbom"),
			expects: "something/my.sbom",
		},
		{
			name:    "absolute dist with absolute path",
			distDir: filepath.Join(cwd, "dist"),
			path:    filepath.Join(cwd, "dist", "artifact.tar.gz.sbom.json"),
			expects: "artifact.tar.gz.sbom.json",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			actual, err := subprocessDistPath(test.distDir, test.path)
			require.NoError(t, err)
			assert.Equal(t, filepath.ToSlash(test.expects), filepath.ToSlash(actual))
		})
	}
}

func Test_templateNames(t *testing.T) {
	wd, err := os.Getwd()
	require.NoError(t, err)

	// Use an artifact path inside the dist directory (realistic scenario).
	dist := filepath.Join(wd, "somewhere", "to", "dist")
	art := artifact.Artifact{
		Name:   "name-it",
		Path:   filepath.Join(dist, "name-it"),
		Goos:   "darwin",
		Goarch: "amd64",
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraID: "id-it",
			"Binary":         "binary-name",
		},
	}

	tests := []struct {
		name           string
		dist           string
		version        string
		cfg            config.SBOM
		artifact       artifact.Artifact
		expectedValues map[string]string
		expectedPaths  []string
	}{
		{
			name:     "default configuration",
			artifact: art,
			cfg:      config.SBOM{},
			dist:     dist,
			expectedPaths: []string{
				"name-it.sbom.json",
			},
			expectedValues: map[string]string{
				"artifact":   "name-it",
				"artifactID": "id-it",
				"document":   "name-it.sbom.json",
				"document0":  "name-it.sbom.json",
			},
		},
		{
			name:     "default configuration + relative dist",
			artifact: art,
			cfg:      config.SBOM{},
			dist:     filepath.Join("somewhere", "to", "dist"),
			expectedPaths: []string{
				"name-it.sbom.json",
			},
			expectedValues: map[string]string{
				"artifact":   "name-it",
				"artifactID": "id-it",
				"document":   "name-it.sbom.json",
				"document0":  "name-it.sbom.json",
			},
		},
		{
			name: "custom document using $artifact",
			// note: this configuration is probably a misconfiguration since it is placing SBOMs within each bin
			// directory, however, it will behave as correctly as possible.
			artifact: art,
			cfg: config.SBOM{
				Documents: []string{
					// note: the artifact name is probably an incorrect value here since it can't express all attributes
					// of the binary (os, arch, etc), so builds with multiple architectures will create SBOMs with the
					// same name.
					"${artifact}.cdx.sbom.json",
				},
			},
			dist: filepath.Join("somewhere", "to", "dist"),
			expectedPaths: []string{
				"name-it.cdx.sbom.json",
			},
			expectedValues: map[string]string{
				"artifact":   "name-it",
				"artifactID": "id-it",
				"document":   "name-it.cdx.sbom.json",
				"document0":  "name-it.cdx.sbom.json",
			},
		},
		{
			name:     "custom document using build vars",
			artifact: art,
			cfg: config.SBOM{
				Documents: []string{
					"{{ .Binary }}_{{ .Version }}_{{ .Os }}_{{ .Arch }}.cdx.sbom.json",
				},
			},
			version: "1.0.0",
			dist:    filepath.Join("somewhere", "to", "dist"),
			expectedPaths: []string{
				"binary-name_1.0.0_darwin_amd64.cdx.sbom.json",
			},
			expectedValues: map[string]string{
				"artifact":   "name-it",
				"artifactID": "id-it",
				"document":   "binary-name_1.0.0_darwin_amd64.cdx.sbom.json",
				"document0":  "binary-name_1.0.0_darwin_amd64.cdx.sbom.json",
			},
		},
		{
			name:     "env vars with go templated options",
			artifact: art,
			cfg: config.SBOM{
				Documents: []string{
					"{{ .Binary }}_{{ .Version }}_{{ .Os }}_{{ .Arch }}.cdx.sbom.json",
				},
				Env: []string{
					"with-env-var=value",
					"custom-os={{ .Os }}-unique",
					"custom-arch={{ .Arch }}-unique",
				},
			},
			version: "1.0.0",
			dist:    filepath.Join("somewhere", "to", "dist"),
			expectedPaths: []string{
				"binary-name_1.0.0_darwin_amd64.cdx.sbom.json",
			},
			expectedValues: map[string]string{
				"artifact":     "name-it",
				"artifactID":   "id-it",
				"with-env-var": "value",
				"custom-os":    "darwin-unique",
				"custom-arch":  "amd64-unique",
				"document":     "binary-name_1.0.0_darwin_amd64.cdx.sbom.json",
				"document0":    "binary-name_1.0.0_darwin_amd64.cdx.sbom.json",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist: tt.dist,
			}, testctx.WithVersion(tt.version))

			cfg := tt.cfg
			require.NoError(t, setConfigDefaults(&cfg))

			var inputArgs []string
			var expectedArgs []string
			for key, value := range tt.expectedValues {
				inputArgs = append(inputArgs, fmt.Sprintf("${%s}", key))
				expectedArgs = append(expectedArgs, value)
			}
			cfg.Args = inputArgs

			actualArgs, actualEnvs, actualPaths, err := applyTemplate(ctx, cfg, &tt.artifact)
			require.NoError(t, err)

			assert.Equal(t, tt.expectedPaths, actualPaths, "paths differ")

			assert.Equal(t, expectedArgs, actualArgs, "arguments differ")

			actualEnv := make(map[string]string)
			for _, str := range actualEnvs {
				k, v, ok := strings.Cut(str, "=")
				require.True(t, ok)
				actualEnv[k] = v
			}

			for k, v := range tt.expectedValues {
				assert.Equal(t, v, actualEnv[k])
			}
		})
	}
}

func TestDependencies(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		SBOMs: []config.SBOM{
			{Cmd: "syft"},
			{Cmd: "foobar"},
		},
	})

	require.Equal(t, []string{"syft", "foobar"}, Pipe{}.Dependencies(ctx))
}

// The default document name must tell apart binaries that differ only by
// target variant: syft would overwrite the first document with the second,
// and two SBOM artifacts with the same name would be uploaded twice.
// The variants themselves are covered by tmpl.TestTargetVariant.
func TestDefaultBinaryDocumentIsUniquePerVariant(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foo",
		SBOMs:       []config.SBOM{{Artifacts: "binary"}},
	}, testctx.WithVersion("1.0.0"))
	require.NoError(t, Pipe{}.Default(ctx))
	document := ctx.Config.SBOMs[0].Documents[0]

	for name, variants := range map[string][]artifact.Artifact{
		"goarm64": {
			{Goos: "linux", Goarch: "arm64", Goarm64: "v8.0"},
			{Goos: "linux", Goarch: "arm64", Goarm64: "v9.0"},
			{Goos: "linux", Goarch: "arm64", Goarm64: "v9.0,lse"},
		},
		"abi": {
			{Goos: "linux", Goarch: "amd64", Extra: map[string]any{tmpl.KeyAbi: "gnu"}},
			{Goos: "linux", Goarch: "amd64", Extra: map[string]any{tmpl.KeyAbi: "musl"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, art := range variants {
				art.Name = "mybin"
				if art.Extra == nil {
					art.Extra = map[string]any{}
				}
				art.Extra[artifact.ExtraBinary] = "mybin"
				rendered, err := tmpl.New(ctx).WithArtifact(&art).Apply(document)
				require.NoError(t, err)
				require.NotContains(t, rendered, ",", "document name is not safe to use as a release asset name")
				got = append(got, rendered)
			}
			require.Len(t, slices.Compact(slices.Sorted(slices.Values(got))), len(got), "variants share a document name: %v", got)
		})
	}
}

func TestSharesDocuments(t *testing.T) {
	for name, tt := range map[string]struct {
		documents []string
		expected  bool
	}{
		"different names":        {[]string{"a.json", "b.json"}, false},
		"same name":              {[]string{"a.json", "a.json"}, true},
		"different case":         {[]string{"Report.json", "report.json"}, true},
		"different Unicode form": {[]string{"caf\u00e9.json", "cafe\u0301.json"}, true},
		"trailing dot":           {[]string{"report.json", "report.json."}, true},
		"trailing space":         {[]string{"report.json", "report.json "}, true},
		"other character":        {[]string{"report.json", "report.json:a"}, true},
		"short name":             {[]string{"long-report.json", "LONG-R~1.JSO"}, true},
		"punctuation":            {[]string{"My app_1.0~rc1+git@2.sbom.json", "My app_1.0~rc2+git@2.sbom.json"}, false},
		"different directories":  {[]string{"x/a.json", "y/a.json"}, true},
		"glob":                   {[]string{"a.json", "b*.json"}, true},
		"invalid template":       {[]string{"{{ .Nope }}.json"}, true},
		"fields and conditions":  {[]string{`{{- .ProjectName }}{{ if and (ne .Env.ARM "") .Version }}_{{ .Env.ARM | toupper }}{{end}}.json`}, false},
		"time":                   {[]string{`{{ time "05" }}.json`}, true},
		"time in a condition":    {[]string{`{{ if eq (time "05") "00" }}a{{ end }}.json`}, true},
		"file":                   {[]string{`{{ readFile "name" }}.json`}, true},
		"function of a field":    {[]string{`{{ sha256 .ProjectName }}.json`}, true},
		"other variable":         {[]string{"$NAME.json"}, true},
		"variable in an action":  {[]string{`{{ print "$NAME" }}.json`}, true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{Dist: t.TempDir(), Env: []string{"ARM=v7"}})
			cfg := config.SBOM{Documents: tt.documents}
			require.Equal(t, tt.expected, sharesDocuments(ctx, cfg, []*artifact.Artifact{nil}))
		})
	}
}

func TestConstantDocuments(t *testing.T) {
	for _, artifacts := range []string{"source", "archive", "binary", "package"} {
		t.Run(artifacts, func(t *testing.T) {
			cfg := config.SBOM{Artifacts: artifacts}
			require.NoError(t, setConfigDefaults(&cfg))
			require.NotContains(t, constantTemplate.ReplaceAllString(cfg.Documents[0], ""), "{{")
		})
	}
	require.Equal(t, "-.json", constantTemplate.ReplaceAllString("$artifact-${artifactID}.json", ""))
}

func TestSharesDocumentsExisting(t *testing.T) {
	for name, link := range map[string]func(dist string) error{
		"hard links": func(dist string) error {
			return errors.Join(
				os.WriteFile(filepath.Join(dist, "a.json"), nil, 0o644),
				os.Link(filepath.Join(dist, "a.json"), filepath.Join(dist, "b.json")),
			)
		},
		"symlink to a missing document": func(dist string) error {
			return os.Symlink("a.json", filepath.Join(dist, "b.json"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			if name != "hard links" {
				testlib.SkipIfWindows(t, "symlinks need extra permissions")
			}
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{Dist: t.TempDir()})
			cfg := config.SBOM{Documents: []string{"a.json", "b.json"}}
			require.False(t, sharesDocuments(ctx, cfg, []*artifact.Artifact{nil}))
			require.NoError(t, link(ctx.Config.Dist))
			require.True(t, sharesDocuments(ctx, cfg, []*artifact.Artifact{nil}))
		})
	}
}

func TestHasConfigFile(t *testing.T) {
	testlib.CheckPath(t, "syft")
	for name, file := range map[string]string{
		"none":            "",
		"in home":         "home/.syft.yaml",
		"other extension": "home/.syft.json",
		"in dist":         "dist/.syft/config.yaml",
	} {
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("HOME", filepath.Join(tmp, "home"))
			t.Setenv("USERPROFILE", filepath.Join(tmp, "home"))
			t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "home"))
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{Dist: filepath.Join(tmp, "dist")})
			require.NoError(t, os.MkdirAll(filepath.Join(ctx.Config.Dist, ".syft"), 0o755))
			require.NoError(t, os.MkdirAll(filepath.Join(tmp, "home"), 0o755))
			if file != "" {
				require.NoError(t, os.WriteFile(filepath.Join(tmp, file), nil, 0o644))
			}
			require.Equal(t, file != "", hasConfigFile(ctx, config.SBOM{Cmd: "syft"}))
		})
	}
	t.Run("unknown locations", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{Dist: t.TempDir()})
		require.True(t, hasConfigFile(ctx, config.SBOM{Cmd: "go"}))
	})
}

func TestOnlyWritesDocument(t *testing.T) {
	for name, tt := range map[string]struct {
		cfg      config.SBOM
		expected bool
	}{
		"defaults":             {config.SBOM{}, true},
		"scan":                 {config.SBOM{Args: []string{"scan", "${artifact}", "--output", "cyclonedx-json@1.5=${document}", "--enrich", "all"}}, true},
		"short output":         {config.SBOM{Args: []string{"$artifact", "-o", "spdx-json=$document"}}, true},
		"boolean env":          {config.SBOM{Env: []string{"SYFT_GOLANG_SEARCH_REMOTE_LICENSES=true"}}, true},
		"other command":        {config.SBOM{Cmd: "trivy", Args: []string{"$artifact"}}, false},
		"second output":        {config.SBOM{Args: []string{"$artifact", "-o", "spdx-json=$document", "-o", "cyclonedx-json=latest.json"}}, false},
		"output in one arg":    {config.SBOM{Args: []string{"$artifact", "--output=spdx-json=latest.json"}}, false},
		"output with a suffix": {config.SBOM{Args: []string{"$artifact", "-o", "spdx-json=$documents"}}, false},
		"file":                 {config.SBOM{Args: []string{"$artifact", "--file", "latest.json"}}, false},
		"template":             {config.SBOM{Args: []string{"$artifact", "-o", "spdx-json={{ .ProjectName }}.json"}}, false},
		"config file":          {config.SBOM{Args: []string{"$artifact", "-c", "syft.yaml", "-o", "spdx-json=$document"}}, false},
		"file in env":          {config.SBOM{Env: []string{"SYFT_FILE=latest.json"}}, false},
		"log file in env":      {config.SBOM{Env: []string{"SYFT_LOG_FILE=syft.log"}}, false},
		"log file named true":  {config.SBOM{Env: []string{"SYFT_LOG_FILE=true"}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, setConfigDefaults(&tt.cfg))
			require.Equal(t, tt.expected, onlyWritesDocument(tt.cfg))
		})
	}
}
