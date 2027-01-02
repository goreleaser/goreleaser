---
title: "Docker Images with Ko"
description: "Build and publish container images for Go projects directly with ko in GoReleaser."
linkTitle: Ko
weight: 140
---

You can also use [ko][] to build and publish Docker container images.

Please notice that ko will build your binary again.
That shouldn't increase the release times too much, as it'll use the same build
options as the [build][] pipe when possible, so the results will probably be
cached.

> [!WARNING]
> When on `--snapshot` mode, Ko will publish the image to `goreleaser.ko.local`.
> If it's a regular build, Ko will only run in the publishing phase.

> [!NOTE]
> For Ko to work you still need to log in, either with `docker login` or
> something else.

```yaml {filename=".goreleaser.yaml"}
kos:
  - # ID of this image.
    #
    # Default: project name.
    id: foo

    # Build ID that should be used to import the build settings.
    #
    # Default: id.
    build: build-id

    # Main path to build.
    # It must be a relative path
    #
    # Default: build.main.
    main: ./cmd/...

    # Working directory used to build.
    #
    # Default: build.dir.
    working_dir: .

    # Base image to publish to use.
    #
    # The image is fetched from its registry first. If that fails, the image
    # from the local Docker daemon is used instead. {{< g_inline_version "v2.13" >}}
    #
    # Default: 'cgr.dev/chainguard/static'.
    # Templates: allowed.
    base_image: alpine

    # Labels for the image.
    #
    # Templates: allowed (values only).
    labels:
      foo: bar

    # Annotations for the OCI manifest.
    #
    # Templates: allowed (values only).
    annotations:
      foo: bar

    # The default user the image should be run as.
    user: "1234:1234"

    # Repositories to push to.
    #
    # First one will be used on Ko build, the other ones will be copied from the
    # first one using crane.
    #
    # If the '$KO_DOCKER_REPO' environment variable is set, it replaces this
    # list (and 'repository') for every ko build, like it does on the ko CLI.
    #
    # Default: [ '$KO_DOCKER_REPO' ].
    # Templates: allowed.
    repositories:
      - ghcr.io/foo/bar
      - foo/bar

    # Repository to push to.
    #
    # Replaced by '$KO_DOCKER_REPO' when it is set.
    #
    # Deprecated: use 'repositories' instead.
    # Templates: allowed.
    repository: ghcr.io/foo/bar

    # Platforms to build and publish.
    # Empty platforms are ignored, and the image is skipped if none are left.
    #
    # Default: 'linux/amd64'.
    # Templates: allowed. {{< g_inline_version "v2.20" >}}
    platforms:
      - linux/amd64
      - linux/arm64

    # Tag to build and push.
    # Empty tags are ignored, but at least one tag must be non-empty when
    # publishing {{< g_inline_version "v2.20.7" >}}.
    # Snapshots do not need any tag, as the image is loaded into the local
    # daemon tagged with its digest.
    #
    # Default: 'latest'.
    # Templates: allowed.
    tags:
      - latest
      - "{{.Tag}}"
      - "{{if not .Prerelease}}stable{{end}}"

    # Creation time given to the image
    # in seconds since the Unix epoch as a string.
    #
    # Templates: allowed.
    creation_time: "{{.CommitTimestamp}}"

    # Creation time given to the files in the kodata directory
    # in seconds since the Unix epoch as a string.
    #
    # Templates: allowed.
    ko_data_creation_time: "{{.CommitTimestamp}}"

    # SBOM format to use.
    #
    # Default: 'spdx'.
    # Valid options are: spdx and none.
    sbom: none

    # Path to file where the SBOM will be written
    #
    # Default: unset - no SBOM written to filesystem (but still uploaded to oci repository).
    sbom_directory: "out/sbom"

    # Ko publishes images to the local Docker daemon
    # when GoReleaser is executed with the --snapshot flag.
    # Use the local_domain attribute to configure the local registry (e.g. kind.local).
    #
    # Default "goreleaser.ko.local" - local docker registry is used.
    # Templates: allowed.
    # {{< g_inline_version "v2.10" >}}
    local_domain: "goreleaser.ko.local"

    # Ldflags to use on build.
    #
    # Default: build.ldflags.
    # Templates: allowed.
    ldflags:
      - foo
      - bar

    # Flags to use on build.
    #
    # Default: build.flags.
    # Templates: allowed.
    flags:
      - foo
      - bar

    # Env to use on build.
    #
    # If build.tool is a versioned Go binary (e.g. 'go1.25.3', as installed by
    # golang.org/dl), 'GOTOOLCHAIN' is set to it, unless already set here
    # {{< g_inline_version "v2.21-unreleased" >}}.
    # The '+auto' suffix is added (e.g. 'go1.25.3+auto'), so Go can still
    # switch to a newer toolchain if go.mod requires it, like when running the
    # versioned binary directly. Set 'GOTOOLCHAIN=go1.25.3' here to pin it.
    #
    # Default: build.env.
    # Templates: allowed.
    env:
      - FOO=bar
      - SOMETHING=value

    # Linux capabilities to set on the binary inside the image.
    #
    # Accepts the same values as Docker's --cap-add, e.g. 'net_bind_service',
    # 'cap_net_bind_service' or 'NET_BIND_SERVICE'.
    # Note: setting this disables ko's layer cache for this image.
    #
    # {{< g_inline_version "v2.19" >}}
    linux_capabilities:
      - net_bind_service

    # Whether to disable this particular Ko configuration.
    #
    # Templates: allowed.
    # {{< g_inline_version "v2.8" >}}
    disable: "{{ .IsSnapshot }}"

    # Bare uses a tag on the $KO_DOCKER_REPO without anything additional.
    bare: true

    # Whether to preserve the full import path after the repository name.
    preserve_import_paths: true

    # Whether to use the base path without the MD5 hash after the repository name.
    base_import_paths: true
```

Refer to [ko's project page][ko] for more information.

> [!WARNING]
> Note that while GoReleaser's build section will evaluate environment
> variables for each target being built, Ko doesn't.
> This means that variables like `.Os`, `.Arch`, and the sorts, will not be
> available.

## Example

Here's a minimal example:

```yaml {filename=".goreleaser.yaml"}
before:
  hooks:
    - go mod tidy

builds:
  - env: ["CGO_ENABLED=1"]
    binary: test
    goos:
      - darwin
      - linux
    goarch:
      - amd64
      - arm64

kos:
  - repositories: [ghcr.io/caarlos0/test-ko]
    tags:
      - "{{.Version}}"
      - latest
    bare: true
    preserve_import_paths: false
    platforms:
      - linux/amd64
      - linux/arm64
```

This will build the binaries for `linux/arm64`, `linux/amd64`, `darwin/amd64`
and `darwin/arm64`, as well as the Docker images and manifest for Linux.

## Signing KO manifests

KO will add the built manifest to the artifact list, so you can sign them with
`docker_signs`:

```yaml {filename=".goreleaser.yaml"}
docker_signs:
  - artifacts: manifests
```

[ko]: https://ko.build
[build]: /customization/builds/builders/go/
