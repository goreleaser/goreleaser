package archive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/pkg/archive"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
	"github.com/ulikunitz/xz"
)

func TestDescription(t *testing.T) {
	require.NotEmpty(t, Pipe{}.String())
}

func TestRunPipeZstd(t *testing.T) {
	data, err := os.ReadFile("archive.go")
	require.NoError(t, err)
	data = bytes.Repeat(data, 64)
	testlib.Mktmp(t)
	source := "binary"
	require.NoError(t, os.WriteFile(source, data, 0o755))

	for _, tc := range []struct {
		name     string
		format   string
		meta     bool
		override bool
	}{
		{name: "binary", format: "tar.zst"},
		{name: "format override alias", format: "tzst", override: true},
		{name: "meta", format: "tar.zst", meta: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := 10
			cfg := config.Archive{
				ID:           "zstd",
				NameTemplate: "test",
				Formats:      []string{tc.format},
				Files:        []config.File{{Source: "no-matching-files*"}},
				Meta:         tc.meta,
				Zstd:         config.Zstd{Level: "best", WindowSize: &window},
			}
			if tc.meta {
				cfg.Files = []config.File{{Source: source, Destination: "binary"}}
			}
			if tc.override {
				cfg.Formats = []string{"zip"}
				cfg.FormatOverrides = []config.FormatOverride{
					{Goos: "linux", Formats: []string{tc.format}},
				}
			}
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist:     t.TempDir(),
				Archives: []config.Archive{cfg},
			})
			if !tc.meta {
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:   "binary",
					Path:   source,
					Type:   artifact.Binary,
					Goos:   "linux",
					Goarch: "amd64",
				})
			}
			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, Pipe{}.Run(ctx))
			archives := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
			require.Len(t, archives, 1)
			require.Equal(t, "test."+tc.format, archives[0].Name)
			compressed, err := os.ReadFile(archives[0].Path)
			require.NoError(t, err)
			var frame zstd.Header
			require.NoError(t, frame.Decode(compressed))
			require.Equal(t, uint64(1<<window), frame.WindowSize)

			decoder, err := zstd.NewReader(nil)
			require.NoError(t, err)
			defer decoder.Close()
			uncompressed, err := decoder.DecodeAll(compressed, nil)
			require.NoError(t, err)
			reader := tar.NewReader(bytes.NewReader(uncompressed))
			header, err := reader.Next()
			require.NoError(t, err)
			require.Equal(t, "binary", header.Name)
			actual, err := io.ReadAll(reader)
			require.NoError(t, err)
			require.Equal(t, data, actual)
			_, err = reader.Next()
			require.ErrorIs(t, err, io.EOF)
		})
	}
}

func createFakeBinary(t *testing.T, dist, arch, bin string) {
	t.Helper()
	path := filepath.Join(dist, arch, bin)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

func TestRunPipe(t *testing.T) {
	folder := testlib.Mktmp(t)
	for _, dets := range []struct {
		Formats []string
		Strip   bool
	}{
		{
			Formats: []string{"tar.gz", "zip"},
			Strip:   true,
		},
		{
			Formats: []string{"tar.gz", "zip"},
			Strip:   false,
		},
	} {
		formats := dets.Formats
		name := "archive." + strings.Join(formats, ",")
		if dets.Strip {
			name = "strip_" + name
		}
		t.Run(name, func(t *testing.T) {
			dist := filepath.Join(folder, name+"_dist")
			require.NoError(t, os.Mkdir(dist, 0o755))
			for _, arch := range []string{"darwinamd64v1", "darwinall", "linux386", "linuxarm7", "linuxmipssoftfloat", "linuxamd64v3"} {
				createFakeBinary(t, dist, arch, "bin/mybin")
			}
			createFakeBinary(t, dist, "windowsamd64", "bin/mybin.exe")
			for _, tt := range []string{"darwin", "linux", "windows"} {
				f, err := os.Create(filepath.Join(folder, fmt.Sprintf("README.%s.md", tt)))
				require.NoError(t, err)
				require.NoError(t, f.Close())
			}
			require.NoError(t, os.MkdirAll(filepath.Join(folder, "foo", "bar", "foobar"), 0o755))
			f, err := os.Create(filepath.Join(folder, "foo", "bar", "foobar", "blah.txt"))
			require.NoError(t, err)
			require.NoError(t, f.Close())
			ctx := testctx.WrapWithCfg(t.Context(),
				config.Project{
					Dist:        dist,
					ProjectName: "foobar",
					Archives: []config.Archive{
						{
							ID:     "myid",
							Builds: []string{"default"},
							BuildsInfo: config.FileInfo{
								Owner: "root",
								Group: "root",
							},
							Formats:              formats,
							NameTemplate:         defaultNameTemplate,
							StripBinaryDirectory: dets.Strip,
							Files: []config.File{
								{Source: "README.{{.Os}}.*"},
								{Source: "./foo/**/*"},
							},
							FormatOverrides: []config.FormatOverride{
								{
									Goos:    "windows",
									Formats: []string{"zip"},
								},
								{
									Goos:    "freebsd",
									Formats: []string{"none"},
								},
							},
						},
					},
				})

			darwinUniversalBinary := &artifact.Artifact{
				Goos:   "darwin",
				Goarch: "all",
				Name:   "bin/mybin",
				Path:   filepath.Join(dist, "darwinall", "bin", "mybin"),
				Type:   artifact.UniversalBinary,
				Extra: map[string]any{
					artifact.ExtraBinary:   "bin/mybin",
					artifact.ExtraID:       "default",
					artifact.ExtraReplaces: true,
				},
			}
			darwinBuild := &artifact.Artifact{
				Goos:    "darwin",
				Goarch:  "amd64",
				Goamd64: "v1",
				Name:    "bin/mybin",
				Path:    filepath.Join(dist, "darwinamd64v1", "bin", "mybin"),
				Type:    artifact.Binary,
				Extra: map[string]any{
					artifact.ExtraBinary: "bin/mybin",
					artifact.ExtraID:     "default",
				},
			}
			linux386Build := &artifact.Artifact{
				Goos:   "linux",
				Goarch: "386",
				Name:   "bin/mybin",
				Path:   filepath.Join(dist, "linux386", "bin", "mybin"),
				Type:   artifact.Binary,
				Extra: map[string]any{
					artifact.ExtraBinary: "bin/mybin",
					artifact.ExtraID:     "default",
				},
			}
			linuxArmBuild := &artifact.Artifact{
				Goos:   "linux",
				Goarch: "arm",
				Goarm:  "7",
				Name:   "bin/mybin",
				Path:   filepath.Join(dist, "linuxarm7", "bin", "mybin"),
				Type:   artifact.Binary,
				Extra: map[string]any{
					artifact.ExtraBinary: "bin/mybin",
					artifact.ExtraID:     "default",
				},
			}
			linuxMipsBuild := &artifact.Artifact{
				Goos:   "linux",
				Goarch: "mips",
				Gomips: "softfloat",
				Name:   "bin/mybin",
				Path:   filepath.Join(dist, "linuxmipssoftfloat", "bin", "mybin"),
				Type:   artifact.Binary,
				Extra: map[string]any{
					artifact.ExtraBinary: "mybin",
					artifact.ExtraID:     "default",
				},
			}
			windowsBuild := &artifact.Artifact{
				Goos:    "windows",
				Goarch:  "amd64",
				Goamd64: "v1",
				Name:    "bin/mybin.exe",
				Path:    filepath.Join(dist, "windowsamd64", "bin", "mybin.exe"),
				Type:    artifact.Binary,
				Extra: map[string]any{
					artifact.ExtraBinary: "mybin",
					artifact.ExtraExt:    ".exe",
					artifact.ExtraID:     "default",
				},
			}
			linuxAmd64Build := &artifact.Artifact{
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v3",
				Name:    "bin/mybin",
				Path:    filepath.Join(dist, "linuxamd64v3", "bin", "mybin"),
				Type:    artifact.Binary,
				Extra: map[string]any{
					artifact.ExtraBinary: "mybin",
					artifact.ExtraID:     "default",
				},
			}
			freebsdAmd64Build := &artifact.Artifact{
				Goos:    "freebsd",
				Goarch:  "amd64",
				Goamd64: "v3",
				Name:    "bin/mybin",
				Path:    "will be ignored",
				Type:    artifact.Binary,
				Extra: map[string]any{
					artifact.ExtraBinary: "mybin",
					artifact.ExtraID:     "default",
				},
			}
			ctx.Artifacts.Add(darwinBuild)
			ctx.Artifacts.Add(darwinUniversalBinary)
			ctx.Artifacts.Add(linux386Build)
			ctx.Artifacts.Add(linuxArmBuild)
			ctx.Artifacts.Add(linuxMipsBuild)
			ctx.Artifacts.Add(windowsBuild)
			ctx.Artifacts.Add(linuxAmd64Build)
			ctx.Artifacts.Add(freebsdAmd64Build)
			ctx.Version = "0.0.1"
			ctx.Git.CurrentTag = "v0.0.1"
			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, Pipe{}.Run(ctx))

			require.Empty(t, ctx.Artifacts.Filter(
				artifact.And(
					artifact.ByGoos("freebsd"),
					artifact.Or(
						artifact.ByType(artifact.UploadableArchive),
						artifact.ByType(artifact.UploadableBinary),
					),
				),
			).List(), "shouldn't have archived freebsd in any way")

			archives := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
			for _, arch := range archives {
				expectBin := "bin/mybin"
				if arch.Goos == "windows" {
					expectBin += ".exe"
				}
				if dets.Strip {
					expectBin = filepath.Base(expectBin)
				}
				require.Equal(t, "myid", arch.ID(), "all archives must have the archive ID set")
				require.Equal(t, []string{expectBin}, artifact.MustExtra[[]string](*arch, artifact.ExtraBinaries))
				require.Equal(t, []string{
					"README." + arch.Goos + ".md",
					"foo/bar/foobar/blah.txt",
				}, artifact.MustExtra[[]string](*arch, artifact.ExtraFiles))
				require.Empty(t, artifact.ExtraOr(*arch, artifact.ExtraBinary, ""))
			}
			require.Len(t, archives, 13)
			// TODO: should verify the artifact fields here too

			expectBin := "bin/mybin"
			if dets.Strip {
				expectBin = "mybin"
			}

			// Check archive contents
			for name, os := range map[string]string{
				"foobar_0.0.1_darwin_amd64.tar.gz":         "darwin",
				"foobar_0.0.1_darwin_all.tar.gz":           "darwin",
				"foobar_0.0.1_linux_386.tar.gz":            "linux",
				"foobar_0.0.1_linux_armv7.tar.gz":          "linux",
				"foobar_0.0.1_linux_mips_softfloat.tar.gz": "linux",
				"foobar_0.0.1_linux_amd64v3.tar.gz":        "linux",
			} {
				require.Equal(
					t,
					[]string{
						fmt.Sprintf("README.%s.md", os),
						"foo/bar/foobar/blah.txt",
						expectBin,
					},
					testlib.LsArchive(t, filepath.Join(dist, name), "tar.gz"),
				)

				header := tarInfo(t, filepath.Join(dist, name), expectBin)
				require.Equal(t, "root", header.Uname)
				require.Equal(t, "root", header.Gname)
				require.EqualValues(t, 0o755, header.Mode)
			}

			name := "foobar_0.0.1_windows_amd64.zip"
			require.Equal(
				t,
				[]string{
					"README.windows.md",
					"foo/bar/foobar/blah.txt",
					expectBin + ".exe",
				},
				testlib.LsArchive(t, filepath.Join(dist, name), "zip"),
			)
			info := zipInfo(t, filepath.Join(dist, name), expectBin+".exe")
			require.Equal(t, fs.FileMode(0o755), info.Mode())
		})
	}
}

