package client

import (
	"cmp"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/caarlos0/log"
	"github.com/google/go-github/v94/github"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/changelog"
	"github.com/goreleaser/goreleaser/v2/internal/retryx"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"golang.org/x/oauth2"
)

const DefaultGitHubDownloadURL = "https://github.com"

// maxSecondaryRateLimitWait caps how long the go-github SDK will report a
// secondary rate-limit Retry-After.
const maxSecondaryRateLimitWait = 10 * time.Minute

var (
	_ Client                = &githubClient{}
	_ ReleaseNotesGenerator = &githubClient{}
	_ PullRequestOpener     = &githubClient{}
	_ ForkSyncer            = &githubClient{}
	_ ReleaseChecker        = &githubClient{}
)

type githubClient struct {
	client    *github.Client
	anonymous bool
}

// githubDo wraps a go-github SDK call with retry logic.
// It captures the response for status-code-based retry decisions.
func githubDo[T any](ctx *context.Context, fn func() (T, *github.Response, error)) (T, *github.Response, error) {
	var result T
	var resp *github.Response
	err := retryx.Do(ctx, ctx.Config.Retry, func() error {
		var err error
		result, resp, err = fn()
		return githubError(err, resp)
	}, retryx.IsRetriable)
	return result, resp, err
}

// githubError wraps an error from the go-github SDK into a retryx.HTTPError,
// translating the SDK's typed primary/secondary rate-limit errors into a
// RetryAfter the retry layer can honor. Both kinds are returned with HTTP 403,
// which would otherwise be classified as non-retriable.
func githubError(err error, resp *github.Response) error {
	if err == nil {
		return nil
	}
	he := retryx.HTTPError{Err: err}
	if r := must(resp).Response; r != nil {
		he.Status = r.StatusCode
	}
	if rle, ok := errors.AsType[*github.RateLimitError](err); ok {
		he.RetryAfter = max(time.Until(rle.Rate.Reset.Time), time.Second)
	} else if arle, ok := errors.AsType[*github.AbuseRateLimitError](err); ok {
		if d := *must(arle.RetryAfter); d > 0 {
			he.RetryAfter = d
		} else {
			he.RetryAfter = time.Minute
		}
	}
	return he
}

// NewGitHubReleaseNotesGenerator returns a GitHub client that can generate
// changelogs.
func NewGitHubReleaseNotesGenerator(ctx *context.Context, token string) (ReleaseNotesGenerator, error) {
	return newGitHub(ctx, token)
}

// newGitHub returns a github client implementation.
func newGitHub(ctx *context.Context, token string) (*githubClient, error) {
	httpClient := oauth2.NewClient(ctx, nil)
	base := httpClient.Transport
	if base == nil || reflect.ValueOf(base).IsNil() {
		base = http.DefaultTransport
	}
	transport := base.(*http.Transport).Clone()
	//nolint:gosec
	transport.TLSClientConfig = &tls.Config{
		InsecureSkipVerify: ctx.Config.GitHubURLs.SkipTLSVerify,
	}
	transport.Proxy = http.ProxyFromEnvironment

	baseURL, err := tmpl.New(ctx).Apply(ctx.Config.GitHubURLs.API)
	if err != nil {
		return nil, fmt.Errorf("templating GitHub API URL: %w", err)
	}
	uploadURL, err := tmpl.New(ctx).Apply(ctx.Config.GitHubURLs.Upload)
	if err != nil {
		return nil, fmt.Errorf("templating GitHub upload URL: %w", err)
	}

	opts := []github.ClientOptionsFunc{
		github.WithTransport(transport),
		github.WithMaxSecondaryRateLimitRetryAfterDuration(maxSecondaryRateLimitWait),
	}
	if httpClient.Timeout > 0 {
		opts = append(opts, github.WithTimeout(httpClient.Timeout))
	}
	if token != "" {
		opts = append(opts, github.WithAuthToken(token))
	}
	if baseURL != "" {
		if uploadURL == "" {
			uploadURL = baseURL
		}
		opts = append(opts, github.WithEnterpriseURLs(baseURL, uploadURL))
	}

	client, err := github.NewClient(opts...)
	if err != nil {
		return &githubClient{}, err
	}
	return &githubClient{client: client, anonymous: token == ""}, nil
}

