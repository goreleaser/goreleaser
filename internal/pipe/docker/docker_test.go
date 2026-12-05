package docker

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/gerrors"
	"github.com/goreleaser/goreleaser/v2/internal/gio"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/stretchr/testify/require"
)

const (
	registryPort    = "5050"
	registry        = "localhost:5050/"
	altRegistryPort = "5051"
	altRegistry     = "localhost:5051/"
)

func start(tb testing.TB) {
	tb.Helper()
	tb.Log("starting registries")
	testlib.StartRegistry(tb, "registry", registryPort)
	testlib.StartRegistry(tb, "alt_registry", altRegistryPort)
}

func TestRunCommandEnvPrecedence(t *testing.T) {
	// The helpers finish their work before exit; keep race checks but skip the exit sleep.
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")

	for name, tt := range map[string]struct {
		ambient string
		project string
		want    string
	}{
		"conflicting": {
			ambient: "ambient-config",
			project: "project-config",
			want:    "project-config",
		},
		"configured-only": {
			project: "project-config",
			want:    "project-config",
		},
		"inherited-only": {
			ambient: "ambient-config",
			want:    "ambient-config",
		},
	} {
		t.Run(name, func(t *testing.T) {
			key := "GORELEASER_TEST_DOCKER_ENV_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
			unsetEnv(t, key)
			if tt.ambient != "" {
				t.Setenv(key, tt.ambient)
			}
			t.Setenv("GO_WANT_DOCKER_COMMAND_HELPER", "1")
			t.Setenv("DOCKER_ENV_HELPER_KEY", key)

			cfg := config.Project{}
			if tt.project != "" {
				cfg.Env = []string{key + "=" + tt.project}
			}
			ctx := testctx.WrapWithCfg(t.Context(), cfg)

			t.Run("without output", func(t *testing.T) {
				record := filepath.Join(t.TempDir(), "record")
				t.Setenv("DOCKER_ENV_HELPER_RECORD", record)
				require.NoError(t, runCommand(ctx, t.TempDir(), os.Args[0], "-test.run=TestDockerCommandHelper"))

				bts, err := os.ReadFile(record)
				require.NoError(t, err)
				require.Equal(t, tt.want, string(bts))
			})

			t.Run("with output", func(t *testing.T) {
				t.Setenv("DOCKER_ENV_HELPER_RECORD", "")
				out, err := runCommandWithOutput(ctx, t.TempDir(), os.Args[0], "-test.run=TestDockerCommandHelper")
				require.NoError(t, err)
				require.Equal(t, tt.want, string(out))
			})
		})
	}
}

func TestRunCommandRedactsDebugArgs(t *testing.T) {
	// The helpers finish their work before exit; keep race checks but skip the exit sleep.
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")

	const secret = "synthetic-docker-v1-build-token"
	const plain = "public-build-value"

	t.Setenv("GO_WANT_DOCKER_COMMAND_HELPER", "1")
	t.Setenv("DOCKER_ENV_HELPER_RECORD", "")

	ctx := testctx.Wrap(t.Context(), testctx.WithEnv(map[string]string{
		"API_TOKEN":   secret,
		"PUBLIC_NAME": plain,
	}))
	args := []string{
		"-test.run=TestDockerCommandHelper",
		"--",
		"--build-arg=TOKEN=" + secret,
		"--build-arg=NAME=" + plain,
	}

	t.Run("without output", func(t *testing.T) {
		var logs bytes.Buffer
		previous := log.Log
		log.Log = log.New(gio.Safe(&logs))
		log.SetLevel(log.DebugLevel)
		t.Cleanup(func() { log.Log = previous })

		require.NoError(t, runCommand(ctx, t.TempDir(), os.Args[0], args...))
		require.Contains(t, logs.String(), "TOKEN=$API_TOKEN")
		require.Contains(t, logs.String(), "NAME="+plain)
		require.NotContains(t, logs.String(), secret)
	})

	t.Run("with output", func(t *testing.T) {
		var logs bytes.Buffer
		previous := log.Log
		log.Log = log.New(gio.Safe(&logs))
		log.SetLevel(log.DebugLevel)
		t.Cleanup(func() { log.Log = previous })

		_, err := runCommandWithOutput(ctx, t.TempDir(), os.Args[0], args...)
		require.NoError(t, err)
		require.Contains(t, logs.String(), "TOKEN=$API_TOKEN")
		require.Contains(t, logs.String(), "NAME="+plain)
		require.NotContains(t, logs.String(), secret)
	})
}

func TestDockerCommandHelper(_ *testing.T) {
	if os.Getenv("GO_WANT_DOCKER_COMMAND_HELPER") != "1" {
		return
	}

	if msg := os.Getenv("DOCKER_ENV_HELPER_STDERR"); msg != "" {
		fmt.Fprintln(os.Stderr, msg)
		os.Exit(1)
	}

	value := os.Getenv(os.Getenv("DOCKER_ENV_HELPER_KEY"))
	if record := os.Getenv("DOCKER_ENV_HELPER_RECORD"); record != "" {
		if err := os.WriteFile(record, []byte(value), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "write record: %v\n", err)
			os.Exit(2)
		}
	}
	fmt.Fprint(os.Stdout, value)
	os.Exit(0)
}

func unsetEnv(t *testing.T, key string) {
	t.Helper()
	t.Setenv(key, "")
	require.NoError(t, os.Unsetenv(key))
}

