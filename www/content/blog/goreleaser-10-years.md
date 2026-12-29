---
title: 10 years of GoReleaser
description: "GoReleaser turns 10. Thank you to the contributors, sponsors, and GoReleaser Pro customers who made it possible."
date: 2026-12-29
slug: goreleaser-10-years
tags: [announcements]
authors: [caarlos0]
---

GoReleaser [v0.0.1][first-rel] came out 10 years ago today.
Thank you to everyone who contributed to it, supported it, paid for it, or
shipped something with it.

<!--more-->

## How it started

The [first commit][first-commit] is from December 21, 2016, and its message is
"config wip".
Eight days later, GoReleaser released itself for the first time. These were the
complete release notes:

```text
6880f3b fixed tag and shit

Automated with @goreleaser
```

Our changelogs got a bit better since then.

On our [8th anniversary][v2.5], I wrote that I had no idea it would last this
long. Two years later, that is still true!

## Some milestones

- **December 2016**: [v0.0.1][first-rel], the first release.
- **January 2018**: we created [nFPM][nfpm], which builds our Linux packages.
- **May 2021**: the first release of [GoReleaser Pro][pro].
- **November 2021**: [v1.0.0][v1], after almost five years and 467 releases.
- **June 2024**: [v2][v2], with a cleaner configuration file.
- **December 2024**: [Rust and Zig][v2.5] support, our first languages other
  than Go. [Bun and Deno][v2.6], [Python][v2.9], and [Node.js][node] came later.
- **February 2026**: we wrote about our work in the
  [GitHub Secure Open Source Fund][ghosf].

Today, GoReleaser has more than 600 releases, ~16.2k stars, and
[~50k open source repositories][users] using it.

## Thank you, contributors

The first pull requests from other people arrived one day after v0.0.1.
[@jspc][jspc] taught GoReleaser to [recognize "licence"][pr-9], the British
spelling, and [@bkeroackdsc][bkeroackdsc] fixed
[the grammar in our README][pr-12].

More than 500 people have contributed since then.
You wrote features, fixed bugs, improved the documentation, and added support
for more tools and platforms.
Many others reported issues, tested fixes, reviewed changes, and answered
questions. That work doesn't always show up in the commit history, and I'm
thankful for it too.

Thank you as well to [Carine Becker][carine], who made all the
[artwork][artwork] GoReleaser uses, and to the maintainers of the open source
projects we build upon.

## Thank you, sponsors

Thank you to every person and company who has supported GoReleaser over the
years, through [GitHub Sponsors][gh-sponsors] or [OpenCollective][oc].

This includes those who no longer sponsor us, and those who gave once.
Every contribution helped, no matter the size or how long it lasted.

You can see our current sponsors [here](/sponsors/).

## Thank you, Pro customers

[GoReleaser Pro][pro] has been around for more than five of these 10 years.
Thank you to every customer, past and present.

Your bug reports and feature requests make GoReleaser better.

## What's next?

More releases, of course!

If you have an idea, a question, or a story about how you use GoReleaser, share
it on [GitHub Discussions][discussions]. I'd love to read it.

Thank you all for being a part of it!

## Helping out

You can help by reporting issues, contributing features, documentation
improvements, and bug fixes.
You can also sponsor the project, or get a GoReleaser Pro license.

{{< g_button href="https://goreleaser.com/pro" label="Get the Pro license" icon="pro" primary="true" >}}
{{< g_button href="https://goreleaser.com/sponsors" label="Sponsor the project" icon="sponsor" primary="false" >}}

[first-commit]: https://github.com/goreleaser/goreleaser/commit/8b63e6555be45234c4c2a69576ca2ddab705302c
[first-rel]: https://github.com/goreleaser/goreleaser/releases/tag/v0.0.1
[nfpm]: https://github.com/goreleaser/nfpm
[v1]: /blog/goreleaser-v1/
[v2]: /blog/goreleaser-v2/
[v2.5]: /blog/goreleaser-v2.5/
[v2.6]: /blog/goreleaser-v2.6/
[v2.9]: /blog/goreleaser-v2.9/
[node]: /customization/builds/builders/node/
[ghosf]: /blog/github-secure-fund/
[users]: /resources/users/
[pr-9]: https://github.com/goreleaser/goreleaser/pull/9
[pr-12]: https://github.com/goreleaser/goreleaser/pull/12
[jspc]: https://github.com/jspc
[bkeroackdsc]: https://github.com/bkeroackdsc
[carine]: https://github.com/carinebecker
[artwork]: https://github.com/goreleaser/artwork
[gh-sponsors]: https://github.com/sponsors/caarlos0
[oc]: https://opencollective.com/goreleaser
[pro]: /pro/
[discussions]: https://github.com/goreleaser/goreleaser/discussions
