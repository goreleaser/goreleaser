package client

import (
	"bytes"
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestGitClientRedactsCredentials(t *testing.T) {
	const secret = "synthetic-publication-token"
	const url = "https://synthetic-user:" + secret + "@example.invalid/repo.git"
	const safeURL = "https://example.invalid/repo.git"
	for _, stage := range []string{"success", "add", "commit", "push"} {
		t.Run(stage, func(t *testing.T) {
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist: t.TempDir(),
			}, testctx.WithEnv(map[string]string{"TAP_TOKEN": secret}))
			repo := Repo{
				Name:       "test",
				GitURL:     "https://synthetic-user:{{ .Env.TAP_TOKEN }}@example.invalid/repo.git",
				PrivateKey: testlib.MakeNewSSHKey(t, ""),
			}
			cwd := filepath.Join(ctx.Config.Dist, "git", checkoutDirName(repo.Name, url, ""))
			require.NoError(t, os.MkdirAll(cwd, 0o755))
			require.NoError(t, runGitCmd(ctx, cwd, nil, "init"))
			remote := testlib.GitMakeBareRepository(t)
			if stage == "push" {
				remote = filepath.Join(t.TempDir(), "missing.git")
			}
			require.NoError(t, runGitCmd(ctx, cwd, nil, "remote", "add", "origin", remote))
			author := config.CommitAuthor{Name: "Test", Email: "test@example.invalid"}
			switch stage {
			case "add":
				require.NoError(t, os.WriteFile(filepath.Join(cwd, ".git", "index.lock"), nil, 0o644))
			case "commit":
				author.Signing.Enabled = true
				author.Signing.Program = filepath.Join(t.TempDir(), "missing-gpg")
			}

			var logs bytes.Buffer
			previous := log.Log
			log.Log = log.New(&logs)
			log.SetLevel(log.DebugLevel)
			t.Cleanup(func() { log.Log = previous })

			err := NewGitUploadClient("").CreateFile(ctx, author, repo, []byte("content"), "file.txt", "publish")
			if stage == "success" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "git: failed to "+stage)
				require.Contains(t, err.Error(), safeURL)
				require.NotContains(t, err.Error(), secret)
				require.NotContains(t, err.Error(), "synthetic-user")
			}
			require.Contains(t, logs.String(), "pushing")
			require.Contains(t, logs.String(), safeURL)
			require.NotContains(t, logs.String(), secret)
			require.NotContains(t, logs.String(), "synthetic-user")
		})
	}
}

func TestRunGitCmdRedactsCredentials(t *testing.T) {
	ctx := testctx.Wrap(t.Context())
	cwd := t.TempDir()
	require.NoError(t, runGitCmd(ctx, cwd, nil, "init"))
	err := runGitCmd(ctx, cwd, nil, "remote", "get-url",
		"https://synthetic-user:synthetic-password@example.invalid/repo.git")
	require.ErrorContains(t, err, "https://example.invalid/repo.git")
	require.NotContains(t, err.Error(), "synthetic-user")
	require.NotContains(t, err.Error(), "synthetic-password")
}

func TestCloneRepoRedactsCredentials(t *testing.T) {
	ctx := testctx.Wrap(t.Context())
	url := "file://synthetic-user:synthetic-password@" + filepath.ToSlash(filepath.Join(t.TempDir(), "missing.git"))
	var logs bytes.Buffer
	previous := log.Log
	log.Log = log.New(&logs)
	log.SetLevel(log.DebugLevel)
	t.Cleanup(func() { log.Log = previous })

	err := cloneRepo(ctx, t.TempDir(), url, "clone", nil)
	require.ErrorContains(t, err, "failed to clone local repository")
	require.NotContains(t, err.Error(), "synthetic-user")
	require.NotContains(t, err.Error(), "synthetic-password")
	require.Contains(t, logs.String(), "cloning")
	require.NotContains(t, logs.String(), "synthetic-user")
	require.NotContains(t, logs.String(), "synthetic-password")
}

