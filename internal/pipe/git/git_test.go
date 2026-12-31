package git

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/git"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestDescription(t *testing.T) {
	require.NotEmpty(t, Pipe{}.String())
}

func TestNotAGitFolder(t *testing.T) {
	testlib.Mktmp(t)
	ctx := testctx.Wrap(t.Context())
	require.EqualError(t, Pipe{}.Run(ctx), ErrNotRepository.Error())
}

func TestUnsafeRepository(t *testing.T) {
	for _, mode := range []string{"release", "snapshot"} {
		t.Run(mode, func(t *testing.T) {
			testlib.Mktmp(t)
			t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			t.Setenv("GIT_CONFIG_COUNT", "0")
			t.Setenv("GIT_CONFIG_PARAMETERS", "")
			testlib.GitInit(t)
			// Exercise Git's ownership check without changing filesystem ownership.
			t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "1")

			var logs bytes.Buffer
			previousLog := log.Log
			log.Log = log.New(&logs)
			t.Cleanup(func() { log.Log = previousLog })

			ctx := testctx.Wrap(t.Context())
			ctx.Snapshot = mode == "snapshot"
			err := Pipe{}.Run(ctx)
			if ctx.Snapshot {
				testlib.AssertSkipped(t, err)
				require.Equal(t, fakeInfo, ctx.Git)
			} else {
				require.ErrorIs(t, err, ErrNotRepository)
			}
			require.Contains(t, logs.String(), "fatal: detected dubious ownership")
			require.Contains(t, logs.String(), "git config --global --add safe.directory")
			require.Equal(t, 1, strings.Count(logs.String(), "fatal: detected dubious ownership"), "logs:\n%s", logs.String())
		})
	}
}

func TestSingleCommit(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	// Distinct dates make the assertion fail if getCommit reads %at, not %ct.
	t.Setenv("GIT_AUTHOR_DATE", "2000-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2001-01-01T00:00:00Z")
	testlib.GitCommit(t, "commit1")
	testlib.GitTag(t, "v0.0.1")
	ctx := testctx.Wrap(t.Context())
	require.NoError(t, Pipe{}.Run(ctx))
	require.Equal(t, "v0.0.1", ctx.Git.CurrentTag)
	require.Equal(t, "v0.0.1", ctx.Git.Summary)
	require.Equal(t, "commit1", ctx.Git.TagSubject)
	require.Equal(t, "commit1", ctx.Git.TagContents)
	require.NotEmpty(t, ctx.Git.FirstCommit)

	// getCommit reads all three out of one `git show`, so nothing else pins
	// them to the right field: swapping %h and %H in its format used to pass.
	require.Len(t, ctx.Git.FullCommit, 40)
	require.Equal(t, ctx.Git.FullCommit, ctx.Git.Commit)
	require.NotEmpty(t, ctx.Git.ShortCommit)
	require.Less(t, len(ctx.Git.ShortCommit), len(ctx.Git.FullCommit))
	require.True(
		t,
		strings.HasPrefix(ctx.Git.FullCommit, ctx.Git.ShortCommit),
		"short commit %q is not a prefix of full commit %q",
		ctx.Git.ShortCommit, ctx.Git.FullCommit,
	)
	require.Equal(t, time.Date(2001, time.January, 1, 0, 0, 0, 0, time.UTC), ctx.Git.CommitDate)
}

func TestUnsafeTagVersion(t *testing.T) {
	testlib.SkipIfWindows(t, "git cannot create refs with quotes on windows")
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "commit1")
	testlib.GitTag(t, `v1.0.0";touch${IFS}pwned;"`)
	ctx := testctx.Wrap(t.Context(), testctx.Skip(skips.Validate))
	require.ErrorContains(t, Pipe{}.Run(ctx), "invalid characters")
}

func TestAnnotatedTags(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "commit1")
	testlib.GitAnnotatedTag(t, "v0.0.1", "first version\n\nlalalla\nlalal\nlah")
	ctx := testctx.Wrap(t.Context())
	require.NoError(t, Pipe{}.Run(ctx))
	require.Equal(t, "v0.0.1", ctx.Git.CurrentTag)
	require.Equal(t, "first version", ctx.Git.TagSubject)
	require.Equal(t, "first version\n\nlalalla\nlalal\nlah", ctx.Git.TagContents)
	require.Equal(t, "lalalla\nlalal\nlah", ctx.Git.TagBody)
	require.Equal(t, "v0.0.1", ctx.Git.Summary)
}

