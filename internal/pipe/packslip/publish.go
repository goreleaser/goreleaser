package packslip

import (
	stdctx "context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/client"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	upstream "github.com/jdx/packslip/go"
)

const bundleName = "packslip.sigstore.json"

var githubAssetNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

type openWriteCloserFunc func(name string, flag int, perm os.FileMode) (io.WriteCloser, error)

type publisher struct {
	ambientIDToken func(stdctx.Context) (string, error)
	signKeyless    func(stdctx.Context, upstream.Statement, string) ([]byte, error)
	now            func() time.Time
	openFile       openWriteCloserFunc
}

type preparedBundle struct {
	name      string
	path      string
	project   string
	statement upstream.Statement
}

func defaultPublisher() publisher {
	return publisher{
		ambientIDToken: upstream.AmbientIDToken,
		signKeyless: func(ctx stdctx.Context, statement upstream.Statement, token string) ([]byte, error) {
			options, err := upstream.ProductionKeylessOptions(ctx, token)
			if err != nil {
				return nil, err
			}
			return upstream.SignKeyless(statement, options)
		},
		now: time.Now,
		openFile: func(name string, flag int, perm os.FileMode) (io.WriteCloser, error) {
			return os.OpenFile(name, flag, perm)
		},
	}
}

// Enabled reports whether Packslip manifest publishing is active for this release.
// It returns an error if a disable template is invalid or more than one entry is enabled.
func Enabled(ctx *context.Context) (bool, error) {
	if len(ctx.Config.Packslips) == 0 || ctx.Snapshot || skips.Any(ctx, skips.Publish, skips.Packslip) {
		return false, nil
	}
	enabled := 0
	for i, cfg := range ctx.Config.Packslips {
		disabled, err := tmpl.New(ctx).Bool(cfg.Disable)
		if err != nil {
			return false, fmt.Errorf("packslips[%d].disable: %w", i, err)
		}
		if !disabled {
			enabled++
		}
	}
	if enabled == 0 {
		return false, nil
	}
	if enabled > 1 {
		return false, fmt.Errorf("packslips: at most one enabled entry is supported, found %d", enabled)
	}
	return true, nil
}

// Publish builds, keylessly signs, and writes the Packslip bundle for the planned
// GitHub.com release uploads. It returns (nil, nil) when no eligible artifacts are selected.
func Publish(ctx *context.Context, uploads []*artifact.Artifact) (*artifact.Artifact, error) {
	return defaultPublisher().publish(ctx, uploads)
}

func (p publisher) publish(ctx *context.Context, uploads []*artifact.Artifact) (*artifact.Artifact, error) {
	downloadBase, owner, repo, err := validateGitHubComScope(ctx)
	if err != nil {
		return nil, err
	}
	prepared, err := p.prepareBundle(ctx, downloadBase, owner, repo, uploads)
	if err != nil || prepared == nil {
		return nil, err
	}
	return p.signAndWriteBundle(ctx, prepared)
}

func (p publisher) prepareBundle(
	ctx *context.Context,
	downloadBase, owner, repo string,
	uploads []*artifact.Artifact,
) (*preparedBundle, error) {
	selected := make([]*artifact.Artifact, 0, len(uploads))
	for _, a := range uploads {
		if a == nil {
			continue
		}
		if a.Type != artifact.UploadableArchive && a.Type != artifact.UploadableBinary {
			continue
		}
		if a.ArchiveOutput == nil {
			continue
		}
		selected = append(selected, a)
	}
	if len(selected) == 0 {
		return nil, nil
	}

	candidates := make([]StatementCandidate, 0, len(selected))
	for _, a := range selected {
		if err := validateGitHubAssetName(a.Name); err != nil {
			return nil, err
		}
		downloadURL, err := buildGitHubDownloadURL(downloadBase, owner, repo, ctx.Git.CurrentTag, a.Name)
		if err != nil {
			return nil, fmt.Errorf("packslip: artifact %q: %w", a.Name, err)
		}
		candidates = append(candidates, StatementCandidate{
			Artifact:    a,
			UploadName:  a.Name,
			DownloadURL: downloadURL,
		})
	}

	prepared, err := PrepareStatement(candidates)
	if err != nil {
		return nil, err
	}
	if prepared.Empty() {
		return nil, nil
	}

	if err := checkBundleCollision(ctx.Config.Dist, bundleName, uploads); err != nil {
		return nil, err
	}

	project := "github.com/" + owner + "/" + repo
	meta := StatementMetadata{
		Project:      project,
		Version:      ctx.Version,
		SourceRemote: ctx.Git.URL,
		SourceCommit: ctx.Git.FullCommit,
		SourceTag:    ctx.Git.CurrentTag,
		Now:          p.now,
	}
	// Build once with a synthetic GitHub workflow identity before requesting OIDC
	// so version, provenance, and file-read errors fail locally without hashing twice.
	statement, err := BuildStatement(meta, prepared, syntheticGitHubIdentity(owner, repo))
	if err != nil {
		return nil, err
	}

	return &preparedBundle{
		name:      bundleName,
		path:      filepath.Join(ctx.Config.Dist, bundleName),
		project:   project,
		statement: statement,
	}, nil
}

