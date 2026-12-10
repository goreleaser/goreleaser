// Package nix creates nix packages.
package nix

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/client"
	"github.com/goreleaser/goreleaser/v2/internal/commitauthor"
	"github.com/goreleaser/goreleaser/v2/internal/experimental"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/redact"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/summary"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

const nixConfigExtra = "NixConfig"

// ErrMultipleArchivesSamePlatform happens when the config yields multiple
// archives for the same platform.
var ErrMultipleArchivesSamePlatform = errors.New("one nixpkg can handle only one archive of each OS/Arch combination")

// ErrBinaryNamesDiffer happens when raw binaries (archives.formats=binary) have
// different names across platforms and no custom install script is set: the
// generated install script uses a single name for every platform.
var ErrBinaryNamesDiffer = errors.New("one nixpkg needs the same binary name on every platform, set nix.install to handle different names")

// ErrBinaryScriptDiffers happens when nix.install, nix.extra_install or
// nix.post_install renders differently for the raw binaries
// (archives.formats=binary) of one package, e.g. with {{ .Binary }}: the
// package has a single script for every platform.
var ErrBinaryScriptDiffers = errors.New("one nixpkg has a single script for every platform, so it must render the same for every binary: use $src, or check the system in the script")

type errNoArchivesFound struct {
	goamd64 string
	ids     []string
}

func (e errNoArchivesFound) Error() string {
	return fmt.Sprintf("no archives found matching goos=[darwin linux] goarch=[amd64 arm arm64 386] goarm=[6 7] goamd64=%s ids=%v", e.goamd64, e.ids)
}

var (
	errNoRepoName     = pipe.Skip("repository name is not set")
	errSkipUpload     = pipe.Skip("nix.skip_upload is set")
	errSkipUploadAuto = pipe.Skip("nix.skip_upload is set to 'auto', and current version is a pre-release")
	errInvalidLicense = errors.New("nix.license is invalid")
)

// New returns a pipe to be used in the publish phase.
func New() Pipe {
	return Pipe{realHasher}
}

type Pipe struct {
	hasher fileHasher
}

func (Pipe) String() string        { return "nixpkgs" }
func (Pipe) ContinueOnError() bool { return true }

func (p Pipe) Skip(ctx *context.Context) bool {
	return skips.Any(ctx, skips.Nix) || len(ctx.Config.Nix) == 0
}

func (Pipe) Default(ctx *context.Context) error {
	for i := range ctx.Config.Nix {
		nix := &ctx.Config.Nix[i]

		nix.CommitAuthor = commitauthor.Default(nix.CommitAuthor)

		if nix.CommitMessageTemplate == "" {
			nix.CommitMessageTemplate = "{{ .ProjectName }}: {{ .PreviousTag }} -> {{ .Tag }}"
		}
		if nix.Name == "" {
			nix.Name = ctx.Config.ProjectName
		}
		if nix.Goamd64 == "" {
			nix.Goamd64 = "v1"
		}
		if nix.License != "" && !slices.Contains(validLicenses, nix.License) {
			return fmt.Errorf("%w: %s", errInvalidLicense, nix.License)
		}
	}

	return nil
}

func (p Pipe) Run(ctx *context.Context) error {
	cli, err := client.NewReleaseClient(ctx)
	if err != nil {
		return err
	}

	return p.runAll(ctx, cli)
}

// Publish .
func (p Pipe) Publish(ctx *context.Context) error {
	cli, err := client.New(ctx)
	if err != nil {
		return err
	}
	return p.publishAll(ctx, cli)
}

