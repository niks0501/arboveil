# Arboveil documentation

This is a static Astro project, separate from the Go executable, npm launcher and packaging jobs. It reads Git objects locally and serves no visitor-side commands. Use a full checkout with tags, Git, Node 24.16 or newer and npm. Run from `site/`:

```sh
npm ci
npm test
npm run build
npm run preview -- --host 127.0.0.1
```

Open `/arboveil/review/` at the printed origin for all twelve review sections, `/arboveil/` for the lab or `/arboveil/docs/` for the guide. Preview the generated files over HTTP, not `file:`. The draft includes a private review index and noindex tags. Do not publish it. The test for branch ancestry creates commits in a disposable repository and needs a Git identity.

## Verification

Run `npx playwright install chromium --only-shell` once, then `npm run journeys` after building. The runner starts and closes its own loopback server. Set `AUDIT=1` for axe checks and `SHOTS` to an existing directory outside the repository for desktop and mobile images. Review focus, layout, copy, filters, diagrams and contrast manually, including the light and dark versions. A failed check is not a releasable artifact.

- [CLI and TOML](catalog/README.md): compare actual dispatch, flags, defaults, aliases and tag deltas. Review new parser shapes, effects, error paths and guide links manually.
- [Examples](examples/sample.mjs): use the pinned fixture in a fresh disposable setup for each branch and request. Capture full HTTP and CLI responses separately. Replace machine-specific roots, check for secrets and review output before committing. Run `node examples/check.mjs` for JSON Schema Draft 2020-12 coverage and `go test -count=1 -run '^TestSchemasCompileAndValidateAllOutputs$' ./internal/cli` at the repository root with the matching Go toolchain. The browser reads saved results, never localhost services or a mail endpoint.
- [Limits](limits/README.md): review every feature against the tagged files, including previous warnings and the first verified fix. Audit channel availability separately. Never infer publication from a manifest stored in this repository.
- [History](history/README.md): reconcile full ancestry, PRs, the file delta and published notes in both directions. The report is `.generated/coverage.json`, outside the site. Keep it alongside the build. Review the actual wording and net effect before promotion.

## Every change needs a note

Add one `pending/<id>.json` per independent change, using the examples in [pending](pending/). Include an example, related guide (empty string for quickstart), user impact or explicit lack of runtime change, relative paths and a limits review. End a directory selector with `/`. Link guide changes under `site/src/`, or give a reviewed `review.guideExemption` explaining why no guide edit is appropriate. That exemption **never** removes an entry, even for tests, CI, maintenance, direct changes, reverts or backports. Use separate IDs for distinct effects in one file. Do not include secrets or embargoed details.

After committing, run `npm run notes -- <full-base-sha> [full-head-sha]` on each proposed change. It checks newly added notes against the committed merge-base diff and prints path mappings. Use the actual base and head, not an automatically generated test merge. On a direct push check each change, not only the net result of a batch. A path match alone cannot prove semantic coverage. Review the affected contracts, examples, release impact and limitations, then map the entries to actual integrated commits and PRs in the release inventory. Pending files never appear as published notes. Include earlier changes that predate this convention: the packaging correction after v0.2.0 belongs in a later range, not in that tag.

## Build a reviewed release tree

```sh
npm run release -- v0.2.0 9c894b46eb8d187d9d26d568944e844ed80d5bf1
```

The example uses the reviewed offline inventory. For promotion, append a temporary GitHub evidence JSON path in the format in [history](history/README.md#github-cross-check). Check the published assets and `SHA256SUMS` against the GitHub release, including digests, separately. Never run executable content from an archive. The tag and peeled commit must match a pin. The newest eligible published stable version selects the default, not the requested rerun. Prereleases have their own label; drafts never enter the inventory. Replace the whole site with `dist/`, mounted at `/arboveil/`, only after all checks pass. Retain the last verified output for recovery. This command does not upload, grant permissions or trigger a release.

Full guides start with the reviewed v0.2.0 baseline because that tag predates this project. The earlier release has its own history, source, limitations and contract comparison. The current renderer deliberately rejects a new stable release without a matching reviewed edition. For another edition, preserve the old guide data, examples, checksums, warnings, links and version-scoped index. Add the new snapshot from its immutable tag, update the catalog and schema comparison, recheck every warning and public feed, and render both editions. Never repoint an old edition to current content. Document corrections with the affected edition, reason and supporting source. Retry the documentation build only; never retag, republish binaries or depend on npm success.
