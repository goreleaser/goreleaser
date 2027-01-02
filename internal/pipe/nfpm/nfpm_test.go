package nfpm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anchore/ar"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/goreleaser/nfpm/v2"
	"github.com/goreleaser/nfpm/v2/files"
	"github.com/stretchr/testify/require"
)

func TestDescription(t *testing.T) {
	require.NotEmpty(t, Pipe{}.String())
}

func TestRunPipeNoFormats(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			NFPMs: []config.NFPM{
				{},
			},
		},
		testctx.WithCurrentTag("v1.0.1"),
		testctx.WithVersion("1.0.1"))

	require.NoError(t, Pipe{}.Default(ctx))
	testlib.AssertSkipped(t, Pipe{}.Run(ctx))
}

func TestRunPipeError(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: t.TempDir(),
		NFPMs: []config.NFPM{
			{
				Formats:          []string{"deb"},
				FileNameTemplate: "{{.ConventionalFileName}}",
			},
		},
	})

	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "mybin",
		Path:   "testdata/testfile.txt",
		Goarch: "amd64",
		Goos:   "linux",
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraID: "foo",
		},
	})
	require.NoError(t, Pipe{}.Default(ctx))
	require.EqualError(t, Pipe{}.Run(ctx), "nfpm failed for _0.0.0~rc0_amd64.deb: package name must be provided")
}

func TestRunPipeInvalidFormat(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "nope",
		NFPMs: []config.NFPM{
			{
				Bindir:           "/usr/bin",
				Formats:          []string{"nope"},
				Builds:           []string{"foo"},
				PackageName:      "foo",
				FileNameTemplate: defaultNameTemplate,
			},
		},
	}, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))

	for _, goos := range []string{"linux", "darwin"} {
		for _, goarch := range []string{"amd64", "386"} {
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   "mybin",
				Path:   "testdata/testfile.txt",
				Goarch: goarch,
				Goos:   goos,
				Type:   artifact.Binary,
				Extra: map[string]any{
					artifact.ExtraID: "foo",
				},
			})
		}
	}
	require.Contains(t, Pipe{}.Run(ctx).Error(), `no packager registered for the format nope`)
}

func TestRunPipe(t *testing.T) {
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	binPath := filepath.ToSlash(filepath.Join(dist, "mybin", "mybin"))
	foohPath := filepath.ToSlash(filepath.Join(dist, "foo.h"))
	foosoPath := filepath.ToSlash(filepath.Join(dist, "foo.so"))
	fooaPath := filepath.ToSlash(filepath.Join(dist, "foo.a"))
	for _, name := range []string{binPath, foosoPath, foohPath, fooaPath} {
		f, err := os.Create(name)
		require.NoError(t, err)
		require.NoError(t, f.Close())
	}
	libPrefix := `/usr/lib
      {{- if eq .Arch "amd64" }}{{if eq .Format "rpm"}}_rpm{{end}}64{{- end -}}
	`
	now := time.Now().Truncate(time.Second).UTC()
	fileInfo := config.FileInfo{
		MTime: "{{.CommitDate}}",
	}
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		Env: []string{
			"PRO=pro",
			"DESC=templates",
			"EXT=.sh",
		},
		NFPMs: []config.NFPM{
			{
				ID:          "someid",
				Bindir:      "/usr/bin",
				Builds:      []string{"default", "lib1", "lib2", "lib3"},
				Formats:     []string{"deb", "rpm", "apk", "termux.deb", "archlinux", "ipk"},
				Section:     "somesection",
				Priority:    "standard",
				Description: "Some description with {{ .Env.DESC }}",
				License:     "MIT",
				Maintainer:  "me@me",
				Vendor:      "asdf",
				Homepage:    "https://goreleaser.com/{{ .Env.PRO }}",
				Changelog:   "./testdata/changelog.yaml",
				MTime:       "{{.CommitDate}}",
				GoAmd64:     []string{"v1", "v2", "v3", "v4"},
				Libdirs: config.Libdirs{
					Header:   libPrefix + "/headers",
					CArchive: libPrefix + "/c-archives",
					CShared:  libPrefix + "/c-shareds",
				},
				FileNameTemplate: defaultNameTemplate + "-{{ .Release }}-{{ .Epoch }}",
				PackageName:      "foo",
				Dependencies:     []string{"make"},
				Recommends:       []string{"svn"},
				Suggests:         []string{"bzr"},
				Replaces:         []string{"fish"},
				Conflicts:        []string{"git"},
				Provides:         []string{"ash"},
				Release:          "10",
				Epoch:            "20",
				Scripts: config.NFPMScripts{
					PreInstall:  "./testdata/pre_install{{.Env.EXT}}",
					PostInstall: "./testdata/post_install{{.Env.EXT}}",
					PreRemove:   "./testdata/pre_remove{{.Env.EXT}}",
					PostRemove:  "./testdata/post_remove{{.Env.EXT}}",
				},
				Contents: []config.NFPMContent{
					{
						Destination: "/var/log/foobar",
						Type:        "dir",
						FileInfo:    fileInfo,
					},
					{
						Source:      "./testdata/testfile.txt",
						Destination: "/usr/share/testfile.txt",
						FileInfo:    fileInfo,
					},
					{
						Source:      "./testdata/testfile.txt",
						Destination: "/etc/nope.conf",
						Type:        "config",
						FileInfo:    fileInfo,
					},
					{
						Destination: "/etc/mydir",
						Type:        "dir",
						FileInfo:    fileInfo,
					},
					{
						Source:      "./testdata/testfile.txt",
						Destination: "/etc/nope-rpm.conf",
						FileInfo:    fileInfo,
						Type:        "config",
						Packager:    "rpm",
					},
					{
						Source:      "/etc/nope.conf",
						Destination: "/etc/nope2.conf",
						FileInfo:    fileInfo,
						Type:        "symlink",
					},
					{
						Source:      "./testdata/testfile-{{ .Arch }}{{.Amd64}}{{.Arm}}{{.Mips}}.txt",
						Destination: "/etc/nope3_{{ .ProjectName }}.conf",
						FileInfo:    fileInfo,
					},
					{
						Source:      "./testdata/folder",
						Destination: "/etc/folder",
						FileInfo:    fileInfo,
					},
				},
			},
		},
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"), func(ctx *context.Context) {
		ctx.Git.CommitDate = now
	})

	for _, goos := range []string{"linux", "darwin", "ios", "android", "aix"} {
		for _, goarch := range []string{"amd64", "386", "arm64", "arm", "mips", "ppc64"} {
			if goos == "ios" && goarch != "arm64" {
				continue
			}
			if goarch == "ppc64" && goos != "aix" {
				continue
			}
			switch goarch {
			case "arm":
				for _, goarm := range []string{"6", "7"} {
					ctx.Artifacts.Add(&artifact.Artifact{
						Name:   "subdir/mybin",
						Path:   binPath,
						Goarch: goarch,
						Goos:   goos,
						Goarm:  goarm,
						Type:   artifact.Binary,
						Extra: map[string]any{
							artifact.ExtraID: "default",
						},
					})
					ctx.Artifacts.Add(&artifact.Artifact{
						Name:   "foo.h",
						Path:   foohPath,
						Goarch: goarch,
						Goos:   goos,
						Goarm:  goarm,
						Type:   artifact.Header,
						Extra: map[string]any{
							artifact.ExtraID: "lib1",
						},
					})
					ctx.Artifacts.Add(&artifact.Artifact{
						Name:   "foo.so",
						Path:   foosoPath,
						Goarch: goarch,
						Goos:   goos,
						Goarm:  goarm,
						Type:   artifact.CShared,
						Extra: map[string]any{
							artifact.ExtraID: "lib2",
						},
					})
					ctx.Artifacts.Add(&artifact.Artifact{
						Name:   "foo.a",
						Path:   fooaPath,
						Goarch: goarch,
						Goos:   goos,
						Goarm:  goarm,
						Type:   artifact.CArchive,
						Extra: map[string]any{
							artifact.ExtraID: "lib3",
						},
					})
				}
			case "amd64":
				// v5 is invalid, filtered out in tests
				for _, goamd64 := range []string{"v1", "v2", "v3", "v4", "v5"} {
					ctx.Artifacts.Add(&artifact.Artifact{
						Name:    "subdir/mybin",
						Path:    binPath,
						Goarch:  goarch,
						Goos:    goos,
						Goamd64: goamd64,
						Type:    artifact.Binary,
						Extra: map[string]any{
							artifact.ExtraID: "default",
						},
					})
					ctx.Artifacts.Add(&artifact.Artifact{
						Name:    "foo.h",
						Path:    foohPath,
						Goarch:  goarch,
						Goos:    goos,
						Goamd64: goamd64,
						Type:    artifact.Header,
						Extra: map[string]any{
							artifact.ExtraID: "lib1",
						},
					})
					ctx.Artifacts.Add(&artifact.Artifact{
						Name:    "foo.so",
						Path:    foosoPath,
						Goarch:  goarch,
						Goos:    goos,
						Goamd64: goamd64,
						Type:    artifact.CShared,
						Extra: map[string]any{
							artifact.ExtraID: "lib2",
						},
					})
					ctx.Artifacts.Add(&artifact.Artifact{
						Name:    "foo.a",
						Path:    fooaPath,
						Goarch:  goarch,
						Goos:    goos,
						Goamd64: goamd64,
						Type:    artifact.CArchive,
						Extra: map[string]any{
							artifact.ExtraID: "lib3",
						},
					})
				}
			case "mips":
				for _, gomips := range []string{"softfloat", "hardfloat"} {
					ctx.Artifacts.Add(&artifact.Artifact{
						Name:   "subdir/mybin",
						Path:   binPath,
						Goarch: goarch,
						Goos:   goos,
						Gomips: gomips,
						Type:   artifact.Binary,
						Extra: map[string]any{
							artifact.ExtraID: "default",
						},
					})
					ctx.Artifacts.Add(&artifact.Artifact{
						Name:   "foo.h",
						Path:   foohPath,
						Goarch: goarch,
						Goos:   goos,
						Gomips: gomips,
						Type:   artifact.Header,
						Extra: map[string]any{
							artifact.ExtraID: "lib1",
						},
					})
					ctx.Artifacts.Add(&artifact.Artifact{
						Name:   "foo.so",
						Path:   foosoPath,
						Goarch: goarch,
						Goos:   goos,
						Gomips: gomips,
						Type:   artifact.CShared,
						Extra: map[string]any{
							artifact.ExtraID: "lib2",
						},
					})
					ctx.Artifacts.Add(&artifact.Artifact{
						Name:   "foo.a",
						Path:   fooaPath,
						Goarch: goarch,
						Goos:   goos,
						Gomips: gomips,
						Type:   artifact.CArchive,
						Extra: map[string]any{
							artifact.ExtraID: "lib3",
						},
					})
				}
			default:
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:   "subdir/mybin",
					Path:   binPath,
					Goarch: goarch,
					Goos:   goos,
					Type:   artifact.Binary,
					Extra: map[string]any{
						artifact.ExtraID: "default",
					},
				})
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:   "foo.h",
					Path:   foohPath,
					Goarch: goarch,
					Goos:   goos,
					Type:   artifact.Header,
					Extra: map[string]any{
						artifact.ExtraID: "lib1",
					},
				})
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:   "foo.so",
					Path:   foosoPath,
					Goarch: goarch,
					Goos:   goos,
					Type:   artifact.CShared,
					Extra: map[string]any{
						artifact.ExtraID: "lib2",
					},
				})
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:   "foo.a",
					Path:   fooaPath,
					Goarch: goarch,
					Goos:   goos,
					Type:   artifact.CArchive,
					Extra: map[string]any{
						artifact.ExtraID: "lib3",
					},
				})
			}
		}
	}
	require.NoError(t, Pipe{}.Run(ctx))
	packages := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()
	require.Len(t, packages, 57)

	for _, pkg := range packages {
		format := pkg.Format()
		require.NotEmpty(t, format)
		arch := pkg.Goarch
		if pkg.Goarm != "" {
			arch += "v" + pkg.Goarm
		}
		if pkg.Goamd64 != "v1" {
			arch += pkg.Goamd64
		}
		if pkg.Gomips != "" {
			arch += "_" + pkg.Gomips
		}

		ext := "." + format
		if format != termuxFormat {
			packager, err := nfpm.Get(format)
			require.NoError(t, err)

			if packager, ok := packager.(nfpm.PackagerWithExtension); ok {
				ext = packager.ConventionalExtension()
			}
		}
		require.Equal(t, ext, pkg.Ext())

		switch pkg.Goos {
		case "linux":
			require.Equal(t, "foo_1.0.0_linux_"+arch+"-10-20"+ext, pkg.Name)
		case "android":
			require.Equal(t, "foo_1.0.0_android_"+arch+"-10-20"+ext, pkg.Name)
		case "aix":
			require.Equal(t, "foo_1.0.0_aix_ppc64-10-20"+ext, pkg.Name)
		default:
			require.Equal(t, "foo_1.0.0_ios_arm64-10-20"+ext, pkg.Name)
		}
		require.Equal(t, "someid", pkg.ID())

		stat, err := os.Stat(pkg.Path)
		require.NoError(t, err)
		require.Equal(t, now.UTC(), stat.ModTime().UTC())

		contents := artifact.MustExtra[files.Contents](*pkg, extraFiles)
		for _, src := range contents {
			require.NotNil(t, src.FileInfo, src.Destination)
			require.Equal(t, now.UTC(), src.FileInfo.MTime.UTC(), src.Destination)
		}

		require.ElementsMatch(t, []string{
			"./testdata/testfile.txt",
			"./testdata/testfile.txt",
			"./testdata/testfile.txt",
			"/etc/nope.conf",
			"./testdata/folder",
			"./testdata/testfile-" + pkg.Goarch + pkg.Goamd64 + pkg.Goarm + pkg.Gomips + ".txt",
			binPath,
			foohPath,
			fooaPath,
			foosoPath,
		}, sources(contents))

		bin := "/usr/bin/subdir/"
		header := "/usr/lib/headers"
		carchive := "/usr/lib/c-archives"
		cshared := "/usr/lib/c-shareds"
		if pkg.Goarch == "amd64" {
			if pkg.Format() == "rpm" {
				header = "/usr/lib_rpm64/headers"
				carchive = "/usr/lib_rpm64/c-archives"
				cshared = "/usr/lib_rpm64/c-shareds"
			} else {
				header = "/usr/lib64/headers"
				carchive = "/usr/lib64/c-archives"
				cshared = "/usr/lib64/c-shareds"
			}
		}
		if format == termuxFormat {
			bin = filepath.Join("/data/data/com.termux/files", bin)
			header = filepath.Join("/data/data/com.termux/files", header)
			cshared = filepath.Join("/data/data/com.termux/files", cshared)
			carchive = filepath.Join("/data/data/com.termux/files", carchive)
		}
		bin = filepath.ToSlash(filepath.Join(bin, "mybin"))
		header = filepath.ToSlash(filepath.Join(header, "foo.h"))
		cshared = filepath.ToSlash(filepath.Join(cshared, "foo.so"))
		carchive = filepath.ToSlash(filepath.Join(carchive, "foo.a"))
		require.ElementsMatch(t, []string{
			"/var/log/foobar",
			"/usr/share/testfile.txt",
			"/etc/mydir",
			"/etc/nope.conf",
			"/etc/nope-rpm.conf",
			"/etc/nope2.conf",
			"/etc/nope3_mybin.conf",
			"/etc/folder",
			bin,
			header,
			carchive,
			cshared,
		}, destinations(artifact.MustExtra[files.Contents](*pkg, extraFiles)))
	}
	require.Len(t, ctx.Config.NFPMs[0].Contents, 8, "should not modify the config file list")
}