func TestGitClient(t *testing.T) {
	t.Parallel()

	sshKey := testlib.MakeNewSSHKey(t, "")

	author := config.CommitAuthor{
		Name:  "Foo",
		Email: "foo@bar.com",
	}

	t.Run("full", func(t *testing.T) {
		url := testlib.GitMakeBareRepository(t)
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{
			GitURL:     url,
			PrivateKey: sshKey,
			Name:       "test1",
		}
		cli := NewGitUploadClient(repo.Branch)
		require.NoError(t, cli.CreateFiles(
			ctx,
			author,
			repo,
			"hey test",
			[]RepoFile{
				{
					Content: []byte("fake content"),
					Path:    "fake.txt",
				},
				{
					Content: []byte("fake2 content"),
					Path:    "fake2.txt",
				},
				{
					Content: []byte("fake content updated"),
					Path:    "fake.txt",
				},
			},
		))
		require.Equal(t, "fake content updated", string(testlib.CatFileFromBareRepository(t, url, "fake.txt")))
		require.Equal(t, "fake2 content", string(testlib.CatFileFromBareRepository(t, url, "fake2.txt")))
	})

	t.Run("with new branch", func(t *testing.T) {
		url := testlib.GitMakeBareRepository(t)
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{
			GitURL:     url,
			PrivateKey: sshKey,
			Name:       "test1",
			Branch:     "new-branch",
		}
		cli := NewGitUploadClient(repo.Branch)
		require.NoError(t, cli.CreateFiles(
			ctx,
			author,
			repo,
			"hey test",
			[]RepoFile{
				{
					Content: []byte("fake content"),
					Path:    "fake.txt",
				},
				{
					Content: []byte("fake2 content"),
					Path:    "fake2.txt",
				},
				{
					Content: []byte("fake content updated"),
					Path:    "fake.txt",
				},
			},
		))
		for path, content := range map[string]string{
			"fake.txt":  "fake content updated",
			"fake2.txt": "fake2 content",
		} {
			require.Equal(
				t, content,
				string(testlib.CatFileFromBareRepositoryOnBranch(
					t, url,
					repo.Branch,
					path,
				)),
			)
		}
	})

	t.Run("no repo name", func(t *testing.T) {
		url := testlib.GitMakeBareRepository(t)
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{
			GitURL:     url,
			PrivateKey: sshKey,
		}
		cli := NewGitUploadClient(repo.Branch)
		require.NoError(t, cli.CreateFile(
			ctx,
			author,
			repo,
			[]byte("fake content"),
			"fake.txt",
			"hey test",
		))
		require.NoError(t, cli.CreateFile(
			ctx,
			author,
			repo,
			[]byte("fake content 2"),
			"fake.txt",
			"hey test 2",
		))
		require.Equal(t, "fake content 2", string(testlib.CatFileFromBareRepository(t, url, "fake.txt")))
	})
	t.Run("bad url", func(t *testing.T) {
		t.Parallel()
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{
			GitURL: "{{ .Nope }}",
		}
		cli := NewGitUploadClient(repo.Branch)
		testlib.RequireTemplateError(t, cli.CreateFile(
			ctx,
			author,
			repo,
			[]byte{},
			"filename",
			"msg",
		))
	})
	t.Run("clone fail", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{
			GitURL:        "git@localhost:nope/nopenopenopenope",
			PrivateKey:    sshKey,
			GitSSHCommand: `ssh -i "{{ .KeyPath }}" -o StrictHostKeyChecking=accept-new -o ConnectTimeout=1 -o BatchMode=yes -F /dev/null`,
		}
		cli := NewGitUploadClient(repo.Branch)
		err := cli.CreateFile(
			ctx,
			author,
			repo,
			[]byte{},
			"filename",
			"msg",
		)
		require.ErrorContains(t, err, "failed to clone")
	})
	t.Run("bad ssh cmd", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{
			GitURL:        testlib.GitMakeBareRepository(t),
			PrivateKey:    sshKey,
			GitSSHCommand: "{{.Foo}}",
		}
		cli := NewGitUploadClient(repo.Branch)
		testlib.RequireTemplateError(t, cli.CreateFile(
			ctx,
			author,
			repo,
			[]byte{},
			"filename",
			"msg",
		))
	})
	t.Run("empty url", func(t *testing.T) {
		t.Parallel()
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{}
		cli := NewGitUploadClient(repo.Branch)
		require.EqualError(t, cli.CreateFile(
			ctx,
			author,
			repo,
			[]byte{},
			"filename",
			"msg",
		), "url is empty")
	})
	t.Run("bad ssh cmd template", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{
			GitURL:     testlib.GitMakeBareRepository(t),
			PrivateKey: "{{.Foo}}",
		}
		cli := NewGitUploadClient(repo.Branch)
		testlib.RequireTemplateError(t, cli.CreateFile(
			ctx,
			author,
			repo,
			[]byte{},
			"filename",
			"msg",
		))
	})
	t.Run("bad key path", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{
			GitURL:     testlib.GitMakeBareRepository(t),
			PrivateKey: "./nope",
		}
		cli := NewGitUploadClient(repo.Branch)
		require.Error(t, cli.CreateFile(
			ctx,
			author,
			repo,
			[]byte{},
			"filename",
			"msg",
		))
	})
}

