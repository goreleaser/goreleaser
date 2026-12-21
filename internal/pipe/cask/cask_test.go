package cask

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/client"
	"github.com/goreleaser/goreleaser/v2/internal/golden"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/metadata"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/stretchr/testify/require"
)

//go:embed testdata/github.rb
var githubrb []byte

func TestContinueOnError(t *testing.T) {
	require.True(t, Pipe{}.ContinueOnError())
}

func TestDescription(t *testing.T) {
	require.NotEmpty(t, Pipe{}.String())
}

func TestNameWithDash(t *testing.T) {
	require.Equal(t, "somebinary", caskNameFor("SomeBinary"))
}

func TestNameNumberThenWord(t *testing.T) {
	require.Equal(t, "baton-1password", caskNameFor("Baton 1password"))
}

func TestNameWithUnderline(t *testing.T) {
	require.Equal(t, "some_binary", caskNameFor("somE_binarY"))
}

// TODO:
// func TestNameWithDots(t *testing.T) {
// 	require.Equal(t, "Binaryv000", caskNameFor("binaryv0.0.0"))
// }

func TestNameWithAT(t *testing.T) {
	require.Equal(t, "some-binary@1", caskNameFor("some binary@1"))
}

func TestSimpleName(t *testing.T) {
	require.Equal(t, "binary", caskNameFor("binary"))
}

var defaultTemplateData = templateData{
	Description: "Some desc",
	Homepage:    "https://google.com",
	Binaries:    []string{"mybin"},
	Completions: config.HomebrewCaskCompletions{
		Fish: "mybin.fish",
		Bash: "mybin.bash",
		Zsh:  "mybin.zsh",
	},
	Manpages: []string{
		"mybin.1.gz",
		"mybin2.1.gz",
	},
	Name:                 "test",
	Version:              "0.1.3",
	HasOnlyAmd64MacOsPkg: false,
	LinuxPackages: []releasePackage{
		{
			URL: downloadURL{
				Download: "https://github.com/caarlos0/test/releases/download/v0.1.3/test_Linux_x86_64.tar.gz",
			},
			SHA256: "1633f61598ab0791e213135923624eb342196b3494909c91899bcd0560f84c67",
			OS:     "linux",
			Arch:   "amd64",
		},
		{
			URL: downloadURL{
				Download: "https://github.com/caarlos0/test/releases/download/v0.1.3/test_Arm64.tar.gz",
			},
			SHA256: "1633f61598ab0791e213135923624eb342196b3494909c91899bcd0560f84c67",
			OS:     "linux",
			Arch:   "arm64",
		},
	},
	MacOSPackages: []releasePackage{
		{
			URL: downloadURL{
				Download: "https://github.com/caarlos0/test/releases/download/v0.1.3/test_Darwin_x86_64.tar.gz",
			},
			SHA256: "1633f61598ab0791e213135923624eb342196b3494909c91899bcd0560f84c68",
			OS:     "darwin",
			Arch:   "amd64",
		},
		{
			URL: downloadURL{
				Download: "https://github.com/caarlos0/test/releases/download/v0.1.3/test_Darwin_arm64.tar.gz",
			},
			SHA256: "1df5fdc2bad4ed4c28fbdc77b6c542988c0dc0e2ae34e0dc912bbb1c66646c58",
			OS:     "darwin",
			Arch:   "arm64",
		},
	},
}

func assertDefaultTemplateData(t *testing.T, cask string) {
	t.Helper()
	require.Contains(t, cask, "cask \"test\" do")
	require.Contains(t, cask, `homepage "https://google.com"`)
	require.Contains(t, cask, `url "https://github.com/caarlos0/test/releases/download/v0.1.3/test_Darwin_x86_64.tar.gz"`)
	require.Contains(t, cask, `sha256 "1633f61598ab0791e213135923624eb342196b3494909c91899bcd0560f84c68"`)
	require.Contains(t, cask, `version "0.1.3"`)
}

func TestGenerateCompletionsFromExecutable(t *testing.T) {
	data := defaultTemplateData
	data.GenerateCompletionsFromExecutable = config.HomebrewCaskGeneratedCompletions{
		Executable: "bin/myapp",
	}
	cask, err := doBuildCask(testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foo",
	}), data)
	require.NoError(t, err)
	golden.RequireEqualRb(t, []byte(cask))
}

func TestGenerateCompletionsFromExecutableAllOptions(t *testing.T) {
	data := defaultTemplateData
	data.GenerateCompletionsFromExecutable = config.HomebrewCaskGeneratedCompletions{
		Executable:           "bin/myapp",
		Args:                 []string{"completions"},
		BaseName:             "myapp",
		ShellParameterFormat: "cobra",
		Shells:               []string{"bash", "zsh", "fish", "pwsh"},
	}
	cask, err := doBuildCask(testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foo",
	}), data)
	require.NoError(t, err)
	golden.RequireEqualRb(t, []byte(cask))
}

func TestFullCask(t *testing.T) {
	data := defaultTemplateData
	data.Caveats = "Here are some caveats"
	data.Dependencies = []config.HomebrewCaskDependency{
		{Formula: "goreleaser"},
		{Cask: "goreleaser"},
	}
	data.Conflicts = []config.HomebrewCaskConflict{
		{Formula: "goreleaser"},
		{Cask: "goreleaser"},
	}
	data.Hooks = config.HomebrewCaskHooks{
		Pre: config.HomebrewCaskHook{
			Install:   "pre-install",
			Uninstall: "pre-uninstall",
		},
		Post: config.HomebrewCaskHook{
			Install:   "post-install",
			Uninstall: "post-uninstall",
		},
	}
	data.CustomBlock = `# A custom block
# This particular case is a comment and a module.
# https://docs.brew.sh/Cask-Cookbook#arbitrary-ruby-methods
module Utils
  def self.arbitrary_method
    "arbitrary_method"
  end
end
`
	cask, err := doBuildCask(testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foo",
	}),

		data)
	require.NoError(t, err)

	golden.RequireEqualRb(t, []byte(cask))
}

func TestFullCaskLinuxOnly(t *testing.T) {
	data := defaultTemplateData
	data.MacOSPackages = []releasePackage{}
	cask, err := doBuildCask(testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foo",
	}),

		data)
	require.NoError(t, err)

	golden.RequireEqualRb(t, []byte(cask))
}

func TestFullCaskMacOSOnly(t *testing.T) {
	data := defaultTemplateData
	data.LinuxPackages = []releasePackage{}
	cask, err := doBuildCask(testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "foo",
	}),

		data)
	require.NoError(t, err)

	golden.RequireEqualRb(t, []byte(cask))
}

// https://github.com/goreleaser/goreleaser/issues/7217
// When builds.ignore leaves a single arch per OS, the cask must declare
// `depends_on arch:` and keep the stanzas flat: brew's readall (os=all,
// arch=all) rejects on_arm/on_intel-only casks with "Missing URL" / "Missing
// Linux stanzas" otherwise.
func TestCaskSingleArchPerOS(t *testing.T) {
	t.Run("arm64-mac-amd64-linux", func(t *testing.T) {
		requireCaskSingleArchPerOS(t, "arm64", "amd64")
	})
	t.Run("amd64-mac-arm64-linux", func(t *testing.T) {
		requireCaskSingleArchPerOS(t, "amd64", "arm64")
	})
}

func requireCaskSingleArchPerOS(t *testing.T, macArch, linuxArch string) {
	t.Helper()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "test",
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))
	folder := t.TempDir()
	for name, target := range map[string][2]string{
		"test_1.0.0_darwin_" + macArch + ".tar.gz":  {"darwin", macArch},
		"test_1.0.0_linux_" + linuxArch + ".tar.gz": {"linux", linuxArch},
	} {
		path := filepath.Join(folder, name)
		f, err := os.Create(path)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		ctx.Artifacts.Add(&artifact.Artifact{
			Name:   name,
			Path:   path,
			Goos:   target[0],
			Goarch: target[1],
			Type:   artifact.UploadableArchive,
			Extra: map[string]any{
				artifact.ExtraID:       "test",
				artifact.ExtraFormat:   "tar.gz",
				artifact.ExtraBinaries: []string{"test"},
			},
		})
	}

	data, err := dataFor(ctx, config.HomebrewCask{Name: "test"}, client.NewMock(), ctx.Artifacts.List())
	require.NoError(t, err)
	require.Equal(t, macArch, data.SingleMacOSArch)
	require.Equal(t, linuxArch, data.SingleLinuxArch)

	cask, err := doBuildCask(ctx, data)
	require.NoError(t, err)

	golden.RequireEqualRb(t, []byte(cask))
	rubyArch := map[string]string{"amd64": "x86_64", "arm64": "arm64"}
	require.Contains(t, cask, "  depends_on arch: :"+rubyArch[linuxArch]+"\n")
	require.NotContains(t, cask, "on_intel do")
	if macArch == "arm64" {
		require.Contains(t, cask, "  depends_on arch: :arm64\n")
		require.NotContains(t, cask, "on_arm do")
	}
}