// TODO: this test is too big... split in smaller tests? Mainly the manifest ones...
func TestRunPipe(t *testing.T) {
	t.Parallel()

	testlib.CheckDocker(t)
	testlib.SkipIfWindows(t, "registry images only available for windows")
	type errChecker func(*testing.T, error)
	shouldErr := func(msg string) errChecker {
		return func(t *testing.T, err error) {
			t.Helper()
			if ge, ok := errors.AsType[gerrors.ErrDetailed](err); ok {
				for _, s := range ge.Messages() {
					if strings.Contains(s, msg) {
						return
					}
				}
				for _, a := range ge.Details() {
					s, ok := a.(string)
					if !ok {
						continue
					}
					if strings.Contains(s, msg) {
						return
					}
				}
			}
			require.ErrorContains(t, err, msg)
		}
	}
	shouldNotErr := func(t *testing.T, err error) {
		t.Helper()
		require.NoError(t, err)
	}
	shouldTemplateErr := func(t *testing.T, err error) {
		t.Helper()
		testlib.RequireTemplateError(t, err)
	}
	type imageLabelFinder func(*testing.T, string)
	shouldFindImagesWithLabels := func(image string, filters ...string) func(*testing.T, string) {
		return func(t *testing.T, _ string) {
			t.Helper()
			for _, filter := range filters {
				cmd := exec.CommandContext(t.Context(), "docker", "images", "-q", "--filter", "reference=*/"+image, "--filter", filter)
				// t.Log("running", cmd)
				output, err := cmd.CombinedOutput()
				require.NoError(t, err, string(output))
				uniqueIDs := map[string]string{}
				for id := range strings.SplitSeq(strings.TrimSpace(string(output)), "\n") {
					uniqueIDs[id] = id
				}
				require.Len(t, uniqueIDs, 1)
			}
		}
	}
	noLabels := func(t *testing.T, _ string) {
		t.Helper()
	}

	table := map[string]struct {
		dockers             []config.Docker
		manifests           []config.DockerManifest
		env                 map[string]string
		expect              []string
		assertImageLabels   imageLabelFinder
		assertError         errChecker
		pubAssertError      errChecker
		manifestAssertError errChecker
		extraPrepare        func(t *testing.T, ctx *context.Context)
	}{
		"multiarch": {
			dockers: []config.Docker{
				{
					ImageTemplates:     []string{registry + "goreleaser/test_multiarch:test-amd64"},
					Goos:               "linux",
					Goarch:             "amd64",
					Dockerfile:         "testdata/Dockerfile.arch",
					BuildFlagTemplates: []string{"--build-arg", "ARCH=amd64", "--platform", "linux/amd64"},
				},
				{
					ImageTemplates:     []string{registry + "goreleaser/test_multiarch:test-arm64v8"},
					Goos:               "linux",
					Goarch:             "arm64",
					Dockerfile:         "testdata/Dockerfile.arch",
					BuildFlagTemplates: []string{"--build-arg", "ARCH=arm64v8", "--platform", "linux/arm64"},
				},
			},
			manifests: []config.DockerManifest{
				{
					NameTemplate: registry + "goreleaser/test_multiarch:test",
					ImageTemplates: []string{
						registry + "goreleaser/test_multiarch:test-amd64",
						registry + "goreleaser/test_multiarch:test-arm64v8",
					},
				},
			},
			expect: []string{
				registry + "goreleaser/test_multiarch:test-amd64",
				registry + "goreleaser/test_multiarch:test-arm64v8",
			},
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
			assertImageLabels:   noLabels,
		},
		"manifest autoskip no prerelease": {
			env: map[string]string{"AUTO": "auto"},
			dockers: []config.Docker{
				{
					ImageTemplates: []string{registry + "goreleaser/test_manifestskip:test-amd64"},
					Goos:           "linux",
					Goarch:         "amd64",
					Dockerfile:     "testdata/Dockerfile",
				},
			},
			manifests: []config.DockerManifest{
				{
					NameTemplate: registry + "goreleaser/test_manifestskip:test",
					ImageTemplates: []string{
						registry + "goreleaser/test_manifestskip:test-amd64",
					},
					SkipPush: "{{ .Env.AUTO }}",
				},
			},
			expect: []string{
				registry + "goreleaser/test_manifestskip:test-amd64",
			},
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
			assertImageLabels:   noLabels,
		},
		"manifest autoskip prerelease": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{registry + "goreleaser/test_manifestskip-prerelease:test-amd64"},
					Goos:           "linux",
					Goarch:         "amd64",
					Dockerfile:     "testdata/Dockerfile",
				},
			},
			manifests: []config.DockerManifest{
				{
					NameTemplate: registry + "goreleaser/test_manifestskip-prerelease:test",
					ImageTemplates: []string{
						registry + "goreleaser/test_manifestskip-prerelease:test-amd64",
					},
					SkipPush: "auto",
				},
			},
			expect: []string{
				registry + "goreleaser/test_manifestskip-prerelease:test-amd64",
			},
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: testlib.AssertSkipped,
			assertImageLabels:   noLabels,
			extraPrepare: func(t *testing.T, ctx *context.Context) {
				t.Helper()
				ctx.Semver.Prerelease = "beta"
			},
		},
		"manifest skip": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{registry + "goreleaser/test_manifestskip-true:test-amd64"},
					Goos:           "linux",
					Goarch:         "amd64",
					Dockerfile:     "testdata/Dockerfile",
				},
			},
			manifests: []config.DockerManifest{
				{
					NameTemplate: registry + "goreleaser/test_manifestskip-true:test",
					ImageTemplates: []string{
						registry + "goreleaser/test_manifestskip-true:test-amd64",
					},
					SkipPush: "true",
				},
			},
			expect: []string{
				registry + "goreleaser/test_manifestskip-true:test-amd64",
			},
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: testlib.AssertSkipped,
			assertImageLabels:   noLabels,
		},
		"multiarch with previous existing manifest": {
			dockers: []config.Docker{
				{
					ImageTemplates:     []string{registry + "goreleaser/test_multiarch:2test-amd64"},
					Goos:               "linux",
					Goarch:             "amd64",
					Dockerfile:         "testdata/Dockerfile.arch",
					BuildFlagTemplates: []string{"--build-arg", "ARCH=amd64", "--platform", "linux/amd64"},
				},
				{
					ImageTemplates:     []string{registry + "goreleaser/test_multiarch:2test-arm64v8"},
					Goos:               "linux",
					Goarch:             "arm64",
					Dockerfile:         "testdata/Dockerfile.arch",
					BuildFlagTemplates: []string{"--build-arg", "ARCH=arm64v8", "--platform", "linux/arm64"},
				},
			},
			manifests: []config.DockerManifest{
				{
					NameTemplate: registry + "goreleaser/test_multiarch:2test",
					ImageTemplates: []string{
						registry + "goreleaser/test_multiarch:2test-amd64",
						registry + "goreleaser/test_multiarch:2test-arm64v8",
					},
				},
			},
			expect: []string{
				registry + "goreleaser/test_multiarch:2test-amd64",
				registry + "goreleaser/test_multiarch:2test-arm64v8",
			},
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
			assertImageLabels:   noLabels,
			extraPrepare: func(t *testing.T, ctx *context.Context) {
				t.Helper()
				for _, cmd := range []string{
					fmt.Sprintf("docker manifest rm %sgoreleaser/test_multiarch:2test || true", registry),
					fmt.Sprintf("docker build --sbom=false --provenance=false -t %sgoreleaser/dummy:v1 --platform linux/amd64 -f testdata/Dockerfile.dummy .", registry),
					fmt.Sprintf("docker push %sgoreleaser/dummy:v1", registry),
					fmt.Sprintf("docker manifest create %sgoreleaser/test_multiarch:2test --amend %sgoreleaser/dummy:v1 --insecure", registry, registry),
				} {
					parts := strings.Fields(strings.TrimSuffix(cmd, " || true"))
					out, err := exec.CommandContext(ctx, parts[0], parts[1:]...).CombinedOutput()
					if !strings.HasSuffix(cmd, " || true") {
						require.NoError(t, err, cmd+": "+string(out))
					}
				}
			},
		},
		"multiarch image not found": {
			dockers: []config.Docker{
				{
					ImageTemplates:     []string{registry + "goreleaser/test_multiarch_fail:latest-arm64v8"},
					Goos:               "linux",
					Goarch:             "arm64",
					Dockerfile:         "testdata/Dockerfile.arch",
					BuildFlagTemplates: []string{"--build-arg", "ARCH=arm64v8", "--platform", "linux/arm64"},
				},
			},
			manifests: []config.DockerManifest{
				{
					NameTemplate:   registry + "goreleaser/test_multiarch_fail:test",
					ImageTemplates: []string{registry + "goreleaser/test_multiarch_fail:latest-amd64"},
				},
			},
			expect:              []string{registry + "goreleaser/test_multiarch_fail:latest-arm64v8"},
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldErr("failed to create localhost:5050/goreleaser/test_multiarch_fail:test"),
			assertImageLabels:   noLabels,
		},
		"multiarch manifest template error": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{registry + "goreleaser/test_multiarch_manifest_tmpl_error"},
					Goos:           "linux",
					Goarch:         "arm64",
					Dockerfile:     "testdata/Dockerfile",
				},
			},
			manifests: []config.DockerManifest{
				{
					NameTemplate:   registry + "goreleaser/test_multiarch_manifest_tmpl_error:{{ .Goos }",
					ImageTemplates: []string{registry + "goreleaser/test_multiarch_manifest_tmpl_error"},
				},
			},
			expect:              []string{registry + "goreleaser/test_multiarch_manifest_tmpl_error"},
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldTemplateErr,
			assertImageLabels:   noLabels,
		},
		"multiarch image template error": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{registry + "goreleaser/test_multiarch_img_tmpl_error"},
					Goos:           "linux",
					Goarch:         "arm64",
					Dockerfile:     "testdata/Dockerfile",
				},
			},
			manifests: []config.DockerManifest{
				{
					NameTemplate:   registry + "goreleaser/test_multiarch_img_tmpl_error",
					ImageTemplates: []string{registry + "goreleaser/test_multiarch_img_tmpl_error:{{ .Goos }"},
				},
			},
			expect:              []string{registry + "goreleaser/test_multiarch_img_tmpl_error"},
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldTemplateErr,
			assertImageLabels:   noLabels,
		},
		"multiarch missing manifest name": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{registry + "goreleaser/test_multiarch_no_manifest_name"},
					Goos:           "linux",
					Goarch:         "arm64",
					Dockerfile:     "testdata/Dockerfile",
				},
			},
			manifests: []config.DockerManifest{
				{
					NameTemplate:   "  ",
					ImageTemplates: []string{registry + "goreleaser/test_multiarch_no_manifest_name"},
				},
			},
			expect:              []string{registry + "goreleaser/test_multiarch_no_manifest_name"},
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: testlib.AssertSkipped,
			assertImageLabels:   noLabels,
		},
		"multiarch missing images": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{registry + "goreleaser/test_multiarch_no_manifest_images"},
					Dockerfile:     "testdata/Dockerfile",
					Goos:           "linux",
					Goarch:         "arm64",
				},
			},
			manifests: []config.DockerManifest{
				{
					NameTemplate:   "ignored",
					ImageTemplates: []string{" ", "   ", ""},
				},
			},
			expect:              []string{registry + "goreleaser/test_multiarch_no_manifest_images"},
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: testlib.AssertSkipped,
			assertImageLabels:   noLabels,
		},
		"valid": {
			env: map[string]string{
				"FOO": "123",
			},
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/test_run_pipe:{{.Tag}}-{{.Env.FOO}}",
						registry + "goreleaser/test_run_pipe:v{{.Major}}",
						registry + "goreleaser/test_run_pipe:v{{.Major}}.{{.Minor}}",
						registry + "goreleaser/test_run_pipe:commit-{{.Commit}}",
						registry + "goreleaser/test_run_pipe:latest",
						altRegistry + "goreleaser/test_run_pipe:{{.Tag}}-{{.Env.FOO}}",
						altRegistry + "goreleaser/test_run_pipe:v{{.Major}}",
						altRegistry + "goreleaser/test_run_pipe:v{{.Major}}.{{.Minor}}",
						altRegistry + "goreleaser/test_run_pipe:commit-{{.Commit}}",
						altRegistry + "goreleaser/test_run_pipe:latest",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
					BuildFlagTemplates: []string{
						"--label=org.label-schema.schema-version=1.0",
						"--label=org.label-schema.version={{.Version}}",
						"--label=org.label-schema.vcs-ref={{.Commit}}",
						"--label=org.label-schema.name={{.ProjectName}}",
						"--build-arg=FRED={{.Tag}}",
					},
					Files: []string{
						"testdata/extra_file.txt",
					},
				},
			},
			expect: []string{
				registry + "goreleaser/test_run_pipe:v1.0.0-123",
				registry + "goreleaser/test_run_pipe:v1",
				registry + "goreleaser/test_run_pipe:v1.0",
				registry + "goreleaser/test_run_pipe:commit-a1b2c3d4",
				registry + "goreleaser/test_run_pipe:latest",
				altRegistry + "goreleaser/test_run_pipe:v1.0.0-123",
				altRegistry + "goreleaser/test_run_pipe:v1",
				altRegistry + "goreleaser/test_run_pipe:v1.0",
				altRegistry + "goreleaser/test_run_pipe:commit-a1b2c3d4",
				altRegistry + "goreleaser/test_run_pipe:latest",
			},
			assertImageLabels: shouldFindImagesWithLabels(
				"goreleaser/test_run_pipe",
				"label=org.label-schema.schema-version=1.0",
				"label=org.label-schema.version=1.0.0",
				"label=org.label-schema.vcs-ref=a1b2c3d4",
				"label=org.label-schema.name=mybin",
			),
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
		},
		"templated-dockerfile": {
			env: map[string]string{
				"Dockerfile": "testdata/Dockerfile",
			},
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/templated_dockerfile:v1",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "{{ .Env.Dockerfile }}",
					Files: []string{
						"testdata/extra_file.txt",
					},
				},
			},
			expect: []string{
				registry + "goreleaser/templated_dockerfile:v1",
			},
			assertError:         shouldNotErr,
			assertImageLabels:   noLabels,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
		},
		"wrong binary name": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/wrong_bin_name:v1",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile.wrongbin",
				},
			},
			assertError:       shouldErr("seems like you tried to copy a file that is not available in the build context"),
			assertImageLabels: noLabels,
		},
		"templated-dockerfile-invalid": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/invalid-templated-dockerfile:v1",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "{{ .Env.Dockerfile }}",
				},
			},
			expect:              []string{},
			assertError:         shouldTemplateErr,
			assertImageLabels:   noLabels,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
		},
		"image template with env": {
			env: map[string]string{
				"FOO": "test_run_pipe_template",
			},
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/{{.Env.FOO}}:{{.Tag}}",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
				},
			},
			expect: []string{
				registry + "goreleaser/test_run_pipe_template:v1.0.0",
			},
			assertImageLabels:   noLabels,
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
		},
		"image template uppercase": {
			env: map[string]string{
				"FOO": "test_run_pipe_template_UPPERCASE",
			},
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/{{.Env.FOO}}:{{.Tag}}",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
				},
			},
			expect:              []string{},
			assertImageLabels:   noLabels,
			assertError:         shouldErr(`failed to build localhost:5050/goreleaser/test_run_pipe_template_UPPERCASE:v1.0.0`),
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
		},
		"empty image tag": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						"",
						registry + "goreleaser/empty_tag:latest",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
				},
			},
			expect: []string{
				registry + "goreleaser/empty_tag:latest",
			},
			assertImageLabels:   noLabels,
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
		},
		"no image tags": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						"",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
				},
			},
			expect:              []string{},
			assertImageLabels:   noLabels,
			assertError:         shouldErr("no image templates found"),
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
		},
		"valid with ids": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/test_run_pipe_build:latest",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
					IDs:        []string{"mybin"},
				},
			},
			expect: []string{
				registry + "goreleaser/test_run_pipe_build:latest",
			},
			assertImageLabels:   noLabels,
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
		},
		"multiple images with same extra file": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/multiplefiles1:latest",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
					Files:      []string{"testdata/extra_file.txt"},
				},
				{
					ImageTemplates: []string{
						registry + "goreleaser/multiplefiles2:latest",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
					Files:      []string{"testdata/extra_file.txt"},
				},
			},
			expect: []string{
				registry + "goreleaser/multiplefiles1:latest",
				registry + "goreleaser/multiplefiles2:latest",
			},
			assertImageLabels:   noLabels,
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
		},
		"multiple images with same dockerfile": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/multiple_dockerfiles1:latest",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
				},
				{
					ImageTemplates: []string{
						registry + "goreleaser/multiple_dockerfiles2:latest",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
				},
			},
			assertImageLabels: noLabels,
			expect: []string{
				registry + "goreleaser/multiple_dockerfiles1:latest",
				registry + "goreleaser/multiple_dockerfiles2:latest",
			},
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
		},
		"valid_skip_push": {
			env: map[string]string{"TRUE": "true"},
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/test_skip_push:latest",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
					SkipPush:   "{{.Env.TRUE}}",
				},
			},
			expect: []string{
				registry + "goreleaser/test_skip_push:latest",
			},
			assertImageLabels:   noLabels,
			assertError:         shouldNotErr,
			pubAssertError:      testlib.AssertSkipped,
			manifestAssertError: shouldNotErr,
		},
		"one_img_error_with_skip_push": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/one_img_error_with_skip_push:true",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile.true",
					SkipPush:   "true",
				},
				{
					ImageTemplates: []string{
						registry + "goreleaser/one_img_error_with_skip_push:false",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile.false",
					SkipPush:   "true",
				},
			},
			expect: []string{
				registry + "goreleaser/one_img_error_with_skip_push:true",
			},
			assertImageLabels: noLabels,
			assertError:       shouldErr("failed to build localhost:5050/goreleaser/one_img_error_with_skip_push:false"),
		},
		"valid_no_latest": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/test_no_latest:{{.Version}}",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
				},
			},
			expect: []string{
				registry + "goreleaser/test_no_latest:1.0.0",
			},
			assertImageLabels:   noLabels,
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
		},
		"valid build args": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/test_build_args:latest",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
					BuildFlagTemplates: []string{
						"--label=foo=bar",
					},
				},
			},
			expect: []string{
				registry + "goreleaser/test_build_args:latest",
			},
			assertImageLabels:   noLabels,
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
		},
		"bad build args": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/test_bad_build_args:latest",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
					BuildFlagTemplates: []string{
						"--bad-flag",
					},
				},
			},
			assertImageLabels: noLabels,
			assertError:       shouldErr("failed to build localhost:5050/goreleaser/test_bad_build_args:latest"),
		},
		// a wheel of another id must not be counted against docker's ids, nor
		// copied into the build context.
		"valid with ids and an unrelated wheel": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/test_run_pipe_wheel:latest",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
					IDs:        []string{"mybin"},
				},
			},
			expect: []string{
				registry + "goreleaser/test_run_pipe_wheel:latest",
			},
			assertImageLabels:   noLabels,
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
			extraPrepare: func(t *testing.T, ctx *context.Context) {
				t.Helper()
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:   "mytool-1.0.0-py3-none-any.whl",
					Path:   "testdata/Dockerfile",
					Goos:   "all",
					Goarch: "all",
					Type:   artifact.PyWheel,
					Extra: map[string]any{
						artifact.ExtraID: "mytool",
					},
				})
			},
		},
		"bad_dockerfile": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/bad_dockerfile:latest",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile.bad",
				},
			},
			assertImageLabels: noLabels,
			assertError:       shouldErr("failed to build localhost:5050/goreleaser/bad_dockerfile:latest"),
		},
		"tag_template_error": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/test_run_pipe:{{.Tag}",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
				},
			},
			assertImageLabels: noLabels,
			assertError:       shouldTemplateErr,
		},
		"build_flag_template_error": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/test_run_pipe:latest",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
					BuildFlagTemplates: []string{
						"--label=tag={{.Tag}",
					},
				},
			},
			assertImageLabels: noLabels,
			assertError:       shouldTemplateErr,
		},
		"missing_env_on_tag_template": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/test_run_pipe:{{.Env.NOPE}}",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
				},
			},
			assertImageLabels: noLabels,
			assertError:       shouldTemplateErr,
		},
		"missing_env_on_build_flag_template": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/test_run_pipe:latest",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
					BuildFlagTemplates: []string{
						"--label=nope={{.Env.NOPE}}",
					},
				},
			},
			assertImageLabels: noLabels,
			assertError:       shouldTemplateErr,
		},
		"image_has_projectname_template_variable": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{
						registry + "goreleaser/{{.ProjectName}}:{{.Tag}}-{{.Env.FOO}}",
						registry + "goreleaser/{{.ProjectName}}:latest",
					},
					Goos:       "linux",
					Goarch:     "amd64",
					Dockerfile: "testdata/Dockerfile",
					SkipPush:   "true",
				},
			},
			env: map[string]string{
				"FOO": "123",
			},
			expect: []string{
				registry + "goreleaser/mybin:v1.0.0-123",
				registry + "goreleaser/mybin:latest",
			},
			assertImageLabels:   noLabels,
			assertError:         shouldNotErr,
			pubAssertError:      testlib.AssertSkipped,
			manifestAssertError: shouldNotErr,
		},
		"dockerfile_doesnt_exist": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{"whatever:latest"},
					Goos:           "linux",
					Goarch:         "amd64",
					Dockerfile:     "testdata/Dockerfilezzz",
				},
			},
			assertImageLabels: noLabels,
			assertError:       shouldErr(`failed to copy dockerfile`),
		},
		"extra_file_doesnt_exist": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{"whatever:latest"},
					Goos:           "linux",
					Goarch:         "amd64",
					Dockerfile:     "testdata/Dockerfile",
					Files: []string{
						"testdata/nope.txt",
					},
				},
			},
			assertImageLabels: noLabels,
			assertError:       shouldErr(`failed to copy extra file 'testdata/nope.txt'`),
		},
		"binary doesnt exist": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{"whatever:latest"},
					Goos:           "linux",
					Goarch:         "amd64",
					Dockerfile:     "testdata/Dockerfile",
					IDs:            []string{"nope"},
				},
			},
			assertImageLabels: noLabels,
			assertError:       shouldErr(`failed to copy wont-exist`),
			extraPrepare: func(t *testing.T, ctx *context.Context) {
				t.Helper()
				ctx.Artifacts.Add(&artifact.Artifact{
					Name:   "wont-exist",
					Path:   "wont-exist",
					Goarch: "amd64",
					Goos:   "linux",
					Type:   artifact.Binary,
					Extra: map[string]any{
						artifact.ExtraID: "nope",
					},
				})
			},
		},
		"multiple_ids": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{registry + "goreleaser/multiple:latest"},
					Goos:           "darwin",
					Goarch:         "amd64",
					IDs:            []string{"mybin", "anotherbin", "subdir/subbin"},
					Dockerfile:     "testdata/Dockerfile.multiple",
				},
			},
			assertImageLabels:   noLabels,
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
			expect: []string{
				registry + "goreleaser/multiple:latest",
			},
		},
		"nfpm and multiple binaries": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{registry + "goreleaser/test_nfpm:latest"},
					Goos:           "linux",
					Goarch:         "amd64",
					IDs:            []string{"mybin", "anotherbin"},
					Dockerfile:     "testdata/Dockerfile.nfpm",
				},
			},
			assertImageLabels:   noLabels,
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
			expect: []string{
				registry + "goreleaser/test_nfpm:latest",
			},
		},
		"nfpm and multiple binaries on arm64": {
			dockers: []config.Docker{
				{
					ImageTemplates: []string{registry + "goreleaser/test_nfpm_arm:latest"},
					Goos:           "linux",
					Goarch:         "arm64",
					IDs:            []string{"mybin", "anotherbin"},
					Dockerfile:     "testdata/Dockerfile.nfpm",
				},
			},
			assertImageLabels:   noLabels,
			assertError:         shouldNotErr,
			pubAssertError:      shouldNotErr,
			manifestAssertError: shouldNotErr,
			expect: []string{
				registry + "goreleaser/test_nfpm_arm:latest",
			},
		},
	}

	start(t)

	// Cases use separate image names. Imagers within a case share tags, so run them in sequence.
	for name, docker := range table {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for imager := range imagers {
				t.Run(imager, func(t *testing.T) {
					folder := t.TempDir()
					dist := filepath.Join(folder, "dist")
					require.NoError(t, os.MkdirAll(filepath.Join(dist, "mybin", "subdir"), 0o755))
					// Separate image names are not separate images: identical build
					// contexts export the same image ID, so removing one case's tag
					// deletes the image another case is still pushing. Give every
					// case its own contents.
					write := func(path string) {
						require.NoError(t, os.WriteFile(
							filepath.Join(dist, path),
							[]byte(t.Name()+"/"+path),
							0o644,
						))
					}
					write(filepath.Join("mybin", "mybin"))
					write(filepath.Join("mybin", "anotherbin"))
					write(filepath.Join("mybin", "subdir", "subbin"))
					write("mynfpm.apk")
					for _, arch := range []string{"amd64", "386", "arm64"} {
						write(fmt.Sprintf("mybin_%s.apk", arch))
					}

					ctx := testctx.WrapWithCfg(t.Context(),
						config.Project{
							ProjectName:     "mybin",
							Dist:            dist,
							Dockers:         docker.dockers,
							DockerManifests: docker.manifests,
						},
						testctx.WithEnv(docker.env),
						testctx.WithVersion("1.0.0"),
						testctx.WithCurrentTag("v1.0.0"),
						testctx.WithCommit("a1b2c3d4"),
						testctx.WithSemver(1, 0, 0, ""))

					for _, os := range []string{"linux", "darwin"} {
						for _, arch := range []string{"amd64", "386", "arm64"} {
							for _, bin := range []string{"mybin", "anotherbin", "subdir/subbin"} {
								ctx.Artifacts.Add(&artifact.Artifact{
									Name:   bin,
									Path:   filepath.Join(dist, "mybin", bin),
									Goarch: arch,
									Goos:   os,
									Type:   artifact.Binary,
									Extra: map[string]any{
										artifact.ExtraID: bin,
									},
								})
							}
						}
					}
					for _, arch := range []string{"amd64", "386", "arm64"} {
						name := fmt.Sprintf("mybin_%s.apk", arch)
						ctx.Artifacts.Add(&artifact.Artifact{
							Name:   name,
							Path:   filepath.Join(dist, name),
							Goarch: arch,
							Goos:   "linux",
							Type:   artifact.LinuxPackage,
							Extra: map[string]any{
								artifact.ExtraID: "mybin",
							},
						})
					}

					if docker.extraPrepare != nil {
						docker.extraPrepare(t, ctx)
					}

					rmi := func(img string) error {
						return exec.CommandContext(t.Context(), "docker", "rmi", "--force", img).Run()
					}

					// this might fail as the image doesnt exist yet, so lets ignore the error
					for _, img := range docker.expect {
						_ = rmi(img)
					}

					for i := range ctx.Config.Dockers {
						docker := &ctx.Config.Dockers[i]
						docker.Use = imager
						docker.PushFlags = []string{}
					}
					for i := range ctx.Config.DockerManifests {
						manifest := &ctx.Config.DockerManifests[i]
						manifest.Use = useDocker
						manifest.PushFlags = []string{"--insecure"}
						manifest.CreateFlags = []string{"--insecure"}
					}
					require.NoError(t, Pipe{}.Default(ctx))
					require.NoError(t, ManifestPipe{}.Default(ctx))
					err := Pipe{}.Run(ctx)
					docker.assertError(t, err)
					if err == nil {
						docker.pubAssertError(t, Pipe{}.Publish(ctx))
						docker.manifestAssertError(t, ManifestPipe{}.Publish(ctx))
					}

					for _, d := range docker.dockers {
						docker.assertImageLabels(t, d.Use)
					}

					// this might should not fail as the image should have been created when
					// the step ran
					for _, img := range docker.expect {
						// t.Log("removing docker image", img)
						require.NoError(t, rmi(img), "could not delete image %s", img)
					}

					_ = ctx.Artifacts.Filter(
						artifact.Or(
							artifact.ByType(artifact.DockerImage),
							artifact.ByType(artifact.DockerManifest),
						),
					).Visit(func(a *artifact.Artifact) error {
						digest := artifact.MustExtra[string](*a, artifact.ExtraDigest)
						require.NotEmpty(t, digest, "missing digest for "+a.Name)
						return nil
					})
				})
			}
		})
	}
}