func TestKeyPath(t *testing.T) {
	t.Parallel()

	sshKey := testlib.MakeNewSSHKey(t, "")

	t.Run("with valid path", func(t *testing.T) {
		t.Parallel()
		result, cleanup, err := keyPath(sshKey)
		require.NoError(t, err)
		require.Nil(t, cleanup)
		require.Equal(t, sshKey, result)
	})
	t.Run("with invalid path", func(t *testing.T) {
		t.Parallel()
		result, cleanup, err := keyPath("testdata/nope")
		require.ErrorIs(t, err, os.ErrNotExist)
		require.Nil(t, cleanup)
		require.Empty(t, result)
	})

	t.Run("with password protected key path", func(t *testing.T) {
		t.Parallel()
		path := testlib.MakeNewSSHKey(t, "pwd")
		bts, err := os.ReadFile(path)
		require.NoError(t, err)

		result, cleanup, err := keyPath(string(bts))
		require.EqualError(t, err, "git: key is password-protected")
		require.Nil(t, cleanup)
		require.Empty(t, result)
	})

	t.Run("with key", func(t *testing.T) {
		t.Parallel()

		_, cleanup, err := keyPath(sshKey)
		require.NoError(t, err)
		require.Nil(t, cleanup)
	})

	t.Run("empty", func(t *testing.T) {
		t.Parallel()
		result, cleanup, err := keyPath("")
		require.EqualError(t, err, `private_key is empty`)
		require.Nil(t, cleanup)
		require.Empty(t, result)
	})

	t.Run("with invalid EOF", func(t *testing.T) {
		t.Parallel()
		bts, err := os.ReadFile(sshKey)
		require.NoError(t, err)

		result, cleanup, err := keyPath(strings.TrimSpace(string(bts)))
		require.NoError(t, err)
		require.NotNil(t, cleanup)

		resultbts, err := os.ReadFile(result)
		require.NoError(t, err)
		require.Equal(t, string(bts), string(resultbts))
		require.NoError(t, cleanup())
		require.NoFileExists(t, result)
	})
}

