---
title: "Setting a custom git tag"
description: "Override the current and previous Git tags in GoReleaser using GORELEASER_CURRENT_TAG and GORELEASER_PREVIOUS_TAG."
weight: 120
---

You can override the current and previous tags by setting some environment
variables. This can be useful in cases where one git commit is referenced by
multiple git tags, for example.

Example usage:

```sh
export GORELEASER_CURRENT_TAG=v1.2.3
export GORELEASER_PREVIOUS_TAG=v1.1.0
goreleaser release
```