func (p Pipe) runAll(ctx *context.Context, cli client.ReleaseURLTemplater) error {
	// even if one of them is skipped, we still go through all of them, and
	// return the skips all at once in the end.
	skips := pipe.SkipMemento{}
	for _, nix := range ctx.Config.Nix {
		err := p.doRun(ctx, nix, cli)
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

func (p Pipe) publishAll(ctx *context.Context, cli client.Client) error {
	skips := pipe.SkipMemento{}
	for _, nix := range ctx.Artifacts.Filter(artifact.ByType(artifact.Nixpkg)).List() {
		err := doPublish(ctx, p.hasher, cli, nix)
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

func (p Pipe) doRun(ctx *context.Context, nix config.Nix, cl client.ReleaseURLTemplater) error {
	if nix.Repository.Name == "" {
		return errNoRepoName
	}

	tp := tmpl.New(ctx)

	err := tp.ApplyAll(
		&nix.Name,
		&nix.SkipUpload,
		&nix.Homepage,
		&nix.Description,
		&nix.Path,
		&nix.MainProgram,
	)
	if err != nil {
		return err
	}

	nix.Repository, err = client.TemplateRef(tmpl.New(ctx).Apply, nix.Repository)
	if err != nil {
		return err
	}

	if nix.Path == "" {
		nix.Path = path.Join("pkgs", nix.Name, "default.nix")
	}

	path := filepath.Join(ctx.Config.Dist, "nix", nix.Path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}

	content, err := preparePkg(ctx, nix, cl, p.hasher)
	if err != nil {
		return err
	}

	log.WithField("nixpkg", path).Info("writing")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil { //nolint:gosec
		return fmt.Errorf("failed to write nixpkg: %w", err)
	}

	if fmt := nix.Formatter; fmt != "" {
		format(ctx, fmt, path)
	}

	ctx.Artifacts.Add(&artifact.Artifact{
		Name: filepath.Base(path),
		Path: path,
		Type: artifact.Nixpkg,
		Extra: map[string]any{
			nixConfigExtra: nix,
		},
	})

	return nil
}

func format(ctx *context.Context, fmt, path string) bool {
	switch fmt {
	case "alejandra", "nixfmt":
		cmd := exec.CommandContext(ctx, fmt, path)
		redactEnv := slices.Concat(cmd.Environ(), ctx.Env.Strings())
		out, err := cmd.CombinedOutput()
		if err != nil {
			log.WithField("output", redact.String(string(out), redactEnv)).
				WithField("formatter", fmt).
				WithField("path", redact.String(path, redactEnv)).
				Warn("could not format")
			return false
		}
		log.WithField("formatter", fmt).
			WithField("path", redact.String(path, redactEnv)).
			Info("formatted")
		return true
	default:
		log.Warn("invalid nix formatter: " + fmt)
		return false
	}
}

func formatContent(ctx *context.Context, formatter, content string) (string, error) {
	file, err := os.CreateTemp("", "goreleaser-nix-*.nix")
	if err != nil {
		return "", fmt.Errorf("create temporary nixpkg: %w", err)
	}
	path := file.Name()
	defer func() { _ = os.Remove(path) }()

	if _, err := file.WriteString(content); err != nil {
		_ = file.Close()
		return "", fmt.Errorf("write temporary nixpkg: %w", err)
	}
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("close temporary nixpkg: %w", err)
	}

	if !format(ctx, formatter, path) {
		return content, nil
	}

	bts, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read temporary nixpkg: %w", err)
	}
	return string(bts), nil
}

func preparePkg(
	ctx *context.Context,
	nix config.Nix,
	cli client.ReleaseURLTemplater,
	hasher fileHasher,
) (string, error) {
	filters := []artifact.Filter{
		artifact.ByGooses("darwin", "linux"),
		artifact.Or(
			artifact.And(
				artifact.ByGoarch("amd64"),
				artifact.ByGoamd64(nix.Goamd64),
			),
			artifact.And(
				artifact.ByGoarch("arm"),
				artifact.Or(
					artifact.ByGoarm("6"),
					artifact.ByGoarm("7"),
				),
			),
			artifact.ByGoarch("arm64"),
			artifact.ByGoarch("386"),
			artifact.ByGoarch("all"),
		),
		artifact.Or(
			artifact.And(
				artifact.Not(artifact.ByFormats("gz")),
				artifact.ByType(artifact.UploadableArchive),
			),
			artifact.ByType(artifact.UploadableBinary),
		),
		artifact.OnlyReplacingUnibins,
	}
	if len(nix.IDs) > 0 {
		filters = append(filters, artifact.ByIDs(nix.IDs...))
	}

	archives := preferArchives(ctx.Artifacts.Filter(artifact.And(filters...)).List())
	if len(archives) == 0 {
		return "", errNoArchivesFound{
			goamd64: nix.Goamd64,
			ids:     nix.IDs,
		}
	}

	binary := archives[0].Type == artifact.UploadableBinary

	defaultURL := nix.URLTemplate == ""
	if defaultURL {
		url, err := cli.ReleaseURLTemplate(ctx)
		if err != nil {
			return "", err
		}
		nix.URLTemplate = url
	}

	if binary {
		// Dependency names may be templates. Render them before they are used
		// in the install lines, which the final template pass leaves as they
		// are for raw binaries.
		nix.Dependencies = slices.Clone(nix.Dependencies)
		for i := range nix.Dependencies {
			name, err := tmpl.New(ctx).Apply(nix.Dependencies[i].Name)
			if err != nil {
				return "", err
			}
			nix.Dependencies[i].Name = name
		}
	}

	installs, err := installs(ctx, nix, archives)
	if err != nil {
		return "", err
	}

	postInstall, err := postInstall(ctx, nix, archives)
	if err != nil {
		return "", err
	}
	if binary {
		installs = keepTrailingSpaces(installs)
		postInstall = keepTrailingSpaces(postInstall)
	}

	inputs := []string{"installShellFiles"}
	dependencies := depNames(nix.Dependencies)
	if len(dependencies) > 0 {
		// makeWrapper writes a shell script that runs the program from a
		// path in double quotes, unescaped: the shell would expand a `$` in a
		// raw binary's name. makeBinaryWrapper keeps the path literal.
		wrapper := "makeWrapper"
		if binary {
			wrapper = "makeBinaryWrapper"
		}
		inputs = append(inputs, wrapper)
		dependencies = append(dependencies, wrapper)
	}

	var dynamicallyLinked bool
	for _, arch := range archives {
		if arch.Format() == "zip" {
			inputs = append(inputs, "unzip")
			dependencies = append(dependencies, "unzip")
		}
		if !dynamicallyLinked && artifact.ExtraOr(*arch, artifact.ExtranDynLink, false) {
			dynamicallyLinked = true
		}
	}

	inputs = slices.Compact(slices.Sorted(slices.Values(inputs)))
	dependencies = slices.Compact(slices.Sorted(slices.Values(dependencies)))

	data := templateData{
		Name:              nix.Name,
		Version:           ctx.Version,
		Install:           installs,
		PostInstall:       postInstall,
		Archives:          map[string]Archive{},
		SourceRoots:       map[string]string{},
		Description:       nix.Description,
		Homepage:          nix.Homepage,
		License:           nix.License,
		MainProgram:       nix.MainProgram,
		Inputs:            inputs,
		Dependencies:      dependencies,
		DynamicallyLinked: dynamicallyLinked,
		Binary:            binary,
	}

	platforms := map[string]bool{}
	for _, art := range archives {
		sha, err := hasher.Hash(art.Path)
		if err != nil {
			return "", err
		}
		urlTmpl := tmpl.New(ctx).WithArtifact(art)
		if defaultURL && binary {
			// The default release URL inserts the asset name as is: escape a
			// raw binary's, or e.g. a `#` would start a fragment. Archive
			// names are left as they were.
			urlTmpl = urlTmpl.WithExtraFields(tmpl.Fields{"ArtifactName": escapePath(art.Name)})
		}
		downloadURL, err := urlTmpl.Apply(nix.URLTemplate)
		if err != nil {
			return "", err
		}
		archive := Archive{
			URL: downloadURL,
			Sha: sha,
		}

		for _, key := range platformKeys(art) {
			if _, ok := data.Archives[key]; ok {
				return "", ErrMultipleArchivesSamePlatform
			}
			if !binary {
				folder := cmp.Or(artifact.ExtraOr(*art, artifact.ExtraWrappedIn, ""), ".")
				data.SourceRoots[key] = folder
			}
			data.Archives[key] = archive
			plat := goosToPlatform[key]
			if plat == "" {
				return "", errors.New("invalid platform: " + key)
			}
			platforms[plat] = true
		}
	}

	if roots := slices.Compact(slices.Collect(maps.Values(data.SourceRoots))); len(roots) == 1 {
		data.SourceRoot = roots[0]
	}
	data.Platforms = slices.Sorted(maps.Keys(platforms))

	return doBuildPkg(ctx, data)
}

// preferArchives drops every raw binary when at least one archive is selected,
// so configs that also publish raw binaries keep yielding the package built
// from their archives. Raw binaries are used only when there is no archive.
func preferArchives(arts []*artifact.Artifact) []*artifact.Artifact {
	if !slices.ContainsFunc(arts, func(art *artifact.Artifact) bool {
		return art.Type == artifact.UploadableArchive
	}) {
		return arts
	}
	return slices.DeleteFunc(arts, func(art *artifact.Artifact) bool {
		return art.Type == artifact.UploadableBinary
	})
}

// platformKeys returns the platforms an artifact provides, as goos+goarch+goarm.
// An ARM artifact without goarm (e.g. built by zig) targets the default GOARM,
// as in artifact.ByGoarm.
func platformKeys(art *artifact.Artifact) []string {
	var keys []string
	for _, goarch := range expandGoarch(art.Goarch) {
		goarm := art.Goarm
		if goarch == "arm" && goarm == "" {
			goarm = experimental.DefaultGOARM()
		}
		keys = append(keys, art.Goos+goarch+goarm)
	}
	return keys
}

func expandGoarch(goarch string) []string {
	if goarch == "all" {
		return []string{"amd64", "arm64"}
	}
	return []string{goarch}
}

var goosToPlatform = map[string]string{
	"linuxamd64":  "x86_64-linux",
	"linuxarm64":  "aarch64-linux",
	"linuxarm6":   "armv6l-linux",
	"linuxarm7":   "armv7l-linux",
	"linux386":    "i686-linux",
	"darwinamd64": "x86_64-darwin",
	"darwinarm64": "aarch64-darwin",
}

func doPublish(ctx *context.Context, hasher fileHasher, cl client.Client, pkg *artifact.Artifact) error {
	nix := artifact.MustExtra[config.Nix](*pkg, nixConfigExtra)
	if strings.TrimSpace(nix.SkipUpload) == "true" {
		return errSkipUpload
	}

	if strings.TrimSpace(nix.SkipUpload) == "auto" && ctx.Semver.Prerelease != "" {
		return errSkipUploadAuto
	}

	repo := client.RepoFromRef(nix.Repository)

	gpath := nix.Path

	msg, err := tmpl.New(ctx).Apply(nix.CommitMessageTemplate)
	if err != nil {
		return err
	}

	author, err := commitauthor.Get(ctx, nix.CommitAuthor)
	if err != nil {
		return err
	}

	content, err := preparePkg(ctx, nix, cl, hasher)
	if err != nil {
		return err
	}
	if fmt := nix.Formatter; fmt != "" {
		content, err = formatContent(ctx, fmt, content)
		if err != nil {
			return err
		}
	}

	if nix.Repository.Git.URL != "" {
		if err := client.NewGitUploadClient(repo.Branch).
			CreateFile(ctx, author, repo, []byte(content), gpath, msg); err != nil {
			return err
		}
		summary.Appendf("Updated nixpkg `%s` in `%s`", pkg.Name, cmp.Or(repo.String(), nix.Repository.Git.URL))
		return nil
	}

	cl, err = client.NewIfToken(ctx, cl, nix.Repository.Token)
	if err != nil {
		return err
	}

	base := client.Repo{
		Name:   nix.Repository.PullRequest.Base.Name,
		Owner:  nix.Repository.PullRequest.Base.Owner,
		Branch: nix.Repository.PullRequest.Base.Branch,
	}

	// try to sync branch
	fscli, ok := cl.(client.ForkSyncer)
	if ok && nix.Repository.PullRequest.Enabled {
		if err := fscli.SyncFork(ctx, repo, base); err != nil {
			log.WithError(err).Warn("could not sync fork")
		}
	}

	if err := cl.CreateFile(ctx, author, repo, []byte(content), gpath, msg); err != nil {
		return err
	}

	if !nix.Repository.PullRequest.Enabled {
		log.Debug("nix.pull_request disabled")
		summary.Appendf("Updated nixpkg `%s` in `%s`", pkg.Name, repo.String())
		return nil
	}

	log.Info("nix.pull_request enabled, creating a PR")
	prcl, err := client.NewIfToken(ctx, cl, nix.Repository.PullRequest.Token)
	if err != nil {
		return err
	}
	pcl, ok := prcl.(client.PullRequestOpener)
	if !ok {
		return errors.New("client does not support pull requests")
	}

	url, err := pcl.OpenPullRequest(ctx, base, repo, msg, nix.Repository.PullRequest.Draft)
	if err != nil {
		return err
	}
	if url != "" {
		summary.Appendf("Opened pull request to `%s` (nixpkg `%s`): %s", cmp.Or(base.String(), repo.String()), pkg.Name, url)
	}
	return nil
}

func doBuildPkg(ctx *context.Context, data templateData) (string, error) {
	t, err := template.
		New(data.Name).
		Funcs(template.FuncMap{
			"nixString": nixString,
		}).
		Parse(string(pkgTmpl))
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := t.Execute(&out, data); err != nil {
		return "", err
	}

	content, err := tmpl.New(ctx).Apply(out.String())
	if err != nil {
		return "", err
	}
	out.Reset()

	// Sanitize the template output and get rid of trailing whitespace.
	var (
		r = strings.NewReader(content)
		s = bufio.NewScanner(r)
	)
	for s.Scan() {
		l := strings.TrimRight(s.Text(), " ")
		_, _ = out.WriteString(l)
		_ = out.WriteByte('\n')
	}
	if err := s.Err(); err != nil {
		return "", err
	}

	return out.String(), nil
}

func postInstall(ctx *context.Context, nix config.Nix, arts []*artifact.Artifact) ([]string, error) {
	applied, err := applyScript(ctx, "post_install", nix.PostInstall, arts)
	if err != nil {
		return nil, err
	}
	lines := scriptLines(arts[0], applied)
	if arts[0].Type == artifact.UploadableBinary && allIndented(lines) {
		// Nix strips the indentation that all the lines of an indented
		// string share, which would change a script whose lines all start
		// with spaces. A first line without indentation keeps it. In the
		// install phase, the runHook lines already do.
		lines = append([]string{postInstallAnchor}, lines...)
	}
	return lines, nil
}

// postInstallAnchor is a no-op shell comment, see postInstall.
const postInstallAnchor = "# keeps the indentation of the lines below"

// allIndented reports whether there are lines and every non-blank one starts
// with a space.
func allIndented(lines []string) bool {
	for _, line := range lines {
		if !isBlank(line) && !strings.HasPrefix(line, " ") {
			return false
		}
	}
	return len(lines) > 0
}

// installs returns the install script, which must hold for all the artifacts.
func installs(ctx *context.Context, nix config.Nix, arts []*artifact.Artifact) ([]string, error) {
	art := arts[0]

	extraInstall, err := applyScript(ctx, "extra_install", nix.ExtraInstall, arts)
	if err != nil {
		return nil, err
	}

	install, err := applyScript(ctx, "install", nix.Install, arts)
	if err != nil {
		return nil, err
	}
	if install != "" {
		return append(scriptLines(art, install), scriptLines(art, extraInstall)...), nil
	}

	result := []string{"mkdir -p $out/bin"}
	switch art.Type {
	case artifact.UploadableBinary:
		bin, err := binaryName(arts)
		if err != nil {
			return nil, err
		}
		word, err := shellWord(bin)
		if err != nil {
			return nil, err
		}
		for _, format := range binInstallFormats(nix, true) {
			result = append(result, fmt.Sprintf(format, word))
		}
	default:
		// Archive binaries are inserted as is, as before.
		binInstallFormat := binInstallFormats(nix, false)
		for _, bin := range artifact.MustExtra[[]string](*art, artifact.ExtraBinaries) {
			for _, format := range binInstallFormat {
				result = append(result, fmt.Sprintf(format, bin))
			}
		}
	}

	log.WithField("install", strings.Join(result, " ")).
		Info("guessing install")

	return append(result, scriptLines(art, extraInstall)...), nil
}

// applyScript applies a script template. The package has one script for every
// platform: archives keep applying it with the first artifact, as before, but
// raw binaries may differ per platform (e.g. their names), and their order is
// not stable, so the script must render the same lines with each of them. The
// lines are returned as scriptLines gives them, so that an install script that
// renders blank for one artifact is blank for all.
func applyScript(ctx *context.Context, field, script string, arts []*artifact.Artifact) (string, error) {
	first, err := tmpl.New(ctx).WithArtifact(arts[0]).Apply(script)
	if err != nil || arts[0].Type != artifact.UploadableBinary {
		return first, err
	}
	lines := scriptLines(arts[0], first)
	for _, art := range arts[1:] {
		applied, err := tmpl.New(ctx).WithArtifact(art).Apply(script)
		if err != nil {
			return "", err
		}
		if !slices.Equal(scriptLines(art, applied), lines) {
			return "", fmt.Errorf("%w: nix.%s renders differently for %s and %s", ErrBinaryScriptDiffers, field, arts[0].Name, art.Name)
		}
	}
	return strings.Join(lines, "\n"), nil
}

// binaryName returns the name shared by all the raw binaries. The artifact
// order is not stable, so differing names are an error rather than picking one.
// Several binaries on one platform are reported first: nix.install cannot
// handle them, so they must not be reported as differing names.
func binaryName(arts []*artifact.Artifact) (string, error) {
	set := map[string]bool{}
	platforms := map[string]bool{}
	for _, art := range arts {
		for _, key := range platformKeys(art) {
			if platforms[key] {
				return "", ErrMultipleArchivesSamePlatform
			}
			platforms[key] = true
		}
		// builds.binary may include a directory, e.g. `bin/foo`, written with
		// the separators of the host that runs the release.
		set[filepath.Base(artifact.MustExtra[string](*art, artifact.ExtraBinary))] = true
	}
	names := slices.Sorted(maps.Keys(set))
	if len(names) > 1 {
		return "", fmt.Errorf("%w: %s", ErrBinaryNamesDiffer, strings.Join(names, ", "))
	}
	return names[0], nil
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_.,:/@%+=-]+$`)

// shellWord returns s as a single shell word, for an install script inside a
// nix indented string (installPhase). Names that need no quoting are unchanged.
// Line breaks are rejected: nix strips the indentation that follows them.
func shellWord(s string) (string, error) {
	if shellSafe.MatchString(s) {
		return s, nil
	}
	if strings.ContainsAny(s, "\r\n") {
		return "", fmt.Errorf("nix: binary name %q contains a line break", s)
	}
	quoted := `"` + strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		"$", `\$`,
		"`", "\\`",
	).Replace(s) + `"`
	// In a nix indented string, '' ends the string and ${ interpolates.
	// Every $ is now preceded by \, so no ' comes before an escaped ${.
	return strings.NewReplacer("''", "'''", "${", "''${").Replace(quoted), nil
}