func TestRunPipeDifferentBinaryCount(t *testing.T) {
	t.Parallel()
	// Pipe.Run adds artifacts to the context and writes archives into Dist, so
	// each subtest needs its own context and its own dist directory.
	setup := func(t *testing.T, allowDifferentBinaryCount bool) *context.Context {
		t.Helper()
		dist := filepath.Join(t.TempDir(), "dist")
		require.NoError(t, os.Mkdir(dist, 0o755))
		for _, arch := range []string{"darwinamd64", "linuxamd64"} {
			createFakeBinary(t, dist, arch, "bin/mybin")
		}
		createFakeBinary(t, dist, "darwinamd64", "bin/foobar")
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist:        dist,
			ProjectName: "foobar",
			Archives: []config.Archive{
				{
					ID:                        "myid",
					Formats:                   []string{"tar.gz"},
					Builds:                    []string{"default", "foobar"},
					NameTemplate:              defaultNameTemplate,
					AllowDifferentBinaryCount: allowDifferentBinaryCount,
				},
			},
		})

		ctx.Artifacts.Add(&artifact.Artifact{
			Goos:   "darwin",
			Goarch: "amd64",
			Name:   "bin/mybin",
			Path:   filepath.Join(dist, "darwinamd64", "bin", "mybin"),
			Type:   artifact.Binary,
			Extra: map[string]any{
				artifact.ExtraBinary: "bin/mybin",
				artifact.ExtraID:     "default",
			},
		})
		ctx.Artifacts.Add(&artifact.Artifact{
			Goos:   "darwin",
			Goarch: "amd64",
			Name:   "bin/foobar",
			Path:   filepath.Join(dist, "darwinamd64", "bin", "foobar"),
			Type:   artifact.Binary,
			Extra: map[string]any{
				artifact.ExtraBinary: "bin/foobar",
				artifact.ExtraID:     "foobar",
			},
		})
		ctx.Artifacts.Add(&artifact.Artifact{
			Goos:   "linux",
			Goarch: "amd64",
			Name:   "bin/mybin",
			Path:   filepath.Join(dist, "linuxamd64", "bin", "mybin"),
			Type:   artifact.Binary,
			Extra: map[string]any{
				artifact.ExtraBinary: "bin/mybin",
				artifact.ExtraID:     "default",
			},
		})
		ctx.Version = "0.0.1"
		ctx.Git.CurrentTag = "v0.0.1"
		return ctx
	}

	t.Run("check enabled", func(t *testing.T) {
		t.Parallel()
		err := Pipe{}.Run(setup(t, false))
		require.EqualError(t, err, "invalid archive: 0: "+ErrArchiveDifferentBinaryCount.Error())
	})

	t.Run("check disabled", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, Pipe{}.Run(setup(t, true)))
	})
}

func TestRunPipeBuildsInfoMTime(t *testing.T) {
	for _, format := range []string{"tar.gz", "zip"} {
		t.Run(format, func(t *testing.T) {
			for name, tt := range map[string]struct {
				mtime   string
				want    time.Time
				commit  time.Time
				noMTime bool
			}{
				"configured": {
					mtime: "2008-01-02T15:04:06Z",
					want:  time.Date(2008, 1, 2, 15, 4, 6, 0, time.UTC),
				},
				"templated": {
					mtime:  "{{ .CommitDate }}",
					want:   time.Date(2009, 2, 4, 6, 8, 10, 0, time.UTC),
					commit: time.Date(2009, 2, 4, 6, 8, 10, 0, time.UTC),
				},
				"unset": {
					want:    time.Date(2020, 3, 4, 5, 6, 8, 0, time.UTC),
					noMTime: true,
				},
			} {
				t.Run(name, func(t *testing.T) {
					dist := t.TempDir()
					binPath := filepath.Join(dist, "linuxamd64", "mybin")
					require.NoError(t, os.MkdirAll(filepath.Dir(binPath), 0o755))
					require.NoError(t, os.WriteFile(binPath, []byte("binary"), 0o755))
					sourceMTime := time.Date(2020, 3, 4, 5, 6, 8, 0, time.UTC)
					require.NoError(t, os.Chtimes(binPath, sourceMTime, sourceMTime))

					buildsInfo := config.FileInfo{Mode: 0o755, MTime: tt.mtime}
					if tt.noMTime {
						buildsInfo.MTime = ""
					}
					ctx := testctx.WrapWithCfg(t.Context(),
						config.Project{
							Dist: dist,
							Archives: []config.Archive{
								{
									ID:           "default",
									IDs:          []string{"default"},
									NameTemplate: "archive",
									Formats:      []string{format},
									Files:        []config.File{{Source: "missing*", Default: true}},
									BuildsInfo:   buildsInfo,
								},
							},
						},
						testctx.WithVersion("0.0.1"),
						testctx.WithCurrentTag("v0.0.1"))
					if !tt.commit.IsZero() {
						ctx.Git.CommitDate = tt.commit
					}
					ctx.Artifacts.Add(&artifact.Artifact{
						Goos:    "linux",
						Goarch:  "amd64",
						Goamd64: "v1",
						Name:    "mybin",
						Path:    binPath,
						Type:    artifact.Binary,
						Extra: map[string]any{
							artifact.ExtraBinary: "mybin",
							artifact.ExtraID:     "default",
						},
					})

					require.NoError(t, Pipe{}.Default(ctx))
					require.NoError(t, Pipe{}.Run(ctx))
					got := archiveBinaryModTime(t, filepath.Join(dist, "archive."+format), format, "mybin")
					require.Equal(t, tt.want.Unix(), got.Unix())
				})
			}
		})
	}
}

func TestRunPipeInvalidBuildsInfoMTime(t *testing.T) {
	dist := t.TempDir()
	binPath := filepath.Join(dist, "linuxamd64", "mybin")
	require.NoError(t, os.MkdirAll(filepath.Dir(binPath), 0o755))
	require.NoError(t, os.WriteFile(binPath, []byte("binary"), 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		Archives: []config.Archive{
			{
				ID:           "default",
				IDs:          []string{"default"},
				NameTemplate: "archive",
				Formats:      []string{"zip"},
				Files:        []config.File{{Source: "missing*", Default: true}},
				BuildsInfo: config.FileInfo{
					MTime: "not-a-date",
				},
			},
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "linux",
		Goarch: "amd64",
		Name:   "mybin",
		Path:   binPath,
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraID:     "default",
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.ErrorContains(t, Pipe{}.Run(ctx), "failed to parse not-a-date")
}

func TestRunPipeDistinctCPUVariants(t *testing.T) {
	dist := t.TempDir()
	for _, variant := range []string{"v8.0", "v9.0"} {
		binPath := filepath.Join(dist, "linuxarm64"+variant, "mybin")
		require.NoError(t, os.MkdirAll(filepath.Dir(binPath), 0o755))
		require.NoError(t, os.WriteFile(binPath, []byte(variant), 0o755))
	}
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist: dist,
			Archives: []config.Archive{
				{
					ID:           "default",
					IDs:          []string{"default"},
					NameTemplate: "archive_{{ .Os }}_{{ .Arch }}_{{ .Arm64 }}",
					Formats:      []string{"tar.gz"},
					Files:        []config.File{{Source: "missing*", Default: true}},
				},
			},
		},
		testctx.WithVersion("0.0.1"),
		testctx.WithCurrentTag("v0.0.1"))
	for _, variant := range []string{"v8.0", "v9.0"} {
		ctx.Artifacts.Add(&artifact.Artifact{
			Goos:    "linux",
			Goarch:  "arm64",
			Goarm64: variant,
			Name:    "mybin",
			Path:    filepath.Join(dist, "linuxarm64"+variant, "mybin"),
			Type:    artifact.Binary,
			Extra: map[string]any{
				artifact.ExtraBinary: "mybin",
				artifact.ExtraID:     "default",
			},
		})
	}

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Run(ctx))

	archives := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
	require.Len(t, archives, 2)
	for _, variant := range []string{"v8.0", "v9.0"} {
		path := filepath.Join(dist, "archive_linux_arm64_"+variant+".tar.gz")
		require.Equal(t, []string{"mybin"}, testlib.LsArchive(t, path, "tar.gz"))
		require.Equal(t, variant, string(testlib.GetFileFromArchive(t, path, "tar.gz", "mybin")))
	}
}

