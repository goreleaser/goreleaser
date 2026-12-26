---
title: "Alpine Linux APKBUILDs"
linkTitle: APKBUILD
weight: 125
---

{{< g_version "v2.20-unreleased" >}}

After releasing to GitHub, GitLab, or Gitea, GoReleaser can generate and
publish an [`APKBUILD`][apkbuild] that packages prebuilt Linux binaries.

Binary artifacts and archives in `tar`, `tgz`, `tar.gz`, `tar.xz`, and `zip`
formats are supported.

When an archive ID produces multiple formats for the same architecture,
GoReleaser deterministically selects the first available format in this order:
`tar.gz`, `tgz`, `tar.xz`, `tar`, then `zip`.

Lowercase prerelease labels `alpha`, `beta`, `pre`, and `rc`, optionally
followed by a single digit, map to their `apk` equivalents (e.g. `1.2.3-rc2` becomes `1.2.3_rc2`).
Other labels, such as `dev`, `nightly`, or `preview`, uppercase labels, such as
`1.2.3-RC1`, more than one digit, such as `1.2.3-rc10`, and any separator after
the label, such as `1.2.3-rc.2` or `1.2.3-rc-2`, fail the pipe rather than
generate package versions that can collide or prevent upgrades: SemVer orders
every `rc.N` before every `rcN`, `RC1` before `rc1`, and `rc10` before `rc2`,
and `apk` cannot express these.

SemVer build metadata does not affect precedence, so it is dropped from
`pkgver` (e.g. `1.2.3-rc1+build.1` becomes `1.2.3_rc1`).

The default snapshot version template is supported for stable and prerelease
tags. Its `-SNAPSHOT-<commit>` suffix becomes an `_git` suffix with a numeric
hash. Snapshot versions are deterministic, but are not chronologically ordered.

This integration does not create `.apk` packages. To create those directly,
use [nFPM][nfpm] instead.

> [!WARNING]
> Alpine's official `aports` repository has its own package policies and uses
> forks and merge requests for contributions. This integration commits an
> `APKBUILD` to a configured Git repository; it does not create a merge request.

```yaml {filename=".goreleaser.yaml"}
apkbuilds:
  - # Package name.
    #
    # Default: ProjectName.
    # Templates: allowed.
    name: package

    # Artifact IDs to filter for.
    # Empty means all IDs (no filter).
    # There must be at most one artifact per Alpine architecture.
    ids:
      - foo
      - bar

    # Your app's homepage.
    # Required.
    # Templates: allowed.
    homepage: "https://example.com/"

    # Your app's description.
    # Required.
    # Templates: allowed.
    description: "Software to create fast and easy drum rolls."

    # Package maintainer.
    # At most one entry is allowed.
    maintainers:
      - "Foo Bar <foo@example.com>"

    # Package contributors.
    contributors:
      - "Foo Zaz <zaz@example.com>"

    # SPDX identifier of your app's license.
    # Required.
    # Templates: allowed.
    license: "MIT"

    # SSH private key used to commit to the Git repository.
    # This can be either a path or the key contents.
    #
    # IMPORTANT: the key must not be password-protected.
    # WARNING: do not expose your private key in the configuration file.
    private_key: "{{ .Env.APKBUILD_KEY }}"

    # Git repository to which the APKBUILD will be published.
    git_url: "ssh://git@example.com/packages/aports.git"

    # Prevent GoReleaser from committing the generated APKBUILD.
    # The file will still be available in the dist directory.
    #
    # If set to auto, prereleases will not be published.
    # Templates: allowed.
    skip_upload: true

    # GOAMD64 version to use when filtering artifacts.
    #
    # Default: 'v1'.
    goamd64: "v1"

    # Packages for which this package provides an alternative.
    provides:
      - package-cli

    # Runtime dependencies.
    depends:
      - ca-certificates

    # Build-time dependencies.
    makedepends:
      - tar

    # Packages replaced by this package.
    replaces:
      - old-package

    # abuild options.
    #
    # '!check' is always included because this integration packages prebuilt binaries.
    options:
      - "!check"

    # Alpine package release number.
    #
    # Default: '0'.
    rel: "0"

    # Custom package instructions.
    #
    # The $srcdir, $pkgdir, and $_source variables are available.
    # By default, GoReleaser installs the binaries into $pkgdir/usr/bin.
    # The instructions are emitted verbatim, whitespace included, so
    # here-documents work as expected.
    package: |-
      install -Dm755 "$srcdir/mybin" "$pkgdir/usr/bin/mybin"
      install -Dm644 "$srcdir/LICENSE" "$pkgdir/usr/share/licenses/mybin/LICENSE"

    # Commit message.
    #
    # Default: 'Update to {{ .Tag }}'.
    # Templates: allowed.
    commit_msg_template: "apkbuild updates"

    # Value passed to GIT_SSH_COMMAND.
    #
    # Default: 'ssh -i {{ .KeyPath }} -o StrictHostKeyChecking=accept-new -F /dev/null'.
    git_ssh_command: "ssh -i {{ .Env.KEY }} -o SomeOption=yes"

    # Download URL for each release artifact.
    # When unset, only artifacts matched by `release.ids` are used.
    #
    # Default: depends on the release client.
    # Templates: allowed.
    url_template: "https://example.com/releases/{{ .Tag }}/{{ .ArtifactName }}"

    # Directory in which APKBUILD will be created inside the Git repository.
    # This is useful for aports-style repositories containing multiple packages.
    # Entries that publish to the same repository need different directories.
    # It cannot be, or be inside, a symbolic link of the repository.
    #
    # Default: '.'.
    # Templates: allowed.
    directory: "testing/package"

    # Disable this particular APKBUILD configuration.
    # Templates: allowed.
    disable: "{{ .IsSnapshot }}"

{{% g_include file="includes/commit_author.md" %}}
```

Supported architecture mappings are:

| Go          | Alpine        |
|-------------|---------------|
| `amd64`     | `x86_64`      |
| `386`       | `x86`         |
| `arm64`     | `aarch64`     |
| `arm/v6`    | `armhf`       |
| `arm/v7`    | `armv7`       |
| `ppc64le`   | `ppc64le`     |
| `s390x`     | `s390x`       |
| `riscv64`   | `riscv64`     |

{{< g_templates >}}

[apkbuild]: https://wiki.alpinelinux.org/wiki/APKBUILD_Reference
[nfpm]: /customization/package/nfpm/