const (
	// archiveInstallFormat copies a binary extracted from an archive.
	archiveInstallFormat = "cp -vr ./%[1]s $out/bin/%[1]s"
	// binaryInstallFormat installs a raw binary (archives.formats=binary),
	// which nix does not unpack and fetches without the executable bit.
	binaryInstallFormat = "install -m755 $src $out/bin/%[1]s"
)

func binInstallFormats(nix config.Nix, binary bool) []string {
	formats := []string{archiveInstallFormat}
	if binary {
		formats = []string{binaryInstallFormat}
	}
	if len(nix.Dependencies) == 0 {
		return formats
	}
	var deps, linuxDeps, darwinDeps []string

	for _, dep := range nix.Dependencies {
		switch dep.OS {
		case "darwin":
			darwinDeps = append(darwinDeps, dep.Name)
		case "linux":
			linuxDeps = append(linuxDeps, dep.Name)
		default:
			deps = append(deps, dep.Name)
		}
	}

	var depStrings []string

	if len(darwinDeps) > 0 {
		depStrings = append(depStrings, fmt.Sprintf("lib.optionals stdenvNoCC.isDarwin [ %s ]", strings.Join(darwinDeps, " ")))
	}
	if len(linuxDeps) > 0 {
		depStrings = append(depStrings, fmt.Sprintf("lib.optionals stdenvNoCC.isLinux [ %s ]", strings.Join(linuxDeps, " ")))
	}
	if len(deps) > 0 {
		depStrings = append(depStrings, fmt.Sprintf("[ %s ]", strings.Join(deps, " ")))
	}

	depString := strings.Join(depStrings, " ++ ")
	wrap := "wrapProgram $out/bin/%[1]s --prefix PATH : ${lib.makeBinPath (" + depString + ")}"
	if binary && len(deps) == 0 {
		// With only OS-specific dependencies, the path is empty on the other
		// OS, which makeBinaryWrapper rejects: wrap only when it is not.
		wrap = `if [ -n "${lib.makeBinPath (` + depString + `)}" ]; then ` + wrap + "; fi"
	}
	return append(formats, wrap)
}