func (c *githubClient) checkRateLimit(ctx *context.Context) {
	c.rateLimitChecker(ctx, 100, func(limits *github.RateLimits) *github.Rate {
		return limits.Core
	})
}

func (c *githubClient) rateLimitChecker(
	ctx *context.Context,
	target int,
	which func(*github.RateLimits) *github.Rate,
) {
	limits, _, err := c.client.RateLimit.Get(ctx)
	if err != nil {
		log.Warn("could not check rate limits, hoping for the best...")
		return
	}
	rate := which(limits)
	if c.anonymous && rate.Limit > 0 {
		// anonymous requests get 60 per hour, which never exceeds the target
		target = min(target, rate.Limit/10)
	}
	if rate.Remaining > target {
		return
	}
	// sometimes, after the rate limit just reset, it might still report
	// low remaining and a reset time in the past - sleep at least 5s
	sleep := max(time.Until(rate.Reset.Time), 5*time.Second)
	log.Warnf("rate limit almost reached (%d remaining), sleeping for %s...", rate.Remaining, sleep)
	select {
	case <-time.After(sleep):
	case <-ctx.Done():
		log.Warnf("context cancelled while waiting for rate limit to reset: %v", ctx.Err())
	}
}

func (c *githubClient) GenerateReleaseNotes(ctx *context.Context, repo Repo, prev, current string) (string, error) {
	req, err := releaseNotesRequest(ctx, repo, prev, current)
	if err != nil {
		return "", err
	}
	c.checkRateLimit(ctx)
	notes, _, err := githubDo(ctx, func() (*github.RepositoryReleaseNotes, *github.Response, error) {
		return c.client.Repositories.GenerateReleaseNotes(ctx, repo.Owner, repo.Name, req)
	})
	if err != nil {
		return "", err
	}
	return notes.Body, err
}

func releaseNotesRequest(ctx *context.Context, repo Repo, prev, current string) (github.GenerateNotesRequest, error) {
	req := github.GenerateNotesRequest{TagName: current}
	if prev != "" {
		req.PreviousTagName = &prev
	}

	tpl := tmpl.New(ctx)
	if usesTargetCommitish(ctx, tpl, repo) {
		target, err := targetCommitish(ctx, tpl)
		if err != nil {
			return req, err
		}
		req.TargetCommitish = target
	}

	path, err := tpl.Apply(ctx.Config.Changelog.GitHubNative.ConfigurationFilePath)
	if err != nil {
		return req, fmt.Errorf("templating changelog.github_native.configuration_file_path: %w", err)
	}
	if path != "" {
		req.ConfigurationFilePath = &path
	}
	return req, nil
}

// usesTargetCommitish reports whether the release notes for repo should use
// the release target commitish.
//
// GitHub uses it when the tag does not exist yet, so the notes are generated
// for the commit the release will tag. It only applies if that release is
// published, and created in the same repository.
func usesTargetCommitish(ctx *context.Context, tpl *tmpl.Template, repo Repo) bool {
	if ctx.Config.Release.TargetCommitish == "" || skips.Any(ctx, skips.Publish) {
		return false
	}
	if disabled, err := tpl.Bool(ctx.Config.Release.Disable); err != nil || disabled {
		return false
	}
	release := ctx.Config.Release.GitHub
	if !strings.EqualFold(repo.Owner, release.Owner) || !strings.EqualFold(repo.Name, release.Name) {
		log.Debugf("not using the target commitish of %s/%s for the %s/%s release notes", release.Owner, release.Name, repo.Owner, repo.Name)
		return false
	}
	return true
}

// targetCommitish returns the templated release target commitish, or nil if
// it is empty.
func targetCommitish(ctx *context.Context, tpl *tmpl.Template) (*string, error) {
	target, err := tpl.Apply(ctx.Config.Release.TargetCommitish)
	if err != nil {
		return nil, fmt.Errorf("templating release.target_commitish: %w", err)
	}
	if target == "" {
		return nil, nil
	}
	return &target, nil
}

