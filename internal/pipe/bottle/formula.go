package bottle

import (
	"bufio"
	"bytes"
	"cmp"
	"embed"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/builders/base"
	"github.com/goreleaser/goreleaser/v2/internal/builders/golang"
	"github.com/goreleaser/goreleaser/v2/internal/builders/golang/gomain"
	"github.com/goreleaser/goreleaser/v2/internal/client"
	"github.com/goreleaser/goreleaser/v2/internal/commitauthor"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/summary"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

//go:embed templates
var formulaTemplate embed.FS

// ErrNoSourceArchive happens when the source archive is not enabled: the
// formula's url must point at it so --build-from-source works.
var ErrNoSourceArchive = errors.New("the source archive is required to build from source: set `source.enabled: true`")

// Formula generates and publishes the formula that pours the bottles built by
// [Archive].
type Formula struct{}

func (Formula) String() string        { return "homebrew bottle formula" }
func (Formula) ContinueOnError() bool { return true }
func (Formula) Skip(ctx *context.Context) bool {
	return skips.Any(ctx, skips.Homebrew) || len(ctx.Config.HomebrewBottles) == 0
}

func (Formula) Run(ctx *context.Context) error {
	cli, err := client.NewReleaseClient(ctx)
	if err != nil {
		return err
	}
	for _, cfg := range ctx.Config.HomebrewBottles {
		if err := doRun(ctx, cfg, cli); err != nil {
			return err
		}
	}
	return nil
}

func (Formula) Publish(ctx *context.Context) error {
	cli, err := client.New(ctx)
	if err != nil {
		return err
	}
	skips := pipe.SkipMemento{}
	for _, formula := range ctx.Artifacts.Filter(artifact.ByType(artifact.HomebrewBottleFormula)).List() {
		err := doPublish(ctx, formula, cli)
		if err != nil && pipe.IsSkip(err) {
			skips.Remember(err)
			continue
		}
		if err != nil {
			return err
		}
	}
	return skips.Evaluate()
}

type bottleData struct {
	// Key is the bottle tag with its colon, padded so the digests line up
	// the way brew audit expects.
	Key    string
	SHA256 string
}

type templateData struct {
	Class        string
	Desc         string
	Homepage     string
	Version      string
	License      string
	SourceURL    string
	SourceSHA256 string
	RootURL      string
	Rebuild      int
	Bottles      []bottleData
	Dependencies []config.HomebrewDependency
	Conflicts    []string
	CustomBlock  []string
	Install      []string
	PostInstall  []string
	Caveats      []string
	Service      []string
	Tests        []string
}

func doRun(ctx *context.Context, cfg config.HomebrewBottle, cl client.ReleaseURLTemplater) error {
	ref, err := client.TemplateRef(tmpl.New(ctx).Apply, cfg.Repository)
	if err != nil {
		return err
	}
	cfg.Repository = ref
	if cfg.Repository.Name == "" && cfg.Repository.Git.URL == "" {
		return pipe.Skip("homebrew_bottles.repository.name is not set")
	}
	if cfg.SkipUpload, err = tmpl.New(ctx).Apply(cfg.SkipUpload); err != nil {
		return err
	}

	if cfg.Bottles.GitHubPackages, err = packagesRepo(ctx, cfg); err != nil {
		return err
	}

	content, err := buildFormula(ctx, cfg, cl)
	if err != nil {
		return err
	}

	filename := cfg.Name + ".rb"
	dst := filepath.Join(ctx.Config.Dist, "homebrew_bottles", cfg.Directory, filename)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	log.WithField("formula", dst).Info("writing")
	if err := os.WriteFile(dst, []byte(content), 0o644); err != nil { //nolint:gosec
		return fmt.Errorf("failed to write homebrew formula: %w", err)
	}
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:  filename,
		Path:  dst,
		Type:  artifact.HomebrewBottleFormula,
		Extra: map[string]any{extraConfig: cfg},
	})
	return nil
}

func buildFormula(ctx *context.Context, cfg config.HomebrewBottle, cl client.ReleaseURLTemplater) (string, error) {
	return buildFormulaRebuild(ctx, cfg, cl, 0)
}

// buildFormulaRebuild renders cfg's formula for the given bottle rebuild.
func buildFormulaRebuild(ctx *context.Context, cfg config.HomebrewBottle, cl client.ReleaseURLTemplater, rebuild int) (string, error) {
	data, err := dataFor(ctx, cfg, cl)
	if err != nil {
		return "", err
	}
	data.Rebuild = rebuild
	return render(data)
}