// https://github.com/goreleaser/goreleaser/issues/7217
// An amd64-only macOS cask keeps the Rosetta compatibility caveats, gets its
// stanzas flat, and the cask is declared macOS-only so Linux contexts are not
// audited by brew.
func TestCaskAmd64OnlyMacOSKeepsCaveats(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "test",
	}, testctx.WithVersion("1.0.0"), testctx.WithCurrentTag("v1.0.0"))
	folder := t.TempDir()
	path := filepath.Join(folder, "test_1.0.0_darwin_amd64.tar.gz")
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "test_1.0.0_darwin_amd64.tar.gz",
		Path:   path,
		Goos:   "darwin",
		Goarch: "amd64",
		Type:   artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:       "test",
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"test"},
		},
	})

	data, err := dataFor(ctx, config.HomebrewCask{Name: "test"}, client.NewMock(), ctx.Artifacts.List())
	require.NoError(t, err)
	require.True(t, data.HasOnlyAmd64MacOsPkg)
	require.Equal(t, "amd64", data.SingleMacOSArch)
	require.Empty(t, data.LinuxPackages)

	cask, err := doBuildCask(ctx, data)
	require.NoError(t, err)

	golden.RequireEqualRb(t, []byte(cask))
	require.Contains(t, cask, "  depends_on :macos\n")
	require.Contains(t, cask, "def caveats")
	require.NotContains(t, cask, "on_intel do")
	require.NotContains(t, cask, "depends_on arch: :x86_64")
}

func TestCaskDescriptionEscapesRubyString(t *testing.T) {
	for name, tt := range map[string]struct {
		description string
		env         []string
	}{
		"literal": {
			description: `Say "hello"`,
		},
		"templated": {
			description: `Say "{{ .Env.WORD }}"`,
			env:         []string{`WORD=hello`},
		},
		"interpolation": {
			description: `Say "#{hello}"`,
		},
		"variables": {
			description: `Shows #$PATH, #@user and #@@count`,
		},
		"trailing variable sigil": {
			description: `Ends with #$`,
		},
		"complex": {
			description: "It's \"quoted\" \\ path #{value}\nnext line",
		},
	} {
		t.Run(name, func(t *testing.T) {
			data := defaultTemplateData
			data.Description = tt.description
			cask, err := doBuildCask(testctx.WrapWithCfg(t.Context(), config.Project{
				ProjectName: "foo",
				Env:         tt.env,
			}), data)
			require.NoError(t, err)
			golden.RequireEqualRb(t, []byte(cask))
		})
	}
}

func TestCaskDescriptionIsTemplatedOnce(t *testing.T) {
	for _, description := range []string{
		`Render {{ "{{example}}" }} templates`,
		`{{ .Env.DESCRIPTION }}`,
	} {
		t.Run(description, func(t *testing.T) {
			data := defaultTemplateData
			data.Description = description
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Env: []string{"DESCRIPTION=Render {{example}} templates"},
			})
			out, err := doBuildCask(ctx, data)
			require.NoError(t, err)
			require.Contains(t, out, "  desc \"Render {{example}} templates\"\n")
		})
	}
}

func TestCaskSimple(t *testing.T) {
	cask, err := doBuildCask(testctx.WrapWithCfg(t.Context(), config.Project{}), defaultTemplateData)
	require.NoError(t, err)
	assertDefaultTemplateData(t, cask)
	require.NotContains(t, cask, "def caveats")
}

func TestCaskDependenciesOrder(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{})
	data, err := dataFor(ctx, config.HomebrewCask{
		Name: "test",
		Dependencies: []config.HomebrewCaskDependency{
			{Formula: "kubernetes-cli"},
			{Cask: "zotero"},
			{Formula: "Azure/kubelogin/kubelogin"},
			{Cask: "Example/tap/app"},
			{Formula: "aws-iam-authenticator"},
			{Cask: "alacritty"},
		},
	}, client.NewMock(), nil)
	require.NoError(t, err)
	require.Equal(t, []config.HomebrewCaskDependency{
		{Cask: "alacritty"},
		{Formula: "aws-iam-authenticator"},
		{Formula: "Azure/kubelogin/kubelogin"},
		{Cask: "Example/tap/app"},
		{Formula: "kubernetes-cli"},
		{Cask: "zotero"},
	}, data.Dependencies)

	cask, err := doBuildCask(ctx, data)
	require.NoError(t, err)
	require.Contains(t, cask, `  depends_on cask: [
      "alacritty",
      "Example/tap/app",
      "zotero",
    ],
    formula: [
      "aws-iam-authenticator",
      "Azure/kubelogin/kubelogin",
      "kubernetes-cli",
    ]
`)
}

func TestCaskCaveatsWithShellMetacharacters(t *testing.T) {
	data := defaultTemplateData
	data.Caveats = "To enable shell integration, add to your shell rc file:\n\n  eval \"$(mytool init zsh)\"   # for zsh\n  eval \"$(mytool init bash)\"  # for bash\n\nRun 'mytool tutorial' to get started!"
	cask, err := doBuildCask(testctx.WrapWithCfg(t.Context(), config.Project{}), data)
	require.NoError(t, err)
	require.Contains(t, cask, "caveats <<~'EOS'")
	require.Contains(t, cask, `eval "$(mytool init zsh)"`)
	require.Contains(t, cask, `eval "$(mytool init bash)"`)
	require.Contains(t, cask, "EOS")
}

// TestCaskCaveatsAreLiteral keeps a caveat that looks like Ruby interpolation
// from being evaluated when Homebrew loads the cask: a single-quoted heredoc
// is not interpolated.
func TestCaskCaveatsAreLiteral(t *testing.T) {
	data := defaultTemplateData
	data.Caveats = "Run #$HOME, #{hello} and #@ivar"
	cask, err := doBuildCask(testctx.WrapWithCfg(t.Context(), config.Project{}), data)
	require.NoError(t, err)
	require.Contains(t, cask, "caveats <<~'EOS'")
	require.Contains(t, cask, "Run #$HOME, #{hello} and #@ivar")
}

func TestSplit(t *testing.T) {
	parts := split("system \"true\"\nsystem \"#{bin}/foo\", \"-h\"")
	require.Equal(t, []string{"system \"true\"", "system \"#{bin}/foo\", \"-h\""}, parts)
	parts = split("")
	require.Equal(t, []string{}, parts)
	parts = split("\n  ")
	require.Equal(t, []string{}, parts)
}

func TestFlightString(t *testing.T) {
	t.Run("steps", func(t *testing.T) {
		require.Equal(
			t,
			"preflight_steps do\n    run \"/usr/bin/true\"\n  end",
			flightString("preflight", `run "/usr/bin/true"`, ""),
		)
	})
	t.Run("legacy", func(t *testing.T) {
		require.Equal(
			t,
			"preflight do\n    system_command \"/usr/bin/true\"\n  end",
			flightString("preflight", "", `system_command "/usr/bin/true"`),
		)
	})
	t.Run("steps win over legacy", func(t *testing.T) {
		require.Equal(
			t,
			"preflight_steps do\n    run \"/usr/bin/true\"\n  end",
			flightString("preflight", `run "/usr/bin/true"`, `system_command "/usr/bin/true"`),
		)
	})
	t.Run("blank steps keep legacy", func(t *testing.T) {
		require.Equal(
			t,
			"preflight do\n    system_command \"/usr/bin/true\"\n  end",
			flightString("preflight", "  \n ", `system_command "/usr/bin/true"`),
		)
	})
	t.Run("empty", func(t *testing.T) {
		require.Empty(t, flightString("preflight", "", ""))
	})
}

func TestZapString(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		require.Equal(t, "zap :not_required", zapString(config.HomebrewCaskUninstall{}))
	})
	t.Run("directives", func(t *testing.T) {
		require.Equal(
			t,
			"zap trash: [\n      \"~/.foo\",\n    ]\n",
			zapString(config.HomebrewCaskUninstall{Trash: []string{"~/.foo"}}),
		)
	})
}

func TestCompileManpagesBrokenGlob(t *testing.T) {
	brew := config.HomebrewCask{
		Manpages: []string{"[invalid"},
	}
	archives := []*artifact.Artifact{
		{
			Extra: map[string]any{
				artifact.ExtraFiles: []string{"man/foo.1.gz"},
			},
		},
	}

	_, err := compileManpages(brew, archives)
	require.Error(t, err)
}