func TestSkipOne(t *testing.T) {
	t.Helper()
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	binPath := filepath.ToSlash(filepath.Join(dist, "mybin"))
	require.NoError(t, os.WriteFile(binPath, nil, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		NFPMs: []config.NFPM{
			{
				ID: "this configuration will be ignored as it has no formats",
			},
			{
				Formats: []string{"deb", "rpm"},
			},
		},
	}, testctx.WithVersion("1.0.0"))

	for _, goos := range []string{"linux", "darwin"} {
		for _, goarch := range []string{"amd64", "arm64"} {
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   "subdir/mybin",
				Path:   binPath,
				Goarch: goarch,
				Goos:   goos,
				Type:   artifact.Binary,
			})
		}
	}
	require.NoError(t, Pipe{}.Default(ctx))
	err := Pipe{}.Run(ctx)
	require.True(t, pipe.IsSkip(err), err)

	packages := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()
	require.Len(t, packages, 4)
	for _, pkg := range packages {
		require.NotEmpty(t, pkg.Format())
		require.Contains(t, []string{
			"mybin_1.0.0_linux_arm64.deb",
			"mybin_1.0.0_linux_amd64.deb",
			"mybin_1.0.0_linux_amd64.rpm",
			"mybin_1.0.0_linux_arm64.rpm",
		}, pkg.Name, "package name is not expected")
	}
}

func TestRunPipeConventionalNameTemplate(t *testing.T) {
	t.Parallel()
	t.Run("regular", func(t *testing.T) {
		t.Parallel()
		doTestRunPipeConventionalNameTemplate(t, false)
	})
	t.Run("snapshot", func(t *testing.T) {
		t.Parallel()
		doTestRunPipeConventionalNameTemplate(t, true)
	})
}

func doTestRunPipeConventionalNameTemplate(t *testing.T, snapshot bool) {
	t.Helper()
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	binPath := filepath.ToSlash(filepath.Join(dist, "mybin", "mybin"))
	require.NoError(t, os.WriteFile(binPath, []byte("nope"), 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		NFPMs: []config.NFPM{
			{
				ID:          "someid",
				Builds:      []string{"default"},
				Formats:     []string{"deb", "rpm", "apk", "archlinux", "ipk"},
				Section:     "somesection",
				Priority:    "standard",
				Description: "Some description ",
				License:     "MIT",
				Maintainer:  "me@me",
				Vendor:      "asdf",
				Homepage:    "https://goreleaser.com/",
				Bindir:      "/usr/bin",
				FileNameTemplate: `
						{{- trimsuffix .ConventionalFileName .ConventionalExtension -}}
						{{- if and (eq .Arm "6") (eq .ConventionalExtension ".deb") }}6{{ end -}}
						{{- if and (eq .Arm "6") (eq .ConventionalExtension ".ipk") }}6{{ end -}}
						{{- if not (eq .Amd64 "v1")}}{{ .Amd64 }}{{ end -}}
						{{- with .Mips }}_{{ . }}{{ end -}}
						{{- .ConventionalExtension -}}
					`,
				PackageName: "foo{{ if .IsSnapshot }}-snapshot{{ end }}",
			},
		},
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))

	if snapshot {
		ctx.Snapshot = true
	}
	for _, goos := range []string{"linux", "darwin", "aix"} {
		for _, goarch := range []string{"amd64", "386", "arm64", "arm", "mips", "ppc64", "riscv64"} {
			if goarch == "ppc64" && goos != "aix" {
				continue
			}

			switch goarch {
			case "arm64":
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:    "subdir/mybin",
					Path:    binPath,
					Goarch:  goarch,
					Goos:    goos,
					Goarm64: "v8.0",
					Type:    artifact.Binary,
					Extra: map[string]any{
						artifact.ExtraID: "default",
					},
				})
			case "arm":
				for _, goarm := range []string{"6", "7"} {
					ctx.Artifacts.Add(&artifact.Artifact{
						Name:   "subdir/mybin",
						Path:   binPath,
						Goarch: goarch,
						Goos:   goos,
						Goarm:  goarm,
						Type:   artifact.Binary,
						Extra: map[string]any{
							artifact.ExtraID: "default",
						},
					})
				}
			case "amd64":
				for _, goamd64 := range []string{"v1", "v2", "v3", "v4"} {
					ctx.Artifacts.Add(&artifact.Artifact{
						Name:    "subdir/mybin",
						Path:    binPath,
						Goarch:  goarch,
						Goos:    goos,
						Goamd64: goamd64,
						Type:    artifact.Binary,
						Extra: map[string]any{
							artifact.ExtraID: "default",
						},
					})
				}
			case "mips":
				for _, gomips := range []string{"softfloat", "hardfloat"} {
					ctx.Artifacts.Add(&artifact.Artifact{
						Name:   "subdir/mybin",
						Path:   binPath,
						Goarch: goarch,
						Goos:   goos,
						Gomips: gomips,
						Type:   artifact.Binary,
						Extra: map[string]any{
							artifact.ExtraID: "default",
						},
					})
				}
			case "386":
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:   "subdir/mybin",
					Path:   binPath,
					Goarch: goarch,
					Goos:   goos,
					Go386:  "sse2",
					Type:   artifact.Binary,
					Extra: map[string]any{
						artifact.ExtraID: "default",
					},
				})
			case "riscv64":
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:      "subdir/mybin",
					Path:      binPath,
					Goarch:    goarch,
					Goos:      goos,
					Goriscv64: "rva22u64",
					Type:      artifact.Binary,
					Extra: map[string]any{
						artifact.ExtraID: "default",
					},
				})
			case "ppc64":
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:    "subdir/mybin",
					Path:    binPath,
					Goarch:  goarch,
					Goos:    goos,
					Goppc64: "power9",
					Type:    artifact.Binary,
					Extra: map[string]any{
						artifact.ExtraID: "default",
					},
				})
			default:
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:   "subdir/mybin",
					Path:   binPath,
					Goarch: goarch,
					Goos:   goos,
					Type:   artifact.Binary,
					Extra: map[string]any{
						artifact.ExtraID: "default",
					},
				})
			}
		}
	}
	require.NoError(t, Pipe{}.Run(ctx))
	packages := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()
	require.Len(t, packages, 52)
	prefix := "foo"
	if snapshot {
		prefix += "-snapshot"
	}
	for _, pkg := range packages {
		format := pkg.Format()
		require.NotEmpty(t, format)
		require.Contains(t, []string{
			prefix + "-1.0.0-1.aarch64.rpm",
			prefix + "-1.0.0-1.armv6hl.rpm",
			prefix + "-1.0.0-1.armv7hl.rpm",
			prefix + "-1.0.0-1.i386.rpm",
			prefix + "-1.0.0-1.mips_softfloat.rpm",
			prefix + "-1.0.0-1.mips_hardfloat.rpm",
			prefix + "-1.0.0-1.x86_64.rpm",
			prefix + "-1.0.0-1.x86_64v2.rpm",
			prefix + "-1.0.0-1.x86_64v3.rpm",
			prefix + "-1.0.0-1.x86_64v4.rpm",
			prefix + "-1.0.0-1.ppc.rpm",
			prefix + "_1.0.0_aarch64.apk",
			prefix + "_1.0.0_amd64.deb",
			prefix + "_1.0.0_amd64.ipk",
			prefix + "_1.0.0_amd64v2.deb",
			prefix + "_1.0.0_amd64v2.ipk",
			prefix + "_1.0.0_amd64v3.deb",
			prefix + "_1.0.0_amd64v3.ipk",
			prefix + "_1.0.0_amd64v4.deb",
			prefix + "_1.0.0_amd64v4.ipk",
			prefix + "_1.0.0_arm64.deb",
			prefix + "_1.0.0_arm64.ipk",
			prefix + "_1.0.0_armhf.apk",
			prefix + "_1.0.0_armhf.deb",
			prefix + "_1.0.0_armhf.ipk",
			prefix + "_1.0.0_armhf6.deb",
			prefix + "_1.0.0_armhf6.ipk",
			prefix + "_1.0.0_armv7.apk",
			prefix + "_1.0.0_i386.deb",
			prefix + "_1.0.0_i386.ipk",
			prefix + "_1.0.0_mips_softfloat.apk",
			prefix + "_1.0.0_mips_softfloat.deb",
			prefix + "_1.0.0_mips_softfloat.ipk",
			prefix + "_1.0.0_mips_hardfloat.apk",
			prefix + "_1.0.0_mips_hardfloat.deb",
			prefix + "_1.0.0_mips_hardfloat.ipk",
			prefix + "_1.0.0_x86.apk",
			prefix + "_1.0.0_x86.ipk",
			prefix + "_1.0.0_x86_64.apk",
			prefix + "_1.0.0_x86_64.ipk",
			prefix + "_1.0.0_x86_64v2.apk",
			prefix + "_1.0.0_x86_64v2.ipk",
			prefix + "_1.0.0_x86_64v3.apk",
			prefix + "_1.0.0_x86_64v3.ipk",
			prefix + "_1.0.0_x86_64v4.apk",
			prefix + "_1.0.0_x86_64v4.ipk",
			prefix + "-1.0.0-1-aarch64.pkg.tar.zst",
			prefix + "-1.0.0-1-armv6h.pkg.tar.zst",
			prefix + "-1.0.0-1-armv7h.pkg.tar.zst",
			prefix + "-1.0.0-1-i686.pkg.tar.zst",
			prefix + "-1.0.0-1-x86_64.pkg.tar.zst",
			prefix + "-1.0.0-1-x86_64v2.pkg.tar.zst",
			prefix + "-1.0.0-1-x86_64v3.pkg.tar.zst",
			prefix + "-1.0.0-1-x86_64v4.pkg.tar.zst",
			prefix + "-1.0.0-1-mips_softfloat.pkg.tar.zst",
			prefix + "-1.0.0-1-mips_hardfloat.pkg.tar.zst",
			prefix + "-1.0.0-1-riscv64.pkg.tar.zst",
			prefix + "_1.0.0_riscv64.apk",
			prefix + "-1.0.0-1.riscv64.rpm",
			prefix + "_1.0.0_riscv64_generic.ipk",
			prefix + "_1.0.0_riscv64.deb",
		}, pkg.Name, "package name is not expected")
		require.Equal(t, "someid", pkg.ID())
		require.ElementsMatch(t, []string{binPath}, sources(artifact.MustExtra[files.Contents](*pkg, extraFiles)))
		require.ElementsMatch(t, []string{"/usr/bin/subdir/mybin"}, destinations(artifact.MustExtra[files.Contents](*pkg, extraFiles)))
	}
}