func TestBuildCommand(t *testing.T) {
	previous := dockerSupportsProvenanceFlags
	t.Cleanup(func() { dockerSupportsProvenanceFlags = previous })
	images := []string{"goreleaser/test_build_flag", "goreleaser/test_multiple_tags"}
	tests := []struct {
		name   string
		flags  []string
		buildx bool
		expect []string
	}{
		{
			name:   "no flags",
			flags:  []string{},
			expect: []string{"build", ".", "-t", images[0], "-t", images[1]},
		},
		{
			name:   "single flag",
			flags:  []string{"--label=foo"},
			expect: []string{"build", ".", "-t", images[0], "-t", images[1], "--label=foo"},
		},
		{
			name:   "multiple flags",
			flags:  []string{"--label=foo", "--build-arg=bar=baz"},
			expect: []string{"build", ".", "-t", images[0], "-t", images[1], "--label=foo", "--build-arg=bar=baz"},
		},
		{
			name:   "buildx",
			buildx: true,
			flags:  []string{"--label=foo", "--build-arg=bar=baz"},
			expect: []string{"buildx", "build", ".", "--load", "-t", images[0], "-t", images[1], "--label=foo", "--build-arg=bar=baz"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, supported := range []bool{false, true} {
				t.Run(fmt.Sprintf("provenance=%t", supported), func(t *testing.T) {
					dockerSupportsProvenanceFlags = func() bool { return supported }
					expected := tt.expect
					if supported {
						expected = append(expected, "--provenance=false", "--sbom=false")
					}
					imager := dockerImager{buildx: tt.buildx}
					require.Equal(t, expected, imager.buildCommand(images, tt.flags))
				})
			}
		})
	}
}