func TestCompileManpagesNoMatch(t *testing.T) {
	brew := config.HomebrewCask{
		Manpages: []string{"mandocs/*"},
	}
	archives := []*artifact.Artifact{
		{
			Extra: map[string]any{
				artifact.ExtraFiles: []string{"man/foo.1.gz"},
			},
		},
	}

	result, err := compileManpages(brew, archives)
	require.NoError(t, err)
	require.Empty(t, result)
}

func TestCompileManpagesDifferentExtraFiles(t *testing.T) {
	brew := config.HomebrewCask{
		Manpages: []string{"man/*"},
	}
	archives := []*artifact.Artifact{
		{
			Extra: map[string]any{
				artifact.ExtraFiles: []string{"man/foo.1.gz"},
			},
		},
		{
			Extra: map[string]any{
				artifact.ExtraFiles: []string{"man/bar.1.gz", "man/baz.1.gz"},
			},
		},
	}

	result, err := compileManpages(brew, archives)
	require.NoError(t, err)
	require.Equal(t, brew.Manpages, result)
}

func TestFullPipe(t *testing.T) {
	type testcase struct {
		prepare                func(ctx *context.Context)
		expectedRunError       string
		expectedRunErrorAs     any
		expectedPublishError   string
		expectedPublishErrorAs any
	}
	for name, tt := range map[string]testcase{
		"default": {
			prepare: func(ctx *context.Context) {
				ctx.TokenType = context.TokenTypeGitHub
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Homepage = "https://github.com/goreleaser"
			},
		},
		"manpages_glob": {
			prepare: func(ctx *context.Context) {
				ctx.TokenType = context.TokenTypeGitHub
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Homepage = "https://github.com/goreleaser"
				ctx.Config.Casks[0].Manpages = []string{"manpages/*", "man*/*"}
			},
		},
		"git_remote": {
			prepare: func(ctx *context.Context) {
				ctx.TokenType = context.TokenTypeGitHub
				ctx.Config.Casks[0].Homepage = "https://github.com/goreleaser"
				ctx.Config.Casks[0].Repository = config.RepoRef{
					Name:   "test",
					Branch: "main",
					Git: config.GitRepoRef{
						URL:        testlib.GitMakeBareRepository(t),
						PrivateKey: testlib.MakeNewSSHKey(t, ""),
					},
				}
			},
		},
		"open_pr": {
			prepare: func(ctx *context.Context) {
				ctx.TokenType = context.TokenTypeGitHub
				ctx.Config.Casks[0].Homepage = "https://github.com/goreleaser"
				ctx.Config.Casks[0].Repository = config.RepoRef{
					Owner:  "test",
					Name:   "test",
					Branch: "update-{{.Version}}",
					PullRequest: config.PullRequest{
						Enabled: true,
					},
				}
			},
		},
		"custom_block": {
			prepare: func(ctx *context.Context) {
				ctx.TokenType = context.TokenTypeGitHub
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Homepage = "https://github.com/goreleaser"

				ctx.Config.Casks[0].CustomBlock = `head "https://github.com/caarlos0/test.git"`
			},
		},

		"custom_block_url": {
			prepare: func(ctx *context.Context) {
				ctx.TokenType = context.TokenTypeGitHub
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Homepage = "https://github.com/goreleaser"

				ctx.Config.Casks[0].CustomBlock = string(githubrb)
				ctx.Config.Casks[0].URL.Template = `#{GitHubHelper.release_asset_url("{{.Tag}}", "{{.ArtifactName}}")}`
				ctx.Config.Casks[0].URL.Headers = []string{
					"Accept: application/octet-stream",
					"Authorization: Bearer #{GitHubHelper.token}",
					"X-GitHub-Api-Version: 2022-11-28",
				}
			},
		},
		"default_gitlab": {
			prepare: func(ctx *context.Context) {
				ctx.TokenType = context.TokenTypeGitLab
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Homepage = "https://gitlab.com/goreleaser"
			},
		},
		"invalid_manpageskj_template": {
			prepare: func(ctx *context.Context) {
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Manpages = []string{"{{ .Asdsa }"}
			},
			expectedRunErrorAs: &tmpl.Error{},
		},
		"invalid_commit_template": {
			prepare: func(ctx *context.Context) {
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].CommitMessageTemplate = "{{ .Asdsa }"
			},
			expectedPublishErrorAs: &tmpl.Error{},
		},
		"valid_repository_templates": {
			prepare: func(ctx *context.Context) {
				ctx.TokenType = context.TokenTypeGitHub
				ctx.Env = map[string]string{
					"FOO": "templated",
				}
				ctx.Config.Casks[0].Repository.Owner = "{{.Env.FOO}}"
				ctx.Config.Casks[0].Repository.Name = "{{.Env.FOO}}"
			},
		},
		"invalid_repository_name_template": {
			prepare: func(ctx *context.Context) {
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "{{ .Asdsa }"
			},
			expectedRunErrorAs: &tmpl.Error{},
		},
		"invalid_repository_owner_template": {
			prepare: func(ctx *context.Context) {
				ctx.Config.Casks[0].Repository.Owner = "{{ .Asdsa }"
				ctx.Config.Casks[0].Repository.Name = "test"
			},
			expectedRunErrorAs: &tmpl.Error{},
		},
		"invalid_repository_skip_upload_template": {
			prepare: func(ctx *context.Context) {
				ctx.Config.Casks[0].SkipUpload = "{{ .Asdsa }"
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
			},
			expectedRunErrorAs: &tmpl.Error{},
		},
		"invalid_hooks_template": {
			prepare: func(ctx *context.Context) {
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Hooks.Pre.Install = "{{ .InvalidField }"
			},
			expectedRunErrorAs: &tmpl.Error{},
		},
		"uninstall": {
			prepare: func(ctx *context.Context) {
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Uninstall = config.HomebrewCaskUninstall{
					Launchctl: []string{"launchctl1", "launchctl2", "launchctl3"},
					Quit:      []string{"quit1", "quit2", "quit3"},
					LoginItem: []string{"loginitem1", "loginitem2", "loginitem3"},
					Trash:     []string{"trash1", "trash2", "trash3"},
					Delete:    []string{"delete1", "delete2", "delete3"},
				}
			},
		},
		"zap": {
			prepare: func(ctx *context.Context) {
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Zap = config.HomebrewCaskUninstall{
					Launchctl: []string{"launchctl1", "launchctl2", "launchctl3"},
					Quit:      []string{"quit1", "quit2", "quit3"},
					LoginItem: []string{"loginitem1", "loginitem2", "loginitem3"},
					Trash:     []string{"trash1", "trash2", "trash3"},
					Delete:    []string{"delete1", "delete2", "delete3"},
				}
			},
		},
		"url_parameters_curl": {
			prepare: func(ctx *context.Context) {
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].URL.Using = ":homebrew_curl"
				ctx.Config.Casks[0].URL.Cookies = map[string]string{"license": "accept"}
				ctx.Config.Casks[0].URL.Referer = "https://example-url-parameters.com/"
				ctx.Config.Casks[0].URL.Headers = []string{"Accept: application/octet-stream"}
				ctx.Config.Casks[0].URL.UserAgent = "GoReleaser"
			},
		},
		"url_parameters_post": {
			prepare: func(ctx *context.Context) {
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Homepage = "https://dummyhost-url-parameters.com/"
				ctx.Config.Casks[0].URL.Using = ":post"
				ctx.Config.Casks[0].URL.Verified = "https://dummyhost/download/"
				ctx.Config.Casks[0].URL.Headers = []string{"Accept: application/octet-stream"}
				ctx.Config.Casks[0].URL.Data = map[string]string{"payload": "hello_world"}
			},
		},
		"hooks_templated": {
			prepare: func(ctx *context.Context) {
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Homepage = "https://github.com/goreleaser"
				ctx.Config.Casks[0].Hooks = config.HomebrewCaskHooks{
					Pre: config.HomebrewCaskHook{
						Install:   `system_command "echo", args: ["Installing {{ .ProjectName }} version {{ .Version }}"]`,
						Uninstall: `system_command "echo", args: ["Uninstalling {{ .ProjectName }}"]`,
					},
					Post: config.HomebrewCaskHook{
						Install:   `system_command "echo", args: ["Post-install {{ .ProjectName }} {{ .Tag }}"]`,
						Uninstall: `system_command "echo", args: ["Post-uninstall for {{ .ProjectName }}"]`,
					},
				}
			},
		},
		"hooks_steps": {
			prepare: func(ctx *context.Context) {
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Homepage = "https://github.com/goreleaser"
				ctx.Config.Casks[0].Hooks = config.HomebrewCaskHooks{
					Pre: config.HomebrewCaskHook{
						InstallSteps: "mkdir_p \"{{ .StagedPath }}/etc\"\n" +
							`write_file "{{ .StagedPath }}/v", "{{ "{{version}}" }}"`,
						UninstallSteps: `remove "{{ .AppDir }}/{{ .ProjectName }}.app"`,
					},
					Post: config.HomebrewCaskHook{
						InstallSteps: "on_macos do\n" +
							`  run "/usr/bin/xattr", args: ["-dr", "com.apple.quarantine", "{{ .StagedPath }}/{{ .ProjectName }}"]` +
							"\nend",
						UninstallSteps: `remove "~/.config/{{ .ProjectName }}", recursive: true`,
					},
				}
			},
		},
		"hooks_steps_win_over_deprecated": {
			prepare: func(ctx *context.Context) {
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Homepage = "https://github.com/goreleaser"
				ctx.Config.Casks[0].Hooks = config.HomebrewCaskHooks{
					Post: config.HomebrewCaskHook{
						Install:      `system_command "/usr/bin/true"`,
						InstallSteps: `run "/usr/bin/true"`,
					},
				}
			},
		},
		"generate_completions": {
			prepare: func(ctx *context.Context) {
				ctx.TokenType = context.TokenTypeGitHub
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Homepage = "https://github.com/goreleaser"
				ctx.Config.Casks[0].GenerateCompletionsFromExecutable = config.HomebrewCaskGeneratedCompletions{
					Executable:           "bin/generate_completions",
					Args:                 []string{"completions"},
					BaseName:             "generate_completions",
					ShellParameterFormat: "cobra",
					Shells:               []string{"bash", "zsh", "fish", "pwsh"},
				}
			},
		},
		"generate_completions_default_executable": {
			prepare: func(ctx *context.Context) {
				ctx.TokenType = context.TokenTypeGitHub
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Homepage = "https://github.com/goreleaser"
				// No executable set — should default to the first binary.
				ctx.Config.Casks[0].GenerateCompletionsFromExecutable = config.HomebrewCaskGeneratedCompletions{
					ShellParameterFormat: "cobra",
				}
			},
		},
		"many-dependencies-and-conflicts": {
			prepare: func(ctx *context.Context) {
				ctx.Config.Casks[0].Repository.Owner = "test"
				ctx.Config.Casks[0].Repository.Name = "test"
				ctx.Config.Casks[0].Dependencies = append(
					ctx.Config.Casks[0].Dependencies,
					config.HomebrewCaskDependency{Formula: "f1"},
					config.HomebrewCaskDependency{Formula: "f2"},
					config.HomebrewCaskDependency{Formula: "f3"},
					config.HomebrewCaskDependency{Formula: "f4"},
					config.HomebrewCaskDependency{Cask: "c1"},
					config.HomebrewCaskDependency{Cask: "c2"},
					config.HomebrewCaskDependency{Cask: "c3"},
					config.HomebrewCaskDependency{Cask: "c4"},
				)
				ctx.Config.Casks[0].Conflicts = append(
					ctx.Config.Casks[0].Conflicts,
					config.HomebrewCaskConflict{Formula: "f1"},
					config.HomebrewCaskConflict{Formula: "f2"},
					config.HomebrewCaskConflict{Formula: "f3"},
					config.HomebrewCaskConflict{Formula: "f4"},
					config.HomebrewCaskConflict{Cask: "c1"},
					config.HomebrewCaskConflict{Cask: "c2"},
					config.HomebrewCaskConflict{Cask: "c3"},
					config.HomebrewCaskConflict{Cask: "c4"},
				)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			ctx := testctx.WrapWithCfg(t.Context(),
				config.Project{
					Dist:        folder,
					ProjectName: name,
					Casks: []config.HomebrewCask{
						{
							Name: name,
							IDs: []string{
								"foo",
							},
							Description: "Run pipe test formula and FOO={{ .Env.FOO }}",
							Caveats:     "don't do this {{ .ProjectName }}",
							Dependencies: []config.HomebrewCaskDependency{
								{Formula: "zsh"},
								{Formula: "bash"},
								{Cask: "fish"},
								{Cask: "powershell"},
								{Formula: "ash"},
							},
							Conflicts: []config.HomebrewCaskConflict{
								{Formula: "bash"},
								{Cask: "fish"},
							},
							Service: "foo.plist",
							Hooks: config.HomebrewCaskHooks{
								Post: config.HomebrewCaskHook{
									Install: "system \"echo\"\ntouch \"/tmp/hi\"",
								},
							},
							Binaries: []string{"{{.ProjectName}}"},
						},
					},
					Env: []string{"FOO=foo_is_bar"},
				},
				testctx.WithVersion("1.0.1"),
				testctx.WithCurrentTag("v1.0.1"))

			tt.prepare(ctx)
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:    "bin.tgz",
				Path:    filepath.Join(folder, "bin.tgz"),
				Goos:    "darwin",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:       "foo",
					artifact.ExtraFormat:   "tgz",
					artifact.ExtraBinaries: []string{"foo"},
					artifact.ExtraFiles:    []string{"manpages/foo.3", "manpages/bar.3", "completions/foo.zsh"},
				},
			})
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   "bin.txz",
				Path:   filepath.Join(folder, "bin.txz"),
				Goos:   "darwin",
				Goarch: "arm64",
				Type:   artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:       "foo",
					artifact.ExtraFormat:   "txz",
					artifact.ExtraBinaries: []string{"foo"},
					artifact.ExtraFiles:    []string{"manpages/foo.3", "manpages/bar.3", "completions/foo.zsh"},
				},
			})
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:    "bin.tar.zst",
				Path:    filepath.Join(folder, "bin.tar.zst"),
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:       "foo",
					artifact.ExtraFormat:   "tar.zst",
					artifact.ExtraBinaries: []string{"foo"},
					artifact.ExtraFiles:    []string{"manpages/foo.3", "manpages/bar.3", "completions/foo.zsh"},
				},
			})
			for _, a := range ctx.Artifacts.List() {
				f, err := os.Create(a.Path)
				require.NoError(t, err)
				require.NoError(t, f.Close())
			}
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:    "bar_bin.tzst",
				Path:    "doesnt matter",
				Goos:    "darwin",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:       "bar",
					artifact.ExtraFormat:   "tzst",
					artifact.ExtraBinaries: []string{"bar"},
				},
			})

			client := client.NewMock()
			distFile := filepath.Join(folder, "homebrew", "Casks", name+".rb")

			require.NoError(t, Pipe{}.Default(ctx))

			err := runAll(ctx, client)
			if tt.expectedRunError != "" {
				require.EqualError(t, err, tt.expectedRunError)
				return
			}
			if tt.expectedRunErrorAs != nil {
				require.ErrorAs(t, err, tt.expectedRunErrorAs)
				return
			}
			require.NoError(t, err)

			err = publishAll(ctx, client)
			if tt.expectedPublishError != "" {
				require.EqualError(t, err, tt.expectedPublishError)
				return
			}
			if tt.expectedPublishErrorAs != nil {
				require.ErrorAs(t, err, tt.expectedPublishErrorAs)
				return
			}
			require.NoError(t, err)

			content := []byte(client.Content)
			if url := ctx.Config.Casks[0].Repository.Git.URL; url == "" {
				require.True(t, client.CreatedFile, "should have created a file")
			} else {
				content = testlib.CatFileFromBareRepositoryOnBranch(
					t, url,
					ctx.Config.Casks[0].Repository.Branch,
					"Casks/"+name+".rb",
				)
			}

			golden.RequireEqualRb(t, content)

			distBts, err := os.ReadFile(distFile)
			require.NoError(t, err)
			require.Equal(t, string(content), string(distBts))
		})
	}
}

