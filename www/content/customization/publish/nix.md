---
title: "Nix User Repositories"
description: "Generate and publish Nix derivations to a Nix User Repository (NUR) automatically with GoReleaser."
linkTitle: NUR
weight: 130
---

After releasing to GitHub, GitLab, or Gitea, GoReleaser can generate and publish
a _nix derivation_ to an existing [Nix User Repository][nur].

The `nix` section specifies how the pkgs should be created:

```yaml {filename=".goreleaser.yaml"}
nix:
  - #
    # Name of the recipe
    #
    # Default: the project name.
    # Templates: allowed.
    name: myproject

    # IDs of the archives to use.
    # Empty means all IDs.
    ids:
      - foo
      - bar

    # GOAMD64 to specify which amd64 version to use if there are multiple
    # versions from the build section.
    #
    # Default: v1.
    goamd64: v1

    # URL which is determined by the given Token (github, gitlab or gitea).
    #
    # Default depends on the client. In the default, each path segment of a
    # raw binary's asset name (`archives.formats: binary`) is escaped.
    # Templates: allowed.
    url_template: "https://github.mycompany.com/foo/bar/releases/download/{{ .Tag }}/{{ .ArtifactName }}"

    # The project name and current git tag are used in the format string.
    #
    # Templates: allowed.
    commit_msg_template: "{{ .ProjectName }}: {{ .Tag }}"

    # Path for the file inside the repository.
    #
    # Default: pkgs/<name>/default.nix.
    # Templates: allowed.
    path: pkgs/foo.nix

    # Your app's homepage.
    #
    # Templates: allowed.
    # Default: inferred from global metadata.
    homepage: "https://example.com/"

    # Your app's description.
    #
    # Templates: allowed.
    # Default: inferred from global metadata.
    description: "Software to create fast and easy drum rolls."

    # License name.
    #
    # Default: inferred from global metadata.
    license: "mit"

    # The name of the binary inside the package, used for `meta.mainProgram`
    # (which is what `nix run` invokes).
    #
    # Templates: allowed.
    # {{< g_inline_version "v2.16" >}}
    main_program: "drumroll"

    # Setting this will prevent goreleaser to actually try to commit the updated
    # package - instead, it will be stored on the dist directory only,
    # leaving the responsibility of publishing it to the user.
    #
    # If set to auto, the release will not be uploaded to the repository
    # in case there is an indicator for prerelease in the tag e.g. v1.0.0-rc1
    #
    # Templates: allowed.
    skip_upload: true

    # Runtime dependencies of the package.
    dependencies:
    - zsh
    - chromium
    - name: bash
      os: linux
    - name: fish
      os: darwin

    # Custom install script.
    #
    # Default: 'mkdir -p $out/bin; cp -vr $binary $out/bin/$binary', and
    #   `makeWrapper` if `dependencies` were provided.
    #   When using `archives.formats: binary`, the default is
    #   'mkdir -p $out/bin; install -m755 $src $out/bin/$binary' instead, and
    #   `makeBinaryWrapper` is used if `dependencies` were provided.
    # Templates: allowed.
    install: |
      mkdir -p $out/bin
      cp -vr ./foo $out/bin/foo

    # Custom additional install instructions.
    # This has the advantage of preventing you to rewrite the `install` script
    # if the defaults work for you.
    #
    # Templates: allowed.
    extra_install: |
      installManPage ./manpages/foo.1.gz

    # Custom post_install script.
    # Could be used to do any additional work after the "install" script
    #
    # Templates: allowed.
    post_install: |
      installShellCompletion ./completions/*

    # Format the generated file.
    # Valid options: 'nixfmt', 'alejandra'.
    #
    # {{< g_inline_version "v2.14" >}}
    formatter: nixfmt

{{% g_include file="includes/repository.md" %}}
```

{{< g_templates >}}

## Binary archives

{{< g_version "v2.21" >}}

Packages can also be generated from archives using `formats: binary`.
In that case, the binary is downloaded as is: the package sets
`dontUnpack = true` and installs `$src` into `$out/bin`.

Archives take precedence: if the package selects at least one archive, raw
binaries are ignored, on every platform. Raw binaries are used only when no
archive is selected, for example when `ids` selects only `formats: binary`
archives.

The binary must have the same name on every platform, unless you set a custom
`install` script that handles the different names, e.g.
`mkdir -p $out/bin; install -m755 $src $out/bin/foo`.
The package has a single script for every platform, so `install`,
`extra_install` and `post_install` must render the same for each binary: a
template such as `{{ .Binary }}` or `{{ .Os }}` that differs between them makes
the pipe fail. The `time` function reads the clock on every use, so it can also
render differently: use `{{ .Now.Format "..." }}` for a stable value.

In these packages, the scripts keep their indentation, blank lines and trailing
whitespace (e.g. in a heredoc), and they are templated once: their output is not parsed as a
template again. With `dependencies`, the binary is wrapped with
`makeBinaryWrapper`, which keeps any character of its name as is.

A raw-binary package holds a single binary per platform. If one `archives` entry with
`formats: binary` gets more than one build, split those builds into separate
`archives` entries (each with its own `id`), and create one package per entry.

## Things not supported

- Generating packages that compile from source (using `buildGoModule`)

## Dependencies

### `nix-hash`

{{< g_version "v2.19" >}}

GoReleaser now hashes the artifacts itself, so `nix-hash` no longer needs to be
in the `$PATH`. Nothing in this pipe requires Nix to be installed any more.

On earlier versions, the `nix-hash` binary had to be available in the `$PATH`,
and the pipe was skipped when it was missing.

[iss4034]: https://github.com/goreleaser/goreleaser/issues/4034

### GitHub Actions

To publish a package from one repository to another using GitHub Actions, you
cannot use the default action token.
You must use a separate token with content write privileges for the tap
repository.
You can check the
[resource not accessible by integration](/resources/errors/resource-not-accessible-by-integration/)
for more information.

## Setting up a NUR

To set up a Nix User Repository, follow the instructions in their
[repository][nur].

Then, you'll need to:

- publish a release with GoReleaser: it should create the package at
  `./pkgs/{name}/default.nix` or whatever path you set it up to
- make sure `./flake.nix` is correct with what you want, especially the
  `systems` bit
- add your package to `./default.nix`
- edit your `README.md` removing the template stuff

That's it!

[nur]: https://github.com/nix-community/NUR

{{% g_include file="includes/prs.md" %}}