func TestAnnotatedTagsWithApostrophes(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "commit1")
	testlib.GitAnnotatedTag(t, "v0.0.1", "don't break it\n\nit's the user's message")
	ctx := testctx.Wrap(t.Context())
	require.NoError(t, Pipe{}.Run(ctx))
	require.Equal(t, "don't break it", ctx.Git.TagSubject)
	require.Equal(t, "don't break it\n\nit's the user's message", ctx.Git.TagContents)
	require.Equal(t, "it's the user's message", ctx.Git.TagBody)
}

func TestAnnotatedTagsWithColumnUI(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "commit1")
	testlib.GitAnnotatedTag(t, "v0.0.1", "first version\n\nlalalla\nlalal\nlah")
	ctx := testctx.Wrap(t.Context())
	_, err := git.Run(ctx, "config", "column.ui", "always")
	require.NoError(t, err)
	require.NoError(t, Pipe{}.Run(ctx))
	require.Equal(t, "v0.0.1", ctx.Git.CurrentTag)
	require.Equal(t, "first version", ctx.Git.TagSubject)
	require.Equal(t, "first version\n\nlalalla\nlalal\nlah", ctx.Git.TagContents)
	require.Equal(t, "lalalla\nlalal\nlah", ctx.Git.TagBody)
}

func TestTagSortOrderWithColumnUI(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "commit1")
	testlib.GitTag(t, "v0.0.2")
	testlib.GitTag(t, "v0.0.1")
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Git: config.Git{
			TagSort: "-version:refname",
		},
	})
	_, err := git.Run(ctx, "config", "column.ui", "always")
	require.NoError(t, err)
	require.NoError(t, Pipe{}.Run(ctx))
	require.Equal(t, "v0.0.2", ctx.Git.CurrentTag)
}

func TestBranch(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "test-branch-commit")
	testlib.GitTag(t, "test-branch-tag")
	for _, branch := range []string{"test-branch", "feature/o'brien"} {
		t.Run(branch, func(t *testing.T) {
			testlib.GitCheckoutBranch(t, branch)
			ctx := testctx.Wrap(t.Context())
			require.NoError(t, Pipe{}.Run(ctx))
			require.Equal(t, branch, ctx.Git.Branch)
			rendered, err := tmpl.New(ctx).Apply("{{ .Branch }}")
			require.NoError(t, err)
			require.Equal(t, branch, rendered)
			require.Equal(t, "test-branch-tag", ctx.Git.Summary)
		})
	}
}

func TestNoRemoteNamedOrigin(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAddWithName(t, "fork", "https://github.com/foo/bar.git")
	testlib.GitRemoteAddWithName(t, "origi'n", "https://github.com/foo/baz.git")
	testlib.GitRemoteAddWithName(t, "upstream", "https://github.com/upstream/bar.git")
	testlib.GitCommit(t, "commit1")
	testlib.GitTag(t, "v0.0.1")
	// Git translates the "fatal: " prefix where translations are installed.
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	t.Setenv("LANGUAGE", "de")

	ctx := testctx.Wrap(t.Context())
	require.NoError(t, Pipe{}.Run(ctx))
	require.Empty(t, ctx.Git.URL)
}