func TestRunPipeNameTemplate(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			Casks: []config.HomebrewCask{
				{
					Name:        "foo_{{ .Env.FOO_BAR }}",
					Description: "Foo bar",
					Homepage:    "https://goreleaser.com",
					Binaries:    []string{"foo"},
					Repository: config.RepoRef{
						Owner: "foo",
						Name:  "bar",
					},
					IDs: []string{
						"foo",
					},
				},
			},
			Env: []string{"FOO_BAR=is_bar"},
		},
		testctx.WithVersion("1.0.1"),
		testctx.WithCurrentTag("v1.0.1"))

	path := filepath.Join(folder, "bin.tar.gz")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "bin.tar.gz",
		Path:    path,
		Goos:    "darwin",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:       "foo",
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"foo"},
		},
	})

	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	client := client.NewMock()
	distFile := filepath.Join(folder, "homebrew", "foo_is_bar.rb")

	require.NoError(t, runAll(ctx, client))
	require.NoError(t, publishAll(ctx, client))
	require.True(t, client.CreatedFile)
	golden.RequireEqualRb(t, []byte(client.Content))
	distBts, err := os.ReadFile(distFile)
	require.NoError(t, err)
	require.Equal(t, client.Content, string(distBts))
}

func TestArtifactsJSONPreservesPrivateKeyTemplate(t *testing.T) {
	const privateKey = "inline-private-key"
	const keyTemplate = "{{ .Env.PRIVATE_KEY }}"
	const gitURL = "ssh://git@example.invalid/homebrew-tap.git"

	dist := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        dist,
		ProjectName: "foo",
		Casks: []config.HomebrewCask{{
			Name:     "foo",
			Binaries: []string{"foo"},
			Repository: config.RepoRef{
				Owner: "example",
				Name:  "homebrew-tap",
				Git: config.GitRepoRef{
					URL:        gitURL,
					PrivateKey: keyTemplate,
				},
			},
		}},
	}, testctx.WithVersion("1.0.1"), testctx.WithCurrentTag("v1.0.1"),
		testctx.WithEnv(map[string]string{"PRIVATE_KEY": privateKey}))

	path := filepath.Join(dist, "foo.tar.gz")
	require.NoError(t, os.WriteFile(path, []byte("archive"), 0o600))
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "foo.tar.gz",
		Path:   path,
		Goos:   "darwin",
		Goarch: "amd64",
		Type:   artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"foo"},
		},
	})

	require.NoError(t, runAll(ctx, client.NewMock()))
	casks := ctx.Artifacts.Filter(artifact.ByType(artifact.BrewCask)).List()
	require.Len(t, casks, 1)
	require.Equal(t, keyTemplate, artifact.MustExtra[config.HomebrewCask](*casks[0], brewConfigExtra).Repository.Git.PrivateKey)

	require.NoError(t, metadata.ArtifactsPipe{}.Run(ctx))
	data, err := os.ReadFile(filepath.Join(dist, "artifacts.json"))
	require.NoError(t, err)
	require.NotContains(t, string(data), privateKey)

	var artifacts []artifact.Artifact
	require.NoError(t, json.Unmarshal(data, &artifacts))
	for _, a := range artifacts {
		if a.Type == artifact.BrewCask {
			brew := artifact.MustExtra[config.HomebrewCask](a, brewConfigExtra)
			require.Equal(t, "foo", brew.Name)
			require.Equal(t, gitURL, brew.Repository.Git.URL)
			require.Equal(t, keyTemplate, brew.Repository.Git.PrivateKey)
			return
		}
	}
	t.Fatal("cask artifact missing from artifacts.json")
}

