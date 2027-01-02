// Package ko implements the pipe interface with the intent of
// building OCI compliant images with ko.
package ko

import (
	stdctx "context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/awslabs/amazon-ecr-credential-helper/ecr-login"
	"github.com/caarlos0/log"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/authn/github"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/daemon"
	"github.com/google/go-containerregistry/pkg/v1/google"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/ko/pkg/build"
	"github.com/google/ko/pkg/commands/options"
	"github.com/google/ko/pkg/publish"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/deprecate"
	"github.com/goreleaser/goreleaser/v2/internal/ids"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/semerrgroup"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/summary"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/osscontainertools/docker-credential-acr/pkg/credhelper"
	"golang.org/x/tools/go/packages"
)

const (
	chainguardStatic   = "cgr.dev/chainguard/static"
	defaultLocalDomain = "goreleaser.ko.local"
)

var (
	baseImages     sync.Map
	amazonKeychain authn.Keychain = authn.NewKeychainFromHelper(ecr.NewECRHelper(ecr.WithLogger(io.Discard)))
	azureKeychain  authn.Keychain = authn.NewKeychainFromHelper(credhelper.NewACRCredentialsHelper())
	keychain                      = authn.NewMultiKeychain(
		amazonKeychain,
		authn.DefaultKeychain,
		google.Keychain,
		github.Keychain,
		azureKeychain,
	)

	errNoRepositories    = errors.New("ko: missing repositories: please set either the repository field or a $KO_DOCKER_REPO environment variable")
	errNoTags            = errors.New("ko: all tags rendered empty, so no image would be pushed: please set at least one non-empty tag")
	errInvalidMainPath   = errors.New("ko: invalid Main path: ko.main (or build.main if ko.main is not set) should be a relative path")
	errInvalidMainGoPath = errors.New("ko: invalid Main path: your path should point to a directory instead of a .go file")
)

// Pipe that build OCI compliant images with ko.
type Pipe struct{}

func (Pipe) String() string { return "ko" }
func (Pipe) Skip(ctx *context.Context) bool {
	return skips.Any(ctx, skips.Ko) || len(ctx.Config.Kos) == 0
}

// Default sets the Pipes defaults.
func (Pipe) Default(ctx *context.Context) error {
	ids := ids.New("kos")
	for i := range ctx.Config.Kos {
		ko := &ctx.Config.Kos[i]
		if ko.ID == "" {
			ko.ID = ctx.Config.ProjectName
		}

		if ko.Build == "" {
			ko.Build = ko.ID
		}

		build, err := findBuild(ctx, *ko)
		if err != nil {
			return err
		}

		if len(ko.Ldflags) == 0 {
			ko.Ldflags = build.Ldflags
		}

		if len(ko.Flags) == 0 {
			ko.Flags = build.Flags
		}

		if len(ko.Env) == 0 {
			ko.Env = build.Env
		}

		if ko.Main == "" {
			ko.Main = build.Main
		}

		if err := validateMainPath(ko.Main); err != nil {
			return err
		}

		if ko.WorkingDir == "" {
			ko.WorkingDir = build.Dir
		}

		if ko.BaseImage == "" {
			ko.BaseImage = chainguardStatic
		}

		if len(ko.Platforms) == 0 {
			ko.Platforms = []string{"linux/amd64"}
		}

		if len(ko.Tags) == 0 {
			ko.Tags = []string{"latest"}
		}

		switch ko.SBOM {
		case "cyclonedx", "go.version-m":
			deprecate.Notice(ctx, "kos.sbom")
			ko.SBOM = "none"
		case "":
			ko.SBOM = "spdx"
		}

		if ko.Repository != "" {
			ko.Repositories = append(ko.Repositories, ko.Repository)
			deprecate.Notice(ctx, "kos.repository")
		}

		if repo := ctx.Env["KO_DOCKER_REPO"]; repo != "" {
			ko.Repositories = []string{repo}
		}

		if len(ko.Repositories) == 0 {
			return errNoRepositories
		}

		ids.Inc(ko.ID)
	}
	return ids.Validate()
}

func (p Pipe) Run(ctx *context.Context) error {
	if ctx.Snapshot {
		// publish actually handles pushing to the local docker daemon when
		// snapshot is true.
		return p.Publish(ctx)
	}
	return nil
}