func TestInvalidTemplate(t *testing.T) {
	makeCtx := func() *context.Context {
		ctx := testctx.WrapWithCfg(t.Context(),
			config.Project{
				ProjectName: "test",
				NFPMs: []config.NFPM{
					{
						Formats: []string{"deb"},
						Builds:  []string{"default"},
					},
				},
			},
			testctx.WithVersion("1.2.3"))

		ctx.Artifacts.Add(&artifact.Artifact{
			Name:   "mybin",
			Goos:   "linux",
			Goarch: "amd64",
			Type:   artifact.Binary,
			Extra: map[string]any{
				artifact.ExtraID: "default",
			},
		})
		return ctx
	}

	t.Run("filename_template", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.NFPMs[0].Meta = true
		ctx.Config.NFPMs[0].NFPMOverridables = config.NFPMOverridables{
			FileNameTemplate: "{{.Foo}",
		}
		require.NoError(t, Pipe{}.Default(ctx))
		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})

	t.Run("source", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.NFPMs[0].NFPMOverridables = config.NFPMOverridables{
			Contents: []config.NFPMContent{
				{
					Source:      "{{ .NOPE_SOURCE }}",
					Destination: "/foo",
				},
			},
		}
		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})

	t.Run("target", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.NFPMs[0].NFPMOverridables = config.NFPMOverridables{
			Contents: []config.NFPMContent{
				{
					Source:      "./testdata/testfile.txt",
					Destination: "{{ .NOPE_TARGET }}",
				},
			},
		}
		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})

	t.Run("description", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.NFPMs[0].Description = "{{ .NOPE_DESC }}"
		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})

	t.Run("maintainer", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.NFPMs[0].Maintainer = "{{ .NOPE_DESC }}"
		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})

	t.Run("homepage", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.NFPMs[0].Homepage = "{{ .NOPE_HOMEPAGE }}"
		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})

	t.Run("deb key file", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.NFPMs[0].Deb.Signature.KeyFile = "{{ .NOPE_KEY_FILE }}"
		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})

	t.Run("rpm key file", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.NFPMs[0].RPM.Signature.KeyFile = "{{ .NOPE_KEY_FILE }}"
		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})

	t.Run("apk key file", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.NFPMs[0].APK.Signature.KeyFile = "{{ .NOPE_KEY_FILE }}"
		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})

	t.Run("apk key name", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.NFPMs[0].APK.Signature.KeyName = "{{ .NOPE_KEY_FILE }}"
		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})

	t.Run("bindir", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.NFPMs[0].Bindir = "/usr/{{ .NOPE }}"
		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})
}

func TestRunPipeInvalidContentsSourceTemplate(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		NFPMs: []config.NFPM{
			{
				PackageName: "foo",
				Contents: []config.NFPMContent{
					{
						Source:      "{{.asdsd}",
						Destination: "testfile",
					},
				},
				Formats: []string{"deb"},
				Builds:  []string{"default"},
			},
		},
	})

	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "mybin",
		Goos:   "linux",
		Goarch: "amd64",
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraID: "default",
		},
	})
	testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
}

func TestRunPipeInvalidContentMTimeReportsCorrectValue(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		NFPMs: []config.NFPM{
			{
				// top-level MTime is empty, so the bug would show an empty
				// value in the error instead of the actual invalid value.
				PackageName: "foo",
				Contents: []config.NFPMContent{
					{
						Source:      "./testdata/testfile.txt",
						Destination: "/usr/share/testfile.txt",
						FileInfo: config.FileInfo{
							MTime: "not-a-date",
						},
					},
				},
				Formats: []string{"deb"},
				Builds:  []string{"default"},
			},
		},
	})

	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "mybin",
		Path:   "/does/not/matter",
		Goos:   "linux",
		Goarch: "amd64",
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraID: "default",
		},
	})
	err := Pipe{}.Run(ctx)
	require.Error(t, err)
	require.ErrorContains(t, err, "failed to parse not-a-date:")
}

func TestNoBuildsFound(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		NFPMs: []config.NFPM{
			{
				Formats: []string{"deb"},
				IDs:     []string{"nope"},
			},
		},
	})

	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "mybin",
		Goos:   "linux",
		Goarch: "amd64",
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraID: "default",
		},
	})
	require.EqualError(t, Pipe{}.Run(ctx), `no linux binaries found`)
}

func TestCreateFileDoesntExist(t *testing.T) {
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        dist,
		ProjectName: "asd",
		NFPMs: []config.NFPM{
			{
				Formats:     []string{"deb", "rpm", "ipk"},
				Builds:      []string{"default"},
				PackageName: "foo",
				Contents: []config.NFPMContent{
					{
						Source:      "testdata/testfile.txt",
						Destination: "/var/lib/test/testfile.txt",
					},
				},
			},
		},
	}, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))

	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "mybin",
		Path:   filepath.Join(dist, "mybin", "mybin"),
		Goos:   "linux",
		Goarch: "amd64",
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraID: "default",
		},
	})
	require.Contains(t, Pipe{}.Run(ctx).Error(), `dist/mybin/mybin": file does not exist`)
}

func TestInvalidConfig(t *testing.T) {
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		NFPMs: []config.NFPM{
			{
				Formats: []string{"deb"},
				Builds:  []string{"default"},
			},
		},
	}, testctx.WithCurrentTag("v1.2.3"), testctx.WithVersion("1.2.3"))

	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "mybin",
		Path:   filepath.Join(dist, "mybin", "mybin"),
		Goos:   "linux",
		Goarch: "amd64",
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraID: "default",
		},
	})
	require.Contains(t, Pipe{}.Run(ctx).Error(), `package name must be provided`)
}

func TestDefault(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foobar",
		NFPMs: []config.NFPM{
			{},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, "/usr/bin", ctx.Config.NFPMs[0].Bindir)
	require.Empty(t, ctx.Config.NFPMs[0].Builds)
	require.Equal(t, defaultNameTemplate, ctx.Config.NFPMs[0].FileNameTemplate)
	require.Equal(t, ctx.Config.ProjectName, ctx.Config.NFPMs[0].PackageName)
}

func TestDefaultSet(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		NFPMs: []config.NFPM{
			{
				Builds:           []string{"foo"},
				Bindir:           "/bin",
				FileNameTemplate: "foo",
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, "/bin", ctx.Config.NFPMs[0].Bindir)
	require.Equal(t, "foo", ctx.Config.NFPMs[0].FileNameTemplate)
	require.Equal(t, []string{"foo"}, ctx.Config.NFPMs[0].Builds)
	require.Equal(t, config.NFPMRPMScripts{}, ctx.Config.NFPMs[0].RPM.Scripts)
}

func TestOverrides(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		NFPMs: []config.NFPM{
			{
				Bindir:           "/bin",
				FileNameTemplate: "foo",
				Overrides: map[string]config.NFPMOverridables{
					"deb": {
						FileNameTemplate: "bar",
					},
				},
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	merged, err := mergeOverrides(ctx.Config.NFPMs[0], "deb")
	require.NoError(t, err)
	require.Equal(t, "/bin", ctx.Config.NFPMs[0].Bindir)
	require.Equal(t, "foo", ctx.Config.NFPMs[0].FileNameTemplate)
	require.Equal(t, "bar", ctx.Config.NFPMs[0].Overrides["deb"].FileNameTemplate)
	require.Equal(t, "bar", merged.FileNameTemplate)
}

func TestDebSpecificConfig(t *testing.T) {
	setupContext := func(tb testing.TB) *context.Context {
		tb.Helper()
		folder := t.TempDir()
		dist := filepath.Join(folder, "dist")
		require.NoError(t, os.Mkdir(dist, 0o755))
		require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
		binPath := filepath.Join(dist, "mybin", "mybin")
		f, err := os.Create(binPath)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			ProjectName: "mybin",
			Dist:        dist,
			NFPMs: []config.NFPM{
				{
					ID:               "someid",
					Builds:           []string{"default"},
					Formats:          []string{"deb"},
					Maintainer:       "foo",
					PackageName:      "foo",
					FileNameTemplate: "{{ .ConventionalFileName }}",
					Contents: []config.NFPMContent{
						{
							Source:      "testdata/testfile.txt",
							Destination: "/usr/share/testfile.txt",
						},
					},
					Deb: config.NFPMDeb{
						Signature: config.NFPMDebSignature{
							KeyFile: "./testdata/privkey.gpg",
						},
					},
				},
			},
		}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))

		for _, goos := range []string{"linux", "darwin", "android"} {
			for _, goarch := range []string{"amd64", "386"} {
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:   "mybin",
					Path:   binPath,
					Goarch: goarch,
					Goos:   goos,
					Type:   artifact.Binary,
					Extra: map[string]any{
						artifact.ExtraID: "default",
					},
				})
			}
		}
		return ctx
	}

	t.Run("no passphrase set", func(t *testing.T) {
		require.Contains(
			t,
			Pipe{}.Run(setupContext(t)).Error(),
			`key is encrypted but no passphrase was provided`,
		)
	})

	t.Run("global passphrase set", func(t *testing.T) {
		ctx := setupContext(t)
		ctx.Env = map[string]string{
			"NFPM_PASSPHRASE": "hunter2",
		}
		require.NoError(t, Pipe{}.Run(ctx))
	})

	t.Run("general passphrase set", func(t *testing.T) {
		ctx := setupContext(t)
		ctx.Env = map[string]string{
			"NFPM_SOMEID_PASSPHRASE": "hunter2",
		}
		require.NoError(t, Pipe{}.Run(ctx))
	})

	t.Run("packager specific passphrase set", func(t *testing.T) {
		ctx := setupContext(t)
		ctx.Env = map[string]string{
			"NFPM_SOMEID_DEB_PASSPHRASE": "hunter2",
		}
		require.NoError(t, Pipe{}.Run(ctx))
	})

	t.Run("lintian", func(t *testing.T) {
		ctx := setupContext(t)
		ctx.Parallelism = 100
		ctx.Config.NFPMs[0].Deb.Signature = config.NFPMDebSignature{}
		ctx.Config.NFPMs[0].Deb.Lintian = []string{
			"statically-linked-binary",
			"changelog-file-missing-in-native-package",
		}
		ctx.Config.NFPMs[0].Formats = []string{"apk", "rpm", "deb", "termux.deb", "ipk"}
		ctx.Config.NFPMs[0].FileNameTemplate = "{{ .ConventionalFileName }}"

		require.NoError(t, Pipe{}.Run(ctx))
		for _, format := range []string{"apk", "rpm", "ipk"} {
			require.NoDirExists(t, filepath.Join(ctx.Config.Dist, format))
		}
		require.DirExists(t, filepath.Join(ctx.Config.Dist, "deb"))
		for _, goarch := range []string{"amd64", "386"} {
			bts, err := os.ReadFile(filepath.Join(ctx.Config.Dist, "deb", "foo_"+goarch, "lintian"))
			require.NoError(t, err)
			require.Equal(t, "foo: statically-linked-binary\nfoo: changelog-file-missing-in-native-package", string(bts))
		}
		packages := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).Filter(artifact.ByFormat("deb")).List()
		require.Len(t, packages, 2)
		for _, pkg := range packages {
			require.Equal(t, "foo: statically-linked-binary\nfoo: changelog-file-missing-in-native-package", debDataFile(t, pkg.Path, "usr/share/lintian/overrides/foo"))
		}
		require.DirExists(t, filepath.Join(ctx.Config.Dist, "termux.deb"))
		for _, goarch := range []string{"x86_64", "i686"} {
			bts, err := os.ReadFile(filepath.Join(ctx.Config.Dist, "termux.deb", "foo_"+goarch, "lintian"))
			require.NoError(t, err)
			require.Equal(t, "foo: statically-linked-binary\nfoo: changelog-file-missing-in-native-package", string(bts))
		}
	})

	t.Run("lintian override only", func(t *testing.T) {
		ctx := setupContext(t)
		ctx.Config.NFPMs[0].Deb.Signature = config.NFPMDebSignature{}
		ctx.Config.NFPMs[0].Overrides = map[string]config.NFPMOverridables{
			"deb": {
				Deb: config.NFPMDeb{
					Lintian: []string{"statically-linked-binary"},
				},
			},
		}
		ctx.Config.NFPMs[0].FileNameTemplate = "{{ .ConventionalFileName }}"

		require.NoError(t, Pipe{}.Run(ctx))
		packages := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).Filter(artifact.ByFormat("deb")).List()
		require.Len(t, packages, 2)
		for _, pkg := range packages {
			require.Equal(t, "foo: statically-linked-binary", debDataFile(t, pkg.Path, "usr/share/lintian/overrides/foo"))
		}
	})

	t.Run("lintian override replaces top level", func(t *testing.T) {
		ctx := setupContext(t)
		ctx.Config.NFPMs[0].Deb.Signature = config.NFPMDebSignature{}
		ctx.Config.NFPMs[0].Deb.Lintian = []string{"statically-linked-binary"}
		ctx.Config.NFPMs[0].Overrides = map[string]config.NFPMOverridables{
			"deb": {
				Deb: config.NFPMDeb{
					Lintian: []string{"no-manual-page"},
				},
			},
		}
		ctx.Config.NFPMs[0].FileNameTemplate = "{{ .ConventionalFileName }}"

		require.NoError(t, Pipe{}.Run(ctx))
		packages := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).Filter(artifact.ByFormat("deb")).List()
		require.Len(t, packages, 2)
		for _, pkg := range packages {
			require.Equal(t, "foo: no-manual-page", debDataFile(t, pkg.Path, "usr/share/lintian/overrides/foo"))
		}
	})

	t.Run("lintian no debs", func(t *testing.T) {
		ctx := setupContext(t)
		ctx.Parallelism = 100
		ctx.Config.NFPMs[0].Deb.Signature = config.NFPMDebSignature{}
		ctx.Config.NFPMs[0].Deb.Lintian = []string{
			"statically-linked-binary",
			"changelog-file-missing-in-native-package",
		}
		ctx.Config.NFPMs[0].Formats = []string{"apk", "rpm", "ipk"}

		require.NoError(t, Pipe{}.Run(ctx))
		for _, format := range []string{"deb", "termux.deb"} {
			require.NoDirExists(t, filepath.Join(ctx.Config.Dist, format))
		}
	})
}

