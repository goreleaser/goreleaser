package node

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/nodedist"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	api "github.com/goreleaser/goreleaser/v2/pkg/build"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestDependencies(t *testing.T) {
	require.Equal(t, []string{"node"}, Default.Dependencies())
}

func TestAllowConcurrentBuilds(t *testing.T) {
	require.True(t, Default.AllowConcurrentBuilds())
}

func TestParse(t *testing.T) {
	for target, dst := range map[string]Target{
		"linux-x64":    {Target: "linux-x64", Os: "linux", Arch: "x64"},
		"darwin-arm64": {Target: "darwin-arm64", Os: "darwin", Arch: "arm64"},
		"win-arm64":    {Target: "win-arm64", Os: "win", Arch: "arm64"},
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
	t.Run("unknown target", func(t *testing.T) {
		_, err := Default.Parse("plan9-amd64")
		require.Error(t, err)
	})
}

func TestOsArchTemplateFields(t *testing.T) {
	// .Os and .Arch must use the Go names (windows, amd64), like the
	// artifact and the other builders do, and not the Node.js ones (win,
	// x64). They are used in the binary name and in the build hooks,
	// before the artifact exists.
	for target, want := range map[string]string{
		"linux-x64":    "linux_amd64",
		"darwin-arm64": "darwin_arm64",
		"win-x64":      "windows_amd64",
		"win-arm64":    "windows_arm64",
	} {
		t.Run(target, func(t *testing.T) {
			parsed, err := Default.Parse(target)
			require.NoError(t, err)
			rendered, err := tmpl.New(testctx.Wrap(t.Context())).
				WithBuildOptions(api.Options{Target: parsed}).
				Apply("{{ .Os }}_{{ .Arch }}")
			require.NoError(t, err)
			require.Equal(t, want, rendered)
		})
	}
}

func TestWithDefaults(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		build, err := Default.WithDefaults(config.Build{})
		require.NoError(t, err)
		require.Equal(t, ".", build.Dir)
		require.Equal(t, "index.js", build.Main)
		require.Equal(t, "node", build.Tool)
		require.ElementsMatch(t, defaultTargets(), build.Targets)
	})

	t.Run("respects main override", func(t *testing.T) {
		build, err := Default.WithDefaults(config.Build{Main: "src/cli.mjs"})
		require.NoError(t, err)
		require.Equal(t, "src/cli.mjs", build.Main)
	})

	t.Run("respects tool override", func(t *testing.T) {
		build, err := Default.WithDefaults(config.Build{Tool: "/opt/node/bin/node"})
		require.NoError(t, err)
		require.Equal(t, "/opt/node/bin/node", build.Tool)
	})

	t.Run("invalid target", func(t *testing.T) {
		_, err := Default.WithDefaults(config.Build{
			Targets: []string{"plan9-amd64"},
		})
		require.Error(t, err)
	})

	t.Run("rejects command", func(t *testing.T) {
		_, err := Default.WithDefaults(config.Build{Command: "build"})
		require.ErrorContains(t, err, "command is not supported")
	})

	t.Run("rejects flags", func(t *testing.T) {
		_, err := Default.WithDefaults(config.Build{
			Flags: []string{"--x"},
		})
		require.ErrorContains(t, err, "flags is not supported")
	})
}

func TestResolveVersionStringRejectsUnsupportedSEARelease(t *testing.T) {
	_, err := resolveVersionString("20.0.0")
	require.ErrorContains(t, err, ">= v25.5.0")
}

