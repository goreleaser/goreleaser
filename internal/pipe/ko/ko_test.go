package ko

import (
	"archive/tar"
	stdctx "context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/distribution/distribution/v3/registry/auth/htpasswd"
	_ "github.com/distribution/distribution/v3/registry/storage/driver/inmemory"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/ko/pkg/caps"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/stretchr/testify/require"
)

const (
	registry1Port = "5052"
	registry1     = "localhost:5052/"
	registry2Port = "5053"
	registry2     = "localhost:5053/"
	registry3Port = "5054"
	registry3     = "localhost:5054/"
	registry4Port = "5055"
	registry4     = "localhost:5055/"
	registry5Port = "5056"
	registry5     = "localhost:5056/"
	registry6Port = "5057"
	registry6     = "localhost:5057/"
)

func TestDefault(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Env: []string{
			"KO_DOCKER_REPO=" + registry1,
			"COSIGN_REPOSITORY=" + registry1,
			"LDFLAGS=foobar",
			"FLAGS=barfoo",
			"LE_ENV=test",
		},
		ProjectName: "test",
		Builds: []config.Build{
			{
				ID:      "test",
				Dir:     ".",
				Ldflags: []string{"{{.Env.LDFLAGS}}"},
				Flags:   []string{"{{.Env.FLAGS}}"},
				Env:     []string{"SOME_ENV={{.Env.LE_ENV}}"},
			},
		},
		Kos: []config.Ko{
			{},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Equal(t, config.Ko{
		ID:           "test",
		Build:        "test",
		BaseImage:    chainguardStatic,
		Repositories: []string{registry1},
		Platforms:    []string{"linux/amd64"},
		SBOM:         "spdx",
		Tags:         []string{"latest"},
		WorkingDir:   ".",
		Ldflags:      []string{"{{.Env.LDFLAGS}}"},
		Flags:        []string{"{{.Env.FLAGS}}"},
		Env:          []string{"SOME_ENV={{.Env.LE_ENV}}"},
	}, ctx.Config.Kos[0])
}

func TestGoToolchain(t *testing.T) {
	for name, tt := range map[string]struct {
		tool     string
		buildEnv []string
		koEnv    []string
		want     []string
	}{
		"default tool":      {tool: "", want: nil},
		"go":                {tool: "go", want: nil},
		"custom binary":     {tool: "/opt/mygo/bin/go", want: nil},
		"templated":         {tool: "{{ .Env.GOBIN }}", want: nil},
		"versioned":         {tool: "go1.25.3", want: []string{"GOTOOLCHAIN=go1.25.3+auto"}},
		"language version":  {tool: "go1.26", want: nil},
		"old minor":         {tool: "go1.20", want: []string{"GOTOOLCHAIN=go1.20+auto"}},
		"release candidate": {tool: "go1.26rc1", want: []string{"GOTOOLCHAIN=go1.26rc1+auto"}},
		"versioned path":    {tool: "/home/me/go/bin/go1.25.3", want: []string{"GOTOOLCHAIN=go1.25.3+auto"}},
		"inherited env": {
			tool:     "go1.25.3",
			buildEnv: []string{"FOO=bar"},
			want:     []string{"FOO=bar", "GOTOOLCHAIN=go1.25.3+auto"},
		},
		"ko env": {
			tool:     "go1.25.3",
			buildEnv: []string{"FOO=bar"},
			koEnv:    []string{"BAR=foo"},
			want:     []string{"BAR=foo", "GOTOOLCHAIN=go1.25.3+auto"},
		},
		"explicit toolchain": {
			tool:  "go1.25.3",
			koEnv: []string{"GOTOOLCHAIN=go1.26.0"},
			want:  []string{"GOTOOLCHAIN=go1.26.0"},
		},
		"explicit templated toolchain": {
			tool:  "go1.25.3",
			koEnv: []string{"{{ if .IsSnapshot }}GOTOOLCHAIN=go1.26.0{{ else }}GOTOOLCHAIN=local{{ end }}"},
			want:  []string{"GOTOOLCHAIN=local"},
		},
		"inherited templated toolchain": {
			tool:     "go1.25.3",
			buildEnv: []string{"GOTOOLCHAIN={{ .Env.TOOLCHAIN }}"},
			want:     []string{"GOTOOLCHAIN=local"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				ProjectName: "test",
				Builds: []config.Build{
					{ID: "test", Tool: tt.tool, Env: tt.buildEnv},
				},
				Kos: []config.Ko{{
					WorkingDir:   "./testdata/app/",
					Repositories: []string{registry1 + "goreleasertest/testapp"},
					Env:          tt.koEnv,
				}},
			}, testctx.WithEnv(map[string]string{"TOOLCHAIN": "local"}))
			require.NoError(t, Pipe{}.Default(ctx))
			opts, err := buildBuildOptions(ctx, ctx.Config.Kos[0])
			require.NoError(t, err)
			require.Equal(t, tt.want, opts.env)
		})
	}
}