func (c *githubClient) Changelog(ctx *context.Context, repo Repo, prev, current string) ([]ChangelogItem, error) {
	c.checkRateLimit(ctx)
	var log []ChangelogItem
	opts := &github.ListOptions{PerPage: 100}

	for {
		result, resp, err := githubDo(ctx, func() (*github.CommitsComparison, *github.Response, error) {
			return c.client.Repositories.CompareCommits(ctx, repo.Owner, repo.Name, prev, current, opts)
		})
		if err != nil {
			return nil, err
		}
		for _, commit := range result.Commits {
			// commit.Author is the linked GitHub account, which only has
			// the login (and is nil if the email isn't linked to any
			// account), so the name and email come from the git commit.
			gitAuthor := commit.GetCommit().GetAuthor()
			authors := []Author{{
				Name:     gitAuthor.GetName(),
				Email:    gitAuthor.GetEmail(),
				Username: commit.GetAuthor().GetLogin(),
			}}
			coauthors := changelog.ExtractCoAuthors(commit.Commit.GetMessage())
			authors = append(authors, c.authorsLookup(coauthors)...)
			log = append(log, fillDeprecated(ChangelogItem{
				SHA:     commit.GetSHA(),
				Message: strings.Split(commit.Commit.GetMessage(), "\n")[0],
				Authors: authors,
			}))
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}

	return log, nil
}

func (c *githubClient) authorsLookup(authors []Author) []Author {
	for i := range authors {
		author := &authors[i]
		before, ok := strings.CutSuffix(author.Email, "@users.noreply.github.com")
		if !ok {
			continue
		}
		// GitHub noreply format: ID+USERNAME@users.noreply.github.com
		if _, clean, ok := strings.Cut(before, "+"); ok {
			author.Username = clean
			continue
		}
		author.Username = before
	}
	return authors
}

// isFork reports whether the given repository is a fork.
func (c *githubClient) isFork(ctx *context.Context, repo Repo) (bool, error) {
	c.checkRateLimit(ctx)
	p, _, err := githubDo(ctx, func() (*github.Repository, *github.Response, error) {
		return c.client.Repositories.Get(ctx, repo.Owner, repo.Name)
	})
	if err != nil {
		return false, err
	}
	return p.GetFork(), nil
}

// getDefaultBranch returns the default branch of a github repo
func (c *githubClient) getDefaultBranch(ctx *context.Context, repo Repo) (string, error) {
	c.checkRateLimit(ctx)
	p, res, err := githubDo(ctx, func() (*github.Repository, *github.Response, error) {
		return c.client.Repositories.Get(ctx, repo.Owner, repo.Name)
	})
	if err != nil {
		log := log.WithField("projectID", repo.String())
		if res != nil {
			log = log.WithField("statusCode", res.StatusCode)
		}
		log.
			WithError(err).
			Warn("error checking for default branch")
		return "", err
	}
	return p.GetDefaultBranch(), nil
}

// CloseMilestone closes a given milestone.
func (c *githubClient) CloseMilestone(ctx *context.Context, repo Repo, title string) error {
	c.checkRateLimit(ctx)
	milestone, err := c.getMilestoneByTitle(ctx, repo, title)
	if err != nil {
		return err
	}

	if milestone == nil {
		return ErrNoMilestoneFound{Title: title}
	}

	_, _, err = githubDo(ctx, func() (*github.Milestone, *github.Response, error) {
		return c.client.Issues.UpdateMilestone(
			ctx,
			repo.Owner,
			repo.Name,
			*milestone.Number,
			github.UpdateMilestoneRequest{State: new("closed")},
		)
	})

	return err
}

func headString(base, head Repo) string {
	return strings.Join([]string{
		cmp.Or(head.Owner, base.Owner),
		cmp.Or(head.Name, base.Name),
		cmp.Or(head.Branch, base.Branch),
	}, ":")
}

func (c *githubClient) getPRTemplate(ctx *context.Context, repo Repo) (string, error) {
	content, _, err := githubDo(ctx, func() (*github.RepositoryContent, *github.Response, error) {
		content, _, resp, err := c.client.Repositories.GetContents(
			ctx, repo.Owner, repo.Name,
			".github/PULL_REQUEST_TEMPLATE.md",
			&github.RepositoryContentGetOptions{
				Ref: repo.Branch,
			},
		)
		return content, resp, err
	})
	if err != nil {
		return "", err
	}
	return content.GetContent()
}

func (c *githubClient) OpenPullRequest(
	ctx *context.Context,
	base, head Repo,
	title string,
	draft bool,
) (string, error) {
	c.checkRateLimit(ctx)
	base.Owner = cmp.Or(base.Owner, head.Owner)
	base.Name = cmp.Or(base.Name, head.Name)
	if base.Branch == "" {
		def, err := c.getDefaultBranch(ctx, base)
		if err != nil {
			return "", err
		}
		base.Branch = def
	}
	tpl, err := c.getPRTemplate(ctx, base)
	if err != nil {
		log.WithError(err).Debug("no pull request template found...")
	}
	if len(tpl) > 0 {
		log.Info("got a pr template")
	}

	log := log.
		WithField("base", headString(base, Repo{})).
		WithField("head", headString(base, head)).
		WithField("draft", draft)
	log.Info("opening pull request")
	pr, res, err := githubDo(ctx, func() (*github.PullRequest, *github.Response, error) {
		return c.client.PullRequests.Create(
			ctx,
			base.Owner,
			base.Name,
			github.CreatePullRequest{
				Title: &title,
				Base:  base.Branch,
				Head:  headString(base, head),
				Body:  new(strings.Join([]string{tpl, prFooter}, "\n")),
				Draft: &draft,
			},
		)
	})
	if err != nil {
		if res != nil && res.StatusCode == http.StatusUnprocessableEntity {
			log.WithError(err).Warn("pull request validation failed")
			return "", nil
		}
		return "", fmt.Errorf("could not create pull request: %w", err)
	}
	url := pr.GetHTMLURL()
	log.WithField("url", url).Info("pull request created")
	return url, nil
}

func (c *githubClient) SyncFork(ctx *context.Context, head, base Repo) error {
	// merge-upstream returns 422 for non-forks; skip the call when we can tell.
	fork, err := c.isFork(ctx, head)
	switch {
	case err != nil:
		log.WithField("repo", head.String()).
			WithError(err).
			Warn("could not check if target is a fork; attempting sync anyway")
	case !fork:
		log.WithField("repo", head.String()).
			Info("target is not a fork; skipping merge-upstream")
		return nil
	}

	branch := base.Branch
	if branch == "" {
		def, err := c.getDefaultBranch(ctx, base)
		if err != nil {
			return err
		}
		branch = def
	}
	res, resp, err := githubDo(ctx, func() (*github.RepoMergeUpstreamResult, *github.Response, error) {
		return c.client.Repositories.MergeUpstream(
			ctx,
			head.Owner,
			head.Name,
			github.RepoMergeUpstreamRequest{
				Branch: branch,
			},
		)
	})
	if err != nil {
		return fmt.Errorf("%w: %s", err, bodyOf(resp))
	}
	log.WithField("merge_type", res.GetMergeType()).
		WithField("base_branch", res.GetBaseBranch()).
		Info(res.GetMessage())
	return nil
}

func (c *githubClient) CreateFile(
	ctx *context.Context,
	commitAuthor config.CommitAuthor,
	repo Repo,
	content []byte,
	path,
	message string,
) error {
	c.checkRateLimit(ctx)
	defBranch, err := c.getDefaultBranch(ctx, repo)
	if err != nil {
		return fmt.Errorf("could not get default branch: %w", err)
	}

	branch := repo.Branch
	if branch == "" {
		branch = defBranch
	}

	options := &github.RepositoryContentFileOptions{
		Content: content,
		Message: &message,
	}

	// When using a GitHub App token, omit the committer to get automatic signed commits
	// See: https://docs.github.com/en/authentication/managing-commit-signature-verification/about-commit-signature-verification#signature-verification-for-bots
	if !commitAuthor.UseGitHubAppToken {
		options.Committer = &github.CommitAuthor{
			Name:  &commitAuthor.Name,
			Email: &commitAuthor.Email,
		}
	}

	// Set the branch if we got it above...otherwise, just default to
	// whatever the SDK does auto-magically
	if branch != "" {
		options.Branch = &branch
	}

	log.
		WithField("repository", repo.String()).
		WithField("branch", repo.Branch).
		WithField("file", path).
		Info("pushing")

	if defBranch != branch && branch != "" {
		_, res, err := githubDo(ctx, func() (*github.Branch, *github.Response, error) {
			return c.client.Repositories.GetBranch(ctx, repo.Owner, repo.Name, branch, 100)
		})
		if err != nil && (res == nil || res.StatusCode != http.StatusNotFound) {
			return fmt.Errorf("could not get branch %q: %w", branch, err)
		}

		if res != nil && res.StatusCode == http.StatusNotFound {
			defRef, _, err := githubDo(ctx, func() (*github.Reference, *github.Response, error) {
				return c.client.Git.GetRef(ctx, repo.Owner, repo.Name, "refs/heads/"+defBranch)
			})
			if err != nil {
				return fmt.Errorf("could not get ref %q: %w", "refs/heads/"+defBranch, err)
			}

			_, resp, err := githubDo(ctx, func() (*github.Reference, *github.Response, error) {
				return c.client.Git.CreateRef(ctx, repo.Owner, repo.Name, github.CreateRef{
					Ref: "refs/heads/" + branch,
					SHA: defRef.Object.GetSHA(),
				})
			})
			if err != nil {
				rerr := new(github.ErrorResponse)
				if !errors.As(err, &rerr) || rerr.Message != "Reference already exists" {
					return fmt.Errorf("could not create ref %q from %q: %w: %s", "refs/heads/"+branch, defRef.Object.GetSHA(), err, bodyOf(resp))
				}
			}
		}
	}

	file, res, err := githubDo(ctx, func() (*github.RepositoryContent, *github.Response, error) {
		content, _, r, err := c.client.Repositories.GetContents(
			ctx,
			repo.Owner,
			repo.Name,
			path,
			&github.RepositoryContentGetOptions{
				Ref: branch,
			},
		)
		return content, r, err
	})
	if err != nil && (res == nil || res.StatusCode != http.StatusNotFound) {
		return fmt.Errorf("could not get %q: %w", path, err)
	}

	if file != nil {
		options.SHA = file.SHA
	}
	if _, _, err := githubDo(ctx, func() (*github.RepositoryContentResponse, *github.Response, error) {
		return c.client.Repositories.UpdateFile(
			ctx,
			repo.Owner,
			repo.Name,
			path,
			options,
		)
	}); err != nil {
		return fmt.Errorf("could not update %q: %w", path, err)
	}
	return nil
}

func (c *githubClient) CreateRelease(ctx *context.Context, body string) (string, error) {
	tpl := tmpl.New(ctx)
	title, err := tpl.Apply(ctx.Config.Release.NameTemplate)
	if err != nil {
		return "", err
	}
	c.checkRateLimit(ctx)

	if ctx.Config.Release.Draft && ctx.Config.Release.ReplaceExistingDraft {
		if err := c.deleteExistingDraftRelease(ctx, title); err != nil {
			return "", err
		}
	}

	// Truncate the release notes if it's too long (github doesn't allow more than 125000 characters)
	body = truncateReleaseBody(body)

	data := github.UpdateReleaseRequest{
		Name:    &title,
		TagName: &ctx.Git.CurrentTag,
		Body:    &body,
		// Always start with a draft release while uploading artifacts.
		// PublishRelease will undraft it.
		Draft:      new(true),
		Prerelease: &ctx.PreRelease,
	}

	data.TargetCommitish, err = targetCommitish(ctx, tpl)
	if err != nil {
		return "", err
	}

	release, err := c.createOrUpdateRelease(ctx, data, body)
	if err != nil {
		return "", fmt.Errorf("could not release: %w", err)
	}

	log.WithField("url", release.GetHTMLURL()).Info("created")
	return strconv.FormatInt(release.GetID(), 10), nil
}

func (c *githubClient) PublishRelease(ctx *context.Context, releaseID string) error {
	if ctx.Config.Release.Draft {
		return nil
	}
	releaseIDInt, err := strconv.ParseInt(releaseID, 10, 64)
	if err != nil {
		return fmt.Errorf("non-numeric release ID %q: %w", releaseID, err)
	}
	data := github.UpdateReleaseRequest{
		Draft: new(false),
	}
	tpl := tmpl.New(ctx)
	title, err := tpl.Apply(ctx.Config.Release.NameTemplate)
	if err != nil {
		return fmt.Errorf("templating GitHub release name: %w", err)
	}
	if title != "" {
		data.Name = &title
	}
	if ctx.PreRelease {
		data.Prerelease = &ctx.PreRelease
	}
	latest, err := tpl.Apply(ctx.Config.Release.MakeLatest)
	if err != nil {
		return fmt.Errorf("templating GitHub make_latest: %w", err)
	}
	if ctx.PreRelease {
		latest = "false"
	}
	if latest != "" {
		data.MakeLatest = &latest
	}
	if ctx.Config.Release.DiscussionCategoryName != "" {
		data.DiscussionCategoryName = &ctx.Config.Release.DiscussionCategoryName
	}
	release, err := c.updateRelease(ctx, releaseIDInt, data)
	if err != nil {
		return fmt.Errorf("could not update existing release: %w", err)
	}
	log.WithField("url", release.GetHTMLURL()).Debug("published")
	return nil
}

func (c *githubClient) createOrUpdateRelease(ctx *context.Context, data github.UpdateReleaseRequest, body string) (*github.RepositoryRelease, error) {
	c.checkRateLimit(ctx)
	release, err := c.findRelease(ctx, data.GetTagName(), data.GetName())
	if err != nil || release == nil {
		release, resp, err := githubDo(ctx, func() (*github.RepositoryRelease, *github.Response, error) {
			return c.client.Repositories.CreateRelease(
				ctx,
				ctx.Config.Release.GitHub.Owner,
				ctx.Config.Release.GitHub.Name,
				github.CreateReleaseRequest{
					TagName:                data.GetTagName(),
					TargetCommitish:        data.TargetCommitish,
					Name:                   data.Name,
					Body:                   data.Body,
					Draft:                  data.Draft,
					Prerelease:             data.Prerelease,
					MakeLatest:             data.MakeLatest,
					DiscussionCategoryName: data.DiscussionCategoryName,
				},
			)
		})
		if resp == nil {
			log.WithField("name", data.GetName()).
				WithError(err).
				Debug("release creation failed")
			return nil, err
		}
		if err != nil {
			log.WithField("name", data.GetName()).
				WithField("request-id", resp.Header.Get("X-Github-Request-Id")).
				WithError(err).
				Debug("release creation failed")
			return nil, err
		}
		log.WithField("name", data.GetName()).
			WithField("release-id", release.GetID()).
			WithField("request-id", resp.Header.Get("X-GitHub-Request-Id")).
			Debug("release created")
		return release, err
	}

	// An immutable release cannot be updated, nor can its assets be replaced,
	// so retrying will never succeed. Fail fast with a clear error instead of
	// attempting to update the release and upload every artifact.
	if release.GetImmutable() {
		return nil, fmt.Errorf("release %s already exists and is immutable, it cannot be updated", release.GetTagName())
	}

	data.Draft = new(release.Draft)
	data.Body = new(getReleaseNotes(release.GetBody(), body, ctx.Config.Release.ReleaseNotesMode))
	return c.updateRelease(ctx, release.GetID(), data)
}

func (c *githubClient) findRelease(ctx *context.Context, tag, name string) (*github.RepositoryRelease, error) {
	if !ctx.Config.Release.UseExistingDraft {
		release, _, err := githubDo(ctx, func() (*github.RepositoryRelease, *github.Response, error) {
			return c.client.Repositories.GetReleaseByTag(
				ctx,
				ctx.Config.Release.GitHub.Owner,
				ctx.Config.Release.GitHub.Name,
				tag,
			)
		})
		return release, err
	}
	return c.findDraftRelease(ctx, name)
}

func (c *githubClient) updateRelease(ctx *context.Context, id int64, data github.UpdateReleaseRequest) (*github.RepositoryRelease, error) {
	c.checkRateLimit(ctx)
	release, resp, err := githubDo(ctx, func() (*github.RepositoryRelease, *github.Response, error) {
		return c.client.Repositories.UpdateRelease(
			ctx,
			ctx.Config.Release.GitHub.Owner,
			ctx.Config.Release.GitHub.Name,
			id,
			data,
		)
	})
	if err != nil {
		return nil, err
	}
	l := log.WithField("name", data.GetName()).
		WithField("release-id", release.GetID())
	if resp != nil {
		l = l.WithField("request-id", resp.Header.Get("X-GitHub-Request-Id"))
	}
	l.Debug("release updated")
	return release, nil
}

func (c *githubClient) CanRelease(ctx *context.Context) error {
	c.checkRateLimit(ctx)
	if _, _, err := githubDo(ctx, func() (*github.Repository, *github.Response, error) {
		return c.client.Repositories.Get(ctx, ctx.Config.Release.GitHub.Owner, ctx.Config.Release.GitHub.Name)
	}); err != nil {
		return fmt.Errorf("could not access release repository: %w", err)
	}

	release, resp, err := githubDo(ctx, func() (*github.RepositoryRelease, *github.Response, error) {
		return c.client.Repositories.GetReleaseByTag(
			ctx,
			ctx.Config.Release.GitHub.Owner,
			ctx.Config.Release.GitHub.Name,
			ctx.Git.CurrentTag,
		)
	})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			// No release exists yet for this tag: nothing blocks creating it.
			return nil
		}
		return fmt.Errorf("could not check for an existing release: %w", err)
	}
	if release.GetImmutable() {
		return fmt.Errorf("release %s already exists and is immutable, it cannot be updated", release.GetTagName())
	}
	return nil
}