func TestGitClientRemovesInlinePrivateKey(t *testing.T) {
	author := config.CommitAuthor{
		Name:  "Foo",
		Email: "foo@bar.com",
	}
	sshKey := testlib.MakeNewSSHKey(t, "")
	bts, err := os.ReadFile(sshKey)
	require.NoError(t, err)
	inlineKey := string(bts)

	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	t.Setenv("TMP", temp)
	t.Setenv("TEMP", temp)

	requireNoGeneratedKeys := func(tb testing.TB) {
		tb.Helper()
		entries, err := os.ReadDir(temp)
		require.NoError(tb, err)
		for _, entry := range entries {
			require.False(tb, strings.HasPrefix(entry.Name(), "id_"), "generated key %q was not removed", entry.Name())
		}
	}

	t.Run("success", func(t *testing.T) {
		url := testlib.GitMakeBareRepository(t)
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{
			GitURL:     url,
			PrivateKey: inlineKey,
			Name:       "inline-key-success",
		}
		cli := NewGitUploadClient(repo.Branch)
		require.NoError(t, cli.CreateFile(ctx, author, repo, []byte("content"), "file.txt", "add file"))
		requireNoGeneratedKeys(t)
	})

	t.Run("clone failure", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{
			GitURL:        "git@localhost:nope/nopenopenopenope",
			PrivateKey:    inlineKey,
			GitSSHCommand: `ssh -i "{{ .KeyPath }}" -o StrictHostKeyChecking=accept-new -o ConnectTimeout=1 -o BatchMode=yes -F /dev/null`,
		}
		cli := NewGitUploadClient(repo.Branch)
		err := cli.CreateFile(ctx, author, repo, []byte{}, "filename", "msg")
		require.ErrorContains(t, err, "failed to clone")
		requireNoGeneratedKeys(t)
	})

	t.Run("ssh command template failure", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{
			GitURL:        testlib.GitMakeBareRepository(t),
			PrivateKey:    inlineKey,
			GitSSHCommand: "{{.Foo}}",
		}
		cli := NewGitUploadClient(repo.Branch)
		testlib.RequireTemplateError(t, cli.CreateFile(ctx, author, repo, []byte{}, "filename", "msg"))
		requireNoGeneratedKeys(t)
	})

	t.Run("caller-owned path", func(t *testing.T) {
		url := testlib.GitMakeBareRepository(t)
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{
			GitURL:     url,
			PrivateKey: sshKey,
			Name:       "caller-owned-key",
		}
		cli := NewGitUploadClient(repo.Branch)
		require.NoError(t, cli.CreateFile(ctx, author, repo, []byte("content"), "file.txt", "add file"))
		require.FileExists(t, sshKey)
		requireNoGeneratedKeys(t)
	})
}

func TestGitClientExistingBranch(t *testing.T) {
	sshKey := testlib.MakeNewSSHKey(t, "")
	author := config.CommitAuthor{Name: "Foo", Email: "foo@bar.com"}
	url := testlib.GitMakeBareRepository(t)

	// each file is pushed from a new clone, as separate releases would do.
	push := func(tb testing.TB, branch, file string) {
		tb.Helper()
		ctx := testctx.WrapWithCfg(tb.Context(), config.Project{Dist: tb.TempDir()})
		repo := Repo{GitURL: url, PrivateKey: sshKey, Name: "test", Branch: branch}
		require.NoError(tb, NewGitUploadClient(branch).CreateFile(ctx, author, repo, []byte(file), file, "add "+file))
	}

	push(t, "master", "a.txt")
	push(t, "feat/x", "b.txt")

	// "master" is what the clone checks out, "feat/x" only exists as a remote
	// branch.
	push(t, "master", "c.txt")
	push(t, "feat/x", "d.txt")

	require.Equal(t, "a.txt\nc.txt", gitInBare(t, url, "ls-tree", "--name-only", "-r", "master"))
	require.Equal(t, "a.txt\nb.txt\nd.txt", gitInBare(t, url, "ls-tree", "--name-only", "-r", "feat/x"))
}