func TestDefaultCycloneDX(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "test",
		Env:         []string{"KO_DOCKER_REPO=" + registry1},
		Kos: []config.Ko{
			{SBOM: "cyclonedx"},
		},
		Builds: []config.Build{
			{ID: "test"},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.True(t, ctx.Deprecated)
	require.Equal(t, "none", ctx.Config.Kos[0].SBOM)
}

func TestDefaultGoVersionM(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "test",
		Env:         []string{"KO_DOCKER_REPO=" + registry1},
		Kos: []config.Ko{
			{SBOM: "go.version-m"},
		},
		Builds: []config.Build{
			{ID: "test"},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.True(t, ctx.Deprecated)
	require.Equal(t, "none", ctx.Config.Kos[0].SBOM)
}

func TestDefaultNoImage(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "test",
		Builds: []config.Build{
			{
				ID: "test",
			},
		},
		Kos: []config.Ko{
			{},
		},
	})

	require.ErrorIs(t, Pipe{}.Default(ctx), errNoRepositories)
}

func TestDescription(t *testing.T) {
	require.NotEmpty(t, Pipe{}.String())
}

func TestSkip(t *testing.T) {
	t.Run("skip ko set", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Kos: []config.Ko{{}},
		}, testctx.Skip(skips.Ko))

		require.True(t, Pipe{}.Skip(ctx))
	})
	t.Run("skip no kos", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context())
		require.True(t, Pipe{}.Skip(ctx))
	})
	t.Run("dont skip", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Kos: []config.Ko{{}},
		})

		require.False(t, Pipe{}.Skip(ctx))
	})
}

func TestBuildBuildOptionsEmptyMain(t *testing.T) {
	// ko.main is optional: an empty main must still resolve the package in
	// the working directory.
	ctx := testctx.Wrap(t.Context())
	opts, err := buildBuildOptions(ctx, config.Ko{
		ID:           "default",
		WorkingDir:   "./testdata/app/",
		Repositories: []string{"localhost:5000/goreleasertest/testapp"},
		Platforms:    []string{"linux/amd64"},
	})
	require.NoError(t, err)
	require.Equal(t, "testapp", opts.importPath)
}

func TestBuildBuildOptionsPlatforms(t *testing.T) {
	cfg := config.Ko{
		ID:           "default",
		WorkingDir:   "./testdata/app/",
		Repositories: []string{"localhost:5000/goreleasertest/testapp"},
		Platforms: []string{
			"linux/amd64",
			`{{ if not (isEnvSet "SINGLE") }}linux/arm64{{ end }}`,
		},
	}

	t.Run("all", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context(), testctx.WithEnv(map[string]string{}))
		opts, err := buildBuildOptions(ctx, cfg)
		require.NoError(t, err)
		require.Equal(t, []string{"linux/amd64", "linux/arm64"}, opts.platforms)
	})

	t.Run("empty platforms are ignored", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context(), testctx.WithEnv(map[string]string{"SINGLE": "1"}))
		opts, err := buildBuildOptions(ctx, cfg)
		require.NoError(t, err)
		require.Equal(t, []string{"linux/amd64"}, opts.platforms)
	})

	t.Run("platform entries are preserved", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context(), testctx.WithEnv(map[string]string{
			"PLATFORMS": "linux/arm64, linux/s390x",
		}))
		cfg := cfg
		cfg.Platforms = []string{"linux/amd64\n", "{{ .Env.PLATFORMS }}"}
		opts, err := buildBuildOptions(ctx, cfg)
		require.NoError(t, err)
		require.Equal(t, []string{"linux/amd64\n", "linux/arm64, linux/s390x"}, opts.platforms)
	})

	t.Run("no platforms left", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context(), testctx.WithEnv(map[string]string{}))
		cfg := cfg
		cfg.WorkingDir = "./testdata/nope/"
		cfg.Platforms = []string{`{{ if isEnvSet "NOPE" }}linux/amd64{{ end }}`}
		_, err := buildBuildOptions(ctx, cfg)
		testlib.AssertSkipped(t, err)
	})
}

func TestSecondaryDestinationsUseKoNamer(t *testing.T) {
	one := &buildOptions{
		importPath: "example.com/project/cmd/one",
		imageRepos: []string{
			"first.invalid/team",
			"second.invalid/team",
		},
		tags: []string{"latest"},
	}
	two := &buildOptions{
		importPath: "example.com/project/cmd/two",
		imageRepos: []string{
			"first.invalid/team",
			"second.invalid/team",
		},
		tags: []string{"latest"},
	}

	require.Len(t, secondaryDestinations(one), 1)
	require.Len(t, secondaryDestinations(two), 1)
	require.NotEqual(t, secondaryDestinations(one), secondaryDestinations(two))
	require.Regexp(t, `^second\.invalid/team/one-[a-f0-9]{32}:latest$`, secondaryDestinations(one)[0])
	require.Regexp(t, `^second\.invalid/team/two-[a-f0-9]{32}:latest$`, secondaryDestinations(two)[0])

	one.bare = true
	two.bare = true
	require.Equal(t, []string{"second.invalid/team:latest"}, secondaryDestinations(one))
	require.Equal(t, secondaryDestinations(one), secondaryDestinations(two))

	one.imageRepos = one.imageRepos[:1]
	require.Empty(t, secondaryDestinations(one))
}

func TestMakeArtifactStoresDigestFreePath(t *testing.T) {
	const digest = "sha256:d7bf8be1b156cc0cd9d2e33765a69bc968d4ef6b2dea9b207d63129b9709862a"

	art := makeArtifact("default", "ghcr.io/acme/app:v1.2.3@"+digest, digest)
	require.Equal(t, "ghcr.io/acme/app:v1.2.3", art.Name)
	require.Equal(t, art.Name, art.Path)
	require.Equal(t, "default", art.Extra[artifact.ExtraID])
	require.Equal(t, digest, art.Extra[artifact.ExtraDigest])

	signingRef := art.Path + "@" + artifact.ExtraOr(*art, artifact.ExtraDigest, "")
	require.Equal(t, 1, strings.Count(signingRef, "@sha256:"))
	_, err := name.ParseReference(signingRef)
	require.NoError(t, err)

	art = makeArtifact("default", "ghcr.io/acme/app:v1.2.3", digest)
	require.Equal(t, "ghcr.io/acme/app:v1.2.3", art.Path)
}