func TestRunPipeNoBinaries(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        dist,
		ProjectName: "foobar",
		Archives: []config.Archive{{
			Builds: []string{"not-default"},
		}},
	}, testctx.WithVersion("0.0.1"), testctx.WithCurrentTag("v1.0.0"))

	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "linux",
		Goarch: "amd64",
		Name:   "bin/mybin",
		Path:   filepath.Join(dist, "linuxamd64", "bin", "mybin"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "bin/mybin",
			artifact.ExtraID:     "default",
		},
	})
	require.NoError(t, Pipe{}.Run(ctx))
}

func zipInfo(t *testing.T, path, name string) fs.FileInfo {
	t.Helper()
	return zipFile(t, path, name).FileInfo()
}

func zipFile(t *testing.T, path, name string) *zip.File {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()
	info, err := f.Stat()
	require.NoError(t, err)
	r, err := zip.NewReader(f, info.Size())
	require.NoError(t, err)
	for _, next := range r.File {
		if next.Name == name {
			return next
		}
	}
	t.Fatalf("could not find %q in %q", name, path)
	return nil
}

func archiveBinaryModTime(t *testing.T, path, format, name string) time.Time {
	t.Helper()
	switch format {
	case "tar.gz":
		return tarInfo(t, path, name).ModTime
	case "zip":
		return zipFile(t, path, name).Modified
	}
	t.Fatalf("unsupported format %q", format)
	return time.Time{}
}

func tarInfo(t *testing.T, path, name string) *tar.Header {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()
	gr, err := gzip.NewReader(f)
	require.NoError(t, err)
	defer gr.Close()
	r := tar.NewReader(gr)
	for {
		next, err := r.Next()
		if err == io.EOF {
			break
		}
		if next.Name == name {
			return next
		}
	}
	t.Fatalf("could not find %q in %q", name, path)
	return nil
}

func TestRunPipeBinary(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "darwinamd64"), 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "windowsamd64"), 0o755))
	f, err := os.Create(filepath.Join(dist, "darwinamd64", "mybin"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	f, err = os.Create(filepath.Join(dist, "windowsamd64", "mybin.exe"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	f, err = os.Create(filepath.Join(dist, "windowsamd64", "myotherbin"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	f, err = os.Create(filepath.Join(folder, "README.md"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist: dist,
			Archives: []config.Archive{
				{
					Formats:      []string{"binary"},
					NameTemplate: defaultBinaryNameTemplate,
					Builds:       []string{"default", "default2"},
				},
			},
		},
		testctx.WithVersion("0.0.1"),
		testctx.WithCurrentTag("v0.0.1"))

	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "darwin",
		Goarch: "amd64",
		Name:   "mybin",
		Path:   filepath.Join(dist, "darwinamd64", "mybin"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraID:     "default",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "darwin",
		Goarch: "all",
		Name:   "myunibin",
		Path:   filepath.Join(dist, "darwinamd64", "mybin"),
		Type:   artifact.UniversalBinary,
		Extra: map[string]any{
			artifact.ExtraBinary:   "myunibin",
			artifact.ExtraID:       "default",
			artifact.ExtraReplaces: true,
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "windows",
		Goarch: "amd64",
		Name:   "mybin.exe",
		Path:   filepath.Join(dist, "windowsamd64", "mybin.exe"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraExt:    ".exe",
			artifact.ExtraID:     "default",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "windows",
		Goarch: "amd64",
		Name:   "myotherbin.exe",
		Path:   filepath.Join(dist, "windowsamd64", "myotherbin.exe"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "myotherbin",
			artifact.ExtraExt:    ".exe",
			artifact.ExtraID:     "default2",
		},
	})

	require.NoError(t, Pipe{}.Run(ctx))
	binaries := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableBinary))
	require.Len(t, binaries.List(), 4)
	darwinThin := binaries.Filter(artifact.And(
		artifact.ByGoos("darwin"),
		artifact.ByGoarch("amd64"),
	)).List()[0]
	darwinUniversal := binaries.Filter(artifact.And(
		artifact.ByGoos("darwin"),
		artifact.ByGoarch("all"),
	)).List()[0]
	require.True(t, artifact.MustExtra[bool](*darwinUniversal, artifact.ExtraReplaces))
	windows := binaries.Filter(artifact.ByGoos("windows")).List()[0]
	windows2 := binaries.Filter(artifact.ByGoos("windows")).List()[1]
	require.Equal(t, "mybin_0.0.1_darwin_amd64", darwinThin.Name)
	require.Equal(t, "mybin", artifact.MustExtra[string](*darwinThin, artifact.ExtraBinary))
	testlib.RequireNoExtraField(t, darwinThin, artifact.ExtraReplaces)
	require.Equal(t, "myunibin_0.0.1_darwin_all", darwinUniversal.Name)
	require.Equal(t, "myunibin", artifact.MustExtra[string](*darwinUniversal, artifact.ExtraBinary))
	require.Equal(t, "mybin_0.0.1_windows_amd64.exe", windows.Name)
	testlib.RequireNoExtraField(t, windows, artifact.ExtraReplaces)
	require.Equal(t, "mybin.exe", artifact.MustExtra[string](*windows, artifact.ExtraBinary))
	require.Equal(t, "myotherbin_0.0.1_windows_amd64.exe", windows2.Name)
	require.Equal(t, "myotherbin.exe", artifact.MustExtra[string](*windows2, artifact.ExtraBinary))
	testlib.RequireNoExtraField(t, windows2, artifact.ExtraReplaces)
}

func TestRunPipeBinaryInSubdirectory(t *testing.T) {
	t.Parallel()
	dist := t.TempDir()
	for _, bin := range []string{"bin/mybin", "bin/mybin.exe"} {
		path := filepath.Join(dist, "build", bin)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte("binary"), 0o755))
	}
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist: dist,
			Archives: []config.Archive{
				{
					Formats:      []string{"binary"},
					NameTemplate: defaultBinaryNameTemplate,
				},
			},
		},
		testctx.WithVersion("0.0.1"),
		testctx.WithCurrentTag("v0.0.1"))

	// a build with "binary: bin/mybin"
	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "linux",
		Goarch: "amd64",
		Name:   "bin/mybin",
		Path:   filepath.Join(dist, "build", "bin", "mybin"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraID:     "default",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "windows",
		Goarch: "amd64",
		Name:   "bin/mybin.exe",
		Path:   filepath.Join(dist, "build", "bin", "mybin.exe"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraExt:    ".exe",
			artifact.ExtraID:     "default",
		},
	})

	require.NoError(t, Pipe{}.Run(ctx))
	binaries := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableBinary))
	linux := binaries.Filter(artifact.ByGoos("linux")).List()[0]
	require.Equal(t, "mybin_0.0.1_linux_amd64", linux.Name)
	require.Equal(t, "mybin", artifact.MustExtra[string](*linux, artifact.ExtraBinary))
	windows := binaries.Filter(artifact.ByGoos("windows")).List()[0]
	require.Equal(t, "mybin_0.0.1_windows_amd64.exe", windows.Name)
	require.Equal(t, "mybin.exe", artifact.MustExtra[string](*windows, artifact.ExtraBinary))
}

func TestRunPipeDistRemoved(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist: "/tmp/path/to/nope",
			Archives: []config.Archive{
				{
					NameTemplate: "nope",
					Formats:      []string{"zip"},
					Builds:       []string{"default"},
				},
			},
		},
		testctx.WithCurrentTag("v0.0.1"))

	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "windows",
		Goarch: "amd64",
		Name:   "mybin.exe",
		Path:   filepath.Join("/tmp/path/to/nope", "windowsamd64", "mybin.exe"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraExt:    ".exe",
			artifact.ExtraID:     "default",
		},
	})
	// not checking on error msg because it may change depending on OS/version
	require.Error(t, Pipe{}.Run(ctx))
}

func TestRunPipeInvalidGlob(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "darwinamd64"), 0o755))
	f, err := os.Create(filepath.Join(dist, "darwinamd64", "mybin"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist: dist,
			Archives: []config.Archive{
				{
					Builds:       []string{"default"},
					NameTemplate: "foo",
					Formats:      []string{"zip"},
					Files: []config.File{
						{Source: "[x-]"},
					},
				},
			},
		},
		testctx.WithCurrentTag("v0.0.1"))

	ctx.Git.CurrentTag = "v0.0.1"
	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "darwin",
		Goarch: "amd64",
		Name:   "mybin",
		Path:   filepath.Join("dist", "darwinamd64", "mybin"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraID:     "default",
		},
	})
	require.EqualError(t, Pipe{}.Run(ctx), `failed to find files to archive: globbing failed for pattern [x-]: compile glob pattern: unexpected end of input`)
}