func TestDockerImagerPushUsesFlags(t *testing.T) {
	const digest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	dir := t.TempDir()
	source := filepath.Join(dir, "main.go")
	require.NoError(t, os.WriteFile(source, []byte(`package main

import (
	"fmt"
	"os"
	"strings"
)

func main() {
	if err := os.WriteFile(os.Getenv("DOCKER_ARGS_FILE"), []byte(strings.Join(os.Args[1:], "\n")), 0o644); err != nil {
		panic(err)
	}
	fmt.Println("digest: `+digest+`")
}
`), 0o644))
	fakeDocker := filepath.Join(dir, "docker")
	if os.PathSeparator == '\\' {
		fakeDocker += ".exe"
	}
	out, err := exec.CommandContext(t.Context(), "go", "build", "-o", fakeDocker, source).CombinedOutput()
	require.NoError(t, err, string(out))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	tests := []struct {
		name  string
		flags []string
		want  []string
	}{
		{
			name:  "empty flags",
			flags: nil,
			want:  []string{"push", "example.invalid/app:v1"},
		},
		{
			name:  "configured flags",
			flags: []string{"--disable-content-trust=false"},
			want:  []string{"push", "--disable-content-trust=false", "example.invalid/app:v1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			argsFile := filepath.Join(t.TempDir(), "args")
			t.Setenv("DOCKER_ARGS_FILE", argsFile)

			gotDigest, err := dockerImager{}.Push(testctx.Wrap(t.Context()), "example.invalid/app:v1", tt.flags)
			require.NoError(t, err)
			require.Equal(t, digest, gotDigest)
			bts, err := os.ReadFile(argsFile)
			require.NoError(t, err)
			require.Equal(t, tt.want, strings.Split(string(bts), "\n"))
		})
	}
}

