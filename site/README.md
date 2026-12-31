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

## Direct installer review

`build.mjs` adds `guides[version].installers` to `.generated/data.json`. For each stable guide, `shell` and `powershell` supply `url`, `hash` (SHA-256), `install`, `update` and `uninstall`. Current and latest stable install pages display only Scoop, Homebrew and npm (and omit manual archives). Older pinned editions keep the direct script commands and archive selector as historical records. Hosted scripts in `dist/install/<tag>/` continue to be generated and byte-verified so existing links stay working. Review and lock the published `SHA256SUMS` digest in `automation/review.json` before generating a new stable installer. Missing or changed checksums stop generation. The build checks the final script bytes in `dist/install/<tag>/`.

Review both templates and the bootstrap commands together. Users need a trusted, private, writable local directory, not a shared path. `ARBOVEIL_INSTALL_DIR` overrides the default with a physical absolute directory for all three operations. The shell path requires curl, tar with gzip, sha256sum or shasum and standard Unix utilities. PowerShell needs script execution permission and .NET ZIP support. Never relax execution policy or platform protections. A checksum is not a signature. The receipt protects against accidental replacement, not a malicious writer in the same account. If interrupted, inspect `.arboveil-install.lock` for a previous executable and receipt before recovery; never blindly delete a running transaction.

Run `node installers/native.mjs` on a matching host. The isolated probe caches actual release archives, substitutes staged Pages responses, and exercises clean install, upgrade, repeat, rollback, mismatches, downgrade refusal, removal and an unmanaged collision. The probe upgrades from the previous stable release to the current one. Verify actual downloads and copied commands separately after deployment.

## Dependency advisories

Reviewed on 2026-12-25 and re-reviewed on 2026-12-31 after updating Astro to 7.5.5, marked to 18.4.5 and Ajv to 8.21.0: `npm audit` reports the same 11 packages (8 high, 3 moderate), none reachable by a site visitor or by outside input. These packages run only while the site is built and checked, on files from this repository and pages built from them. The published site is static files.