func TestRunPipeNameTemplateWithSpace(t *testing.T) {
	folder := testlib.Mktmp(t)
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "darwinamd64"), 0o755))
	f, err := os.Create(filepath.Join(dist, "darwinamd64", "mybin"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist: dist,
			Archives: []config.Archive{
				{
					Builds:       []string{"default"},
					NameTemplate: " foo_{{.Os}}_{{.Arch}} ",
					Formats:      []string{"zip"},
				},
				{
					Builds:       []string{"default"},
					NameTemplate: " foo_{{.Os}}_{{.Arch}} ",
					Formats:      []string{"binary"},
				},
			},
		},
		testctx.WithCurrentTag("v0.0.1"))

	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "darwin",
		Goarch: "amd64",
		Name:   "mybin",
		Path:   filepath.Join("dist", "darwinamd64", "mybin"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraID:     "default",
		},
	})
	require.NoError(t, Pipe{}.Run(ctx))
	list := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableBinary)).List()
	require.Len(t, list, 1)
	require.Equal(t, "foo_darwin_amd64", list[0].Name)
	list = ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
	require.Len(t, list, 1)
	require.Equal(t, "foo_darwin_amd64.zip", list[0].Name)
}

func TestRunPipeInvalidNameTemplate(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "darwinamd64"), 0o755))
	f, err := os.Create(filepath.Join(dist, "darwinamd64", "mybin"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist: dist,
			Archives: []config.Archive{
				{
					Builds:       []string{"default"},
					NameTemplate: "foo{{ .fff }",
					Formats:      []string{"zip"},
				},
			},
		},
		testctx.WithCurrentTag("v0.0.1"))

	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "darwin",
		Goarch: "amd64",
		Name:   "mybin",
		Path:   filepath.Join("dist", "darwinamd64", "mybin"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraID:     "default",
		},
	})
	testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
}

func TestRunPipeInvalidFilesNameTemplate(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "darwinamd64"), 0o755))
	f, err := os.Create(filepath.Join(dist, "darwinamd64", "mybin"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist: dist,
			Archives: []config.Archive{
				{
					Builds:       []string{"default"},
					NameTemplate: "foo",
					Formats:      []string{"zip"},
					Files: []config.File{
						{Source: "{{.asdsd}"},
					},
				},
			},
		},
		testctx.WithCurrentTag("v0.0.1"))

	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "darwin",
		Goarch: "amd64",
		Name:   "mybin",
		Path:   filepath.Join("dist", "darwinamd64", "mybin"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraID:     "default",
		},
	})
	testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
}

func TestRunPipeInvalidWrapInDirectoryTemplate(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "darwinamd64"), 0o755))
	f, err := os.Create(filepath.Join(dist, "darwinamd64", "mybin"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist: dist,
			Archives: []config.Archive{
				{
					Builds:          []string{"default"},
					NameTemplate:    "foo",
					WrapInDirectory: "foo{{ .fff }",
					Formats:         []string{"zip"},
				},
			},
		},
		testctx.WithCurrentTag("v0.0.1"))

	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "darwin",
		Goarch: "amd64",
		Name:   "mybin",
		Path:   filepath.Join("dist", "darwinamd64", "mybin"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraID:     "default",
		},
	})
	testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
}

func TestRunPipeWrap(t *testing.T) {
	folder := testlib.Mktmp(t)
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "darwinamd64"), 0o755))
	f, err := os.Create(filepath.Join(dist, "darwinamd64", "mybin"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	f, err = os.Create(filepath.Join(folder, "README.md"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist: dist,
			Archives: []config.Archive{
				{
					Builds:          []string{"default"},
					NameTemplate:    "foo",
					WrapInDirectory: "foo_{{ .Os }}",
					Formats:         []string{"tar.gz"},
					Files: []config.File{
						{Source: "README.*"},
					},
				},
			},
		},
		testctx.WithCurrentTag("v0.0.1"))

	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "darwin",
		Goarch: "amd64",
		Name:   "mybin",
		Path:   filepath.Join("dist", "darwinamd64", "mybin"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraID:     "default",
		},
	})
	require.NoError(t, Pipe{}.Run(ctx))

	archives := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
	require.Len(t, archives, 1)
	require.Equal(t, "foo_darwin", artifact.MustExtra[string](*archives[0], artifact.ExtraWrappedIn))

	require.ElementsMatch(
		t,
		[]string{"foo_darwin/README.md", "foo_darwin/mybin"},
		testlib.LsArchive(t, filepath.Join(dist, "foo.tar.gz"), "tar.gz"),
	)
}

func TestDefault(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Archives: []config.Archive{},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.NotEmpty(t, ctx.Config.Archives[0].NameTemplate)
	require.Equal(t, "tar.gz", ctx.Config.Archives[0].Formats[0])
	require.NotEmpty(t, ctx.Config.Archives[0].Files)
	require.Equal(t, fs.FileMode(0o755), ctx.Config.Archives[0].BuildsInfo.Mode)
	require.Empty(t, ctx.Config.Archives[0].Zstd)
}

func TestRunPipeZstdInvalid(t *testing.T) {
	for _, format := range []string{"tar.zst", "tzst", "zip"} {
		t.Run(format, func(t *testing.T) {
			cfg := config.Archive{
				ID:           "test",
				NameTemplate: "test",
				Formats:      []string{format},
				Files:        []config.File{{Source: "no-matching-files*"}},
				Zstd:         config.Zstd{Level: "invalid"},
			}
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist:     t.TempDir(),
				Archives: []config.Archive{cfg},
			})
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   "binary",
				Path:   "archive.go",
				Type:   artifact.Binary,
				Goos:   "linux",
				Goarch: "amd64",
			})
			require.NoError(t, Pipe{}.Default(ctx))
			require.Equal(t, cfg.Zstd, ctx.Config.Archives[0].Zstd)
			err := Pipe{}.Run(ctx)
			archives := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
			if format != "zip" {
				require.EqualError(t, err, `invalid zstd level "invalid": must be fastest, default, better, or best`)
				require.Empty(t, archives)
				return
			}
			require.NoError(t, err)
			require.Len(t, archives, 1)
		})
	}
}

func TestDefaultSet(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Archives: []config.Archive{
			{
				Builds:       []string{"default"},
				NameTemplate: "foo",
				Formats:      []string{"zip"},
				Files: []config.File{
					{Source: "foo"},
				},
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, "foo", ctx.Config.Archives[0].NameTemplate)
	require.Equal(t, "zip", ctx.Config.Archives[0].Formats[0])
	require.Equal(t, config.File{Source: "foo"}, ctx.Config.Archives[0].Files[0])
}

func TestDefaultMixFormats(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Archives: []config.Archive{
			{
				Formats: []string{"tar.gz", "binary"},
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, defaultBinaryNameTemplate, ctx.Config.Archives[0].NameTemplate)
}

func TestDefaultNoFiles(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Archives: []config.Archive{
			{
				Formats: []string{"tar.gz"},
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, defaultNameTemplate, ctx.Config.Archives[0].NameTemplate)
}

func TestDefaultFormatBinary(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Archives: []config.Archive{
			{
				Formats: []string{"binary"},
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, defaultBinaryNameTemplate, ctx.Config.Archives[0].NameTemplate)
}

func TestFormatFor(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Archives: []config.Archive{
			{
				Builds:  []string{"default"},
				Formats: []string{"tar.gz", "tar.xz"},
				FormatOverrides: []config.FormatOverride{
					{
						Goos:    "windows",
						Formats: []string{"zip", "7z"},
					},
					{
						Goos:    "darwin",
						Formats: []string{"none"},
					},
				},
			},
		},
	})

	require.Equal(t, []string{"zip", "7z"}, packageFormats(ctx.Config.Archives[0], "windows"))
	require.Equal(t, []string{"tar.gz", "tar.xz"}, packageFormats(ctx.Config.Archives[0], "linux"))
	require.Equal(t, []string{"none"}, packageFormats(ctx.Config.Archives[0], "darwin"))
}

func TestBinaryOverride(t *testing.T) {
	folder := testlib.Mktmp(t)
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "darwinamd64"), 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "windowsamd64"), 0o755))
	f, err := os.Create(filepath.Join(dist, "darwinamd64", "mybin"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	f, err = os.Create(filepath.Join(dist, "windowsamd64", "mybin.exe"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	f, err = os.Create(filepath.Join(folder, "README.md"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist:        dist,
			ProjectName: "foobar",
			Archives: []config.Archive{
				{
					Builds:       []string{"default"},
					NameTemplate: defaultNameTemplate,
					Files: []config.File{
						{Source: "README.*"},
					},
					Formats: []string{"tar.gz", "zip"},
					FormatOverrides: []config.FormatOverride{
						{
							Goos:    "windows",
							Formats: []string{"binary"},
						},
					},
				},
			},
		},
		testctx.WithCurrentTag("v0.0.1"))

	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "darwin",
		Goarch: "amd64",
		Name:   "mybin",
		Path:   filepath.Join(dist, "darwinamd64", "mybin"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraID:     "default",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "windows",
		Goarch: "amd64",
		Name:   "mybin.exe",
		Path:   filepath.Join(dist, "windowsamd64", "mybin.exe"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraExt:    ".exe",
			artifact.ExtraID:     "default",
		},
	})
	ctx.Version = "0.0.1"

	require.NoError(t, Pipe{}.Run(ctx))
	archives := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive))

	darwins := archives.Filter(artifact.ByGoos("darwin")).List()
	require.Len(t, darwins, 2)
	for _, darwin := range darwins {
		format := darwin.Format()
		require.Contains(t, []string{"tar.gz", "zip"}, format)
		require.Equal(t, "foobar_0.0.1_darwin_amd64."+format, darwin.Name)
		require.Empty(t, artifact.ExtraOr(*darwin, artifact.ExtraWrappedIn, ""))
	}

	archives = ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableBinary))
	windows := archives.Filter(artifact.ByGoos("windows")).List()[0]
	require.Equal(t, "foobar_0.0.1_windows_amd64.exe", windows.Name)
	require.Empty(t, artifact.ExtraOr(*windows, artifact.ExtraWrappedIn, ""))
	require.Equal(t, "mybin.exe", artifact.MustExtra[string](*windows, artifact.ExtraBinary))
}

