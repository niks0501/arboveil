# What’s new: reviewed history

Use Node 24, the site's `semver` 7 dependency and a full Git checkout including tags. The test fixture also needs Git to have an author and committer identity for `git commit-tree` in a disposable repository. From `site/`:

```sh
node history/check.mjs
node --test history/history.test.mjs
```

Write the JSON report to a build artifact location, not the source tree. Publish only after success. It does not fetch, execute tagged code, update notes or deploy anything. Repeated checks replace the report rather than appending entries.

## Site API

```js
import { releases } from './history/index.mjs';
import { checkHistory } from './history/check.mjs';

const { latestStable, releases: coverage } = checkHistory();
const current = releases.find(r => r.version === latestStable);
```

`releases` is plain data in newest publication order, **not** a default-version selector.

- `id`: use the version and ID together for archive links.
- `title`, `impact`, `example`: reviewed plain text. An example can be a command, a configuration fragment or a scenario; do not execute it or assume every example is a shell command.
- `guide`: for v0.1.0 these are related topics, **not** claims that full guides existed then. Link to the historical comparison and pinned source, and label any later guidance with its actual version.
- `commits` and `prs`: both come from the reviewed inventory, never the prose or commit title.

`checkHistory({ cwd, github })` accepts an optional repository directory and optional GitHub evidence as described below. A schema file edit alone does not prove a behavior change; compare the actual structures and command catalogs separately.

Render entries once, not once per source. Link the version to its GitHub release, `previous...version` comparison (initial release: tag history), commits and PRs to their GitHub pages, and contract paths to the matching pin. The site owns guide and example links, shared limits, structural comparisons, search, filters and post-deployment parity checks.

## How to review a release

1. Inspect [published releases](https://github.com/niks0501/arboveil/releases) and [merged pull requests](https://github.com/niks0501/arboveil/pulls?q=is%3Apr+is%3Amerged). Each `commits[].pr` comes from the merged PR’s `merge_commit_sha`, not the order of titles. A direct commit or side commit without its own merged PR anchor has `pr: null`. Do not copy author details, credentials or private material.
2. Confirm `git rev-parse 'refs/tags/<tag>^{commit}'`. Inspect `git rev-list --parents <base>..<tag>`, `git show <sha>` for every commit, `git diff --no-renames <base> <tag>` and the command, config and schema changes. For inception omit the base, including the initial direct commit. Never use a moving branch. Check branch patches separately. Do not assume a release date, global tag order or first-parent log identifies the base.
3. Record each distinct change in the commit’s `changes` array. See PR 10 for a runtime fix alongside two test changes. For related commits reuse the same ID explicitly across the affected commits and merge anchor. Include a separate change for an independent merge resolution. Describe reverts, backports and net effect; a zero net diff does not erase history.
4. Add a `<tag>.json` plain-data file like the existing snapshots and register it in `index.mjs`. Write every entry by hand, including tests, documentation, CI, packaging and internal work. Explain the impact or state that runtime behavior is unchanged. Include an example and guide even if a separate guide edit is unnecessary. Check affected commands, examples, schema variants, risks, upgrade steps and limits against the tagged files. Never expose embargoed details. Keep old snapshots and anchors; document any approved erratum in the correction review with its version, entry ID, reason and evidence.
5. Reconcile the report in both directions. Reviewers must check that prose covers all independent effects, including changes sharing one file. No automatic diff can establish that. If coverage fails, retain the last good site, correct the reviewed data and rerun docs only. Do not retag or republish binaries.

## GitHub cross-check

For release verification supply `node history/check.mjs <github.json>` or pass `github` to `checkHistory`. Use a trusted caller to obtain all pages from the repository's GitHub REST `releases` and `pulls?state=closed` endpoints. Pass `{ releases: [...], pulls: [...] }` with the original `tag_name`, `draft`, `prerelease`, `published_at`, `body` and pull `number`, `merged_at`, `merge_commit_sha` fields. Keep this input temporary. The default offline check uses the reviewed snapshot, not live GitHub. If GitHub omits a merged change or its note format changes, investigate and reconcile the discrepancy before publication; never silently drop a change.

The historical review for [v0.1.0](https://github.com/niks0501/arboveil/releases/tag/v0.1.0) and [v0.2.0](https://github.com/niks0501/arboveil/releases/tag/v0.2.0) uses the actual tagged files, not subsequent packaging changes (such as [PR 27](https://github.com/niks0501/arboveil/pull/27)).

## Automated builds

The two original snapshots are frozen here. For later releases use the [edition and integration procedure](../README.md#prepare-a-release), not new executable imports in this module. `automation/editions.mjs` combines tagged JSON with reviewed merge anchors and calls the same reconciler. Pending entries are checked against their integrated commit, even after a later revert. Include the pending files themselves in a split change's paths. Validate the generated report and review the full GitHub prose, not only the links.
