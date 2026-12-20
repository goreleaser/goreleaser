package cask

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"text/template"

	"github.com/caarlos0/log"
	"github.com/gobwas/glob"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/client"
	"github.com/goreleaser/goreleaser/v2/internal/commitauthor"
	"github.com/goreleaser/goreleaser/v2/internal/deprecate"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/summary"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

const brewConfigExtra = "BrewCaskConfig"

// ErrMultipleArchivesSameOS happens when the config yields multiple archives
// for linux or windows.
var ErrMultipleArchivesSameOS = errors.New("one tap can handle only one archive of an OS/Arch combination. Consider using ids in the homebrew_casks section")

// ErrNoArchivesFound happens when 0 archives are found.
type ErrNoArchivesFound struct {
	ids []string
}

func (e ErrNoArchivesFound) Error() string {
	return fmt.Sprintf("no linux/macos archives found matching goos=[darwin linux] goarch=[amd64 arm64] ids=%v", e.ids)
}

// Pipe for brew deployment.
type Pipe struct{}

func (Pipe) String() string        { return "homebrew cask" }
func (Pipe) ContinueOnError() bool { return true }
func (Pipe) Skip(ctx *context.Context) bool {
	return skips.Any(ctx, skips.Homebrew) || len(ctx.Config.Casks) == 0
}

func (Pipe) Default(ctx *context.Context) error {
	for i := range ctx.Config.Casks {
		brew := &ctx.Config.Casks[i]

		brew.CommitAuthor = commitauthor.Default(brew.CommitAuthor)

		if brew.CommitMessageTemplate == "" {
			brew.CommitMessageTemplate = "Brew cask update for {{ .ProjectName }} version {{ .Tag }}"
		}
		if brew.Name == "" {
			brew.Name = ctx.Config.ProjectName
		}
		if brew.Directory == "" {
			brew.Directory = "Casks"
		}
		if brew.Directory != "Casks" {
			log.Warnf("%q might not work properly for your end users, for reference, the default is \"Casks\"", brew.Directory)
		}
		if brew.Binary != "" {
			deprecate.Notice(ctx, "homebrew_casks.binary")
			brew.Binaries = append(brew.Binaries, brew.Binary)
		}
		if len(brew.Binaries) == 0 || brew.Binaries[0] == "" {
			brew.Binaries = []string{brew.Name}
		}
		if isGenerateCompletionsConfigured(brew.GenerateCompletionsFromExecutable) && brew.GenerateCompletionsFromExecutable.Executable == "" {
			brew.GenerateCompletionsFromExecutable.Executable = brew.Binaries[0]
		}
		if brew.Manpage != "" {
			deprecate.Notice(ctx, "homebrew_casks.manpage")
			brew.Manpages = append(brew.Manpages, brew.Manpage)
		}
		if brew.URL.Verified != "" {
			deprecate.Notice(ctx, "homebrew_casks.url.verified")
		}
		if brew.Hooks.Pre.Install != "" {
			deprecate.Notice(ctx, "homebrew_casks.hooks.pre.install")
		}
		if brew.Hooks.Pre.Uninstall != "" {
			deprecate.Notice(ctx, "homebrew_casks.hooks.pre.uninstall")
		}
		if brew.Hooks.Post.Install != "" {
			deprecate.Notice(ctx, "homebrew_casks.hooks.post.install")
		}
		if brew.Hooks.Post.Uninstall != "" {
			deprecate.Notice(ctx, "homebrew_casks.hooks.post.uninstall")
		}
		for _, conflict := range brew.Conflicts {
			if conflict.Formula != "" {
				deprecate.Notice(ctx, "homebrew_casks.conflicts.formula")
				break
			}
		}
	}

	return nil
}

func (Pipe) Run(ctx *context.Context) error {
	cli, err := client.NewReleaseClient(ctx)
	if err != nil {
		return err
	}

	return runAll(ctx, cli)
}

