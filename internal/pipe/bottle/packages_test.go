package bottle

import (
	stdctx "context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/client"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/stretchr/testify/require"
)

func packagesConfig(repo string) config.HomebrewBottle {
	cfg := baseConfig()
	cfg.Bottles.GitHubPackages = repo
	return cfg
}

// runPackages builds the bottles and the formula, as the pipeline does, and
// returns the config the publisher gets.
func runPackages(t *testing.T, ctx *context.Context) (config.HomebrewBottle, string) {
	t.Helper()
	require.NoError(t, Archive{}.Run(ctx))
	require.NoError(t, doRun(ctx, ctx.Config.HomebrewBottles[0], client.NewMock()))
	formulas := ctx.Artifacts.Filter(artifact.ByType(artifact.HomebrewBottleFormula)).List()
	require.Len(t, formulas, 1)
	content, err := os.ReadFile(formulas[0].Path)
	require.NoError(t, err)
	return artifact.MustExtra[config.HomebrewBottle](*formulas[0], extraConfig), string(content)
}

// TestPushBottles pushes to a registry and reads the index back the way
// Homebrew does: by version tag, then by the bottle's ref name and digest.
func TestPushBottles(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	srv := httptest.NewServer(registry.New())
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")

	extra := filepath.Join(t.TempDir(), "foo.1")
	require.NoError(t, os.WriteFile(extra, []byte("manpage"), 0o644))
	cfg := packagesConfig("Blairham/homebrew-tap")
	cfg.Bottles.Files = []config.HomebrewBottleFile{{Src: extra, Dst: "share/man/man1/foo.1"}}
	ctx := setup(t, cfg, true)
	ctx.Git.CommitDate = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	ctx.Git.FullCommit = "abc123"
	ctx.Config.GitHubURLs.Download = "https://github.com"
	ctx.Config.Release.GitHub = config.Repo{Owner: "blairham", Name: "foo"}

	cfg, formula := runPackages(t, ctx)
	require.Contains(t, formula, `root_url "https://ghcr.io/v2/blairham/tap"`)
	require.Contains(t, formula, "/foo-1.2.3.tar.gz", "the source still comes from the release")
	rebuild, err := pushBottles(ctx, cfg, host)
	require.NoError(t, err)
	require.Zero(t, rebuild)

	ref, err := name.ParseReference(host + "/blairham/tap/foo:1.2.3")
	require.NoError(t, err)
	index, err := remote.Index(ref)
	require.NoError(t, err)
	mt, err := index.MediaType()
	require.NoError(t, err)
	require.Equal(t, types.OCIImageIndex, mt)
	manifest, err := index.IndexManifest()
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"com.github.package.type":              "homebrew_bottle",
		"org.opencontainers.image.created":     "2026-01-02T03:04:05Z",
		"org.opencontainers.image.description": `Run "foo" fast`,
		"org.opencontainers.image.licenses":    "MIT",
		"org.opencontainers.image.ref.name":    "1.2.3",
		"org.opencontainers.image.revision":    "abc123",
		"org.opencontainers.image.source":      "https://github.com/blairham/foo",
		"org.opencontainers.image.title":       "blairham/tap/foo",
		"org.opencontainers.image.url":         "https://example.com",
		"org.opencontainers.image.vendor":      "blairham",
		"org.opencontainers.image.version":     "1.2.3",
	}, manifest.Annotations)

	want := map[string]struct {
		platform v1.Platform
		tab      string
	}{
		"arm64_monterey": {
			v1.Platform{OS: "darwin", Architecture: "arm64", OSVersion: "macOS 12"},
			`{"homebrew_version":"7.0.21","changed_files":[],"source_modified_time":1767323045,"runtime_dependencies":[],"arch":"arm64","built_on":{"os":"Macintosh","os_version":"macOS 12"}}`,
		},
		"monterey": {
			v1.Platform{OS: "darwin", Architecture: "amd64", OSVersion: "macOS 12"},
			`{"homebrew_version":"7.0.21","changed_files":[],"source_modified_time":1767323045,"runtime_dependencies":[],"arch":"x86_64","built_on":{"os":"Macintosh","os_version":"macOS 12"}}`,
		},
		"arm64_linux": {
			v1.Platform{OS: "linux", Architecture: "arm64"},
			`{"homebrew_version":"7.0.21","changed_files":[],"source_modified_time":1767323045,"runtime_dependencies":[],"arch":"arm64","built_on":{"os":"Linux"}}`,
		},
		"x86_64_linux": {
			v1.Platform{OS: "linux", Architecture: "amd64"},
			`{"homebrew_version":"7.0.21","changed_files":[],"source_modified_time":1767323045,"runtime_dependencies":[],"arch":"x86_64","built_on":{"os":"Linux"}}`,
		},
	}
	bottles := bottlesOf(ctx, cfg)
	require.Len(t, manifest.Manifests, len(want))
	require.Len(t, bottles, len(want))
	for i, b := range bottles {
		tag := artifact.MustExtra[string](*b, extraTag)
		t.Run(tag, func(t *testing.T) {
			sum, err := b.Checksum("sha256")
			require.NoError(t, err)
			require.Contains(t, formula, sum)
			content, err := os.ReadFile(b.Path)
			require.NoError(t, err)

			desc := manifest.Manifests[i]
			require.Equal(t, types.OCIManifestSchema1, desc.MediaType)
			require.Equal(t, want[tag].platform, *desc.Platform)
			require.JSONEq(t, want[tag].tab, desc.Annotations["sh.brew.tab"])
			tab := desc.Annotations["sh.brew.tab"]
			require.Equal(t, map[string]string{
				"org.opencontainers.image.ref.name": "1.2.3." + tag,
				"sh.brew.bottle.digest":             sum,
				"sh.brew.bottle.size":               strconv.Itoa(len(content)),
				"sh.brew.bottle.installed_size":     strconv.Itoa(installedSize(t, b.Path)),
				"sh.brew.license":                   "MIT",
				"sh.brew.path_exec_files":           "bin/foo",
				"sh.brew.tab":                       tab,
			}, desc.Annotations)

			// Homebrew downloads the bottle as a blob named by its sha256.
			blob, err := name.NewDigest(host + "/blairham/tap/foo@sha256:" + sum)
			require.NoError(t, err)
			layer, err := remote.Layer(blob)
			require.NoError(t, err)
			rc, err := layer.Compressed()
			require.NoError(t, err)
			defer rc.Close()
			got, err := io.ReadAll(rc)
			require.NoError(t, err)
			require.Equal(t, content, got)

			img, err := index.Image(desc.Digest)
			require.NoError(t, err)
			m, err := img.Manifest()
			require.NoError(t, err)
			require.Equal(t, types.OCIConfigJSON, m.Config.MediaType)
			require.Len(t, m.Layers, 1)
			require.Equal(t, types.OCILayer, m.Layers[0].MediaType)
			require.Equal(t, b.Name, m.Layers[0].Annotations["org.opencontainers.image.title"])
			require.Equal(t, "blairham/tap/foo 1.2.3."+tag, m.Annotations["org.opencontainers.image.title"])
			require.Equal(t, sum, m.Annotations["sh.brew.bottle.digest"])
			require.Equal(t, "homebrew_bottle", m.Annotations["com.github.package.type"])
		})
	}
}