func TestDescription(t *testing.T) {
	require.NotEmpty(t, Pipe{}.String())
}

func TestNoDockerWithoutImageName(t *testing.T) {
	testlib.AssertSkipped(t, Pipe{}.Run(testctx.WrapWithCfg(t.Context(), config.Project{
		Dockers: []config.Docker{
			{
				Goos: "linux",
			},
		},
	})))
}

func TestDefault(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Retry: config.Retry{
			Attempts: 10,
			Delay:    10 * time.Second,
			MaxDelay: 5 * time.Minute,
		},
		Dockers: []config.Docker{
			{
				IDs: []string{"aa"},
			},
			{
				Use: useBuildx,
			},
		},
		DockerManifests: []config.DockerManifest{
			{},
			{
				Use: useDocker,
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Len(t, ctx.Config.Dockers, 2)
	docker := ctx.Config.Dockers[0]
	require.Equal(t, "linux", docker.Goos)
	require.Equal(t, "amd64", docker.Goarch)
	require.Equal(t, "6", docker.Goarm)
	require.Equal(t, []string{"aa"}, docker.IDs)
	require.Equal(t, useDocker, docker.Use)
	docker = ctx.Config.Dockers[1]
	require.Equal(t, useBuildx, docker.Use)
	require.Equal(t, uint(10), docker.Retry.Attempts)
	require.Equal(t, 10*time.Second, docker.Retry.Delay)
	require.Equal(t, 5*time.Minute, docker.Retry.MaxDelay)

	require.NoError(t, ManifestPipe{}.Default(ctx))
	require.Len(t, ctx.Config.DockerManifests, 2)
	require.Equal(t, useDocker, ctx.Config.DockerManifests[0].Use)
	require.Equal(t, useDocker, ctx.Config.DockerManifests[1].Use)

	for _, manifest := range ctx.Config.DockerManifests {
		require.Equal(t, uint(10), manifest.Retry.Attempts)
		require.Equal(t, 10*time.Second, manifest.Retry.Delay)
		require.Equal(t, 5*time.Minute, manifest.Retry.MaxDelay)
	}
}

func TestDefaultDuplicateID(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dockers: []config.Docker{
			{ID: "foo"},
			{},
			{ID: "bar"},
			{ID: "foo"},
		},
		DockerManifests: []config.DockerManifest{
			{ID: "bar"},
			{},
			{ID: "bar"},
			{ID: "foo"},
		},
	})

	require.EqualError(t, Pipe{}.Default(ctx), "found 2 dockers with the ID 'foo', please fix your config")
	require.EqualError(t, ManifestPipe{}.Default(ctx), "found 2 docker_manifests with the ID 'bar', please fix your config")
}