func TestPublishPipeNoMatchingBuild(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Builds: []config.Build{
			{
				ID: "doesnt matter",
			},
		},
		Kos: []config.Ko{
			{
				ID:    "default",
				Build: "wont match nothing",
			},
		},
	})

	require.EqualError(t, Pipe{}.Default(ctx), `no builds with id "wont match nothing"`)
}

func TestPublishPipeSuccess(t *testing.T) {
	t.Parallel()

	testlib.SkipIfWindows(t, "ko doesn't work in windows")
	testlib.CheckDocker(t)
	testlib.StartRegistry(t, "ko_registry1", registry1Port)
	testlib.StartRegistry(t, "ko_registry2", registry2Port)

	chainguardStaticLabels := map[string]string{
		"dev.chainguard.package.main":      "",
		"dev.chainguard.image.title":       "static",
		"org.opencontainers.image.authors": "Chainguard Team https://www.chainguard.dev/",
		"org.opencontainers.image.source":  "https://github.com/chainguard-images/images/tree/main/images/static",
		"org.opencontainers.image.url":     "https://images.chainguard.dev/directory/image/static/overview",
		"org.opencontainers.image.vendor":  "Chainguard",
		"org.opencontainers.image.created": ".*",
		"org.opencontainers.image.title":   "static",
	}
	baseImageAnnotations := map[string]string{
		"org.opencontainers.image.base.name":   ".*",
		"org.opencontainers.image.base.digest": ".*",
	}

	table := []struct {
		Name                string
		SBOM                string
		SBOMDirectory       string
		BaseImage           string
		Labels              map[string]string
		ExpectedLabels      map[string]string
		Annotations         map[string]string
		ExpectedAnnotations map[string]string
		User                string
		Platforms           []string
		Tags                []string
		CreationTime        string
		KoDataCreationTime  string
		LocalDomain         string
		LinuxCapabilities   []string
	}{
		{
			Name:          "sbom-none",
			SBOM:          "none",
			SBOMDirectory: "",
		},
		{
			Name: "sbom-spdx",
			SBOM: "spdx",
		},
		{
			Name:          "sbom-spdx-with-dir",
			SBOM:          "spdx",
			SBOMDirectory: "testdata/app/",
		},
		{
			Name:      "base-image-is-not-index",
			BaseImage: "alpine:latest@sha256:c0d488a800e4127c334ad20d61d7bc21b4097540327217dfab52262adc02380c",
		},
		{
			Name:      "multiple-platforms",
			Platforms: []string{"linux/amd64", "linux/arm64"},
		},
		{
			Name:           "labels",
			Labels:         map[string]string{"foo": "bar", "project": "{{.ProjectName}}"},
			ExpectedLabels: map[string]string{"foo": "bar", "project": "test"},
		},
		{
			Name:                "annotations",
			Annotations:         map[string]string{"foo": "bar", "project": "{{.ProjectName}}"},
			ExpectedAnnotations: map[string]string{"foo": "bar", "project": "test"},
		},
		{
			Name: "user",
			User: "1234:1234",
		},
		{
			Name:         "creation-time",
			CreationTime: "1672531200",
		},
		{
			Name:               "kodata-creation-time",
			KoDataCreationTime: "1672531200",
		},
		{
			Name:              "linux-capabilities",
			LinuxCapabilities: []string{"net_bind_service"},
		},
		{
			Name: "tag-templates",
			Tags: []string{
				"{{if not .Prerelease }}{{.Version}}{{ end }}",
				"   ", // empty
			},
		},
		{
			Name: "tag-template-eval-empty",
			Tags: []string{
				"{{.Version}}",
				"{{if .Prerelease }}latest{{ end }}",
			},
		},
	}

	for _, table := range table {
		t.Run(table.Name, func(t *testing.T) {
			t.Parallel()
			// SBOM tags are keyed by digest, so cases need separate repositories.
			repositories := []string{
				fmt.Sprintf("%sgoreleasertest/testapp-%s", registry1, table.Name),
				fmt.Sprintf("%sgoreleasertest/testapp-%s", registry2, table.Name),
			}
			if len(table.Tags) == 0 {
				table.Tags = []string{table.Name}
			}
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				ProjectName: "test",
				Builds: []config.Build{
					{
						ID:      "foo",
						Ldflags: []string{"-s", "-w"},
						Flags:   []string{"-tags", "netgo"},
						Env:     []string{"GOCACHE=" + gocacheOnce()},
					},
				},
				Kos: []config.Ko{
					{
						ID:                 "default",
						Build:              "foo",
						WorkingDir:         "./testdata/app/",
						BaseImage:          table.BaseImage,
						Repositories:       repositories,
						Labels:             table.Labels,
						Annotations:        table.Annotations,
						User:               table.User,
						Platforms:          table.Platforms,
						Tags:               table.Tags,
						CreationTime:       table.CreationTime,
						KoDataCreationTime: table.KoDataCreationTime,
						SBOM:               table.SBOM,
						SBOMDirectory:      table.SBOMDirectory,
						LinuxCapabilities:  table.LinuxCapabilities,
						Bare:               true,
					},
				},
			}, testctx.WithVersion("1.2.0"))

			if table.BaseImage == "" {
				if table.User == "" {
					table.User = "65532"
				}
				table.ExpectedLabels = mergeMaps(table.ExpectedLabels, chainguardStaticLabels)
			}
			table.ExpectedAnnotations = mergeMaps(table.ExpectedAnnotations, baseImageAnnotations)

			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, Pipe{}.Publish(ctx))

			manifests := ctx.Artifacts.Filter(artifact.ByType(artifact.DockerManifest)).List()
			require.Len(t, manifests, 2) // both registries
			require.NotEmpty(t, manifests[0].Name)
			require.Equal(t, manifests[0].Name, manifests[0].Path)
			require.NotEmpty(t, manifests[0].Extra[artifact.ExtraDigest])
			require.Equal(t, "default", manifests[0].Extra[artifact.ExtraID])

			tags, err := tmpl.New(ctx).Slice(table.Tags)
			require.NoError(t, err)
			tags = removeEmpty(tags)
			require.Len(t, tags, 1)

			repository := repositories[0]
			ref, err := name.ParseReference(
				fmt.Sprintf("%s:latest", repository),
				name.Insecure,
			)
			require.NoError(t, err)
			_, err = remote.Index(ref)
			require.Error(t, err) // latest should not exist

			ref, err = name.ParseReference(
				fmt.Sprintf("%s:%s", repository, tags[0]),
				name.Insecure,
			)
			require.NoError(t, err)

			repository2 := repositories[1]
			_, err = name.ParseReference(
				fmt.Sprintf("%s:%s", repository2, tags[0]),
				name.Insecure,
			)
			require.NoError(t, err)

			index, err := remote.Index(ref)
			if len(table.Platforms) > 1 {
				require.NoError(t, err)
				imf, err := index.IndexManifest()
				require.NoError(t, err)

				compareMaps(t, table.ExpectedAnnotations, imf.Annotations)

				platforms := make([]string, 0, len(imf.Manifests))
				for _, mf := range imf.Manifests {
					platforms = append(platforms, mf.Platform.String())
				}
				require.ElementsMatch(t, table.Platforms, platforms)
			} else {
				require.Error(t, err)
			}

			image, err := remote.Image(ref)
			require.NoError(t, err)

			digest, err := image.Digest()
			require.NoError(t, err)

			sbomRef, err := name.ParseReference(
				fmt.Sprintf(
					"%s:%s.sbom",
					repository,
					strings.Replace(digest.String(), ":", "-", 1),
				),
				name.Insecure,
			)
			require.NoError(t, err)

			sbom, err := remote.Image(sbomRef)
			if table.SBOM == "none" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)

				layers, err := sbom.Layers()
				require.NoError(t, err)
				require.NotEmpty(t, layers)

				mediaType, err := layers[0].MediaType()
				require.NoError(t, err)

				switch table.SBOM {
				case "spdx", "":
					require.Equal(t, "text/spdx+json", string(mediaType))

					rc, err := layers[0].Uncompressed()
					require.NoError(t, err)
					defer rc.Close()
					var doc struct {
						CreationInfo struct {
							Creators []string `json:"creators"`
						} `json:"creationInfo"` //nolint:tagliatelle // SPDX field name
					}
					require.NoError(t, json.NewDecoder(rc).Decode(&doc))
					require.Contains(t, doc.CreationInfo.Creators, "Tool: ko "+koVersion())
				default:
					require.Fail(t, "unknown SBOM type", table.SBOM)
				}
			}

			mf, err := image.Manifest()
			require.NoError(t, err)

			expectedAnnotations := table.ExpectedAnnotations
			if table.BaseImage == "" {
				expectedAnnotations = mergeMaps(
					expectedAnnotations,
					chainguardStaticLabels,
				)
			}
			compareMaps(t, expectedAnnotations, mf.Annotations)

			configFile, err := image.ConfigFile()
			require.NoError(t, err)
			require.GreaterOrEqual(t, len(configFile.History), 3)

			compareMaps(t, table.ExpectedLabels, configFile.Config.Labels)
			require.Equal(t, table.User, configFile.Config.User)

			var creationTime time.Time
			if table.CreationTime != "" {
				ct, err := strconv.ParseInt(table.CreationTime, 10, 64)
				require.NoError(t, err)
				creationTime = time.Unix(ct, 0).UTC()

				require.Equal(t, creationTime, configFile.Created.UTC())
			}
			require.Equal(t, creationTime, configFile.History[len(configFile.History)-1].Created.UTC())

			var koDataCreationTime time.Time
			if table.KoDataCreationTime != "" {
				kdct, err := strconv.ParseInt(table.KoDataCreationTime, 10, 64)
				require.NoError(t, err)
				koDataCreationTime = time.Unix(kdct, 0).UTC()
			}
			require.Equal(t, koDataCreationTime, configFile.History[len(configFile.History)-2].Created.UTC())

			var expectedXattr string
			if len(table.LinuxCapabilities) > 0 {
				fc, err := caps.NewFileCaps(table.LinuxCapabilities...)
				require.NoError(t, err)
				b, err := fc.ToXattrBytes()
				require.NoError(t, err)
				expectedXattr = string(b)
			}
			require.Equal(t, expectedXattr, binaryXattr(t, image, "security.capability"))
		})
	}
}