func TestRPMSpecificConfig(t *testing.T) {
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	binPath := filepath.Join(dist, "mybin", "mybin")
	f, err := os.Create(binPath)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		NFPMs: []config.NFPM{
			{
				ID:               "someid",
				Builds:           []string{"default"},
				Formats:          []string{"rpm"},
				PackageName:      "foo",
				FileNameTemplate: "{{ .ConventionalFileName }}",
				Contents: []config.NFPMContent{
					{
						Source:      "testdata/testfile.txt",
						Destination: "/usr/share/testfile.txt",
					},
				},
				RPM: config.NFPMRPM{
					Signature: config.NFPMRPMSignature{
						KeyFile: "./testdata/privkey.gpg",
					},
				},
			},
		},
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))

	for _, goos := range []string{"linux", "darwin"} {
		for _, goarch := range []string{"amd64", "386"} {
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   "mybin",
				Path:   binPath,
				Goarch: goarch,
				Goos:   goos,
				Type:   artifact.Binary,
				Extra: map[string]any{
					artifact.ExtraID: "default",
				},
			})
		}
	}

	t.Run("no passphrase set", func(t *testing.T) {
		require.Contains(
			t,
			Pipe{}.Run(ctx).Error(),
			`key is encrypted but no passphrase was provided`,
		)
	})

	t.Run("general passphrase set", func(t *testing.T) {
		ctx.Config.NFPMs[0].FileNameTemplate = defaultNameTemplate + "-general"
		ctx.Env = map[string]string{
			"NFPM_SOMEID_PASSPHRASE": "hunter2",
		}
		require.NoError(t, Pipe{}.Run(ctx))
	})

	t.Run("packager specific passphrase set", func(t *testing.T) {
		ctx.Config.NFPMs[0].FileNameTemplate = defaultNameTemplate + "-specific"
		ctx.Env = map[string]string{
			"NFPM_SOMEID_RPM_PASSPHRASE": "hunter2",
		}
		require.NoError(t, Pipe{}.Run(ctx))
	})
}

func TestRPMSpecificScriptsConfig(t *testing.T) {
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	binPath := filepath.Join(dist, "mybin", "mybin")
	f, err := os.Create(binPath)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		NFPMs: []config.NFPM{
			{
				ID:               "someid",
				Builds:           []string{"default"},
				Formats:          []string{"rpm"},
				PackageName:      "foo",
				FileNameTemplate: "{{ .ConventionalFileName }}",
				RPM: config.NFPMRPM{
					Scripts: config.NFPMRPMScripts{
						PreTrans:  "/does/not/exist_pretrans.sh",
						PostTrans: "/does/not/exist_posttrans.sh",
					},
				},
			},
		},
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))

	for _, goos := range []string{"linux", "darwin"} {
		for _, goarch := range []string{"amd64", "386"} {
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   "mybin",
				Path:   binPath,
				Goarch: goarch,
				Goos:   goos,
				Type:   artifact.Binary,
				Extra: map[string]any{
					artifact.ExtraID: "default",
				},
			})
		}
	}

	t.Run("PreTrans script file does not exist", func(t *testing.T) {
		ctx.Config.NFPMs[0].FileNameTemplate = defaultNameTemplate + "-pretrans"
		require.ErrorIs(t, Pipe{}.Run(ctx), os.ErrNotExist)
	})

	t.Run("PostTrans script file does not exist", func(t *testing.T) {
		ctx.Config.NFPMs[0].FileNameTemplate = defaultNameTemplate + "-posttrans"
		ctx.Config.NFPMs[0].RPM.Scripts.PreTrans = "testdata/testfile.txt"
		require.ErrorIs(t, Pipe{}.Run(ctx), os.ErrNotExist)
	})

	t.Run("pretrans and posttrans scriptlets set", func(t *testing.T) {
		ctx.Config.NFPMs[0].FileNameTemplate = defaultNameTemplate + "-success"
		ctx.Config.NFPMs[0].RPM.Scripts.PreTrans = "testdata/testfile.txt"
		ctx.Config.NFPMs[0].RPM.Scripts.PostTrans = "testdata/testfile.txt"

		require.NoError(t, Pipe{}.Run(ctx))
	})
}

func TestAPKSpecificConfig(t *testing.T) {
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	binPath := filepath.Join(dist, "mybin", "mybin")
	f, err := os.Create(binPath)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		NFPMs: []config.NFPM{
			{
				ID:               "someid",
				Maintainer:       "me@me",
				Builds:           []string{"default"},
				Formats:          []string{"apk"},
				PackageName:      "foo",
				FileNameTemplate: "{{ .ConventionalFileName }}",
				Contents: []config.NFPMContent{
					{
						Source:      "testdata/testfile.txt",
						Destination: "/usr/share/testfile.txt",
					},
				},
				APK: config.NFPMAPK{
					Signature: config.NFPMAPKSignature{
						KeyFile: "./testdata/rsa.priv",
					},
				},
			},
		},
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))

	for _, goos := range []string{"linux", "darwin"} {
		for _, goarch := range []string{"amd64", "386"} {
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   "mybin",
				Path:   binPath,
				Goarch: goarch,
				Goos:   goos,
				Type:   artifact.Binary,
				Extra: map[string]any{
					artifact.ExtraID: "default",
				},
			})
		}
	}

	t.Run("no passphrase set", func(t *testing.T) {
		require.Contains(
			t,
			Pipe{}.Run(ctx).Error(),
			`key is encrypted but no passphrase was provided`,
		)
	})

	t.Run("general passphrase set", func(t *testing.T) {
		ctx.Config.NFPMs[0].FileNameTemplate = defaultNameTemplate + "-general"
		ctx.Env = map[string]string{
			"NFPM_SOMEID_PASSPHRASE": "hunter2",
		}
		require.NoError(t, Pipe{}.Run(ctx))
	})

	t.Run("packager specific passphrase set", func(t *testing.T) {
		ctx.Config.NFPMs[0].FileNameTemplate = defaultNameTemplate + "-specific"
		ctx.Env = map[string]string{
			"NFPM_SOMEID_APK_PASSPHRASE": "hunter2",
		}
		require.NoError(t, Pipe{}.Run(ctx))
	})
}

func TestAPKSpecificScriptsConfig(t *testing.T) {
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	binPath := filepath.Join(dist, "mybin", "mybin")
	f, err := os.Create(binPath)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	scripts := config.NFPMAPKScripts{
		PreUpgrade:  "/does/not/exist_preupgrade.sh",
		PostUpgrade: "/does/not/exist_postupgrade.sh",
	}
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		NFPMs: []config.NFPM{
			{
				ID:               "someid",
				Maintainer:       "me@me",
				Builds:           []string{"default"},
				Formats:          []string{"apk"},
				PackageName:      "foo",
				FileNameTemplate: "{{ .ConventionalFileName }}",
				Contents: []config.NFPMContent{
					{
						Source:      "testdata/testfile.txt",
						Destination: "/usr/share/testfile.txt",
					},
				},
				APK: config.NFPMAPK{
					Scripts: scripts,
				},
			},
		},
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))

	for _, goos := range []string{"linux", "darwin"} {
		for _, goarch := range []string{"amd64", "386"} {
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   "mybin",
				Path:   binPath,
				Goarch: goarch,
				Goos:   goos,
				Type:   artifact.Binary,
				Extra: map[string]any{
					artifact.ExtraID: "default",
				},
			})
		}
	}

	t.Run("PreUpgrade script file does not exist", func(t *testing.T) {
		ctx.Config.NFPMs[0].FileNameTemplate = defaultNameTemplate + "-preupgrade"
		ctx.Config.NFPMs[0].APK.Scripts = scripts
		ctx.Config.NFPMs[0].APK.Scripts.PostUpgrade = "testdata/testfile.txt"
		require.ErrorIs(t, Pipe{}.Run(ctx), os.ErrNotExist)
	})

	t.Run("PostUpgrade script file does not exist", func(t *testing.T) {
		ctx.Config.NFPMs[0].FileNameTemplate = defaultNameTemplate + "-postupgrade"
		ctx.Config.NFPMs[0].APK.Scripts = scripts
		ctx.Config.NFPMs[0].APK.Scripts.PreUpgrade = "testdata/testfile.txt"
		require.ErrorIs(t, Pipe{}.Run(ctx), os.ErrNotExist)
	})

	t.Run("preupgrade and postupgrade scriptlets set", func(t *testing.T) {
		ctx.Config.NFPMs[0].FileNameTemplate = defaultNameTemplate + "-success"
		ctx.Config.NFPMs[0].APK.Scripts.PreUpgrade = "testdata/testfile.txt"
		ctx.Config.NFPMs[0].APK.Scripts.PostUpgrade = "testdata/testfile.txt"

		require.NoError(t, Pipe{}.Run(ctx))
	})
}

func TestExtIsConventionalExtension(t *testing.T) {
	dist := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	binPath := filepath.Join(dist, "mybin", "mybin")
	require.NoError(t, os.WriteFile(binPath, []byte("fake binary"), 0o755))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        dist,
		ProjectName: "mybin",
		NFPMs: []config.NFPM{
			{
				ID:         "someid",
				Maintainer: "me",
				Formats:    []string{"archlinux", "rpm", "deb", "termux.deb"},
			},
		},
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))
	for _, goos := range []string{"linux", "android"} {
		ctx.Artifacts.Add(&artifact.Artifact{
			Name:   "mybin",
			Path:   binPath,
			Goarch: "amd64",
			Goos:   goos,
			Type:   artifact.Binary,
			Extra: map[string]any{
				artifact.ExtraID: "default",
			},
		})
	}

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Run(ctx))

	got := map[string]string{}
	for _, pkg := range ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List() {
		got[pkg.Format()] = pkg.Ext()
	}
	require.Equal(t, map[string]string{
		"archlinux":  ".pkg.tar.zst",
		"rpm":        ".rpm",
		"deb":        ".deb",
		"termux.deb": ".termux.deb",
	}, got)

	// the Ext extra field is what `ByExt` (e.g. uploads.exts) filters on, so
	// it must match the actual file extension.
	require.Len(t, ctx.Artifacts.Filter(artifact.ByExt("pkg.tar.zst")).List(), 1)
}

func TestRunPipeCollidingPackageFileName(t *testing.T) {
	ctx, payloads := setupMIPSPackageContext(t, "{{ .ConventionalFileName }}")
	ctx.Parallelism = 1

	err := Pipe{}.Run(ctx)
	require.ErrorIs(t, err, os.ErrExist)
	require.Contains(t, err.Error(), "foo_1.2.3_mips.deb")

	packages := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()
	require.Len(t, packages, 1)
	pkg := packages[0]
	require.Equal(t, payloads[pkg.Gomips], debDataFile(t, pkg.Path, "usr/bin/mybin"))
}

