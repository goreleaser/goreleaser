---
title: "Packslip manifests"
linkTitle: "Packslip"
weight: 25
---

[Packslip](https://packslip.dev/) is an open format for publishing a signed
release manifest next to your release artifacts. The manifest lists each
artifact's checksums, target platform, download URL, and executable path, so
installers such as [mise](https://mise.jdx.dev) can select and verify the right
download without guessing from file names.

GoReleaser can create and keylessly sign a Packslip manifest for your
GitHub.com or GitLab.com release and upload it as `packslip.sigstore.json`, or
publish one manifest per tool when a GitHub.com monorepo release ships several
tools.

## Usage

Packslip signing uses keyless [Sigstore](https://www.sigstore.dev/) with the
OIDC identity of your CI job (GitHub Actions or GitLab.com CI), so there is no
signing key to manage. It is opt-in: add an entry to `packslips` to publish a
manifest.

```yaml {filename=".goreleaser.yaml"}
packslips:
  - {}
```

Available options:

```yaml {filename=".goreleaser.yaml"}
packslips:
  - # Whether to skip creating this manifest.
    #
    # Templates: allowed.
    disable: "{{ .IsNightly }}"

    # Packslip project name.
    # On GitHub.com, must match `github.com/<owner>/<repo>` or a subpath under
    # it (`github.com/<owner>/<repo>/<subpath>`).
    # On GitLab.com, must match `gitlab.com/<group>[/<subgroup>]/<project>`
    # (monorepo subpaths are not supported on GitLab.com).
    #
    # Default: the release repository (`github.com/...` or `gitlab.com/...`).
    project: github.com/acme/tools/foo

    # Archive IDs from the release upload plan to include in this manifest.
    # An empty list selects all eligible archives and binaries in the release.
    # Non-empty IDs that match no eligible release artifacts fail the release.
    ids:
      - foo

    # Override the download URL recorded for each artifact in the manifest.
    # Must render to an absolute `https://` URL (no `http://`, userinfo, or
    # `#` fragments). Does not upload to the mirror; the SCM release remains
    # the bundle sink and release asset naming rules still apply.
    #
    # Templates: allowed (with artifact fields such as `.ArtifactName`, `.Os`, `.Arch`).
    # Default: the SCM release download URL.
    url_template: "https://downloads.example.org/{{ urlPathEscape .ProjectName }}/{{ urlPathEscape .Tag }}/{{ urlPathEscape .ArtifactName }}"
```

## Download URLs and mirrors

By default, GoReleaser signs the release's HTTPS download URL:

- On GitHub.com: `https://github.com/<owner>/<repo>/releases/download/<tag>/<name>`
- On GitLab.com: `https://gitlab.com/<group>[/<subgroup>]/<project>/-/releases/<tag>/downloads/<name>`

Set `url_template` when consumers download the same signed artifact bytes from
an HTTPS mirror or CDN instead of the SCM host. GoReleaser renders
`url_template` per selected artifact using `tmpl` with artifact fields
(`.ArtifactName`, `.ProjectName`, `.Tag`, `.Version`, `.Os`, `.Arch`, etc.).
Use `urlPathEscape` for individual path segments and `urlquery` for query
values.

All signed download URLs must be absolute `https://` URLs. Plain `http://` URLs
are rejected (not silently upgraded) because `packslip` enforces HTTPS for
network downloads and redirects. `url_template` overrides only the recorded
download URL; it does not upload artifacts to the mirror, and the active SCM
release still receives the uploaded bundle. Avoid embedding expiring tokens or
secrets in `url_template` query strings, as signed download URLs are written
into the public manifest.

## Monorepos

When one GitHub release ships several tools, add one `packslips` entry per tool,
select its archive IDs with `ids`, and set `project` to a subpath under the
release repository as defined in the Packslip
[Monorepos](https://packslip.dev/release/v1/#monorepos) specification. For a
repository `acme/tools` whose archives have the IDs `foo` and `bar`:

```yaml {filename=".goreleaser.yaml"}
packslips:
  - ids: [foo]
    project: github.com/acme/tools/foo
  - ids: [bar]
    project: github.com/acme/tools/cmd/bar
```

This writes and uploads `packslip.foo.sigstore.json` and
`packslip.cmd-bar.sigstore.json`, each describing only its selected tool.

- Installers select a manifest by its signed `project` name, not its file name.
- `github.com/<owner>/<repo>` is normalized to lowercase ASCII, while any
  monorepo `/<subpath>` preserves case. Two active entries cannot resolve to
  the same canonical `project` (including default vs explicit root entries), nor
  derive the same or case-equivalent bundle file name (for example,
  `cmd/bar` and `cmd-bar` both derive `packslip.cmd-bar.sigstore.json`, and
  `Foo` vs `foo` collide on case-insensitive filesystems).
- `ids` filters the final GitHub release upload plan (after `release.ids`
  filtering) by archive ID (`archives[].id`), not build ID. If a non-empty `ids`
  list matches no eligible release archives or binaries, GoReleaser fails before
  requesting an OIDC token or creating the release.
- Leaving `ids` empty selects all eligible release archives and binaries. In a
  monorepo with multiple tools targeting the same OS/arch/format, set distinct
  archive `ids` per entry to avoid duplicate-selector errors. Overlapping `ids`
  across distinct projects with non-colliding bundle names are allowed.
- All local validation, collision checks, and OIDC signer authorization run
  before any manifest is signed. Manifests are then signed serially into
  Sigstore's public Rekor transparency log; if a later signing or file-write
  step fails, GoReleaser removes local bundle files created by that batch and
  aborts before creating the GitHub release, but any transparency log entries
  already written to Rekor cannot be rolled back.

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

Only public `github.com` and `gitlab.com` releases are supported; GitHub
Enterprise, self-managed GitLab, and Gitea are not supported yet. On GitHub
Actions, the caller repository must match the release repository
(`release.github`), because the keyless certificate is bound to the caller
repository. Reusable workflows hosted in another repository work as long as the
caller repository matches the release repository.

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

## GitLab.com CI

On GitLab.com, configure `id_tokens` to mint `SIGSTORE_ID_TOKEN` for the
`sigstore` audience. Keep release upload authentication (`CI_JOB_TOKEN` or
`GITLAB_TOKEN`) separate from `SIGSTORE_ID_TOKEN`: `CI_JOB_TOKEN` only
authenticates GitLab API uploads and cannot sign Packslip manifests.

```yaml {filename=".gitlab-ci.yml"}
release:
  image:
    name: goreleaser/goreleaser:latest
    entrypoint: [""]
  rules:
    - if: $CI_COMMIT_TAG
  id_tokens:
    SIGSTORE_ID_TOKEN:
      aud: sigstore
  variables:
    GIT_DEPTH: 0
  script:
    - goreleaser release --clean
```

- `release.gitlab` must resolve to the full `<group>[/<subgroup>]/<project>`
  path (numeric project IDs are not supported for Packslip).
- The OIDC token must be issued by `https://gitlab.com` with a `project_path`
  matching the release repository and a non-empty `ci_config_ref_uri`.
- `packslip verify` supports verifying `gitlab.com` bundles against downloaded
  artifacts; `packslip install` by project name does not support `gitlab.com`
  in `packslip` v1.11.1.
- Planned release asset names must be valid GitLab direct release link paths:
  at most 127 bytes (128 bytes with the leading `/`), using only ASCII letters,
  digits, `.`, `_`, and `-`, starting with an ASCII letter, digit, `_`, or `-`,
  ending with an ASCII letter or digit, and containing no `..`.

## What is described

- Go executables (across supported platforms) and verified Linux ELF executables
  built by `node`, `rust`, `zig`, `bun` (excluding `-modern` targets), and
  `deno`, packaged in `tar`, `tar.gz` (`tgz`), `tar.xz` (`txz`), `tar.zst`
  (`tzst`), `zip`, `gz`, or `xz` archives, or uploaded as raw binaries
  (`formats: [binary]`). Format aliases (`tgz`, `txz`, `tzst`) keep their
  uploaded file names and download URLs while signing canonical Packslip format
  tokens (`tar.gz`, `tar.xz`, `tar.zst`). Formats outside this allowlist (such
  as `tar.bz2`, bare `zst`/`bz2`, or `7z`) fail validation if selected.
- Multi-executable container archives (`tar*` and `zip`) when every executable
  in the archive shares the same normalized target platform and variant, and
  installs to a unique command name. Non-executable extra files (such as
  `README.md` or safe unrelated symlinks) stay outside `bin`. Container `bin`
  entries record exact archive paths (preserving `wrap_in_directory` and
  `strip_binary_directory`), sorted deterministically by path.
- Bare outputs (`binary` -> `raw`, `gz`, and `xz`) containing a single Go
  executable. `bin.path` is the uploaded file name (with `.gz`/`.xz` stripped
  for compressed bare outputs) and `bin.name` tracks the build binary's base
  command name (with `.exe` stripped).
- Go target variants mapped from explicit Go build settings: baseline levels
  (`GOAMD64=v1`, `GO386=sse2`, `GOARM64=v8.0` without extra features,
  `GOMIPS`/`GOMIPS64=hardfloat`, `GOPPC64=power8`, `GORISCV64=rva20u64`,
  `GOARM=5` or `5,softfloat`, and `GOARM=6`/`7` with default/hardfloat ABI)
  omit `variant` so installers select them by default. Non-baseline levels
  (`GOAMD64` `v2`/`v3`/`v4`, `GO386=softfloat`, `GOARM=6,softfloat`/`7,softfloat`,
  `GOMIPS`/`GOMIPS64=softfloat`, `GOPPC64` `power9`/`power10`, `GORISCV64`
  `rva22u64`/`rva23u64`, and non-baseline `GOARM64` levels or `lse`/`crypto`
  features) emit an explicit opt-in `variant`.
- Verified macOS universal binaries built by `universal_binaries` from an exact
  baseline Go `darwin/amd64` (`v1`) and `darwin/arm64` (`v8.0`) pair (in either
  `replace: true` or `replace: false` mode), emitted with `os: "darwin"` and
  `arch`/`variant` omitted. Non-baseline, single-slice, specialized-subtype, or
  unproven universal binaries fail validation if selected.
- Only archives and binaries selected for the GitHub release (including
  `release.ids` filtering). Unsupported selected outputs fail preflight before
  requesting an OIDC token or creating the release; use `packslips[].ids` (or
  `release.ids`) to exclude unsupported sibling archives.
- Verified Linux ELF executable linkage:
  - Verified static Linux ELF executables omit `libc` and emit
    `requires.libs: []`.
  - Verified dynamically linked Linux ELF executables using a standard GNU
    (`glibc`) or `musl` dynamic loader emit `libc: "gnu"` or `libc: "musl"` and
    omit `requires`.
  - Distinct Linux runtimes for the same OS, architecture, variant, and format
    (for example, GNU, musl, and static builds) coexist in the same manifest;
    duplicate selectors for the same runtime fail validation.
  - Opaque Linux executables (such as non-ELF outputs, binaries already packed
    before GoReleaser runs, or binaries modified after `upx` runs) omit both
    `libc` and `requires` instead of guessing.
  - When GoReleaser's `upx` pipe packs a Linux executable, pre-UPX linkage
    evidence is carried to archiving via SHA-256 verification of the packed
    binary.
  - Archives mixing conflicting Linux runtimes (static vs dynamic, GNU vs musl,
    or opaque vs proven), executables with mismatched ELF architecture,
    unsupported dynamic loaders, ARM float-ABI mismatches, or target `libc`
    conflicts fail validation. Non-executable `archives[].files` entries do not
    affect Linux linkage inspection.
- The final bytes produced after signing, notarizing, and artifact refresh.
- Asset file names using ASCII letters, digits, `.`, `_`, and `-` without a
  leading or trailing `.` (to prevent GitHub from rewriting asset names after
  their download URLs are signed).
- The release version normalized to strict semver (for example, `v1.2` is signed
  as `1.2.0`), while the download URLs and source tag keep the original git tag.
- Source repository, commit, and tag metadata from the git checkout.

## Output, discovery, and skips

- Each bundle is written to `dist` and uploaded to the GitHub release as
  `packslip.sigstore.json` (for the repository root project) or
  `packslip.<subpath>.sigstore.json` (for monorepo subpaths, with `/` replaced
  by `-`).
- Generated bundles are written to `dist` and uploaded directly to the GitHub
  release. They are not added to `artifacts.json` or registry-based publisher
  inputs, and they do not affect checksums or checksum signatures.
- If you configure custom `publishers.extra_files` with a broad filesystem glob
  matching `dist`, that glob can independently match
  `dist/packslip*.sigstore.json`; use specific globs there if you do not want to
  upload the bundles elsewhere.
- Packslip manifest creation is skipped when `--skip=packslip`,
  `--skip=publish`, `--snapshot`, `release.disable`, or `release.skip_upload` is
  set, or when no eligible archives or binaries are uploaded. `--skip=sign` does
  not skip Packslip.