func binaryXattr(tb testing.TB, image v1.Image, key string) string {
	tb.Helper()
	rc := mutate.Extract(image)
	defer rc.Close()
	tr := tar.NewReader(rc)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(tb, err)
		if strings.HasPrefix(strings.TrimPrefix(hdr.Name, "/"), "ko-app/") && hdr.Typeflag == tar.TypeReg {
			return hdr.PAXRecords["SCHILY.xattr."+key]
		}
	}
	require.Fail(tb, "binary not found in image")
	return ""
}

func TestPublishPipeSecondaryRepositories(t *testing.T) {
	testlib.SkipIfWindows(t, "ko doesn't work in windows")
	testlib.CheckDocker(t)
	testlib.StartRegistry(t, "ko_registry5", registry5Port)
	testlib.StartRegistry(t, "ko_registry6", registry6Port)

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "test",
		Builds: []config.Build{
			{
				ID:  "foo",
				Env: []string{"GOCACHE=" + gocacheOnce()},
			},
		},
		Kos: []config.Ko{
			{
				ID:         "default",
				Build:      "foo",
				WorkingDir: "./testdata/app/",
				Repositories: []string{
					registry5 + "primary",
					registry6 + "secondary",
				},
				Tags: []string{"latest", "{{.Version}}"},
				SBOM: "none",
				Bare: true,
			},
		},
	}, testctx.WithVersion("1.2.0"))

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Publish(ctx))

	manifests := ctx.Artifacts.Filter(artifact.ByType(artifact.DockerManifest)).List()
	require.NotEmpty(t, manifests)
	digest := manifests[0].Extra[artifact.ExtraDigest]
	require.NotEmpty(t, digest)

	var secondary []string
	for _, m := range manifests {
		require.Equal(t, digest, m.Extra[artifact.ExtraDigest])
		if !strings.HasPrefix(m.Name, registry6) {
			continue
		}
		secondary = append(secondary, m.Name)
		ref, err := name.ParseReference(m.Name, name.Insecure)
		require.NoError(t, err)
		desc, err := remote.Head(ref)
		require.NoError(t, err)
		require.Equal(t, digest, desc.Digest.String())
	}
	require.ElementsMatch(t, []string{
		registry6 + "secondary:latest",
		registry6 + "secondary:1.2.0",
	}, secondary)
}