// Publish executes the Pipe.
func (Pipe) Publish(ctx *context.Context) error {
	g := semerrgroup.NewSkipAware(semerrgroup.New(ctx.Parallelism))
	for _, ko := range ctx.Config.Kos {
		g.Go(func() error {
			disable, err := tmpl.New(ctx).Bool(ko.Disable)
			if err != nil {
				return err
			}
			if disable {
				return pipe.Skip("configuration is disabled")
			}
			return doBuild(ctx, ko)
		})
	}
	return g.Wait()
}

type buildOptions struct {
	importPath          string
	flags               []string
	env                 []string
	imageRepos          []string
	workingDir          string
	platforms           []string
	baseImage           string
	labels              map[string]string
	annotations         map[string]string
	user                string
	tags                []string
	creationTime        *v1.Time
	koDataCreationTime  *v1.Time
	sbom                string
	SBOMDirectory       string
	ldflags             []string
	bare                bool
	preserveImportPaths bool
	baseImportPaths     bool
	localDomain         string
	linuxCapabilities   []string
}

func (o *buildOptions) makeBuilder(ctx *context.Context) (*build.Caching, error) {
	buildOptions := []build.Option{
		build.WithConfig(map[string]build.Config{
			o.importPath: {
				Ldflags:           o.ldflags,
				Flags:             o.flags,
				Env:               o.env,
				LinuxCapabilities: o.linuxCapabilities,
			},
		}),
		build.WithPlatforms(o.platforms...),
		build.WithBaseImages(func(_ stdctx.Context, _ string) (name.Reference, build.Result, error) {
			return getBaseImage(o.baseImage)
		}),
	}
	if o.creationTime != nil {
		buildOptions = append(buildOptions, build.WithCreationTime(*o.creationTime))
	}
	if o.koDataCreationTime != nil {
		buildOptions = append(buildOptions, build.WithKoDataCreationTime(*o.koDataCreationTime))
	}
	for k, v := range o.labels {
		buildOptions = append(buildOptions, build.WithLabel(k, v))
	}
	for k, v := range o.annotations {
		buildOptions = append(buildOptions, build.WithAnnotation(k, v))
	}
	if o.user != "" {
		buildOptions = append(buildOptions, build.WithUser(o.user))
	}
	switch o.sbom {
	case "spdx":
		buildOptions = append(buildOptions, build.WithSPDX(koVersion()))
		if o.SBOMDirectory != "" {
			buildOptions = append(buildOptions, build.WithSBOMDir(o.SBOMDirectory))
		}
	case "none":
		buildOptions = append(buildOptions, build.WithDisabledSBOM())
	default:
		return nil, fmt.Errorf("unknown sbom type: %q", o.sbom)
	}

	b, err := build.NewGo(ctx, o.workingDir, buildOptions...)
	if err != nil {
		return nil, fmt.Errorf("newGo: %w", err)
	}
	return build.NewCaching(b)
}

// getBaseImage resolves the given base image, caching the result.
//
// The image is fetched from its registry first, so a stale copy in the local
// Docker daemon never shadows the published one. The daemon is only used as a
// fallback, so images that only exist locally can still be used.
func getBaseImage(image string) (name.Reference, build.Result, error) {
	ref, err := name.ParseReference(image)
	if err != nil {
		return nil, nil, err
	}

	if cached, found := baseImages.Load(image); found {
		return ref, cached.(build.Result), nil
	}

	result, err := fetchBaseImage(ref)
	if err != nil {
		return nil, nil, err
	}
	baseImages.Store(image, result)
	return ref, result, nil
}

func fetchBaseImage(ref name.Reference) (build.Result, error) {
	desc, err := remote.Get(
		ref,
		remote.WithAuthFromKeychain(keychain),
	)
	if err != nil {
		localImage, derr := daemon.Image(ref)
		if derr != nil {
			return nil, err
		}
		log.WithField("image", ref.Name()).
			WithError(err).
			Info("could not fetch remote base image, using the local docker daemon one")
		return localImage, nil
	}
	switch {
	case desc.MediaType.IsImage():
		return desc.Image()
	case desc.MediaType.IsIndex():
		return desc.ImageIndex()
	default:
		return nil, fmt.Errorf("unexpected base image media type: %s", desc.MediaType)
	}
}