func TestGitClientUnchangedFiles(t *testing.T) {
	sshKey := testlib.MakeNewSSHKey(t, "")
	author := config.CommitAuthor{Name: "Foo", Email: "foo@bar.com"}

	for name, branch := range map[string]string{
		"default branch": "",
		"named branch":   "feat/x",
	} {
		t.Run(name, func(t *testing.T) {
			url := testlib.GitMakeBareRepository(t)
			ref := cmp.Or(branch, "master")
			push := func(tb testing.TB, dist, content string) {
				tb.Helper()
				ctx := testctx.WrapWithCfg(tb.Context(), config.Project{Dist: dist})
				repo := Repo{GitURL: url, PrivateKey: sshKey, Name: "test", Branch: branch}
				require.NoError(tb, NewGitUploadClient(branch).CreateFile(ctx, author, repo, []byte(content), "/a.txt", "update"))
			}

			dist := t.TempDir()
			push(t, dist, "v1")
			head := gitInBare(t, url, "rev-parse", ref)

			// same checkout, and a new clone as in a new run.
			push(t, dist, "v1")
			push(t, t.TempDir(), "v1")
			require.Equal(t, head, gitInBare(t, url, "rev-parse", ref))

			push(t, t.TempDir(), "v2")
			require.Equal(t, "2", gitInBare(t, url, "rev-list", "--count", ref))
			require.Equal(t, "v2", gitInBare(t, url, "show", ref+":a.txt"))
		})
	}
}

func TestGitClientIgnoredFile(t *testing.T) {
	url := testlib.GitMakeBareRepository(t)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{Dist: t.TempDir()})
	author := config.CommitAuthor{Name: "Foo", Email: "foo@bar.com"}
	repo := Repo{GitURL: url, PrivateKey: testlib.MakeNewSSHKey(t, ""), Name: "test"}
	cli := NewGitUploadClient("")
	require.NoError(t, cli.CreateFile(ctx, author, repo, []byte("*.rb\n"), ".gitignore", "ignore"))
	require.ErrorContains(
		t,
		cli.CreateFile(ctx, author, repo, []byte("cask"), "Casks/a.rb", "update"),
		"files were not added",
	)
}

// a commit that could not be pushed must still be pushed by the next attempt,
// even though that attempt has nothing left to commit.
func TestGitClientPushesEarlierCommit(t *testing.T) {
	url := testlib.GitMakeBareRepository(t)
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{Dist: t.TempDir()})
	author := config.CommitAuthor{Name: "Foo", Email: "foo@bar.com"}
	repo := Repo{GitURL: url, PrivateKey: testlib.MakeNewSSHKey(t, ""), Name: "test"}
	push := func(content string) error {
		return NewGitUploadClient("").CreateFile(ctx, author, repo, []byte(content), "a.txt", "update")
	}
	require.NoError(t, push("v1"))

	// makes the repository reject pushes.
	gitInBare(t, url, "config", "receive.hideRefs", "refs/heads")
	require.ErrorContains(t, push("v2"), "failed to push")
	gitInBare(t, url, "config", "--unset", "receive.hideRefs")

	require.NoError(t, push("v2"))
	require.Equal(t, "v2", gitInBare(t, url, "show", "master:a.txt"))
}

func TestGitClientUsesRepositorySpecificCheckout(t *testing.T) {
	sshKey := testlib.MakeNewSSHKey(t, "")
	author := config.CommitAuthor{
		Name:  "Foo",
		Email: "foo@bar.com",
	}
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: t.TempDir(),
	})
	cli := NewGitUploadClient("main")

	first := testlib.GitMakeBareRepository(t)
	second := testlib.GitMakeBareRepository(t)
	repo := Repo{
		PrivateKey: sshKey,
		Name:       "homebrew-tap",
		Branch:     "main",
	}

	repo.GitURL = first
	require.NoError(t, cli.CreateFile(ctx, author, repo, []byte("first"), "first.rb", "add first"))

	repo.GitURL = second
	require.NoError(t, cli.CreateFile(ctx, author, repo, []byte("second"), "second.rb", "add second"))

	require.Equal(t, "first.rb", gitInBare(t, first, "ls-tree", "--name-only", "-r", "main"))
	require.Equal(t, "second.rb", gitInBare(t, second, "ls-tree", "--name-only", "-r", "main"))
}