// scriptLines splits a rendered script into the lines of the package. Archive
// packages trim every line and drop blank ones, as before. Raw-binary packages
// keep every byte of the script, e.g. of a heredoc, and drop only the blank
// lines around it, so that a blank script has no lines.
func scriptLines(art *artifact.Artifact, s string) []string {
	if art.Type != artifact.UploadableBinary {
		return split(s)
	}
	lines := strings.Split(s, "\n")
	start, end := 0, len(lines)
	for start < end && isBlank(lines[start]) {
		start++
	}
	for end > start && isBlank(lines[end-1]) {
		end--
	}
	if start == end {
		return nil
	}
	return lines[start:end]
}

func isBlank(line string) bool {
	return strings.TrimSpace(line) == ""
}

// keepTrailingSpaces ends a raw-binary script line that ends in whitespace with
// an empty nix interpolation, so that doBuildPkg, which trims trailing spaces,
// keeps them, and so does an editor that trims the generated file. The
// interpolation follows whitespace, so a `$` before it cannot turn it into the
// `$${` escape.
func keepTrailingSpaces(lines []string) []string {
	result := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimRight(line, " \t\r") != line {
			line += `${""}`
		}
		result = append(result, line)
	}
	return result
}

func split(s string) []string {
	var result []string
	for line := range strings.SplitSeq(strings.TrimSpace(s), "\n") {
		line := strings.TrimSpace(line)
		if line == "" {
			continue
		}
		result = append(result, line)
	}
	return result
}