// koVersion returns the version of the ko module GoReleaser was built with,
// which ko uses as the creator tool version in generated SBOMs.
func koVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "devel"
	}
	for _, dep := range info.Deps {
		if dep.Path != "github.com/google/ko" {
			continue
		}
		if dep.Replace != nil {
			dep = dep.Replace
		}
		if dep.Version != "" && dep.Version != "(devel)" {
			return dep.Version
		}
	}
	return "devel"
}

func doBuild(ctx *context.Context, ko config.Ko) error {
	opts, err := buildBuildOptions(ctx, ko)
	if err != nil {
		return err
	}
	if !ctx.Snapshot && len(opts.tags) == 0 {
		// ko only pushes the given tags, so it would not push anything.
		// Snapshots still load the image into the daemon, tagged with its
		// digest.
		return errNoTags
	}

	b, err := opts.makeBuilder(ctx)
	if err != nil {
		return fmt.Errorf("makeBuilder: %w", err)
	}
	r, err := b.Build(ctx, opts.importPath)
	if err != nil {
		return fmt.Errorf("build: %w", err)
	}

	po := &options.PublishOptions{
		DockerRepo:          opts.imageRepos[0],
		Bare:                opts.bare,
		PreserveImportPaths: opts.preserveImportPaths,
		BaseImportPaths:     opts.baseImportPaths,
		Tags:                opts.tags,
		Local:               ctx.Snapshot,
		LocalDomain:         opts.localDomain,
	}
	var p publish.Interface
	if ctx.Snapshot {
		p, err = publish.NewDaemon(
			options.MakeNamer(po),
			opts.tags,
			publish.WithLocalDomain(po.LocalDomain),
		)
	} else {
		p, err = publish.NewDefault(
			opts.imageRepos[0],
			publish.WithTags(opts.tags),
			publish.WithNamer(options.MakeNamer(po)),
			publish.WithAuthFromKeychain(keychain),
		)
	}
	if err != nil {
		return fmt.Errorf("newPublisher: %w", err)
	}
	defer func() { _ = p.Close() }()
	ref, err := p.Publish(ctx, r, opts.importPath)
	if err != nil {
		return fmt.Errorf("publish: %w", err)
	}
	if err := p.Close(); err != nil {
		return fmt.Errorf("close: %w", err)
	}

	digest := ref.Context().Digest(ref.Identifier()).DigestStr()
	if ctx.Snapshot {
		// snapshots only load the image into the local daemon, and do not
		// copy images to other repositories, as they would be local only
		// anyway.
		ctx.Artifacts.Add(makeArtifact(ko.ID, ref.Name(), digest))
		return nil
	}

	// ko only returns a single reference, which might not even contain a
	// tag, so register every pushed tag instead.
	repo := ref.Context().Name()
	for _, tag := range opts.tags {
		dst := repo + ":" + tag
		ctx.Artifacts.Add(makeArtifact(ko.ID, dst, digest))
		summary.Appendf("Pushed Docker image `%s`", dst)
	}

	dsts := secondaryDestinations(opts)
	if len(dsts) == 0 {
		return nil
	}
	digest, err = copyImage(ctx, ref.Name(), dsts)
	if err != nil {
		return err
	}
	for _, dst := range dsts {
		ctx.Artifacts.Add(makeArtifact(ko.ID, dst, digest))
		summary.Appendf("Pushed Docker image `%s`", dst)
	}

	return nil
}

func secondaryDestinations(opts *buildOptions) []string {
	var dsts []string
	importPath := strings.ToLower(strings.TrimPrefix(opts.importPath, build.StrictScheme))
	for i := 1; i < len(opts.imageRepos); i++ {
		po := &options.PublishOptions{
			DockerRepo:          opts.imageRepos[i],
			Bare:                opts.bare,
			PreserveImportPaths: opts.preserveImportPaths,
			BaseImportPaths:     opts.baseImportPaths,
			Tags:                opts.tags,
			LocalDomain:         opts.localDomain,
		}
		namer := options.MakeNamer(po)
		for _, tag := range opts.tags {
			dsts = append(dsts, namer(opts.imageRepos[i], importPath)+":"+tag)
		}
	}
	return dsts
}

// goToolchainRe matches versioned Go binaries, such as the ones installed by
// golang.org/dl (e.g. go1.25.3, go1.26rc1, go1.20).
var goToolchainRe = regexp.MustCompile(`^go1\.(\d+)(\.\d+)?((rc|beta)\d+)?$`)