func TestRunPipeDistinctPackageFileNames(t *testing.T) {
	ctx, payloads := setupMIPSPackageContext(t, "")
	ctx.Parallelism = 1

	require.NoError(t, Pipe{}.Run(ctx))

	packages := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()
	require.Len(t, packages, 2)
	got := map[string]string{}
	paths := map[string]string{}
	for _, pkg := range packages {
		got[pkg.Gomips] = debDataFile(t, pkg.Path, "usr/bin/mybin")
		paths[pkg.Path] = pkg.Gomips
	}
	require.Equal(t, payloads, got)
	require.Len(t, paths, 2)
}

func TestOverridesVersionFields(t *testing.T) {
	dist := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	binPath := filepath.Join(dist, "mybin", "mybin")
	require.NoError(t, os.WriteFile(binPath, []byte("fake binary"), 0o755))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        dist,
		ProjectName: "mybin",
		NFPMs: []config.NFPM{
			{
				ID:         "someid",
				Maintainer: "me",
				Formats:    []string{"deb", "rpm"},
				FileNameTemplate: "{{ .PackageName }}_e{{ .Epoch }}_r{{ .Release }}_" +
					"{{ trimsuffix .ConventionalFileName .ConventionalExtension }}",
				PackageName:     "mybin",
				Epoch:           "1",
				Release:         "1",
				Prerelease:      "alpha1",
				VersionMetadata: "top",
				Overrides: map[string]config.NFPMOverridables{
					"rpm": {
						PackageName:     "mybin-rpm",
						Epoch:           "7",
						Release:         "9",
						Prerelease:      "beta1",
						VersionMetadata: "git",
					},
				},
			},
		},
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "mybin",
		Path:   binPath,
		Goarch: "amd64",
		Goos:   "linux",
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraID: "default",
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Run(ctx))

	// .PackageName, .Epoch and .Release come from the template fields, while
	// the conventional file name is built by nfpm out of the package name,
	// prerelease, version metadata and release.
	got := map[string]string{}
	for _, pkg := range ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List() {
		got[pkg.Format()] = pkg.Name
	}
	require.Equal(t, map[string]string{
		"deb": "mybin_e1_r1_mybin_1.0.0~alpha1+top-1_amd64.deb",
		"rpm": "mybin-rpm_e7_r9_mybin-rpm-1.0.0~beta1+git-9.x86_64.rpm",
	}, got)
}

func TestIPKSpecificConfig(t *testing.T) {
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	binPath := filepath.Join(dist, "mybin", "mybin")
	f, err := os.Create(binPath)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		NFPMs: []config.NFPM{
			{
				ID:               "someid",
				Maintainer:       "me@me",
				Builds:           []string{"default"},
				Formats:          []string{"ipk"},
				PackageName:      "foo",
				FileNameTemplate: "{{ .ConventionalFileName }}",
				Contents: []config.NFPMContent{
					{
						Source:      "testdata/testfile.txt",
						Destination: "/usr/share/testfile.txt",
					},
				},
				IPK: config.NFPMIPK{
					ABIVersion: "1.0",
					Alternatives: []config.NFPMIPKAlternative{
						{
							Priority: 100,
							Target:   "/usr/bin/mybin",
							LinkName: "/usr/bin/myaltbin",
						},
					},
					AutoInstalled: true,
					Essential:     true,
					Predepends:    []string{"libc"},
					Tags:          []string{"foo", "bar"},
					Fields: map[string]string{
						"CustomField": "customValue",
					},
				},
			},
		},
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))

	for _, goos := range []string{"linux", "darwin"} {
		for _, goarch := range []string{"amd64", "386"} {
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   "mybin",
				Path:   binPath,
				Goarch: goarch,
				Goos:   goos,
				Type:   artifact.Binary,
				Extra: map[string]any{
					artifact.ExtraID: "default",
				},
			})
		}
	}

	t.Run("everything is fine", func(t *testing.T) {
		require.NoError(t, Pipe{}.Run(ctx))
		ipks := ctx.Artifacts.
			Filter(artifact.ByExt("ipk")).
			List()
		require.Len(t, ipks, 2)
	})
}

func TestSeveralNFPMsWithTheSameID(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		NFPMs: []config.NFPM{
			{
				ID: "a",
			},
			{
				ID: "a",
			},
		},
	})

	require.EqualError(t, Pipe{}.Default(ctx), "found 2 nfpms with the ID 'a', please fix your config")
}

func TestMeta(t *testing.T) {
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	binPath := filepath.Join(dist, "mybin", "mybin")
	f, err := os.Create(binPath)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		NFPMs: []config.NFPM{
			{
				ID:               "someid",
				Bindir:           "/usr/bin",
				Builds:           []string{"default"},
				Formats:          []string{"deb", "rpm"},
				Section:          "somesection",
				Priority:         "standard",
				Description:      "Some description",
				License:          "MIT",
				Maintainer:       "me@me",
				Vendor:           "asdf",
				Homepage:         "https://goreleaser.github.io",
				Meta:             true,
				FileNameTemplate: defaultNameTemplate + "-{{ .Release }}-{{ .Epoch }}",
				PackageName:      "foo",
				Dependencies:     []string{"make"},
				Recommends:       []string{"svn"},
				Suggests:         []string{"bzr"},
				Replaces:         []string{"fish"},
				Conflicts:        []string{"git"},
				Release:          "10",
				Epoch:            "20",
				Contents: []config.NFPMContent{
					{
						Source:      "testdata/testfile.txt",
						Destination: "/usr/share/testfile.txt",
					},
					{
						Source:      "./testdata/testfile.txt",
						Destination: "/etc/nope.conf",
						Type:        "config",
					},
					{
						Source:      "./testdata/testfile.txt",
						Destination: "/etc/nope-rpm.conf",
						Type:        "config",
						Packager:    "rpm",
					},
					{
						Destination: "/var/log/foobar",
						Type:        "dir",
					},
				},
			},
		},
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))

	for _, goos := range []string{"linux", "darwin"} {
		for _, goarch := range []string{"amd64", "386"} {
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   "mybin",
				Path:   binPath,
				Goarch: goarch,
				Goos:   goos,
				Type:   artifact.Binary,
				Extra: map[string]any{
					artifact.ExtraID: "default",
				},
			})
		}
	}
	require.NoError(t, Pipe{}.Run(ctx))
	packages := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()
	require.Len(t, packages, 2)
	for _, pkg := range packages {
		format := pkg.Format()
		require.NotEmpty(t, format)
		require.Equal(t, pkg.Name, "foo_1.0.0_linux_all-10-20."+format)
		require.Equal(t, "someid", pkg.ID())
		require.Equal(t, "all", pkg.Goarch)
		require.Equal(t, "linux", pkg.Goos)
		require.ElementsMatch(t, []string{
			"/var/log/foobar",
			"/usr/share/testfile.txt",
			"/etc/nope.conf",
			"/etc/nope-rpm.conf",
		}, destinations(artifact.MustExtra[files.Contents](*pkg, extraFiles)))
	}

	require.Len(t, ctx.Config.NFPMs[0].Contents, 4, "should not modify the config file list")
}

func TestMetaNoBinaries(t *testing.T) {
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "testpkg",
		Dist:        dist,
		NFPMs: []config.NFPM{
			{
				ID:          "someid",
				Bindir:      "/usr/bin",
				Formats:     []string{"deb", "rpm"},
				Description: "Some description",
				License:     "MIT",
				Maintainer:  "me@me",
				Vendor:      "asdf",
				Homepage:    "https://goreleaser.github.io",
				Meta:        true,
				PackageName: "foo",
				Contents: []config.NFPMContent{
					{
						Source:      "testdata/testfile.txt",
						Destination: "/usr/share/testfile.txt",
					},
					{
						Destination: "/var/log/foobar",
						Type:        "dir",
					},
				},
			},
		},
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))

	require.NoError(t, Pipe{}.Run(ctx))
	packages := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()
	require.Len(t, packages, 2)
	for _, pkg := range packages {
		format := pkg.Format()
		require.NotEmpty(t, format)
		require.Equal(t, "someid", pkg.ID())
		require.Equal(t, "all", pkg.Goarch)
		require.Equal(t, "linux", pkg.Goos)
		require.ElementsMatch(t, []string{
			"/var/log/foobar",
			"/usr/share/testfile.txt",
		}, destinations(artifact.MustExtra[files.Contents](*pkg, extraFiles)))
	}
}

func TestSkipSign(t *testing.T) {
	setupContext := func(tb testing.TB) *context.Context {
		tb.Helper()
		folder := t.TempDir()
		dist := filepath.Join(folder, "dist")
		require.NoError(tb, os.Mkdir(dist, 0o755))
		require.NoError(tb, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
		binPath := filepath.Join(dist, "mybin", "mybin")
		f, err := os.Create(binPath)
		require.NoError(tb, err)
		require.NoError(tb, f.Close())
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			ProjectName: "mybin",
			Dist:        dist,
			NFPMs: []config.NFPM{
				{
					ID:               "someid",
					Builds:           []string{"default"},
					Formats:          []string{"deb", "rpm", "apk"},
					PackageName:      "foo",
					FileNameTemplate: defaultNameTemplate,
					Contents: []config.NFPMContent{
						{
							Source:      "testdata/testfile.txt",
							Destination: "/usr/share/testfile.txt",
						},
					},
					Deb: config.NFPMDeb{
						Signature: config.NFPMDebSignature{
							KeyFile: "/does/not/exist.gpg",
						},
					},
					RPM: config.NFPMRPM{
						Signature: config.NFPMRPMSignature{
							KeyFile: "/does/not/exist.gpg",
						},
					},
					APK: config.NFPMAPK{
						Signature: config.NFPMAPKSignature{
							KeyFile: "/does/not/exist.gpg",
						},
					},
				},
			},
		}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))

		for _, goos := range []string{"linux", "darwin"} {
			for _, goarch := range []string{"amd64", "386"} {
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:   "mybin",
					Path:   binPath,
					Goarch: goarch,
					Goos:   goos,
					Type:   artifact.Binary,
					Extra: map[string]any{
						artifact.ExtraID: "default",
					},
				})
			}
		}
		return ctx
	}

	t.Run("skip sign not set", func(t *testing.T) {
		ctx := setupContext(t)
		// TODO: once https://github.com/goreleaser/nfpm/pull/630 is released,
		// use require.ErrorIs() here.
		require.Error(t, Pipe{}.Run(ctx))
	})

	t.Run("skip sign set", func(t *testing.T) {
		ctx := setupContext(t)
		skips.Set(ctx, skips.Sign)
		require.NoError(t, Pipe{}.Run(ctx))
	})
}

func TestBinDirTemplating(t *testing.T) {
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	binPath := filepath.Join(dist, "mybin", "mybin")
	f, err := os.Create(binPath)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		Env: []string{
			"PRO=pro",
			"DESC=templates",
			"MAINTAINER=me@me",
		},
		NFPMs: []config.NFPM{
			{
				ID: "someid",

				Bindir:           "/usr/lib/{{ .Env.PRO }}/nagios/plugins",
				Builds:           []string{"default"},
				Formats:          []string{"rpm"},
				Section:          "somesection",
				Priority:         "standard",
				Description:      "Some description with {{ .Env.DESC }}",
				License:          "MIT",
				Maintainer:       "{{ .Env.MAINTAINER }}",
				Vendor:           "asdf",
				Homepage:         "https://goreleaser.com/{{ .Env.PRO }}",
				PackageName:      "foo",
				FileNameTemplate: "{{ .ConventionalFileName }}",
			},
		},
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))

	for _, goos := range []string{"linux"} {
		for _, goarch := range []string{"amd64", "386"} {
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   "subdir/mybin",
				Path:   binPath,
				Goarch: goarch,
				Goos:   goos,
				Type:   artifact.Binary,
				Extra: map[string]any{
					artifact.ExtraID: "default",
				},
			})
		}
	}
	require.NoError(t, Pipe{}.Run(ctx))
	packages := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()

	for _, pkg := range packages {
		format := pkg.Format()
		require.NotEmpty(t, format)
		// the final binary should contain the evaluated bindir (after template eval)
		require.ElementsMatch(t, []string{
			"/usr/lib/pro/nagios/plugins/subdir/mybin",
		}, destinations(artifact.MustExtra[files.Contents](*pkg, extraFiles)))
	}
}