func TestDefaultInvalidUse(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dockers: []config.Docker{
			{
				Use: "something",
			},
		},
		DockerManifests: []config.DockerManifest{
			{
				Use: "something",
			},
		},
	})

	err := Pipe{}.Default(ctx)
	require.Error(t, err)
	require.True(t, strings.HasPrefix(err.Error(), `invalid use: something, valid options are`))

	err = ManifestPipe{}.Default(ctx)
	require.Error(t, err)
	require.True(t, strings.HasPrefix(err.Error(), `docker manifest: invalid use: something, valid options are`))
}

func TestDefaultDockerfile(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Builds: []config.Build{
			{},
		},
		Dockers: []config.Docker{
			{},
			{},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Len(t, ctx.Config.Dockers, 2)
	require.Equal(t, "Dockerfile", ctx.Config.Dockers[0].Dockerfile)
	require.Equal(t, "Dockerfile", ctx.Config.Dockers[1].Dockerfile)
}

func TestDraftRelease(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Release: config.Release{
			Draft: true,
		},
	})

	require.False(t, pipe.IsSkip(Pipe{}.Publish(ctx)))
}

func TestDefaultNoDockers(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dockers: []config.Docker{},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Empty(t, ctx.Config.Dockers)
}

func TestDefaultFilesDot(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: "/tmp/distt",
		Dockers: []config.Docker{
			{
				Files: []string{"./lala", "./lolsob", "."},
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
}

func TestDefaultFilesDis(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: "/tmp/dist",
		Dockers: []config.Docker{
			{
				Files: []string{"./fooo", "/tmp/dist/asdasd/asd", "./bar"},
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
}

func TestDefaultSet(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dockers: []config.Docker{
			{
				IDs:        []string{"foo"},
				Goos:       "windows",
				Goarch:     "i386",
				Dockerfile: "Dockerfile.foo",
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Len(t, ctx.Config.Dockers, 1)
	docker := ctx.Config.Dockers[0]
	require.Equal(t, "windows", docker.Goos)
	require.Equal(t, "i386", docker.Goarch)
	require.Equal(t, []string{"foo"}, docker.IDs)
	require.Equal(t, "Dockerfile.foo", docker.Dockerfile)
}

func Test_processImageTemplates(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Builds: []config.Build{
				{
					ID: "default",
				},
			},
			Dockers: []config.Docker{
				{
					Dockerfile: "Dockerfile.foo",
					ImageTemplates: []string{
						"user/image:{{.Tag}}",
						"gcr.io/image:{{.Tag}}-{{.Env.FOO}}",
						"gcr.io/image:v{{.Major}}.{{.Minor}}",
					},
					SkipPush: "true",
				},
			},
			Env: []string{"FOO=123"},
		},
		testctx.WithVersion("1.0.0"),
		testctx.WithCurrentTag("v1.0.0"),
		testctx.WithCommit("a1b2c3d4"),
		testctx.WithSemver(1, 0, 0, ""))

	require.NoError(t, Pipe{}.Default(ctx))
	require.Len(t, ctx.Config.Dockers, 1)

	docker := ctx.Config.Dockers[0]
	require.Equal(t, "Dockerfile.foo", docker.Dockerfile)

	images, err := processImageTemplates(ctx, docker)
	require.NoError(t, err)
	require.Equal(t, []string{
		"user/image:v1.0.0",
		"gcr.io/image:v1.0.0-123",
		"gcr.io/image:v1.0",
	}, images)
}

func TestSkip(t *testing.T) {
	t.Run("image", func(t *testing.T) {
		t.Run("skip", func(t *testing.T) {
			require.True(t, Pipe{}.Skip(testctx.Wrap(t.Context())))
		})

		t.Run("skip docker", func(t *testing.T) {
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dockers: []config.Docker{{}},
			}, testctx.Skip(skips.Docker))

			require.True(t, Pipe{}.Skip(ctx))
		})

		t.Run("dont skip", func(t *testing.T) {
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dockers: []config.Docker{{}},
			})

			require.False(t, Pipe{}.Skip(ctx))
		})
	})

	t.Run("manifest", func(t *testing.T) {
		t.Run("skip", func(t *testing.T) {
			require.True(t, ManifestPipe{}.Skip(testctx.Wrap(t.Context())))
		})

		t.Run("skip docker", func(t *testing.T) {
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				DockerManifests: []config.DockerManifest{{}},
			}, testctx.Skip(skips.Docker))

			require.True(t, ManifestPipe{}.Skip(ctx))
		})

		t.Run("dont skip", func(t *testing.T) {
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				DockerManifests: []config.DockerManifest{{}},
			})

			require.False(t, ManifestPipe{}.Skip(ctx))
		})
	})
}