func TestRunPipeUsesNormalizedTokenForFilenames(t *testing.T) {
	for name, tt := range map[string]struct {
		caskName string
		token    string
	}{
		"already-normalized": {
			caskName: "foo-bar",
			token:    "foo-bar",
		},
		"spaced": {
			caskName: "Foo Bar",
			token:    "foo-bar",
		},
		"uppercase": {
			caskName: "Foo",
			token:    "foo",
		},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			ctx := testctx.WrapWithCfg(t.Context(),
				config.Project{
					Dist:        folder,
					ProjectName: "foo",
					Casks: []config.HomebrewCask{
						{
							Name:        tt.caskName,
							Description: "Foo bar",
							Homepage:    "https://goreleaser.com",
							Binaries:    []string{"foo"},
							Repository: config.RepoRef{
								Owner: "foo",
								Name:  "bar",
							},
							IDs: []string{
								"foo",
							},
						},
					},
				},
				testctx.WithVersion("1.0.1"),
				testctx.WithCurrentTag("v1.0.1"))

			path := filepath.Join(folder, "bin.tar.gz")
			require.NoError(t, os.WriteFile(path, []byte("foo"), 0o644))
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:    "bin.tar.gz",
				Path:    path,
				Goos:    "darwin",
				Goarch:  "amd64",
				Goamd64: "v1",
				Type:    artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:       "foo",
					artifact.ExtraFormat:   "tar.gz",
					artifact.ExtraBinaries: []string{"foo"},
				},
			})

			cli := client.NewMock()
			require.NoError(t, Pipe{}.Default(ctx))
			require.NoError(t, runAll(ctx, cli))
			require.NoError(t, publishAll(ctx, cli))

			filename := tt.token + ".rb"
			distFile := filepath.Join(folder, "homebrew", "Casks", filename)
			distBts, err := os.ReadFile(distFile)
			require.NoError(t, err)
			require.Equal(t, string(distBts), cli.Content)
			require.Equal(t, "Casks/"+filename, cli.Path)
			golden.RequireEqualRb(t, distBts)

			casks := ctx.Artifacts.Filter(artifact.ByType(artifact.BrewCask)).List()
			require.Len(t, casks, 1)
			require.Equal(t, filename, casks[0].Name)
		})
	}
}

func TestRunPipeMultipleBrewsWithSkip(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			Casks: []config.HomebrewCask{
				{
					Name: "foo",
					Repository: config.RepoRef{
						Owner: "foo",
						Name:  "bar",
					},
					IDs: []string{
						"foo",
					},
					SkipUpload: "true",
				},
				{
					Name: "bar",
					Repository: config.RepoRef{
						Owner: "foo",
						Name:  "bar",
					},
					IDs: []string{
						"foo",
					},
				},
				{
					Name: "foobar",
					Repository: config.RepoRef{
						Owner: "foo",
						Name:  "bar",
					},
					IDs: []string{
						"foo",
					},
					SkipUpload: "true",
				},
				{
					Name: "baz",
					Repository: config.RepoRef{
						Owner: "foo",
						Name:  "bar",
					},
					IDs: []string{
						"foo",
					},
					SkipUpload: "{{ .Env.SKIP_UPLOAD }}",
				},
			},
			Env: []string{
				"FOO_BAR=is_bar",
				"SKIP_UPLOAD=true",
			},
		},
		testctx.WithVersion("1.0.1"),
		testctx.WithCurrentTag("v1.0.1"))

	path := filepath.Join(folder, "bin.tar.gz")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "bin.tar.gz",
		Path:    path,
		Goos:    "darwin",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:       "foo",
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"foo"},
		},
	})

	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	cli := client.NewMock()
	require.NoError(t, runAll(ctx, cli))
	require.EqualError(t, publishAll(ctx, cli), `brew.skip_upload is set`)
	require.True(t, cli.CreatedFile)

	for _, brew := range ctx.Config.Casks {
		distFile := filepath.Join(folder, "homebrew", brew.Name+".rb")
		_, err := os.Stat(distFile)
		require.NoError(t, err, "file should exist: "+distFile)
	}
}

func TestRunPipeNoBuilds(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Casks: []config.HomebrewCask{
			{
				Repository: config.RepoRef{
					Owner: "test",
					Name:  "test",
				},
				IDs: []string{"foo"},
			},
		},
	}, testctx.GitHubTokenType)

	client := client.NewMock()
	require.NoError(t, Pipe{}.Default(ctx))
	require.EqualError(t, runAll(ctx, client), ErrNoArchivesFound{
		ids: []string{"foo"},
	}.Error())
	require.False(t, client.CreatedFile)
}

func TestRunPipeMultipleArchivesSameOsBuild(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Casks: []config.HomebrewCask{
			{
				Repository: config.RepoRef{
					Owner: "test",
					Name:  "test",
				},
			},
		},
	}, testctx.GitHubTokenType)

	f, err := os.CreateTemp(t.TempDir(), "")
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, f.Close())
	})

	tests := []struct {
		expectedError error
		osarchs       []struct {
			goos   string
			goarch string
		}
	}{
		{
			expectedError: ErrMultipleArchivesSameOS,
			osarchs: []struct {
				goos   string
				goarch string
			}{
				{
					goos:   "darwin",
					goarch: "amd64",
				},
				{
					goos:   "darwin",
					goarch: "amd64",
				},
			},
		},
		{
			expectedError: ErrMultipleArchivesSameOS,
			osarchs: []struct {
				goos   string
				goarch string
			}{
				{
					goos:   "linux",
					goarch: "amd64",
				},
				{
					goos:   "linux",
					goarch: "amd64",
				},
			},
		},
		{
			expectedError: ErrMultipleArchivesSameOS,
			osarchs: []struct {
				goos   string
				goarch string
			}{
				{
					goos:   "linux",
					goarch: "arm64",
				},
				{
					goos:   "linux",
					goarch: "arm64",
				},
			},
		},
	}

	for _, test := range tests {
		for idx, ttt := range test.osarchs {
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   fmt.Sprintf("bin%d", idx),
				Path:   f.Name(),
				Goos:   ttt.goos,
				Goarch: ttt.goarch,
				Type:   artifact.UploadableArchive,
				Extra: map[string]any{
					artifact.ExtraID:       fmt.Sprintf("foo%d", idx),
					artifact.ExtraFormat:   "tar.gz",
					artifact.ExtraBinaries: []string{"foo"},
				},
			})
		}
		client := client.NewMock()
		require.Equal(t, test.expectedError, runAll(ctx, client))
		require.False(t, client.CreatedFile)
		// clean the artifacts for the next run
		ctx.Artifacts = artifact.New()
	}
}