func TestGitClientKeepsCheckoutInsideDist(t *testing.T) {
	dist := filepath.Join(t.TempDir(), "dist")
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{Dist: dist})
	url := testlib.GitMakeBareRepository(t)
	repo := Repo{
		GitURL:     url,
		PrivateKey: testlib.MakeNewSSHKey(t, ""),
		Name:       "../../../outside",
		Branch:     "feat/x",
	}
	author := config.CommitAuthor{Name: "Foo", Email: "foo@bar.com"}
	require.NoError(t, NewGitUploadClient(repo.Branch).CreateFile(ctx, author, repo, []byte("a"), "a.txt", "add a"))

	entries, err := os.ReadDir(filepath.Join(dist, "git"))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.FileExists(t, filepath.Join(dist, "git", entries[0].Name(), "a.txt"))
}

func TestGitClientTreatsOperandsAsArguments(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{Dist: t.TempDir()})
	author := config.CommitAuthor{Name: "Foo", Email: "foo@bar.com"}
	sshKey := testlib.MakeNewSSHKey(t, "")

	t.Run("url", func(t *testing.T) {
		repo := Repo{GitURL: "--not-a-flag", PrivateKey: sshKey, Name: "test"}
		err := NewGitUploadClient("").CreateFile(ctx, author, repo, []byte("a"), "a.txt", "add a")
		require.ErrorContains(t, err, "'--not-a-flag' does not exist")
	})

	t.Run("branch", func(t *testing.T) {
		url := testlib.GitMakeBareRepository(t)
		repo := Repo{GitURL: url, PrivateKey: sshKey, Name: "test"}
		require.NoError(t, NewGitUploadClient("").CreateFile(ctx, author, repo, []byte("a"), "a.txt", "add a"))
		err := NewGitUploadClient("--detach").CreateFile(ctx, author, repo, []byte("b"), "b.txt", "add b")
		require.ErrorContains(t, err, "'--detach' is not a valid branch name")
	})
}

func TestGitClientDoesNotWriteThroughSymlinks(t *testing.T) {
	sshKey := testlib.MakeNewSSHKey(t, "")
	author := config.CommitAuthor{Name: "Foo", Email: "foo@bar.com"}

	for _, tt := range []struct {
		name     string
		link     string // symlink created inside the clone
		file     bool   // link points to the outside file instead of its dir
		relative bool   // link target is relative to the clone
		path     string // path given to CreateFile
	}{
		{name: "file", link: "file.rb", file: true, path: "file.rb"},
		{name: "directory", link: "Formula", path: "Formula/file.rb"},
		{name: "relative file", link: "file.rb", file: true, relative: true, path: "file.rb"},
		{name: "relative directory", link: "Formula", relative: true, path: "Formula/file.rb"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			url := testlib.GitMakeBareRepository(t)
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{Dist: t.TempDir()})
			repo := Repo{GitURL: url, PrivateKey: sshKey, Name: "symlinks"}
			cli := NewGitUploadClient(repo.Branch)
			require.NoError(t, cli.CreateFile(ctx, author, repo, []byte("seed"), "seed.txt", "seed"))

			outside := t.TempDir()
			target := filepath.Join(outside, "file.rb")
			require.NoError(t, os.WriteFile(target, []byte("outside"), 0o644))
			if tt.file {
				outside = target
			}
			cwd := filepath.Join(ctx.Config.Dist, "git", checkoutDirName(repo.Name, url, repo.Branch))
			if tt.relative {
				rel, err := filepath.Rel(cwd, outside)
				require.NoError(t, err)
				outside = rel
			}
			if err := os.Symlink(outside, filepath.Join(cwd, tt.link)); err != nil {
				t.Skipf("cannot create symlinks: %v", err)
			}

			err := cli.CreateFile(ctx, author, repo, []byte("changed"), tt.path, "write")
			require.ErrorContains(t, err, tt.path)

			bts, err := os.ReadFile(target)
			require.NoError(t, err)
			require.Equal(t, "outside", string(bts))
		})
	}
}