func TestWithDigest(t *testing.T) {
	artifacts := artifact.New()
	artifacts.Add(&artifact.Artifact{
		Name: "localhost:5050/owner/img:t1",
		Type: artifact.DockerImage,
		Extra: artifact.Extras{
			artifact.ExtraDigest: "sha256:d1",
		},
	})
	artifacts.Add(&artifact.Artifact{
		Name: "localhost:5050/owner/img:t2",
		Type: artifact.DockerImage,
		Extra: artifact.Extras{
			artifact.ExtraDigest: "sha256:d2",
		},
	})
	artifacts.Add(&artifact.Artifact{
		Name: "localhost:5050/owner/img:t3",
		Type: artifact.DockerImage,
	})

	for _, use := range []string{useDocker, useBuildx} {
		t.Run(use, func(t *testing.T) {
			t.Run("good", func(t *testing.T) {
				require.Equal(t, "localhost:5050/owner/img:t1@sha256:d1", withDigest("localhost:5050/owner/img:t1", artifacts.List()))
			})

			t.Run("no digest", func(t *testing.T) {
				require.Equal(t, "localhost:5050/owner/img:t3", withDigest("localhost:5050/owner/img:t3", artifacts.List()))
			})

			t.Run("no match", func(t *testing.T) {
				require.Equal(t, "localhost:5050/owner/img:t4", withDigest("localhost:5050/owner/img:t4", artifacts.List()))
			})
		})
	}
}

func TestDependencies(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dockers: []config.Docker{
			{Use: useBuildx},
			{Use: useDocker},
			{Use: "nope"},
		},
		DockerManifests: []config.DockerManifest{
			{Use: useBuildx},
			{Use: useDocker},
			{Use: "nope"},
		},
	})

	require.Equal(t, []string{"docker", "docker"}, Pipe{}.Dependencies(ctx))
	require.Equal(t, []string{"docker", "docker"}, ManifestPipe{}.Dependencies(ctx))
}

func TestIsFileNotFoundError(t *testing.T) {
	t.Run("executable not in path", func(t *testing.T) {
		require.False(t, isFileNotFoundError(`error getting credentials - err: exec: "docker-credential-desktop": executable file not found in $PATH, out:`))
	})

	t.Run("file not found", func(t *testing.T) {
		require.True(t, isFileNotFoundError(`./foo: file not found`))
		require.True(t, isFileNotFoundError(`./foo: not found: not found`))
	})
}

func TestValidateImager(t *testing.T) {
	tests := []struct {
		use       string
		wantError string
	}{
		{use: "docker"},
		{use: "buildx"},
		{use: "notFound", wantError: "invalid use: notFound, valid options are [buildx docker]"},
	}

	for _, tt := range tests {
		t.Run(tt.use, func(t *testing.T) {
			err := validateImager(tt.use)
			if tt.wantError != "" {
				require.EqualError(t, err, tt.wantError)
				return
			}
			require.NoError(t, err)
		})
	}
}

type countingImager struct {
	failures int32
	err      error
	calls    atomic.Int32
}

func (i *countingImager) Build(*context.Context, string, []string, []string) error {
	if i.calls.Add(1) <= i.failures {
		return i.err
	}
	return nil
}

