package packslip

import (
	stdctx "context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/client"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	upstream "github.com/jdx/packslip/go"
)

var githubAssetNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

type openWriteCloserFunc func(name string, flag int, perm os.FileMode) (io.WriteCloser, error)

type publisher struct {
	ambientIDToken func(stdctx.Context) (string, error)
	signKeyless    func(stdctx.Context, upstream.Statement, string) ([]byte, error)
	now            func() time.Time
	openFile       openWriteCloserFunc
}

// ActiveEntry is a packslips config entry whose disable template evaluated to false.
type ActiveEntry struct {
	index int
	cfg   config.Packslip
}

type preparedBundle struct {
	name      string
	path      string
	project   string
	statement upstream.Statement
}

type seenBundle struct {
	index   int
	name    string
	project string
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

// ResolveActive evaluates packslips disable templates once and returns all active entries.
func ResolveActive(ctx *context.Context) ([]ActiveEntry, error) {
	if len(ctx.Config.Packslips) == 0 || ctx.Snapshot || skips.Any(ctx, skips.Publish, skips.Packslip) {
		return nil, nil
	}
	entries := make([]ActiveEntry, 0, len(ctx.Config.Packslips))
	for i, cfg := range ctx.Config.Packslips {
		disabled, err := tmpl.New(ctx).Bool(cfg.Disable)
		if err != nil {
			return nil, fmt.Errorf("packslips[%d].disable: %w", i, err)
		}
		if disabled {
			continue
		}
		entries = append(entries, ActiveEntry{index: i, cfg: cfg})
	}
	return entries, nil
}

// Enabled reports whether Packslip manifest publishing is active for this release.
// It returns an error if any disable template is invalid.
func Enabled(ctx *context.Context) (bool, error) {
	entries, err := ResolveActive(ctx)
	if err != nil {
		return false, err
	}
	return len(entries) > 0, nil
}

// Publish builds, keylessly signs, and writes one Packslip bundle per resolved active
// monorepo or repository project for the planned GitHub.com release uploads.
// It returns (nil, nil) when no active entries produce a bundle.
func Publish(ctx *context.Context, entries []ActiveEntry, uploads []*artifact.Artifact) ([]*artifact.Artifact, error) {
	return defaultPublisher().publishEntries(ctx, entries, uploads)
}

func (p publisher) publish(ctx *context.Context, uploads []*artifact.Artifact) ([]*artifact.Artifact, error) {
	entries, err := ResolveActive(ctx)
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	return p.publishEntries(ctx, entries, uploads)
}

func (p publisher) publishEntries(
	ctx *context.Context,
	entries []ActiveEntry,
	uploads []*artifact.Artifact,
) ([]*artifact.Artifact, error) {
	if len(entries) == 0 {
		return nil, nil
	}

	downloadBase, owner, repo, err := validateGitHubComScope(ctx)
	if err != nil {
		return nil, err
	}

	activeProjects, prepared, err := p.prepareBundles(ctx, entries, downloadBase, owner, repo, uploads)
	if err != nil || len(prepared) == 0 {
		return nil, err
	}

	return p.signAndWriteBundles(ctx, activeProjects, prepared)
}

func (p publisher) prepareBundles(
	ctx *context.Context,
	entries []ActiveEntry,
	downloadBase, owner, repo string,
	uploads []*artifact.Artifact,
) ([]string, []*preparedBundle, error) {
	activeProjects := make([]string, 0, len(entries))
	bundles := make([]*preparedBundle, 0, len(entries))
	seenProjects := make(map[string]int, len(entries))
	seenBundles := make(map[string]seenBundle, len(entries))

	for _, entry := range entries {
		project, name, err := resolveGitHubProject(entry.index, entry.cfg.Project, owner, repo)
		if err != nil {
			return nil, nil, err
		}

		if prevIdx, dup := seenProjects[project]; dup {
			return nil, nil, fmt.Errorf(
				"packslips[%d].project: duplicate project %q (already configured by packslips[%d])",
				entry.index, project, prevIdx,
			)
		}
		seenProjects[project] = entry.index

		foldedName := strings.ToLower(name)
		if prev, dup := seenBundles[foldedName]; dup {
			return nil, nil, fmt.Errorf(
				"packslips[%d].project: bundle name %q for %q conflicts with %q for %q (packslips[%d])",
				entry.index, name, project, prev.name, prev.project, prev.index,
			)
		}
		seenBundles[foldedName] = seenBundle{
			index:   entry.index,
			name:    name,
			project: project,
		}
		activeProjects = append(activeProjects, project)

		pb, err := p.prepareBundle(ctx, entry, project, name, downloadBase, owner, repo, uploads)
		if err != nil {
			return nil, nil, err
		}
		if pb != nil {
			bundles = append(bundles, pb)
		}
	}

	return activeProjects, bundles, nil
}

func (p publisher) prepareBundle(
	ctx *context.Context,
	entry ActiveEntry,
	project, name string,
	downloadBase, owner, repo string,
	uploads []*artifact.Artifact,
) (*preparedBundle, error) {
	selected := selectEntryArtifacts(uploads, entry.cfg.IDs)
	if len(selected) == 0 {
		if len(entry.cfg.IDs) > 0 {
			return nil, fmt.Errorf(
				"packslips[%d]: ids %v match no eligible release archives or binaries for %q",
				entry.index, entry.cfg.IDs, project,
			)
		}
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
		if len(entry.cfg.IDs) > 0 {
			return nil, fmt.Errorf(
				"packslips[%d]: ids %v match no eligible release archives or binaries for %q",
				entry.index, entry.cfg.IDs, project,
			)
		}
		return nil, nil
	}

	if err := checkBundleCollision(ctx.Config.Dist, name, uploads); err != nil {
		return nil, err
	}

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
		name:      name,
		path:      filepath.Join(ctx.Config.Dist, name),
		project:   project,
		statement: statement,
	}, nil
}