func TestGitClientWithSigning(t *testing.T) {
	t.Parallel()

	sshKey := testlib.MakeNewSSHKey(t, "")

	t.Run("commit signing enabled", func(t *testing.T) {
		t.Parallel()
		author := config.CommitAuthor{
			Name:  "Foo",
			Email: "foo@bar.com",
			Signing: config.CommitSigning{
				Enabled: true,
				Key:     "ABC123DEF456",
				Program: "/usr/bin/gpg",
				Format:  "openpgp",
			},
		}

		url := testlib.GitMakeBareRepository(t)
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{
			GitURL:     url,
			PrivateKey: sshKey,
			Name:       "test-signing",
		}
		cli := NewGitUploadClient(repo.Branch)

		err := cli.CreateFile(
			ctx,
			author,
			repo,
			[]byte("test content with signing"),
			"signed.txt",
			"test signed commit",
		)
		require.ErrorContains(t, err, "gpg")
	})

	t.Run("commit signing disabled", func(t *testing.T) {
		t.Parallel()
		author := config.CommitAuthor{
			Name:  "Foo",
			Email: "foo@bar.com",
			Signing: config.CommitSigning{
				Enabled: false,
			},
		}

		url := testlib.GitMakeBareRepository(t)
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{
			GitURL:     url,
			PrivateKey: sshKey,
			Name:       "test-no-signing",
		}
		cli := NewGitUploadClient(repo.Branch)

		require.NoError(t, cli.CreateFile(
			ctx,
			author,
			repo,
			[]byte("test content without signing"),
			"unsigned.txt",
			"test unsigned commit",
		))
	})

	t.Run("commit signing with ssh format", func(t *testing.T) {
		t.Parallel()
		author := config.CommitAuthor{
			Name:  "Foo",
			Email: "foo@bar.com",
			Signing: config.CommitSigning{
				Enabled: true,
				Key:     "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG...",
				Format:  "ssh",
			},
		}

		url := testlib.GitMakeBareRepository(t)
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: t.TempDir(),
		})

		repo := Repo{
			GitURL:     url,
			PrivateKey: sshKey,
			Name:       "test-ssh-signing",
		}
		cli := NewGitUploadClient(repo.Branch)

		err := cli.CreateFile(
			ctx,
			author,
			repo,
			[]byte("test content with ssh signing"),
			"ssh-signed.txt",
			"test ssh signed commit",
		)
		if testlib.IsWindows() {
			require.Error(t, err)
			return
		}
		require.ErrorContains(t, err, "public key")
	})
}

func TestCommitConfigFlags(t *testing.T) {
	t.Parallel()
	base := func(extra ...string) []string {
		return append([]string{
			"-c", "user.name=Foo",
			"-c", "user.email=foo@bar.com",
		}, extra...)
	}
	for _, tt := range []struct {
		name     string
		signing  config.CommitSigning
		expected []string
	}{
		{
			name:     "disabled",
			expected: base("-c", "commit.gpgSign=false"),
		},
		{
			name: "disabled ignores the other options",
			signing: config.CommitSigning{
				Key:     "test-signing-key",
				Program: "/usr/bin/gpg",
				Format:  "ssh",
			},
			expected: base("-c", "commit.gpgSign=false"),
		},
		{
			name:     "enabled with no options",
			signing:  config.CommitSigning{Enabled: true},
			expected: base("-c", "commit.gpgSign=true"),
		},
		{
			name: "enabled with all options",
			signing: config.CommitSigning{
				Enabled: true,
				Key:     "test-signing-key",
				Program: "/usr/bin/gpg",
				Format:  "ssh",
			},
			expected: base(
				"-c", "commit.gpgSign=true",
				"-c", "user.signingKey=test-signing-key",
				"-c", "gpg.program=/usr/bin/gpg",
				"-c", "gpg.format=ssh",
			),
		},
		{
			name:    "enabled with the default format",
			signing: config.CommitSigning{Enabled: true, Format: "openpgp"},
			expected: base(
				"-c", "commit.gpgSign=true",
				"-c", "gpg.format=openpgp",
			),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.expected, commitConfigFlags(config.CommitAuthor{
				Name:    "Foo",
				Email:   "foo@bar.com",
				Signing: tt.signing,
			}))
		})
	}
}