func TestBuild(t *testing.T) {
	t.Parallel()
	testlib.CheckPath(t, "node")

	out, err := exec.CommandContext(t.Context(), "node", "--version").Output()
	require.NoError(t, err)
	hostVersion := strings.TrimSpace(string(out))

	for _, target := range []string{"darwin-arm64", "linux-x64", "win-x64"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			tool := createFakeNodeAlias(t, "node-"+target)
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "index.js"),
				[]byte(`process.stdout.write("buildsea-ok\n");`), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "package.json"),
				[]byte(`{"engines":{"node":"`+hostVersion+`"}}`), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "sea-config.json"),
				[]byte(`{"disableExperimentalSEAWarning": true}`), 0o644))

			modTime := time.Now().AddDate(-1, 0, 0).Round(time.Second).UTC()
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist:        filepath.Join(dir, "dist"),
				ProjectName: "proj",
				Builds: []config.Build{{
					ID:           "default",
					Dir:          dir,
					Tool:         filepath.Join(filepath.Dir(tool), "node-{{ .Target }}"+filepath.Ext(tool)),
					ModTimestamp: fmt.Sprintf("%d", modTime.Unix()),
				}},
			})
			build, err := Default.WithDefaults(ctx.Config.Builds[0])
			require.NoError(t, err)
			parsed, err := Default.Parse(target)
			require.NoError(t, err)
			ext := ""
			if parsed.(Target).Goos() == "windows" {
				ext = ".exe"
			}
			options := api.Options{
				Name:   "proj" + ext,
				Path:   filepath.Join(ctx.Config.Dist, "proj_"+target, "proj"+ext),
				Ext:    ext,
				Target: parsed,
			}

			require.NoError(t, Default.Build(ctx, build, options))
			bins := ctx.Artifacts.List()
			require.Len(t, bins, 1)
			bin := bins[0]
			require.Equal(t, filepath.ToSlash(options.Path), bin.Path)
			require.Equal(t, parsed.(Target).Goos(), bin.Goos)
			require.Equal(t, parsed.(Target).Goarch(), bin.Goarch)

			switch bin.Goos {
			case "darwin":
				executable, err := macho.Open(options.Path)
				require.NoError(t, err)
				require.Equal(t, macho.CpuArm64, executable.Cpu)
				require.NoError(t, executable.Close())
			case "linux":
				executable, err := elf.Open(options.Path)
				require.NoError(t, err)
				require.Equal(t, elf.EM_X86_64, executable.Machine)
				require.NoError(t, executable.Close())
			case "windows":
				executable, err := pe.Open(options.Path)
				require.NoError(t, err)
				require.Equal(t, uint16(pe.IMAGE_FILE_MACHINE_AMD64), executable.Machine)
				require.NoError(t, executable.Close())
			}
			if bin.Goos == runtime.GOOS && bin.Goarch == runtime.GOARCH {
				out, err := exec.CommandContext(t.Context(), options.Path).Output()
				require.NoError(t, err)
				require.Equal(t, "buildsea-ok\n", string(out))
			}

			fi, err := os.Stat(options.Path)
			require.NoError(t, err)
			require.True(t, modTime.Equal(fi.ModTime()))
			require.NoFileExists(t, filepath.Join(filepath.Dir(options.Path), "sea-config.json"))
		})
	}
}

// seaTemplate builds the template exactly as Build does, so this test
// fails if Build ever stops feeding target data into the main template.
func seaTemplate(tb testing.TB, target string) *tmpl.Template {
	tb.Helper()
	parsed, err := Default.Parse(target)
	require.NoError(tb, err)
	options := api.Options{
		Name:   "proj",
		Path:   filepath.Join("dist", "proj_"+target, "proj"),
		Target: parsed,
	}
	ctx := testctx.WrapWithCfg(tb.Context(), config.Project{ProjectName: "proj"})
	return tmpl.New(ctx).
		WithBuildOptions(options).
		WithArtifact(&artifact.Artifact{
			Type:   artifact.Binary,
			Path:   options.Path,
			Name:   options.Name,
			Goos:   parsed.(Target).Goos(),
			Goarch: parsed.(Target).Goarch(),
			Target: target,
			Extra: map[string]any{
				artifact.ExtraBinary:  "proj",
				artifact.ExtraID:      "default",
				artifact.ExtraBuilder: "node",
			},
		})
}

func TestCreateSEAConfigRendersMain(t *testing.T) {
	for name, tc := range map[string]struct {
		target string
		main   string
		want   string
	}{
		"literal": {"darwin-arm64", "index.js", "index.js"},
		"target":  {"darwin-arm64", "build/{{ .Target }}.js", "build/darwin-arm64.js"},
		"os":      {"darwin-arm64", "build/{{ .Os }}.js", "build/darwin.js"},
		"arch":    {"darwin-arm64", "build/{{ .Arch }}.js", "build/arm64.js"},
		// .Os and .Arch carry the Go names, not the nodejs.org ones.
		"go names": {"win-x64", "build/{{ .Os }}-{{ .Arch }}.js", "build/windows-amd64.js"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			mainPath := filepath.Join(dir, filepath.FromSlash(tc.want))
			require.NoError(t, os.MkdirAll(filepath.Dir(mainPath), 0o755))
			require.NoError(t, os.WriteFile(mainPath, []byte("console.log('ok')\n"), 0o644))

			cfgPath := filepath.Join(t.TempDir(), "sea-config.json")
			require.NoError(t, createSEAConfig(
				seaTemplate(t, tc.target),
				config.Build{ID: "default", Dir: dir, Main: tc.main},
				cfgPath,
				filepath.Join(dir, "node"),
				filepath.Join(dir, "proj"),
			))

			bts, err := os.ReadFile(cfgPath)
			require.NoError(t, err)
			var cfg struct {
				Main string `json:"main"`
			}
			require.NoError(t, json.Unmarshal(bts, &cfg))
			require.Equal(t, mainPath, cfg.Main)
		})
	}
}

func TestBuildRejectsUnsupportedHostNode(t *testing.T) {
	testlib.Mktmp(t)
	require.NoError(t, os.WriteFile("index.js", []byte(`process.stdout.write("nope\n");`), 0o644))
	require.NoError(t, os.WriteFile("package.json", []byte(`{"engines":{"node":"0.0.1"}}`), 0o644))
	createFakeNodeVersion(t, "node-v20", "v20.0.0")

	target, err := Default.Parse("linux-x64")
	require.NoError(t, err)

	err = Default.Build(
		testctx.Wrap(t.Context()),
		config.Build{Dir: ".", Main: "index.js", Tool: "node-v20"},
		api.Options{
			Name:   "proj",
			Path:   filepath.Join("dist", "proj"),
			Target: target,
		},
	)

	require.ErrorContains(t, err, "host node")
	require.ErrorContains(t, err, ">= v25.5.0")
}