func TestPublishPipeArtifactsForAllTags(t *testing.T) {
	testlib.SkipIfWindows(t, "ko doesn't work in windows")
	testlib.CheckDocker(t)
	testlib.StartRegistry(t, "ko_registry4", registry4Port)

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "test",
		Builds: []config.Build{
			{
				ID:  "foo",
				Env: []string{"GOCACHE=" + gocacheOnce()},
			},
		},
		Kos: []config.Ko{
			{
				ID:           "default",
				Build:        "foo",
				WorkingDir:   "./testdata/app/",
				Repositories: []string{registry4 + "tags"},
				Tags:         []string{"latest", "{{.Version}}"},
				SBOM:         "none",
				Bare:         true,
			},
		},
	}, testctx.WithVersion("1.2.0"))

	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Publish(ctx))

	manifests := ctx.Artifacts.Filter(artifact.ByType(artifact.DockerManifest)).List()
	names := make([]string, 0, len(manifests))
	for _, m := range manifests {
		names = append(names, m.Name)
		require.Equal(t, m.Name, m.Path)
		require.Equal(t, "default", m.Extra[artifact.ExtraID])
		require.NotEmpty(t, m.Extra[artifact.ExtraDigest])
		require.Equal(t, manifests[0].Extra[artifact.ExtraDigest], m.Extra[artifact.ExtraDigest])
	}
	require.ElementsMatch(t, []string{
		registry4 + "tags:latest",
		registry4 + "tags:1.2.0",
	}, names)
}

func TestSnapshot(t *testing.T) {
	testlib.SkipIfWindows(t, "ko doesn't work in windows")
	testlib.CheckDocker(t)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "test",
		Builds: []config.Build{
			{
				ID:      "foo",
				Ldflags: []string{"-s", "-w"},
				Flags:   []string{"-tags", "netgo"},
				Env:     []string{"GOCACHE=" + gocacheOnce()},
			},
		},
		Kos: []config.Ko{
			{
				ID:         "default",
				Build:      "foo",
				Repository: "testimage",
				WorkingDir: "./testdata/app/",
				Tags:       []string{"latest"},
			},
		},
	}, testctx.WithVersion("1.2.0"), testctx.Snapshot)

	readSummary := testlib.CaptureSummary(t)
	require.NoError(t, Pipe{}.Default(ctx))
	require.NoError(t, Pipe{}.Run(ctx))
	require.Empty(t, readSummary(), "snapshots only load images locally, nothing is pushed")

	manifests := ctx.Artifacts.Filter(artifact.ByType(artifact.DockerManifest)).List()
	require.Len(t, manifests, 1)
	require.NotEmpty(t, manifests[0].Name)
	require.Equal(t, manifests[0].Name, manifests[0].Path)
	require.NotEmpty(t, manifests[0].Extra[artifact.ExtraDigest])
	require.Equal(t, "default", manifests[0].Extra[artifact.ExtraID])

	t.Run("empty tags", func(t *testing.T) {
		// snapshots load the image tagged with its digest, so it does not
		// need any other tag.
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			ProjectName: "test",
			Builds: []config.Build{
				{
					ID:  "foo",
					Env: []string{"GOCACHE=" + gocacheOnce()},
				},
			},
			Kos: []config.Ko{
				{
					ID:         "default",
					Build:      "foo",
					Repository: "testimage",
					WorkingDir: "./testdata/app/",
					Tags:       []string{"{{ if not .IsSnapshot }}{{ .Version }}{{ end }}"},
					SBOM:       "none",
				},
			},
		}, testctx.WithVersion("1.2.0"), testctx.Snapshot)

		require.NoError(t, Pipe{}.Default(ctx))
		require.NoError(t, Pipe{}.Run(ctx))

		manifests := ctx.Artifacts.Filter(artifact.ByType(artifact.DockerManifest)).List()
		require.Len(t, manifests, 1)
		require.NotEmpty(t, manifests[0].Name)
		require.NotEmpty(t, manifests[0].Extra[artifact.ExtraDigest])
	})
}