// gitInBare runs git against a bare repository. It uses --git-dir because
// -C is rejected when safe.bareRepository is set to explicit.
func gitInBare(tb testing.TB, bare string, args ...string) string {
	tb.Helper()
	out, err := exec.CommandContext(
		tb.Context(),
		"git",
		append([]string{"--git-dir=" + bare}, args...)...,
	).CombinedOutput()
	require.NoError(tb, err, string(out))
	return strings.TrimSpace(string(out))
}

func TestGitClientReconfiguresReusedCheckout(t *testing.T) {
	sshKey := testlib.MakeNewSSHKey(t, "")

	t.Run("commit author", func(t *testing.T) {
		url := testlib.GitMakeBareRepository(t)
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{Dist: t.TempDir()})
		repo := Repo{GitURL: url, PrivateKey: sshKey, Name: "reused-author"}
		cli := NewGitUploadClient(repo.Branch)

		require.NoError(t, cli.CreateFile(ctx, config.CommitAuthor{
			Name: "First", Email: "first@example.com",
		}, repo, []byte("first"), "file.txt", "first"))
		require.NoError(t, cli.CreateFile(ctx, config.CommitAuthor{
			Name: "Second", Email: "second@example.com",
		}, repo, []byte("second"), "file.txt", "second"))

		require.Equal(
			t,
			"Second <second@example.com>",
			gitInBare(t, url, "log", "master", "-1", "--format=%an <%ae>"),
		)
	})

	t.Run("signing does not leak to the next caller", func(t *testing.T) {
		url := testlib.GitMakeBareRepository(t)
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{Dist: t.TempDir()})
		repo := Repo{GitURL: url, PrivateKey: sshKey, Name: "reused-signing"}
		cli := NewGitUploadClient(repo.Branch)
		// A program that cannot exist, so that the result does not depend on a
		// gpg installation or on the keyring of whoever runs the tests.
		const programName = "not-gpg"
		program := filepath.Join(t.TempDir(), programName)

		require.NoError(t, cli.CreateFile(ctx, config.CommitAuthor{
			Name: "First", Email: "first@example.com",
		}, repo, []byte("first"), "file.txt", "first"))

		err := cli.CreateFile(ctx, config.CommitAuthor{
			Name:  "Second",
			Email: "second@example.com",
			Signing: config.CommitSigning{
				Enabled: true,
				Key:     "test-signing-key",
				Program: program,
			},
		}, repo, []byte("second"), "file.txt", "second")
		// git names the program it could not run, which shows that gpg.program
		// reached it. Only the base name is matched, because git rewrites path
		// separators on Windows.
		require.ErrorContains(t, err, programName)

		require.NoError(t, cli.CreateFile(ctx, config.CommitAuthor{
			Name: "Third", Email: "third@example.com",
		}, repo, []byte("third"), "file.txt", "third"))

		require.Equal(
			t,
			"Third <third@example.com>",
			gitInBare(t, url, "log", "master", "-1", "--format=%an <%ae>"),
		)
		require.NotContains(
			t,
			gitInBare(t, url, "cat-file", "commit", "master"),
			"gpgsig",
			"the third commit must not be signed",
		)
	})
}

func TestRepoFromURL(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		url  string
	}{
		{"goreleaser", "git@github.com:goreleaser/goreleaser.git"},
		{"nfpm", "https://github.com/goreleaser/nfpm"},
		{"test", "https://myserver.git/foo/test.git"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.name, nameFromURL(tt.url))
		})
	}
}