func TestSelectedRemoteError(t *testing.T) {
	for name, tc := range map[string]struct {
		remotes []string
		setup   [][]string
		raw     string
	}{
		"branch remote": {
			remotes: []string{"fork", "upstream"},
			setup:   [][]string{{"config", "branch.main.remote", "fork"}},
		},
		"branch remote with tag named like the branch": {
			remotes: []string{"fork", "upstream"},
			setup:   [][]string{{"config", "branch.main.remote", "fork"}, {"tag", "main"}},
		},
		"only remote": {
			remotes: []string{"fork"},
		},
		"only remote with a nonbreaking space": {
			remotes: []string{"fork\u00a0mirror"},
		},
		"branch remote without a value": {
			remotes: []string{"fork", "upstream"},
			raw:     "[branch \"main\"]\n\tremote\n",
		},
		"branch remote without a value, then empty": {
			remotes: []string{"fork", "upstream"},
			raw:     "[branch \"main\"]\n\tremote\n\tremote = \n",
		},
		"empty branch remote rewritten by insteadOf": {
			remotes: []string{"fork"},
			setup: [][]string{
				{"config", "branch.main.remote", ""},
				{"config", "url.https://example.invalid/rewritten.insteadOf", ""},
			},
		},
		"empty branch remote with a config error": {
			remotes: []string{"fork"},
			raw:     "[branch \"main\"]\n\tremote = \n[remote \"fork\"]\n\tpushurl\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			testlib.Mktmp(t)
			testlib.GitInit(t)
			for _, remote := range tc.remotes {
				testlib.GitRemoteAddWithName(t, remote, "https://github.com/foo/"+remote+".git")
			}
			testlib.GitCommit(t, "commit1")
			testlib.GitTag(t, "v0.0.1")

			ctx := testctx.Wrap(t.Context())
			for _, args := range append(tc.setup, []string{"config", "transfer.credentialsInUrl", "bogus"}) {
				_, err := git.Run(ctx, args...)
				require.NoError(t, err)
			}
			f, err := os.OpenFile(filepath.Join(".git", "config"), os.O_APPEND|os.O_WRONLY, 0o644)
			require.NoError(t, err)
			_, err = f.WriteString(tc.raw)
			require.NoError(t, err)
			require.NoError(t, f.Close())
			require.ErrorContains(t, Pipe{}.Run(ctx), "couldn't get remote URL")
		})
	}
}

func TestNoRemote(t *testing.T) {
	for name, setup := range map[string][][]string{
		"no branch remote":    nil,
		"empty branch remote": {{"config", "branch.main.remote", ""}},
	} {
		t.Run(name, func(t *testing.T) {
			// Tracing must not hide Git's last error line.
			t.Setenv("GIT_TRACE", "1")
			t.Setenv("GIT_TRACE2", "1")
			t.Setenv("GIT_TRACE_PERFORMANCE", "1")
			testlib.Mktmp(t)
			testlib.GitInit(t)
			testlib.GitCommit(t, "commit1")
			testlib.GitTag(t, "v0.0.1")

			var logs bytes.Buffer
			previousLog := log.Log
			log.Log = log.New(&logs)
			t.Cleanup(func() { log.Log = previousLog })

			ctx := testctx.Wrap(t.Context())
			for _, args := range setup {
				_, err := git.Run(ctx, args...)
				require.NoError(t, err)
			}
			// Redaction must not hide the diagnostic: Git's message contains "remote".
			t.Setenv("REVIEW_TOKEN", "remote")
			require.NoError(t, Pipe{}.Run(ctx))
			require.Empty(t, ctx.Git.URL)
			require.Equal(t, "v0.0.1", ctx.Git.CurrentTag)
			require.NotEmpty(t, ctx.Git.FullCommit)
			if setup == nil {
				// Git < 2.46 resolves an empty branch remote to an empty URL instead.
				require.Contains(t, logs.String(), "git has no default remote")
			}
		})
	}
}

func TestNewRepository(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	ctx := testctx.Wrap(t.Context())
	// TODO: improve this error handling
	require.Contains(t, Pipe{}.Run(ctx).Error(), `fatal: ambiguous argument 'HEAD'`)
}

// TestNoTagsNoSnapshot covers the situation where a repository
// only contains simple commits and no tags. In this case you have
// to set the --snapshot flag otherwise an error is returned.
func TestNoTagsNoSnapshot(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "first")
	ctx := testctx.Wrap(t.Context())
	ctx.Snapshot = false
	require.ErrorIs(t, Pipe{}.Run(ctx), ErrNoTag)
}

