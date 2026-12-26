---
title: "Homebrew Bottles"
linkTitle: Homebrew Bottles
weight: 91
---

{{< g_version "v2.21-unreleased" >}}

GoReleaser can publish a regular _Homebrew Formula_ that works the way
`homebrew-core` formulas do:

- the formula builds from the release's **source archive**, so
  `brew install --build-from-source` works;
- it also carries a `bottle do` block pointing at **bottles** GoReleaser built
  from your release binaries, so a normal `brew install` pours a prebuilt
  binary and never compiles anything.

Use this for command-line tools. Casks are meant for applications; a formula
with bottles is what Homebrew itself ships for CLIs.

The bottles are regular release artifacts: they are uploaded with the release,
listed in the checksums file, and signed if you sign artifacts.

## Requirements

The source archive must be enabled, since the formula's `url` points at it:

```yaml {filename=".goreleaser.yaml"}
source:
  enabled: true
```

## Bottle tags

| GOOS/GOARCH  | Bottle tag             |
| ------------ | ---------------------- |
| darwin/arm64 | `arm64_<bottles.macos>` |
| darwin/amd64 | `<bottles.macos>`      |
| darwin/all   | both of the above      |
| linux/arm64  | `arm64_linux`          |
| linux/amd64  | `x86_64_linux`         |

Homebrew pours a macOS bottle on its tagged release and every newer one, so
`bottles.macos` should be the oldest macOS your binaries support. It defaults
to `monterey`, the oldest release current Go toolchains support.

A bottle tag carries no CPU feature level, so Homebrew pours an arm64 bottle
on any ARM64 CPU. Only binaries built for the baseline `goarm64` (`v8.0`) are
bottled; variants such as `v8.0,lse` are left out, because they cannot run on
every CPU the tag covers. In the same way, only amd64 binaries matching
`goamd64` (default `v1`) are bottled. The same rules apply to each slice of a
universal binary: it gets a macOS tag only for the slices that match.

Two binaries that would land at the same path in a bottle (for example, two
builds producing the same binary name) are an error.

Bottles are named `<name>-<version>.<tag>.bottle.tar.gz`, which is the name
Homebrew downloads from the formula's `root_url`.

## GitHub Packages

By default Homebrew downloads the bottles from the release. Set
`bottles.github_packages` to host them on GitHub Packages (`ghcr.io`) instead,
as homebrew-core does:

```yaml {filename=".goreleaser.yaml"}
homebrew_bottles:
  - bottles:
      github_packages: user/homebrew-tap
```

The bottles of a release are pushed as one OCI image index,
`ghcr.io/user/tap/<name>:<version>`, right before the formula is published, and
the formula's `root_url` points there. As Homebrew does, the repository is
lowercased and loses its `homebrew-` prefix. The index carries the metadata
Homebrew reads before it pours a bottle: its download and installed size, the
executables in it, and what it was built for. The bottles are still uploaded to
the release.

A release does not move a version's tag to other bottles, because a formula
already in the tap finds its bottle by checksum in that tag's index. Pushing
the same bottles again is harmless. If a release of the same version builds
different bottles, GoReleaser fails, unless `release.replace_existing_artifacts`
is set: then they go up as the next bottle rebuild (`<version>-1`,
`<version>-2`, …), as Homebrew republishes a bottle, and the formula names that
`rebuild`. The formula published before keeps pouring its own bottles until the
tap is updated.

> [!WARNING]
> Run one release of a version at a time. GoReleaser picks the bottle rebuild
> by reading the tags that already exist, and the registry cannot lock a tag,
> so two jobs publishing different bottles for the same version at once can
> both pick the same rebuild. The second push then moves that tag, and the
> formula the first job wrote can no longer find its bottles. If your CI can
> start more than one release of a version, serialize them, for example with a
> GitHub Actions `concurrency` group keyed on the tag.

GoReleaser logs in with your Docker credentials (`docker login ghcr.io`), or
with `GITHUB_TOKEN` when there are none. The token needs the `packages: write`
permission.

> [!WARNING]
> GitHub creates new packages as private, and Homebrew cannot pour a private
> bottle without credentials. Make the package public after the first release.

## Building from source

