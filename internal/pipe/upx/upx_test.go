package upx

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/builders/base"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestStringer(t *testing.T) {
	require.NotEmpty(t, Pipe{}.String())
}

func TestDefault(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		UPXs: []config.UPX{
			{},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Len(t, ctx.Config.UPXs, 1)
	require.Equal(t, "upx", ctx.Config.UPXs[0].Binary)
}

func TestSkip(t *testing.T) {
	t.Run("skip", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			UPXs: []config.UPX{},
		})

		require.True(t, Pipe{}.Skip(ctx))
	})
	t.Run("do not skip", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			UPXs: []config.UPX{
				{},
			},
		})

		require.False(t, Pipe{}.Skip(ctx))
	})
}

func TestRun(t *testing.T) {
	bin := "./testdata/fakeupx"
	if testlib.IsWindows() {
		bin += ".bat"
	}
	fakeupx, err := filepath.Abs(bin)
	require.NoError(t, err)

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		UPXs: []config.UPX{
			{
				Enabled: "true",
				IDs:     []string{"1"},
				Binary:  fakeupx,
			},
			{
				Enabled: "false",
			},
			{
				Enabled:  "true",
				IDs:      []string{"2"},
				Compress: "best",
				Binary:   fakeupx,
			},
			{
				Enabled:  "true",
				IDs:      []string{"3"},
				Compress: "9",
				Binary:   fakeupx,
			},
			{
				Enabled:  "true",
				IDs:      []string{"4"},
				Compress: "8",
				LZMA:     true,
				Binary:   fakeupx,
			},
			{
				Enabled: "false",
			},
			{
				Enabled: `{{ eq .Env.UPX "1" }}`,
				IDs:     []string{"5"},
				Brute:   true,
				Binary:  fakeupx,
			},
		},
	}, testctx.WithEnv(map[string]string{"UPX": "1"}))

	tmp := t.TempDir()

	var expect []string

	for _, goos := range []string{"linux", "windows", "darwin"} {
		for _, goarch := range []string{"386", "amd64", "arm64"} {
			ext := ""
			if goos == "windows" {
				ext = ".exe"
			}
			if goos == "darwin" && goarch == "386" {
				continue
			}
			if goos == "windows" && goarch == "arm64" {
				continue
			}
			for i := 1; i <= 5; i++ {
				path := filepath.Join(tmp, fmt.Sprintf("bin_%d_%s_%s%s", i, goos, goarch, ext))
				require.NoError(t, os.WriteFile(path, []byte("fake bin"), 0o755))
				expect = append(expect, path)
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:   "bin",
					Path:   path,
					Goos:   goos,
					Goarch: goarch,
					Type:   artifact.Binary,
					Extra: map[string]any{
						artifact.ExtraID: strconv.Itoa(i),
					},
				})
			}
		}
	}

	require.NoError(t, Pipe{}.Default(ctx))
	testlib.AssertSkipped(t, Pipe{}.Run(ctx))

	for _, path := range expect {
		require.FileExists(t, path+".ran")
	}
}

func TestEnabled(t *testing.T) {
	t.Run("no config", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			UPXs: []config.UPX{
				{},
			},
		})

		testlib.AssertSkipped(t, Pipe{}.Run(ctx))
	})
	t.Run("tmpl", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			UPXs: []config.UPX{
				{
					Enabled: `{{ printf "false" }}`,
				},
			},
		})

		testlib.AssertSkipped(t, Pipe{}.Run(ctx))
	})
	t.Run("invalid template", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			UPXs: []config.UPX{
				{
					Enabled: `{{ .Foo }}`,
				},
			},
		})

		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})
}

func TestUpxNotInstalled(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		UPXs: []config.UPX{
			{
				Enabled: "true",
				Binary:  "fakeupx",
			},
		},
	})

	testlib.AssertSkipped(t, Pipe{}.Run(ctx))
}