func TestDirty(t *testing.T) {
	folder := testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	dummy, err := os.Create(filepath.Join(folder, "dummy"))
	require.NoError(t, err)
	require.NoError(t, dummy.Close())
	testlib.GitAdd(t)
	testlib.GitCommit(t, "commit2")
	testlib.GitTag(t, "v0.0.1")
	require.NoError(t, os.WriteFile(dummy.Name(), []byte("lorem ipsum"), 0o644))
	t.Run("all checks up", func(t *testing.T) {
		err := Pipe{}.Run(testctx.Wrap(t.Context()))
		require.ErrorContains(t, err, "git is in a dirty state")
	})
	t.Run("skip validate is set", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context(), testctx.Skip(skips.Validate))
		testlib.AssertSkipped(t, Pipe{}.Run(ctx))
		require.True(t, ctx.Git.Dirty)
	})
	t.Run("snapshot", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context(), testctx.Snapshot)
		testlib.AssertSkipped(t, Pipe{}.Run(ctx))
		require.True(t, ctx.Git.Dirty)
	})
}

func TestRemoteURLContainsWithUsernameAndToken(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "https://gitlab-ci-token:SyYhsAghYFTvMoxw7GAg@gitlab.private.com/platform/base/poc/kink.git/releases/tag/v0.1.4")
	testlib.GitAdd(t)
	testlib.GitCommit(t, "commit2")
	testlib.GitTag(t, "v0.0.1")
	ctx := testctx.Wrap(t.Context())
	require.NoError(t, Pipe{}.Run(ctx))
}

func TestRemoteURLHTTPContainsWithUsernameAndToken(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "http://gitlab-ci-token:SyYhsAghYFTvMoxw7GAg@gitlab.private.com/platform/base/poc/kink.git")
	testlib.GitAdd(t)
	testlib.GitCommit(t, "commit2")
	testlib.GitTag(t, "v0.0.1")
	ctx := testctx.Wrap(t.Context())
	require.NoError(t, Pipe{}.Run(ctx))
	require.Equal(t, "http://gitlab.private.com/platform/base/poc/kink.git", ctx.Git.URL)
}

func TestRemoteURLContainsWithUsernameAndTokenWithInvalidURL(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "https://gitlab-ci-token:SyYhsAghYFTvMoxw7GAggitlab.com/platform/base/poc/kink.git/releases/tag/v0.1.4")
	testlib.GitAdd(t)
	testlib.GitCommit(t, "commit2")
	testlib.GitTag(t, "v0.0.1")
	ctx := testctx.Wrap(t.Context())
	require.Error(t, Pipe{}.Run(ctx))
}

func TestShallowClone(t *testing.T) {
	// build the upstream in its own directory, then shallow clone it. The
	// pipe only looks for .git/shallow, so a local clone proves the same
	// thing as cloning goreleaser from github, without the network.
	upstream := testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitCommit(t, "first")
	testlib.GitTag(t, "v0.0.1")
	testlib.GitCommit(t, "second")
	testlib.GitTag(t, "v0.0.2")

	folder := testlib.Mktmp(t)
	out, err := exec.CommandContext(
		t.Context(),
		"git", "clone",
		"--depth", "1",
		"--branch", "v0.0.2",
		// --depth is ignored for a plain local path, which clones everything.
		"file://"+filepath.ToSlash(upstream),
		folder,
	).CombinedOutput()
	require.NoError(t, err, string(out))
	require.FileExists(t, filepath.Join(folder, ".git", "shallow"))

	t.Run("all checks up", func(t *testing.T) {
		// its just a warning now
		require.NoError(t, Pipe{}.Run(testctx.Wrap(t.Context())))
	})
	t.Run("skip validate is set", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context(), testctx.Skip(skips.Validate))
		testlib.AssertSkipped(t, Pipe{}.Run(ctx))
	})
	t.Run("snapshot", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context(), testctx.Snapshot)
		testlib.AssertSkipped(t, Pipe{}.Run(ctx))
	})
}

func TestTagSortOrder(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "commit2")
	testlib.GitCommit(t, "commit3")
	testlib.GitTag(t, "v0.0.2")
	testlib.GitTag(t, "v0.0.1")
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Git: config.Git{
			TagSort: "-version:refname",
		},
	})

	require.NoError(t, Pipe{}.Run(ctx))
	require.Equal(t, "v0.0.2", ctx.Git.CurrentTag)
}

