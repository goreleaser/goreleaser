---
title: "Snapshots"
description: "Configure snapshot version templates for local unvalidated test builds using --snapshot in GoReleaser."
weight: 30
---

Sometimes we want to generate a full build of our project,
but neither want to validate anything nor upload it to anywhere.

GoReleaser supports this with the `--snapshot` flag and with the `snapshot`
customization section:

```yaml {filename=".goreleaser.yaml"}
snapshot:
  # Allows you to change the name of the generated snapshot
  #
  # Note that some pipes require this to be semantic version compliant (nfpm,
  # for example).
  #
  # Default: `{{ .Version }}-SNAPSHOT-{{.ShortCommit}}`.
  # Templates: allowed.
  version_template: "{{ incpatch .Version }}-devel"
```

> [!WARNING]
> Do not use the `{{.Tag}}` field in the `version_template`, as the version
> should not have the leading `v`.

The version must have only letters, digits, `.`, `_`, `+`, and `-`, because it
is embedded in generated files, such as Homebrew formulas, PKGBUILDs, and RPM
spec files.

## How it works

When you run GoReleaser with `--snapshot`, it will set the `Version` template
variable to the evaluation of `snapshot.version_template`. This means that if
you use `{{ .Version }}` on your name templates, you'll get the snapshot
version.

You can also check if it's a snapshot build inside a template with:

```
{{ if .IsSnapshot }}something{{ else }}something else{{ end }}
```

{{< g_templates >}}

Note that the idea behind GoReleaser's snapshots is for local builds or to
validate your build on the CI pipeline. Artifacts won't be uploaded and will
only be generated into the `dist` directory.

> [!NOTE]
> **Maybe you are looking for something else?**
>
>
> - If just want to build the binaries, and no packages at all, check the `goreleaser build` command;
> - If you actually want to create nightly builds, check out the [nightly documentation](/customization/publish/nightlies/).