func TestFindBinaries(t *testing.T) {
	ctx := testctx.Wrap(t.Context())
	tmp := t.TempDir()
	for _, goos := range []string{"linux", "windows", "darwin"} {
		for _, goarch := range []string{"386", "amd64", "arm64", "arm", "mips"} {
			ext := ""
			goarm := ""
			gomips := ""
			goamd64 := ""
			if goos == "windows" {
				ext = ".exe"
			}
			switch goarch {
			case "arm":
				goarm = "7"
				if goos != "linux" {
					continue
				}
			case "mips":
				gomips = "softfloat"
				if goos != "linux" {
					continue
				}
			case "arm64":
				if goos == "windows" {
					continue
				}
			case "amd64":
				goamd64 = "v1"
			case "386":
				if goos == "darwin" {
					continue
				}
			}

			path := filepath.Join(tmp, fmt.Sprintf("bin_%s_%s%s", goos, goarch, ext))
			require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\necho oi"), 0o755))

			for i := 1; i <= 5; i++ {
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:    "bin",
					Path:    path,
					Goos:    goos,
					Goarch:  goarch,
					Goarm:   goarm,
					Gomips:  gomips,
					Goamd64: goamd64,
					Type:    artifact.Binary,
					Extra: map[string]any{
						artifact.ExtraID: fmt.Sprintf("%d", i),
					},
				})
			}
		}
	}

	t.Run("only ids", func(t *testing.T) {
		require.Len(t, findBinaries(ctx, config.UPX{
			IDs: []string{"1", "2", "3"},
		}), 27)
	})

	t.Run("id and goos", func(t *testing.T) {
		require.Len(t, findBinaries(ctx, config.UPX{
			IDs:  []string{"4"},
			Goos: []string{"windows", "darwin"},
		}), 4) // amd64, 386
	})

	t.Run("id, goos goarch", func(t *testing.T) {
		require.Len(t, findBinaries(ctx, config.UPX{
			IDs:    []string{"3"},
			Goos:   []string{"windows"},
			Goarch: []string{"386", "amd64"},
		}), 2)
	})

	t.Run("goamd64", func(t *testing.T) {
		require.Empty(t, findBinaries(ctx, config.UPX{
			IDs:     []string{"2"},
			Goos:    []string{"linux"},
			Goarch:  []string{"amd64"},
			Goamd64: []string{"v3"},
		}))
		require.Len(t, findBinaries(ctx, config.UPX{
			IDs:     []string{"2"},
			Goos:    []string{"linux"},
			Goarch:  []string{"amd64"},
			Goamd64: []string{"v1", "v2", "v3", "v4"},
		}), 1)
	})

	t.Run("goarm", func(t *testing.T) {
		require.Empty(t, findBinaries(ctx, config.UPX{
			IDs:    []string{"2"},
			Goos:   []string{"linux"},
			Goarch: []string{"arm"},
			Goarm:  []string{"6"},
		}))
		require.Len(t, findBinaries(ctx, config.UPX{
			IDs:    []string{"2"},
			Goos:   []string{"linux"},
			Goarch: []string{"arm"},
			Goarm:  []string{"7"},
		}), 1)
		require.Len(t, findBinaries(ctx, config.UPX{
			IDs:   []string{"2"},
			Goarm: []string{"6", "7"},
		}), 1)
	})
}

func writeFakeUPX(tb testing.TB, packedFixture string, exitCode int, stderr string) string {
	tb.Helper()
	dir := tb.TempDir()
	name := "fake-upx"
	var content string
	if runtime.GOOS == "windows" {
		name += ".cmd"
		if exitCode != 0 {
			content = fmt.Sprintf("@echo off\r\necho %s 1>&2\r\nexit /b %d\r\n", stderr, exitCode)
		} else {
			// UPX receives target path as last argument.
			content = fmt.Sprintf("@echo off\r\nset \"LAST=\"\r\nfor %%%%A in (%%*) do set \"LAST=%%%%~A\"\r\ncopy /Y %q \"%%LAST%%\" >nul\r\n", packedFixture)
		}
	} else {
		if exitCode != 0 {
			content = fmt.Sprintf("#!/bin/sh\necho %q >&2\nexit %d\n", stderr, exitCode)
		} else {
			content = fmt.Sprintf("#!/bin/sh\nset -e\nfor last; do :; done\ncp %q \"$last\"\n", packedFixture)
		}
	}
	p := filepath.Join(dir, name)
	require.NoError(tb, os.WriteFile(p, []byte(content), 0o755))
	return p
}