func selectEntryArtifacts(uploads []*artifact.Artifact, ids []string) []*artifact.Artifact {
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
		if len(ids) > 0 && !slices.Contains(ids, a.ID()) {
			continue
		}
		selected = append(selected, a)
	}
	return selected
}

func resolveGitHubProject(index int, raw, owner, repo string) (project, bundle string, err error) {
	if !isValidProjectSegment(owner) || !isValidProjectSegment(repo) {
		return "", "", fmt.Errorf("packslip: invalid GitHub repository %q/%q", owner, repo)
	}
	canonicalRepo := "github.com/" + strings.ToLower(owner) + "/" + strings.ToLower(repo)

	if raw == "" {
		project = canonicalRepo
	} else {
		parts := strings.Split(raw, "/")
		if len(parts) < 3 {
			return "", "", fmt.Errorf(
				"packslips[%d].project %q: must be %q or a subpath under it",
				index, raw, canonicalRepo,
			)
		}
		if !isASCII(parts[0]) || !strings.EqualFold(parts[0], "github.com") {
			return "", "", fmt.Errorf(
				"packslips[%d].project %q: only github.com projects matching %q are supported",
				index, raw, canonicalRepo,
			)
		}
		if !isValidProjectSegment(parts[1]) || !isValidProjectSegment(parts[2]) ||
			!strings.EqualFold(parts[1], owner) ||
			!strings.EqualFold(parts[2], repo) {
			return "", "", fmt.Errorf(
				"packslips[%d].project %q: must match release repository %q",
				index, raw, canonicalRepo,
			)
		}
		project = canonicalRepo
		if len(parts) > 3 {
			for _, seg := range parts[3:] {
				if !isValidProjectSegment(seg) {
					return "", "", fmt.Errorf(
						"packslips[%d].project %q: invalid subpath segment %q",
						index, raw, seg,
					)
				}
			}
			project = path.Join(append([]string{canonicalRepo}, parts[3:]...)...)
		}
	}

	bundle = upstream.BundleName(project, canonicalRepo)
	if err := validateGitHubAssetName(bundle); err != nil {
		return "", "", fmt.Errorf("packslips[%d].project %q: derived bundle %w", index, project, err)
	}
	return project, bundle, nil
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isValidProjectSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	for i := range len(seg) {
		b := seg[i]
		isAlphaNum := ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z') || ('0' <= b && b <= '9')
		if !isAlphaNum && b != '.' && b != '_' && b != '-' && b != '~' {
			return false
		}
	}
	return true
}