func TestDisable(t *testing.T) {
	testlib.SkipIfWindows(t, "ko doesn't work in windows")
	testlib.CheckDocker(t)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "test",
		Builds: []config.Build{
			{
				ID:      "foo",
				Ldflags: []string{"-s", "-w"},
				Flags:   []string{"-tags", "netgo"},
				Env:     []string{"GOCACHE=" + gocacheOnce()},
			},
		},
		Kos: []config.Ko{
			{
				ID:         "disabled",
				Build:      "foo",
				Disable:    "{{ not (isEnvSet \"FOO\")}}",
				Repository: "NOPE",
			},
			{
				ID:         "default",
				Build:      "foo",
				Repository: "testimage",
				WorkingDir: "./testdata/app/",
				Tags:       []string{"latest"},
			},
		},
	}, testctx.WithVersion("1.2.0"), testctx.Snapshot)

	require.NoError(t, Pipe{}.Default(ctx))
	err := Pipe{}.Run(ctx)
	require.Error(t, err)
	require.True(t, pipe.IsSkip(err))

	manifests := ctx.Artifacts.Filter(artifact.ByType(artifact.DockerManifest)).List()
	require.Len(t, manifests, 1)
	require.NotEmpty(t, manifests[0].Name)
	require.Equal(t, manifests[0].Name, manifests[0].Path)
	require.NotEmpty(t, manifests[0].Extra[artifact.ExtraDigest])
	require.Equal(t, "default", manifests[0].Extra[artifact.ExtraID])
}

