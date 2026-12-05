---
title: "GoReleaser Pro"
description: "GoReleaser Pro adds native macOS and Windows installers, signing and notarization, monorepo releases, nightlies, verification, and air-gapped licenses."
breadcrumbs: false
weight: 400
sidebar:
  hide: true
---

GoReleaser Pro is for teams that ship macOS and Windows installers, sign and
notarize natively, release from a monorepo, publish nightlies, or build in
air-gapped environments. It is a paid, closed-source distribution of GoReleaser
with these additional features:

- [Verify what you published](/customization/verify/). After upload, GoReleaser
  re-downloads your release assets and runs your own checks, right before
  announcing. It catches broken uploads and bad signatures after the release
  "succeeded";
- [Export OpenTelemetry traces](/customization/telemetry/) of your releases to your own collector (Enterprise plan);
- Run in air-gapped environments with [offline licenses](#offline-licenses)
  (Business and Enterprise plans);
- Create [macOS installers (`.pkg`)](/customization/package/pkg/);
- Create [Windows installers (`.exe`) with NSIS](/customization/package/nsis/);
- [SemVer and smart SemVer tag sorting](/customization/general/git/#smart-semver-sorting),
  and tag exclusion patterns and prefixes;
- Publish to [NPM registries](/customization/publish/npm/);
- [Native sign and notarize](/customization/sign/notarize/#native)
  macOS App Bundles, Disk Images, and Installers;
- Use [AI](/customization/publish/changelog/#enhance-with-ai) to improve/format
  your release notes;
- Further filter artifacts with `if` statements;
- Create [macOS App Bundles (`.app`)](/customization/package/app_bundles/);
- Easily create `alpine`, `apt`, and `yum` repositories with the
  [CloudSmith integration](/customization/publish/cloudsmith/);
- Have [global defaults for homepage, description, etc](/customization/general/metadata/);
- Run [hooks before publishing](/customization/publish/beforepublish/) artifacts;
- Cross publish (e.g. releases to GitLab, pushes Homebrew Tap to GitHub);
- Publish [versioned Homebrew Casks](/customization/publish/homebrew_casks/#versioned-casks)
  and [Formulas](/customization/publish/homebrew_formulas/#versioned-formulas);
- Keep [DockerHub image descriptions up to date](/customization/publish/dockerhub/);
- Create [macOS disk images (`.dmg`)](/customization/package/dmg/);
- Create [Windows installers (`.msi`)](/customization/package/msi/) with msitools or WiX;
- Use `goreleaser release --single-target` to build the whole pipeline for a
  single architecture locally;
- Check boxes in GitHub pull request templates;
- [Template entire files](/customization/general/templatefiles/) and add them to the
  release. You can also template files that will be included in archives,
  packages, Docker images, etc...;
- Use the [`.Artifacts`](/customization/general/templates/#artifacts) template
  variable to build more powerful customizations;
- Use extra [template fields](/customization/general/templates/#common-fields-pro)
  and [functions](/customization/general/templates/#functions-pro);
- Upload to multiple [Artifactory](/customization/publish/artifactory/) and
  [HTTP server](/customization/publish/upload/) instances;
- [Split and merge builds](/customization/general/partial/) to speed up your release
  by splitting work, use CGO, or run platform-specific code;
- More [changelog options](/customization/publish/changelog/): Filter commits by path,
  use subgroups and group dividers, and set a custom title;
- Load release notes [headers and footers](/customization/publish/scm/) from files or URLs;
- Have custom [before and after hooks for archives](/customization/package/archives/);
- Prepare a release with
  `goreleaser release --prepare`,
  publish and announce it later with
  `goreleaser publish` and
  `goreleaser announce`, or with
  `goreleaser continue`;
- Preview and test your next release's change log with
  `goreleaser changelog`;
- Continuously release [nightly builds](/customization/publish/nightlies/);
- Import pre-built binaries with the
  [`prebuilt` builder](/customization/builds/builders/prebuilt/);
- Rootless build [Docker images](/customization/package/docker/#using-podman)
  and
  [manifests](/customization/package/docker_manifest/#using-podman) with
  [Podman](https://podman.io);
- Easily create `apt`, `yum`, and alpine repositories with the
  [gemfury.io integration](/customization/publish/gemfury/);
- Reuse configuration files with the
  [include keyword](/customization/general/includes/);
- Run commands after the release with
  [global after hooks](/customization/general/hooks/);
- Use GoReleaser within your [monorepo](/customization/monorepo/);
- Create
  [custom template variables](/customization/general/templates/#custom-variables)
  (goes well with [includes](/customization/general/includes/)).

## Pricing

{{< tabs >}}

{{< tab "Yearly" >}}

{{< cards cols="2" >}}
{{< card link="https://gumroad.com/l/CadfZ?option=5Ut2O2lkGo6A2yu9q9HXyg%3D%3D&recurrence=yearly&wanted=true" title="Personal — $165/yr" subtitle="For your personal projects." icon="user" >}}
{{< card link="https://gumroad.com/l/CadfZ?option=e1n1yQCH968rENm8w0FBgQ%3D%3D&recurrence=yearly&wanted=true" title="Startup — $247/yr" subtitle="For small companies (up to 20 people) and up to 5 repositories." icon="user-group" >}}
{{< card link="https://gumroad.com/l/CadfZ?option=0XPP8t1FY9Y--XPBkS6PlQ%3D%3D&recurrence=yearly&wanted=true" title="Business — $948/yr" subtitle="For big companies (up to 100 people) and up to 20 repositories. Can create and use air-gapped licenses." icon="briefcase" tag="most popular" tagColor="green" >}}
{{< card link="https://gumroad.com/l/CadfZ?option=RKh9SHYqKo8Nx_MWpIWj0g%3D%3D&recurrence=yearly&wanted=true" title="Enterprise — $3,300/yr" subtitle="For bigger companies. Unlimited users and repositories. Can create and use air-gapped licenses." icon="office-building" >}}
{{< /cards >}}

{{< /tab >}}

{{< tab "Monthly" >}}

{{< cards cols="2" >}}
{{< card link="https://gumroad.com/l/CadfZ?option=5Ut2O2lkGo6A2yu9q9HXyg%3D%3D&recurrence=monthly&wanted=true" title="Personal — $15/mo" subtitle="For your personal projects." icon="user" >}}
{{< card link="https://gumroad.com/l/CadfZ?option=e1n1yQCH968rENm8w0FBgQ%3D%3D&recurrence=monthly&wanted=true" title="Startup — $22/mo" subtitle="For small companies (up to 20 people) and up to 5 repositories." icon="user-group" >}}
{{< card link="https://gumroad.com/l/CadfZ?option=0XPP8t1FY9Y--XPBkS6PlQ%3D%3D&recurrence=monthly&wanted=true" title="Business — $86/mo" subtitle="For big companies (up to 100 people) and up to 20 repositories. Can create and use air-gapped licenses." icon="briefcase" tag="most popular" tagColor="green" >}}
{{< card link="https://gumroad.com/l/CadfZ?option=RKh9SHYqKo8Nx_MWpIWj0g%3D%3D&recurrence=monthly&wanted=true" title="Enterprise — $300/mo" subtitle="For bigger companies. Unlimited users and repositories. Can create and use air-gapped licenses." icon="office-building" >}}
{{< /cards >}}

{{< /tab >}}

{{< /tabs >}}

> [!TIP]
> Save up to **8%** with yearly billing.
> All prices are in USD.

## Using GoReleaser Pro

Once you [buy a subscription](https://gum.co/goreleaser), you'll get a license
key.

GoReleaser Pro is a separate binary, so install it first — see the
[install options](/getting-started/install).
Then pass your license key with the `--key` flag or the `GORELEASER_KEY`
environment variable.

If you cancel your subscription, your license key keeps working until the end
of the period you already paid for, and is rejected after that.

If you use the GitHub Action, set the `distribution` option to `goreleaser-pro`.
Check the [GitHub Actions documentation](/customization/ci/actions/) for more
details.

The [getting started notes](/post-checkout/) walk through the whole setup.

### Offline licenses

{{< g_version "v2.14" >}}

If you run GoReleaser in an environment without internet access (air-gapped),
you can export an offline license and use it instead of the regular key.

Offline licenses are verified locally — no network calls are made
during verification.

**Exporting an offline license:**

```bash
goreleaser license-export --key "your-license-key" -o goreleaser.key
```

This contacts the GoReleaser signing server, verifies your subscription, and
writes a signed license blob to the given file.
You can also export to `STDOUT` with `-o -`.

**Using an offline license:**

Set `GORELEASER_KEY` to the contents of the exported file:

```bash
export GORELEASER_KEY="$(cat goreleaser.key)"
goreleaser release
```

GoReleaser will automatically detect the offline license and verify it locally.

> [!WARNING]
> Offline licenses expire based on your billing cycle (at most 90 days).
> You will need to re-export before expiry.

> [!NOTE]
> Offline licenses are available on the **Business** and **Enterprise** plans.

### Fallback keys

{{< g_version "v2.17" >}}

The `--key` flag can be set multiple times to provide fallbacks. GoReleaser
tries each key in order and uses the first one that validates.

This is useful, for example, to provide an offline license key and fall back to
the regular online key if the first one fails:

```bash
goreleaser release --key goreleaser.key --key "your-license-key"
```

If no `--key` flag is provided, GoReleaser falls back to the `GORELEASER_KEY`
environment variable.

## Road map

We don't have a properly organized public road map, but we are always open to
suggestions!

Once you subscribe, feel free to
[email me](mailto:carlos@becker.software?subject=GoReleaser%20Feature%20Suggestion)
with your suggestions and ideas.

## Sponsors & discounts

- Prices may increase as we keep adding more pro-only features, so lock in your
  rate now;
- If you sponsor either the project or any of its developers, you [can ask for a
  discount](mailto:carlos@becker.software?subject=GoReleaser%20Coupon%20Request)!

## Enterprise support

We can also provide enterprise support contracts, with proper SLAs and help
designing and updating your release pipelines.
If this sounds interesting to you, feel free to
[contact us](mailto:carlos@becker.software?subject=GoReleaser%20Enterprise%20Support).

## EULA

Please, make sure you read and agree with our [EULA](/resources/eula/).

---

**✨✨ Thanks for your support! ✨✨**