func installedSize(t *testing.T, bottle string) int {
	t.Helper()
	var size int
	for _, content := range untar(t, bottle) {
		size += len(content)
	}
	return size
}

// TestBottleTabRuntimeDependencies leaves the receipt's runtime dependencies
// unknown when the formula has some, rather than claiming there are none.
func TestBottleTabRuntimeDependencies(t *testing.T) {
	for name, tt := range map[string]struct {
		dep  config.HomebrewDependency
		want any
	}{
		"build":   {config.HomebrewDependency{Name: "cmake", Type: "build"}, []any{}},
		"runtime": {config.HomebrewDependency{Name: "git"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := packagesConfig("blairham/tap")
			cfg.Dependencies = []config.HomebrewDependency{tt.dep}
			ctx := setup(t, cfg, true)
			cfg, _ = runPackages(t, ctx)
			index, err := bottleIndex(ctx, cfg, 0)
			require.NoError(t, err)
			manifest, err := index.IndexManifest()
			require.NoError(t, err)
			var tab map[string]any
			require.NoError(t, json.Unmarshal([]byte(manifest.Manifests[0].Annotations["sh.brew.tab"]), &tab))
			require.Contains(t, tab, "runtime_dependencies")
			require.Equal(t, tt.want, tab["runtime_dependencies"])
		})
	}
}