// withGoToolchain maps a versioned Go build tool to GOTOOLCHAIN, since ko
// always runs the default go binary.
// The '+auto' suffix lets Go switch to a newer toolchain if go.mod requires
// it, just like running the versioned binary directly does.
// It does nothing if the rendered env already sets GOTOOLCHAIN.
func withGoToolchain(env []string, tool string) []string {
	tool = filepath.Base(tool)
	m := goToolchainRe.FindStringSubmatch(tool)
	if m == nil {
		return env
	}
	// Since Go 1.21, 'go1.N' is a language version, not a toolchain name.
	if minor, _ := strconv.Atoi(m[1]); minor >= 21 && m[2] == "" && m[3] == "" {
		return env
	}
	if slices.ContainsFunc(env, func(e string) bool {
		return strings.HasPrefix(e, "GOTOOLCHAIN=")
	}) {
		return env
	}
	return append(env, "GOTOOLCHAIN="+tool+"+auto")
}

func findBuild(ctx *context.Context, ko config.Ko) (config.Build, error) {
	for _, build := range ctx.Config.Builds {
		if build.ID == ko.Build {
			return build, nil
		}
	}
	return config.Build{}, fmt.Errorf("no builds with id %q", ko.Build)
}

func buildBuildOptions(ctx *context.Context, cfg config.Ko) (*buildOptions, error) {
	// Rendered before loading the package, so an image left without platforms
	// is skipped even if its working directory does not exist.
	t := tmpl.New(ctx)
	platforms, err := t.Slice(cfg.Platforms, tmpl.NonEmpty())
	if err != nil {
		return nil, err
	}
	if len(platforms) == 0 {
		return nil, pipe.Skipf("ko %s: no platforms to build", cfg.ID)
	}

	localImportPath := cfg.Main
	if localImportPath == "" {
		// ko.main is optional, and go1.27+ rejects an empty package pattern.
		localImportPath = "."
	}

	dir := filepath.Clean(cfg.WorkingDir)
	if dir == "." {
		dir = ""
	}

	pkgs, err := packages.Load(&packages.Config{
		Mode: packages.NeedName,
		Dir:  dir,
	}, localImportPath)
	if err != nil {
		return nil, fmt.Errorf(
			"ko: %s does not contain a valid local import path (%s) for directory (%s): %w",
			cfg.ID, localImportPath, cfg.WorkingDir, err,
		)
	}

	if len(pkgs) != 1 {
		return nil, fmt.Errorf(
			"ko: %s results in %d local packages, only 1 is expected",
			cfg.ID, len(pkgs),
		)
	}

	opts := &buildOptions{
		importPath:          pkgs[0].PkgPath,
		workingDir:          cfg.WorkingDir,
		bare:                cfg.Bare,
		preserveImportPaths: cfg.PreserveImportPaths,
		baseImportPaths:     cfg.BaseImportPaths,
		platforms:           platforms,
		sbom:                cfg.SBOM,
		user:                cfg.User,
		SBOMDirectory:       cfg.SBOMDirectory,
		linuxCapabilities:   cfg.LinuxCapabilities,
		baseImage:           cfg.BaseImage,
		localDomain:         cfg.LocalDomain,
	}

	if err := t.ApplyAll(&opts.baseImage, &opts.localDomain); err != nil {
		return nil, err
	}
	if opts.localDomain == "" {
		opts.localDomain = defaultLocalDomain
	}

	repos, err := t.Slice(cfg.Repositories)
	if err != nil {
		return nil, err
	}
	opts.imageRepos = removeEmpty(repos)
	if len(opts.imageRepos) == 0 {
		return nil, errNoRepositories
	}

	tags, err := t.Slice(cfg.Tags)
	if err != nil {
		return nil, err
	}
	opts.tags = removeEmpty(tags)

	if opts.env, err = t.Slice(cfg.Env); err != nil {
		return nil, err
	}
	// Applied to the rendered env, so a templated GOTOOLCHAIN is honored.
	if build, err := findBuild(ctx, cfg); err == nil {
		opts.env = withGoToolchain(opts.env, build.Tool)
	}
	if opts.flags, err = t.Slice(cfg.Flags); err != nil {
		return nil, err
	}
	if opts.ldflags, err = t.Slice(cfg.Ldflags); err != nil {
		return nil, err
	}
	if opts.labels, err = applyTemplateToMapValues(t, cfg.Labels); err != nil {
		return nil, err
	}
	if opts.annotations, err = applyTemplateToMapValues(t, cfg.Annotations); err != nil {
		return nil, err
	}
	if opts.creationTime, err = getTimeFromTemplate(t, cfg.CreationTime); err != nil {
		return nil, err
	}
	if opts.koDataCreationTime, err = getTimeFromTemplate(t, cfg.KoDataCreationTime); err != nil {
		return nil, err
	}

	return opts, nil
}

