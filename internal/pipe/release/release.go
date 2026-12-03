package release

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/client"
	"github.com/goreleaser/goreleaser/v2/internal/extrafiles"
	"github.com/goreleaser/goreleaser/v2/internal/git"
	"github.com/goreleaser/goreleaser/v2/internal/pipe"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/packslip"
	"github.com/goreleaser/goreleaser/v2/internal/semerrgroup"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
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

type packslipPublishFunc func(ctx *context.Context, entries []packslip.ActiveEntry, uploads []*artifact.Artifact) ([]*artifact.Artifact, error)

func doPublish(ctx *context.Context, cl client.Client) error {
	return doPublishWithPackslip(ctx, cl, packslip.Publish)
}

func doPublishWithPackslip(ctx *context.Context, cl client.Client, publishPackslip packslipPublishFunc) error {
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

	var (
		packslipActive               bool
		packslipBypassedBeforeCreate bool
		plannedExtras                []*artifact.Artifact
		plannedUploads               []*artifact.Artifact
	)

	if len(ctx.Config.Packslips) > 0 && !ctx.Snapshot && !skips.Any(ctx, skips.Publish, skips.Packslip) {
		skipUpload, err := tmpl.New(ctx).Bool(ctx.Config.Release.SkipUpload)
		if err != nil || skipUpload {
			packslipBypassedBeforeCreate = true
		} else {
			entries, err := packslip.ResolveActive(ctx)
			if err != nil {
				return err
			}
			if len(entries) > 0 {
				packslipActive = true
				plannedExtras, plannedUploads, err = planReleaseUploads(ctx)
				if err != nil {
					return err
				}
				bundles, err := publishPackslip(ctx, entries, plannedUploads)
				if err != nil {
					return err
				}
				plannedUploads = append(plannedUploads, bundles...)
			}
		}
	}

	releaseID, err := cl.CreateRelease(ctx, body.String())
	if err != nil {
		return err
	}

	if !packslipActive {
		skipUpload, err := tmpl.New(ctx).Bool(ctx.Config.Release.SkipUpload)
		if err != nil {
			return err
		}
		if !skipUpload && packslipBypassedBeforeCreate {
			enabled, err := packslip.Enabled(ctx)
			if err != nil {
				return err
			}
			if enabled {
				skipUpload = true
			}
		}
		if skipUpload {
			if err := cl.PublishRelease(ctx, releaseID); err != nil {
				return err
			}
			addReleaseSummary(ctx, 0)
			return pipe.Skip("release.skip_upload is set")
		}
	}

	var uploadable []*artifact.Artifact
	if packslipActive {
		for _, extra := range plannedExtras {
			ctx.Artifacts.Add(extra)
		}
		uploadable = plannedUploads
	} else {
		extraFiles, err := extrafiles.Find(ctx, ctx.Config.Release.ExtraFiles)
		if err != nil {
			return err
		}

		for name, path := range extraFiles {
			if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("failed to upload %s: %w", name, err)
			}
			ctx.Artifacts.Add(&artifact.Artifact{
				Name: name,
				Path: path,
				Type: artifact.UploadableFile,
			})
		}

		uploadable = ctx.Artifacts.Filter(releaseUploadFilter(ctx)).List()
	}

	g := semerrgroup.New(ctx.Parallelism)
	for _, a := range uploadable {
		g.Go(func() error {
			log.WithField("name", a.Name).
				Info("uploading to release")
			if err := cl.Upload(ctx, releaseID, a); err != nil {
				return fmt.Errorf("failed to upload %s: %w", a.Name, err)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}

	if err := cl.PublishRelease(ctx, releaseID); err != nil {
		return err
	}
	addReleaseSummary(ctx, len(uploadable))
	return nil
}

func releaseUploadFilter(ctx *context.Context) artifact.Filter {
	types := artifact.ReleaseUploadableTypes()
	if ctx.Config.Release.IncludeMeta {
		types = append(types, artifact.Metadata)
	}
	return artifact.And(
		artifact.ByTypes(types...),
		artifact.ByIDs(ctx.Config.Release.IDs...),
	)
}

func planReleaseUploads(ctx *context.Context) (plannedExtras, plannedUploads []*artifact.Artifact, err error) {
	registered := ctx.Artifacts.Filter(releaseUploadFilter(ctx)).List()

	extraFiles, err := extrafiles.FindAll(ctx, ctx.Config.Release.ExtraFiles)
	if err != nil {
		return nil, nil, err
	}

	tmpExtras := artifact.New()
	for _, entry := range extraFiles {
		if _, err := os.Stat(entry.Path); errors.Is(err, fs.ErrNotExist) {
			return nil, nil, fmt.Errorf("failed to upload %s: %w", entry.Name, err)
		}
		tmpExtras.Add(&artifact.Artifact{
			Name: entry.Name,
			Path: entry.Path,
			Type: artifact.UploadableFile,
		})
	}

	byName := make(map[string]*artifact.Artifact, len(registered))
	plannedUploads = make([]*artifact.Artifact, 0, len(registered)+len(extraFiles))
	for _, a := range registered {
		if prev, ok := byName[a.Name]; ok {
			same, err := samePhysicalFile(prev.Path, a.Path)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to check duplicate upload %q: %w", a.Name, err)
			}
			if same {
				continue
			}
			return nil, nil, fmt.Errorf("multiple files have the same upload name %q", a.Name)
		}
		byName[a.Name] = a
		plannedUploads = append(plannedUploads, a)
	}

	for _, extra := range tmpExtras.List() {
		if prev, ok := byName[extra.Name]; ok {
			same, err := samePhysicalFile(prev.Path, extra.Path)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to check duplicate upload %q: %w", extra.Name, err)
			}
			if same {
				continue
			}
			return nil, nil, fmt.Errorf("multiple files have the same upload name %q", extra.Name)
		}
		byName[extra.Name] = extra
		plannedExtras = append(plannedExtras, extra)
		plannedUploads = append(plannedUploads, extra)
	}

	return plannedExtras, plannedUploads, nil
}

func samePhysicalFile(a, b string) (bool, error) {
	ia, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	ib, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	return os.SameFile(ia, ib), nil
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