| Advisory | Severity | Why it is not reachable |
| --- | --- | --- |
| parse5 [GHSA-wp8c-jm64-5g84](https://github.com/advisories/GHSA-wp8c-jm64-5g84) | High | It needs unpaired low surrogates in the input. Every page Cheerio parses is read as UTF-8, which turns those into U+FFFD. |
| domutils [GHSA-67qx-9g9r-35qr](https://github.com/advisories/GHSA-67qx-9g9r-35qr) | High | It needs `getFeed()`, which neither the site scripts nor Cheerio call. |
| domutils [GHSA-42h4-gpjh-8xhf](https://github.com/advisories/GHSA-42h4-gpjh-8xhf) | High | It slows selection on very large or deeply nested documents. Only this project's own pages and reviewed diagrams are selected from, so the worst case is a slow build. |
| domutils and css-what, the rest | Moderate | They need hostile deeply nested documents or selectors. Selectors are written in the site scripts or in the build tools. |

The other packages listed by `npm audit` are flagged only for depending on these three. No release in the declared version ranges fixes them: the fixes are new major versions of parse5, domutils and css-what, which Cheerio 1.2.0 and SVGO 4.1.0 do not accept. Do not run `npm audit fix --force`, which downgrades Astro and Cheerio.

Review this again when Cheerio or Astro is updated, when `npm audit` reports something not listed here, or before the build parses anything from outside this repository, such as a fetched page or feed.

## Every change needs a note

Add one `pending/<id>.json` per independent change, using the examples in [pending](pending/). State user impact (or that runtime behavior is unchanged), use separate IDs for distinct effects in one file, and do not include secrets or embargoed details.

From the repository root, `node scripts/check.mjs` checks notes and reviewed content offline. It compares the whole branch plus working changes against the merge base with `origin/main` (or local `main`), and checks a distinct staged proposal separately. Set `ARBOVEIL_CHECK_BASE` to the full base commit SHA for a different target. The check uses temporary Git objects, not a generated approval or an update to the index. Post-edit hooks do not require notes.

After committing, run `npm run notes -- <full-base-sha> [full-head-sha]` on each proposed change. Use the actual base and head, not an automatically generated test merge. On a direct push check each change, not only the net result of a batch. A path match alone cannot prove semantic coverage. Review the affected contracts, examples, release impact and limitations, then map the entries to actual integrated commits and PRs in the release inventory. Pending files never appear as published notes. Include earlier changes that predate this convention: the packaging correction after v0.2.0 belongs in a later range, not in that tag.

## Build and preview

Existing CI still builds and tests Go (including the CLI schema test); do not skip those checks. Download the documentation preview from Actions, serve `dist/` mounted at `/arboveil/` and inspect `/arboveil/review/` along with `.generated/pending.json` and `.generated/coverage.json`. Anyone with artifact access can read these, so keep confidential material out. This workflow cannot deploy. Neither a successful preview nor a matching filename proves completeness: compare the prose against every actual diff, contract, impact and limitation.

For a local, offline baseline production build:

```sh
npm run release -- v0.2.0 9c894b46eb8d187d9d26d568944e844ed80d5bf1
```

This is not promotion evidence. To verify live metadata locally, set `GITHUB_REPOSITORY=niks0501/arboveil` and `GITHUB_SHA` to the full local HEAD. Run `node automation/github.mjs draft <temporary-json-path>` and append that path to `npm run build --` or the release command. It uses public reads, not a publishing token. Delete the temporary JSON afterward. The production workflow always collects live evidence. The Pages artifact contains only the complete verified `dist/`, not those inputs, pending notes, draft index or coverage report.

## Prepare a release

1. Follow the [history review](history/README.md), including the [backfill](automation/backfill.json) for changes after v0.2.0 but before pending notes. Preserve independent entries even in the same file, and group related commits under a single ID. Check actual release ancestry, including side branches, merges, direct commits, reverts and backports. A stable release covers the changes since the prior eligible stable, not just the latest candidate. Every commit and changed path must map in both directions. Linked PRs and the exact comparison in the published body must agree with the independently collected merged PRs. Correct unexpected generated notes before promotion.
2. Before tagging, include `site/editions/<tag>.json` as data in the product commit. Use the matching `guides` record in `.generated/data.json` as a shape reference, not a relabeled snapshot. Supply `release` (tag, commit, fixture), `sample`, `lab`, `examples`, `provenance`, `hostChecks`, `commands`, `globalFlags`, `settings`, `errorSchema`, `delta`, `comparison`, and the edition's own `limits`, `reviews`, `fixes` and `notes`. The last object has `summary`, `upgrade` and `entries` as in the history files; dates come from GitHub. Copy the reviewed pending fields exactly, including work on the edition itself. Use `$RELEASE_COMMIT` in place of a self-referential SHA. Include a reason in `retired` keyed by each previous warning not carried forward. Review every feature anew; never invent a fix, future date or host result. The five reviewed fields of an entry stay exact; an added `note` corrects or dates a frozen example. Pin actual captures and test the CLI, catalog and JSON changes. Git provides raw schemas; verified GitHub assets supply downloads. Do not import code or HTML from the tag.
3. Once the target commit is known, review a separate change on main to `automation/review.json` **before publishing that commit**. Merge the review on main before pushing the tag, including for a prerelease. Its new release key is the tag. Supply `sha`, `previous`, `commits` in the [inventory format](history/sources.json), independent `feature`, `flag` and `fix` key arrays (use `fix: []` when no first fixes shipped) and `renderer` (`git rev-parse <commit>:site/src`). List exact expected generated change lines in `generatedNotes`, excluding the heading, blank lines and comparison. For already published releases use SHA-256 of the exact API body in `body` and the digest of `SHA256SUMS` in `sums`. Leave `publishedAt` absent until published. Record the actual publication timestamp and digests for permanent offline verification; include the matching `sums` text in the edition's reviewed data for offline builds. Run `node automation/candidate.mjs <tag>` locally against the reviewed lock before pushing the tag; Release runs the same validator in both review and publish jobs. The manifest change belongs to the following range, not to the tag. Unpublished records never select the online default. If the edition needs new parser shapes or guide templates, review the trusted renderer and its tree pin on main before promotion. Preserve historical behavior and URLs.
4. On a tag push or manual run, Release checks the tag against the reviewed commit on main before building any archives and again before publication. If this check stops the run, verify the tag still points to the intended commit. If the review is missing or stale, correct it through review on main and run Release again for the same tag. Do not approve a moved tag just to restart the workflow. After GitHub publication, both paths request `docs-pages.yml` on main. A dispatch receipt is not a deployment result: follow the Actions summary link. The npm job runs independently. The release job marks hyphenated candidate tags as prereleases on GitHub; inconsistent labels fail closed. New publications missing their reviewed inputs stop the build. Never generate missing prose from titles. Review the coverage report and reconcile discrepancies; retry **documentation only**.

## Review artwork by edition

In each full guide's release lock include an `artwork` map using the nine repository-relative paths in the v0.2.0 example. Inspect the actual logo and both themes of each diagram. After review, record each exact SHA-256 on main (for example, `git show <commit>:docs/diagrams/architecture-dark.svg | sha256sum` in Bash). Do not copy digests from a proposed edition. A missing, unexpected or changed file in the map blocks previews and publication until reviewed. Each version path uses its own files, including enlarged diagrams. Root assets follow the highest stable guide. The history-only release needs no artwork map.

## Bootstrap, corrections and recovery

Pages must use GitHub Actions with `github-pages` restricted to main before launch. No package credentials or hosting token are needed. In Actions → Publish documentation → Run workflow, choose **main** and supply a published tag and its full peeled commit (`git rev-parse 'refs/tags/v0.2.0^{commit}'` for the baseline). The two arguments above also bootstrap the original edition. Never run Release for a documentation retry. Each request rebuilds the entire tree. The highest eligible stable release owns the root; prereleases and historical links stay labeled. A workflow-wide lock serializes promotions. GitHub may replace a pending request. After any environment wait the deploy job checks main, tags, publication metadata, asset identities and merged PRs again. If stale, start a new run from current main.

For errata, submit the correction and a pending note. In `automation/review.json` record the version, site-relative path, corrected Git blob ID (`git hash-object <path>`), reason and evidence under `errata`. For a later edition correct its JSON on main, not the tag. If the tag lacks the file, add the complete sourced edition at that path on main with its reviewed erratum. For shared presentation edits review the entire diff and update the top-level `renderer` tree (`git rev-parse "$(git write-tree):site/src"` after staging). The original guides and history are pinned to the first reviewed site commit because the first two tags predate the site. The baseline product pin remains `9c894b46eb8d187d9d26d568944e844ed80d5bf1`.

To refresh channels, compare both public manifests, target versions, URLs and checksums with the matching GitHub assets, and record the two reviewed feed commits under the matching tag in `automation/native.json`. Review the launcher and six platform registry responses separately. Update the dated limits and reviewed feed digests together, then dispatch documentation only. Unavailable or unknown never means installable. A registry change warns rather than blocking on npm. A manifest mismatch blocks unreviewed installation claims.

A failed preflight does not deploy. Find the last successful environment deployment, keep its Pages artifact and corresponding coverage (90-day requested retention) and record its source revision. If a deployed renderer is broken, use that artifact to compare output and restore the known-good presentation in a reviewed correction on current main. Keep current release pins and history; rebuild and verify rather than promoting an old artifact blindly. Check the reported Pages URL, root version, pinned guide, search, What’s new totals, limits, raw schema and archive downloads. No recovery step requires retagging, rewriting a GitHub release, publishing npm or touching DNS.