func TestRunPipeSameArchiveFilename(t *testing.T) {
	folder := testlib.Mktmp(t)
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "darwinamd64"), 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(dist, "windowsamd64"), 0o755))
	f, err := os.Create(filepath.Join(dist, "darwinamd64", "mybin"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	f, err = os.Create(filepath.Join(dist, "windowsamd64", "mybin.exe"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist:        dist,
			ProjectName: "foobar",
			Archives: []config.Archive{
				{
					Builds:       []string{"default"},
					NameTemplate: "same-filename",
					Files: []config.File{
						{Source: "README.*"},
						{Source: "./foo/**/*"},
					},
					Formats: []string{"tar.gz"},
				},
			},
		})

	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "darwin",
		Goarch: "amd64",
		Name:   "mybin",
		Path:   filepath.Join(dist, "darwinamd64", "mybin"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraID:     "default",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Goos:   "windows",
		Goarch: "amd64",
		Name:   "mybin.exe",
		Path:   filepath.Join(dist, "windowsamd64", "mybin.exe"),
		Type:   artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraExt:    ".exe",
			artifact.ExtraID:     "default",
		},
	})
	ctx.Version = "0.0.1"
	ctx.Git.CurrentTag = "v0.0.1"
	err = Pipe{}.Run(ctx)
	require.ErrorContains(t, err, "same-filename.tar.gz already exists. Check your archive name template")
}

func TestDuplicateFilesInsideArchive(t *testing.T) {
	folder := t.TempDir()

	f, err := os.CreateTemp(folder, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, f.Close()) })

	ff, err := os.CreateTemp(folder, "")
	require.NoError(t, err)
	require.NoError(t, ff.Close())
	a, err := archive.New(f, "tar.gz", config.Archive{})
	require.NoError(t, err)
	a = NewEnhancedArchive(a, "")
	t.Cleanup(func() {
		require.NoError(t, a.Close())
	})

	require.NoError(t, a.Add(config.File{
		Source:      ff.Name(),
		Destination: "foo",
	}))
	require.ErrorIs(t, a.Add(config.File{
		Source:      ff.Name(),
		Destination: "foo",
	}), fs.ErrExist)
}

func TestWrapInDirectory(t *testing.T) {
	t.Run("false", func(t *testing.T) {
		require.Empty(t, wrapFolder(config.Archive{
			WrapInDirectory: "false",
		}))
	})
	t.Run("true", func(t *testing.T) {
		require.Equal(t, "foo", wrapFolder(config.Archive{
			WrapInDirectory: "true",
			NameTemplate:    "foo",
		}))
	})
	t.Run("custom", func(t *testing.T) {
		require.Equal(t, "foobar", wrapFolder(config.Archive{
			WrapInDirectory: "foobar",
		}))
	})
}

func TestSeveralArchivesWithTheSameID(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Archives: []config.Archive{
			{
				ID: "a",
			},
			{
				ID: "a",
			},
		},
	})

	require.EqualError(t, Pipe{}.Default(ctx), "found 2 archives with the ID 'a', please fix your config")
}

func TestArchive_globbing(t *testing.T) {
	assertGlob := func(t *testing.T, files []config.File, expected []string) {
		t.Helper()
		bin, err := os.CreateTemp(t.TempDir(), "binary")
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, bin.Close()) })
		dist := t.TempDir()
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Archives: []config.Archive{
				{
					Builds:       []string{"default"},
					Formats:      []string{"tar.gz"},
					NameTemplate: "foo",
					Files:        files,
				},
			},
		})

		ctx.Artifacts.Add(&artifact.Artifact{
			Goos:   "darwin",
			Goarch: "amd64",
			Name:   "foobin",
			Path:   bin.Name(),
			Type:   artifact.Binary,
			Extra: map[string]any{
				artifact.ExtraID: "default",
			},
		})

		require.NoError(t, Pipe{}.Run(ctx))
		require.Equal(t, append(expected, "foobin"), testlib.LsArchive(t, filepath.Join(dist, "foo.tar.gz"), "tar.gz"))
	}

	t.Run("exact src file", func(t *testing.T) {
		assertGlob(t, []config.File{{Source: "testdata/a/a.txt"}}, []string{"testdata/a/a.txt"})
	})

	t.Run("exact src file with dst", func(t *testing.T) {
		assertGlob(t, []config.File{
			{
				Source:      "testdata/a/a.txt",
				Destination: "foo/",
			},
		}, []string{"foo"})
	})

	t.Run("glob src", func(t *testing.T) {
		assertGlob(t, []config.File{
			{Source: "testdata/**/*.txt"},
		}, []string{
			"testdata/a/a.txt",
			"testdata/a/b/a.txt",
			"testdata/a/b/c/d.txt",
		})
	})

	t.Run("glob src with dst", func(t *testing.T) {
		assertGlob(t, []config.File{
			{
				Source:      "testdata/**/*.txt",
				Destination: "var/yada",
			},
		}, []string{
			"var/yada/a.txt",
			"var/yada/b/a.txt",
			"var/yada/b/c/d.txt",
		})
	})

	t.Run("glob src with dst stripping parent", func(t *testing.T) {
		assertGlob(t, []config.File{
			{
				Source:      "testdata/**/*.txt",
				Destination: "var/yada",
				StripParent: true,
			},
		}, []string{
			"var/yada/a.txt",
			"var/yada/d.txt",
		})
	})
}

func TestInvalidFormat(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: t.TempDir(),
		Archives: []config.Archive{
			{
				ID:           "foo",
				NameTemplate: "foo",
				Meta:         true,
				Formats:      []string{"7z"},
			},
		},
	})

	require.EqualError(t, Pipe{}.Run(ctx), "invalid archive format: 7z")
}

func TestIssue3803(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: t.TempDir(),
		Archives: []config.Archive{
			{
				ID:           "foo",
				NameTemplate: "foo",
				Meta:         true,
				Formats:      []string{"zip"},
				Files: []config.File{
					{Source: "./testdata/a/a.txt"},
				},
			},
			{
				ID:           "foobar",
				NameTemplate: "foobar",
				Meta:         true,
				Formats:      []string{"zip"},
				Files: []config.File{
					{Source: "./testdata/a/b/a.txt"},
				},
			},
		},
	})

	require.NoError(t, Pipe{}.Run(ctx))
	archives := ctx.Artifacts.List()
	require.Len(t, archives, 2)
}

func TestExtraFormatWhenOverride(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: t.TempDir(),
		Archives: []config.Archive{
			{
				ID:           "foo",
				NameTemplate: "foo",
				Formats:      []string{"tar.gz"},
				FormatOverrides: []config.FormatOverride{{
					Goos:    "windows",
					Formats: []string{"zip"},
				}},
				Files: []config.File{
					{Source: "./testdata/a/a.txt"},
				},
			},
		},
	})

	windowsBuild := &artifact.Artifact{
		Goos:    "windows",
		Goarch:  "amd64",
		Goamd64: "v1",
		Name:    "bin/mybin.exe",
		Path:    filepath.Join(ctx.Config.Dist, "windowsamd64", "bin", "mybin.exe"),
		Type:    artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraExt:    ".exe",
			artifact.ExtraID:     "default",
		},
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(windowsBuild.Path), 0o755))
	f, err := os.Create(windowsBuild.Path)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx.Artifacts.Add(windowsBuild)
	require.NoError(t, Pipe{}.Run(ctx))
	archives := ctx.Artifacts.Filter(artifact.ByFormats("zip")).List()
	require.Len(t, archives, 1)
}

func TestSkip(t *testing.T) {
	t.Run("skip", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context(), testctx.Skip(skips.Archive))
		require.True(t, Pipe{}.Skip(ctx))
	})
	t.Run("dont skip", func(t *testing.T) {
		require.False(t, Pipe{}.Skip(testctx.Wrap(t.Context())))
	})
}

func TestFormatOverrideWithNoFormatOrNoGoos(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.Mkdir(dist, 0o755))
	createFakeBinary(t, dist, "windowsamd64", "mybin.exe")

	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist:        dist,
			ProjectName: "foobar",
			Archives: []config.Archive{
				{
					Formats:      []string{"zip"},
					NameTemplate: defaultNameTemplate,
					FormatOverrides: []config.FormatOverride{
						{Goos: "windows"},
						{Formats: []string{"tgz"}},
					},
				},
			},
		},
		testctx.WithVersion("0.0.1"),
		testctx.WithCurrentTag("v0.0.1"))

	windowsBuild := &artifact.Artifact{
		Goos:    "windows",
		Goarch:  "amd64",
		Goamd64: "v1",
		Name:    "mybin.exe",
		Path:    filepath.Join(dist, "windowsamd64", "mybin.exe"),
		Type:    artifact.Binary,
		Extra: map[string]any{
			artifact.ExtraBinary: "mybin",
			artifact.ExtraExt:    ".exe",
			artifact.ExtraID:     "default",
		},
	}
	ctx.Artifacts.Add(windowsBuild)

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Run(ctx))

	archives := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
	require.Len(t, archives, 1)

	windowsArchive := archives[0]
	require.Equal(t, "windows", windowsArchive.Goos)
	require.Equal(t, "zip", windowsArchive.Format())
	require.Equal(t, "foobar_0.0.1_windows_amd64.zip", windowsArchive.Name)

	contents := testlib.LsArchive(t, windowsArchive.Path, "zip")
	require.Contains(t, contents, "mybin.exe")
}