func (p publisher) signAndWriteBundle(ctx *context.Context, pb *preparedBundle) (*artifact.Artifact, error) {
	token, err := p.ambientIDToken(ctx)
	if err != nil {
		return nil, fmt.Errorf("packslip: could not acquire OIDC token: %w", err)
	}
	identity, err := upstream.IdentityFromToken(token)
	if err != nil {
		return nil, fmt.Errorf("packslip: could not derive signer identity: %w", err)
	}
	if err := upstream.CheckProjectSigner(pb.project, token); err != nil {
		return nil, fmt.Errorf("packslip: %w", err)
	}

	statement := pb.statement
	statement.Predicate.Identity = identity
	if err := statement.Validate(); err != nil {
		return nil, fmt.Errorf("packslip: invalid statement: %w", err)
	}

	log.WithField("file", pb.name).Info("signing packslip manifest")
	bundle, err := p.signKeyless(ctx, statement, token)
	if err != nil {
		return nil, fmt.Errorf("packslip: could not sign manifest %s: %w", pb.name, err)
	}

	if err := writeBundleExclusive(pb.path, bundle, p.openFile); err != nil {
		return nil, err
	}

	return &artifact.Artifact{
		Type: artifact.UploadableFile,
		Name: pb.name,
		Path: pb.path,
	}, nil
}

func validateGitHubComScope(ctx *context.Context) (downloadBase, owner, repo string, err error) {
	if ctx.TokenType != "" && ctx.TokenType != context.TokenTypeGitHub {
		return "", "", "", fmt.Errorf("packslip: only GitHub.com releases are supported, got %s", ctx.TokenType)
	}
	owner = ctx.Config.Release.GitHub.Owner
	repo = ctx.Config.Release.GitHub.Name
	if owner == "" || repo == "" {
		return "", "", "", errors.New("packslip: release.github owner and name must be set")
	}

	apiURL, err := tmpl.New(ctx).Apply(ctx.Config.GitHubURLs.API)
	if err != nil {
		return "", "", "", fmt.Errorf("packslip: templating GitHub API URL: %w", err)
	}
	if apiURL != "" && !isPublicGitHubEndpoint(apiURL, "api.github.com") {
		return "", "", "", fmt.Errorf("packslip: self-hosted GitHub Enterprise API URL %q is not supported; only GitHub.com releases are supported", apiURL)
	}

	uploadURL, err := tmpl.New(ctx).Apply(ctx.Config.GitHubURLs.Upload)
	if err != nil {
		return "", "", "", fmt.Errorf("packslip: templating GitHub upload URL: %w", err)
	}
	if uploadURL != "" && !isPublicGitHubEndpoint(uploadURL, "uploads.github.com") {
		return "", "", "", fmt.Errorf("packslip: self-hosted GitHub Enterprise upload URL %q is not supported; only GitHub.com releases are supported", uploadURL)
	}

	downloadBase, err = tmpl.New(ctx).Apply(ctx.Config.GitHubURLs.Download)
	if err != nil {
		return "", "", "", fmt.Errorf("packslip: templating GitHub download URL: %w", err)
	}
	if downloadBase == "" {
		downloadBase = client.DefaultGitHubDownloadURL
	}
	if !isPublicGitHubEndpoint(downloadBase, "github.com") {
		return "", "", "", fmt.Errorf("packslip: self-hosted GitHub Enterprise download URL %q is not supported; only GitHub.com releases are supported", downloadBase)
	}

	return downloadBase, owner, repo, nil
}