func TestRunPipeBinaryRelease(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			Casks: []config.HomebrewCask{
				{
					Name:        "foo",
					Homepage:    "https://goreleaser.com",
					Description: "Fake desc",
					Repository: config.RepoRef{
						Owner: "foo",
						Name:  "bar",
					},
					Binaries: []string{"foo"},
					Manpages: []string{"man/foo.1.gz"},
				},
			},
		},
		testctx.WithVersion("1.2.1"),
		testctx.WithCurrentTag("v1.2.1"))

	path := filepath.Join(folder, "dist/foo_darwin_all/foo")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "foo_macos",
		Path:   path,
		Goos:   "darwin",
		Goarch: "all",
		Type:   artifact.UploadableBinary,
		Extra: map[string]any{
			artifact.ExtraID:     "foo",
			artifact.ExtraFormat: "binary",
			artifact.ExtraBinary: "foo",
			artifact.ExtraFiles:  []string{"man/foo.1.gz"},
		},
	})

	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	client := client.NewMock()
	require.NoError(t, runAll(ctx, client))
	require.NoError(t, publishAll(ctx, client))
	require.True(t, client.CreatedFile)
	golden.RequireEqualRb(t, []byte(client.Content))
}

func TestRunPipeBinaryStanzasMatchPackageTypes(t *testing.T) {
	for name, tt := range map[string]struct {
		artifacts []*artifact.Artifact
	}{
		"all-archive": {
			artifacts: []*artifact.Artifact{
				{
					Name:    "foo_darwin_arm64.tar.gz",
					Goos:    "darwin",
					Goarch:  "arm64",
					Goamd64: "v1",
					Type:    artifact.UploadableArchive,
					Extra: map[string]any{
						artifact.ExtraID:       "foo",
						artifact.ExtraFormat:   "tar.gz",
						artifact.ExtraBinaries: []string{"foo"},
					},
				},
			},
		},
		"all-binary": {
			artifacts: []*artifact.Artifact{
				{
					Name:   "foo_linux_amd64",
					Goos:   "linux",
					Goarch: "amd64",
					Type:   artifact.UploadableBinary,
					Extra: map[string]any{
						artifact.ExtraID:     "foo",
						artifact.ExtraFormat: "binary",
						artifact.ExtraBinary: "foo",
					},
				},
			},
		},
		"mixed-archive-and-binary": {
			artifacts: []*artifact.Artifact{
				{
					Name:    "foo_darwin_arm64.tar.gz",
					Goos:    "darwin",
					Goarch:  "arm64",
					Goamd64: "v1",
					Type:    artifact.UploadableArchive,
					Extra: map[string]any{
						artifact.ExtraID:       "foo",
						artifact.ExtraFormat:   "tar.gz",
						artifact.ExtraBinaries: []string{"foo"},
					},
				},
				{
					Name:   "foo_linux_amd64",
					Goos:   "linux",
					Goarch: "amd64",
					Type:   artifact.UploadableBinary,
					Extra: map[string]any{
						artifact.ExtraID:     "foo",
						artifact.ExtraFormat: "binary",
						artifact.ExtraBinary: "foo",
					},
				},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			ctx := testctx.WrapWithCfg(t.Context(),
				config.Project{
					Dist:        folder,
					ProjectName: "foo",
					Casks: []config.HomebrewCask{
						{
							Name:        "foo",
							Homepage:    "https://goreleaser.com",
							Description: "Fake desc",
							Repository: config.RepoRef{
								Owner: "foo",
								Name:  "bar",
							},
							Binaries: []string{"foo"},
						},
					},
				},
				testctx.WithVersion("1.2.1"),
				testctx.WithCurrentTag("v1.2.1"))

			for _, art := range tt.artifacts {
				art.Path = filepath.Join(folder, art.Name)
				require.NoError(t, os.WriteFile(art.Path, []byte("foo"), 0o644))
				ctx.Artifacts.Add(art)
			}

			cli := client.NewMock()
			require.NoError(t, runAll(ctx, cli))
			casks := ctx.Artifacts.Filter(artifact.ByType(artifact.BrewCask)).List()
			require.Len(t, casks, 1)
			golden.RequireEqualRb(t, golden.RequireReadFile(t, casks[0].Path))
		})
	}
}

func TestRunPipePullRequest(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "foo",
			Casks: []config.HomebrewCask{
				{
					Name:        "foo",
					Homepage:    "https://goreleaser.com",
					Description: "Fake desc",
					Manpages:    []string{"man/foo.1.gz"},
					Repository: config.RepoRef{
						Owner:  "foo",
						Name:   "bar",
						Branch: "update-{{.Version}}",
						PullRequest: config.PullRequest{
							Enabled: true,
						},
					},
				},
			},
		},
		testctx.WithVersion("1.2.1"),
		testctx.WithCurrentTag("v1.2.1"))

	path := filepath.Join(folder, "dist/foo_darwin_all/foo")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "foo_macos",
		Path:   path,
		Goos:   "darwin",
		Goarch: "all",
		Type:   artifact.UploadableBinary,
		Extra: map[string]any{
			artifact.ExtraID:     "foo",
			artifact.ExtraFormat: "binary",
			artifact.ExtraBinary: "foo",
			artifact.ExtraFiles:  []string{"man/foo.1.gz"},
		},
	})

	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	readSummary := testlib.CaptureSummary(t)
	client := client.NewMock()
	require.NoError(t, runAll(ctx, client))
	require.NoError(t, publishAll(ctx, client))
	require.True(t, client.CreatedFile)
	require.True(t, client.OpenedPullRequest)
	require.True(t, client.SyncedFork)
	require.Contains(t, readSummary(), "- Opened pull request to `foo/bar` (homebrew cask `foo.rb`): https://github.com/goreleaser/goreleaser/pull/1")
	golden.RequireEqualRb(t, []byte(client.Content))
}

func TestRunPipeNoUpload(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        folder,
		ProjectName: "foo",
		Release:     config.Release{},
		Casks: []config.HomebrewCask{
			{
				Repository: config.RepoRef{
					Owner: "test",
					Name:  "test",
				},
			},
		},
		Env: []string{"SKIP_UPLOAD=true"},
	}, testctx.WithCurrentTag("v1.0.1"), testctx.GitHubTokenType)

	path := filepath.Join(folder, "whatever.tar.gz")
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "bin",
		Path:    path,
		Goos:    "darwin",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:       "foo",
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"foo"},
		},
	})
	client := client.NewMock()

	assertNoPublish := func(t *testing.T) {
		t.Helper()
		require.NoError(t, runAll(ctx, client))
		testlib.AssertSkipped(t, publishAll(ctx, client))
		require.False(t, client.CreatedFile)
	}
	t.Run("skip upload true", func(t *testing.T) {
		ctx.Config.Casks[0].SkipUpload = "true"
		ctx.Semver.Prerelease = ""
		assertNoPublish(t)
	})
	t.Run("skip upload true set by template", func(t *testing.T) {
		ctx.Config.Casks[0].SkipUpload = "{{.Env.SKIP_UPLOAD}}"
		ctx.Semver.Prerelease = ""
		assertNoPublish(t)
	})
	t.Run("skip upload auto", func(t *testing.T) {
		ctx.Config.Casks[0].SkipUpload = "auto"
		ctx.Semver.Prerelease = "beta1"
		assertNoPublish(t)
	})
}

func TestRunEmptyTokenType(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        folder,
		ProjectName: "foo",
		Release:     config.Release{},
		Casks: []config.HomebrewCask{
			{
				Repository: config.RepoRef{
					Owner: "test",
					Name:  "test",
				},
			},
		},
	}, testctx.WithCurrentTag("v1.0.0"))

	path := filepath.Join(folder, "whatever.tar.gz")
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "bin",
		Path:    path,
		Goos:    "darwin",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:       "foo",
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"foo"},
		},
	})
	client := client.NewMock()
	require.NoError(t, runAll(ctx, client))
}