func TestPackagesRepo(t *testing.T) {
	for name, tt := range map[string]struct {
		repo, version, want, wantErr string
	}{
		"unset":           {},
		"tap":             {repo: "user/homebrew-tap", want: "user/tap"},
		"no prefix":       {repo: "user/bottles", want: "user/bottles"},
		"lowercased":      {repo: "User/Homebrew-Tap", want: "user/tap"},
		"template":        {repo: "{{ .ProjectName }}/tap", want: "foo/tap"},
		"bad template":    {repo: "{{ .Nope }}/tap", wantErr: "Nope"},
		"with registry":   {repo: "ghcr.io/user/tap", wantErr: "must be owner/repository"},
		"no owner":        {repo: "tap", wantErr: "must be owner/repository"},
		"build metadata":  {repo: "user/tap", version: "1.2.3+4", wantErr: "not a valid image tag"},
		"unset, metadata": {version: "1.2.3+4"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := setup(t, packagesConfig(tt.repo), true)
			if tt.version != "" {
				ctx.Version = tt.version
			}
			got, err := packagesRepo(ctx, ctx.Config.HomebrewBottles[0])
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestPackagesImage(t *testing.T) {
	require.Equal(t, "foo", packagesImage("foo"))
	require.Equal(t, "foo/1.2", packagesImage("foo@1.2"))
	require.Equal(t, "fooxx", packagesImage("foo++"))
}

func TestPlatformOfUnknownMacOS(t *testing.T) {
	require.Equal(t, v1.Platform{OS: "darwin", Architecture: "arm64"}, platformOf("arm64_someday"))
}

// TestPublishStopsWhenPushFails keeps the formula out of the tap when its
// bottles did not make it to the registry. The canceled context fails the
// push before it reaches the network.
func TestPublishStopsWhenPushFails(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	ctx := setup(t, packagesConfig("blairham/tap"), true)
	runPackages(t, ctx)
	canceled, cancel := stdctx.WithCancel(ctx.Context)
	cancel()
	ctx.Context = canceled
	cli := client.NewMock()
	formula := ctx.Artifacts.Filter(artifact.ByType(artifact.HomebrewBottleFormula)).List()[0]
	require.ErrorContains(t, doPublish(ctx, formula, cli), "could not push bottles to GitHub Packages")
	require.False(t, cli.CreatedFile)
}

// TestPublishSkipsPush does not push bottles for a formula that is not
// published.
func TestPublishSkipsPush(t *testing.T) {
	cfg := packagesConfig("blairham/tap")
	cfg.SkipUpload = "true"
	ctx := setup(t, cfg, true)
	runPackages(t, ctx)
	canceled, cancel := stdctx.WithCancel(ctx.Context)
	cancel()
	ctx.Context = canceled
	formula := ctx.Artifacts.Filter(artifact.ByType(artifact.HomebrewBottleFormula)).List()[0]
	require.ErrorContains(t, doPublish(ctx, formula, client.NewMock()), "skip_upload is set")
}

// ghcrLike serves a registry that refuses, as GitHub Packages did, a
// manifest pushed while another one is still creating the repository, and
// optionally refuses the first denyFirst manifest pushes outright.
type ghcrLike struct {
	next      http.Handler
	denyFirst int

	mu       sync.Mutex
	created  map[string]bool
	creating map[string]bool
	puts     int
}

func newGHCRLike(denyFirst int) *ghcrLike {
	return &ghcrLike{next: registry.New(), denyFirst: denyFirst, created: map[string]bool{}, creating: map[string]bool{}}
}

func (g *ghcrLike) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	repo, _, isManifest := strings.Cut(r.URL.Path, "/manifests/")
	if r.Method != http.MethodPut || !isManifest {
		g.next.ServeHTTP(w, r)
		return
	}
	g.mu.Lock()
	g.puts++
	deny := g.puts <= g.denyFirst || (!g.created[repo] && g.creating[repo])
	first := !deny && !g.created[repo]
	if first {
		g.creating[repo] = true
	}
	g.mu.Unlock()
	if deny {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"errors":[{"code":"DENIED","message":"requested access to the resource is denied"}]}`)
		return
	}
	if first {
		time.Sleep(200 * time.Millisecond) // creating the package takes a while
	}
	g.next.ServeHTTP(w, r)
	if first {
		g.mu.Lock()
		g.created[repo], g.creating[repo] = true, false
		g.mu.Unlock()
	}
}

func pushToGHCRLike(t *testing.T, g *ghcrLike) (string, *context.Context, error) {
	t.Helper()
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	packagesRetryWait = time.Millisecond
	t.Cleanup(func() { packagesRetryWait = 5 * time.Second })
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	ctx := setup(t, packagesConfig("blairham/tap"), true)
	cfg, _ := runPackages(t, ctx)
	_, err := pushBottles(ctx, cfg, host)
	return host, ctx, err
}

// TestPushBottlesNewPackage pushes to a repository that does not exist yet,
// which GitHub Packages refused when several images went up at once.
func TestPushBottlesNewPackage(t *testing.T) {
	host, _, err := pushToGHCRLike(t, newGHCRLike(0))
	require.NoError(t, err)
	ref, err := name.ParseReference(host + "/blairham/tap/foo:1.2.3")
	require.NoError(t, err)
	index, err := remote.Index(ref)
	require.NoError(t, err)
	manifest, err := index.IndexManifest()
	require.NoError(t, err)
	require.Len(t, manifest.Manifests, 4)
	for _, m := range manifest.Manifests {
		_, err := index.Image(m.Digest)
		require.NoError(t, err)
	}
}

// TestPushBottlesRetriesDenied retries a push the registry refuses while a
// new package settles.
func TestPushBottlesRetriesDenied(t *testing.T) {
	_, _, err := pushToGHCRLike(t, newGHCRLike(2))
	require.NoError(t, err)
}

// TestPushBottlesGivesUp stops retrying a registry that keeps refusing.
func TestPushBottlesGivesUp(t *testing.T) {
	g := newGHCRLike(1000)
	_, _, err := pushToGHCRLike(t, g)
	require.ErrorContains(t, err, "DENIED")
	require.Equal(t, 4, g.puts)
}

// TestPackagesIgnoresReleaseURL writes a formula for bottles on GitHub
// Packages whatever URLs the release would give their files: only a formula
// that pours from the release needs them under one root.
func TestPackagesIgnoresReleaseURL(t *testing.T) {
	for name, repo := range map[string]string{"github packages": "blairham/tap", "release": ""} {
		t.Run(name, func(t *testing.T) {
			cfg := baseConfig()
			cfg.Bottles.GitHubPackages = repo
			cfg.URLTemplate = "https://cdn.example.com/{{ .ArtifactName }}/{{ .ArtifactName }}"
			ctx := setup(t, cfg, true)
			require.NoError(t, Archive{}.Run(ctx))
			out, err := buildFormula(ctx, ctx.Config.HomebrewBottles[0], client.NewMock())
			if repo == "" {
				require.ErrorContains(t, err, "bottles resolve to different root URLs")
				return
			}
			require.NoError(t, err)
			require.Contains(t, out, `root_url "https://ghcr.io/v2/blairham/tap"`)
			require.Contains(t, out, `url "https://cdn.example.com/`)
		})
	}
}