// removeEmpty removes blank items.
func removeEmpty(strs []string) []string {
	return slices.DeleteFunc(strs, func(s string) bool {
		return strings.TrimSpace(s) == ""
	})
}

func applyTemplateToMapValues(t *tmpl.Template, templateable map[string]string) (map[string]string, error) {
	if len(templateable) == 0 {
		return nil, nil
	}
	templated := make(map[string]string, len(templateable))
	for k, v := range templateable {
		tv, err := t.Apply(v)
		if err != nil {
			return nil, err
		}
		templated[k] = tv
	}
	return templated, nil
}

// getTimeFromTemplate applies the given template, and parses the result as
// seconds since the Unix epoch. It returns nil if the template is empty.
func getTimeFromTemplate(t *tmpl.Template, s string) (*v1.Time, error) {
	if s == "" {
		return nil, nil
	}
	epoch, err := t.Apply(s)
	if err != nil {
		return nil, err
	}

	seconds, err := strconv.ParseInt(epoch, 10, 64)
	if err != nil {
		return nil, err
	}
	return &v1.Time{Time: time.Unix(seconds, 0)}, nil
}

func validateMainPath(path string) error {
	// if the path is empty, it's probably fine as ko will use the default value
	if path == "" {
		return nil
	}
	if path != "." && path != ".." &&
		!strings.HasPrefix(path, "./") &&
		!strings.HasPrefix(path, "../") {
		return errInvalidMainPath
	}
	// paths sure can have dots in them, but if the path ends in .go, it's probably a file that one misunderstood as a valid value
	if strings.HasSuffix(path, ".go") {
		return errInvalidMainGoPath
	}
	return nil
}

// copyImage copies src to every dst, and returns the digest it copied.
//
// The source is fetched once, and pushed to every dst in parallel, only
// uploading what each repository is missing.
func copyImage(ctx stdctx.Context, src string, dsts []string) (string, error) {
	// Parsed from its name, so a digest reference is fetched by digest, and
	// the fetched manifest is verified against it.
	srcRef, err := name.ParseReference(src)
	if err != nil {
		return "", fmt.Errorf("could not parse %q: %w", src, err)
	}
	refs := make([]name.Reference, 0, len(dsts))
	for _, dst := range dsts {
		ref, err := name.NewTag(dst)
		if err != nil {
			return "", fmt.Errorf("could not parse %q: %w", dst, err)
		}
		refs = append(refs, ref)
	}

	desc, err := remote.Get(srcRef, remote.WithContext(ctx), remote.WithAuthFromKeychain(keychain))
	if err != nil {
		return "", fmt.Errorf("could not fetch %q: %w", src, err)
	}
	todo := make(map[name.Reference]remote.Taggable, len(refs))
	for _, ref := range refs {
		todo[ref] = desc
	}
	log.WithField("src", src).
		WithField("dsts", dsts).
		Info("copying manifest")
	if err := remote.MultiWrite(todo, remote.WithContext(ctx), remote.WithAuthFromKeychain(keychain)); err != nil {
		return "", fmt.Errorf("could not copy %q: %w", src, err)
	}
	return desc.Digest.String(), nil
}

func makeArtifact(id, name, digest string) *artifact.Artifact {
	name = digestFreeReference(name)
	art := &artifact.Artifact{
		Type:  artifact.DockerManifest,
		Name:  name,
		Path:  name,
		Extra: map[string]any{},
	}
	if id != "" {
		art.Extra[artifact.ExtraID] = id
	}
	if digest != "" {
		art.Extra[artifact.ExtraDigest] = digest
	}
	return art
}

func digestFreeReference(ref string) string {
	if name, _, ok := strings.CutLast(ref, "@"); ok {
		return name
	}
	return ref
}
