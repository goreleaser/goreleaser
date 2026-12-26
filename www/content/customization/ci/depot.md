---
title: "Depot CI"
description: "Run GoReleaser on Depot CI with a GitHub Actions workflow that releases on Git tag pushes."
weight: 65
---

[Depot CI](https://depot.dev/docs/ci/overview) runs GitHub Actions workflows
from the `.depot/workflows` directory, so you can use the official
[GoReleaser Action](/customization/ci/actions/) there.

This workflow creates a release only when you push a tag:

```yaml {filename=".depot/workflows/release.yml"}
name: goreleaser

on:
  push:
    # run only against tags
    tags:
      - "*"

permissions:
  contents: write

jobs:
  goreleaser:
    runs-on: depot-ubuntu-latest
    steps:
      - name: Checkout
        uses: actions/checkout@v7
        with:
          fetch-depth: 0
      - name: Set up Go
        uses: actions/setup-go@v7
        with:
          go-version: stable
      - name: Run GoReleaser
        uses: goreleaser/goreleaser-action@v7
        with:
          version: "~> v2"
          args: release --clean
        env:
          GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}
```

`fetch-depth: 0` is required, as GoReleaser needs the full commit history.

> [!WARNING]
> If you already release from `.github/workflows`, remove that workflow when you
> switch. Otherwise, both run on the same tag and try to publish the release.

> [!NOTE]
> `GITHUB_TOKEN` can't push to GitHub Packages, including `ghcr.io`, from Depot
> CI. To push Docker images there, sign in with a personal access token that has
> the `write:packages` scope.

See the [GitHub Actions page](/customization/ci/actions/) for signing, token
permissions, and the inputs the action accepts, and the
[Depot CI quickstart](https://depot.dev/docs/ci/quickstart) to connect your
repository.