func TestSkip(t *testing.T) {
	t.Run("skip", func(t *testing.T) {
		require.True(t, Pipe{}.Skip(testctx.Wrap(t.Context())))
	})
	t.Run("skip flag", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			NFPMs: []config.NFPM{
				{},
			},
		}, testctx.Skip(skips.NFPM))

		require.True(t, Pipe{}.Skip(ctx))
	})

	t.Run("dont skip", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			NFPMs: []config.NFPM{
				{},
			},
		})

		require.False(t, Pipe{}.Skip(ctx))
	})
}

func TestTemplateExt(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: t.TempDir(),
		NFPMs: []config.NFPM{
			{
				FileNameTemplate: "a_{{ .ConventionalExtension }}_b",
				PackageName:      "foo",
				Meta:             true,
				Maintainer:       "foo@bar",
				Formats:          []string{"deb", "rpm", "termux.deb", "apk", "archlinux"},
			},
		},
	})

	require.NoError(t, Pipe{}.Run(ctx))

	packages := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()
	require.Len(t, packages, 5)
	names := make([]string, 0, 5)
	for _, p := range packages {
		names = append(names, p.Name)
	}

	require.ElementsMatch(t, []string{
		"a_.apk_b.apk",
		"a_.deb_b.deb",
		"a_.rpm_b.rpm",
		"a_.termux.deb_b.termux.deb",
		"a_.pkg.tar.zst_b.pkg.tar.zst",
	}, names)
}

func TestTermuxArch(t *testing.T) {
	// the same binary must keep Termux's expected arch on `termux.deb` while
	// being normalized to Debian's on a regular `deb`. Termux knows only
	// aarch64, arm, i686 and x86_64.
	// See https://github.com/goreleaser/nfpm/issues/1103.
	for _, tt := range []struct {
		goarch string
		goarm  string
		want   map[string]string
	}{
		{goarch: "arm64", want: map[string]string{"deb": "arm64", "termux.deb": "aarch64"}},
		{goarch: "386", want: map[string]string{"deb": "i386", "termux.deb": "i686"}},
		{goarch: "amd64", want: map[string]string{"deb": "amd64", "termux.deb": "x86_64"}},
		{goarch: "arm", goarm: "5", want: map[string]string{"deb": "armel", "termux.deb": "arm"}},
		{goarch: "arm", goarm: "6", want: map[string]string{"deb": "armhf", "termux.deb": "arm"}},
		{goarch: "arm", goarm: "7", want: map[string]string{"deb": "armhf", "termux.deb": "arm"}},
	} {
		t.Run(tt.goarch+tt.goarm, func(t *testing.T) {
			dist := t.TempDir()
			require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
			binPath := filepath.Join(dist, "mybin", "mybin")
			require.NoError(t, os.WriteFile(binPath, []byte("binary"), 0o755))

			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				ProjectName: "mybin",
				Dist:        dist,
				NFPMs: []config.NFPM{
					{
						ID:          "someid",
						Maintainer:  "me@me",
						IDs:         []string{"default"},
						Formats:     []string{"deb", "termux.deb"},
						PackageName: "foo",
					},
				},
			})
			for _, goos := range []string{"linux", "android"} {
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:   "mybin",
					Path:   binPath,
					Goos:   goos,
					Goarch: tt.goarch,
					Goarm:  tt.goarm,
					Type:   artifact.Binary,
					Extra:  map[string]any{artifact.ExtraID: "default"},
				})
			}

			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, Pipe{}.Run(ctx))

			packages := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()
			require.Len(t, packages, 2)

			got := map[string]string{}
			for _, pkg := range packages {
				got[pkg.Format()] = debControlField(t, pkg.Path, "Architecture")
			}

			require.Equal(t, tt.want, got)
		})
	}
}

// debControlField reads the given field from the control file of the
// given .deb (or .termux.deb) package. Returns an empty string if the field
// isn't set.
func debControlField(tb testing.TB, path, field string) string {
	tb.Helper()
	f, err := os.Open(path)
	require.NoError(tb, err)
	defer f.Close()

	reader, err := ar.NewReader(f)
	require.NoError(tb, err)
	for {
		hdr, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(tb, err)
		if strings.TrimRight(hdr.Name, "/ ") != "control.tar.gz" {
			continue
		}
		return controlFieldFromTarGz(tb, reader, path, field)
	}
	tb.Fatalf("control file not found in %s", path)
	return ""
}

// ipkControlField reads the given field from the control file of the
// given .ipk package. Returns an empty string if the field isn't set.
func ipkControlField(tb testing.TB, path, field string) string {
	tb.Helper()
	f, err := os.Open(path)
	require.NoError(tb, err)
	defer f.Close()

	gz, err := gzip.NewReader(f)
	require.NoError(tb, err)
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(tb, err)
		if filepath.Base(hdr.Name) != "control.tar.gz" {
			continue
		}
		return controlFieldFromTarGz(tb, tr, path, field)
	}
	tb.Fatalf("control.tar.gz not found in %s", path)
	return ""
}

// apkPkgInfo reads the .PKGINFO file from the given .apk package.
func apkPkgInfo(tb testing.TB, path string) string {
	tb.Helper()
	data, err := os.ReadFile(path)
	require.NoError(tb, err)

	br := bytes.NewReader(data)
	gz, err := gzip.NewReader(br)
	require.NoError(tb, err)
	defer gz.Close()

	for {
		gz.Multistream(false)
		tr := tar.NewReader(gz)
		for {
			th, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			require.NoError(tb, err)
			if filepath.Base(th.Name) == ".PKGINFO" {
				bts, err := io.ReadAll(tr)
				require.NoError(tb, err)
				return string(bts)
			}
		}
		err := gz.Reset(br)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(tb, err)
	}
	tb.Fatalf(".PKGINFO not found in %s", path)
	return ""
}

func controlFieldFromTarGz(tb testing.TB, r io.Reader, path, field string) string {
	tb.Helper()
	gz, err := gzip.NewReader(r)
	require.NoError(tb, err)
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		th, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(tb, err)
		if filepath.Base(th.Name) != "control" {
			continue
		}
		bts, err := io.ReadAll(tr)
		require.NoError(tb, err)
		for line := range strings.Lines(string(bts)) {
			if v, ok := strings.CutPrefix(line, field+":"); ok {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	tb.Fatalf("control file not found in %s", path)
	return ""
}

func TestDebArchVariant(t *testing.T) {
	dist := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	binPath := filepath.Join(dist, "mybin", "mybin")
	require.NoError(t, os.WriteFile(binPath, []byte("binary"), 0o755))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		NFPMs: []config.NFPM{
			{
				ID:          "someid",
				Maintainer:  "me@me",
				IDs:         []string{"default"},
				Formats:     []string{"deb"},
				PackageName: "foo",
			},
		},
	}, testctx.WithVersion("1.0.0"))
	for _, goamd64 := range []string{"v1", "v2", "v3", "v4"} {
		ctx.Artifacts.Add(&artifact.Artifact{
			Name:    "mybin",
			Path:    binPath,
			Goos:    "linux",
			Goarch:  "amd64",
			Goamd64: goamd64,
			Type:    artifact.Binary,
			Extra:   map[string]any{artifact.ExtraID: "default"},
		})
	}
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "mybin",
		Path:   binPath,
		Goos:   "linux",
		Goarch: "arm64",
		Type:   artifact.Binary,
		Extra:  map[string]any{artifact.ExtraID: "default"},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Run(ctx))

	packages := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()
	require.Len(t, packages, 5)

	got := map[string]string{}
	for _, pkg := range packages {
		got[pkg.Name] = debControlField(t, pkg.Path, "Architecture-Variant")
	}

	// v1 is the baseline, and should not set an architecture variant.
	require.Equal(t, map[string]string{
		"foo_1.0.0_linux_amd64.deb":   "",
		"foo_1.0.0_linux_amd64v2.deb": "amd64v2",
		"foo_1.0.0_linux_amd64v3.deb": "amd64v3",
		"foo_1.0.0_linux_amd64v4.deb": "amd64v4",
		"foo_1.0.0_linux_arm64.deb":   "",
	}, got)
}

func TestRunPipeMSIX(t *testing.T) {
	dist := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	binPath := filepath.Join(dist, "mybin", "mybin.exe")
	require.NoError(t, os.WriteFile(binPath, []byte("binary"), 0o755))
	logoPath := filepath.Join(dist, "logo.png")
	require.NoError(t, os.WriteFile(logoPath, []byte("logo"), 0o644))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		Env:         []string{"PUBLISHER=CN=Me"},
		NFPMs: []config.NFPM{
			{
				ID:               "someid",
				Bindir:           "/usr/bin",
				IDs:              []string{"foo"},
				Formats:          []string{"msix"},
				PackageName:      "mybin",
				FileNameTemplate: "{{.ConventionalFileName}}",
				MSIX: config.NFPMMSIX{
					Publisher: "{{ .Env.PUBLISHER }}",
					Properties: config.NFPMMSIXProperties{
						Logo: logoPath,
					},
					Applications: []config.NFPMMSIXApplication{
						{ID: "App", Executable: "mybin.exe"},
					},
				},
			},
		},
	}, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))

	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "mybin.exe",
		Path:   binPath,
		Goarch: "amd64",
		Goos:   "windows",
		Type:   artifact.Binary,
		Extra:  map[string]any{artifact.ExtraID: "foo"},
	})
	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Run(ctx))

	packages := ctx.Artifacts.Filter(artifact.ByType(artifact.MSIX)).List()
	require.Len(t, packages, 1)
	pkg := packages[0]
	require.Equal(t, "mybin_1.2.3.0_x64.msix", pkg.Name)
	require.Equal(t, "windows", pkg.Goos)
	require.Equal(t, "msix", artifact.MustExtra[string](*pkg, artifact.ExtraFormat))
	require.FileExists(t, pkg.Path)
	// bindir is forced to "/" for msix, so the binary lands at the package
	// root regardless of the configured bindir.
	require.Equal(t, []string{"/mybin.exe"}, destinations(artifact.MustExtra[files.Contents](*pkg, extraFiles)))
}

// MSIX only packages Windows binaries, and the other (Linux) formats never
// package Windows ones. A single config listing both should only emit the
// matching package per platform.
func TestRunPipeMSIXMixedFormats(t *testing.T) {
	dist := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dist, "win"), 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "linux"), 0o755))
	winBin := filepath.Join(dist, "win", "mybin.exe")
	linuxBin := filepath.Join(dist, "linux", "mybin")
	require.NoError(t, os.WriteFile(winBin, []byte("binary"), 0o755))
	require.NoError(t, os.WriteFile(linuxBin, []byte("binary"), 0o755))
	logoPath := filepath.Join(dist, "logo.png")
	require.NoError(t, os.WriteFile(logoPath, []byte("logo"), 0o644))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		NFPMs: []config.NFPM{
			{
				ID:               "someid",
				Bindir:           "/usr/bin",
				IDs:              []string{"foo"},
				Formats:          []string{"deb", "msix"},
				Maintainer:       "me@me",
				PackageName:      "mybin",
				FileNameTemplate: "{{.ConventionalFileName}}",
				MSIX: config.NFPMMSIX{
					Publisher: "CN=Me",
					Properties: config.NFPMMSIXProperties{
						Logo: logoPath,
					},
					Applications: []config.NFPMMSIXApplication{
						{ID: "App", Executable: "mybin.exe"},
					},
				},
			},
		},
	}, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))

	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "mybin.exe",
		Path:   winBin,
		Goarch: "amd64",
		Goos:   "windows",
		Type:   artifact.Binary,
		Extra:  map[string]any{artifact.ExtraID: "foo"},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "mybin",
		Path:   linuxBin,
		Goarch: "amd64",
		Goos:   "linux",
		Type:   artifact.Binary,
		Extra:  map[string]any{artifact.ExtraID: "foo"},
	})
	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Run(ctx))

	// deb is tagged as a Linux package, msix gets its own artifact type.
	debs := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()
	require.Len(t, debs, 1)
	require.Equal(t, "mybin_1.2.3_amd64.deb", debs[0].Name)

	msixs := ctx.Artifacts.Filter(artifact.ByType(artifact.MSIX)).List()
	require.Len(t, msixs, 1)
	require.Equal(t, "mybin_1.2.3.0_x64.msix", msixs[0].Name)
}

func TestMSIXPassphraseFromEnv(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{}, testctx.WithEnv(map[string]string{
		"NFPM_SOMEID_MSIX_PASSPHRASE": "secret",
	}))
	require.Equal(t, "secret", getPassphraseFromEnv(ctx, "MSIX", "someid"))
}