func TestDisableInvalidTemplate(t *testing.T) {
	testlib.SkipIfWindows(t, "ko doesn't work in windows")
	testlib.CheckDocker(t)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "test",
		Builds:      []config.Build{{ID: "foo"}},
		Kos: []config.Ko{
			{
				ID:         "disabled",
				Build:      "foo",
				Disable:    "{{ .nope }}",
				Repository: "NOPE",
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	testlib.RequireTemplateError(t, Pipe{}.Publish(ctx))
}

func TestKoValidateMainPathIssue4382(t *testing.T) {
	// testing the validation of the main path directly to cover many cases
	require.NoError(t, validateMainPath(""))
	require.NoError(t, validateMainPath("."))
	require.NoError(t, validateMainPath("./..."))
	require.NoError(t, validateMainPath("./app"))
	require.NoError(t, validateMainPath("../../../..."))
	require.NoError(t, validateMainPath("../../app/"))
	require.NoError(t, validateMainPath("./testdata/app/main"))
	require.NoError(t, validateMainPath("./testdata/app/folder.with.dots"))
	require.NoError(t, validateMainPath(".."))
	require.NoError(t, validateMainPath("../app"))

	require.ErrorIs(t, validateMainPath("app/"), errInvalidMainPath)
	require.ErrorIs(t, validateMainPath("/src/"), errInvalidMainPath)
	require.ErrorIs(t, validateMainPath("/src/app"), errInvalidMainPath)
	require.ErrorIs(t, validateMainPath("..."), errInvalidMainPath)
	require.ErrorIs(t, validateMainPath(".app"), errInvalidMainPath)
	require.ErrorIs(t, validateMainPath("..app"), errInvalidMainPath)
	require.ErrorIs(t, validateMainPath("./testdata/app/main.go"), errInvalidMainGoPath)

	// testing with real context
	ctxOk := testctx.WrapWithCfg(t.Context(), config.Project{
		Builds: []config.Build{
			{
				ID:   "foo",
				Main: "./...",
			},
		},
		Kos: []config.Ko{
			{
				ID:         "default",
				Build:      "foo",
				Repository: "fakerepo.invalid",
			},
		},
	})

	require.NoError(t, Pipe{}.Default(ctxOk))

	ctxWithInvalidMainPath := testctx.WrapWithCfg(t.Context(), config.Project{
		Builds: []config.Build{
			{
				ID:   "foo",
				Main: "/some/non/relative/path",
			},
		},
		Kos: []config.Ko{
			{
				ID:         "default",
				Build:      "foo",
				Repository: "fakerepo.invalid",
			},
		},
	})

	require.ErrorIs(t, Pipe{}.Default(ctxWithInvalidMainPath), errInvalidMainPath)
}

func TestPublishLocalBaseImage(t *testing.T) {
	testlib.SkipIfWindows(t, "ko doesn't work in windows")
	testlib.CheckDocker(t)
	cmd := exec.Command("docker", "build", "-t", "local-base:latest", "-f", "./testdata/Dockerfile", ".")
	output, err := cmd.CombinedOutput()
	t.Cleanup(func() {
		_ = exec.Command("docker", "rmi", "local-base:latest").Run()
	})
	require.NoError(t, err, string(output))

	makeCtx := func() *context.Context {
		return testctx.WrapWithCfg(t.Context(), config.Project{
			Builds: []config.Build{
				{
					ID:   "foo",
					Main: "./...",
				},
			},
			Kos: []config.Ko{
				{
					ID:           "default",
					Build:        "foo",
					WorkingDir:   "./testdata/app/",
					Repositories: []string{"local-base-test"},
					Tags:         []string{"latest", "{{.Tag}}"},
					BaseImage:    "local-base:latest",
					SBOM:         "none",
					Platforms:    []string{fmt.Sprintf("linux/%s", runtime.GOARCH)},
				},
			},
		}, testctx.WithCurrentTag("v1.0.0"))
	}

	t.Run("use local base image", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Snapshot = true
		require.NoError(t, doBuild(ctx, ctx.Config.Kos[0]))
	})
}

func TestGetBaseImageRemoteTakesPriority(t *testing.T) {
	testlib.SkipIfWindows(t, "ko doesn't work in windows")
	testlib.CheckDocker(t)
	testlib.StartRegistry(t, "ko_registry3", registry3Port)

	image := registry3 + "ko-base:latest"
	ref, err := name.ParseReference(image)
	require.NoError(t, err)

	remoteImage, err := random.Image(1024, 1)
	require.NoError(t, err)
	require.NoError(t, remote.Write(ref, remoteImage))
	remoteDigest, err := remoteImage.Digest()
	require.NoError(t, err)

	// a different image, with the same name, in the local daemon.
	cmd := exec.Command("docker", "build", "-t", image, "-f", "./testdata/Dockerfile", ".")
	output, err := cmd.CombinedOutput()
	t.Cleanup(func() {
		_ = exec.Command("docker", "rmi", image).Run()
		baseImages.Delete(image)
	})
	require.NoError(t, err, string(output))

	_, result, err := getBaseImage(image)
	require.NoError(t, err)
	img, ok := result.(v1.Image)
	require.True(t, ok)
	digest, err := img.Digest()
	require.NoError(t, err)
	require.Equal(t, remoteDigest, digest)
}

func TestGetBaseImageDoesNotCacheErrors(t *testing.T) {
	image := "localhost:1/nope:latest"
	_, _, err := getBaseImage(image)
	require.Error(t, err)
	_, found := baseImages.Load(image)
	require.False(t, found)
}

func TestPublishPipeError(t *testing.T) {
	makeCtx := func() *context.Context {
		return testctx.WrapWithCfg(t.Context(), config.Project{
			Builds: []config.Build{
				{
					ID:   "foo",
					Main: "./...",
				},
			},
			Kos: []config.Ko{
				{
					ID:         "default",
					Build:      "foo",
					WorkingDir: "./testdata/app/",
					Repository: "fakerepo.invalid:8080/",
					Tags:       []string{"latest", "{{.Tag}}"},
				},
			},
		}, testctx.WithCurrentTag("v1.0.0"))
	}

	t.Run("invalid base image", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Kos[0].BaseImage = "not a valid image hopefully"
		require.NoError(t, Pipe{}.Default(ctx))
		require.EqualError(t, Pipe{}.Publish(ctx), `build: fetching base image: could not parse reference: not a valid image hopefully`)
	})

	t.Run("invalid label tmpl", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Kos[0].Labels = map[string]string{"nope": "{{.Nope}}"}
		require.NoError(t, Pipe{}.Default(ctx))
		testlib.RequireTemplateError(t, Pipe{}.Publish(ctx))
	})

	t.Run("invalid sbom", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Kos[0].SBOM = "nope"
		require.NoError(t, Pipe{}.Default(ctx))
		require.EqualError(t, Pipe{}.Publish(ctx), `makeBuilder: unknown sbom type: "nope"`)
	})

	t.Run("invalid build", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Kos[0].WorkingDir = t.TempDir()
		require.NoError(t, Pipe{}.Default(ctx))
		require.EqualError(
			t, Pipe{}.Publish(ctx),
			"build: build: go build: exit status 1: pattern ./...: directory prefix . does not contain main module or its selected dependencies\n",
		)
	})

	t.Run("invalid tags tmpl", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Kos[0].Tags = []string{"{{.Nope}}"}
		require.NoError(t, Pipe{}.Default(ctx))
		testlib.RequireTemplateError(t, Pipe{}.Publish(ctx))
	})

	t.Run("empty tags", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Kos[0].Tags = []string{"{{ .Env.EXTRA_TAG }}"}
		ctx.Env["EXTRA_TAG"] = ""
		require.NoError(t, Pipe{}.Default(ctx))
		require.ErrorIs(t, Pipe{}.Publish(ctx), errNoTags)
	})

	t.Run("invalid platforms tmpl", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Kos[0].Platforms = []string{"{{.Nope}}"}
		require.NoError(t, Pipe{}.Default(ctx))
		testlib.RequireTemplateError(t, Pipe{}.Publish(ctx))
	})

	t.Run("invalid creation time", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Kos[0].CreationTime = "nope"
		require.NoError(t, Pipe{}.Default(ctx))
		err := Pipe{}.Publish(ctx)
		require.ErrorContains(t, err, `strconv.ParseInt: parsing "nope": invalid syntax`)
	})

	t.Run("invalid creation time tmpl", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Kos[0].CreationTime = "{{.Nope}}"
		require.NoError(t, Pipe{}.Default(ctx))
		testlib.RequireTemplateError(t, Pipe{}.Publish(ctx))
	})

	t.Run("invalid kodata creation time", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Kos[0].KoDataCreationTime = "nope"
		require.NoError(t, Pipe{}.Default(ctx))
		err := Pipe{}.Publish(ctx)
		require.ErrorContains(t, err, `strconv.ParseInt: parsing "nope": invalid syntax`)
	})

	t.Run("invalid kodata creation time tmpl", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Kos[0].KoDataCreationTime = "{{.Nope}}"
		require.NoError(t, Pipe{}.Default(ctx))
		testlib.RequireTemplateError(t, Pipe{}.Publish(ctx))
	})

	t.Run("invalid env tmpl", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Builds[0].Env = []string{"{{.Nope}}"}
		require.NoError(t, Pipe{}.Default(ctx))
		testlib.RequireTemplateError(t, Pipe{}.Publish(ctx))
	})

	t.Run("invalid ldflags tmpl", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Builds[0].Ldflags = []string{"{{.Nope}}"}
		require.NoError(t, Pipe{}.Default(ctx))
		testlib.RequireTemplateError(t, Pipe{}.Publish(ctx))
	})

	t.Run("invalid local_domain tmpl", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Kos[0].LocalDomain = "{{.Nope}}"
		require.NoError(t, Pipe{}.Default(ctx))
		testlib.RequireTemplateError(t, Pipe{}.Publish(ctx))
	})

	t.Run("invalid base_image tmpl", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Kos[0].BaseImage = "{{.Nope}}"
		require.NoError(t, Pipe{}.Default(ctx))
		testlib.RequireTemplateError(t, Pipe{}.Publish(ctx))
	})

	t.Run("invalid repositories tmpl", func(t *testing.T) {
		ctx := makeCtx()
		ctx.Config.Kos[0].Repositories = []string{"{{.Nope}}"}
		require.NoError(t, Pipe{}.Default(ctx))
		testlib.RequireTemplateError(t, Pipe{}.Publish(ctx))
	})

	t.Run("publish fail", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "publishing disabled by test", http.StatusForbidden)
		}))
		t.Cleanup(srv.Close)
		ctx := makeCtx()
		ctx.Config.Kos[0].Repository = strings.TrimPrefix(srv.URL, "http://")
		require.NoError(t, Pipe{}.Default(ctx))
		err := Pipe{}.Publish(ctx)
		require.ErrorContains(t, err, "403 Forbidden")
	})
}