func dataFor(ctx *context.Context, cfg config.HomebrewBottle, cl client.ReleaseURLTemplater) (templateData, error) {
	var data templateData
	urlTemplate := cfg.URLTemplate
	if urlTemplate == "" {
		u, err := cl.ReleaseURLTemplate(ctx)
		if err != nil {
			return data, err
		}
		urlTemplate = u
	}

	sources := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableSourceArchive)).List()
	if len(sources) == 0 {
		return data, ErrNoSourceArchive
	}
	source := sources[0]
	sourceURL, err := tmpl.New(ctx).WithArtifact(source).Apply(urlTemplate)
	if err != nil {
		return data, err
	}
	sourceSum, err := source.Checksum("sha256")
	if err != nil {
		return data, err
	}

	bottles := bottlesOf(ctx, cfg)
	if len(bottles) == 0 {
		return data, ErrNoBinaries
	}

	var rootURL string
	if cfg.Bottles.GitHubPackages != "" {
		// Homebrew fetches these bottles from GitHub Packages by checksum,
		// so where the release keeps them does not matter.
		rootURL = "https://" + packagesRegistry + "/v2/" + cfg.Bottles.GitHubPackages
	}
	for _, b := range bottles {
		if cfg.Bottles.GitHubPackages == "" {
			u, err := tmpl.New(ctx).WithArtifact(b).Apply(urlTemplate)
			if err != nil {
				return data, err
			}
			root, ok := strings.CutSuffix(u, "/"+b.Name)
			if !ok {
				return data, fmt.Errorf("url_template must end in the artifact name, got %q", u)
			}
			if rootURL != "" && root != rootURL {
				return data, fmt.Errorf("bottles resolve to different root URLs: %q and %q", rootURL, root)
			}
			rootURL = root
		}
		sum, err := b.Checksum("sha256")
		if err != nil {
			return data, err
		}
		data.Bottles = append(data.Bottles, bottleData{
			Key:    artifact.MustExtra[string](*b, extraTag) + ":",
			SHA256: sum,
		})
	}

	width := 0
	for _, b := range data.Bottles {
		width = max(width, len(b.Key))
	}
	for i := range data.Bottles {
		data.Bottles[i].Key = fmt.Sprintf("%-*s", width, data.Bottles[i].Key)
	}

	install, err := installFor(ctx, cfg)
	if err != nil {
		return data, err
	}

	deps := slices.Clone(cfg.Dependencies)
	if !slices.ContainsFunc(deps, func(d config.HomebrewDependency) bool { return d.Name == "go" }) && cfg.Install == "" {
		deps = append(deps, config.HomebrewDependency{Name: "go", Type: "build"})
	}
	slices.SortStableFunc(deps, func(a, b config.HomebrewDependency) int {
		if c := cmp.Compare(depPriority(a.Type), depPriority(b.Type)); c != 0 {
			return c
		}
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})

	t := tmpl.New(ctx)
	apply := func(s string) ([]string, error) {
		out, err := t.Apply(s)
		return split(out), err
	}
	desc, err := t.Apply(cfg.Description)
	if err != nil {
		return data, err
	}
	homepage, err := t.Apply(cfg.Homepage)
	if err != nil {
		return data, err
	}
	data = templateData{
		Class:        formulaClass(cfg.Name),
		Desc:         desc,
		Homepage:     homepage,
		Version:      explicitVersion(sourceURL, ctx.Version),
		License:      cfg.License,
		SourceURL:    sourceURL,
		SourceSHA256: sourceSum,
		RootURL:      rootURL,
		Bottles:      data.Bottles,
		Dependencies: deps,
		Conflicts:    cfg.Conflicts,
		Install:      install,
	}
	for dst, src := range map[*[]string]string{
		&data.CustomBlock: cfg.CustomBlock,
		&data.PostInstall: cfg.PostInstall,
		&data.Caveats:     cfg.Caveats,
		&data.Service:     cfg.Service,
		&data.Tests:       cfg.Test,
	} {
		if *dst, err = apply(src); err != nil {
			return data, err
		}
	}
	return data, nil
}

// explicitVersion returns the version the formula has to state, or "" when
// Homebrew scans exactly that version from the source URL, which brew audit
// flags as redundant. Homebrew reads the version from the URL with its own
// parsers, which can pick a different number (a date in the file name, a
// tag in the path), so the version is left out only when they agree. The
// parsers changed in Homebrew 7.0, so both 7.0 and the older set have to
// agree: an older Homebrew that read another version would request a bottle
// file GoReleaser never uploaded.
func explicitVersion(sourceURL, version string) string {
	if plainVersion.MatchString(version) &&
		brewDetectVersion(sourceURL) == version &&
		brewDetectVersionLegacy(sourceURL) == version {
		return ""
	}
	return version
}

var plainVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+)+$`)

// bottlesOf returns cfg's bottles in the order Homebrew lists them.
func bottlesOf(ctx *context.Context, cfg config.HomebrewBottle) []*artifact.Artifact {
	bottles := ctx.Artifacts.Filter(artifact.And(
		artifact.ByType(artifact.HomebrewBottle),
		artifact.ByIDs(cfg.Name),
	)).List()
	slices.SortFunc(bottles, func(a, b *artifact.Artifact) int {
		return cmp.Compare(bottleOrder(a), bottleOrder(b))
	})
	return bottles
}

// bottleOrder sorts bottles the way Homebrew writes them: macOS ARM, macOS
// Intel, then Linux.
func bottleOrder(a *artifact.Artifact) string {
	tag := artifact.MustExtra[string](*a, extraTag)
	switch {
	case strings.HasSuffix(tag, "_linux"):
		return "2" + tag
	case strings.HasPrefix(tag, "arm64_"):
		return "0" + tag
	default:
		return "1" + tag
	}
}

// installFor returns the formula's install block, used only when building
// from source. By default it rebuilds every bottled binary with the same
// main package, ldflags and CGO setting GoReleaser used.
func installFor(ctx *context.Context, cfg config.HomebrewBottle) ([]string, error) {
	t := tmpl.New(ctx)
	extra, err := t.Apply(cfg.ExtraInstall)
	if err != nil {
		return nil, err
	}
	if cfg.Install != "" {
		install, err := t.Apply(cfg.Install)
		if err != nil {
			return nil, err
		}
		return append(split(install), split(extra)...), nil
	}

	byTag, err := binaries(ctx, cfg)
	if err != nil {
		return nil, err
	}
	// One go build per binary name, checked against every target it was
	// bottled for: the formula builds the same way on every platform.
	var names []string
	byName := map[string][]*artifact.Artifact{}
	for _, tag := range slices.Sorted(maps.Keys(byTag)) {
		for _, bin := range byTag[tag] {
			if _, ok := byName[bin.Name]; !ok {
				names = append(names, bin.Name)
			}
			byName[bin.Name] = append(byName[bin.Name], bin)
		}
	}
	var lines []string
	for _, name := range names {
		l, err := goBuildLines(ctx, cfg, byName[name])
		if err != nil {
			return nil, err
		}
		lines = append(lines, l...)
	}
	return append(lines, split(extra)...), nil
}

// buildIDs returns the ids of the builds that produced b: its own, or for a
// universal binary, each bottled slice's.
func buildIDs(b *artifact.Artifact, cfg config.HomebrewBottle) []string {
	if b.Type != artifact.UniversalBinary {
		return []string{artifact.BuildID(*b)}
	}
	var ids []string
	for _, s := range bottledSlices(b, cfg) {
		ids = append(ids, cmp.Or(s.BuildID, artifact.BuildID(*b)))
	}
	if len(ids) == 0 {
		return []string{artifact.BuildID(*b)}
	}
	return ids
}

// commandNames returns the names b was built under, without the extension:
// its own, or for a universal binary, each bottled slice's, which a
// replacing name_template does not change.
func commandNames(b *artifact.Artifact, cfg config.HomebrewBottle) []string {
	ext := artifact.ExtraOr(*b, artifact.ExtraExt, "")
	if b.Type != artifact.UniversalBinary {
		return []string{strings.TrimSuffix(b.Name, ext)}
	}
	var names []string
	for _, s := range bottledSlices(b, cfg) {
		names = append(names, strings.TrimSuffix(cmp.Or(s.Name, b.Name), ext))
	}
	if len(names) == 0 {
		return []string{strings.TrimSuffix(b.Name, ext)}
	}
	return names
}

// goBuildLines returns the go build for one binary name. bins are that
// binary's artifacts for every bottled target, all from the same build.
func goBuildLines(ctx *context.Context, cfg config.HomebrewBottle, bins []*artifact.Artifact) ([]string, error) {
	bin := bins[0]
	// The formula has one go build per binary name, so every target must
	// come from the same build: two builds can share a binary name for
	// disjoint targets with different main packages. The build is the one
	// that produced each binary or bottled universal slice, not the ExtraID
	// that selects it, which a universal binary and a multi-command build
	// set to their own.
	var ids []string
	for _, b := range bins {
		ids = append(ids, buildIDs(b, cfg)...)
	}
	id := ids[0]
	for _, other := range ids[1:] {
		if other != id {
			return nil, fmt.Errorf("binary %q comes from builds %q and %q, which a single formula cannot reproduce; set install", bin.Name, id, other)
		}
	}
	idx := slices.IndexFunc(ctx.Config.Builds, func(b config.Build) bool { return b.ID == id })
	if idx < 0 {
		return nil, fmt.Errorf("no build with id %q for binary %q; set install", id, bin.Name)
	}
	build := ctx.Config.Builds[idx]
	if build.Builder != "" && build.Builder != "go" {
		return nil, fmt.Errorf("build %q uses the %s builder; set install", id, build.Builder)
	}
	if err := checkReproducible(build); err != nil {
		return nil, err
	}

	dir := cmp.Or(build.UnproxiedDir, build.Dir)
	main := cmp.Or(build.UnproxiedMain, build.Main, ".")
	var mains map[string]string
	if strings.HasSuffix(main, "/...") {
		found, err := gomain.All(dir, main)
		if err != nil {
			return nil, fmt.Errorf("build %q: %w; set install", id, err)
		}
		mains = found
	}
	lead := leadCommand(mains)

	var targets []targetBuild
	for _, b := range bins {
		tb, err := targetBuilds(ctx, cfg, id, build, b, lead)
		if err != nil {
			return nil, err
		}
		targets = append(targets, tb...)
	}

	// Render ldflags per target the way the Go builder does: with the
	// target's binary and the environment its go build ran with, which is
	// ctx.Env, then the rendered build.env, then GOOS, GOARCH and friends.
	var ldflags string
	for i, tb := range targets {
		env := slices.Concat(ctx.Env.Strings(), tb.env, tb.target.Env())
		// Entries are rendered before joining, so one that renders empty on
		// a target leaves no stray space behind.
		rendered, err := tmpl.New(ctx).WithEnvS(env).WithArtifact(tb.bin).Slice(build.Ldflags, tmpl.NonEmpty())
		if err != nil {
			return nil, err
		}
		l := strings.Join(rendered, " ")
		if i > 0 && l != ldflags {
			return nil, fmt.Errorf("build %q renders different ldflags per target (%q and %q), which a single formula cannot reproduce; set install", id, ldflags, l)
		}
		ldflags = l
	}
	if mains != nil {
		// go build -o <file> rejects a pattern matching several packages,
		// so build the main package GoReleaser resolved for this binary:
		// the command each target was built as, which a universal binary's
		// name_template may have renamed. The output keeps the bottled name.
		var cmds []string
		for _, b := range bins {
			cmds = append(cmds, commandNames(b, cfg)...)
		}
		for _, other := range cmds[1:] {
			if other != cmds[0] {
				return nil, fmt.Errorf("binary %q is built from commands %q and %q, which a single formula cannot reproduce; set install", bin.Name, cmds[0], other)
			}
		}
		resolved, err := resolveMain(mains, main, cmds[0])
		if err != nil {
			return nil, fmt.Errorf("build %q: %w; set install", id, err)
		}
		main = resolved
	}
	if !strings.HasPrefix(main, ".") && !strings.HasPrefix(main, "/") {
		main = "./" + main
	}

	// A package-scoped value (pkg=-X ...) cannot go through
	// std_go_args(ldflags:), which puts -s -w in front of it, so go build
	// no longer sees the pattern and hands it to the linker as an argument.
	// It goes in its own -ldflags after std_go_args, as written: go build
	// applies the last -ldflags that matches a package, as it did for
	// GoReleaser's own build.
	scoped := isScopedFlag(ldflags)
	if !scoped {
		// std_go_args passes -s -w itself since Homebrew 6.0.13, so
		// passing them again only repeats them. An older Homebrew builds
		// an unstripped binary, which behaves the same.
		ldflags = stripLinkerStrip(ldflags)
	}
	var ldflagsDef []string
	if ldflags != "" {
		ldflagsDef = ldflagsLines(ldflags)
	}
	var args []string
	if ldflags != "" && !scoped {
		args = append(args, "ldflags:")
	}
	// std_go_args writes to bin/<formula name> by default.
	if bin.Name != cfg.Name {
		args = append(args, fmt.Sprintf("output: bin/%s", rubyQuote(bin.Name)))
	}
	stdArgs := "*std_go_args"
	if len(args) > 0 {
		stdArgs = fmt.Sprintf("*std_go_args(%s)", strings.Join(args, ", "))
	}
	if scoped {
		value := "ldflags"
		if len(ldflagsDef) > 1 {
			value = `ldflags.join(" ")`
		}
		stdArgs += fmt.Sprintf(`, "-ldflags=#{%s}"`, value)
	}
	cmd := fmt.Sprintf(`system "go", "build", %s, %s`, stdArgs, rubyQuote(main))

	envs := make([][]string, 0, len(targets))
	for _, tb := range targets {
		envs = append(envs, tb.env)
	}
	cgo, err := cgoEnabled(id, envs)
	if err != nil {
		return nil, err
	}
	body := []string{cmd}
	if dir != "" && path.Clean(dir) != "." {
		body = block(fmt.Sprintf("cd %s do", rubyQuote(dir)), body)
	}
	if cgo != "" {
		// with_env restores the previous value afterwards, so the setting
		// does not leak into the next binary's go build or extra_install.
		body = block(fmt.Sprintf("with_env(CGO_ENABLED: %s) do", rubyQuote(cgo)), body)
	}
	return append(ldflagsDef, body...), nil
}

// block wraps lines in a Ruby do ... end block opened by head.
func block(head string, lines []string) []string {
	out := []string{head}
	for _, l := range lines {
		out = append(out, "  "+l)
	}
	return append(out, "end")
}

// targetBuild is one go build that produced a bottled binary.
type targetBuild struct {
	bin    *artifact.Artifact // the binary that go build wrote
	target golang.Target
	env    []string // build.env, rendered as the Go builder rendered it
}

// targetBuilds returns every Go build that produced a bottled b: its own
// target for a binary, and the target of each bottled slice for a universal
// binary, whose own target is darwin_all. A slice the bottle CPU filter
// leaves out is not in any bottle, so the formula need not reproduce it.
func targetBuilds(ctx *context.Context, cfg config.HomebrewBottle, id string, build config.Build, b *artifact.Artifact, lead string) ([]targetBuild, error) {
	if b.Type != artifact.UniversalBinary {
		if b.Target == "" {
			return nil, fmt.Errorf("build %q: binary %q has no build target; set install", id, b.Name)
		}
		tb, err := newTargetBuild(ctx, build, b, b.Target, "", lead)
		if err != nil {
			return nil, fmt.Errorf("build %q: %w", id, err)
		}
		return []targetBuild{tb}, nil
	}
	var tbs []targetBuild
	for _, s := range bottledSlices(b, cfg) {
		if s.Target == "" {
			return nil, fmt.Errorf("build %q: universal binary %q does not record the target of its %s slice; set install", id, b.Name, s.Goarch)
		}
		tb, err := newTargetBuild(ctx, build, b, s.Target, s.Name, lead)
		if err != nil {
			return nil, fmt.Errorf("build %q: %w", id, err)
		}
		tbs = append(tbs, tb)
	}
	if len(tbs) == 0 {
		return nil, fmt.Errorf("build %q: universal binary %q has no bottled slice; set install", id, b.Name)
	}
	return tbs, nil
}

// newTargetBuild renders build.env for one Go build target the way the Go
// builder does: on a fresh copy of ctx.Env (base.TemplateEnv sets each rendered entry
// on the template's env, and tmpl.New shares ctx.Env, so one target's value
// would otherwise be read back by the next), with the target's build options
// (.Name, .Path, .Ext, .Target) and the fields of the binary that build
// produced. For a universal binary that is the slice, rebuilt from b, the
// target and the slice's recorded name, when there is one. When lead is set,
// the build's main matched several commands, which one go build invocation
// built together: the Go builder renders build.env and ldflags once for it,
// with the lead command's binary, so every command gets the same values.
func newTargetBuild(ctx *context.Context, build config.Build, b *artifact.Artifact, target, sliceName, lead string) (targetBuild, error) {
	parsed, err := golang.Default.Parse(target)
	if err != nil {
		return targetBuild{}, fmt.Errorf("%w; set install", err)
	}
	t := parsed.(golang.Target)
	opts, err := base.OptionsForTarget(ctx, build, parsed, artifact.ExtraOr(*b, artifact.ExtraExt, ""))
	if err != nil {
		return targetBuild{}, err
	}
	// The Go builder renders with the binary at its absolute output path,
	// next to opts.Path, before Artifacts.Add makes the stored path relative
	// to a dist inside the checkout: take the directory from opts, as
	// checkBuildElipsis does, so .ArtifactPath reads the same here.
	bin := withDir(b, filepath.Dir(opts.Path))
	if b.Type == artifact.UniversalBinary {
		// The universal binary's Extra is a copy of one slice's, so its
		// ExtraBinary names that slice. Rebuild Extra as the Go builder sets
		// it for this target, so .Binary is this slice's own.
		name := cmp.Or(sliceName, opts.Name)
		bin = &artifact.Artifact{
			Type:    artifact.Binary,
			Name:    name,
			Path:    opts.Path,
			Goos:    t.Goos,
			Goarch:  t.Goarch,
			Goamd64: t.Goamd64,
			Goarm64: t.Goarm64,
			Target:  t.Target,
			Extra: map[string]any{
				artifact.ExtraBinary:  strings.TrimSuffix(filepath.Base(name), opts.Ext),
				artifact.ExtraExt:     opts.Ext,
				artifact.ExtraID:      build.ID,
				artifact.ExtraBuilder: "go",
			},
		}
	}
	if lead != "" {
		bin = leadArtifact(bin, build.ID, lead)
	}
	env, err := base.TemplateEnv(build.Env, tmpl.New(ctx).
		WithBuildOptions(*opts).
		WithEnvS(ctx.Env.Strings()).
		WithArtifact(bin))
	if err != nil {
		return targetBuild{}, err
	}
	return targetBuild{bin: bin, target: t, env: env}, nil
}

// cgoEnabled returns the CGO_ENABLED value in the build's rendered env for
// every target, or "" when it sets none. It must be the same 0 or 1 on every
// target: the formula sets it once, and any other value lets go pick CGO for
// the source build.
func cgoEnabled(id string, envs [][]string) (string, error) {
	var cgo string
	for i, env := range envs {
		var v string
		for _, e := range env {
			if k, val, ok := strings.Cut(e, "="); ok && k == "CGO_ENABLED" {
				v = val // the last one wins, as in the build's environment.
			}
		}
		if v != "" && v != "0" && v != "1" {
			return "", fmt.Errorf("build %q renders CGO_ENABLED=%q, which is neither 0 nor 1; set install", id, v)
		}
		if i > 0 && v != cgo {
			return "", fmt.Errorf("build %q renders different CGO_ENABLED per target (%q and %q), which a single formula cannot reproduce; set install", id, cgo, v)
		}
		cgo = v
	}
	return cgo, nil
}

// isScopedFlag reports whether a go build per-package flag value starts with
// a package pattern (pattern=flags), the way cmd/go/internal/load reads it:
// after trimming spaces, any value that does not start with "-".
func isScopedFlag(v string) bool {
	v = strings.TrimSpace(v)
	return v != "" && !strings.HasPrefix(v, "-")
}

// formulaMaxLine is the line length brew audit --strict allows.
const formulaMaxLine = 118

// ldflagsLines assigns ldflags to a local variable, on one line when it fits
// in brew audit's line length and otherwise as an array with one flag (and
// its value) per line. std_go_args joins an array with spaces, so go build
// gets the same -ldflags either way.
func ldflagsLines(ldflags string) []string {
	// The install block is indented by four spaces.
	line := "ldflags = " + rubyQuote(ldflags)
	fields, ok := splitQuotedRaw(ldflags)
	if len(line)+4 <= formulaMaxLine || !ok || len(fields) < 2 {
		return []string{line}
	}
	lines := []string{"ldflags = ["}
	for i := 0; i < len(fields); i++ {
		elem := fields[i]
		// A package-scoped value starts with pattern=, then the flag.
		flag := elem
		if i == 0 && isScopedFlag(elem) {
			_, flag, _ = strings.Cut(elem, "=")
		}
		if strings.HasPrefix(flag, "-") && !strings.Contains(flag, "=") && i+1 < len(fields) && !strings.HasPrefix(fields[i+1], "-") {
			elem += " " + fields[i+1]
			i++
		}
		lines = append(lines, "  "+rubyQuote(elem)+",")
	}
	return append(lines, "]")
}

// stripLinkerStrip removes the -s and -w linker flags from ldflags, leaving
// the values of flags such as -X alone. It splits ldflags the way go build
// does (cmd/internal/quoted.Split: a quote only counts at the start of a
// field), drops only unquoted -s and -w fields, and keeps every other field
// as written, so a quoted value that contains " -w " survives. Unbalanced
// quotes are returned unchanged; go build rejects them either way.
func stripLinkerStrip(ldflags string) string {
	fields, ok := splitQuotedRaw(ldflags)
	if !ok {
		return ldflags
	}
	out := make([]string, 0, len(fields))
	for i, f := range fields {
		if (f == "-s" || f == "-w") && (i == 0 || !strings.HasPrefix(fields[i-1], "-") || fields[i-1] == "-s" || fields[i-1] == "-w") {
			continue
		}
		out = append(out, f)
	}
	return strings.Join(out, " ")
}

// splitQuotedRaw splits s into fields like cmd/internal/quoted.Split, but
// returns each field as written, quotes included.
func splitQuotedRaw(s string) ([]string, bool) {
	isSpace := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
	var fields []string
	for len(s) > 0 {
		for len(s) > 0 && isSpace(s[0]) {
			s = s[1:]
		}
		if len(s) == 0 {
			break
		}
		if q := s[0]; q == '"' || q == '\'' {
			i := strings.IndexByte(s[1:], q)
			if i < 0 {
				return nil, false
			}
			fields = append(fields, s[:i+2])
			s = s[i+2:]
			continue
		}
		i := 0
		for i < len(s) && !isSpace(s[i]) {
			i++
		}
		fields = append(fields, s[:i])
		s = s[i:]
	}
	return fields, true
}

// leadCommand returns the command whose binary the Go builder renders a
// multi-command invocation's build.env and ldflags with: the first by main
// package path, as checkBuildElipsis orders them. It is "" when the build
// has one command, which renders with its own binary.
func leadCommand(mains map[string]string) string {
	if len(mains) < 2 {
		return ""
	}
	return slices.SortedFunc(maps.Keys(mains), func(a, b string) int {
		return strings.Compare(mains[a], mains[b])
	})[0]
}

// withDir returns a copy of bin moved to dir, keeping its file name.
func withDir(bin *artifact.Artifact, dir string) *artifact.Artifact {
	a := *bin
	a.Path = filepath.Join(dir, filepath.Base(bin.Path))
	return &a
}

// leadArtifact returns bin as the lead command's binary for the same target,
// as checkBuildElipsis builds it: named for the command, next to bin, with
// the command's name as its id. bin's path must already be the absolute
// output path the Go builder wrote it to.
func leadArtifact(bin *artifact.Artifact, buildID, lead string) *artifact.Artifact {
	ext := artifact.ExtraOr(*bin, artifact.ExtraExt, "")
	a := *bin
	a.Name = lead + ext
	a.Path = filepath.Join(filepath.Dir(bin.Path), lead+ext)
	a.Extra = maps.Clone(bin.Extra)
	a.Extra[artifact.ExtraBinary] = lead
	a.Extra[artifact.ExtraID] = lead
	a.Extra[artifact.ExtraBuildID] = buildID
	return &a
}

// resolveMain returns the main package an ellipsis pattern resolved to for
// the command name, from the commands it found, keyed by name as the Go
// builder names the binaries.
func resolveMain(mains map[string]string, pattern, name string) (string, error) {
	pkg, ok := mains[name]
	if !ok {
		return "", fmt.Errorf("%q matches no main package named %q", pattern, name)
	}
	return pkg, nil
}

// checkReproducible fails when the build uses settings the default install
// block does not carry over, so a source build would silently differ from
// the bottle. The default install only reproduces main, dir, ldflags,
// CGO_ENABLED and -trimpath.
func checkReproducible(build config.Build) error {
	var unsupported []string
	for name, set := range map[string]bool{
		"tags":      len(build.Tags) > 0,
		"gcflags":   len(build.Gcflags) > 0,
		"asmflags":  len(build.Asmflags) > 0,
		"buildmode": build.Buildmode != "",
		"overrides": len(build.BuildDetailsOverrides) > 0,
		"tool":      build.Tool != "" && build.Tool != "go",
		"command":   build.Command != "" && build.Command != "build",
	} {
		if set {
			unsupported = append(unsupported, name)
		}
	}
	// std_go_args always passes -trimpath; -v and -x only print.
	if slices.ContainsFunc(build.Flags, func(f string) bool {
		return !slices.Contains([]string{"-trimpath", "-v", "-x"}, f)
	}) {
		unsupported = append(unsupported, "flags")
	}
	for _, env := range build.Env {
		if k, _, _ := strings.Cut(env, "="); k != "CGO_ENABLED" {
			unsupported = append(unsupported, "env "+k)
		}
	}
	if len(unsupported) == 0 {
		return nil
	}
	slices.Sort(unsupported)
	return fmt.Errorf("build %q sets %s, which the default install block does not reproduce; set install", build.ID, strings.Join(unsupported, ", "))
}

func render(data templateData) (string, error) {
	t, err := template.New("formula.rb").
		Funcs(template.FuncMap{"ruby": rubyQuote}).
		ParseFS(formulaTemplate, "templates/formula.rb")
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return "", err
	}
	var out strings.Builder
	s := bufio.NewScanner(&buf)
	for s.Scan() {
		out.WriteString(strings.TrimRight(s.Text(), " "))
		out.WriteByte('\n')
	}
	return out.String(), s.Err()
}

func doPublish(ctx *context.Context, formula *artifact.Artifact, cl client.Client) error {
	cfg := artifact.MustExtra[config.HomebrewBottle](*formula, extraConfig)
	switch strings.TrimSpace(cfg.SkipUpload) {
	case "true":
		return pipe.Skip("homebrew_bottles.skip_upload is set")
	case "auto":
		if ctx.Semver.Prerelease != "" {
			return pipe.Skip("prerelease detected with 'auto' upload, skipping homebrew publish")
		}
	}

	if cfg.Bottles.GitHubPackages != "" {
		// The formula points at these images, so they go up before it does.
		rebuild, err := pushBottles(ctx, cfg, pushRegistry)
		if err != nil {
			return fmt.Errorf("could not push bottles to GitHub Packages: %w", err)
		}
		if rebuild > 0 {
			content, err := buildFormulaRebuild(ctx, cfg, cl, rebuild)
			if err != nil {
				return err
			}
			if err := os.WriteFile(formula.Path, []byte(content), 0o644); err != nil { //nolint:gosec
				return fmt.Errorf("failed to write homebrew formula: %w", err)
			}
		}
	}

	repo := client.RepoFromRef(cfg.Repository)
	gpath := path.Join(cfg.Directory, formula.Name)
	msg, err := tmpl.New(ctx).Apply(cfg.CommitMessageTemplate)
	if err != nil {
		return err
	}
	author, err := commitauthor.Get(ctx, cfg.CommitAuthor)
	if err != nil {
		return err
	}
	content, err := os.ReadFile(formula.Path)
	if err != nil {
		return err
	}

	if cfg.Repository.Git.URL != "" {
		if err := client.NewGitUploadClient(repo.Branch).
			CreateFile(ctx, author, repo, content, gpath, msg); err != nil {
			return err
		}
		summary.Appendf("Updated homebrew formula `%s` in `%s`", formula.Name, cmp.Or(repo.String(), cfg.Repository.Git.URL))
		return nil
	}

	cl, err = client.NewIfToken(ctx, cl, cfg.Repository.Token)
	if err != nil {
		return err
	}
	base := client.Repo{
		Name:   cfg.Repository.PullRequest.Base.Name,
		Owner:  cfg.Repository.PullRequest.Base.Owner,
		Branch: cfg.Repository.PullRequest.Base.Branch,
	}
	if fscli, ok := cl.(client.ForkSyncer); ok && cfg.Repository.PullRequest.Enabled {
		if err := fscli.SyncFork(ctx, repo, base); err != nil {
			log.WithError(err).Warn("could not sync fork")
		}
	}
	if err := cl.CreateFile(ctx, author, repo, content, gpath, msg); err != nil {
		return err
	}
	if !cfg.Repository.PullRequest.Enabled {
		summary.Appendf("Updated homebrew formula `%s` in `%s`", formula.Name, repo.String())
		return nil
	}

	prcl, err := client.NewIfToken(ctx, cl, cfg.Repository.PullRequest.Token)
	if err != nil {
		return err
	}
	pcl, ok := prcl.(client.PullRequestOpener)
	if !ok {
		return errors.New("client does not support pull requests")
	}
	url, err := pcl.OpenPullRequest(ctx, base, repo, msg, cfg.Repository.PullRequest.Draft)
	if err != nil {
		return err
	}
	if url != "" {
		summary.Appendf("Opened pull request to `%s` (homebrew formula `%s`): %s", cmp.Or(base.String(), repo.String()), formula.Name, url)
	}
	return nil
}

// rubyQuote returns s as a double-quoted Ruby string with no interpolation.
func rubyQuote(s string) string {
	s = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`, "#{", `\#{`).Replace(s)
	return `"` + s + `"`
}

func depPriority(t string) int {
	switch t {
	case "build":
		return 0
	case "test":
		return 1
	case "recommended":
		return 3
	case "optional":
		return 4
	default:
		return 2
	}
}

func split(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// formulaClass mirrors Homebrew's Formulary.class_s.
func formulaClass(name string) string {
	var out strings.Builder
	upper := true
	name = strings.ToLower(name)
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c == '-' || c == '_' || c == '.' || c == ' ':
			upper = true
			continue
		case c == '+':
			out.WriteByte('x')
		case c == '@' && i+1 < len(name) && name[i+1] >= '0' && name[i+1] <= '9':
			out.WriteString("AT")
		case upper:
			out.WriteString(strings.ToUpper(string(c)))
		default:
			out.WriteByte(c)
		}
		upper = false
	}
	return out.String()
}