func (c *githubClient) ReleaseURLTemplate(ctx *context.Context) (string, error) {
	downloadURL, err := tmpl.New(ctx).Apply(ctx.Config.GitHubURLs.Download)
	if err != nil {
		return "", fmt.Errorf("templating GitHub download URL: %w", err)
	}

	return fmt.Sprintf(
		"%s/%s/%s/releases/download/{{ urlPathEscape .Tag }}/{{ .ArtifactName }}",
		downloadURL,
		ctx.Config.Release.GitHub.Owner,
		ctx.Config.Release.GitHub.Name,
	), nil
}

func (c *githubClient) deleteReleaseArtifact(ctx *context.Context, releaseID int64, name string, page int) error {
	c.checkRateLimit(ctx)
	log.WithField("name", name).Info("delete pre-existing asset from the release")
	assets, resp, err := githubDo(ctx, func() ([]*github.ReleaseAsset, *github.Response, error) {
		return c.client.Repositories.ListReleaseAssets(
			ctx,
			ctx.Config.Release.GitHub.Owner,
			ctx.Config.Release.GitHub.Name,
			releaseID,
			&github.ListOptions{
				PerPage: 100,
				Page:    page,
			},
		)
	})
	if err != nil {
		githubErrLogger(resp, err).
			WithField("release-id", releaseID).
			Warn("could not list release assets")
		return err
	}
	for _, asset := range assets {
		if asset.GetName() != name {
			continue
		}
		resp, err := retryx.DoWithData(ctx, ctx.Config.Retry, func() (*github.Response, error) {
			r, err := c.client.Repositories.DeleteReleaseAsset(
				ctx,
				ctx.Config.Release.GitHub.Owner,
				ctx.Config.Release.GitHub.Name,
				asset.GetID(),
			)
			return r, githubError(err, r)
		}, retryx.IsRetriable)
		if err != nil {
			githubErrLogger(resp, err).
				WithField("release-id", releaseID).
				WithField("id", asset.GetID()).
				WithField("name", name).
				Warn("could not delete asset")
		}
		return err
	}
	if resp != nil {
		if next := resp.NextPage; next > 0 {
			return c.deleteReleaseArtifact(ctx, releaseID, name, next)
		}
	}
	return nil
}