func (i *countingImager) Push(*context.Context, string, []string) (string, error) {
	return "", nil
}

type wheelIDImager struct {
	calls atomic.Int32
}

func (i *wheelIDImager) Build(_ *context.Context, root string, _ []string, _ []string) error {
	i.calls.Add(1)
	if _, err := os.Stat(filepath.Join(root, "mytool-1.0.0-py3-none-any.whl")); err != nil {
		return err
	}
	return nil
}

func (i *wheelIDImager) Push(*context.Context, string, []string) (string, error) {
	return "", nil
}

func TestRunWithSelectedWheelID(t *testing.T) {
	const imagerName = "test-wheel-id"
	lock.Lock()
	previous, existed := imagers[imagerName]
	lock.Unlock()
	t.Cleanup(func() {
		lock.Lock()
		defer lock.Unlock()
		if existed {
			imagers[imagerName] = previous
		} else {
			delete(imagers, imagerName)
		}
	})

	dir := t.TempDir()
	wheel := filepath.Join(dir, "mytool-1.0.0-py3-none-any.whl")
	require.NoError(t, os.WriteFile(wheel, []byte("wheel"), 0o644))
	dockerfile := filepath.Join(dir, "Dockerfile")
	require.NoError(t, os.WriteFile(dockerfile, []byte("FROM scratch\nCOPY mytool-1.0.0-py3-none-any.whl /wheel.whl\n"), 0o644))

	im := &wheelIDImager{}
	registerImager(imagerName, im)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dockers: []config.Docker{
			{
				Use:            imagerName,
				Dockerfile:     dockerfile,
				ImageTemplates: []string{"example.invalid/mytool:latest"},
				IDs:            []string{"python"},
			},
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "mytool-1.0.0-py3-none-any.whl",
		Path:   wheel,
		Goos:   "all",
		Goarch: "all",
		Type:   artifact.PyWheel,
		Extra: map[string]any{
			artifact.ExtraID: "python",
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Run(ctx))
	require.Equal(t, int32(1), im.calls.Load())
}

func TestIsRetriablePush(t *testing.T) {
	require.True(t, isRetriablePush(fmt.Errorf("failed to push %s: %w", "ghcr.io/foo/bar:v1",
		errors.New("exit status 1: unknown blob\nThe push refers to repository [ghcr.io/foo/bar]"))))
	require.True(t, isRetriablePush(fmt.Errorf("failed to push %s: %w", "ghcr.io/foo/bar:v1",
		errors.New("exit status 1: unknown: blob unknown to registry"))))
	require.True(t, isRetriablePush(errors.New("received unexpected HTTP status: 503 Service Unavailable")))
	require.True(t, isRetriablePush(io.EOF))
	require.False(t, isRetriablePush(errors.New("denied: permission_denied: write_package")))
}

func TestDockerBuildRetries(t *testing.T) {
	for _, name := range []string{"test-build-retriable", "test-build-fatal"} {
		lock.Lock()
		previous, existed := imagers[name]
		lock.Unlock()
		t.Cleanup(func() {
			lock.Lock()
			defer lock.Unlock()
			if existed {
				imagers[name] = previous
			} else {
				delete(imagers, name)
			}
		})
	}
	retry := config.Retry{Attempts: 5, Delay: time.Millisecond, MaxDelay: time.Millisecond}

	t.Run("retries transient failures", func(t *testing.T) {
		im := &countingImager{failures: 2, err: errors.New("toomanyrequests: too many requests")}
		registerImager("test-build-retriable", im)
		require.NoError(t, dockerBuild(
			testctx.Wrap(t.Context()),
			config.Docker{Use: "test-build-retriable", Retry: retry},
			t.TempDir(),
			[]string{"img"},
			nil,
		))
		require.Equal(t, int32(3), im.calls.Load())
	})

	t.Run("does not retry fatal failures", func(t *testing.T) {
		im := &countingImager{failures: 5, err: errors.New("COPY failed: file not found")}
		registerImager("test-build-fatal", im)
		require.Error(t, dockerBuild(
			testctx.Wrap(t.Context()),
			config.Docker{Use: "test-build-fatal", Retry: retry},
			t.TempDir(),
			[]string{"img"},
			nil,
		))
		require.Equal(t, int32(1), im.calls.Load())
	})
}

func TestRunCommandRetriesMaskedErrors(t *testing.T) {
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	t.Setenv("GO_WANT_DOCKER_COMMAND_HELPER", "1")
	t.Setenv("TEST_CREDENTIALS", "Unavailable")

	ctx := testctx.Wrap(t.Context())

	t.Run("build and push 503", func(t *testing.T) {
		t.Setenv("DOCKER_ENV_HELPER_STDERR", "received unexpected HTTP status: 503 Service Unavailable")

		err := runCommand(ctx, t.TempDir(), os.Args[0], "-test.run=TestDockerCommandHelper")
		require.Error(t, err)
		require.True(t, isRetriableBuild(err))
		require.Contains(t, err.Error(), "503 Service $TEST_CREDENTIALS")
		require.NotContains(t, err.Error(), "Unavailable")

		_, err = runCommandWithOutput(ctx, t.TempDir(), os.Args[0], "-test.run=TestDockerCommandHelper")
		require.Error(t, err)
		require.True(t, isRetriablePush(err))
		require.Contains(t, err.Error(), "503 Service $TEST_CREDENTIALS")
		require.NotContains(t, err.Error(), "Unavailable")
	})

	t.Run("manifest verification", func(t *testing.T) {
		t.Setenv("TEST_CREDENTIALS", "verification failed")
		t.Setenv("DOCKER_ENV_HELPER_STDERR", "manifest verification failed for digest sha256:abc")

		err := runCommand(ctx, t.TempDir(), os.Args[0], "-test.run=TestDockerCommandHelper")
		require.Error(t, err)
		require.True(t, isRetriableManifestCreate(err))
		require.Contains(t, err.Error(), "manifest $TEST_CREDENTIALS for digest")
		require.NotContains(t, err.Error(), "verification failed")
	})
}

func TestOutputMatcherSplitWrites(t *testing.T) {
	m := newOutputMatcher()
	_, err := m.Write([]byte(strings.Repeat("x", 512)))
	require.NoError(t, err)
	require.LessOrEqual(t, len(m.tail), maxMarkerOverlap)

	_, err = m.Write([]byte("received unexpected HTTP status: 503 "))
	require.NoError(t, err)
	require.False(t, m.matched[0])
	require.False(t, m.matched[1])

	_, err = m.Write([]byte("Service Unavailable\nmanifest verification "))
	require.NoError(t, err)
	require.True(t, m.matched[0])
	require.True(t, m.matched[1])
	require.False(t, m.matched[2])

	_, err = m.Write([]byte("failed for digest sha256:abc\n"))
	require.NoError(t, err)
	require.True(t, m.matched[2])
	require.Empty(t, m.tail)
}
