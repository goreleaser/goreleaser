---
title: Security Policy
description: "GoReleaser security policy covering supported versions, vulnerability reporting, response timeline, and scope."
weight: 900
---

## Security expectations

You can verify GoReleaser release artifacts against
[signed checksums](https://goreleaser.com/getting-started/install/oss/#verifying-the-artifacts).

GoReleaser runs with your permissions and does not isolate build hooks or
scripts. Use trusted configuration only, and give release credentials only the
permissions they need.

See the
[assurance case](https://github.com/goreleaser/goreleaser/blob/main/THREAT_MODEL.md#assurance-case)
for the threats and mitigations behind these expectations.

## Supported Versions

Only the last stable version at any given point.

## Response Timeline

We aim to acknowledge vulnerability reports within 3 business days.
Resolution or assessment is typically provided within 7 business days from the
reporting date.

## Scope

We address vulnerabilities that could compromise the confidentiality, integrity,
or availability of GoReleaser or its users.

## Credit

We are happy to publicly acknowledge reporters in release notes, unless
anonymity is requested.

## Reporting a Vulnerability

Vulnerabilities can be disclosed in private using
[GitHub advisories](https://github.com/goreleaser/goreleaser/security/advisories/new).

For issues specific to GoReleaser Pro, please refer to
[this instead](https://github.com/goreleaser/goreleaser-pro/security/policy).