func (c *githubClient) Upload(
	ctx *context.Context,
	releaseID string,
	artifact *artifact.Artifact,
) error {
	c.checkRateLimit(ctx)
	githubReleaseID, err := strconv.ParseInt(releaseID, 10, 64)
	if err != nil {
		return err
	}

	return retryx.Do(ctx, ctx.Config.Retry, func() error {
		file, err := os.Open(artifact.Path)
		if err != nil {
			return retryx.Unrecoverable(err)
		}
		defer file.Close()

		upload := func() (*github.Response, error) {
			_, resp, err := c.client.Repositories.UploadReleaseAsset(
				ctx,
				ctx.Config.Release.GitHub.Owner,
				ctx.Config.Release.GitHub.Name,
				githubReleaseID,
				&github.UploadOptions{
					Name: artifact.Name,
				},
				file,
			)
			return resp, err
		}

		resp, err := upload()
		if err == nil {
			return nil
		}

		githubErrLogger(resp, err).
			WithField("name", artifact.Name).
			WithField("release-id", releaseID).
			Warn("upload failed")

		// this status means the asset already exists
		if resp != nil && resp.StatusCode == http.StatusUnprocessableEntity {
			if !ctx.Config.Release.ReplaceExistingArtifacts {
				return retryx.Unrecoverable(err)
			}
			if delErr := c.deleteReleaseArtifact(ctx, githubReleaseID, artifact.Name, 1); delErr != nil {
				return retryx.Unrecoverable(delErr)
			}
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return retryx.Unrecoverable(fmt.Errorf("could not rewind artifact %q: %w", artifact.Path, err))
			}
			resp, err = upload()
			if err == nil {
				return nil
			}
			githubErrLogger(resp, err).
				WithField("name", artifact.Name).
				WithField("release-id", releaseID).
				Warn("upload failed")
		}
		// GitHub answers uploads for a renamed or transferred repository with
		// a redirect that cannot be followed with a streamed body, which
		// otherwise surfaces as a bare "307 location <nil>".
		if _, ok := errors.AsType[*github.RedirectionError](err); ok {
			err = fmt.Errorf(
				"%w: the repository %s/%s may have been renamed or transferred, update your git remote or the release.github settings to point to its current location",
				err,
				ctx.Config.Release.GitHub.Owner,
				ctx.Config.Release.GitHub.Name,
			)
		}
		return githubError(err, resp)
	}, retryx.IsRetriable)
}