func TestRemoveEmpty(t *testing.T) {
	require.Equal(t, []string{"a", " b"}, removeEmpty([]string{"", "a", " ", "\n", " b"}))
	require.Empty(t, removeEmpty(nil))
}

func TestBuildBuildOptionsLocalDomain(t *testing.T) {
	build := func(tb testing.TB, ctx *context.Context, localDomain string) (*buildOptions, error) {
		tb.Helper()
		return buildBuildOptions(ctx, config.Ko{
			ID:           "default",
			WorkingDir:   "./testdata/app/",
			Repositories: []string{"localhost:5000/goreleasertest/testapp"},
			Platforms:    []string{"linux/amd64"},
			LocalDomain:  localDomain,
		})
	}

	t.Run("default local domain", func(t *testing.T) {
		opts, err := build(t, testctx.Wrap(t.Context()), "")
		require.NoError(t, err)
		require.Equal(t, "goreleaser.ko.local", opts.localDomain)
	})

	t.Run("custom local domain", func(t *testing.T) {
		opts, err := build(t, testctx.Wrap(t.Context()), "custom.domain")
		require.NoError(t, err)
		require.Equal(t, "custom.domain", opts.localDomain)
	})

	t.Run("templated local domain", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Env: []string{"REGISTRY=kind.local"},
		})
		opts, err := build(t, ctx, `{{ envOrDefault "REGISTRY" "goreleaser.ko.local" }}`)
		require.NoError(t, err)
		require.Equal(t, "kind.local", opts.localDomain)
	})

	t.Run("invalid template local domain", func(t *testing.T) {
		_, err := build(t, testctx.Wrap(t.Context()), "{{.Nope}}")
		testlib.RequireTemplateError(t, err)
	})
}

func mergeMaps(ms ...map[string]string) map[string]string {
	result := map[string]string{}
	for _, m := range ms {
		if m != nil {
			maps.Copy(result, m)
		}
	}
	return result
}

func compareMaps(t *testing.T, expected, actual map[string]string) {
	t.Helper()
	require.Len(t, actual, len(expected), "expected: %v", expected)
	for k, v := range expected {
		got, ok := actual[k]
		require.True(t, ok, "missing key: %s", k)
		require.Regexp(t, v, got, "key: %s", k)
	}
}

var gocacheOnce = sync.OnceValue(func() string {
	out, err := exec.CommandContext(stdctx.Background(), "go", "env", "GOCACHE").CombinedOutput()
	if err == nil {
		return strings.TrimSpace(string(out))
	}
	return ""
})

func TestKoVersion(t *testing.T) {
	require.Regexp(t, `^v\d+\.\d+\.\d+`, koVersion())
}
