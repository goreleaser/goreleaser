package git

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

// ExtractRepoFromConfig gets the repo name from the Git config.
func ExtractRepoFromConfig(ctx *context.Context) (result config.Repo, err error) {
	out, err := Clean(Run(ctx, "ls-remote", "--get-url"))
	if err != nil {
		// git says "No remote configured to list refs from" for both a
		// repository without a remote and a directory that is not a
		// repository at all, so it takes a second command to tell the user
		// which one it is. Only the failing path pays for it.
		if !IsRepo(ctx) {
			return result, errors.New("current folder is not a git repository")
		}
		return result, errors.New("no remote configured to list refs from")
	}
	// This is a relative remote URL and requires some additional processing
	if out == "." {
		return extractRelativeRepoFromConfig(ctx)
	}
	return ExtractRepoFromURL(out)
}

func extractRelativeRepoFromConfig(ctx *context.Context) (result config.Repo, err error) {
	out, err := Clean(Run(ctx, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}"))
	if err != nil {
		return result, fmt.Errorf("unable to get upstream while qualifying relative remote: %w", err)
	}
	if out == "" {
		return result, errors.New("unable to get upstream while qualifying relative remote: empty output")
	}
	out, err = Clean(Run(ctx, "config", "--get", fmt.Sprintf("branch.%s.remote", out)))
	if err != nil {
		return result, fmt.Errorf("unable to get upstream's remote while qualifying relative remote: %w", err)
	}
	if out == "" {
		return result, errors.New("unable to get upstream's remote while qualifying relative remote: empty output")
	}
	out, err = Clean(Run(ctx, "ls-remote", "--get-url", out))
	if err != nil {
		return result, fmt.Errorf("unable to get upstream while qualifying relative remote: %w", err)
	}
	return ExtractRepoFromURL(out)
}

func ExtractRepoFromURL(rawurl string) (config.Repo, error) {
	// removes any new lines, trailing slashes, and the .git suffix
	s := strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(rawurl), "/"), ".git")

	// In scp-style remotes with a bracketed IPv6 host, only the colon
	// after the closing bracket separates the host from the path.
	// A slash before it indicates a URL such as ssh://git@[::1]:2222/...
	if host, repo, ok := strings.Cut(s, "]:"); ok && !strings.Contains(host, "/") && strings.Contains(host, "[") {
		s = repo
	} else if strings.Count(s, ":") == 1 {
		// Strip the scp-style host or URL scheme. Leave URLs containing
		// credentials or ports intact for net/url.
		s = s[strings.LastIndex(s, ":")+1:]
	}

	// now we can parse it with net/url
	u, err := url.Parse(s)
	if err != nil {
		return config.Repo{
			RawURL: rawurl,
		}, err
	}

	// split the parsed url path by /, the last parts should be the owner and name
	ss := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")

	// if empty, returns an error
	if len(ss) == 0 || ss[0] == "" {
		return config.Repo{
			RawURL: rawurl,
		}, fmt.Errorf("unsupported repository URL: %s", rawurl)
	}

	// if less than 2 parts, its likely not a valid repository, but we'll allow it.
	if len(ss) < 2 {
		return config.Repo{
			RawURL: rawurl,
			Owner:  ss[0],
		}, nil
	}
	repo := config.Repo{
		RawURL: rawurl,
		Owner:  path.Join(ss[:len(ss)-1]...),
		Name:   ss[len(ss)-1],
	}
	log.WithField("owner", repo.Owner).WithField("name", repo.Name).Debugf("parsed url")
	return repo, nil
}