// escapePath escapes each segment of a URL path, keeping the separators: on
// GitLab, an asset name may contain slashes, which are part of its path.
func escapePath(s string) string {
	segments := strings.Split(s, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return strings.Join(segments, "/")
}

func nixString(s string) string {
	return `"` + strings.NewReplacer(
		"\\", "\\\\",
		"\"", "\\\"",
		"${", "\\${",
		"\n", "\\n",
		"\r", "\\r",
		"\t", "\\t",
	).Replace(s) + `"`
}

func depNames(deps []config.NixDependency) []string {
	var result []string
	for _, dep := range deps {
		result = append(result, dep.Name)
	}
	return result
}

type fileHasher interface {
	Hash(name string) (string, error)
}

// nixBase32Alphabet is nix's own base32 alphabet: it drops e, o, u and t.
const nixBase32Alphabet = "0123456789abcdfghijklmnpqrsvwxyz"

// nixBase32 renders a hash the way nix does, reading the bit groups from the
// end backwards. See printHash32 in nix's libutil/hash.cc.
func nixBase32(h []byte) string {
	n := (len(h)*8-1)/5 + 1
	out := make([]byte, n)
	for k := range n {
		b := (n - 1 - k) * 5
		i, j := b/8, b%8
		c := h[i] >> j
		if i+1 < len(h) {
			c |= h[i+1] << (8 - j)
		}
		out[k] = nixBase32Alphabet[c&0x1f]
	}
	return string(out)
}

var realHasher fileHasher = goHasher{}

// goHasher reproduces `nix-hash --type sha256 --flat --base32`, which is
// simply the sha256 of the file rendered in nix's base32, so that users do not
// need nix installed to publish a nix package.
type goHasher struct{}

func (goHasher) Hash(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", fmt.Errorf("could not hash file: %s: %w", name, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("could not hash file: %s: %w", name, err)
	}
	return nixBase32(h.Sum(nil)), nil
}