func TestRunPreservesGoarm64AndTarget(t *testing.T) {
	dist := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		NFPMs: []config.NFPM{{
			ID:               "packages",
			IDs:              []string{"default"},
			Maintainer:       "me@me",
			Formats:          []string{"deb"},
			FileNameTemplate: "{{ .PackageName }}_{{ .Arch }}_{{ .Arm64 }}",
		}},
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))

	for _, variant := range []string{"v8.0", "v9.0"} {
		binPath := filepath.Join(dist, variant, "mybin")
		require.NoError(t, os.MkdirAll(filepath.Dir(binPath), 0o755))
		require.NoError(t, os.WriteFile(binPath, []byte(variant), 0o755))
		ctx.Artifacts.Add(&artifact.Artifact{
			Name:    "mybin",
			Path:    binPath,
			Goos:    "linux",
			Goarch:  "arm64",
			Goarm64: variant,
			Target:  "linux_arm64_" + variant,
			Type:    artifact.Binary,
			Extra:   map[string]any{artifact.ExtraID: "default"},
		})
	}

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Run(ctx))

	pkgs := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()
	require.Len(t, pkgs, 2)
	got := make(map[string][2]string, len(pkgs))
	for _, pkg := range pkgs {
		got[pkg.Name] = [2]string{pkg.Goarm64, pkg.Target}
	}
	require.Equal(t, map[string][2]string{
		"mybin_arm64_v8.0.deb": {"v8.0", "linux_arm64_v8.0"},
		"mybin_arm64_v9.0.deb": {"v9.0", "linux_arm64_v9.0"},
	}, got)
}

func TestRunPreservesGoarm64WithMixedBinaries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		zigFirst bool
		assetDir string
	}{
		{name: "zig first then go v9", zigFirst: true, assetDir: "common"},
		{name: "go v9 first then zig", zigFirst: false, assetDir: "v9.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dist := t.TempDir()
			// the template context still comes from the first grouped binary
			asset := filepath.Join(dist, "assets", tc.assetDir, "config")
			require.NoError(t, os.MkdirAll(filepath.Dir(asset), 0o755))
			require.NoError(t, os.WriteFile(asset, []byte("config"), 0o644))
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				ProjectName: "mybin",
				Dist:        dist,
				NFPMs: []config.NFPM{{
					ID:               "packages",
					IDs:              []string{"zig", "go"},
					Maintainer:       "me@me",
					Formats:          []string{"deb"},
					FileNameTemplate: "{{ .PackageName }}_{{ .Arch }}",
					Contents: []config.NFPMContent{{
						Source:      filepath.Join(dist, "assets", `{{ or .Arm64 "common" }}`, "config"),
						Destination: "/etc/mybin/config",
					}},
				}},
			}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))

			zigPath := filepath.Join(dist, "zig", "helper")
			goPath := filepath.Join(dist, "go", "mybin")
			require.NoError(t, os.MkdirAll(filepath.Dir(zigPath), 0o755))
			require.NoError(t, os.MkdirAll(filepath.Dir(goPath), 0o755))
			require.NoError(t, os.WriteFile(zigPath, []byte("zig"), 0o755))
			require.NoError(t, os.WriteFile(goPath, []byte("go"), 0o755))

			zigArt := &artifact.Artifact{
				Name:   "helper",
				Path:   zigPath,
				Goos:   "linux",
				Goarch: "arm64",
				Target: "aarch64-linux-gnu",
				Type:   artifact.Binary,
				Extra:  map[string]any{artifact.ExtraID: "zig"},
			}
			goArt := &artifact.Artifact{
				Name:    "mybin",
				Path:    goPath,
				Goos:    "linux",
				Goarch:  "arm64",
				Goarm64: "v9.0",
				Target:  "linux_arm64_v9.0",
				Type:    artifact.Binary,
				Extra:   map[string]any{artifact.ExtraID: "go"},
			}
			if tc.zigFirst {
				ctx.Artifacts.Add(zigArt)
				ctx.Artifacts.Add(goArt)
			} else {
				ctx.Artifacts.Add(goArt)
				ctx.Artifacts.Add(zigArt)
			}

			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, Pipe{}.Run(ctx))

			pkgs := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()
			require.Len(t, pkgs, 1)
			require.Equal(t, "v9.0", pkgs[0].Goarm64)
			require.Empty(t, pkgs[0].Target)
			require.Equal(t, "mybin_arm64.deb", pkgs[0].Name)
		})
	}
}

func TestRunPipeContentsExpand(t *testing.T) {
	docDir := filepath.ToSlash(t.TempDir())
	docFile := docDir + "/readme.txt"
	require.NoError(t, os.WriteFile(docFile, []byte("read me"), 0o644))

	t.Run("destination", func(t *testing.T) {
		pkg := runContentsExpand(t, docDir, config.NFPMContent{
			Source:      docFile,
			Destination: "/usr/share/doc/${DOC_NAME}",
			Expand:      true,
		})
		require.Contains(t, destinations(artifact.MustExtra[files.Contents](*pkg, extraFiles)), "/usr/share/doc/readme.md")
		require.Equal(t, "read me", debDataFile(t, pkg.Path, "usr/share/doc/readme.md"))
	})

	t.Run("source", func(t *testing.T) {
		pkg := runContentsExpand(t, docDir, config.NFPMContent{
			Source:      "${DOC_DIR}/readme.txt",
			Destination: "/usr/share/doc/readme.md",
			Expand:      true,
		})
		require.Equal(t, "read me", debDataFile(t, pkg.Path, "usr/share/doc/readme.md"))
	})

	t.Run("disabled", func(t *testing.T) {
		pkg := runContentsExpand(t, docDir, config.NFPMContent{
			Source:      docFile,
			Destination: "/usr/share/doc/${DOC_NAME}",
		})
		require.Contains(t, destinations(artifact.MustExtra[files.Contents](*pkg, extraFiles)), "/usr/share/doc/${DOC_NAME}")
	})
}

func runContentsExpand(t *testing.T, docDir string, content config.NFPMContent) *artifact.Artifact {
	t.Helper()
	dist := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dist, "mybin"), 0o755))
	binPath := filepath.Join(dist, "mybin", "mybin")
	require.NoError(t, os.WriteFile(binPath, []byte("fake binary"), 0o755))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        dist,
		ProjectName: "mybin",
		NFPMs: []config.NFPM{
			{
				ID:         "someid",
				Maintainer: "me",
				Formats:    []string{"deb"},
				Contents:   []config.NFPMContent{content},
			},
		},
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"), testctx.WithEnv(map[string]string{
		"DOC_DIR":  docDir,
		"DOC_NAME": "readme.md",
	}))
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "mybin",
		Path:   binPath,
		Goarch: "amd64",
		Goos:   "linux",
		Type:   artifact.Binary,
		Extra:  map[string]any{artifact.ExtraID: "default"},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Run(ctx))

	packages := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()
	require.Len(t, packages, 1)
	return packages[0]
}

func sources(contents files.Contents) []string {
	result := make([]string, 0, len(contents))
	for _, f := range contents {
		if f.Source == "" {
			continue
		}
		result = append(result, f.Source)
	}
	return result
}

func debDataFile(tb testing.TB, path, name string) string {
	tb.Helper()
	f, err := os.Open(path)
	require.NoError(tb, err)
	defer f.Close()

	reader, err := ar.NewReader(f)
	require.NoError(tb, err)
	for {
		hdr, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(tb, err)
		if strings.TrimRight(hdr.Name, "/ ") != "data.tar.gz" {
			continue
		}
		gz, err := gzip.NewReader(reader)
		require.NoError(tb, err)
		defer gz.Close()
		tr := tar.NewReader(gz)
		for {
			th, err := tr.Next()
			if errors.Is(err, io.EOF) {
				tb.Fatalf("%s not found in %s", name, path)
			}
			require.NoError(tb, err)
			if strings.TrimPrefix(th.Name, "./") != strings.TrimPrefix(name, "./") {
				continue
			}
			bts, err := io.ReadAll(tr)
			require.NoError(tb, err)
			return string(bts)
		}
	}
	tb.Fatalf("%s not found in %s", name, path)
	return ""
}

func setupMIPSPackageContext(t *testing.T, fileNameTemplate string) (*context.Context, map[string]string) {
	t.Helper()
	dist := t.TempDir()
	payloads := map[string]string{
		"hardfloat": "hardfloat payload",
		"softfloat": "softfloat payload",
	}

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "mybin",
		Dist:        dist,
		NFPMs: []config.NFPM{
			{
				ID:               "someid",
				Maintainer:       "me@me",
				IDs:              []string{"default"},
				Formats:          []string{"deb"},
				PackageName:      "foo",
				FileNameTemplate: fileNameTemplate,
			},
		},
	}, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))

	for _, gomips := range []string{"hardfloat", "softfloat"} {
		binPath := filepath.Join(dist, gomips, "mybin")
		require.NoError(t, os.MkdirAll(filepath.Dir(binPath), 0o755))
		require.NoError(t, os.WriteFile(binPath, []byte(payloads[gomips]), 0o755))
		ctx.Artifacts.Add(&artifact.Artifact{
			Name:   "mybin",
			Path:   binPath,
			Goos:   "linux",
			Goarch: "mips",
			Gomips: gomips,
			Type:   artifact.Binary,
			Extra:  map[string]any{artifact.ExtraID: "default"},
		})
	}

	require.NoError(t, Pipe{}.Default(ctx))
	return ctx, payloads
}

