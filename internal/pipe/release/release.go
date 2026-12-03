package release

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/client"
	"github.com/goreleaser/goreleaser/v2/internal/extrafiles"
	"github.com/goreleaser/goreleaser/v2/internal/gio"
	"github.com/goreleaser/goreleaser/v2/internal/git"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/semerrgroup"
	"github.com/goreleaser/goreleaser/v2/internal/summary"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

// ErrMultipleReleases indicates that multiple releases are defined. ATM only one of them is allowed.
// See https://github.com/goreleaser/goreleaser/pull/809
var ErrMultipleReleases = errors.New("multiple releases are defined. Only one is allowed")

// Pipe for github release.
type Pipe struct{}

func (Pipe) String() string { return "scm releases" }

func (Pipe) Skip(ctx *context.Context) (bool, error) {
	return tmpl.New(ctx).Bool(ctx.Config.Release.Disable)
}

// Default sets the pipe defaults.
func (p Pipe) Default(ctx *context.Context) error {
	if b, _ := p.Skip(ctx); b {
		return pipe.Skip("release is disabled")
	}
	numOfReleases := 0
	if ctx.Config.Release.GitHub.String() != "" {
		numOfReleases++
	}
	if ctx.Config.Release.GitLab.String() != "" {
		numOfReleases++
	}
	if ctx.Config.Release.Gitea.String() != "" {
		numOfReleases++
	}
	if numOfReleases > 1 {
		return ErrMultipleReleases
	}

	if ctx.Config.Release.NameTemplate == "" {
		ctx.Config.Release.NameTemplate = "{{.Tag}}"
	}

	switch ctx.TokenType {
	case context.TokenTypeGitLab:
		if err := setupGitLab(ctx); err != nil {
			return err
		}
	case context.TokenTypeGitea:
		if err := setupGitea(ctx); err != nil {
			return err
		}
	default:
		// We keep github as default for now
		if err := setupGitHub(ctx); err != nil {
			return err
		}
	}

	// Check if we have to check the git tag for an indicator to mark as pre release
	switch ctx.Config.Release.Prerelease {
	case "auto":
		if ctx.Semver.Prerelease != "" {
			ctx.PreRelease = true
		}
		log.Debugf("pre-release was detected for tag %s: %v", ctx.Git.CurrentTag, ctx.PreRelease)
	case "true":
		ctx.PreRelease = true
	}
	log.Debugf("pre-release for tag %s set to %v", ctx.Git.CurrentTag, ctx.PreRelease)

	return nil
}

func getRepository(ctx *context.Context) (config.Repo, error) {
	repo, err := git.ExtractRepoFromConfig(ctx)
	if err != nil {
		return config.Repo{}, err
	}
	if err := repo.CheckSCM(); err != nil {
		return config.Repo{}, err
	}
	return repo, nil
}

// Publish the release.
func (Pipe) Publish(ctx *context.Context) error {
	c, err := releaseClient(ctx)
	if err != nil {
		return err
	}
	if err := doPublish(ctx, c); err != nil {
		return err
	}
	if !ctx.Config.Release.Draft {
		log.WithField("url", ctx.ReleaseURL).
			Info("release published")
	}
	return nil
}

// releaseClient creates the SCM client for the release, honoring a custom token
// set on the release repository, if any.
func releaseClient(ctx *context.Context) (client.Client, error) {
	repo := releaseRepo(ctx)
	return client.NewIfToken(ctx, nil, repo.Token)
}

func releaseRepo(ctx *context.Context) config.Repo {
	switch ctx.TokenType {
	case context.TokenTypeGitLab:
		return ctx.Config.Release.GitLab
	case context.TokenTypeGitea:
		return ctx.Config.Release.Gitea
	default:
		return ctx.Config.Release.GitHub
	}
}

