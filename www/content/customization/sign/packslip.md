---
title: "Packslip manifests"
linkTitle: "Packslip"
weight: 25
---

{{< g_version "v2.21" >}}

[Packslip](https://packslip.dev/) is an open format for publishing a signed
release manifest next to your release artifacts. The manifest lists each
artifact's checksums, target platform, download URL, and executable path, so
installers such as [mise](https://mise.jdx.dev) can select and verify the right
download without guessing from file names.

GoReleaser can create and keylessly sign a Packslip manifest for your GitHub.com
release and upload it as `packslip.sigstore.json`.

## Usage

Packslip signing uses keyless [Sigstore](https://www.sigstore.dev/) with the
OIDC identity of your GitHub Actions job, so there is no signing key to manage.
It is opt-in: add an entry to `packslips` to publish a manifest.

```yaml {filename=".goreleaser.yaml"}
packslips:
  - {}
```

You can conditionally disable the manifest with a boolean or template:

```yaml {filename=".goreleaser.yaml"}
packslips:
  - # Whether to skip creating this manifest.
    #
    # Templates: allowed.
    disable: "{{ .IsNightly }}"
```

At most one enabled entry in `packslips` is supported (disabled sibling entries
are allowed).

## GitHub Actions workflow

On GitHub Actions, grant `id-token: write` alongside `contents: write` so
GoReleaser can request an OIDC token and upload the signed bundle to the
GitHub.com release:

```yaml {filename=".github/workflows/release.yml"}
name: release

on:
  push:
    tags:
      - "v*"

permissions:
  contents: write
  id-token: write

jobs:
  release:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0
      - uses: actions/setup-go@v5
        with:
          go-version-file: go.mod
      - uses: goreleaser/goreleaser-action@v6
        with:
          version: "~> v2"
          args: release --clean
        env:
          GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}
```

Only public `github.com` releases are supported; self-hosted GitHub Enterprise
and other forges are not supported yet. The GitHub Actions caller repository
must match the release repository (`release.github`), because the keyless
certificate is bound to the caller repository. Reusable workflows hosted in
another repository work as long as the caller repository matches the release
repository.

Consumers verify `packslip.sigstore.json` against the workflow certificate
identity and the GitHub Actions OIDC issuer
`https://token.actions.githubusercontent.com`:

```sh
cosign verify-blob-attestation \
  --bundle packslip.sigstore.json \
  --type https://packslip.dev/release/v1 \
  --certificate-identity "https://github.com/<owner>/<repo>/.github/workflows/release.yml@refs/tags/<tag>" \
  --certificate-oidc-issuer "https://token.actions.githubusercontent.com" \
  <artifact>
```

## What is described

- Single default-level Go executables packaged in `tar.gz` or `zip` archives,
  or uploaded as raw binaries (`formats: [binary]`).
- Only archives and binaries selected for the GitHub release (including
  `release.ids` filtering).
- The final bytes produced after signing, notarizing, and artifact refresh.
- Asset file names using ASCII letters, digits, `.`, `_`, and `-` without a
  leading or trailing `.` (to prevent GitHub from rewriting asset names after
  their download URLs are signed).
- The release version normalized to strict semver (for example, `v1.2` is signed
  as `1.2.0`), while the download URLs and source tag keep the original git tag.
- Source repository, commit, and tag metadata from the git checkout.

## Output, discovery, and skips

- The bundle is written to `dist/packslip.sigstore.json` and uploaded to the
  GitHub release as `packslip.sigstore.json`, the default file name installers
  look for.
- `packslip.sigstore.json` is written to `dist` and uploaded directly to the
  GitHub release. It is not added to `artifacts.json` or registry-based
  publisher inputs, and it does not affect checksums or checksum signatures.
- If you configure custom `publishers.extra_files` with a broad filesystem glob
  matching `dist`, that glob can independently match
  `dist/packslip.sigstore.json`; use specific globs there if you do not want to
  upload the bundle elsewhere.
- Packslip manifest creation is skipped when `--skip=packslip`,
  `--skip=publish`, `--snapshot`, `release.disable`, or `release.skip_upload` is
  set, or when no eligible archives or binaries are uploaded. `--skip=sign` does
  not skip Packslip.
