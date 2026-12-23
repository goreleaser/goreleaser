package bottle

import (
	"archive/tar"
	"compress/gzip"
	stdctx "context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caarlos0/log"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/authn/github"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/summary"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

// This file pushes bottles to GitHub Packages the way `brew pr-upload` does
// (Homebrew's github_packages.rb): one image per bottle, with the bottle as
// its only layer, under an image index tagged with the version. Homebrew
// fetches the index before it pours, finds its bottle by ref name and digest,
// and reads the sh.brew.* annotations.

const (
	// packagesRegistry is the only registry Homebrew reads bottle manifests
	// from.
	packagesRegistry = "ghcr.io"

	// tabHomebrewVersion is the Homebrew whose receipt format bottleTab
	// follows. Homebrew installs the receipt from the manifest as the keg's
	// own, and ignores runtime_dependencies in one without a version.
	tabHomebrewVersion = "7.0.21"

	annotationRefName = "org.opencontainers.image.ref.name"
	annotationTitle   = "org.opencontainers.image.title"
)

var (
	// pushRegistry is where bottles are pushed: packagesRegistry, except in
	// tests.
	pushRegistry = packagesRegistry

	packagesKeychain = authn.NewMultiKeychain(authn.DefaultKeychain, github.Keychain)

	// The owner and repository Homebrew recognizes in a ghcr.io root_url.
	packagesRepoRe = regexp.MustCompile(`^[\w-]+/[\w-]+$`)

	// A valid OCI tag.
	ociTagRe = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]{0,127}$`)

	macOSVersions = map[string]string{
		"big_sur":     "11",
		"monterey":    "12",
		"ventura":     "13",
		"sonoma":      "14",
		"sequoia":     "15",
		"tahoe":       "26",
		"golden_gate": "27",
	}
)

// packagesRepo returns the ghcr.io repository cfg's bottles go to, named the
// way Homebrew names it in a root_url, or "" when they stay on the release.
func packagesRepo(ctx *context.Context, cfg config.HomebrewBottle) (string, error) {
	repo, err := tmpl.New(ctx).Apply(cfg.Bottles.GitHubPackages)
	if err != nil || repo == "" {
		return "", err
	}
	if !packagesRepoRe.MatchString(repo) {
		return "", fmt.Errorf("homebrew_bottles.bottles.github_packages must be owner/repository, got %q", repo)
	}
	if !ociTagRe.MatchString(ctx.Version) {
		return "", fmt.Errorf("version %q is not a valid image tag, so its bottles cannot go to GitHub Packages", ctx.Version)
	}
	owner, name, _ := strings.Cut(strings.ToLower(repo), "/")
	return owner + "/" + strings.TrimPrefix(name, "homebrew-"), nil
}

// packagesImage maps a formula name to its image name, as Homebrew does.
func packagesImage(formula string) string {
	return strings.NewReplacer("@", "/", "+", "x").Replace(formula)
}

// versionRebuild is Homebrew's name for a bottle rebuild: the image tag and
// index ref name "1.2.3" or "1.2.3-1" without a bottle tag, and the ref name
// "1.2.3.monterey" or "1.2.3.monterey.1" of one bottle with it.
func versionRebuild(version string, rebuild int, tag string) string {
	switch {
	case tag != "" && rebuild > 0:
		return fmt.Sprintf("%s.%s.%d", version, tag, rebuild)
	case tag != "":
		return version + "." + tag
	case rebuild > 0:
		return fmt.Sprintf("%s-%d", version, rebuild)
	}
	return version
}

// maxRebuild bounds the search for a rebuild that does not move a published
// tag.
const maxRebuild = 100

// pushBottles pushes cfg's bottles to registry as one image index, and
// returns the bottle rebuild the formula has to name to find them.
//
// A published formula finds its bottle by looking its checksum up in the
// index its version tag names, so moving that tag to other bottles breaks it,
// even while the old bottle's blob is still there. So a release does not move
// a tag: bottles that differ from the ones a tag already lists go up as the
// next rebuild instead, the way Homebrew republishes a bottle, and every
// formula written before keeps working.
//
// That holds for one release at a time only. The rebuild is chosen by reading
// the tags, and the push is an unconditional manifest PUT, because the
// distribution spec has no conditional one, so two concurrent releases of the
// same version with different bottles can both choose the same rebuild and the
// later push moves its tag. The docs ask users to serialize such releases.
func pushBottles(ctx *context.Context, cfg config.HomebrewBottle, registry string) (int, error) {
	repo, err := name.NewRepository(fmt.Sprintf("%s/%s/%s", registry, cfg.Bottles.GitHubPackages, packagesImage(cfg.Name)))
	if err != nil {
		return 0, err
	}
	opts := []remote.Option{remote.WithContext(ctx), remote.WithAuthFromKeychain(packagesKeychain)}
	rebuild, err := freeRebuild(ctx, cfg, repo, opts)
	if err != nil {
		return 0, err
	}
	ref := repo.Tag(versionRebuild(ctx.Version, rebuild, ""))
	index, err := bottleIndex(ctx, cfg, rebuild)
	if err != nil {
		return 0, err
	}
	log.WithField("image", ref.Name()).Info("pushing bottles")
	return rebuild, pushIndex(ctx, ref, index, opts)
}

// freeRebuild returns the first rebuild whose tag is unused or already lists
// exactly cfg's bottles. Another tag is taken only when the release replaces
// its existing artifacts; otherwise changed bottles are an error, as a changed
// release asset is.
func freeRebuild(ctx *context.Context, cfg config.HomebrewBottle, repo name.Repository, opts []remote.Option) (int, error) {
	bottles := bottlesOf(ctx, cfg)
	if len(bottles) == 0 {
		return 0, ErrNoBinaries
	}
	sums := map[string]string{}
	for _, b := range bottles {
		sum, err := b.Checksum("sha256")
		if err != nil {
			return 0, err
		}
		sums[artifact.MustExtra[string](*b, extraTag)] = sum
	}
	for rebuild := 0; rebuild <= maxRebuild; rebuild++ {
		tag := repo.Tag(versionRebuild(ctx.Version, rebuild, ""))
		listed, err := listedBottles(tag, opts)
		if err != nil {
			return 0, fmt.Errorf("could not read %s: %w", tag.Name(), err)
		}
		if listed == nil {
			return rebuild, nil
		}
		same := len(listed) == len(sums)
		for bottleTag, sum := range sums {
			same = same && listed[versionRebuild(ctx.Version, rebuild, bottleTag)] == sum
		}
		if same {
			return rebuild, nil
		}
		if !ctx.Config.Release.ReplaceExistingArtifacts {
			return 0, fmt.Errorf("%s already lists other bottles; set release.replace_existing_artifacts to publish these as bottle rebuild %d", tag.Name(), rebuild+1)
		}
	}
	return 0, fmt.Errorf("%s already has %d bottle rebuilds", repo.Tag(ctx.Version).Name(), maxRebuild)
}

// listedBottles returns the bottle digests the index at tag lists by ref
// name, or nil when there is no index there. GitHub Packages answers a tag
// missing from an existing package with 404, and any tag of a package that
// does not exist yet with 403.
func listedBottles(tag name.Tag, opts []remote.Option) (map[string]string, error) {
	index, err := remote.Index(tag, opts...)
	var terr *transport.Error
	if errors.As(err, &terr) && slices.Contains([]int{http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden}, terr.StatusCode) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	manifest, err := index.IndexManifest()
	if err != nil {
		return nil, err
	}
	listed := map[string]string{}
	for _, m := range manifest.Manifests {
		listed[m.Annotations[annotationRefName]] = m.Annotations["sh.brew.bottle.digest"]
	}
	return listed, nil
}

// pushIndex pushes index to ref.
func pushIndex(ctx *context.Context, ref name.Tag, index v1.ImageIndex, opts []remote.Option) error {
	// GitHub Packages creates the package on the first manifest pushed to it
	// and refuses others pushed while it does, and WriteIndex pushes several
	// images at once. So one image goes first, alone, and a refusal is
	// retried while the new package settles. Pushing again is harmless: what
	// the registry already has is skipped.
	manifest, err := index.IndexManifest()
	if err != nil {
		return err
	}
	first, err := index.Image(manifest.Manifests[0].Digest)
	if err != nil {
		return err
	}
	return retryDenied(ctx, func() error {
		if err := remote.Write(ref.Context().Digest(manifest.Manifests[0].Digest.String()), first, opts...); err != nil {
			return err
		}
		if err := remote.WriteIndex(ref, index, opts...); err != nil {
			return err
		}
		summary.Appendf("Pushed homebrew bottles `%s`", ref.Name())
		return nil
	})
}

// packagesRetryWait is how long the first retry of a refused push waits;
// each further one waits twice as long.
var packagesRetryWait = 5 * time.Second

// retryDenied runs push, and again while the registry refuses it, at most
// four times in all.
func retryDenied(ctx stdctx.Context, push func() error) error {
	wait := packagesRetryWait
	for attempt := 1; ; attempt++ {
		err := push()
		var terr *transport.Error
		if err == nil || attempt == 4 || !errors.As(err, &terr) ||
			(terr.StatusCode != http.StatusUnauthorized && terr.StatusCode != http.StatusForbidden) {
			return err
		}
		log.WithError(err).Warnf("registry refused the push, retrying in %s", wait)
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(wait):
		}
		wait *= 2
	}
}

// bottleIndex returns the image index of every bottle of cfg, as the given
// bottle rebuild.
func bottleIndex(ctx *context.Context, cfg config.HomebrewBottle, rebuild int) (v1.ImageIndex, error) {
	bottles := bottlesOf(ctx, cfg)
	if len(bottles) == 0 {
		return nil, ErrNoBinaries
	}
	common, err := formulaAnnotations(ctx, cfg, rebuild)
	if err != nil {
		return nil, err
	}
	index := mutate.IndexMediaType(empty.Index, types.OCIImageIndex)
	for _, b := range bottles {
		add, err := bottleImage(ctx, cfg, b, rebuild, common)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", b.Name, err)
		}
		index = mutate.AppendManifests(index, add)
	}
	return mutate.Annotations(index, common).(v1.ImageIndex), nil
}

// formulaAnnotations are the annotations shared by the index and its images.
func formulaAnnotations(ctx *context.Context, cfg config.HomebrewBottle, rebuild int) (map[string]string, error) {
	desc, homepage := cfg.Description, cfg.Homepage
	if err := tmpl.New(ctx).ApplyAll(&desc, &homepage); err != nil {
		return nil, err
	}
	owner, _, _ := strings.Cut(cfg.Bottles.GitHubPackages, "/")
	var source string
	if gh := ctx.Config.Release.GitHub; gh.Owner != "" && gh.Name != "" {
		// GitHub links the package to the repository this names.
		source = strings.TrimSuffix(ctx.Config.GitHubURLs.Download, "/") + "/" + gh.Owner + "/" + gh.Name
	}
	return compact(map[string]string{
		"com.github.package.type":              "homebrew_bottle",
		"org.opencontainers.image.created":     ctx.Git.CommitDate.UTC().Format("2006-01-02T15:04:05Z"),
		"org.opencontainers.image.description": desc,
		"org.opencontainers.image.licenses":    cfg.License,
		annotationRefName:                      versionRebuild(ctx.Version, rebuild, ""),
		"org.opencontainers.image.revision":    ctx.Git.FullCommit,
		"org.opencontainers.image.source":      source,
		annotationTitle:                        cfg.Bottles.GitHubPackages + "/" + cfg.Name,
		"org.opencontainers.image.url":         homepage,
		"org.opencontainers.image.vendor":      owner,
		"org.opencontainers.image.version":     ctx.Version,
	}), nil
}

// bottleTab is the part of Homebrew's install receipt (Tab) that is known
// without installing the formula.
type bottleTab struct {
	HomebrewVersion    string   `json:"homebrew_version"`
	ChangedFiles       []string `json:"changed_files"`
	SourceModifiedTime int64    `json:"source_modified_time"`
	// RuntimeDependencies is null when the formula has some: the receipt
	// lists the versions it was built against, and there are none.
	RuntimeDependencies []string `json:"runtime_dependencies"`
	Arch                string   `json:"arch"`
	BuiltOn             builtOn  `json:"built_on"`
}

type builtOn struct {
	OS        string `json:"os"`
	OSVersion string `json:"os_version,omitempty"`
}

// bottleImage wraps a bottle in an image and describes it for the index.
func bottleImage(ctx *context.Context, cfg config.HomebrewBottle, b *artifact.Artifact, rebuild int, common map[string]string) (mutate.IndexAddendum, error) {
	var none mutate.IndexAddendum
	tag := artifact.MustExtra[string](*b, extraTag)
	platform := platformOf(tag)
	ref := versionRebuild(ctx.Version, rebuild, tag)

	info, err := inspectBottle(b.Path, path.Join(cfg.Name, ctx.Version))
	if err != nil {
		return none, err
	}
	sum, err := b.Checksum("sha256")
	if err != nil {
		return none, err
	}
	tab := bottleTab{
		HomebrewVersion: tabHomebrewVersion,

		ChangedFiles:       []string{},
		SourceModifiedTime: ctx.Git.CommitDate.Unix(),
		Arch:               map[string]string{"amd64": "x86_64", "arm64": "arm64"}[platform.Architecture],
		BuiltOn: builtOn{
			OS:        map[string]string{"darwin": "Macintosh", "linux": "Linux"}[platform.OS],
			OSVersion: platform.OSVersion,
		},
	}
	if !slices.ContainsFunc(cfg.Dependencies, func(d config.HomebrewDependency) bool { return d.Type != "build" && d.Type != "test" }) {
		tab.RuntimeDependencies = []string{}
	}
	tabJSON, err := json.Marshal(tab)
	if err != nil {
		return none, err
	}
	annotations := compact(map[string]string{
		annotationRefName:               ref,
		"sh.brew.bottle.digest":         sum,
		"sh.brew.bottle.size":           strconv.FormatInt(info.size, 10),
		"sh.brew.bottle.installed_size": strconv.FormatInt(info.installedSize, 10),
		"sh.brew.license":               cfg.License,
		"sh.brew.tab":                   string(tabJSON),
		"sh.brew.path_exec_files":       strings.Join(info.execs, ","),
	})

	layer, err := tarball.LayerFromFile(b.Path, tarball.WithMediaType(types.OCILayer))
	if err != nil {
		return none, err
	}
	// The formula pins the bottle's checksum and Homebrew downloads the layer
	// by it, so the layer has to be the bottle byte for byte.
	if digest, err := layer.Digest(); err != nil || digest.Hex != sum {
		return none, errors.Join(err, fmt.Errorf("layer digest %s is not the bottle's sha256 %s", digest.Hex, sum))
	}
	img := mutate.ConfigMediaType(mutate.MediaType(empty.Image, types.OCIManifestSchema1), types.OCIConfigJSON)
	img, err = mutate.ConfigFile(img, &v1.ConfigFile{
		Architecture: platform.Architecture,
		OS:           platform.OS,
		OSVersion:    platform.OSVersion,
		RootFS:       v1.RootFS{Type: "layers"},
	})
	if err != nil {
		return none, err
	}
	img, err = mutate.Append(img, mutate.Addendum{
		Layer:       layer,
		Annotations: map[string]string{annotationTitle: b.Name},
	})
	if err != nil {
		return none, err
	}
	own := map[string]string{}
	for _, m := range []map[string]string{common, annotations, {annotationTitle: common[annotationTitle] + " " + ref}} {
		for k, v := range m {
			own[k] = v
		}
	}
	return mutate.IndexAddendum{
		Add: mutate.Annotations(img, own).(v1.Image),
		Descriptor: v1.Descriptor{
			MediaType:   types.OCIManifestSchema1,
			Platform:    &platform,
			Annotations: annotations,
		},
	}, nil
}

// platformOf returns the OCI platform of a bottle tag.
func platformOf(tag string) v1.Platform {
	switch tag {
	case "arm64_linux":
		return v1.Platform{OS: "linux", Architecture: "arm64"}
	case "x86_64_linux":
		return v1.Platform{OS: "linux", Architecture: "amd64"}
	}
	p := v1.Platform{OS: "darwin", Architecture: "amd64"}
	macos, arm := strings.CutPrefix(tag, "arm64_")
	if arm {
		p.Architecture = "arm64"
	}
	if v, ok := macOSVersions[macos]; ok {
		p.OSVersion = "macOS " + v
	}
	return p
}

type bottleInfo struct {
	size          int64
	installedSize int64
	execs         []string // relative to the keg
}

// inspectBottle reads a bottle's sizes and the executables it puts in PATH.
func inspectBottle(file, keg string) (bottleInfo, error) {
	var info bottleInfo
	f, err := os.Open(file)
	if err != nil {
		return info, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return info, err
	}
	info.size = stat.Size()
	gr, err := gzip.NewReader(f)
	if err != nil {
		return info, err
	}
	defer gr.Close()
	tr := tar.NewReader(gr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return info, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		info.installedSize += h.Size
		rel := strings.TrimPrefix(h.Name, keg+"/")
		if dir := path.Dir(rel); h.Mode&0o111 != 0 && (dir == "bin" || dir == "sbin") {
			info.execs = append(info.execs, rel)
		}
	}
	slices.Sort(info.execs)
	return info, nil
}

// compact drops empty values.
func compact(m map[string]string) map[string]string {
	for k, v := range m {
		if v == "" {
			delete(m, k)
		}
	}
	return m
}