func TestDefaultDeprecatd(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Archives: []config.Archive{
			{
				Format: "tar.gz",
				FormatOverrides: []config.FormatOverride{
					{
						Format: "zip",
					},
				},
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.True(t, ctx.Deprecated)
	require.Equal(t, "tar.gz", ctx.Config.Archives[0].Formats[0])
	require.Equal(t, "zip", ctx.Config.Archives[0].FormatOverrides[0].Formats[0])
}

func listArchiveEntries(t *testing.T, p, format string) []string {
	t.Helper()
	switch format {
	case "tar.zst", "tzst":
		f, err := os.Open(p)
		require.NoError(t, err)
		t.Cleanup(func() { _ = f.Close() })
		zr, err := zstd.NewReader(f)
		require.NoError(t, err)
		t.Cleanup(zr.Close)
		tr := tar.NewReader(zr)
		var entries []string
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			require.NoError(t, err)
			entries = append(entries, hdr.Name)
		}
		return entries
	default:
		return testlib.LsArchive(t, p, format)
	}
}

func readBareBytes(t *testing.T, p, format string) []byte {
	t.Helper()
	f, err := os.Open(p)
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	switch format {
	case "gz":
		gr, err := gzip.NewReader(f)
		require.NoError(t, err)
		t.Cleanup(func() { _ = gr.Close() })
		data, err := io.ReadAll(gr)
		require.NoError(t, err)
		return data
	case "xz":
		xr, err := xz.NewReader(f)
		require.NoError(t, err)
		data, err := io.ReadAll(xr)
		require.NoError(t, err)
		return data
	default:
		t.Fatalf("unexpected bare format %q", format)
		return nil
	}
}

func TestArchiveOutputMetadata(t *testing.T) {
	t.Run("wrapped unwrapped stripped and unstripped across supported container formats", func(t *testing.T) {
		for _, format := range []string{"tar", "tar.gz", "tgz", "tar.xz", "txz", "tar.zst", "tzst", "zip"} {
			for _, tc := range []struct {
				name      string
				wrap      string
				strip     bool
				binName   string
				wantEntry string
				wantBase  string
			}{
				{name: "plain", binName: "tool", wantEntry: "tool", wantBase: "tool"},
				{name: "wrapped", wrap: "tool_1.0.0", binName: "tool", wantEntry: "tool_1.0.0/tool", wantBase: "tool"},
				{name: "nested unstripped", wrap: "tool_1.0.0", binName: "bin/tool", wantEntry: "tool_1.0.0/bin/tool", wantBase: "tool"},
				{name: "nested stripped", wrap: "tool_1.0.0", strip: true, binName: "bin/tool", wantEntry: "tool_1.0.0/tool", wantBase: "tool"},
				{name: "unwrapped stripped", strip: true, binName: "bin/tool.exe", wantEntry: "tool.exe", wantBase: "tool.exe"},
			} {
				t.Run(format+"/"+tc.name, func(t *testing.T) {
					dist := t.TempDir()
					binPath := filepath.Join(dist, "bin-src")
					require.NoError(t, os.WriteFile(binPath, []byte("binary"), 0o755))

					ctx := testctx.WrapWithCfg(t.Context(), config.Project{
						Dist: dist,
						Archives: []config.Archive{{
							ID:                   "default",
							Formats:              []string{format},
							NameTemplate:         "tool_1.0.0_linux_amd64",
							WrapInDirectory:      tc.wrap,
							StripBinaryDirectory: tc.strip,
						}},
					})
					ctx.Artifacts.Add(&artifact.Artifact{
						Type:    artifact.Binary,
						Name:    tc.binName,
						Path:    binPath,
						Goos:    "linux",
						Goarch:  "amd64",
						Goamd64: "v1",
						GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
						Extra: map[string]any{
							artifact.ExtraID:      "default",
							artifact.ExtraBuilder: "go",
						},
					})

					require.NoError(t, Pipe{}.Default(ctx))
					require.NoError(t, Pipe{}.Run(ctx))

					archives := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
					require.Len(t, archives, 1)
					art := archives[0]
					require.NotNil(t, art.ArchiveOutput)
					require.Empty(t, art.ArchiveOutput.UnsupportedReason)
					require.Equal(t, []artifact.ArchiveMember{{
						EntryName:   tc.wantEntry,
						RawBasename: tc.wantBase,
						GOOS:        "linux",
						Target:      artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"},
					}}, art.ArchiveOutput.Members)

					entries := listArchiveEntries(t, art.Path, format)
					require.Equal(t, []string{tc.wantEntry}, entries)
				})
			}
		}
	})

	t.Run("multi-executable container preserves all executable members and excludes extra files and safe symlinks", func(t *testing.T) {
		srcDir := t.TempDir()
		readmePath := filepath.Join(srcDir, "README.md")
		require.NoError(t, os.WriteFile(readmePath, []byte("readme"), 0o644))
		linkPath := filepath.Join(srcDir, "README-link.md")
		hasSymlink := true
		if err := os.Symlink("README.md", linkPath); err != nil {
			if runtime.GOOS == "windows" {
				hasSymlink = false
			} else {
				require.NoError(t, err)
			}
		}

		dist := t.TempDir()
		bin1 := filepath.Join(dist, "bin1")
		bin2 := filepath.Join(dist, "bin2")
		require.NoError(t, os.WriteFile(bin1, []byte("bin-one"), 0o755))
		require.NoError(t, os.WriteFile(bin2, []byte("bin-two"), 0o755))

		files := []config.File{
			{Source: filepath.ToSlash(readmePath), Destination: "README.md"},
		}
		if hasSymlink {
			files = append(files, config.File{Source: filepath.ToSlash(linkPath), Destination: "README-link.md"})
		}

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Archives: []config.Archive{{
				ID:              "default",
				Formats:         []string{"tar.gz"},
				NameTemplate:    "suite_1.0.0_linux_amd64",
				WrapInDirectory: "suite_1.0.0",
				Files:           files,
			}},
		})
		for _, spec := range []struct {
			name string
			path string
		}{
			{name: "bin/alpha", path: bin1},
			{name: "beta", path: bin2},
		} {
			ctx.Artifacts.Add(&artifact.Artifact{
				Type:    artifact.Binary,
				Name:    spec.name,
				Path:    spec.path,
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v3",
				GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
				Extra: map[string]any{
					artifact.ExtraID:      "default",
					artifact.ExtraBuilder: "go",
				},
			})
		}

		require.NoError(t, Pipe{}.Default(ctx))
		require.NoError(t, Pipe{}.Run(ctx))

		got := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
		require.Len(t, got, 1)
		require.NotNil(t, got[0].ArchiveOutput)
		require.Empty(t, got[0].ArchiveOutput.UnsupportedReason)
		require.Equal(t, []artifact.ArchiveMember{
			{
				EntryName:   "suite_1.0.0/bin/alpha",
				RawBasename: "alpha",
				GOOS:        "linux",
				Target:      artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v3"},
			},
			{
				EntryName:   "suite_1.0.0/beta",
				RawBasename: "beta",
				GOOS:        "linux",
				Target:      artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v3"},
			},
		}, got[0].ArchiveOutput.Members)

		entries := listArchiveEntries(t, got[0].Path, "tar.gz")
		require.Contains(t, entries, "suite_1.0.0/README.md")
		if hasSymlink {
			require.Contains(t, entries, "suite_1.0.0/README-link.md")
		}
		require.Contains(t, entries, "suite_1.0.0/bin/alpha")
		require.Contains(t, entries, "suite_1.0.0/beta")
	})

	t.Run("bare gz and xz formats preserve command basename and decompressed bytes", func(t *testing.T) {
		for _, format := range []string{"gz", "xz"} {
			t.Run(format, func(t *testing.T) {
				dist := t.TempDir()
				binPath := filepath.Join(dist, "src-bin")
				wantBytes := []byte("bare-executable-bytes-" + format)
				require.NoError(t, os.WriteFile(binPath, wantBytes, 0o755))

				ctx := testctx.WrapWithCfg(t.Context(), config.Project{
					Dist: dist,
					Archives: []config.Archive{{
						ID:              "default",
						Formats:         []string{format},
						NameTemplate:    "tool_1.0.0_linux_amd64",
						WrapInDirectory: "ignored_wrap",
					}},
				})
				ctx.Artifacts.Add(&artifact.Artifact{
					Type:    artifact.Binary,
					Name:    "bin/mytool",
					Path:    binPath,
					Goos:    "linux",
					Goarch:  "amd64",
					Goamd64: "v2",
					GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
					Extra: map[string]any{
						artifact.ExtraID:      "default",
						artifact.ExtraBuilder: "go",
					},
				})

				require.NoError(t, Pipe{}.Default(ctx))
				require.NoError(t, Pipe{}.Run(ctx))

				got := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
				require.Len(t, got, 1)
				art := got[0]
				require.Equal(t, "tool_1.0.0_linux_amd64."+format, art.Name)
				require.NotNil(t, art.ArchiveOutput)
				require.Empty(t, art.ArchiveOutput.UnsupportedReason)
				require.Equal(t, []artifact.ArchiveMember{{
					EntryName:   "ignored_wrap/bin/mytool",
					RawBasename: "mytool",
					GOOS:        "linux",
					Target:      artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v2"},
				}}, art.ArchiveOutput.Members)
				require.Equal(t, wantBytes, readBareBytes(t, art.Path, format))
			})
		}
	})

	t.Run("raw binary preserves original basename and exe extension across upload rename", func(t *testing.T) {
		dist := t.TempDir()
		binPath := filepath.Join(dist, "src.exe")
		require.NoError(t, os.WriteFile(binPath, []byte("pe-binary"), 0o755))

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Archives: []config.Archive{{
				ID:           "default",
				Formats:      []string{"binary"},
				NameTemplate: "renamed_upload_windows_amd64",
			}},
		})
		ctx.Artifacts.Add(&artifact.Artifact{
			Type:    artifact.Binary,
			Name:    "bin/mytool.exe",
			Path:    binPath,
			Goos:    "windows",
			Goarch:  "amd64",
			Goamd64: "v1",
			GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
			Extra: map[string]any{
				artifact.ExtraID:      "default",
				artifact.ExtraBinary:  "mytool",
				artifact.ExtraExt:     ".exe",
				artifact.ExtraBuilder: "go",
			},
		})

		require.NoError(t, Pipe{}.Default(ctx))
		require.NoError(t, Pipe{}.Run(ctx))

		bins := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableBinary)).List()
		require.Len(t, bins, 1)
		art := bins[0]
		require.Equal(t, "renamed_upload_windows_amd64.exe", art.Name)
		require.NotNil(t, art.ArchiveOutput)
		require.Empty(t, art.ArchiveOutput.UnsupportedReason)
		require.Equal(t, []artifact.ArchiveMember{{
			RawBasename: "mytool.exe",
			GOOS:        "windows",
			Target:      artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"},
		}}, art.ArchiveOutput.Members)
	})

	t.Run("universal binary preserves recorded slice facts in container and raw outputs", func(t *testing.T) {
		slices := []artifact.UniversalSlice{
			{Name: "tool", CPU: 0x01000007, SubCPU: 3, GOOS: "darwin", Target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"}},
			{Name: "tool", CPU: 0x0100000c, SubCPU: 0, GOOS: "darwin", Target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.0"}},
		}
		dist := t.TempDir()
		fatPath := filepath.Join(dist, "tool")
		require.NoError(t, os.WriteFile(fatPath, []byte("fat-bytes"), 0o755))

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Archives: []config.Archive{{
				ID:           "default",
				Formats:      []string{"tar.gz", "binary"},
				NameTemplate: "tool_darwin_all",
			}},
		})
		ctx.Artifacts.Add(&artifact.Artifact{
			Type:            artifact.UniversalBinary,
			Name:            "tool",
			Path:            fatPath,
			Goos:            "darwin",
			Goarch:          "all",
			Extra:           map[string]any{artifact.ExtraID: "default"},
			UniversalOutput: &artifact.UniversalBinaryOutput{Slices: slices},
		})

		require.NoError(t, Pipe{}.Default(ctx))
		require.NoError(t, Pipe{}.Run(ctx))

		archives := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
		require.Len(t, archives, 1)
		require.NotNil(t, archives[0].ArchiveOutput)
		require.Empty(t, archives[0].ArchiveOutput.UnsupportedReason)
		require.Equal(t, []artifact.ArchiveMember{{
			EntryName:       "tool",
			RawBasename:     "tool",
			GOOS:            "darwin",
			Target:          artifact.GoTarget{GOARCH: "all"},
			UniversalSlices: slices,
		}}, archives[0].ArchiveOutput.Members)

		raws := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableBinary)).List()
		require.Len(t, raws, 1)
		require.NotNil(t, raws[0].ArchiveOutput)
		require.Empty(t, raws[0].ArchiveOutput.UnsupportedReason)
		require.Equal(t, []artifact.ArchiveMember{{
			RawBasename:     "tool",
			GOOS:            "darwin",
			Target:          artifact.GoTarget{GOARCH: "all"},
			UniversalSlices: slices,
		}}, raws[0].ArchiveOutput.Members)
	})

	t.Run("meta and library-only outputs leave ArchiveOutput nil", func(t *testing.T) {
		dist := t.TempDir()
		libPath := filepath.Join(dist, "libtool.so")
		hdrPath := filepath.Join(dist, "libtool.h")
		require.NoError(t, os.WriteFile(libPath, []byte("so"), 0o644))
		require.NoError(t, os.WriteFile(hdrPath, []byte("h"), 0o644))

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			Archives: []config.Archive{
				{
					ID:           "docs",
					NameTemplate: "docs",
					Meta:         true,
					Formats:      []string{"tar.gz"},
					Files:        []config.File{{Source: "./testdata/a/a.txt"}},
				},
				{
					ID:           "libs",
					IDs:          []string{"lib"},
					NameTemplate: "libs",
					Formats:      []string{"tar.gz", "binary"},
				},
			},
		})
		ctx.Artifacts.Add(&artifact.Artifact{
			Type: artifact.CShared, Name: "libtool.so", Path: libPath, Goos: "linux", Goarch: "amd64",
			Extra: map[string]any{artifact.ExtraID: "lib"},
		})
		ctx.Artifacts.Add(&artifact.Artifact{
			Type: artifact.Header, Name: "libtool.h", Path: hdrPath, Goos: "linux", Goarch: "amd64",
			Extra: map[string]any{artifact.ExtraID: "lib"},
		})

		require.NoError(t, Pipe{}.Default(ctx))
		require.NoError(t, Pipe{}.Run(ctx))

		for _, art := range ctx.Artifacts.Filter(artifact.ByTypes(artifact.UploadableArchive, artifact.UploadableBinary)).List() {
			require.Nil(t, art.ArchiveOutput, "expected nil ArchiveOutput for %s", art.Name)
		}
	})

	t.Run("unsupported executable outputs record UnsupportedReason", func(t *testing.T) {
		newCtx := func(t *testing.T, formats []string) *context.Context {
			t.Helper()
			return testctx.WrapWithCfg(t.Context(), config.Project{
				Dist: t.TempDir(),
				Archives: []config.Archive{{
					ID:           "default",
					Formats:      formats,
					NameTemplate: "out_{{ .Os }}_{{ .Arch }}",
				}},
			})
		}

		t.Run("mixed executable and header archive", func(t *testing.T) {
			ctx := newCtx(t, []string{"tar.gz"})
			binP := filepath.Join(ctx.Config.Dist, "tool")
			hdrP := filepath.Join(ctx.Config.Dist, "tool.h")
			require.NoError(t, os.WriteFile(binP, []byte("bin"), 0o755))
			require.NoError(t, os.WriteFile(hdrP, []byte("hdr"), 0o644))
			ctx.Artifacts.Add(&artifact.Artifact{
				Type: artifact.Binary, Name: "tool", Path: binP, Goos: "linux", Goarch: "amd64",
				GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
				Extra:   map[string]any{artifact.ExtraID: "default", artifact.ExtraBuilder: "go"},
			})
			ctx.Artifacts.Add(&artifact.Artifact{
				Type: artifact.Header, Name: "tool.h", Path: hdrP, Goos: "linux", Goarch: "amd64",
				Extra: map[string]any{artifact.ExtraID: "default"},
			})
			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, Pipe{}.Run(ctx))
			got := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
			require.Len(t, got, 1)
			require.NotNil(t, got[0].ArchiveOutput)
			require.Contains(t, got[0].ArchiveOutput.UnsupportedReason, "mixes")
		})

		t.Run("universal binary without recorded slice metadata", func(t *testing.T) {
			ctx := newCtx(t, []string{"tar.gz"})
			p := filepath.Join(ctx.Config.Dist, "tool")
			require.NoError(t, os.WriteFile(p, []byte("fat"), 0o755))
			ctx.Artifacts.Add(&artifact.Artifact{
				Type: artifact.UniversalBinary, Name: "tool", Path: p, Goos: "darwin", Goarch: "all",
				Extra: map[string]any{artifact.ExtraID: "default"},
			})
			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, Pipe{}.Run(ctx))
			got := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
			require.Len(t, got, 1)
			require.NotNil(t, got[0].ArchiveOutput)
			require.Contains(t, got[0].ArchiveOutput.UnsupportedReason, "universal binary")
		})

		t.Run("non-Go builder", func(t *testing.T) {
			ctx := newCtx(t, []string{"binary"})
			p := filepath.Join(ctx.Config.Dist, "tool")
			require.NoError(t, os.WriteFile(p, []byte("rust"), 0o755))
			ctx.Artifacts.Add(&artifact.Artifact{
				Type: artifact.Binary, Name: "tool", Path: p, Goos: "linux", Goarch: "amd64",
				Extra: map[string]any{artifact.ExtraID: "default", artifact.ExtraBuilder: "rust"},
			})
			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, Pipe{}.Run(ctx))
			got := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableBinary)).List()
			require.Len(t, got, 1)
			require.NotNil(t, got[0].ArchiveOutput)
			require.Contains(t, got[0].ArchiveOutput.UnsupportedReason, `"rust"`)
		})

		t.Run("Go binary without recorded output kind", func(t *testing.T) {
			ctx := newCtx(t, []string{"tar.gz"})
			p := filepath.Join(ctx.Config.Dist, "tool")
			require.NoError(t, os.WriteFile(p, []byte("bin"), 0o755))
			ctx.Artifacts.Add(&artifact.Artifact{
				Type: artifact.Binary, Name: "tool", Path: p, Goos: "linux", Goarch: "amd64", Goamd64: "v1",
				Extra: map[string]any{artifact.ExtraID: "default", artifact.ExtraBuilder: "go"},
			})
			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, Pipe{}.Run(ctx))
			got := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
			require.Len(t, got, 1)
			require.NotNil(t, got[0].ArchiveOutput)
			require.Contains(t, got[0].ArchiveOutput.UnsupportedReason, "output kind was not recorded")
		})

		t.Run("symlink executable source preserves archive and records unsupported reason", func(t *testing.T) {
			outsideTarget := filepath.Join(t.TempDir(), "outside-tool")
			require.NoError(t, os.WriteFile(outsideTarget, []byte("outside-binary"), 0o755))

			for _, format := range []string{"tar.gz", "zip"} {
				t.Run(format, func(t *testing.T) {
					ctx := newCtx(t, []string{format})
					linkPath := filepath.Join(ctx.Config.Dist, "tool")
					if err := os.Symlink(outsideTarget, linkPath); err != nil {
						if runtime.GOOS == "windows" {
							t.Skipf("symlink creation unavailable on windows: %v", err)
						}
						require.NoError(t, err)
					}
					ctx.Artifacts.Add(&artifact.Artifact{
						Type:    artifact.Binary,
						Name:    "tool",
						Path:    linkPath,
						Goos:    "linux",
						Goarch:  "amd64",
						Goamd64: "v1",
						GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
						Extra:   map[string]any{artifact.ExtraID: "default", artifact.ExtraBuilder: "go"},
					})
					require.NoError(t, Pipe{}.Default(ctx))
					require.NoError(t, Pipe{}.Run(ctx))

					got := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
					require.Len(t, got, 1)
					require.Equal(t, []string{"tool"}, testlib.LsArchive(t, got[0].Path, format))
					require.NotNil(t, got[0].ArchiveOutput)
					require.Contains(t, got[0].ArchiveOutput.UnsupportedReason, "not a regular file")
				})
			}
		})

		t.Run("non-Go Linux builders record LinuxRuntime and ExpectedLibc", func(t *testing.T) {
			cases := []struct {
				name      string
				builder   string
				goarch    string
				goarm     string
				target    string
				abi       string
				prepare   func(tb testing.TB, p string)
				wantLink  artifact.LinuxLinkage
				wantLibc  string
				wantFloat string
				wantGOARM string
			}{
				{
					name:    "rust gnu amd64",
					builder: "rust",
					goarch:  "amd64",
					target:  "x86_64-unknown-linux-gnu.2.17",
					abi:     "gnu",
					prepare: func(tb testing.TB, p string) {
						tb.Helper()
						testlib.WriteDynamicELF(tb, p, "amd64", "/lib64/ld-linux-x86-64.so.2")
					},
					wantLink: artifact.LinuxLinkageDynamicGNU,
					wantLibc: "gnu",
				},
				{
					name:    "rust armv7 gnueabihf",
					builder: "rust",
					goarch:  "arm",
					goarm:   "7",
					target:  "armv7-unknown-linux-gnueabihf",
					abi:     "gnueabihf",
					prepare: func(tb testing.TB, p string) {
						tb.Helper()
						testlib.WriteDynamicELF(tb, p, "arm", "/lib/ld-linux-armhf.so.3")
					},
					wantLink:  artifact.LinuxLinkageDynamicGNU,
					wantLibc:  "gnu",
					wantFloat: "hardfloat",
					wantGOARM: "7",
				},
				{
					name:    "rust armv7 gnueabi",
					builder: "rust",
					goarch:  "arm",
					goarm:   "7",
					target:  "armv7-unknown-linux-gnueabi",
					abi:     "gnueabi",
					prepare: func(tb testing.TB, p string) {
						tb.Helper()
						testlib.WriteDynamicELF(tb, p, "arm", "/lib/ld-linux.so.3")
					},
					wantLink:  artifact.LinuxLinkageDynamicGNU,
					wantLibc:  "gnu",
					wantFloat: "softfloat",
					wantGOARM: "7",
				},
				{
					name:     "zig musl static",
					builder:  "zig",
					goarch:   "amd64",
					target:   "x86_64-linux-musl",
					abi:      "musl",
					prepare:  func(tb testing.TB, p string) { tb.Helper(); testlib.WriteStaticELF(tb, p, "amd64") },
					wantLink: artifact.LinuxLinkageStatic,
					wantLibc: "musl",
				},
				{
					name:    "bun musl dynamic arm64",
					builder: "bun",
					goarch:  "arm64",
					target:  "bun-linux-arm64-musl",
					prepare: func(tb testing.TB, p string) {
						tb.Helper()
						testlib.WriteDynamicELF(tb, p, "arm64", "/lib/ld-musl-aarch64.so.1")
					},
					wantLink: artifact.LinuxLinkageDynamicMusl,
					wantLibc: "musl",
				},
				{
					name:    "bun gnu baseline x64",
					builder: "bun",
					goarch:  "amd64",
					target:  "bun-linux-x64-baseline",
					prepare: func(tb testing.TB, p string) {
						tb.Helper()
						testlib.WriteDynamicELF(tb, p, "amd64", "/lib64/ld-linux-x86-64.so.2")
					},
					wantLink: artifact.LinuxLinkageDynamicGNU,
				},
				{
					name:    "bun musl baseline x64",
					builder: "bun",
					goarch:  "amd64",
					target:  "bun-linux-x64-musl-baseline",
					prepare: func(tb testing.TB, p string) {
						tb.Helper()
						testlib.WriteDynamicELF(tb, p, "amd64", "/lib/ld-musl-x86_64.so.1")
					},
					wantLink: artifact.LinuxLinkageDynamicMusl,
					wantLibc: "musl",
				},
				{
					name:    "deno gnu",
					builder: "deno",
					goarch:  "amd64",
					target:  "x86_64-unknown-linux-gnu",
					abi:     "gnu",
					prepare: func(tb testing.TB, p string) {
						tb.Helper()
						testlib.WriteDynamicELF(tb, p, "amd64", "/lib64/ld-linux-x86-64.so.2")
					},
					wantLink: artifact.LinuxLinkageDynamicGNU,
					wantLibc: "gnu",
				},
				{
					name:    "node gnu",
					builder: "node",
					goarch:  "amd64",
					target:  "linux-x64",
					prepare: func(tb testing.TB, p string) {
						tb.Helper()
						testlib.WriteDynamicELF(tb, p, "amd64", "/lib64/ld-linux-x86-64.so.2")
					},
					wantLink: artifact.LinuxLinkageDynamicGNU,
				},
			}

			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					ctx := newCtx(t, []string{"tar.gz"})
					p := filepath.Join(ctx.Config.Dist, "tool")
					tc.prepare(t, p)
					extra := map[string]any{
						artifact.ExtraID:      "default",
						artifact.ExtraBuilder: tc.builder,
					}
					if tc.abi != "" {
						extra["Abi"] = tc.abi
					}
					ctx.Artifacts.Add(&artifact.Artifact{
						Type:   artifact.Binary,
						Name:   "tool",
						Path:   p,
						Goos:   "linux",
						Goarch: tc.goarch,
						Goarm:  tc.goarm,
						Target: tc.target,
						Extra:  extra,
					})
					require.NoError(t, Pipe{}.Default(ctx))
					require.NoError(t, Pipe{}.Run(ctx))

					got := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
					require.Len(t, got, 1)
					require.NotNil(t, got[0].ArchiveOutput)
					require.Empty(t, got[0].ArchiveOutput.UnsupportedReason)
					require.Len(t, got[0].ArchiveOutput.Members, 1)
					m := got[0].ArchiveOutput.Members[0]
					require.Equal(t, tc.wantLink, m.LinuxRuntime.Linkage)
					require.Equal(t, tc.wantLibc, m.ExpectedLibc)
					require.Equal(t, tc.wantFloat, m.Target.FloatABI)
					require.Equal(t, tc.wantGOARM, m.Target.GOARM)
				})
			}
		})

		t.Run("bun modern and implicit-modern x64 targets are unsupported", func(t *testing.T) {
			for _, target := range []string{
				"bun-linux-x64",
				"bun-linux-x64-musl",
				"bun-linux-x64-modern",
				"bun-linux-x64-musl-modern",
			} {
				t.Run(target, func(t *testing.T) {
					ctx := newCtx(t, []string{"tar.gz"})
					p := filepath.Join(ctx.Config.Dist, "tool")
					testlib.WriteDynamicELF(t, p, "amd64", "/lib64/ld-linux-x86-64.so.2")
					ctx.Artifacts.Add(&artifact.Artifact{
						Type:   artifact.Binary,
						Name:   "tool",
						Path:   p,
						Goos:   "linux",
						Goarch: "amd64",
						Target: target,
						Extra:  map[string]any{artifact.ExtraID: "default", artifact.ExtraBuilder: "bun"},
					})
					require.NoError(t, Pipe{}.Default(ctx))
					require.NoError(t, Pipe{}.Run(ctx))

					got := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
					require.Len(t, got, 1)
					require.Contains(t, got[0].ArchiveOutput.UnsupportedReason, "modern")
				})
			}
		})

		t.Run("UPX digest handoff and post-UPX modification fallback", func(t *testing.T) {
			ctx := newCtx(t, []string{"tar.gz"})
			p := filepath.Join(ctx.Config.Dist, "tool")
			testlib.WriteELF(t, p, testlib.ELFOptions{
				GOARCH:       "amd64",
				IncludeText:  true,
				TrailerBytes: []byte("UPX!"),
			})
			ctx.Artifacts.Add(&artifact.Artifact{
				Type:    artifact.Binary,
				Name:    "tool",
				Path:    p,
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v1",
				GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
				LinuxExecutable: &artifact.LinuxExecutable{
					HasPackedProof: true,
					PackedSHA256:   "0000000000000000000000000000000000000000000000000000000000000000",
					PackedRuntime: artifact.LinuxRuntime{
						Executable:  true,
						GOARCH:      "amd64",
						Linkage:     artifact.LinuxLinkageDynamicGNU,
						Interpreter: "/lib64/ld-linux-x86-64.so.2",
					},
				},
				Extra: map[string]any{artifact.ExtraID: "default", artifact.ExtraBuilder: "go"},
			})
			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, Pipe{}.Run(ctx))

			got := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
			require.Len(t, got, 1)
			require.Len(t, got[0].ArchiveOutput.Members, 1)
			// Mismatched digest falls back to inspecting UPX-packed bytes -> Unknown.
			require.Equal(t, artifact.LinuxLinkageUnknown, got[0].ArchiveOutput.Members[0].LinuxRuntime.Linkage)
		})
	})
}