func TestTagSortOrderPrerelease(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "commit2")
	testlib.GitCommit(t, "commit3")
	testlib.GitTag(t, "v0.0.1-rc.2")
	testlib.GitTag(t, "v0.0.1")
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Git: config.Git{
			TagSort:          "-version:refname",
			PrereleaseSuffix: "-",
		},
	})

	require.NoError(t, Pipe{}.Run(ctx))
	require.Equal(t, "v0.0.1", ctx.Git.CurrentTag)
}

func TestTagIsNotLastCommit(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "commit3")
	testlib.GitTag(t, "v0.0.1")
	testlib.GitCommit(t, "commit4")
	ctx := testctx.Wrap(t.Context())
	err := Pipe{}.Run(ctx)
	require.ErrorContains(t, err, "git tag v0.0.1 was not made against commit")
	require.Contains(t, ctx.Git.Summary, "v0.0.1-1-g") // commit not represented because it changes every test
}

func TestValidState(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "commit3")
	testlib.GitTag(t, "v0.0.1")
	testlib.GitTag(t, "v0.0.2")
	testlib.GitCommit(t, "commit4")
	testlib.GitTag(t, "v0.0.3")
	ctx := testctx.Wrap(t.Context())
	require.NoError(t, Pipe{}.Run(ctx))
	require.Equal(t, "v0.0.2", ctx.Git.PreviousTag)
	require.Equal(t, "v0.0.3", ctx.Git.CurrentTag)
	require.Equal(t, "git@github.com:foo/bar.git", ctx.Git.URL)
	require.NotEmpty(t, ctx.Git.FirstCommit)
	require.False(t, ctx.Git.Dirty)
}

func TestSnapshotNoTags(t *testing.T) {
	folder := testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	path := filepath.Join(folder, "foo")
	require.NoError(t, os.WriteFile(path, []byte("initial"), 0o644))
	testlib.GitAdd(t)
	testlib.GitCommit(t, "whatever")
	for _, tt := range []struct {
		name     string
		dirty    bool
		rendered string
	}{
		{
			name:     "clean",
			rendered: "false/true/clean",
		},
		{
			name:     "dirty",
			dirty:    true,
			rendered: "true/false/dirty",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			content := "initial"
			if tt.dirty {
				content = "dirty"
			}
			require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
			ctx := testctx.Wrap(t.Context(), testctx.Snapshot)
			testlib.AssertSkipped(t, Pipe{}.Run(ctx))
			require.Equal(t, fakeInfo.CurrentTag, ctx.Git.CurrentTag)
			require.Empty(t, ctx.Git.PreviousTag)
			require.NotEmpty(t, ctx.Git.FirstCommit)
			require.Equal(t, tt.dirty, ctx.Git.Dirty)
			rendered, err := tmpl.New(ctx).Apply("{{ .IsGitDirty }}/{{ .IsGitClean }}/{{ .GitTreeState }}")
			require.NoError(t, err)
			require.Equal(t, tt.rendered, rendered)
		})
	}
}

func TestSnapshotNoCommits(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	ctx := testctx.Wrap(t.Context(), testctx.Snapshot)
	testlib.AssertSkipped(t, Pipe{}.Run(ctx))
	require.Equal(t, fakeInfo, ctx.Git)
}

func TestSnapshotWithoutRepo(t *testing.T) {
	testlib.Mktmp(t)
	var logs bytes.Buffer
	previousLog := log.Log
	log.Log = log.New(&logs)
	t.Cleanup(func() { log.Log = previousLog })

	ctx := testctx.Wrap(t.Context(), testctx.Snapshot)
	testlib.AssertSkipped(t, Pipe{}.Run(ctx))
	require.Equal(t, fakeInfo, ctx.Git)
	require.Contains(t, logs.String(), "fatal: not a git repository")
	require.Equal(t, 1, strings.Count(logs.String(), "git repository check failed"), "logs:\n%s", logs.String())
	require.Contains(t, logs.String(), "accepting to run without a git repository because this is a snapshot")
}

