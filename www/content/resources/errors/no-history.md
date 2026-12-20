---
title: "Changelog has only the latest commit"
description: "Fix single-commit changelogs in GoReleaser caused by shallow Git clones in CI pipelines."
weight: 90
---

If your changelog has only a single commit, it's likely GoReleaser ran against
a shallow clone, so the history isn't really there — you need a clone with
the full depth for it to work.

To fix it, please refer to the [CI section](/customization/ci/) of our docs.