// getMilestoneByTitle returns a milestone by title.
func (c *githubClient) getMilestoneByTitle(ctx *context.Context, repo Repo, title string) (*github.Milestone, error) {
	c.checkRateLimit(ctx)
	// The GitHub API/SDK does not provide lookup by title functionality currently.
	opts := &github.MilestoneListOptions{
		PerPage: 100,
	}

	for {
		milestones, resp, err := githubDo(ctx, func() ([]*github.Milestone, *github.Response, error) {
			return c.client.Issues.ListMilestones(
				ctx,
				repo.Owner,
				repo.Name,
				opts,
			)
		})
		if err != nil {
			return nil, err
		}

		for _, m := range milestones {
			if m != nil && m.Title != nil && *m.Title == title {
				return m, nil
			}
		}

		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}

	return nil, nil
}

func (c *githubClient) deleteExistingDraftRelease(ctx *context.Context, name string) error {
	c.checkRateLimit(ctx)
	release, err := c.findDraftRelease(ctx, name)
	if err != nil {
		return fmt.Errorf("could not delete existing drafts: %w", err)
	}
	if release != nil {
		err := retryx.Do(ctx, ctx.Config.Retry, func() error {
			_, err := c.client.Repositories.DeleteRelease(
				ctx,
				ctx.Config.Release.GitHub.Owner,
				ctx.Config.Release.GitHub.Name,
				release.GetID(),
			)
			return err
		}, retryx.IsNetworkError)
		if err != nil {
			return fmt.Errorf("could not delete previous draft release: %w", err)
		}

		log.WithField("commit", release.GetTargetCommitish()).
			WithField("tag", release.GetTagName()).
			WithField("name", release.GetName()).
			Info("deleted previous draft release")
	}
	return nil
}