func doPublish(ctx *context.Context, client client.Client) error {
	log.WithField("tag", ctx.Git.CurrentTag).
		WithField("repo", releaseRepo(ctx).String()).
		Info("releasing")
	if err := ctx.Artifacts.Refresh(); err != nil {
		return err
	}
	body, err := describeBody(ctx)
	if err != nil {
		return err
	}
	releaseID, err := client.CreateRelease(ctx, body.String())
	if err != nil {
		return err
	}

	skipUpload, err := tmpl.New(ctx).Bool(ctx.Config.Release.SkipUpload)
	if err != nil {
		return err
	}
	if skipUpload {
		if err := client.PublishRelease(ctx, releaseID); err != nil {
			return err
		}
		addReleaseSummary(ctx, 0)
		return pipe.Skip("release.skip_upload is set")
	}

	types := artifact.ReleaseUploadableTypes()
	if ctx.Config.Release.IncludeMeta {
		types = append(types, artifact.Metadata)
	}
	filters := artifact.And(
		artifact.ByTypes(types...),
		artifact.ByIDs(ctx.Config.Release.IDs...),
	)

	// a broad glob can match a file that an earlier pipe already registered
	// for upload, such as the checksums, a signature or a packslip manifest in
	// dist. Uploading it again under its own name would be rejected by the
	// forge.
	registered := ctx.Artifacts.Filter(filters).List()

	// a glob with a name_template must match a single file. The packslip
	// manifests are new next to the files such a glob used to match, so they
	// do not make it ambiguous. Every other registered file still counts, as
	// it always did: leaving those out as well could leave nothing to upload
	// under that name.
	var manifests []string
	for _, a := range registered {
		if a.Type == artifact.UploadableFile && a.ID() == artifact.PackslipID {
			manifests = append(manifests, a.Path)
		}
	}

	extraFiles, err := extrafiles.FindExcept(ctx, ctx.Config.Release.ExtraFiles, manifests)
	if err != nil {
		return err
	}
	extraFiles, err = extrafiles.UploadNames(extraFiles)
	if err != nil {
		return err
	}

	for name, path := range extraFiles {
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("failed to upload %s: %w", name, err)
		}
		if slices.ContainsFunc(registered, func(a *artifact.Artifact) bool {
			return a.Name == name && gio.SamePath(a.Path, path)
		}) {
			log.WithField("name", name).
				Debug("extra file is already registered for upload, skipping")
			continue
		}
		ctx.Artifacts.Add(&artifact.Artifact{
			Name: name,
			Path: path,
			Type: artifact.UploadableFile,
		})
	}

	g := semerrgroup.New(ctx.Parallelism)
	uploadable := ctx.Artifacts.Filter(filters).List()
	for _, artifact := range uploadable {
		g.Go(func() error {
			log.WithField("name", artifact.Name).
				Info("uploading to release")
			if err := client.Upload(ctx, releaseID, artifact); err != nil {
				return fmt.Errorf("failed to upload %s: %w", artifact.Name, err)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}

	if err := client.PublishRelease(ctx, releaseID); err != nil {
		return err
	}
	addReleaseSummary(ctx, len(uploadable))
	return nil
}

// addReleaseSummary records the release in the run summary.
func addReleaseSummary(ctx *context.Context, assets int) {
	if client.IsDraftRelease(ctx) {
		// a draft release is created but never published, so reporting it as
		// "published" would be misleading.
		return
	}
	var detail string
	switch assets {
	case 0:
		detail = "no assets"
	case 1:
		detail = "1 asset"
	default:
		detail = fmt.Sprintf("%d assets", assets)
	}
	msg := fmt.Sprintf("Published %s to %s with %s", ctx.Version, releaseTarget(ctx), detail)
	if ctx.ReleaseURL != "" {
		msg += ": " + ctx.ReleaseURL
	}
	summary.Append(msg)
}

func releaseTarget(ctx *context.Context) string {
	switch ctx.TokenType {
	case context.TokenTypeGitLab:
		return "GitLab"
	case context.TokenTypeGitea:
		return "Gitea"
	default:
		return "GitHub"
	}
}
