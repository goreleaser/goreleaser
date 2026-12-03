---
title: "Reddit"
description: "Post GoReleaser release announcements to a subreddit using Reddit app credentials."
weight: 80
---

For it to work, you'll need to [create a new Reddit app](https://www.reddit.com/prefs/apps), and set the following
environment variables on your pipeline:

- `REDDIT_SECRET`
- `REDDIT_PASSWORD`

Then, you can add something like the following to your `.goreleaser.yaml` config:

```yaml {filename=".goreleaser.yaml"}
announce:
  reddit:
    # Whether its enabled or not.
    #
    # Templates: allowed. {{< g_inline_version "v2.6" >}}
    enabled: true

    # Application ID for Reddit Application
    application_id: ""

    # Username for your Reddit account
    username: ""

    # Subreddit to post the release to.
    sub: ""

    # URL template to use while publishing.
    #
    # Default: '{{ .ReleaseURL }}'.
    # Templates: allowed.
    url_template: 'https://github.com/goreleaser/goreleaser/releases/tag/{{ .Tag }}'

    # Title template to use while publishing.
    #
    # Default: '{{ .ProjectName }} {{ .Tag }} is out!'.
    # Templates: allowed.
    title_template: 'GoReleaser {{ .Tag }} was just released!'
```

{{< g_templates >}}