func isPublicGitHubEndpoint(raw, expectedHost string) bool {
	u, err := parseCleanBaseURL(raw)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, "https") &&
		strings.EqualFold(u.Host, expectedHost) &&
		(u.Path == "" || u.Path == "/")
}

func parseCleanBaseURL(raw string) (*url.URL, error) {
	if raw == "" || hasControlChar(raw) || strings.TrimSpace(raw) != raw {
		return nil, errors.New("invalid download base URL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("invalid download base URL")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return nil, errors.New("download base URL must use http or https")
	}
	if u.Host == "" {
		return nil, errors.New("download base URL must have a host")
	}
	if u.User != nil {
		return nil, errors.New("download base URL must not contain userinfo")
	}
	if u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "?") {
		return nil, errors.New("download base URL must not contain a query")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return nil, errors.New("download base URL must not contain a fragment")
	}
	return u, nil
}

func buildGitHubDownloadURL(baseURL, owner, repo, tag, name string) (string, error) {
	u, err := parseCleanBaseURL(baseURL)
	if err != nil {
		return "", err
	}
	if owner == "" || repo == "" || tag == "" || name == "" {
		return "", errors.New("download URL segments must not be empty")
	}
	basePath := strings.TrimRight(u.EscapedPath(), "/")
	rawPath := basePath +
		"/" + url.PathEscape(owner) +
		"/" + url.PathEscape(repo) +
		"/releases/download/" + url.PathEscape(tag) +
		"/" + url.PathEscape(name)
	return strings.ToLower(u.Scheme) + "://" + u.Host + rawPath, nil
}

func validateGitHubAssetName(name string) error {
	if !githubAssetNamePattern.MatchString(name) || strings.HasSuffix(name, ".") {
		return fmt.Errorf(
			"packslip: release asset %q uses characters GitHub may rewrite; use only ASCII letters, digits, '.', '_', and '-' without a leading or trailing '.'",
			name,
		)
	}
	return nil
}

func checkBundleCollision(distDir, name string, uploads []*artifact.Artifact) error {
	targetPath := filepath.Join(distDir, name)
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return err
	}
	targetParent, err := resolveParentDir(filepath.Dir(absTarget))
	if err != nil {
		return err
	}
	targetBase := filepath.Base(absTarget)

	for _, a := range uploads {
		if a == nil {
			continue
		}
		if strings.EqualFold(a.Name, name) {
			return fmt.Errorf("packslip: %q conflicts with %s upload %q", name, a.Type, a.Name)
		}
		if a.Path == "" {
			continue
		}
		absUpload, err := filepath.Abs(a.Path)
		if err != nil {
			return err
		}
		uploadParent, err := resolveParentDir(filepath.Dir(absUpload))
		if err != nil {
			return err
		}
		if uploadParent == targetParent && strings.EqualFold(filepath.Base(absUpload), targetBase) {
			return fmt.Errorf("packslip: %q would overwrite %s upload %q", name, a.Type, a.Name)
		}
	}

	if _, err := os.Lstat(absTarget); err == nil {
		return fmt.Errorf("packslip: %q already exists in %q", name, distDir)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	entries, err := os.ReadDir(distDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if strings.EqualFold(entry.Name(), name) {
			return fmt.Errorf("packslip: %q conflicts with existing %q in %q", name, entry.Name(), distDir)
		}
	}
	return nil
}

func resolveParentDir(dir string) (string, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err == nil {
		return filepath.Clean(resolved), nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return filepath.Clean(dir), nil
	}
	return "", err
}

func syntheticGitHubIdentity(owner, repo string) upstream.Identity {
	return upstream.Identity{
		Scheme: "sigstore-oidc",
		KeyID: fmt.Sprintf(
			"https://github.com/%s/%s/.github/workflows/release.yml@refs/heads/main",
			url.PathEscape(owner),
			url.PathEscape(repo),
		),
		Issuer: "https://token.actions.githubusercontent.com",
	}
}

func writeBundleExclusive(path string, data []byte, openFile openWriteCloserFunc) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("packslip: could not create directory for %s: %w", path, err)
	}
	f, err := openFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("packslip: could not create %s: %w", path, err)
	}
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(path)
		return fmt.Errorf("packslip: could not write %s: %w", path, errors.Join(writeErr, closeErr))
	}
	return nil
}