var (
	formulaBottleRe  = regexp.MustCompile(`(\w+): +"([0-9a-f]{64})"`)
	formulaRebuildRe = regexp.MustCompile(`\n    rebuild (\d+)\n`)
)

// pourable checks that every bottle formula names can be fetched from host
// the way Homebrew fetches it: the index at the version and rebuild tag, the
// entry with the bottle's ref name and checksum, then the blob by checksum.
func pourable(t *testing.T, host, formula string) {
	t.Helper()
	rebuild := 0
	if m := formulaRebuildRe.FindStringSubmatch(formula); m != nil {
		rebuild, _ = strconv.Atoi(m[1])
	}
	ref, err := name.ParseReference(host + "/blairham/tap/foo:" + versionRebuild("1.2.3", rebuild, ""))
	require.NoError(t, err)
	index, err := remote.Index(ref)
	require.NoError(t, err)
	manifest, err := index.IndexManifest()
	require.NoError(t, err)
	bottles := formulaBottleRe.FindAllStringSubmatch(formula, -1)
	require.Len(t, bottles, 4)
	for _, b := range bottles {
		tag, sum := b[1], b[2]
		require.True(t, slices.ContainsFunc(manifest.Manifests, func(d v1.Descriptor) bool {
			return d.Annotations["org.opencontainers.image.ref.name"] == versionRebuild("1.2.3", rebuild, tag) &&
				d.Annotations["sh.brew.bottle.digest"] == sum
		}), "no %s bottle %s in the index", tag, sum)
		blob, err := name.NewDigest(host + "/blairham/tap/foo@sha256:" + sum)
		require.NoError(t, err)
		layer, err := remote.Layer(blob)
		require.NoError(t, err)
		rc, err := layer.Compressed()
		require.NoError(t, err)
		content, err := io.ReadAll(rc)
		require.NoError(t, rc.Close())
		require.NoError(t, err)
		require.NotEmpty(t, content)
	}
}