func TestRelationshipTemplates(t *testing.T) {
	setupBin := func(tb testing.TB, goos, goarch string) (string, *artifact.Artifact) {
		tb.Helper()
		dist := tb.TempDir()
		binPath := filepath.Join(dist, "mybin")
		require.NoError(tb, os.WriteFile(binPath, []byte("binary"), 0o755))
		return dist, &artifact.Artifact{
			Name:   "mybin",
			Path:   binPath,
			Goos:   goos,
			Goarch: goarch,
			Type:   artifact.Binary,
			Extra:  map[string]any{artifact.ExtraID: "default"},
		}
	}

	t.Run("all fields, conditionals, order, and format isolation", func(t *testing.T) {
		dist, bin := setupBin(t, "linux", "amd64")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			ProjectName: "mybin",
			Dist:        dist,
			NFPMs: []config.NFPM{
				{
					ID:          "default",
					Maintainer:  "me@me",
					IDs:         []string{"default"},
					Formats:     []string{"deb", "rpm", "ipk"},
					PackageName: "foo",
					Dependencies: []string{
						"literal-first",
						"dep-{{ .Format }}-{{ .Version }}",
						"{{ if eq .Major 6 }}v6-only{{ end }}",
						"{{ if eq .Major 5 }}v5-only{{ end }}",
						"{{ .Env.EXTRA_DEP }}",
						"literal-last",
					},
					Recommends: []string{
						"rec-{{ .Format }}",
						"{{ if eq .Major 5 }}omitted-rec{{ end }}",
					},
					Suggests: []string{
						"sug-{{ .Version }}",
						"{{ if eq .Major 5 }}omitted-sug{{ end }}",
					},
					Provides: []string{
						"prov-{{ .Format }}",
						"{{ if eq .Major 6 }}prov-v6{{ end }}",
					},
					Conflicts: []string{
						"conf-{{ .Version }}",
						"{{ if eq .Major 5 }}omitted-conf{{ end }}",
					},
					Replaces: []string{
						"rep-{{ .Format }}",
						"{{ if eq .Major 5 }}omitted-rep{{ end }}",
					},
					Deb: config.NFPMDeb{
						Predepends: []string{
							"deb-predep-{{ .Version }}",
							"{{ if eq .Major 5 }}omitted-predep{{ end }}",
						},
						Breaks: []string{
							"deb-breaks-{{ .Format }}",
							"{{ if eq .Major 5 }}omitted-breaks{{ end }}",
						},
					},
					IPK: config.NFPMIPK{
						Predepends: []string{
							"ipk-predep-{{ .Version }}",
							"{{ if eq .Major 5 }}omitted-ipk-predep{{ end }}",
						},
					},
				},
			},
		},
			testctx.WithVersion("6.1.0"),
			testctx.WithSemver(6, 1, 0, ""),
			testctx.WithEnv(map[string]string{"EXTRA_DEP": "env-pkg"}),
		)
		ctx.Artifacts.Add(bin)

		require.NoError(t, Pipe{}.Default(ctx))
		require.NoError(t, Pipe{}.Run(ctx))

		debs := ctx.Artifacts.Filter(artifact.ByExt("deb")).List()
		require.Len(t, debs, 1)
		require.Equal(t, "literal-first, dep-deb-6.1.0, v6-only, env-pkg, literal-last", debControlField(t, debs[0].Path, "Depends"))
		require.Equal(t, "rec-deb", debControlField(t, debs[0].Path, "Recommends"))
		require.Equal(t, "sug-6.1.0", debControlField(t, debs[0].Path, "Suggests"))
		require.Equal(t, "prov-deb, prov-v6", debControlField(t, debs[0].Path, "Provides"))
		require.Equal(t, "conf-6.1.0", debControlField(t, debs[0].Path, "Conflicts"))
		require.Equal(t, "rep-deb", debControlField(t, debs[0].Path, "Replaces"))
		require.Equal(t, "deb-predep-6.1.0", debControlField(t, debs[0].Path, "Pre-Depends"))
		require.Equal(t, "deb-breaks-deb", debControlField(t, debs[0].Path, "Breaks"))

		ipks := ctx.Artifacts.Filter(artifact.ByExt("ipk")).List()
		require.Len(t, ipks, 1)
		require.Equal(t, "literal-first, dep-ipk-6.1.0, v6-only, env-pkg, literal-last", ipkControlField(t, ipks[0].Path, "Depends"))
		require.Equal(t, "rec-ipk", ipkControlField(t, ipks[0].Path, "Recommends"))
		require.Equal(t, "sug-6.1.0", ipkControlField(t, ipks[0].Path, "Suggests"))
		require.Equal(t, "prov-ipk, prov-v6", ipkControlField(t, ipks[0].Path, "Provides"))
		require.Equal(t, "conf-6.1.0", ipkControlField(t, ipks[0].Path, "Conflicts"))
		require.Equal(t, "rep-ipk", ipkControlField(t, ipks[0].Path, "Replaces"))
		require.Equal(t, "ipk-predep-6.1.0", ipkControlField(t, ipks[0].Path, "Pre-Depends"))

		rpms := ctx.Artifacts.Filter(artifact.ByExt("rpm")).List()
		require.Len(t, rpms, 1)
		rpmBytes, err := os.ReadFile(rpms[0].Path)
		require.NoError(t, err)
		require.True(t, bytes.Contains(rpmBytes, []byte("dep-rpm-6.1.0\x00")))
		require.True(t, bytes.Contains(rpmBytes, []byte("prov-rpm\x00")))
		require.True(t, bytes.Contains(rpmBytes, []byte("v6-only\x00")))
		require.False(t, bytes.Contains(rpmBytes, []byte("v5-only\x00")))
		require.False(t, bytes.Contains(rpmBytes, []byte("dep-deb-6.1.0\x00")))
	})

	t.Run("termux.deb templates deb.predepends and deb.breaks", func(t *testing.T) {
		dist, bin := setupBin(t, "android", "arm64")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			ProjectName: "mybin",
			Dist:        dist,
			NFPMs: []config.NFPM{
				{
					ID:           "default",
					Maintainer:   "me@me",
					IDs:          []string{"default"},
					Formats:      []string{"termux.deb"},
					PackageName:  "foo",
					Dependencies: []string{"dep-{{ .Format }}"},
					Deb: config.NFPMDeb{
						Predepends: []string{"pre-{{ .Format }}"},
						Breaks:     []string{"brk-{{ .Version }}"},
					},
				},
			},
		}, testctx.WithVersion("2.0.0"), testctx.WithSemver(2, 0, 0, ""))
		ctx.Artifacts.Add(bin)

		require.NoError(t, Pipe{}.Default(ctx))
		require.NoError(t, Pipe{}.Run(ctx))

		pkgs := ctx.Artifacts.Filter(artifact.ByType(artifact.LinuxPackage)).List()
		require.Len(t, pkgs, 1)
		require.Equal(t, "dep-termux.deb", debControlField(t, pkgs[0].Path, "Depends"))
		require.Equal(t, "pre-termux.deb", debControlField(t, pkgs[0].Path, "Pre-Depends"))
		require.Equal(t, "brk-2.0.0", debControlField(t, pkgs[0].Path, "Breaks"))
	})

	t.Run("overrides templating and all-empty override clears field", func(t *testing.T) {
		dist, bin := setupBin(t, "linux", "amd64")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			ProjectName: "mybin",
			Dist:        dist,
			NFPMs: []config.NFPM{
				{
					ID:           "default",
					Maintainer:   "me@me",
					IDs:          []string{"default"},
					Formats:      []string{"deb"},
					PackageName:  "foo",
					Dependencies: []string{"base-dep"},
					Provides:     []string{"base-prov"},
					Overrides: map[string]config.NFPMOverridables{
						"deb": {
							Dependencies: []string{"{{ if eq .Major 6 }}v6-only{{ end }}"},
							Provides:     []string{"override-prov (= {{ .Version }})"},
						},
					},
				},
			},
		}, testctx.WithVersion("5.0.0"), testctx.WithSemver(5, 0, 0, ""))
		ctx.Artifacts.Add(bin)

		require.NoError(t, Pipe{}.Default(ctx))
		require.NoError(t, Pipe{}.Run(ctx))

		debs := ctx.Artifacts.Filter(artifact.ByExt("deb")).List()
		require.Len(t, debs, 1)
		require.Empty(t, debControlField(t, debs[0].Path, "Depends"))
		require.Equal(t, "override-prov (= 5.0.0)", debControlField(t, debs[0].Path, "Provides"))
	})

	t.Run("unused format-specific fields stay inert", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			format string
			cfg    config.NFPMOverridables
		}{
			{
				name:   "rpm ignores deb and ipk templates",
				format: "rpm",
				cfg: config.NFPMOverridables{
					Deb: config.NFPMDeb{
						Predepends: []string{"{{ .DoesNotExist }}"},
						Breaks:     []string{"{{ .DoesNotExist }}"},
					},
					IPK: config.NFPMIPK{
						Predepends: []string{"{{ .DoesNotExist }}"},
					},
				},
			},
			{
				name:   "deb ignores ipk templates",
				format: "deb",
				cfg: config.NFPMOverridables{
					IPK: config.NFPMIPK{
						Predepends: []string{"{{ .DoesNotExist }}"},
					},
				},
			},
			{
				name:   "ipk ignores deb templates",
				format: "ipk",
				cfg: config.NFPMOverridables{
					Deb: config.NFPMDeb{
						Predepends: []string{"{{ .DoesNotExist }}"},
						Breaks:     []string{"{{ .DoesNotExist }}"},
					},
				},
			},
			{
				name:   "apk ignores recommends, suggests, conflicts, deb, and ipk templates",
				format: "apk",
				cfg: config.NFPMOverridables{
					Dependencies: []string{"dep-{{ .Format }}"},
					Provides:     []string{"prov-{{ .Format }}"},
					Replaces:     []string{"rep-{{ .Format }}"},
					Recommends:   []string{"{{ .DoesNotExist }}"},
					Suggests:     []string{"{{ .DoesNotExist }}"},
					Conflicts:    []string{"{{ .DoesNotExist }}"},
					Deb: config.NFPMDeb{
						Predepends: []string{"{{ .DoesNotExist }}"},
						Breaks:     []string{"{{ .DoesNotExist }}"},
					},
					IPK: config.NFPMIPK{
						Predepends: []string{"{{ .DoesNotExist }}"},
					},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dist, bin := setupBin(t, "linux", "amd64")
				overridables := tc.cfg
				overridables.PackageName = "foo"
				ctx := testctx.WrapWithCfg(t.Context(), config.Project{
					ProjectName: "mybin",
					Dist:        dist,
					NFPMs: []config.NFPM{
						{
							ID:               "default",
							Maintainer:       "me@me",
							IDs:              []string{"default"},
							Formats:          []string{tc.format},
							NFPMOverridables: overridables,
						},
					},
				}, testctx.WithVersion("1.0.0"))
				ctx.Artifacts.Add(bin)

				require.NoError(t, Pipe{}.Default(ctx))
				require.NoError(t, Pipe{}.Run(ctx))

				if tc.format == "apk" {
					apks := ctx.Artifacts.Filter(artifact.ByExt("apk")).List()
					require.Len(t, apks, 1)
					pkginfo := apkPkgInfo(t, apks[0].Path)
					require.Contains(t, pkginfo, "depend = dep-apk\n")
					require.Contains(t, pkginfo, "provides = prov-apk\n")
					require.Contains(t, pkginfo, "replaces = rep-apk\n")
				}
			})
		}

		t.Run("msix ignores all linux relationship templates", func(t *testing.T) {
			dist := t.TempDir()
			winBin := filepath.Join(dist, "mybin.exe")
			linuxBin := filepath.Join(dist, "mybin")
			logoPath := filepath.Join(dist, "logo.png")
			require.NoError(t, os.WriteFile(winBin, []byte("binary"), 0o755))
			require.NoError(t, os.WriteFile(linuxBin, []byte("binary"), 0o755))
			require.NoError(t, os.WriteFile(logoPath, []byte("logo"), 0o644))

			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				ProjectName: "mybin",
				Dist:        dist,
				NFPMs: []config.NFPM{
					{
						ID:           "default",
						Maintainer:   "me@me",
						IDs:          []string{"default"},
						Formats:      []string{"deb", "msix"},
						PackageName:  "foo",
						Dependencies: []string{"{{ .DoesNotExist }}"},
						Recommends:   []string{"{{ .DoesNotExist }}"},
						Suggests:     []string{"{{ .DoesNotExist }}"},
						Provides:     []string{"{{ .DoesNotExist }}"},
						Conflicts:    []string{"{{ .DoesNotExist }}"},
						Replaces:     []string{"{{ .DoesNotExist }}"},
						Overrides: map[string]config.NFPMOverridables{
							"deb": {
								Dependencies: []string{"deb-dep"},
								Recommends:   []string{"deb-rec"},
								Suggests:     []string{"deb-sug"},
								Provides:     []string{"deb-prov"},
								Conflicts:    []string{"deb-conf"},
								Replaces:     []string{"deb-rep"},
							},
						},
						MSIX: config.NFPMMSIX{
							Publisher: "CN=Me",
							Properties: config.NFPMMSIXProperties{
								Logo: logoPath,
							},
							Applications: []config.NFPMMSIXApplication{
								{ID: "App", Executable: "mybin.exe"},
							},
						},
					},
				},
			}, testctx.WithVersion("1.0.0"))
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   "mybin.exe",
				Path:   winBin,
				Goos:   "windows",
				Goarch: "amd64",
				Type:   artifact.Binary,
				Extra:  map[string]any{artifact.ExtraID: "default"},
			})
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   "mybin",
				Path:   linuxBin,
				Goos:   "linux",
				Goarch: "amd64",
				Type:   artifact.Binary,
				Extra:  map[string]any{artifact.ExtraID: "default"},
			})

			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, Pipe{}.Run(ctx))
			require.Len(t, ctx.Artifacts.Filter(artifact.ByType(artifact.MSIX)).List(), 1)
			debs := ctx.Artifacts.Filter(artifact.ByExt("deb")).List()
			require.Len(t, debs, 1)
			require.Equal(t, "deb-dep", debControlField(t, debs[0].Path, "Depends"))
		})
	})

	t.Run("template error names failing field", func(t *testing.T) {
		for _, tc := range []struct {
			field  string
			format string
			cfg    config.NFPMOverridables
		}{
			{field: "dependencies", format: "deb", cfg: config.NFPMOverridables{Dependencies: []string{"{{ .Missing }}"}}},
			{field: "recommends", format: "deb", cfg: config.NFPMOverridables{Recommends: []string{"{{ .Missing }}"}}},
			{field: "suggests", format: "deb", cfg: config.NFPMOverridables{Suggests: []string{"{{ .Missing }}"}}},
			{field: "provides", format: "deb", cfg: config.NFPMOverridables{Provides: []string{"{{ .Missing }}"}}},
			{field: "conflicts", format: "deb", cfg: config.NFPMOverridables{Conflicts: []string{"{{ .Missing }}"}}},
			{field: "replaces", format: "deb", cfg: config.NFPMOverridables{Replaces: []string{"{{ .Missing }}"}}},
			{field: "deb.predepends", format: "deb", cfg: config.NFPMOverridables{Deb: config.NFPMDeb{Predepends: []string{"{{ .Missing }}"}}}},
			{field: "deb.breaks", format: "deb", cfg: config.NFPMOverridables{Deb: config.NFPMDeb{Breaks: []string{"{{ .Missing }}"}}}},
			{field: "ipk.predepends", format: "ipk", cfg: config.NFPMOverridables{IPK: config.NFPMIPK{Predepends: []string{"{{ .Missing }}"}}}},
		} {
			t.Run(tc.field, func(t *testing.T) {
				dist, bin := setupBin(t, "linux", "amd64")
				overridables := tc.cfg
				overridables.PackageName = "foo"
				ctx := testctx.WrapWithCfg(t.Context(), config.Project{
					ProjectName: "mybin",
					Dist:        dist,
					NFPMs: []config.NFPM{
						{
							ID:               "default",
							Maintainer:       "me@me",
							IDs:              []string{"default"},
							Formats:          []string{tc.format},
							NFPMOverridables: overridables,
						},
					},
				}, testctx.WithVersion("1.0.0"))
				ctx.Artifacts.Add(bin)

				require.NoError(t, Pipe{}.Default(ctx))
				err := Pipe{}.Run(ctx)
				require.ErrorContains(t, err, "failed to template "+tc.field)
			})
		}
	})
}