func TestDefault(t *testing.T) {
	t.Parallel()
	repo := config.RepoRef{
		Owner:  "owner",
		Name:   "name",
		Token:  "aaa",
		Branch: "feat",
		Git: config.GitRepoRef{
			URL:        "git@github.com:foo/bar",
			SSHCommand: "ssh ",
			PrivateKey: "/fake",
		},
		PullRequest: config.PullRequest{
			Enabled: true,
			Base: config.PullRequestBase{
				Owner:  "foo2",
				Name:   "bar2",
				Branch: "branch2",
			},
			Draft: true,
		},
	}
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "myproject",
		Casks: []config.HomebrewCask{
			{
				Repository: repo,
			},
		},
	}, testctx.GitHubTokenType)

	require.NoError(t, Pipe{}.Default(ctx))
	require.False(t, ctx.Deprecated)
	require.Equal(t, ctx.Config.ProjectName, ctx.Config.Casks[0].Name)
	require.Equal(t, ctx.Config.ProjectName, ctx.Config.Casks[0].Binaries[0])
	require.NotEmpty(t, ctx.Config.Casks[0].CommitAuthor.Name)
	require.NotEmpty(t, ctx.Config.Casks[0].CommitAuthor.Email)
	require.NotEmpty(t, ctx.Config.Casks[0].CommitMessageTemplate)
	require.Equal(t, repo, ctx.Config.Casks[0].Repository)
}

func TestDefaultDeprecated(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "myproject",
		Casks: []config.HomebrewCask{
			{
				Binary:  "bin",
				Manpage: "man",
				URL: config.HomebrewCaskURL{
					Verified: "github.com/foo/bar",
				},
				Hooks: config.HomebrewCaskHooks{
					Pre: config.HomebrewCaskHook{
						Install:   `system_command "/usr/bin/true"`,
						Uninstall: `system_command "/usr/bin/true"`,
					},
					Post: config.HomebrewCaskHook{
						Install:   `system_command "/usr/bin/true"`,
						Uninstall: `system_command "/usr/bin/true"`,
					},
				},
			},
		},
	}, testctx.GitHubTokenType)

	require.NoError(t, Pipe{}.Default(ctx))
	require.True(t, ctx.Deprecated)
	require.Equal(t, []string{"bin"}, ctx.Config.Casks[0].Binaries)
	require.Equal(t, []string{"man"}, ctx.Config.Casks[0].Manpages)
	require.Contains(t, ctx.NotifiedDeprecations, "homebrew_casks.url.verified")
	require.Contains(t, ctx.NotifiedDeprecations, "homebrew_casks.hooks.pre.install")
	require.Contains(t, ctx.NotifiedDeprecations, "homebrew_casks.hooks.pre.uninstall")
	require.Contains(t, ctx.NotifiedDeprecations, "homebrew_casks.hooks.post.install")
	require.Contains(t, ctx.NotifiedDeprecations, "homebrew_casks.hooks.post.uninstall")
}

func TestGHFolder(t *testing.T) {
	require.Equal(t, "bar.rb", buildCaskPath("", "bar.rb"))
	require.Equal(t, "fooo/bar.rb", buildCaskPath("fooo", "bar.rb"))
}

func TestSkip(t *testing.T) {
	t.Run("skip", func(t *testing.T) {
		require.True(t, Pipe{}.Skip(testctx.Wrap(t.Context())))
	})
	t.Run("skip flag", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Casks: []config.HomebrewCask{
				{},
			},
		}, testctx.Skip(skips.Homebrew))

		require.True(t, Pipe{}.Skip(ctx))
	})
	t.Run("dont skip", func(t *testing.T) {
		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Casks: []config.HomebrewCask{
				{},
			},
		})

		require.False(t, Pipe{}.Skip(ctx))
	})
}

func TestRunSkipNoName(t *testing.T) {
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Casks: []config.HomebrewCask{{}},
	})

	client := client.NewMock()
	testlib.AssertSkipped(t, runAll(ctx, client))
}

func TestRunPipeSomeSkipped(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        folder,
		ProjectName: "foo",
		Casks: []config.HomebrewCask{
			{
				Name: "skipped",
			},
			{
				Name:        "bar",
				Description: "Bar",
				Homepage:    "https://goreleaser.com",
				Repository: config.RepoRef{
					Owner: "foo",
					Name:  "bar",
				},
				IDs:      []string{"foo"},
				Binaries: []string{"foo"},
			},
		},
	}, testctx.WithVersion("1.0.1"), testctx.WithCurrentTag("v1.0.1"))

	path := filepath.Join(folder, "bin.tar.gz")
	require.NoError(t, os.WriteFile(path, []byte("foo"), 0o644))
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "bin.tar.gz",
		Path:    path,
		Goos:    "darwin",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:       "foo",
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"foo"},
		},
	})

	require.NoError(t, Pipe{}.Default(ctx))
	require.Empty(t, ctx.Config.Casks[0].Repository.Name)

	testlib.AssertSkipped(t, runAll(ctx, client.NewMock()))

	casks := ctx.Artifacts.Filter(artifact.ByType(artifact.BrewCask)).List()
	require.Len(t, casks, 1, "second cask should have run")
	require.Equal(t, "bar.rb", casks[0].Name)

	brew := artifact.MustExtra[config.HomebrewCask](*casks[0], brewConfigExtra)
	require.Equal(t, []string{"foo"}, brew.IDs)
	require.Equal(t, "bar", brew.Name)
}

func TestRunPipeUniversalBinary(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "unibin",
			Casks: []config.HomebrewCask{
				{
					Name:        "unibin",
					Homepage:    "https://goreleaser.com",
					Description: "Fake desc",
					Repository: config.RepoRef{
						Owner: "unibin",
						Name:  "bar",
					},
					IDs: []string{
						"unibin",
					},
					Binaries: []string{"unibin"},
				},
			},
		},
		testctx.WithCurrentTag("v1.0.1"),
		testctx.WithVersion("1.0.1"))

	path := filepath.Join(folder, "bin.tar.gz")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "bin.tar.gz",
		Path:   path,
		Goos:   "darwin",
		Goarch: "all",
		Type:   artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:       "unibin",
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"unibin"},
			artifact.ExtraReplaces: true,
		},
	})

	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	client := client.NewMock()
	distFile := filepath.Join(folder, "homebrew", "unibin.rb")

	require.NoError(t, runAll(ctx, client))
	require.NoError(t, publishAll(ctx, client))
	require.True(t, client.CreatedFile)
	golden.RequireEqualRb(t, []byte(client.Content))
	distBts, err := os.ReadFile(distFile)
	require.NoError(t, err)
	require.Equal(t, client.Content, string(distBts))
}

func TestRunPipeUniversalBinaryWrappedIn(t *testing.T) {
	for name, tt := range map[string]struct {
		wrappedIn string
	}{
		"unwrapped": {},
		"wrapped": {
			wrappedIn: "bundle",
		},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			ctx := testctx.WrapWithCfg(t.Context(),
				config.Project{
					Dist:        folder,
					ProjectName: "unibin",
					Casks: []config.HomebrewCask{
						{
							Name:        "unibin",
							Homepage:    "https://goreleaser.com",
							Description: "Fake desc",
							Repository: config.RepoRef{
								Owner: "unibin",
								Name:  "bar",
							},
							IDs: []string{
								"unibin",
							},
							Binaries: []string{"unibin"},
						},
					},
				},
				testctx.WithCurrentTag("v1.0.1"),
				testctx.WithVersion("1.0.1"))

			path := filepath.Join(folder, "bin.tar.gz")
			extra := map[string]any{
				artifact.ExtraID:       "unibin",
				artifact.ExtraFormat:   "tar.gz",
				artifact.ExtraBinaries: []string{"unibin"},
				artifact.ExtraReplaces: true,
			}
			if tt.wrappedIn != "" {
				extra[artifact.ExtraWrappedIn] = tt.wrappedIn
			}
			ctx.Artifacts.Add(&artifact.Artifact{
				Name:   "bin.tar.gz",
				Path:   path,
				Goos:   "darwin",
				Goarch: "all",
				Type:   artifact.UploadableArchive,
				Extra:  extra,
			})

			require.NoError(t, os.WriteFile(path, []byte("foo"), 0o644))
			cli := client.NewMock()
			require.NoError(t, runAll(ctx, cli))
			casks := ctx.Artifacts.Filter(artifact.ByType(artifact.BrewCask)).List()
			require.Len(t, casks, 1)
			golden.RequireEqualRb(t, golden.RequireReadFile(t, casks[0].Path))
		})
	}
}

