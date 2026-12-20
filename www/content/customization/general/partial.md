---
title: "Split & Merge"
description: "Split GoReleaser Pro builds across native OS runners and merge artifacts into one release."
weight: 110
---

With GoReleaser Pro, you can split and merge `goreleaser release` runs.

{{< g_featpro >}}

This feature can help in some areas:

1. CGO, as you can build each platform in their target OS and merge later;
1. Native packaging and signing for Windows and macOS (more features for this
   will be added soon);
1. Speed up slow builds, by splitting them into multiple workers;

## Usage

You don't really need to set anything up. To get started, run:

```bash
goreleaser release --clean --split
GOOS=darwin goreleaser release --clean --split
GGOOS=windows goreleaser release --clean --split
```

Note that this step will push your Docker images as well.
Docker manifests are not created yet, though.

> [!IMPORTANT]
> **Docker images**
>
> The above is true for `dockers`/`docker_manifests` only.
>
> With [`dockers_v2`](/customization/package/dockers_v2/), nothing is built in
> this step: since `docker buildx` builds and pushes the manifest in a single
> run, the images are built and pushed in the merge step, which is when all the
> artifacts for all the platforms are available.
>
> This means the machine running the merge step needs to have `docker buildx`
> set up as well.

- In the first example, it'll build for the current `GOOS` (as returned by
  `runtime.GOOS`).
- In the second, it'll use the informed `GOOS`. This env will also bleed to
  things like before hooks, so be aware that any `go run` commands ran by
  GoReleaser there might fail.
- The third example uses the informed `GGOOS`, which is used only to filter
  which targets should be built, and does not affect anything else (as the
  second option does).

Those commands will create the needed artifacts for each platform in
`dist/$GOOS`.

You can also specify `GOARCH` and `GGOARCH`, which only take effect if you set
`partial.by` to `target`.

When splitting by target with a non-Go builder, set `TARGET` to an exact entry
from the build's `targets` list, including any suffix. For example, if a Rust
build lists `aarch64-unknown-linux-gnu.2.17`, run:

```bash
TARGET=aarch64-unknown-linux-gnu.2.17 goreleaser release --clean --split
```

For Go builds, GoReleaser fills in default variant suffixes before matching.
For example, `TARGET=darwin_amd64` selects `darwin_amd64_v1`.

`TARGET` takes precedence over OS and architecture variables. Without it,
GoReleaser uses `GGOOS` and `GGOARCH`, falling back independently to `GOOS`
and `GOARCH`, then to the host OS and architecture.

If the configuration includes a Go build, GoReleaser uses the Go target filter.
Otherwise, it selects the first target matching the OS and architecture in each
build's `targets` list. If several builds match, the last matching build
determines the target. For example, if both GNU and musl targets match in one
build, list the preferred one first or set `TARGET` to select it explicitly.

Automatic matching for non-Go builds covers `linux`, `darwin`, and `windows`
with `arm64`, `amd64`, or `386`. Matching also depends on how the builder
spells the target. For example, the `386` filter recognizes `i386`, `i586`,
and `i686`. For a Zig build targeting `x86-linux-gnu`, set
`TARGET=x86-linux-gnu` explicitly. Other architectures such as `riscv64` also
require an explicit target. If no target matches automatically, the split fails.

Now, to continue, run:

```bash
goreleaser continue --merge
```

This last step will run some extra things that were not run during the previous
step:

- merge previous contexts and artifacts lists
- pull previously built images (`dockers`)
- build and push the Docker images (`dockers_v2`)
- create the source archive (if enabled)
- checksum all artifacts
- sign artifacts (according to configuration)
- SBOM artifacts (according to configuration)
- run all the publishers
- run all the announcers

> [!WARNING]
> Please notice that this step will not run anything that the previous step
> already did.
> For example, it will not build anything again, nor run any `hooks` you have
> defined.
> It will only merge the previous results and publish them.

You can also run the publishing and announce steps separately:

```bash
goreleaser publish --merge
goreleaser announce --merge
```

## Customization

You can choose by what you want your pipeline to be split by:

```yaml {filename=".goreleaser.yaml"}
partial:
  # By what you want to build the partial things.
  #
  # Valid options are `target` and `goos`:
  # - `target`: `GOOS` + `GOARCH`.
  # - `goos`: `GOOS` only
  #
  # Default: `goos`.
  by: target
```

## Integration with GitHub Actions

You can find an example project
[here](https://github.com/goreleaser/example-split-merge-real).
Feel free to dive into the workflow and the GoReleaser configuration.

The main thing to keep an eye on is the use of the cache action. Make sure to
use a specific key for the release to prevent mixing, for example, a snapshot or
nightly build with a production one.