// Publish brew cask.
func (Pipe) Publish(ctx *context.Context) error {
	cli, err := client.New(ctx)
	if err != nil {
		return err
	}
	return publishAll(ctx, cli)
}

func runAll(ctx *context.Context, cli client.ReleaseURLTemplater) error {
	// even if one of them is skipped, we still go through all of them, and
	// return the skips all at once in the end.
	skips := pipe.SkipMemento{}
	for _, brew := range ctx.Config.Casks {
		err := doRun(ctx, brew, cli)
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

func publishAll(ctx *context.Context, cli client.Client) error {
	// even if one of them skips, we run them all, and then show return the skips all at once.
	// this is needed so we actually create the `dist/foo.rb` file, which is useful for debugging.
	skips := pipe.SkipMemento{}
	for _, cask := range ctx.Artifacts.Filter(artifact.ByType(artifact.BrewCask)).List() {
		err := doPublish(ctx, cask, cli)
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

func doPublish(ctx *context.Context, cask *artifact.Artifact, cl client.Client) error {
	brew := artifact.MustExtra[config.HomebrewCask](*cask, brewConfigExtra)
	if strings.TrimSpace(brew.SkipUpload) == "true" {
		return pipe.Skip("brew.skip_upload is set")
	}

	if strings.TrimSpace(brew.SkipUpload) == "auto" && ctx.Semver.Prerelease != "" {
		return pipe.Skip("prerelease detected with 'auto' upload, skipping homebrew publish")
	}

	repo := client.RepoFromRef(brew.Repository)

	gpath := buildCaskPath(brew.Directory, cask.Name)

	msg, err := tmpl.New(ctx).Apply(brew.CommitMessageTemplate)
	if err != nil {
		return err
	}

	author, err := commitauthor.Get(ctx, brew.CommitAuthor)
	if err != nil {
		return err
	}

	content, err := os.ReadFile(cask.Path)
	if err != nil {
		return err
	}

	if brew.Repository.Git.URL != "" {
		if err := client.NewGitUploadClient(repo.Branch).
			CreateFile(ctx, author, repo, content, gpath, msg); err != nil {
			return err
		}
		summary.Appendf("Updated homebrew cask `%s` in `%s`", cask.Name, cmp.Or(repo.String(), brew.Repository.Git.URL))
		return nil
	}

	cl, err = client.NewIfToken(ctx, cl, brew.Repository.Token)
	if err != nil {
		return err
	}

	base := client.Repo{
		Name:   brew.Repository.PullRequest.Base.Name,
		Owner:  brew.Repository.PullRequest.Base.Owner,
		Branch: brew.Repository.PullRequest.Base.Branch,
	}

	// try to sync branch
	fscli, ok := cl.(client.ForkSyncer)
	if ok && brew.Repository.PullRequest.Enabled {
		if err := fscli.SyncFork(ctx, repo, base); err != nil {
			log.WithError(err).Warn("could not sync fork")
		}
	}

	if err := cl.CreateFile(ctx, author, repo, content, gpath, msg); err != nil {
		return err
	}

	if !brew.Repository.PullRequest.Enabled {
		log.Debug("homebrew_casks.pull_request disabled")
		summary.Appendf("Updated homebrew cask `%s` in `%s`", cask.Name, repo.String())
		return nil
	}

	log.Info("homebrew_casks.pull_request enabled, creating a PR")
	prcl, err := client.NewIfToken(ctx, cl, brew.Repository.PullRequest.Token)
	if err != nil {
		return err
	}
	pcl, ok := prcl.(client.PullRequestOpener)
	if !ok {
		return errors.New("client does not support pull requests")
	}

	url, err := pcl.OpenPullRequest(ctx, base, repo, msg, brew.Repository.PullRequest.Draft)
	if err != nil {
		return err
	}
	if url != "" {
		summary.Appendf("Opened pull request to `%s` (homebrew cask `%s`): %s", cmp.Or(base.String(), repo.String()), cask.Name, url)
	}
	return nil
}

func doRun(ctx *context.Context, brew config.HomebrewCask, cl client.ReleaseURLTemplater) error {
	if brew.Repository.Name == "" {
		return pipe.Skip("homebrew_casks.repository.name is not set")
	}

	filters := []artifact.Filter{
		artifact.ByGooses("darwin", "linux"),
		artifact.ByGoarches("amd64", "arm64", "all"),
		artifact.Or(
			artifact.And(
				artifact.Not(artifact.ByFormats("gz")),
				artifact.ByType(artifact.UploadableArchive),
			),
			artifact.ByType(artifact.UploadableBinary),
		),
		artifact.OnlyReplacingUnibins,
	}
	if len(brew.IDs) > 0 {
		filters = append(filters, artifact.ByIDs(brew.IDs...))
	}

	archives := ctx.Artifacts.Filter(artifact.And(filters...)).List()
	if len(archives) == 0 {
		return ErrNoArchivesFound{
			ids: brew.IDs,
		}
	}

	if err := tmpl.New(ctx).ApplyAll(
		&brew.Name,
		&brew.SkipUpload,
		&brew.Completions.Bash,
		&brew.Completions.Zsh,
		&brew.Completions.Fish,
		&brew.SkipUpload,
	); err != nil {
		return err
	}

	if err := tmpl.New(ctx).ApplySlice(&brew.Binaries); err != nil {
		return err
	}

	if err := tmpl.New(ctx).ApplySlice(&brew.Manpages); err != nil {
		return err
	}

	manpages, err := compileManpages(brew, archives)
	if err != nil {
		return err
	}
	brew.Manpages = manpages

	if err := tmpl.New(ctx).ApplyAll(
		&brew.Hooks.Pre.Install,
		&brew.Hooks.Pre.Uninstall,
		&brew.Hooks.Post.Install,
		&brew.Hooks.Post.Uninstall,
	); err != nil {
		return err
	}

	ref, err := client.TemplateRef(tmpl.New(ctx).Apply, brew.Repository)
	if err != nil {
		return err
	}
	brew.Repository = ref

	content, err := buildCask(ctx, brew, cl, archives)
	if err != nil {
		return err
	}

	filename := caskNameFor(brew.Name) + ".rb"
	path := filepath.Join(ctx.Config.Dist, "homebrew", brew.Directory, filename)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}

	log.WithField("cask", path).Info("writing")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil { //nolint:gosec
		return fmt.Errorf("failed to write homebrew cask: %w", err)
	}

	ctx.Artifacts.Add(&artifact.Artifact{
		Name: filename,
		Path: path,
		Type: artifact.BrewCask,
		Extra: map[string]any{
			brewConfigExtra: brew,
		},
	})

	return nil
}

func buildCaskPath(folder, filename string) string {
	return path.Join(folder, filename)
}

func buildCask(ctx *context.Context, brew config.HomebrewCask, client client.ReleaseURLTemplater, artifacts []*artifact.Artifact) (string, error) {
	data, err := dataFor(ctx, brew, client, artifacts)
	if err != nil {
		return "", err
	}
	return doBuildCask(ctx, data)
}

func doBuildCask(ctx *context.Context, data templateData) (string, error) {
	t := template.New("cask.rb")
	var err error
	t, err = t.Funcs(map[string]any{
		"split": split,
		"include": func(name string, data any) (string, error) {
			buf := bytes.NewBuffer(nil)
			if err := t.ExecuteTemplate(buf, name, data); err != nil {
				return "", err
			}
			return buf.String(), nil
		},
		"indent": func(spaces int, v string) string {
			pad := strings.Repeat(" ", spaces)
			return pad + strings.ReplaceAll(v, "\n", "\n"+pad)
		},
		"uninstall":           uninstallString,
		"zap":                 zapString,
		"flight":              flightString,
		"conflicts":           conflictsString,
		"depends":             dependsString,
		"generateCompletions": generateCompletionsString,
		"rubyString": func(v string) (string, error) {
			return rubyString(ctx, v)
		},
	}).ParseFS(templates, "templates/*.rb")
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := t.Execute(&out, data); err != nil {
		return "", err
	}

	content, err := tmpl.New(ctx).WithExtraFields(caskTokens).Apply(out.String())
	if err != nil {
		return "", err
	}
	out.Reset()

	// Sanitize the template output and get rid of trailing whitespace.
	var (
		r  = strings.NewReader(content)
		s  = bufio.NewScanner(r)
		el = false
	)
	for s.Scan() {
		l := strings.TrimRight(s.Text(), " ")
		if strings.TrimSpace(l) == "" {
			if !el {
				_ = out.WriteByte('\n')
				el = true
			}
		} else {
			_, _ = out.WriteString(l)
			_ = out.WriteByte('\n')
			el = false
		}
	}
	if err := s.Err(); err != nil {
		return "", err
	}

	return out.String(), nil
}

func rubyString(ctx *context.Context, v string) (string, error) {
	v, err := tmpl.New(ctx).Apply(v)
	if err != nil {
		return "", err
	}
	v = strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		"\n", `\n`,
		"\r", `\r`,
		"\t", `\t`,
		// #{expr}, #$global, #@ivar and #@@cvar all interpolate.
		"#{", `\#{`,
		"#$", `\#$`,
		"#@", `\#@`,
	).Replace(v)
	return `"` + v + `"`, nil
}

func dataFor(ctx *context.Context, cfg config.HomebrewCask, cl client.ReleaseURLTemplater, artifacts []*artifact.Artifact) (templateData, error) {
	slices.SortFunc(cfg.Dependencies, func(a, b config.HomebrewCaskDependency) int {
		return compareDependencyNames(cmp.Or(a.Cask, a.Formula), cmp.Or(b.Cask, b.Formula))
	})
	result := templateData{
		HomebrewCask: cfg,
		Name:         caskNameFor(cfg.Name),
		Version:      ctx.Version,
	}

	platformCounts := map[string]int{}
	formatCounts := map[artifact.Type]int{}
	for _, art := range artifacts {
		sum, err := art.Checksum("sha256")
		if err != nil {
			return result, err
		}

		if cfg.URL.Template == "" {
			url, err := cl.ReleaseURLTemplate(ctx)
			if err != nil {
				return result, err
			}
			cfg.URL.Template = url
		}

		url := downloadURL{
			Using:     cfg.URL.Using,
			Cookies:   cfg.URL.Cookies,
			Referer:   cfg.URL.Referer,
			Headers:   cfg.URL.Headers,
			UserAgent: cfg.URL.UserAgent,
			Data:      cfg.URL.Data,
		}

		url.Download, err = tmpl.New(ctx).WithArtifact(art).Apply(cfg.URL.Template)
		if err != nil {
			return result, err
		}
		url.Download = strings.ReplaceAll(url.Download, ctx.Version, "#{version}")

		pkg := releasePackage{
			URL:    url,
			SHA256: sum,
			OS:     art.Goos,
			Arch:   art.Goarch,
		}

		if art.Type == artifact.UploadableBinary {
			pkg.Binary = artifact.MustExtra[string](*art, artifact.ExtraBinary)
			pkg.Name = art.Name
		} else {
			pkg.Binaries = artifact.ExtraOr(*art, string(artifact.ExtraBinaries), []string{})
			pkg.CaskBins = cfg.Binaries
			pkg.WrappedIn = artifact.ExtraOr(*art, string(artifact.ExtraWrappedIn), "")
			pkg.Wrapped = wrappedArtifactSources(cfg, pkg.Binaries)
		}

		formatCounts[art.Type]++
		platformCounts[pkg.OS+pkg.Arch]++

		switch pkg.OS {
		case "darwin":
			result.MacOSPackages = append(result.MacOSPackages, pkg)
		case "linux":
			result.LinuxPackages = append(result.LinuxPackages, pkg)
		}
	}

	for _, v := range platformCounts {
		if v > 1 {
			return result, ErrMultipleArchivesSameOS
		}
	}

	result.HasOnlyAmd64MacOsPkg = len(result.MacOSPackages) == 1 && result.MacOSPackages[0].Arch == "amd64"
	result.HasOnlyBinaryPkgs = len(formatCounts) == 1 && formatCounts[artifact.UploadableBinary] > 0
	result.HasMixedPackageTypes = formatCounts[artifact.UploadableArchive] > 0 && formatCounts[artifact.UploadableBinary] > 0
	result.SingleMacOSArch = singleArch(result.MacOSPackages)
	result.SingleLinuxArch = singleArch(result.LinuxPackages)

	slices.SortStableFunc(result.LinuxPackages, compareByArch)
	slices.SortStableFunc(result.MacOSPackages, compareByArch)
	return result, nil
}

func wrappedArtifactSources(cfg config.HomebrewCask, binaries []string) []string {
	seen := map[string]bool{}
	result := make([]string, 0, len(binaries))
	add := func(source string) {
		if source == "" || seen[source] {
			return
		}
		seen[source] = true
		result = append(result, source)
	}
	for _, binary := range binaries {
		add(binary)
	}
	for _, manpage := range cfg.Manpages {
		add(manpage)
	}
	add(cfg.Completions.Bash)
	add(cfg.Completions.Fish)
	add(cfg.Completions.Zsh)
	return result
}

// archStanzaRank orders packages so the generated `on_*` blocks come out in
// Homebrew's canonical stanza order, which puts arm before intel:
//
//	ON_SYSTEM_METHODS_STANZA_ORDER = [:arm, :intel, ...]
//
// (Homebrew/rubocops/cask/constants/stanza.rb). Sorting the arch strings
// alphabetically put amd64 first, so every generated Cask emitted `on_intel`
// before `on_arm` and tripped Cask/StanzaOrder.
func archStanzaRank(arch string) int {
	switch arch {
	case "all":
		return 0
	case "arm64":
		return 1
	case "amd64":
		return 2
	default:
		return 3
	}
}

// singleArch returns the arch of the single, non-universal package in pkgs,
// or an empty string when there are none, multiple, or only universal ("all")
// ones.
func singleArch(pkgs []releasePackage) string {
	if len(pkgs) != 1 || pkgs[0].Arch == "all" {
		return ""
	}
	return pkgs[0].Arch
}

func compareByArch(a, b releasePackage) int {
	if c := cmp.Compare(archStanzaRank(a.Arch), archStanzaRank(b.Arch)); c != 0 {
		return c
	}
	return cmp.Compare(a.Arch, b.Arch)
}

func caskNameFor(name string) string {
	return strings.ToLower(strings.ReplaceAll(name, " ", "-"))
}

func compileManpages(brew config.HomebrewCask, archives []*artifact.Artifact) ([]string, error) {
	allManpages := []string{}
	extraFiles := artifact.ExtraOr(*archives[0], artifact.ExtraFiles, []string{})
	for _, archive := range archives {
		if !slices.Equal(extraFiles, artifact.ExtraOr(*archive, artifact.ExtraFiles, []string{})) {
			log.Warn("archives have different extra_files, manpage matching will not work")
			return brew.Manpages, nil
		}
	}

	for _, man := range brew.Manpages {
		g, err := glob.Compile(man, '/')
		if err != nil {
			return nil, err
		}
		for _, f := range extraFiles {
			if g.Match(f) {
				allManpages = append(allManpages, f)
			}
		}
	}

	slices.Sort(allManpages)
	allManpages = slices.Compact(allManpages)

	if len(allManpages) == 0 && len(brew.Manpages) > 0 {
		log.Warnf("no manpages matched the configured globs; configured manpages: %v", brew.Manpages)
	}
	return allManpages, nil
}