// TestPublishChangedBottles republishes a version with changed bottles. The
// version tag a published formula reads is never moved, so that formula still
// pours if the tap is never updated, as when the tap write fails.
func TestPublishChangedBottles(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	srv := httptest.NewServer(registry.New())
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	pushRegistry = host
	t.Cleanup(func() { pushRegistry = packagesRegistry })

	// publish releases bottles built at date, and returns the formula the
	// tap got.
	publish := func(date time.Time, replace bool) (string, error) {
		ctx := setup(t, packagesConfig("blairham/tap"), true)
		ctx.Git.CommitDate = date
		ctx.Config.Release.ReplaceExistingArtifacts = replace
		runPackages(t, ctx)
		cli := client.NewMock()
		formula := ctx.Artifacts.Filter(artifact.ByType(artifact.HomebrewBottleFormula)).List()[0]
		err := doPublish(ctx, formula, cli)
		return cli.Content, err
	}
	first := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	second := first.Add(time.Hour)

	published, err := publish(first, false)
	require.NoError(t, err)
	require.NotContains(t, published, "rebuild")
	pourable(t, host, published)

	again, err := publish(first, false)
	require.NoError(t, err)
	require.Equal(t, published, again, "the same bottles keep their tag")

	_, err = publish(second, false)
	require.ErrorContains(t, err, "1.2.3 already lists other bottles; set release.replace_existing_artifacts to publish these as bottle rebuild 1")
	pourable(t, host, published)

	changed, err := publish(second, true)
	require.NoError(t, err)
	pourable(t, host, published)
	pourable(t, host, changed)
	require.Contains(t, changed, "root_url \"https://ghcr.io/v2/blairham/tap\"\n    rebuild 1\n    sha256 cellar:")
	require.NotEqual(t, formulaBottleRe.FindAllString(published, -1), formulaBottleRe.FindAllString(changed, -1))

	again, err = publish(second, true)
	require.NoError(t, err)
	require.Equal(t, changed, again, "the same bottles keep their rebuild")
}

// TestPublishBinaryOrder publishes the same bottles with their binaries added
// in opposite orders, as two builds for one platform finishing in either
// order would add them. The bottles, their checksums and the registry tag
// stay the same.
func TestPublishBinaryOrder(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	srv := httptest.NewServer(registry.New())
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	pushRegistry = host
	t.Cleanup(func() { pushRegistry = packagesRegistry })

	publish := func(barFirst bool) (string, error) {
		ctx := setup(t, packagesConfig("blairham/tap"), true)
		linux := artifact.And(artifact.ByType(artifact.Binary), artifact.ByGoos("linux"), artifact.ByGoarch("amd64"))
		foo := ctx.Artifacts.Filter(linux).List()[0]
		bar := *foo
		bar.Name = "bar"
		bar.Path = filepath.Join(filepath.Dir(foo.Path), "bar")
		bar.Extra = maps.Clone(foo.Extra)
		bar.Extra[artifact.ExtraBinary] = "bar"
		require.NoError(t, os.WriteFile(bar.Path, []byte("bar"), 0o755))
		if barFirst {
			require.NoError(t, ctx.Artifacts.Remove(linux))
			ctx.Artifacts.Add(&bar)
			ctx.Artifacts.Add(foo)
		} else {
			ctx.Artifacts.Add(&bar)
		}
		runPackages(t, ctx)
		cli := client.NewMock()
		formula := ctx.Artifacts.Filter(artifact.ByType(artifact.HomebrewBottleFormula)).List()[0]
		err := doPublish(ctx, formula, cli)
		return cli.Content, err
	}

	published, err := publish(false)
	require.NoError(t, err)
	pourable(t, host, published)

	reordered, err := publish(true)
	require.NoError(t, err, "the same bottles in another order are not changed bottles")
	require.Equal(t, published, reordered)
	require.NotContains(t, reordered, "rebuild")
}