func (p publisher) signAndWriteBundles(
	ctx *context.Context,
	activeProjects []string,
	bundles []*preparedBundle,
) ([]*artifact.Artifact, error) {
	token, err := p.ambientIDToken(ctx)
	if err != nil {
		return nil, fmt.Errorf("packslip: could not acquire OIDC token: %w", err)
	}
	identity, err := upstream.IdentityFromToken(token)
	if err != nil {
		return nil, fmt.Errorf("packslip: could not derive signer identity: %w", err)
	}
	for _, project := range activeProjects {
		if err := upstream.CheckProjectSigner(project, token); err != nil {
			return nil, fmt.Errorf("packslip: %w", err)
		}
	}

	statements := make([]upstream.Statement, len(bundles))
	for i, pb := range bundles {
		stmt := pb.statement
		stmt.Predicate.Identity = identity
		if err := stmt.Validate(); err != nil {
			return nil, fmt.Errorf("packslip: invalid statement for %q: %w", pb.project, err)
		}
		statements[i] = stmt
	}

	signed := make([][]byte, 0, len(bundles))
	completed := make([]string, 0, len(bundles))
	for i, pb := range bundles {
		log.WithField("file", pb.name).WithField("project", pb.project).Info("signing packslip manifest")
		bundle, err := p.signKeyless(ctx, statements[i], token)
		if err != nil {
			return nil, formatPostSignError(
				fmt.Sprintf("could not sign manifest %s for %s", pb.name, pb.project),
				completed,
				err,
			)
		}
		signed = append(signed, bundle)
		completed = append(completed, fmt.Sprintf("%s (%s)", pb.name, pb.project))
	}

	written := make([]string, 0, len(bundles))
	artifacts := make([]*artifact.Artifact, 0, len(bundles))
	for i, pb := range bundles {
		if err := writeBundleExclusive(pb.path, signed[i], p.openFile); err != nil {
			cleanupErr := removeCreatedBundles(written)
			return nil, formatPostSignError(
				fmt.Sprintf("could not write manifest %s for %s", pb.name, pb.project),
				completed,
				errors.Join(err, cleanupErr),
			)
		}
		written = append(written, pb.path)
		artifacts = append(artifacts, &artifact.Artifact{
			Type: artifact.UploadableFile,
			Name: pb.name,
			Path: pb.path,
		})
	}

	return artifacts, nil
}

func formatPostSignError(action string, completed []string, err error) error {
	if len(completed) > 0 {
		return fmt.Errorf(
			"packslip: %s (already signed: %s; public Rekor transparency log entries may already exist and cannot be rolled back): %w",
			action,
			strings.Join(completed, ", "),
			err,
		)
	}
	return fmt.Errorf(
		"packslip: %s (public Rekor transparency log entries may already exist and cannot be rolled back): %w",
		action,
		err,
	)
}

func removeCreatedBundles(paths []string) error {
	var errs []error
	for _, p := range paths {
		if err := os.Remove(p); err != nil {
			errs = append(errs, fmt.Errorf("cleanup %s: %w", p, err))
		}
	}
	return errors.Join(errs...)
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
		return "", "", "", fmt.Errorf("packslip: templating github_urls.api: %w", err)
	}
	if apiURL != "" {
		if err := validatePublicGitHubEndpoint("github_urls.api", apiURL, "api.github.com"); err != nil {
			return "", "", "", err
		}
	}

	uploadURL, err := tmpl.New(ctx).Apply(ctx.Config.GitHubURLs.Upload)
	if err != nil {
		return "", "", "", fmt.Errorf("packslip: templating github_urls.upload: %w", err)
	}
	if uploadURL != "" {
		if err := validatePublicGitHubEndpoint("github_urls.upload", uploadURL, "uploads.github.com"); err != nil {
			return "", "", "", err
		}
	}

	downloadBase, err = tmpl.New(ctx).Apply(ctx.Config.GitHubURLs.Download)
	if err != nil {
		return "", "", "", fmt.Errorf("packslip: templating github_urls.download: %w", err)
	}
	if downloadBase == "" {
		downloadBase = client.DefaultGitHubDownloadURL
	}
	if err := validatePublicGitHubEndpoint("github_urls.download", downloadBase, "github.com"); err != nil {
		return "", "", "", err
	}

	return downloadBase, owner, repo, nil
}

func validatePublicGitHubEndpoint(key, raw, expectedHost string) error {
	u, err := parseCleanBaseURL(raw)
	if err != nil {
		return fmt.Errorf("packslip: %s: %w", key, err)
	}
	if !strings.EqualFold(u.Scheme, "https") ||
		!strings.EqualFold(u.Host, expectedHost) ||
		(u.Path != "" && u.Path != "/") {
		return fmt.Errorf("packslip: %s must target https://%s; only GitHub.com releases are supported", key, expectedHost)
	}
	return nil
}

func parseCleanBaseURL(raw string) (*url.URL, error) {
	if raw == "" || hasControlChar(raw) || strings.TrimSpace(raw) != raw {
		return nil, errors.New("invalid URL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("invalid URL")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return nil, errors.New("URL must use http or https")
	}
	if u.Host == "" {
		return nil, errors.New("URL must have a host")
	}
	if u.User != nil {
		return nil, errors.New("URL must not contain userinfo")
	}
	if u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "?") {
		return nil, errors.New("URL must not contain a query")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return nil, errors.New("URL must not contain a fragment")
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
		if err := validateGitHubAssetName(a.Name); err != nil {
			return err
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