func TestLinuxRuntimeHandoff(t *testing.T) {
	packedFixture := filepath.Join(t.TempDir(), "upx-packed")
	// Simulate a UPX-packed ELF with an UPX! marker and no PT_INTERP.
	testlib.WriteELF(t, packedFixture, testlib.ELFOptions{
		GOARCH:       "amd64",
		IncludeText:  true,
		TrailerBytes: []byte("UPX!"),
	})
	packedDigest, err := base.FileSHA256(packedFixture)
	require.NoError(t, err)

	t.Run("GNU dynamic ELF preserved across UPX packing", func(t *testing.T) {
		binPath := filepath.Join(t.TempDir(), "app")
		testlib.WriteDynamicELF(t, binPath, "amd64", "/lib64/ld-linux-x86-64.so.2")

		a := &artifact.Artifact{
			Name:   "app",
			Path:   binPath,
			Goos:   "linux",
			Goarch: "amd64",
			Type:   artifact.Binary,
			Extra:  artifact.Extras{artifact.ExtraID: "app", artifact.ExtraBuilder: "go"},
		}
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			UPXs: []config.UPX{{
				Enabled: "true",
				Binary:  writeFakeUPX(t, packedFixture, 0, ""),
			}},
		})
		ctx.Artifacts.Add(a)

		require.NoError(t, Pipe{}.Run(ctx))
		require.NotNil(t, a.LinuxExecutable)
		require.True(t, a.LinuxExecutable.HasPackedProof)
		require.False(t, a.LinuxExecutable.OpaquePacked)
		require.Equal(t, artifact.LinuxRuntime{
			Executable:  true,
			GOARCH:      "amd64",
			Linkage:     artifact.LinuxLinkageDynamicGNU,
			Interpreter: "/lib64/ld-linux-x86-64.so.2",
		}, a.LinuxExecutable.PackedRuntime)
		require.Equal(t, packedDigest, a.LinuxExecutable.PackedSHA256)
		testlib.RequireNoExtraField(t, a, artifact.ExtraChecksum)
	})

	t.Run("musl dynamic ELF preserved across UPX packing", func(t *testing.T) {
		binPath := filepath.Join(t.TempDir(), "app")
		testlib.WriteDynamicELF(t, binPath, "amd64", "/lib/ld-musl-x86_64.so.1")

		a := &artifact.Artifact{
			Name:   "app",
			Path:   binPath,
			Goos:   "linux",
			Goarch: "amd64",
			Type:   artifact.Binary,
			Extra:  artifact.Extras{artifact.ExtraID: "app", artifact.ExtraBuilder: "rust"},
		}
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			UPXs: []config.UPX{{
				Enabled: "true",
				Binary:  writeFakeUPX(t, packedFixture, 0, ""),
			}},
		})
		ctx.Artifacts.Add(a)

		require.NoError(t, Pipe{}.Run(ctx))
		require.NotNil(t, a.LinuxExecutable)
		require.True(t, a.LinuxExecutable.HasPackedProof)
		require.Equal(t, artifact.LinuxLinkageDynamicMusl, a.LinuxExecutable.PackedRuntime.Linkage)
		require.Equal(t, packedDigest, a.LinuxExecutable.PackedSHA256)
	})

	t.Run("static ELF preserved across UPX packing", func(t *testing.T) {
		binPath := filepath.Join(t.TempDir(), "app")
		testlib.WriteStaticELF(t, binPath, "amd64")

		a := &artifact.Artifact{
			Name:   "app",
			Path:   binPath,
			Goos:   "linux",
			Goarch: "amd64",
			Type:   artifact.Binary,
			Extra:  artifact.Extras{artifact.ExtraID: "app", artifact.ExtraBuilder: "go"},
		}
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			UPXs: []config.UPX{{
				Enabled: "true",
				Binary:  writeFakeUPX(t, packedFixture, 0, ""),
			}},
		})
		ctx.Artifacts.Add(a)

		require.NoError(t, Pipe{}.Run(ctx))
		require.NotNil(t, a.LinuxExecutable)
		require.True(t, a.LinuxExecutable.HasPackedProof)
		require.Equal(t, artifact.LinuxLinkageStatic, a.LinuxExecutable.PackedRuntime.Linkage)
		require.Equal(t, packedDigest, a.LinuxExecutable.PackedSHA256)
	})

	t.Run("post-build hook replacement before UPX uses current bytes", func(t *testing.T) {
		binPath := filepath.Join(t.TempDir(), "app")
		// Producer originally recorded static, then a post-hook overwrote it with GNU ELF.
		testlib.WriteDynamicELF(t, binPath, "amd64", "/lib64/ld-linux-x86-64.so.2")

		a := &artifact.Artifact{
			Name:   "app",
			Path:   binPath,
			Goos:   "linux",
			Goarch: "amd64",
			Type:   artifact.Binary,
			Extra:  artifact.Extras{artifact.ExtraID: "app", artifact.ExtraBuilder: "go"},
			LinuxExecutable: &artifact.LinuxExecutable{
				Producer: artifact.LinuxRuntime{
					Executable: true,
					GOARCH:     "amd64",
					Linkage:    artifact.LinuxLinkageStatic,
				},
			},
		}
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			UPXs: []config.UPX{{
				Enabled: "true",
				Binary:  writeFakeUPX(t, packedFixture, 0, ""),
			}},
		})
		ctx.Artifacts.Add(a)

		require.NoError(t, Pipe{}.Run(ctx))
		require.True(t, a.LinuxExecutable.HasPackedProof)
		require.Equal(t, artifact.LinuxLinkageDynamicGNU, a.LinuxExecutable.PackedRuntime.Linkage)
		require.Equal(t, packedDigest, a.LinuxExecutable.PackedSHA256)
	})

	t.Run("AlreadyPackedException marks packed runtime opaque", func(t *testing.T) {
		binPath := filepath.Join(t.TempDir(), "app")
		testlib.WriteStaticELF(t, binPath, "amd64")

		a := &artifact.Artifact{
			Name:   "app",
			Path:   binPath,
			Goos:   "linux",
			Goarch: "amd64",
			Type:   artifact.Binary,
			Extra:  artifact.Extras{artifact.ExtraID: "app", artifact.ExtraBuilder: "go"},
			LinuxExecutable: &artifact.LinuxExecutable{
				Producer: artifact.LinuxRuntime{
					Executable: true,
					GOARCH:     "amd64",
					Linkage:    artifact.LinuxLinkageStatic,
				},
			},
		}
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			UPXs: []config.UPX{{
				Enabled: "true",
				Binary:  writeFakeUPX(t, "", 2, "upx: app: AlreadyPackedException"),
			}},
		})
		ctx.Artifacts.Add(a)

		require.NoError(t, Pipe{}.Run(ctx))
		require.True(t, a.LinuxExecutable.OpaquePacked)
		require.False(t, a.LinuxExecutable.HasPackedProof)
		require.Empty(t, a.LinuxExecutable.PackedSHA256)
	})

	t.Run("CantPackException does not fabricate packed runtime", func(t *testing.T) {
		binPath := filepath.Join(t.TempDir(), "app")
		testlib.WriteStaticELF(t, binPath, "amd64")

		a := &artifact.Artifact{
			Name:   "app",
			Path:   binPath,
			Goos:   "linux",
			Goarch: "amd64",
			Type:   artifact.Binary,
			Extra:  artifact.Extras{artifact.ExtraID: "app", artifact.ExtraBuilder: "go"},
		}
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			UPXs: []config.UPX{{
				Enabled: "true",
				Binary:  writeFakeUPX(t, "", 2, "upx: app: CantPackException: file is too small"),
			}},
		})
		ctx.Artifacts.Add(a)

		require.NoError(t, Pipe{}.Run(ctx))
		require.Nil(t, a.LinuxExecutable)
	})

	t.Run("multiple UPX rules matching same binary path suppress handoff safely", func(t *testing.T) {
		binPath := filepath.Join(t.TempDir(), "app")
		testlib.WriteDynamicELF(t, binPath, "amd64", "/lib64/ld-linux-x86-64.so.2")

		a := &artifact.Artifact{
			Name:   "app",
			Path:   binPath,
			Goos:   "linux",
			Goarch: "amd64",
			Type:   artifact.Binary,
			Extra:  artifact.Extras{artifact.ExtraID: "app", artifact.ExtraBuilder: "go"},
		}
		fakeUPX := writeFakeUPX(t, packedFixture, 0, "")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			UPXs: []config.UPX{
				{Enabled: "true", Binary: fakeUPX},
				{Enabled: "true", Binary: fakeUPX},
			},
		})
		ctx.Artifacts.Add(a)

		require.NoError(t, Pipe{}.Run(ctx))
		require.Nil(t, a.LinuxExecutable)
	})
}