func TestRunPipeUniversalArchiveWithLinuxBinary(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        folder,
		ProjectName: "foo",
		Casks: []config.HomebrewCask{{
			Name:     "foo",
			Binaries: []string{"foo"},
			Repository: config.RepoRef{
				Owner: "foo",
				Name:  "bar",
			},
		}},
	}, testctx.WithCurrentTag("v1.0.0"), testctx.WithVersion("1.0.0"))
	for _, art := range []*artifact.Artifact{
		{
			Name:   "foo_darwin_all.tar.gz",
			Goos:   "darwin",
			Goarch: "all",
			Type:   artifact.UploadableArchive,
			Extra: artifact.Extras{
				artifact.ExtraFormat:   "tar.gz",
				artifact.ExtraBinaries: []string{"foo"},
				artifact.ExtraReplaces: true,
			},
		},
		{
			Name:   "foo_linux_amd64",
			Goos:   "linux",
			Goarch: "amd64",
			Type:   artifact.UploadableBinary,
			Extra: artifact.Extras{
				artifact.ExtraFormat: "binary",
				artifact.ExtraBinary: "foo",
			},
		},
	} {
		art.Path = filepath.Join(folder, art.Name)
		require.NoError(t, os.WriteFile(art.Path, []byte("foo"), 0o644))
		ctx.Artifacts.Add(art)
	}

	require.NoError(t, runAll(ctx, client.NewMock()))
	casks := ctx.Artifacts.Filter(artifact.ByType(artifact.BrewCask)).List()
	require.Len(t, casks, 1)
	content := string(golden.RequireReadFile(t, casks[0].Path))
	macos, linux, ok := strings.Cut(content, "  on_linux do\n")
	require.True(t, ok, content)
	require.Contains(t, macos, "    binary \"foo\"\n")
	require.Contains(t, linux, "  depends_on arch: :x86_64\n")
	require.Contains(t, linux, "    binary \"foo_linux_amd64\", target: \"foo\"\n")
}

func TestRunPipeUniversalBinaryNotReplacing(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "unibin",
			Casks: []config.HomebrewCask{
				{
					Name:        "unibin",
					Homepage:    "https://goreleaser.com",
					Description: "Fake desc",
					Repository: config.RepoRef{
						Owner: "unibin",
						Name:  "bar",
					},
					IDs: []string{
						"unibin",
					},
					Binaries: []string{"unibin"},
				},
			},
		},
		testctx.WithCurrentTag("v1.0.1"),
		testctx.WithVersion("1.0.1"))

	path := filepath.Join(folder, "bin.tar.gz")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "bin_amd64.tar.gz",
		Path:    path,
		Goos:    "darwin",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:       "unibin",
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"unibin"},
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "bin_arm64.tar.gz",
		Path:    path,
		Goos:    "darwin",
		Goarch:  "arm64",
		Goamd64: "v1",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:       "unibin",
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"unibin"},
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "bin.tar.gz",
		Path:   path,
		Goos:   "darwin",
		Goarch: "all",
		Type:   artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:       "unibin",
			artifact.ExtraFormat:   "tar.gz",
			artifact.ExtraBinaries: []string{"unibin"},
			artifact.ExtraReplaces: false,
		},
	})

	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	client := client.NewMock()
	distFile := filepath.Join(folder, "homebrew", "unibin.rb")

	require.NoError(t, runAll(ctx, client))
	require.NoError(t, publishAll(ctx, client))
	require.True(t, client.CreatedFile)
	golden.RequireEqualRb(t, []byte(client.Content))
	distBts, err := os.ReadFile(distFile)
	require.NoError(t, err)
	require.Equal(t, client.Content, string(distBts))
}

func TestRunPipeWrappedIn(t *testing.T) {
	folder := t.TempDir()
	ctx := testctx.WrapWithCfg(t.Context(),
		config.Project{
			Dist:        folder,
			ProjectName: "wrappedin",
			Casks: []config.HomebrewCask{
				{
					Name:        "wrappedin",
					Homepage:    "https://goreleaser.com",
					Description: "Fake desc",
					Repository: config.RepoRef{
						Owner: "wrappedin",
						Name:  "bar",
					},
					IDs: []string{
						"wrappedin",
					},
					Binaries: []string{"wrappedin", "other"},
				},
			},
		},
		testctx.WithCurrentTag("v1.0.1"),
		testctx.WithVersion("1.0.1"))

	path := filepath.Join(folder, "bin.tar.gz")
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "bin_amd64.tar.gz",
		Path:    path,
		Goos:    "darwin",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:        "wrappedin",
			artifact.ExtraFormat:    "tar.gz",
			artifact.ExtraBinaries:  []string{"wrappedin", "other"},
			artifact.ExtraWrappedIn: "wrappedin_1.0.1_darwin_amd64",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:   "bin_arm64.tar.gz",
		Path:   path,
		Goos:   "darwin",
		Goarch: "arm64",
		Type:   artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:        "wrappedin",
			artifact.ExtraFormat:    "tar.gz",
			artifact.ExtraBinaries:  []string{"wrappedin", "other"},
			artifact.ExtraWrappedIn: "wrappedin_1.0.1_darwin_arm64",
		},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Name:    "bin_linux.tar.gz",
		Path:    path,
		Goos:    "linux",
		Goarch:  "amd64",
		Goamd64: "v1",
		Type:    artifact.UploadableArchive,
		Extra: map[string]any{
			artifact.ExtraID:        "wrappedin",
			artifact.ExtraFormat:    "tar.gz",
			artifact.ExtraBinaries:  []string{"wrappedin", "other"},
			artifact.ExtraWrappedIn: "wrappedin_1.0.1_linux_amd64",
		},
	})

	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	cli := client.NewMock()
	distFile := filepath.Join(folder, "homebrew", "wrappedin.rb")

	require.NoError(t, runAll(ctx, cli))
	require.NoError(t, publishAll(ctx, cli))
	require.True(t, cli.CreatedFile)
	golden.RequireEqualRb(t, []byte(cli.Content))
	distBts, err := os.ReadFile(distFile)
	require.NoError(t, err)
	require.Equal(t, cli.Content, string(distBts))
}

func TestRunPipeWrappedInArtifactSources(t *testing.T) {
	for name, tt := range map[string]struct {
		wrapped bool
	}{
		"unwrapped": {},
		"wrapped": {
			wrapped: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			ctx := testctx.WrapWithCfg(t.Context(),
				config.Project{
					Dist:        folder,
					ProjectName: "wrappedin",
					Casks: []config.HomebrewCask{
						{
							Name:        "wrappedin",
							Homepage:    "https://goreleaser.com",
							Description: "Fake desc",
							Repository: config.RepoRef{
								Owner: "wrappedin",
								Name:  "bar",
							},
							IDs: []string{
								"wrappedin",
							},
							Binaries: []string{"wrappedin"},
							Manpages: []string{"man/wrappedin.1"},
							Completions: config.HomebrewCaskCompletions{
								Bash: "completions/wrappedin.bash",
								Fish: "completions/wrappedin.fish",
								Zsh:  "completions/wrappedin.zsh",
							},
						},
					},
				},
				testctx.WithCurrentTag("v1.0.1"),
				testctx.WithVersion("1.0.1"))

			extraFiles := []string{
				"man/wrappedin.1",
				"completions/wrappedin.bash",
				"completions/wrappedin.fish",
				"completions/wrappedin.zsh",
			}
			for _, art := range []*artifact.Artifact{
				{
					Name:   "bin_arm64.tar.gz",
					Path:   filepath.Join(folder, "bin_arm64.tar.gz"),
					Goos:   "darwin",
					Goarch: "arm64",
					Type:   artifact.UploadableArchive,
					Extra: map[string]any{
						artifact.ExtraID:       "wrappedin",
						artifact.ExtraFormat:   "tar.gz",
						artifact.ExtraBinaries: []string{"wrappedin"},
						artifact.ExtraFiles:    extraFiles,
					},
				},
				{
					Name:    "bin_linux.tar.gz",
					Path:    filepath.Join(folder, "bin_linux.tar.gz"),
					Goos:    "linux",
					Goarch:  "amd64",
					Goamd64: "v1",
					Type:    artifact.UploadableArchive,
					Extra: map[string]any{
						artifact.ExtraID:       "wrappedin",
						artifact.ExtraFormat:   "tar.gz",
						artifact.ExtraBinaries: []string{"wrappedin"},
						artifact.ExtraFiles:    extraFiles,
					},
				},
			} {
				if tt.wrapped {
					art.Extra[artifact.ExtraWrappedIn] = "wrappedin_1.0.1_" + art.Goos + "_" + art.Goarch
				}
				require.NoError(t, os.WriteFile(art.Path, []byte("foo"), 0o644))
				ctx.Artifacts.Add(art)
			}

			require.NoError(t, runAll(ctx, client.NewMock()))
			casks := ctx.Artifacts.Filter(artifact.ByType(artifact.BrewCask)).List()
			require.Len(t, casks, 1)
			golden.RequireEqualRb(t, golden.RequireReadFile(t, casks[0].Path))
		})
	}
}