By default the formula's `install` block rebuilds each bottled binary with
`go build` and Homebrew's `std_go_args`, reusing the build's `main`, `dir`,
rendered `ldflags` and `CGO_ENABLED` setting, and `go` is added as a build
dependency. `CGO_ENABLED` is rendered per target with the same fields the Go
build has (including `.Name`, `.Path`, `.Ext` and `.Target`; for a universal
binary, once per darwin target of the build, as its slices were built), and
applies only
to its own binary's `go build`, inside a `with_env` block. `-s` and `-w` are left out of
`ldflags`, because `std_go_args` passes them itself (Homebrew 6.0.13 and
later). Package-scoped `ldflags`
(`example.com/foo/cmd/foo=-X main.version=...`) are passed as written, in their
own `-ldflags` after `std_go_args`, since `go build` only reads the package
pattern at the start of the value. The formula leaves out `version` when
Homebrew reads the same version from the source URL, in both Homebrew 7.0 and
earlier releases, and otherwise states it. When `main` is an ellipsis pattern such as `./...`, the formula
builds the main package GoReleaser resolved for that binary, since `go build`
cannot write several packages to one output file. Set `install` to replace
all of that, for example for non-Go builders.

The default only works when it builds the same binary as the bottle, so
GoReleaser fails and asks you to set `install` if a build uses anything it
cannot carry over: `tags`, `gcflags`, `asmflags`, `buildmode`, `overrides`,
a custom `tool` or `command`, `env` other than `CGO_ENABLED`, `flags` other
than `-trimpath` (which `std_go_args` already passes), `-v` and `-x`, or
`ldflags` or a `CGO_ENABLED` that render differently per target (for example
using `.Os` or `.Arch`), a `CGO_ENABLED` that renders to anything but `0` or
`1`, or a binary name produced by more than one build.

Bottles contain only what GoReleaser packs into them. Files you add with
`bottles.files` (completions, manpages) are not in the source archive unless
they are committed, so add the equivalent to `extra_install` for source
builds, e.g. `generate_completions_from_executable(bin/"foo", "completion")`.

## Configuration

```yaml {filename=".goreleaser.yaml"}
homebrew_bottles:
  - # Formula name. Templates: allowed.
    # Default: the project name.
    name: myproject

    # Tap repository; same options as the other Homebrew publishers,
    # including git URLs and pull requests.
    repository:
      owner: user
      name: homebrew-tap
      token: "{{ .Env.HOMEBREW_TAP_GITHUB_TOKEN }}"

    # Default: Formula.
    directory: Formula

    # Default: "Brew formula update for {{ .ProjectName }} version {{ .Tag }}".
    commit_msg_template: "Brew formula update for {{ .ProjectName }} version {{ .Tag }}"
    commit_author:
      name: goreleaserbot
      email: bot@goreleaser.com

    # Build IDs whose binaries go into the bottles.
    # Default: all darwin and linux binaries.
    ids: [myproject]

    # Default: v1.
    goamd64: v1

    # URL template for downloads; must end in the artifact name.
    # Default: the release download URL.
    url_template: "https://github.com/user/repo/releases/download/{{ .Tag }}/{{ .ArtifactName }}"

    description: "Software to create fast and easy drum rolls."
    homepage: "https://example.com/"
    license: "MIT"

    bottles:
      # Oldest macOS codename the bottles are tagged for.
      # Default: monterey.
      macos: monterey

      # Extra files to pack into each bottle, relative to the keg.
      files:
        - src: completions/myproject.zsh
          dst: share/zsh/site-functions/_myproject

      # Host the bottles on GitHub Packages, in this owner/repository,
      # instead of downloading them from the release.
      # Templates: allowed.
      github_packages: user/homebrew-tap

    # Replaces the default `go build` install block (source builds only).
    install: |
      system "go", "build", *std_go_args(ldflags: "-X main.version=#{version}"), "./cmd/myproject"

    # Appended to the install block (source builds only).
    extra_install: |
      generate_completions_from_executable(bin/"myproject", "completion")

    dependencies:
      - name: git
    conflicts: [svn]
    caveats: "How to use this binary"
    post_install: |
      etc.install "app-config.conf"
    service: |
      run [opt_bin/"myproject", "serve"]
    test: |
      system "#{bin}/myproject", "--version"
    custom_block: |
      head "https://github.com/user/repo.git"

    # "true" never publishes; "auto" skips prereleases.
    skip_upload: auto
```

{{% g_include file="includes/prs.md" %}}
