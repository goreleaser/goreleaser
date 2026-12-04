# AGENTS.md

Keep changes focused on one concern. Rely on existing types, tests, `Taskfile.yml`, and `.golangci.yaml` for build, lint, and schema rules.

## Rules Not Enforced by Tooling

- **Pipe errors**: Do not prefix error messages with the pipe name inside individual pipes. Meta-pipes (`defaults`, `publish`, `announce`) wrap errors with `fmt.Errorf("%s: %w", pipe.String(), err)`.
- **Backward compatibility**: Preserve existing `.goreleaser.yaml` behavior by default. Deprecate config fields with `internal/deprecate` instead of removing them.
- **OSS boundary**: Keep Pro-only implementation out of this repository. In `www/content/`, mark Pro-only docs with `{{< g_inline_pro >}}` or `{{< g_featpro >}}`.
- **Docs version badges**: Mark new unreleased features with `{{< g_version "vX.Y-unreleased" >}}` or `{{< g_inline_version "vX.Y-unreleased" >}}` using the next minor version (e.g. `svu minor`) without the patch portion.
- **Generated files**: Do not hand-edit `www/static/schema.json` (`task schema:generate`), `www/content/resources/{contributing,users,eula,security}.md` (`task docs:generate`), `internal/pipe/nix/licenses.go` (`task nix:licenses:generate`), or `internal/nodedist/releases.json` (`task nodedist:releases:generate`).
- **Commits and PRs**: Use Conventional Commits and disclose AI assistance per `CONTRIBUTING.md`.

## Validation

- Go changes: `go test` on affected packages and `task lint`.
- Docs changes: `go test -C www ./...` and `task docs:build`.
