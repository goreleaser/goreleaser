---
title: "LinkedIn"
description: "Announce new GoReleaser releases on LinkedIn using an access token and message template."
weight: 40
---

For it to work, you'll need to set the following environment variable on your
pipeline:

- `LINKEDIN_ACCESS_TOKEN`

> [!WARNING]
> We currently don't support posting in groups.

Then, you can add something like the following to your `.goreleaser.yaml` config:

```yaml {filename=".goreleaser.yaml"}
announce:
  linkedin:
    # Whether its enabled or not.
    #
    # Templates: allowed. {{< g_inline_version "v2.6" >}}
    enabled: true

    # Message to use while publishing.
    #
    # Default: '{{ .ProjectName }} {{ .Tag }} is out! Check it out at {{ .ReleaseURL }}'.
    message_template: "Awesome project {{.Tag}} is out!"
```

{{< g_templates >}}