func TestSnapshotDirty(t *testing.T) {
	folder := testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitAdd(t)
	testlib.GitCommit(t, "whatever")
	testlib.GitTag(t, "v0.0.1")
	require.NoError(t, os.WriteFile(filepath.Join(folder, "foo"), []byte("foobar"), 0o644))
	ctx := testctx.Wrap(t.Context(), testctx.Snapshot)
	testlib.AssertSkipped(t, Pipe{}.Run(ctx))
	require.Equal(t, "v0.0.1", ctx.Git.Summary)
	require.True(t, ctx.Git.Dirty)
	rendered, err := tmpl.New(ctx).Apply("{{ .IsGitDirty }}/{{ .IsGitClean }}/{{ .GitTreeState }}")
	require.NoError(t, err)
	require.Equal(t, "true/false/dirty", rendered)
}

func TestGitNotInPath(t *testing.T) {
	t.Setenv("PATH", "")
	require.EqualError(t, Pipe{}.Run(testctx.Wrap(t.Context())), ErrNoGit.Error())
}

func TestTagFromCI(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "commit1")
	testlib.GitTag(t, "v0.0.1")
	testlib.GitTag(t, "v0.0.2")

	for _, tc := range []struct {
		envs     map[string]string
		expected string
	}{
		{expected: "v0.0.2"},
		{
			envs:     map[string]string{"GORELEASER_CURRENT_TAG": "v0.0.2"},
			expected: "v0.0.2",
		},
	} {
		for name, value := range tc.envs {
			t.Setenv(name, value)
		}

		ctx := testctx.Wrap(t.Context())
		require.NoError(t, Pipe{}.Run(ctx))
		require.Equal(t, tc.expected, ctx.Git.CurrentTag)
	}
}

func TestTagFromCINotInRepository(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "commit1")
	testlib.GitTag(t, "v0.0.1")
	t.Setenv("GORELEASER_CURRENT_TAG", "v0.0.2")

	ctx := testctx.Wrap(t.Context(), testctx.Skip(skips.Validate))
	testlib.AssertSkipped(t, Pipe{}.Run(ctx))
	require.Equal(t, "v0.0.2", ctx.Git.CurrentTag)
	require.Empty(t, ctx.Git.TagSubject)
	require.Empty(t, ctx.Git.TagContents)
	require.Empty(t, ctx.Git.TagBody)
}

func TestTagFromCINotInRepositoryValidates(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "commit1")
	testlib.GitTag(t, "v0.0.1")
	t.Setenv("GORELEASER_CURRENT_TAG", "v0.0.2")

	ctx := testctx.Wrap(t.Context())
	err := Pipe{}.Run(ctx)
	var wrongRef ErrWrongRef
	require.ErrorAs(t, err, &wrongRef)
	require.Equal(t, "v0.0.2", wrongRef.tag)
	require.Equal(t, ctx.Git.Commit, wrongRef.commit)
}

func TestNoPreviousTag(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "commit1")
	testlib.GitTag(t, "v0.0.1")
	ctx := testctx.Wrap(t.Context())
	require.NoError(t, Pipe{}.Run(ctx))
	require.Equal(t, "v0.0.1", ctx.Git.CurrentTag)
	require.Empty(t, ctx.Git.PreviousTag, "should be empty")
	require.NotEmpty(t, ctx.Git.FirstCommit, "should not be empty")
}

func TestPreviousTagFromCI(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "commit1")
	testlib.GitTag(t, "v0.0.1")
	testlib.GitCommit(t, "commit2")
	testlib.GitTag(t, "v0.0.2")

	for _, tc := range []struct {
		envs     map[string]string
		expected string
	}{
		{expected: "v0.0.1"},
		{
			envs:     map[string]string{"GORELEASER_PREVIOUS_TAG": "v0.0.2"},
			expected: "v0.0.2",
		},
	} {
		t.Run(tc.expected, func(t *testing.T) {
			for name, value := range tc.envs {
				t.Setenv(name, value)
			}

			ctx := testctx.Wrap(t.Context())
			require.NoError(t, Pipe{}.Run(ctx))
			require.Equal(t, tc.expected, ctx.Git.PreviousTag)
		})
	}
}

