---
title: "Project Name"
description: "Set project_name in .goreleaser.yaml to customize archive, Homebrew formula, and package names."
weight: 10
---

The project name is used in the name of the Homebrew formula, archives, and
more. If none is given, it will be inferred from the name of the GitHub,
GitLab, or Gitea release.

```yaml {filename=".goreleaser.yaml"}
project_name: myproject
```
