# Working on Arboveil

Install the root dev dependencies once per checkout (and after lockfile changes) with
`npm ci --ignore-scripts`.
Before finishing every task, run `node scripts/check.mjs` from the repository root
with Git, Node 24.16+ and the Go version in `go.mod`. Fix failures (exit 2).
For all Go and site tests, install the locked site dependencies with
`npm ci --prefix site`, then run `node scripts/check.mjs --full`.

- Follow the [contributor invariants](README.md#contributor-invariants).
  Keep builds CGO-free (`CGO_ENABLED=0`) and daemon state writes behind
  `internal/daemon/internal/state`, the single writer.
- Keep source files at or below 1,000 lines. The four existing exceptions in
  `scripts/check.mjs` may only shrink. Remove an allowance when it is no longer needed.
- Never alter or weaken existing test assertions without explicit instruction.
  Add new tests in new files. For an explicitly authorized test edit only, set
  `ALLOW_TEST_EDITS=1` for the check and clear it afterward.
- Add a `site/pending/<id>.json` note covering every changed path per pull request.

Local hooks run a narrower check after edits. They do not replace the final command.
Review hooks in each host before trusting the project. No global settings are needed.