func (c *githubClient) findDraftRelease(ctx *context.Context, name string) (*github.RepositoryRelease, error) {
	c.checkRateLimit(ctx)
	opt := github.ListOptions{PerPage: 50}
	for {
		releases, resp, err := githubDo(ctx, func() ([]*github.RepositoryRelease, *github.Response, error) {
			return c.client.Repositories.ListReleases(
				ctx,
				ctx.Config.Release.GitHub.Owner,
				ctx.Config.Release.GitHub.Name,
				&opt,
			)
		})
		if err != nil {
			return nil, fmt.Errorf("could not list existing drafts: %w", err)
		}
		for _, r := range releases {
			if r.GetDraft() && r.GetName() == name {
				return r, nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return nil, nil
		}
		opt.Page = resp.NextPage
	}
}

func githubErrLogger(resp *github.Response, err error) *log.Entry {
	requestID := ""
	if resp != nil {
		requestID = resp.Header.Get("X-GitHub-Request-Id")
	}
	return log.WithField("request-id", requestID).WithError(err)
}

func bodyOf(resp *github.Response) string {
	if resp == nil || resp.Body == nil {
		return "no response"
	}
	defer resp.Body.Close()
	bts, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Sprintf("could not read response body: %v", err)
	}
	return string(bts)
}
