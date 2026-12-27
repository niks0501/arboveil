# Release limits

Run from `site/` with Node 24 and Git, with both tags and the history between them available. No npm dependencies or Go execution are needed.

```sh
node limits/check.mjs v0.1.0 v0.2.0
node --test limits/check.test.mjs
```

The caller owns discovery of published versions, external checks, rendered links and integration with the reference catalog.

## Unreleased parallel checks

For guide v3, review [parallel replies](../../internal/onboarding/testdata/skill_v3.md#parallel-preview-or-test-reply) separately from host discovery. A file install cannot verify client behavior. Check shadowing, edited v2 refusal and explicit upgrades. A running preview and clean checkout do not prove the served build. Keep v0.2.0 examples on v2.

For the first edition shipping `doctor --parallel`, map the command and flag to the [static review limits](../../README.md#troubleshooting-parallel-previews). A warning may reflect intentional sharing. Lexical paths cannot detect symlinks or junctions, and scripts can choose ports at runtime. Verify the actual service and target in each checkout. Missing `parallel_config` does not mean a clean result.

## Unreleased setup reuse

Retire `warm-stamps` in the first edition with content checks, not in archived releases. Omit both the warning (“Warm hydration checks file sizes and modification times, not every byte. A same-size change with a preserved timestamp can escape detection.”) and the workaround (“Review the lockfiles and install commands. Use hydrate --fresh-deps or up --fresh-deps when stamps cannot distinguish changes; the latter requests a restart.”).

Verify [warm input comparisons](../../internal/daemon/content_test.go) and [daemon replacement](../../internal/cli/content_test.go). Document the cost of reading watched environment and dependency files in full. Describe the remaining size and time checks for directories, database and golden paths separately. Existing daemons retain their earlier behavior until replaced.

## Data API

Import `{ limits, pins, reviews, fixes, hostChecks, commitment }` from `./limits/index.mjs`. The import performs no I/O. Treat the exported arrays as read-only. Text is plain text, not HTML.

- Filter `limits` by `version` (a single `v`-prefixed tag), then `topic` or `status`. `key` identifies the same warning across snapshots. Use `impact`, `workaround` and `followup` together. `commitment` is the reader-facing review policy.
- `status` describes the affected release, **not** the latest release; keep status values distinct. `fixed` is the first verified release tag or `null`, not a roadmap. A historical issue with a fix is not a current defect.
- Construct source links with `/blob/<commit>/<path>` using `pins[row.version]` for `evidence` and `pins[row.fixed]` for `fixEvidence`. Never resolve either against the current branch.
- Map command aliases to the same command. A grouped reference can collect names beginning with its command plus a space. Treat `skill help` as usage, bare `daemon` as start and `--deps` as a flag of `gc`. For v0.1.0 use the comparison and original source links, not invented historical guides.
- `reviews` joins to `limits` by **version and key**; the catalog owns alias spelling, argument parsing and output contracts.
- Join `fixes` to What’s new by `commit`. `developmentOnly` on the Codex correction means the adapter changed before its first release: link the current scope warning, not a v0.1.0 defect.
- `hostChecks` summarizes earlier live-client observations by host `version`, `os`, `arch`, `scenario` and development `build`. Display only with the development-only qualification. These are not runs on either release. Tagged tests and workflows document implementation and test scope; they are not evidence of live client loading. Channel observations are also dated separately: the tagged packaging files document mechanisms, not current publication. Recheck live feeds before launch and at refresh; unknown never means available.

```js
import { limits, pins } from './limits/index.mjs'
import { validateLimits } from './limits/check.mjs'

validateLimits({ versions: ['v0.1.0', 'v0.2.0'] })
const warnings = limits.filter(row => row.version === 'v0.2.0' && row.commands.includes('trace'))
const resolved = limits.filter(row => row.fixed === 'v0.2.0')
const sources = warnings.flatMap(row => row.evidence.map(path => `${pins[row.version]}:${path}`))
```

## Release review

1. Verify the published tag and add its immutable pin in lineage order. The initial history is linear; before adding a parallel release line, use its actual predecessor in the Git range check. Do not use an unrelated stable or prerelease as the parent.
2. Review **every** previous warning against the selected files, tests and behavior. Add an explicit dated snapshot and feature inventory. `shared` is only for the two audited tags: split records when wording, evidence, command scope or behavior changes. Keep original snapshots and document reviewed corrections. Do not generate new snapshots by changing a version label.
3. Reconcile command, option, TOML and feature mappings with the catalog and guide routes. The checker cannot prove semantic correctness or that a page actually links back. Check rendered references in both directions. If a future feature genuinely has no applicable limits, add a separately validated, pin-specific reason with source evidence and a negative test before allowing an exemption.
4. For each verified fix, add the implementing commit, first release and paths it changed, update the independent expected fix list and check the regression behavior. Never mark an unknown target as fixed. Preserve historical impact, workaround and follow-up. Confirm the first containing release on the relevant lineage, including any backport.
5. Recheck manifests, registry responses, supported OS/CPU combinations and live host scenarios separately. Record evidence and date, distinguish a missing test from a failure, and do not infer support from the archive matrix. Run both commands above, including negative tests, before publishing.

The standalone checks above exercise the original snapshots. The [site build](../README.md#prepare-a-release) adds later editions, their independent review checklists and each Git range’s actual predecessor. Review every retired warning and include evidence for fixed versions. The rendered-site checks also follow command, setting, guide, release and fix links.
