---
title: "Chocolatey Packages"
description: "Generate and publish Chocolatey nupkg packages for Windows installations using GoReleaser."
weight: 120
---

GoReleaser can also generate `nupkg` packages.
[Chocolatey](http://chocolatey.org/) packages use the `nupkg` format and let you
publish your project directly to the Chocolatey Repository, from where users can
install it locally or across Windows distributions.

You can read more about it in the [chocolatey docs](https://docs.chocolatey.org/).

Available options:

```yaml {filename=".goreleaser.yaml"}
chocolateys:
  - # Your app's package name.
    # The value may not contain spaces or character that are not valid for a
    # URL.
    # If you want a good separator for words, use '-', not  '.'.
    #
    # Default: the project name.
    name: foo

    # IDs of the archives to use.
    # Empty means all IDs.
    # Attention: Windows archives must be in the 'zip', 'tar', 'gz', or
    # 'xz' format.
    # Compressed tarballs, including the default 'tar.gz', are ignored, as
    # Chocolatey can't fully extract them.
    # With 'xz', the archive 'name_template' must end in '.exe' (e.g. 'app.exe'),
    # otherwise the installed file has no '.exe' extension and can't be run.
    # A package can only have one archive per architecture, so if your build
    # produces several Windows archives for the same GOARCH, filter them here.
    ids:
      - foo
      - bar

    # Your Chocolatey package's source URL.
    # It points at the location of where someone can find the packaging files
    # for the package.
    package_source_url: https://github.com/foo/chocolatey-package

    # Your app's owner.
    # It basically means you.
    owners: Drum Roll Inc

    # The app's title.
    # A human-friendly title of the package.
    #
    # Default: the project name.
    title: Foo Bar

    # Your app's authors (probably you).
    authors: Drummer

    # Your app's project url.
    # It is a required field.
    project_url: https://example.com/

    # Which format to use.
    #
    # Valid options are:
    # - 'msi':     msi installers (requires the MSI pipe configured) {{< g_inline_pro >}}
    # - 'nsis':    nsis installers (requires the NSIS pipe configured) {{< g_inline_pro >}}
    # - 'archive': archives (only if format is zip),
    #
    # Default: 'archive'.
    # This feature is only available in GoReleaser Pro.
    use: msi

    # URL which is determined by the given Token (github,
    # gitlab or gitea).
    #
    # Default: depends on the git remote.
    # Templates: allowed.
    url_template: "https://example.org/{{ .Tag }}/{{ .ArtifactName }}"

    # App's icon.
    icon_url: "https://example.org/icon.png"

    # Your app's copyright details.
    #
    # Templates: allowed.
    copyright: 2022 Drummer Roll Inc

    # App's license information url.
    license_url: https://github.com/foo/bar/blob/main/LICENSE

    # Your app's require license acceptance:
    # Specify whether the client must prompt the consumer to accept the package
    # license before installing.
    require_license_acceptance: false

    # Your app's source url.
    project_source_url: https://github.com/foo/bar

    # Your app's documentation url.
    docs_url: https://github.com/foo/bar/blob/main/README.md

    # App's bugtracker url.
    bug_tracker_url: https://github.com/foo/barr/issues

    # Your app's tag list.
    tags: "foo bar baz"

    # Your app's summary:
    #
    # Templates: allowed.
    summary: Software to create fast and easy drum rolls.

    # This the description of your Chocolatey package.
    # Supports markdown.
    #
    # Templates: allowed.
    description: |
      {{ .ProjectName }} installer package.
      Software to create fast and easy drum rolls.

    # Your app's release notes.
    # A description of the changes made in this release of the package.
    # Supports markdown. To prevent the need to continually update this field,
    # providing a URL to an external list of Release Notes is perfectly
    # acceptable.
    #
    # Templates: allowed.
    release_notes: "https://github.com/foo/bar/releases/tag/v{{ .Version }}"

    # App's dependencies
    # The version is not required.
    dependencies:
      - id: nfpm
        version: 2.20.0

    # The API key that should be used to push to the Chocolatey repository.
    #
    # WARNING: do not expose your api key in the configuration file!
    # Templates: allowed.
    api_key: "{{ .Env.CHOCOLATEY_API_KEY }}"

    # The source repository that will push the package to.
    source_repo: "https://push.chocolatey.org/"

    # Setting this will prevent GoReleaser to actually try to push the package
    # to Chocolatey repository, leaving the responsibility of publishing it to
    # the user.
    skip_publish: true

    # GOAMD64 to specify which amd64 version to use if there are multiple
    # versions from the build section.
    #
    # Default: 'v1'.
    goamd64: v1
```

> [!WARNING]
> **Beware when testing this**
>
> Chocolatey packages are manually reviewed, so please, be mindful to not
> publish "testing" packages that you do not intend on having published.

{{< g_templates >}}

> [!NOTE]
> GoReleaser will not install `chocolatey`/`choco` nor any of its dependencies
> for you.