func TestFilterTags(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "git@github.com:foo/bar.git")
	testlib.GitCommit(t, "commit1")
	testlib.GitTag(t, "v0.0.1")
	testlib.GitCommit(t, "middle commit")
	testlib.GitTag(t, "nightly")
	testlib.GitCommit(t, "commit3")
	testlib.GitTag(t, "v0.0.2")
	testlib.GitTag(t, "v0.1.0-dev")

	t.Run("no filter", func(t *testing.T) {
		ctx := testctx.Wrap(t.Context())
		require.NoError(t, Pipe{}.Run(ctx))
		require.Equal(t, "nightly", ctx.Git.PreviousTag)
		require.Equal(t, "v0.1.0-dev", ctx.Git.CurrentTag)
	})

	t.Run("template", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Git: config.Git{
				IgnoreTags: []string{
					"{{.Env.IGNORE}}",
					"v0.0.2",
					"nightly",
				},
			},
		}, testctx.WithEnv(map[string]string{
			"IGNORE": `v0.0.1`,
		}))

		require.NoError(t, Pipe{}.Run(ctx))
		require.Empty(t, ctx.Git.PreviousTag)
		require.Equal(t, "v0.1.0-dev", ctx.Git.CurrentTag)
	})

	t.Run("invalid template", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Git: config.Git{
				IgnoreTags: []string{
					"{{.Env.Nope}}",
				},
			},
		})

		testlib.RequireTemplateError(t, Pipe{}.Run(ctx))
	})
}

func TestFilterOut(t *testing.T) {
	t.Run("no exclude returns first tag", func(t *testing.T) {
		require.Equal(t, "v1.0.0", filterOut([]string{"v1.0.0", "v0.9.0"}, nil))
	})

	t.Run("excludes matching tag", func(t *testing.T) {
		require.Equal(t, "v0.9.0", filterOut([]string{"v1.0.0", "v0.9.0"}, []string{"v1.0.0"}))
	})

	t.Run("multiple excludes: tag matching any entry is excluded", func(t *testing.T) {
		// v0.0.3 is in the exclude list, so it must not be returned
		require.Empty(t, filterOut([]string{"v0.0.3"}, []string{"v0.0.3", "v0.0.2"}))
	})

	t.Run("multiple excludes: non-matching tag is returned", func(t *testing.T) {
		require.Equal(t, "v1.0.0", filterOut([]string{"v1.0.0"}, []string{"v0.0.3", "v0.0.2"}))
	})

	t.Run("all tags excluded returns empty", func(t *testing.T) {
		require.Empty(t, filterOut([]string{"v1.0.0", "v0.9.0"}, []string{"v1.0.0", "v0.9.0"}))
	})

	t.Run("empty tags returns empty", func(t *testing.T) {
		require.Empty(t, filterOut([]string{}, []string{"v1.0.0"}))
	})
}

func TestRemoteURLUppercaseSchemeStripsCredentials(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "HTTPS://gitlab-ci-token:SyYhsAghYFTvMoxw7GAg@gitlab.private.com/platform/base/poc/kink.git")
	testlib.GitAdd(t)
	testlib.GitCommit(t, "commit2")
	testlib.GitTag(t, "v0.0.1")
	ctx := testctx.Wrap(t.Context())
	require.NoError(t, Pipe{}.Run(ctx))
	require.Equal(t, "https://gitlab.private.com/platform/base/poc/kink.git", ctx.Git.URL)
}

func TestRemoteURLMalformedOmitsCredentials(t *testing.T) {
	testlib.Mktmp(t)
	testlib.GitInit(t)
	testlib.GitRemoteAdd(t, "HTTPS://gitlab-ci-token:SyYhsAghYFTvMoxw7GAg@gitlab.private.com:invalidport/repo.git")
	testlib.GitAdd(t)
	testlib.GitCommit(t, "commit2")
	testlib.GitTag(t, "v0.0.1")
	ctx := testctx.Wrap(t.Context())
	err := Pipe{}.Run(ctx)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "SyYhsAghYFTvMoxw7GAg")
	require.NotContains(t, err.Error(), "gitlab-ci-token")
}