func createFakeNodeAlias(tb testing.TB, name string) string {
	tb.Helper()
	node, err := exec.LookPath("node")
	require.NoError(tb, err)
	return createFakeExecutable(
		tb, name,
		fmt.Sprintf("#!/bin/sh\nexec %q \"$@\"\n", node),
		fmt.Sprintf("@echo off\n%q %%*\n", node),
	)
}

func createFakeNodeVersion(tb testing.TB, name, version string) {
	tb.Helper()
	path := createFakeExecutable(
		tb, name,
		fmt.Sprintf("#!/bin/sh\necho %s\n", version),
		fmt.Sprintf("@echo off\necho %s\n", version),
	)
	tb.Setenv("PATH", filepath.Dir(path)+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func createFakeExecutable(tb testing.TB, name, unix, windows string) string {
	tb.Helper()
	dir := tb.TempDir()
	if runtime.GOOS == "windows" {
		name += ".bat"
		unix = windows
	}
	path := filepath.Join(dir, name)
	require.NoError(tb, os.WriteFile(path, []byte(unix), 0o755))
	return path
}

func TestBuildRecordsLinuxExecutable(t *testing.T) {
	const version = "v25.5.0"

	cases := []struct {
		name    string
		target  string
		goarch  string
		prepare func(tb testing.TB, path string)
		want    artifact.LinuxRuntime
	}{
		{
			name:   "GNU ELF",
			target: "linux-x64",
			goarch: "amd64",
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
		},
		{
			name:   "musl ELF",
			target: "linux-arm64",
			goarch: "arm64",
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
		},
		{
			name:   "opaque non-ELF output",
			target: "linux-x64",
			goarch: "amd64",
			prepare: func(tb testing.TB, p string) {
				tb.Helper()
				require.NoError(tb, os.WriteFile(p, []byte("not an elf"), 0o755))
			},
			want: artifact.LinuxRuntime{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			folder := testlib.Mktmp(t)
			require.NoError(t, os.WriteFile("index.js", []byte("console.log('hi')\n"), 0o644))
			require.NoError(t, os.WriteFile("package.json", []byte(`{"engines":{"node":"25.5.0"}}`), 0o644))

			// Serve a tiny fake node tarball via httptest so ensureNode works offline.
			name := "node-" + version + "-" + tc.target
			var archive bytes.Buffer
			gz := gzip.NewWriter(&archive)
			tw := tar.NewWriter(gz)
			data := []byte("fake node binary")
			require.NoError(t, tw.WriteHeader(&tar.Header{Name: name + "/bin/node", Mode: 0o755, Size: int64(len(data))}))
			_, err := tw.Write(data)
			require.NoError(t, err)
			require.NoError(t, tw.Close())
			require.NoError(t, gz.Close())

			prevReleases := nodedist.Releases
			nodedist.Releases = func() map[string]map[string]string {
				return map[string]map[string]string{
					version: {
						name + ".tar.gz": fmt.Sprintf("%x", sha256.Sum256(archive.Bytes())),
					},
				}
			}
			t.Cleanup(func() { nodedist.Releases = prevReleases })

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(archive.Bytes())
			}))
			t.Cleanup(server.Close)

			serverURL, err := url.Parse(server.URL)
			require.NoError(t, err)
			prevTransport := http.DefaultClient.Transport
			http.DefaultClient.Transport = &nodeRedirectTransport{target: serverURL, base: server.Client().Transport}
			t.Cleanup(func() { http.DefaultClient.Transport = prevTransport })

			fixture := filepath.Join(t.TempDir(), "fixture")
			tc.prepare(t, fixture)
			outPath := filepath.Join(folder, "dist", "proj_"+tc.target, "proj")
			fakeNode := testlib.WriteFakeCopyScript(t, "fake-node", fixture, outPath, version)

			parsed, err := Default.Parse(tc.target)
			require.NoError(t, err)

			ctx := testctx.WrapWithCfg(t.Context(), config.Project{Dist: "dist"})
			require.NoError(t, Default.Build(ctx, config.Build{
				ID:   "default",
				Dir:  ".",
				Main: "index.js",
				Tool: fakeNode,
			}, api.Options{
				Name:   "proj",
				Path:   outPath,
				Target: parsed,
			}))

			bins := ctx.Artifacts.List()
			require.Len(t, bins, 1)
			require.NotNil(t, bins[0].LinuxExecutable)
			require.Equal(t, tc.want, bins[0].LinuxExecutable.Producer)
			// Node must not set legacy DynamicallyLinked.
			testlib.RequireNoExtraField(t, bins[0], artifact.ExtranDynLink)
		})
	}
}

type nodeRedirectTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (r *nodeRedirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = r.target.Scheme
	clone.URL.Host = r.target.Host
	return r.base.RoundTrip(clone)
}
